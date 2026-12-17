package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
)

// worktreeListed reports whether `git worktree list --porcelain` output names
// path as a worktree of the repo. Each stanza opens with a "worktree <abs
// path>" line; every other line is ignored.
//
// Paths are compared after filepath.Clean so a trailing slash cannot cause a
// false negative. Callers pass a symlink-resolved path: git prints resolved
// paths, and on macOS a /var/... work dir is really /private/var/..., which
// would otherwise never match.
func worktreeListed(porcelain, path string) bool {
	if path == "" {
		return false
	}
	want := filepath.Clean(path)
	for _, line := range strings.Split(porcelain, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "worktree ")
		if !ok {
			continue
		}
		if filepath.Clean(strings.TrimSpace(rest)) == want {
			return true
		}
	}
	return false
}

// mainCheckoutFromCommonDir turns `git rev-parse --git-common-dir` output into
// the main checkout's path: the common dir is <main>/.git, so its parent is the
// checkout. Empty output yields empty, never ".".
func mainCheckoutFromCommonDir(out string) string {
	common := strings.TrimSpace(out)
	if common == "" {
		return ""
	}
	return filepath.Dir(common)
}

// mainCheckoutFor resolves the main checkout of the repo containing dir, or ""
// when dir is not in a repo, git is missing, or git is too old for
// --path-format (added in 2.31; without it the output could be relative and
// unusable once dir is deleted).
//
// Called once at startup, on the head's launch directory, while it still
// exists: by the time a teardown needs it, the wrap-up command may have deleted
// the working directory out from under the process, leaving nowhere to run git
// from. (Arm time asks the same question of the session's cwd through
// repoOwnerOf, which needs to know WHY there was no answer.) That startup call
// is also why
// this needs a deadline like every other subprocess in this feature, not
// fewer: a hung git here (a network filesystem, a stalled credential helper)
// would block newModel and the head would never render at all. "" is already
// the safe answer on any failure, so bounding the wait only fixes the hang.
func mainCheckoutFor(dir string) string {
	if dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := gitCmd(ctx, dir, "rev-parse",
		"--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	return mainCheckoutFromCommonDir(string(out))
}

// repoPlacement is what could be learned about which repository a directory
// belongs to. The three ways of having no owner are kept apart because the
// teardown target treats them differently — see cwdLeftLaunchRepo.
type repoPlacement int

const (
	// repoUnknown: git could not answer (missing, timed out, any other
	// failure). Nothing may be concluded from it.
	repoUnknown repoPlacement = iota
	// repoOwned: the directory is in a repository; owner is its main checkout.
	repoOwned
	// repoNone: the directory exists and git's discovery found no repository
	// above it (gitNoRepoMessage, and only that).
	repoNone
	// repoGone: the directory does not exist.
	repoGone
)

// gitNoRepoMessage is what git prints when discovery walked up from a
// directory and found no repository. It is matched whole. Git's other "not a
// git repository" failures mean something else — a linked worktree whose
// pointer dangles ("not a git repository: <path>"), discovery cut short at a
// filesystem boundary ("... up to mount point"), a bad inherited GIT_DIR — and
// in each of those the directory may well hold a checkout with work in it.
const gitNoRepoMessage = "not a git repository (or any of the parent directories)"

// repoOwnerOf reports the main checkout of the repository containing dir, and
// how sure that answer is. It is mainCheckoutFor for a caller that must not
// mistake "git failed" for "not a repository": anything short of one absolute
// path, or of git's own discovery failure, is repoUnknown. That includes a git
// too old for --path-format, which echoes the option back and exits 0.
//
// It runs on the Update loop, once per armed teardown, so it carries the same
// deadline as every other subprocess here. It is deliberately not cached: the
// key would be a path, and a path can be removed and recreated under another
// repository — a stale answer here moves the gate onto the wrong checkout,
// which costs more than one bounded fork per arm.
func repoOwnerOf(dir string) (owner string, placement repoPlacement) {
	if dir == "" {
		return "", repoUnknown
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return "", repoGone
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	cmd := gitCmd(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	// The "not a repository" verdict is read off stderr, so pin the language.
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && bytes.Contains(exit.Stderr, []byte(gitNoRepoMessage)) {
			return "", repoNone
		}
		return "", repoUnknown
	}
	common := strings.TrimSpace(string(out))
	if strings.ContainsAny(common, "\r\n") || !filepath.IsAbs(common) {
		return "", repoUnknown
	}
	return filepath.Dir(common), repoOwned
}

// worktreeIsGone reports whether the session's worktree has been torn down.
//
// Two ways to be gone, because a wrap-up may do either: the directory is
// deleted (the common case — `git worktree remove`), or the directory survives
// but git no longer registers it. Anything unclear — no main checkout captured,
// git unavailable, a stat error that isn't "not exist" — reports NOT gone. The
// gate this feeds guards a kill-session, so uncertainty must hold it shut.
func worktreeIsGone(ctx context.Context, workDir, mainCheckout string) bool {
	if workDir == "" {
		return false
	}
	if _, err := os.Stat(workDir); os.IsNotExist(err) {
		return true
	}
	if mainCheckout == "" {
		return false
	}
	out, err := gitCmd(ctx, mainCheckout,
		"worktree", "list", "--porcelain").Output()
	if err != nil {
		return false
	}
	return !worktreeListed(string(out), workDir)
}

// gitCleanReason reports why dir's checkout is not provably wrapped up: a
// dirty tree, commits the upstream has not seen, or no upstream at all. ""
// means clean-and-pushed — the same bar `/done` itself holds work to. Every
// failure mode (git missing, timeout, not a repo) returns a blocking reason
// rather than "": this feeds a gate that kills a session, and a probe that
// cannot tell must never open it.
func gitCleanReason(ctx context.Context, dir string) string {
	if dir == "" {
		// `git -C ""` is a no-op, not an error: git silently runs against the
		// head process's OWN cwd instead of the session's, so an empty dir
		// must be refused here rather than falling through to a probe of the
		// wrong repository.
		return "probe failed"
	}
	cmd, err := gitStatusCmd(ctx, dir)
	if err != nil {
		return "probe failed"
	}
	status, err := cmd.Output()
	if err != nil {
		return "probe failed"
	}
	if len(bytes.TrimSpace(status)) > 0 {
		return "dirty tree"
	}
	ahead, err := gitCmd(ctx, dir, "rev-list", "--count", "@{upstream}..HEAD").Output()
	if err != nil {
		// rev-list fails when no upstream is configured — indistinguishable
		// here from other failures, and both must block, so one reason
		// suffices for the common case and stays honest for the rest.
		return "no upstream"
	}
	if n := strings.TrimSpace(string(ahead)); n != "0" {
		return "unpushed"
	}
	return ""
}

// teardownPhase is where a session teardown has got to. It advances on the `x`
// and `X` keys and on poll ticks; every phase but teardownIdle is visible in
// the status line, because a key that arms a kill-session must never be armed
// silently.
type teardownPhase int

const (
	teardownIdle teardownPhase = iota
	// teardownSent: the wrap-up command has been typed into the claude pane
	// (or skipped, when teardown.command is empty) and the ready gate is
	// being polled.
	teardownSent
	// teardownReady: the gate is open. The next `x` exits claude and kills
	// the session.
	teardownReady
	// teardownExiting: /exit has been sent; waiting for claude to actually be
	// gone before killing the session.
	teardownExiting
	// teardownDirect: `X` armed a teardown that skips the wrap-up entirely —
	// nothing typed into the claude pane, no ready gate to earn. The next `X`
	// exits claude and kills the session.
	//
	// It exists because the gated ladder's evidence is not always obtainable.
	// That ladder only offers the kill once it can prove the wrap-up
	// succeeded (the worktree is gone, or the tree is clean and pushed), and
	// several things legitimately destroy the proof: a transcript rotation
	// mid-wrap-up aborts the watch, a `/done` that finishes its work but
	// leaves the branch unpushed never opens the gate, and a session with no
	// worktree and no upstream cannot open it at all. The user is then left
	// re-running a wrap-up that has already run to coax a chip out of the
	// head. This ladder answers the different question — "I have decided this
	// session is finished, end it" — and so needs no evidence beyond two
	// deliberate presses of a key nothing else uses.
	teardownDirect
)

// teardownNoteTTL is how long an abort reason stays on the status line. Long
// enough to read after glancing away, short enough that it doesn't look like
// persistent state.
const teardownNoteTTL = 5 * time.Second

// teardownSubmitTimeout bounds the wait for evidence that the wrap-up command
// actually reached claude. Injecting keystrokes into someone else's TUI is
// best-effort, so it is checked rather than assumed: a command left typed but
// unsubmitted aborts loudly instead of hanging in "wrapping up…" forever.
const teardownSubmitTimeout = 10 * time.Second

// teardownExitTimeout bounds the wait for claude to exit when nothing proves
// /exit was submitted (no exit pane yet, or an unverified send): on expiry
// that wait aborts and the session is left ALIVE — letting claude finish on
// its own terms is the entire reason the kill comes last. A /exit known to be
// submitted is waited on past it instead (model.teardownLate): claude is on
// its way out, and only the kill once it has gone is left to do.
const teardownExitTimeout = 15 * time.Second

// teardownBlockedProbeInterval is how often the ready gate is re-sampled once
// a BLOCKED reading has been seen (turn over, worktree still standing).
//
// Before that, the gate is probed on every one-second tick, because the whole
// point is to offer the second press promptly. But a blocked teardown is a
// resting state that a user may leave on screen indefinitely — a `/done` that
// bailed on unpushed work sits there until they cancel or fix it. At 1 Hz that
// is a `git worktree list` fork every second, ~30k processes overnight, to
// re-answer a question whose answer only changes when the human does something.
// Five seconds is still well inside human reaction time for the moment the
// worktree finally disappears.
//
// A rate limit rather than the 10s cache in worktree.go: that cache memoizes a
// repo's linked-worktree SET keyed by an arbitrary cwd and drops the main
// worktree from its results, so it answers a different question than
// worktreeIsGone's "is this exact path still registered" — and its TTL would
// also blunt the responsive pre-blocked path, which is the one that matters.
const teardownBlockedProbeInterval = 5 * time.Second

// teardownTurnEnded reports whether claude has stopped working.
//
// StateAwaiting counts as ended on purpose: the wrap-up command asking for its
// confirmation is a legitimate resting point, and the gate's second condition
// (the worktree being gone) cannot hold until that question is answered
// anyway. StateCompacting does NOT count — the session is mid-turn and about
// to keep going.
//
// Note that classifyState no longer emits StateAwaiting at all: the 15s
// unresolved-tool_use heuristic that produced it was removed as too
// false-positive-prone (see state.go, "Just report Tool"). The mapping is kept
// because it is the right answer if the classification ever returns, but today
// that branch is unreachable in production — only the table test drives it.
// StateAsking (the hook-driven pending-AskUserQuestion state) counts as ended
// for the same reason Awaiting does: the wrap-up's own confirmation question
// is a resting point, and the worktree-gone condition still gates the second
// press until it is answered. Without a worktree there is no such condition,
// so the gates below also refuse while teardownAwaitingAnswer holds.
func teardownTurnEnded(kind StateKind) bool {
	switch kind {
	case StateThinking, StateTool, StateCompacting:
		return false
	}
	return true
}

// teardownAwaitingAnswer reports whether claude is stopped on a question, a
// permission prompt or a blocking dialog: claude is resting, but the wrap-up
// has not finished.
func teardownAwaitingAnswer(kind StateKind) bool {
	return kind == StateAsking || kind == StateAwaiting || kind == StateBlocked
}

// teardownGateOpen reports whether the second `x` press should be offered.
//
// For a worktree session the worktree must be gone, which is the whole signal
// that the wrap-up actually succeeded: a /done that bailed on uncommitted or
// unpushed work leaves it standing, and the gate stays shut. A session that
// was never in a worktree has no such evidence available, so it gates on the
// turn really ending: not merely resting on a question the wrap-up is still
// asking, which would otherwise publish `ready` and offer the kill over it.
func teardownGateOpen(kind StateKind, inWorktree, worktreeGone bool) bool {
	if !teardownTurnEnded(kind) {
		return false
	}
	if !inWorktree {
		return !teardownAwaitingAnswer(kind)
	}
	return worktreeGone
}

// teardownAutoGateOpen is teardownGateOpen for auto-armed teardowns. The
// difference is the non-worktree arm: a manual `x` press has the user right
// there watching, so turn-end suffices; an auto-armed teardown acts with
// nobody at the wheel and needs the wrap-up's own success bar — clean tree,
// nothing unpushed — before it may kill the session. A pending question holds
// it shut too: a clean tree says nothing about what the wrap-up is asking.
func teardownAutoGateOpen(kind StateKind, inWorktree, worktreeGone bool, cleanReason string) bool {
	if !teardownTurnEnded(kind) {
		return false
	}
	if inWorktree {
		return worktreeGone
	}
	return !teardownAwaitingAnswer(kind) && cleanReason == ""
}

// teardownCommandSegment reduces a slash command to the part that identifies
// it: everything after the last "/" or ":".
//
// Claude Code canonicalizes slash commands to their plugin-qualified form, so
// the `/done` a user types is recorded in the transcript as
// `/ameriglide-core:done`. Comparing whole strings would miss that, and
// comparing prefixes would match `/done-something`. The final segment is the
// command's own name in both spellings.
func teardownCommandSegment(s string) string {
	if i := strings.LastIndexAny(s, "/:"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// teardownCommandTyped reports whether prompt reads as an invocation of
// command — the signal that a wrap-up is under way that the head did not start.
//
// It judges the text alone and cannot tell who sent it: a peer session's
// message that opens with the command's name ("/done completed for PR #126")
// matches too. Model code must go through model.typedTeardownCommand, which
// also rules those out (AG-1482).
//
// Both sides are reduced to their last segment (see teardownCommandSegment),
// so `/done`, `/ameriglide-core:done` and `/anyplugin:done` all match a
// configured `/done`, while `/done-something` and `/undone` do not: their
// segments are different command names, not different spellings of the same
// one.
//
// Only the prompt's first whitespace-delimited token is considered, because a
// slash command may carry arguments and `/done --force` is still the wrap-up.
// Both sides must begin with "/" so that prose not opening with a slash can
// never match: a
// sentence mentioning a path like `scripts/done` reduces to the same segment,
// but it is not a command and must not arm a kill-session.
func teardownCommandTyped(prompt, command string) bool {
	command = strings.TrimSpace(command)
	if !strings.HasPrefix(command, "/") {
		return false // unset, or not a slash command: nothing to recognize
	}
	want := teardownCommandSegment(command)
	if want == "" {
		return false
	}
	prompt = strings.TrimSpace(prompt)
	if !strings.HasPrefix(prompt, "/") {
		return false
	}
	if i := strings.IndexFunc(prompt, unicode.IsSpace); i >= 0 {
		prompt = prompt[:i]
	}
	return teardownCommandSegment(prompt) == want
}

// lastWrapUpSkill returns the tool_use id of the newest main-chain Skill call
// whose skill is command (compared by last segment, so "team-core:done"
// matches "/done"), or "" when there is none. A subagent's Skill call
// (sidechain) is not this session wrapping up and never counts.
//
// The id rather than a bool so the caller can see the edge: a second wrap-up
// later in the same session is a new id, while the one already seen stays the
// same value across polls.
func lastWrapUpSkill(events []Event, command string) string {
	command = strings.TrimSpace(command)
	if !strings.HasPrefix(command, "/") {
		return ""
	}
	want := teardownCommandSegment(command)
	if want == "" {
		return ""
	}
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.Type != "assistant" || e.IsSidechain {
			continue
		}
		for j := len(e.ToolUses) - 1; j >= 0; j-- {
			tu := e.ToolUses[j]
			if tu.Name != "Skill" || tu.ID == "" {
				continue
			}
			name, _ := tu.Input["skill"].(string)
			if name = strings.TrimSpace(name); name != "" && teardownCommandSegment(name) == want {
				return tu.ID
			}
		}
	}
	return ""
}

// teardownChip renders the status-line chip for a teardown, or "" when there
// is nothing to show.
//
// An abort note is shown only from teardownIdle: it explains why a teardown
// stopped, so a note left over from an earlier attempt must never shadow a
// live phase.
//
// auto marks a teardown the head armed itself, off a wrap-up command the user
// typed into the claude pane. It gets its own wording for the waiting phase so
// the arming is never invisible: the user did not press `x`, so without it the
// first thing they would learn about the head watching is `press x to tear
// down` appearing unbidden. The later phases read the same either way —
// `press x to tear down` and `exiting claude…` describe the action, not who
// started it, and a blocked reading means the same thing in both paths.
//
// reason is the auto/non-worktree block's cleanliness gripe ("dirty tree",
// "unpushed", ...) — empty for a worktree block, whose reason is always the
// same fixed sentence below. When set it is appended in parens so the chip
// says what's actually holding the gate shut, not just that it is shut. The
// caller (model.teardownChipText) suffixes it with the name of the directory
// the reading came from, when one is known: "dirty tree in remix".
//
// Every phase esc can still cancel says so (teardownEscHint): an auto-armed
// watch in particular appears without the user pressing anything, and one
// held shut — blocked, or waiting on a turn that never reads as ended — is a
// dead end to anyone who doesn't know the key. Exiting is past cancelling, so
// it carries no hint.
func teardownChip(p teardownPhase, blocked, auto bool, reason, note string, noteAt, now time.Time) string {
	switch p {
	case teardownSent:
		if blocked {
			if reason != "" {
				return "⏻ blocked (" + reason + ")" + teardownEscHint
			}
			return "⏻ worktree still present" + teardownEscHint
		}
		if auto {
			return "⏻ watching your wrap-up…" + teardownEscHint
		}
		return "⏻ wrapping up…" + teardownEscHint
	case teardownReady:
		return "⏻ press x to tear down" + teardownEscHint
	case teardownExiting:
		return "⏻ exiting claude…"
	case teardownDirect:
		// Names its own key: `x` here is a deliberate no-op (see
		// teardownDirectKey), so the chip has to say which press commits.
		// blocked/auto are ignored — nothing was probed, so neither can be
		// anything but stale.
		return "⏻ kill session? press X" + teardownEscHint
	}
	if note != "" && now.Sub(noteAt) < teardownNoteTTL {
		return "⏻ " + note
	}
	return ""
}

// stillClosingNote is the exit wait's chip once it has run past
// teardownExitTimeout (see model.teardownLate).
const stillClosingNote = "still closing: waiting for claude to exit"

// teardownEscHint follows every teardown chip esc can still cancel.
const teardownEscHint = " · esc cancels"

// sendLiteralArgs builds the tmux call that types text into pane verbatim.
//
// -l sends the string literally: without it tmux parses the argument as key
// names, so a configured command containing "Enter" or "C-c" would be
// interpreted rather than typed.
//
// "--" ends tmux's own option parsing. text is user config (teardown.command)
// or typed by the user (the undefer note), so a value like "-p something"
// would otherwise be read as flags to send-keys rather than as characters to
// type.
//
// A trailing ";" is rewritten to "\;": tmux reads an argument ending in ";" as
// a command separator even after -l and "--", and would drop it. "\;" is its
// escape for a literal one (deferValueArgs does the same).
//
// The Enter that submits is a SEPARATE call (sendEnterArgs) with a delay
// between them — see sendPromptKeys and teardownKeyDelay for why.
func sendLiteralArgs(pane, text string) ([]string, bool) {
	if pane == "" || text == "" {
		return nil, false
	}
	if strings.HasSuffix(text, ";") {
		text = strings.TrimSuffix(text, ";") + `\;`
	}
	return []string{"send-keys", "-t", pane, "-l", "--", text}, true
}

// sendClearArgs builds the tmux call that empties pane's input line before
// anything is typed into it.
//
// The head assumes the prompt is empty when it types, and that assumption is
// not always true: the teardown flow is "click the status pane and press x",
// and a press that lands a beat before focus moves goes into the claude pane
// instead. Typing "/exit" after it produces "x/exit", which claude sends to the
// model as a prompt rather than running as a command. The same goes for any
// draft the user left half-typed before reaching for the key.
//
// C-u is what claude's input binds to "delete from cursor to line start", and
// it is a no-op on an empty prompt — so this costs nothing in the common case
// and repairs the stray-keystroke one. It is chosen over the alternatives on
// purpose: ctrl+c interrupts a running turn (a teardown may be armed mid-turn,
// see teardownArmedBusy), and a double esc opens the rewind menu when the
// input is already empty. It is sent as a key NAME, not with -l: -l would type
// the three characters "C-u".
func sendClearArgs(pane string) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	return []string{"send-keys", "-t", pane, "C-u"}, true
}

// sendEnterArgs builds the tmux call that submits whatever is in pane's input.
func sendEnterArgs(pane string) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	return []string{"send-keys", "-t", pane, "Enter"}, true
}

// killSessionArgs builds the tmux call that ends the session.
//
// session is a session ID ("$3"), not a name: tmux's -t resolves a name by
// exact match, then by prefix, then by fnmatch pattern, so a name could select
// a *different* session than the one looked up. An ID is unambiguous by
// construction, which is what the one irreversible call in this feature wants.
//
// An empty session is refused rather than defaulted: `kill-session` with no -t
// kills the *current* session, so a failed lookup would still destroy
// something, just not necessarily the right thing.
func killSessionArgs(session string) ([]string, bool) {
	if session == "" {
		return nil, false
	}
	return []string{"kill-session", "-t", session}, true
}

// teardownKeyDelay separates the literal text from the Enter that submits it.
// Claude Code opens a completion popup as a slash command is typed; an Enter
// arriving in the same burst can be consumed selecting the completion instead
// of submitting the line. A quarter second is imperceptible to the user and
// ample for the TUI to settle.
const teardownKeyDelay = 250 * time.Millisecond

// teardownKeySleep is sendPromptKeys' pause of teardownKeyDelay before the
// Enter: a var so tests that need no real settle (a fake tmux, whose
// screen does not redraw) skip it. Tests that cancel inside that window
// restore time.Sleep.
var teardownKeySleep = time.Sleep

// teardownTmuxTimeout bounds each tmux subprocess, matching the ceiling used
// everywhere else in this package. A wedged tmux server must never block the
// TUI. A variable only so tests can raise it (see tmuxCallTimeout).
var teardownTmuxTimeout = 2 * time.Second

// tmuxCallTimeout is the same limit for the package's other one-shot tmux
// calls. Tests raise both: their fake tmux is a new shell script, which can
// be slow to start on a busy machine.
var tmuxCallTimeout = 2 * time.Second

// teardownKillTimeout bounds the kill (model.killing): a kill that
// has neither taken the head down nor reported killFailedMsg this long after
// it started is aborted as failed (model.abortKillFailed). kill-session can
// exit 0 and leave the head standing (a grouped session whose windows live
// on, beyond what killSessionCmd's has-session re-check sees), and without
// this the head would sit in Exiting forever.
//
// Sized from killSessionCmd's worst case, every call running out its own
// teardownTmuxTimeout: the session lookup, the client listing, the
// kill-session and the has-session re-check (4 calls, 8s), plus two
// rescueSwitches attempts per attached client (4s each), which leaves room
// for three clients. Real calls take milliseconds, so this only fires when
// the kill really did not take the head with it, or tmux is wedged. A kill
// slower still (more clients, all wedged) is aborted while it runs; if it
// then lands, the head goes with the session regardless, after a failed
// verdict the phone has already shown.
const teardownKillTimeout = 20 * time.Second

// teardownSentMsg reports the outcome of typing the wrap-up command. note is
// empty on success and an abort reason otherwise — it is rendered verbatim in
// the status chip. pane is the pane the text was typed into, set on success:
// for the /exit send it is the pane the exit wait watches (see paneExited).
//
// keepNote marks a note that already names why the send failed: every
// failure remoteExitCmd reports (no pane, a dialog that didn't close, the
// screen check refusing, /exit not typed or not submitted, and the cancel
// note remoteExitCancelledNote), and teardownSendCmd's "no claude pane", its
// left-typed notes, its "couldn't submit /exit", its "couldn't type /exit"
// and its cancel note teardownSendCancelledNote; the Exiting handler shows it as is instead of its generic "claude
// didn't exit". The wrap-up's own notes ("couldn't type wrap-up", "wrap-up
// didn't submit") are only ever answered in teardownSent, which shows every
// note as is, so they carry no keepNote.
//
// gen is the teardownGen of the arm or commit whose send this answers (set
// by tagTeardownSent); the handler ignores a message whose gen is not the
// current one, since it answers an attempt that was since cancelled and
// replaced.
//
// leftTyped marks a note saying text was left typed, unsubmitted, in
// claude's prompt and could not be cleared. The handler shows such a note on
// the chip even when it drops the answer as cancelled or stale: the next
// Enter at the desk would submit that text (for "/exit", end the session).
//
// dialogClosed marks a remote send where an Escape went in, or may have; on
// a success that implies the dialog closed. The one exception is a failed
// Escape send-keys whose re-read still shows the dialog: it answers "dialog
// didn't close" without the flag, though that Escape may have gone in too.
// The Escape dismisses claude's dialog (answers a question, rejects a
// permission prompt). On a refusal, a failed send or a cancel, an answer
// built by afterEscape (in remoteExitCmd) carries a prefix: "dialog closed,
// then " (dialogClosedPrefix) ahead of the reason, or "Escape sent, but "
// when a dialog was still up or the screen couldn't be read. A failed
// Escape send-keys answers with remoteExitEscapeErrNote or
// remoteExitEscapeUnknownNote instead, which carry neither prefix. The
// handler shows such a note on the chip even when it drops the answer:
// claude's state changed and nobody else reports it. A note that is not
// left-typed joins a live left-typed warning, after it (setTeardownNote); a
// left-typed one is itself put on the chip as the warning
// (setLeftTypedNote), replacing any live one. That is harmless: a
// left-typed answer means the send's C-u ran first, so the text the earlier
// warning was about was erased. On a success (no note) it marks an /exit
// that was submitted, or possibly submitted, after that Escape: the handler
// records a current one (model.teardownEscaped), so an abort out of the
// exit wait says the dialog was closed.
//
// sent is the text submitted, set with pane on success: an answer dropped
// after a cancel still says what already went in (the handler warns that
// claude may exit when it was "/exit").
//
// unverified marks a success (pane and sent set) that nothing confirmed: a
// remote /exit whose Enter's send-keys failed, and whose box was then never
// read empty, nor claude seen gone, but never seen holding text either (see
// exitSubmittedDespiteEnterError's exitSubmitUnverified). The Enter may not
// have landed, so /exit may still sit typed: the handler does not take it as
// proof that the prompt was cleared (no clearLeftTypedAfterSend). Any abort
// out of the exit wait then says /exit may be left typed; one that times out
// also checks the prompt and clears it if it still holds /exit
// (clearUnverifiedExitCmd; see model.teardownSentUnverified).
//
// cancelled marks a remote send's cancel answer (remoteExitCancelledNote,
// alone or after an Escape: "dialog closed, then ..."): the commit was
// aborted before the Enter and nothing is left typed. A plain cancel's abort
// already logged why, so remoteExitCmd writes no summary line for it; one
// after an Escape (dialogClosed) still gets one, since the abort's line
// cannot know an Escape was sent, so nothing else records that claude's
// dialog was answered (remoteExitWarned).
//
// blocked marks a note that reports the account dialog: nothing was typed,
// and the note is shown as it is for the /exit send too.
type teardownSentMsg struct {
	note, pane   string
	sent         string
	keepNote     bool
	leftTyped    bool
	dialogClosed bool
	unverified   bool
	cancelled    bool
	blocked      bool
	gen          int
}

// teardownProbeMsg carries one ready-gate observation. checkedClean records
// which question this probe actually answered — worktree-goneness or git
// cleanliness — so the handler can tell a probe of one mode from the zero
// value of the other rather than inferring the mode from the model's current
// fields. Those fields can change between a probe being issued and its
// result arriving (an esc followed by a re-arm, for instance), so a stale
// probe answering the wrong question must be recognizable as such: cleanReason
// is only meaningful when checkedClean is true, and worktreeGone only when it
// is false. cleanReason itself is "" for clean, anything else the
// human-readable reason the gate must stay shut.
//
// gen is the teardownGen of the arm whose probe this answers (set by
// tagTeardownProbe): a probe issued before an esc and a re-arm can land while
// the new arm is in teardownSent too, and the handler drops it on the gen
// rather than judge the new arm on evidence gathered for the old one.
type teardownProbeMsg struct {
	worktreeGone bool
	cleanReason  string
	checkedClean bool
	gen          int
}

// claudeGoneMsg reports whether the pane /exit was typed into has exited.
// gen is the teardownGen of the exit wait that issued the probe
// (claudeGoneCmd): an answer that finds claude gone after that wait was
// aborted, at the same gen, is warned of (the session was left standing).
type claudeGoneMsg struct {
	gone bool
	gen  int
}

// promptKeysArgs builds the tmux calls that type text into pane and submit it:
// pre runs first (the clear, then the literal text) and enter runs after
// teardownKeyDelay. ok is false when pane or text is empty, so a failed lookup
// types nothing.
//
// The input line is always cleared first (see sendClearArgs): the line must
// hold exactly the wrap-up text. An undefer's note does NOT come this way — it
// is typed only into an empty prompt, never over a draft (see undeferCmd).
func promptKeysArgs(pane, text string) (pre [][]string, enter []string, ok bool) {
	literal, ok := sendLiteralArgs(pane, text)
	if !ok {
		return nil, nil, false
	}
	enter, ok = sendEnterArgs(pane)
	if !ok {
		return nil, nil, false
	}
	c, _ := sendClearArgs(pane) // pane is non-empty, checked above
	return [][]string{c, literal}, enter, true
}

// promptKeysStage names the step of sendPromptKeys that failed: the clear,
// the literal text, or the Enter that submits it.
type promptKeysStage string

const (
	promptStageClear promptKeysStage = "clear"
	promptStageText  promptKeysStage = "text"
	promptStageEnter promptKeysStage = "enter"
)

// promptKeysError is sendPromptKeys' failure: which stage failed, and tmux's
// own error. The stage matters to the caller: a failed Enter leaves the text
// typed but unsubmitted in claude's prompt, and a failed text send (killed
// part-way) may leave some of it, which a failed clear does not (see
// clearUnsubmitted).
type promptKeysError struct {
	stage promptKeysStage
	err   error
}

func (e *promptKeysError) Error() string { return string(e.stage) + ": " + e.err.Error() }
func (e *promptKeysError) Unwrap() error { return e.err }

// exitCommandText is what the exit commits type into claude's prompt: the
// desk's (teardownSendCmd) and the remote's (remoteExitCmd). Sends and the
// handlers compare against it to tell the /exit from the wrap-up command.
const exitCommandText = "/exit"

// teardownSendCancelledNote is teardownSendCmd's answer when the commit was
// cancelled before its Enter and the typed text was cleared again. The
// handler drops it (the phase or gen no longer matches); it is named for the
// log and the tests.
const teardownSendCancelledNote = "cancelled before the Enter"

// errPromptKeysCancelled is sendPromptKeys' answer when its beforeEnter said
// no (a cancel or a refusal): the text is typed, unsubmitted, and the caller
// decides what to do with it (see clearUnsubmitted).
var errPromptKeysCancelled = errors.New("cancelled before Enter")

// promptKeysFailedAt is the stage err (from sendPromptKeys) failed at, "" when
// it is not a stage failure (no pane or text to send, or cancelled).
func promptKeysFailedAt(err error) promptKeysStage {
	var pe *promptKeysError
	if errors.As(err, &pe) {
		return pe.stage
	}
	return ""
}

// sendPromptKeys types text into pane's claude input and submits it, blocking
// for teardownKeyDelay — call it off the Update loop. The line is cleared
// first; see promptKeysArgs. A failure is a *promptKeysError naming the stage
// (promptKeysFailedAt), so a caller can tell "nothing typed" from "typed but
// not submitted"; tmux's stderr is carried in it (see tmuxError).
//
// Each tmux call gets its OWN deadline, per teardownTmuxTimeout's contract. A
// single shared context would have to cover every subprocess plus the
// teardownKeyDelay sleep, leaving the Enter with whatever fraction of the 2s
// the earlier sends did not consume — so a slow-but-successful first call
// could cancel a later one and report a failure to submit that never happened.
//
// The clear goes first so the line holds exactly text and nothing that was
// already sitting in it — see sendClearArgs. No delay between it and the
// literal: both are plain keystrokes claude consumes in order, and there is no
// completion popup to outrun. The delay sits before the Enter only — see
// teardownKeyDelay.
//
// beforeEnter, when non-nil, is asked right before the Enter: false skips it
// and returns errPromptKeysCancelled with the text still typed. It says no
// both for a cancel (the commit was aborted) and for a refusal (remoteExitSend
// reading the box again and finding it holds something else), so the caller
// tells the two apart itself. nil submits unconditionally.
func sendPromptKeys(pane, text string, beforeEnter func() bool) error {
	pre, enter, ok := promptKeysArgs(pane, text)
	if !ok {
		return errors.New("no pane or text to send")
	}
	// execRemoteTmux.run gives each call its own teardownTmuxTimeout.
	stages := []promptKeysStage{promptStageClear, promptStageText}
	for i, args := range pre {
		if err := (execRemoteTmux{}).run(args); err != nil {
			return &promptKeysError{stage: stages[i], err: err}
		}
	}
	teardownKeySleep(teardownKeyDelay) // see teardownKeyDelay
	if beforeEnter != nil && !beforeEnter() {
		return errPromptKeysCancelled
	}
	if err := (execRemoteTmux{}).run(enter); err != nil {
		return &promptKeysError{stage: promptStageEnter, err: err}
	}
	return nil
}

// clearUnsubmitted is the best-effort cleanup after sendPromptKeys' Enter
// (or its literal text, which a killed send-keys -l can leave partly typed)
// failed, or its beforeEnter said no (a cancel, or remoteExitSend's refusal
// of what the box held): text sits typed but unsubmitted in claude's prompt,
// where the next Enter anyone presses would submit it. One C-u clears the
// cursor's line. It reports why tmux did not take the clear (nil when it
// did), not what the box holds afterwards, and logs either way.
func clearUnsubmitted(pane, text string) error {
	args, ok := sendClearArgs(pane)
	if !ok {
		err := errors.New("no pane to clear")
		teardownLogf("clearing unsubmitted %q failed: %v", text, err)
		return err
	}
	if err := (execRemoteTmux{}).run(args); err != nil {
		teardownLogf("clearing unsubmitted %q from %s failed: %v", text, pane, err)
		return err
	}
	teardownLogf("cleared unsubmitted %q from %s", text, pane)
	return nil
}

// tagTeardownSent stamps the teardownSentMsg send reports with gen, the
// teardownGen of the arm or commit that issued it, so the handler can drop a
// late answer from an earlier attempt (see model.teardownGen). Other
// messages pass through untouched; nil stays nil.
func tagTeardownSent(gen int, send tea.Cmd) tea.Cmd {
	if send == nil {
		return nil
	}
	return func() tea.Msg {
		msg := send()
		if s, ok := msg.(teardownSentMsg); ok {
			s.gen = gen
			return s
		}
		return msg
	}
}

// tagTeardownProbe stamps the teardownProbeMsg probe reports with gen, as
// tagTeardownSent does for the send. nil stays nil.
func tagTeardownProbe(gen int, probe tea.Cmd) tea.Cmd {
	if probe == nil {
		return nil
	}
	return func() tea.Msg {
		msg := probe()
		if p, ok := msg.(teardownProbeMsg); ok {
			p.gen = gen
			return p
		}
		return msg
	}
}

// wrapUpUnreadNote is the status-line reason for a wrap-up that was not typed
// because the claude pane could not be captured, or came back blank. It
// differs from the note for a send that failed ("wrap-up didn't submit"):
// here no key was sent at all.
const wrapUpUnreadNote = "can't read claude's screen; wrap-up not sent"

// teardownBlockedNote is the status-line reason for refusing to type the
// wrap-up into a session stopped on a blocking dialog.
func teardownBlockedNote(reason string) string {
	return "can't wrap up: " + blockedWhy(reason)
}

// wrapUpRefusal decides, from a fresh capture of the claude pane, whether the
// wrap-up may be typed into it: "" to go ahead, otherwise the abort note.
//
// teardownKey already refuses a session whose state is Blocked, but
// that state lags the screen by up to a poll (and by the quiet watch's own
// delay). sendPromptKeys ends in an Enter, and on the account dialog Enter
// confirms the selected row, by default "Exit Claude Code". A capture that
// failed refuses too, and so does a blank one (paneBlank), with a note of
// their own (wrapUpUnreadNote): nothing is typed into a pane that could not be
// read.
func wrapUpRefusal(capture string, captureOK bool) string {
	if !captureOK || paneBlank(capture) {
		return wrapUpUnreadNote
	}
	if accountDialogUp(capture) {
		return teardownBlockedNote(blockedAccount)
	}
	return ""
}

// exitBlockedNote is the status-line reason for not typing "/exit" onto an
// account dialog whose selection is not known to be "Exit Claude Code".
const exitBlockedNote = `can't exit: the account dialog isn't on "Exit Claude Code"`

// accountExitSelected reports whether a capture for which accountDialogUp
// holds has its one selection marker ("❯") on the "Exit Claude Code" row. No
// marker under the title, or more than one, is false.
func accountExitSelected(capture string) bool {
	lines := strings.Split(capture, "\n")
	marked, exit := 0, false
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "This session belongs to another") {
			break
		}
		if row, ok := strings.CutPrefix(line, "❯"); ok {
			marked++
			exit = strings.TrimSpace(row) == "Exit Claude Code"
		}
	}
	return marked == 1 && exit
}

// teardownSendCmd types text into the session's claude pane and submits it.
// It is the "/exit" send; the wrap-up goes through teardownWrapUpCmd. Both
// capture the pane first. On the account dialog the Enter confirms the
// selected row, so the "/exit" is typed there only while that row is "Exit
// Claude Code" (accountExitSelected) and is otherwise refused with
// exitBlockedNote.
//
// The pane is resolved here rather than cached on the model so it is always
// the pane whose transcript the head currently follows, even if the session
// rotated a moment ago.
//
// cancelled, when non-nil, is the commit's abort signal (model.endExitCancel,
// set by abortTeardown): read right before the Enter, so an esc during
// teardownKeyDelay submits nothing and the typed text is cleared again. nil
// submits unconditionally (the wrap-up).
//
// Every answer that says text was left typed (leftTyped) also goes to the
// warning log: the next Enter at the desk would submit it.
func teardownSendCmd(selfPane, paneDir, text string, cancelled *atomic.Bool) tea.Cmd {
	return warnLeftTyped(selfPane, text, teardownSend(selfPane, paneDir, text, false, cancelled))
}

// teardownWrapUpCmd is teardownSendCmd for the wrap-up command, which is
// stricter (see wrapUpRefusal): it is never typed onto the account dialog,
// whatever row is selected, nor into a pane whose capture failed or came back
// blank. It is never cancelled before its Enter.
func teardownWrapUpCmd(selfPane, paneDir, text string) tea.Cmd {
	return warnLeftTyped(selfPane, text, teardownSend(selfPane, paneDir, text, true, nil))
}

// warnLeftTyped wraps a send: an answer saying text was left typed also goes
// to the warning log.
func warnLeftTyped(selfPane, text string, send tea.Cmd) tea.Cmd {
	return func() tea.Msg {
		msg := send()
		if s, ok := msg.(teardownSentMsg); ok && s.leftTyped {
			warnLogf("teardown: %q may be left typed in claude's prompt (self=%s): %s", text, selfPane, s.note)
		}
		return msg
	}
}

// teardownSend is the send behind teardownSendCmd and teardownWrapUpCmd,
// before its left-typed warning. mustRead is the wrap-up's stricter check.
func teardownSend(selfPane, paneDir, text string, mustRead bool, cancelled *atomic.Bool) tea.Cmd {
	return func() tea.Msg {
		_, _, pane, ok := mappedTranscript(selfPane, paneDir)
		if !ok || pane == "" {
			// keepNote: for the desk's /exit, "no claude pane" says why
			// better than the Exiting handler's generic "claude didn't
			// exit" (as remoteExitCmd's does); the wrap-up's teardownSent
			// handler shows it as is either way.
			return teardownSentMsg{note: "no claude pane", keepNote: true}
		}
		// Its own deadline, like every tmux call here (see sendPromptKeys).
		ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		out, err := swTmux(ctx, "capture-pane", "-p", "-t", pane)
		cancel()
		if err == nil && paneBlank(out) {
			err = errPaneBlank // a blank pane is an unread one
		}
		if err != nil {
			teardownLogf("teardown: capture pane=%s failed: %v", pane, err)
		}
		switch {
		case mustRead:
			if note := wrapUpRefusal(out, err == nil); note != "" {
				return teardownSentMsg{note: note, blocked: err == nil}
			}
		case err != nil:
			// An unread pane does not stop the "/exit": it is typed without
			// the check, and the exit wait aborts if claude stays.
		case accountDialogUp(out) && !accountExitSelected(out):
			return teardownSentMsg{note: exitBlockedNote, blocked: true}
		}
		// A readable pane whose prompt is in vim NORMAL mode would run the
		// text as vim commands (teardownvim.go): press i first, or refuse.
		if err == nil {
			if note := teardownVimGate(pane); note != "" {
				return teardownSentMsg{note: note, keepNote: true, blocked: true}
			}
		}
		var beforeEnter func() bool
		if cancelled != nil {
			beforeEnter = func() bool { return !cancelled.Load() }
		}
		err = sendPromptKeys(pane, text, beforeEnter)
		if errors.Is(err, errPromptKeysCancelled) {
			// Cancelled at the desk during the key delay: the answer is
			// dropped (the phase moved on), but the typed text must not sit
			// there for the next Enter.
			teardownLogf("commit cancelled before the Enter on %s; clearing %q", pane, text)
			if err := clearUnsubmitted(pane, text); err != nil {
				return teardownSentMsg{note: text + " may be left typed in prompt", keepNote: true, leftTyped: true}
			}
			// tmux took the C-u; read the box back (after a settle, as
			// remoteExitSend does) before calling the text gone.
			if why := textLeftAfterClear(pane, text, clearCheckText); why != "" {
				teardownLogf("%q may be left in %s's prompt: %s", text, pane, why)
				return teardownSentMsg{note: text + " may be left typed in prompt", keepNote: true, leftTyped: true}
			}
			return teardownSentMsg{note: teardownSendCancelledNote, keepNote: true}
		}
		if err != nil {
			teardownLogf("typing %q into %s failed: %v", text, pane, err)
			// Typed but not submitted (a failed Enter), or partly typed (a
			// killed send-keys -l): don't leave it in the prompt for the next
			// Enter to run, and say so on the chip if that failed too.
			stage := promptKeysFailedAt(err)
			if stage == promptStageEnter || stage == promptStageText {
				// The desk's /exit comes this way too: name what was left.
				left := "wrap-up"
				if text == exitCommandText {
					left = exitCommandText
				}
				if err := clearUnsubmitted(pane, text); err != nil {
					return teardownSentMsg{note: left + " left typed in prompt", keepNote: true, leftTyped: true}
				}
				// tmux took the C-u; read the box back (after a settle, as
				// remoteExitSend does) before calling the text gone. A failed
				// Enter's send-keys may have timed out after delivering the
				// key, and the desk's send never read the box before it; the
				// C-u has by now erased any evidence of a delivered Enter in
				// any case. So an empty box here is not taken as submitted:
				// the note below says the Enter failed, and someone at the
				// pane sees whether claude went. A failed literal send may
				// have typed only part of the text, which a search for the
				// whole text would miss, so after one the box must read
				// empty (clearCheckEmpty).
				check := clearCheckText
				if stage == promptStageText {
					check = clearCheckEmpty
				}
				if why := textLeftAfterClear(pane, text, check); why != "" {
					teardownLogf("%q may be left in %s's prompt: %s", text, pane, why)
					return teardownSentMsg{note: left + " may be left typed in prompt", keepNote: true, leftTyped: true}
				}
			}
			if text == exitCommandText && stage == promptStageEnter {
				// The desk's /exit: "wrap-up didn't submit" would be wrong,
				// and the handler's generic "claude didn't exit" hides why.
				return teardownSentMsg{note: "couldn't submit /exit", keepNote: true}
			}
			if text == exitCommandText {
				// The C-u or the literal send failed (a partial /exit was
				// cleared): /exit was never typed, so neither "wrap-up didn't
				// submit" nor the handler's "claude didn't exit" fits.
				return teardownSentMsg{note: "couldn't type /exit", keepNote: true}
			}
			if stage == promptStageEnter {
				// Typed (and cleared again), but the Enter never went in.
				return teardownSentMsg{note: "wrap-up didn't submit"}
			}
			// The first C-u or the literal text failed (a partial text was
			// cleared): the wrap-up was never typed, so "didn't submit"
			// would point at the wrong step.
			return teardownSentMsg{note: "couldn't type wrap-up"}
		}
		// Success here means the keystrokes were delivered, NOT that claude
		// accepted them. The model separately watches the transcript for
		// evidence of a submitted prompt and aborts on teardownSubmitTimeout.
		return teardownSentMsg{pane: pane, sent: text}
	}
}

// teardownProbeCmd takes one ready-gate reading.
//
// workDir is the gate target captured when the teardown was armed
// (model.teardownWorkDir). That is normally the SESSION's working directory
// rather than the head process's own cwd — the head is normally launched in
// the main checkout even for sessions that work in a worktree — and the launch
// directory when the session's cwd is unknown or has left the launch repo (see
// captureTeardownTarget).
// checkClean selects the auto/non-worktree evidence (git cleanliness) instead
// of worktree-goneness; both run under the same deadline.
func teardownProbeCmd(workDir, mainCheckout string, checkClean bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		defer cancel()
		if checkClean {
			return teardownProbeMsg{cleanReason: gitCleanReason(ctx, workDir), checkedClean: true}
		}
		return teardownProbeMsg{worktreeGone: worktreeIsGone(ctx, workDir, mainCheckout)}
	}
}

// paneExited reports whether pane has left a listPanes listing — the one
// signal that the claude /exit was typed into is gone. claude runs as the
// pane's process (the launcher execs it), so with remain-on-exit off its exit
// closes the pane.
//
// It watches that one pane rather than asking whether any claude-looking pane
// is left, because the session holds other panes that look like one: the
// launcher's ops-hud pane runs as `node`, which claudePaneCandidates counts as
// a claude, so the any-candidate question never went false and every teardown
// in a launcher session timed out with the session still standing.
//
// An empty listing is a failed observation, not an exit — a live session
// always lists at least the head's own pane — and an empty pane means there
// is nothing to watch. Both report not-exited, so the exit wait times out
// rather than falling through to an irreversible kill-session.
func paneExited(listing, pane string) bool {
	if listing == "" || pane == "" {
		return false
	}
	for _, line := range strings.Split(listing, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == pane {
			return false
		}
	}
	return true
}

// claudeGoneCmd reports whether the claude in pane has exited, for the exit
// wait whose teardownGen is gen. See claudeLeft; outside tmux nothing is
// observable, so it reports not-gone.
func claudeGoneCmd(selfPane, pane string, gen int) tea.Cmd {
	return func() tea.Msg {
		if selfPane == "" {
			return claudeGoneMsg{gen: gen}
		}
		return claudeGoneMsg{gone: claudeLeft(listPanes(selfPane), selfPane, pane), gen: gen}
	}
}

// claudeLeft is paneExited, and no other pane in the session (the listing is
// the session's) runs claude: the kill that follows ends every pane, and it
// must never take a live claude with it. That is a claude started in the
// shell pane after the /exit, say. Only "claude" counts here, not the
// candidate rule's "node": a dev server in the shell pane is expected to go
// with its session, as it always has.
func claudeLeft(listing, selfPane, pane string) bool {
	if !paneExited(listing, pane) {
		return false
	}
	for _, line := range strings.Split(listing, "\n") {
		if f := strings.Fields(line); len(f) >= 3 && f[0] != selfPane && f[2] == "claude" {
			return false
		}
	}
	return true
}

// clientsOnSession parses `list-clients -F "#{client_name}\t#{session_id}"`
// output and returns the clients attached to session. Matched by session ID,
// not name, for the same reason killSessionArgs takes one: the clients being
// rescued here are exactly the ones the kill below is about to strand, so
// both calls must resolve the session identically.
func clientsOnSession(listing, session string) []string {
	var clients []string
	for _, line := range strings.Split(listing, "\n") {
		name, sess, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || name == "" || sess != session {
			continue
		}
		clients = append(clients, name)
	}
	return clients
}

// rescueSwitches is the ordered list of switch-client attempts that move
// client off a session about to be killed; the first that succeeds wins.
//
// The lobby comes first. tmux's `-l` (the client's last session) used to,
// on the theory that the client got here from the lobby — but the conductor
// ferries a client straight from one session to the next, so `-l` is the
// session before this one. When that is the session the user just deferred
// to get here, finishing this one dropped them back into it: the conductor's
// queue never chose it, tmux did. Landing on the lobby hands the choice back
// to the conductor, which dispatches from its queue (oldest waiting, never
// deferred) or parks there.
//
// `-l` stays as the fallback for a client with no lobby running. The "="
// match on the lobby is exact-name, same as bin/ondeck uses, so a project
// session merely prefixed "switchboard…" can't be selected by accident.
func rescueSwitches(client string) [][]string {
	return [][]string{
		{"switch-client", "-c", client, "-t", "=" + swLobbySession},
		{"switch-client", "-c", client, "-l"},
	}
}

// killSessionCmd ends the tmux session this pane lives in. On success it is
// the process's last act: the kill takes the head down with everything else,
// so it returns nothing and nothing is rendered afterwards. A failure (the
// session could not be looked up, kill-session failed, or the session still
// answers has-session afterwards) returns killFailedMsg. A has-session
// re-check that itself errors (tmux could not say either way) returns nil
// and leaves the result to the model's teardownKillTimeout.
//
// Before the kill, every client attached to the dying session is switched
// away — to the switchboard lobby first, then to tmux's per-client last
// session when no lobby is running (see rescueSwitches). Without this,
// tmux's default detach-on-destroy detaches the client, which closes the
// whole terminal window when that terminal exists only to run tmux. A
// client with nowhere to go (attached directly, no lobby running) still
// detaches exactly as before — every switch failing is not an error, it is
// the old behavior.
//
// nil when there is no pane to resolve a session from, so callers can append
// it unconditionally — the same contract as renameTabCmd. Every failure it
// returns, and a re-check it cannot settle, is written to the always-on
// warning log (warnLogf); a failed client rescue only goes to the debug log
// (teardownLogf).
func killSessionCmd(selfPane string) tea.Cmd {
	if selfPane == "" {
		return nil
	}
	return func() tea.Msg {
		// Each tmux call gets its own deadline, per teardownTmuxTimeout's
		// contract (see teardownSendCmd): one shared 2s window across the
		// lookup, a switch per client, and the kill could starve the kill —
		// the one call this command exists to make. Errors carry tmux's
		// stderr (tmuxError), so the logs say why a call failed.
		run := func(args ...string) error { return execRemoteTmux{}.run(args) }
		out, err := teardownTmuxOutput("display-message", "-p", "-t", selfPane, "#{session_id}")
		if err != nil {
			warnLogf("kill: looking up the session of %s failed: %v", selfPane, err)
			return killFailed(err)
		}
		session := strings.TrimSpace(out)
		args, ok := killSessionArgs(session)
		if !ok {
			warnLogf("kill: no session id for %s", selfPane)
			return killFailed(errors.New("no session id"))
		}

		// Rescue attached clients before the session under them disappears.
		// Best-effort throughout: a failed listing or switch must never hold
		// up the kill the user already confirmed.
		listing, listErr := teardownTmuxOutput("list-clients", "-F", "#{client_name}\t#{session_id}")
		if listErr != nil {
			teardownLogf("kill: listing clients to rescue from %s failed; killing anyway: %v", session, listErr)
		} else {
			for _, client := range clientsOnSession(listing, session) {
				for _, sw := range rescueSwitches(client) {
					err := run(sw...)
					if err == nil {
						break
					}
					teardownLogf("kill: rescuing client %s: %v", client, err)
				}
			}
		}

		if err := run(args...); err != nil {
			warnLogf("kill: kill-session %s failed: %v", session, err)
			return killFailed(err)
		}
		// kill-session exited 0. Normally the head is already going down
		// with its pane and this never runs to completion; if it does, a
		// session that still answers has-session was not killed (see
		// killSessionStillThere). A head that survives some other way (a
		// grouped session whose windows live on) is caught by the model's
		// teardownKillTimeout instead.
		standing, err := killSessionStillThere(session)
		if err != nil {
			// tmux could not say: not counted as gone, but not as a failure
			// either (the kill-session itself exited 0). The warning says so,
			// and the model's teardownKillTimeout decides: a head still
			// running then is aborted as failed.
			warnLogf("kill: has-session re-check for %s failed after a kill-session that exited 0; leaving it to the kill deadline: %v", session, err)
			return nil
		}
		if standing {
			warnLogf("kill: session %s still exists after kill-session", session)
			return killFailed(fmt.Errorf("session %s still exists after kill-session", session))
		}
		return nil
	}
}

// killSessionStillThere asks tmux whether session (an id, as killSessionCmd
// resolves it) still exists. has-session succeeding is standing; failing
// in a way hasSessionGone reads as gone is gone. Any other failure (a
// timeout, say) decides nothing and is returned as err, with standing false:
// tmux exits 1 for every failure alike, so only its message tells "gone"
// from "could not ask".
func killSessionStillThere(session string) (standing bool, err error) {
	err = (execRemoteTmux{}).run([]string{"has-session", "-t", session})
	if err == nil {
		return true, nil
	}
	if hasSessionGone(err.Error()) {
		return false, nil
	}
	return false, err
}

// hasSessionGone reports whether errText, a failed has-session's error
// (tmux's stderr included, see tmuxError), says the session is gone: tmux's
// "can't find session", "no server running", or "error connecting to"
// together with "No such file or directory" (the server's socket is missing:
// no server, so no session), all matched case-insensitively. Checked against
// tmux 3.8, a socket that does not exist (ENOENT) prints "error connecting
// to <socket> (No such file or directory)", and a socket file nothing
// listens on (ECONNREFUSED) prints "no server running on <socket>"; other
// versions may print "no server running" for both, and both forms are
// matched either way. TestHasSessionGoneAgainstRealTmux checks both read as
// gone on the installed tmux. The "No such file" match reads the C-locale
// strerror text: under a localized strerror it does not match, and the
// failure falls through to undecided (err returned), which is the safe
// side: a retry, never a record dropped. Any other "error connecting to"
// (Permission denied, too many open files, a resource temporarily
// unavailable) says nothing about the server, so it is not gone; nor is
// anything else (a timeout, an unexpected message).
func hasSessionGone(errText string) bool {
	msg := strings.ToLower(errText)
	return strings.Contains(msg, "can't find session") ||
		strings.Contains(msg, "no server running") ||
		(strings.Contains(msg, "error connecting to") &&
			strings.Contains(msg, "no such file or directory"))
}

// teardownTmuxOutput runs one tmux query under its own teardownTmuxTimeout and
// returns its stdout; a failure carries tmux's stderr (tmuxError).
func teardownTmuxOutput(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", args...).Output()
	if err != nil {
		var stderr []byte
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = ee.Stderr
		}
		return "", tmuxError(args, err, stderr)
	}
	return string(out), nil
}

// killFailedMsg reports a killSessionCmd that left the session standing. gen
// is the teardownGen of the commit whose kill this answers (set by
// tagKillFailed), so a late failure from an earlier commit is ignored. err
// is never nil: every path in killSessionCmd builds it with killFailed.
type killFailedMsg struct {
	err error
	gen int
}

// killFailed is the killFailedMsg for err, with a sentinel standing in for a
// nil err, so the message's "err is never nil" holds whatever a caller
// passes.
func killFailed(err error) killFailedMsg {
	if err == nil {
		err = errKillFailedUnknown
	}
	return killFailedMsg{err: err}
}

// errKillFailedUnknown is killFailed's stand-in for a failure reported
// without an error.
var errKillFailedUnknown = errors.New("kill failed for an unknown reason")

// tagKillFailed stamps the killFailedMsg kill reports with gen, as
// tagTeardownSent does for the send. nil stays nil.
func tagKillFailed(gen int, kill tea.Cmd) tea.Cmd {
	if kill == nil {
		return nil
	}
	return func() tea.Msg {
		msg := kill()
		if k, ok := msg.(killFailedMsg); ok {
			k.gen = gen
			return k
		}
		return msg
	}
}
