package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/progress"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Styles
var (
	// None of the pane's styles set a Background: the head inherits the
	// terminal's own, so it reads correctly under both light and dark themes
	// without having to detect which is in use. A hardcoded background also
	// can't survive this layout — the state emoji, every progress bar, and the
	// bold label are each rendered as their own styled fragment ending in a
	// background reset, so an outer Background(...) only paints the gaps
	// between them and the trailing width pad. That banding was invisible
	// against a dark terminal and glaring against a light one.
	//
	// Foregrounds follow suit: the status line takes the terminal's default
	// foreground (the most prominent thing in the pane, legible either way),
	// and the prompt rows use a mid-gray that clears ~4:1 contrast against
	// both white and near-black. The label keeps its emphasis through weight
	// rather than a brighter gray, since "brighter" flips meaning with theme.
	statusbarStyle = lipgloss.NewStyle()

	promptStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#808080"))

	promptLabelStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#808080")).
				Bold(true)

	// promptEmphasisStyle lifts the subject row — the topic, or the first
	// prompt when there is no summary — out of the gray so it reads as the
	// point of what the session is doing, with `now` staying gray as the
	// commentary under it. It sets NO Foreground for the same reason the rest
	// of this block doesn't: the terminal's default foreground is the most
	// prominent color available whichever theme is in use, arriving as near
	// white on a dark background and near black on a light one. A literal
	// white here would emphasize the row on one theme and erase it on the
	// other.
	promptEmphasisStyle = lipgloss.NewStyle().Bold(true)
)

type tickMsg time.Time

// summaryCallTimeout is the OUTER bound on a whole summarize() command — the
// SDK's per-request summaryRequestTimeout plus its one retry, plus request
// setup — not a second copy of the per-request timeout.
const summaryCallTimeout = 30 * time.Second

// summaryRetryFloor paces self-initiated retry calls. It is deliberately
// separate from summary.min_interval: that floor is user-configurable and 0
// is documented as "edges only guarded by the in-flight flag", which is safe
// for edge-driven calls (edges are turn-bounded) but would make retries fire
// every poll — a billable call per second against an API that just failed.
const summaryRetryFloor = 30 * time.Second

// summaryGrowthMin is how many new content events must land before a pane with
// no summary fires a call off transcript growth alone (see
// shouldSummarizeFromGrowth). Small on purpose: the point is to describe a long
// turn while it runs, and the 30s floor — not this count — is what paces the
// calls. It exists only so a transcript that gained a stray line is not called
// grown, since a call over one more event can only fail the way the last one did.
const summaryGrowthMin = 3

// summarizerAcquireFloor / summarizerAcquireMax pace and cap re-attempts at
// constructing the summarizer after a keyless startup. Each attempt against a
// writerless FIFO parks up to 2 goroutines for the life of the process (see
// readEnvFileValue), so attempts cannot be unbounded: 120 attempts a minute
// apart covers a two-hour lock at a worst case of ~240 parked goroutines,
// after which the feature stays off until the head restarts.
const (
	summarizerAcquireFloor = time.Minute
	summarizerAcquireMax   = 120
)

type summaryMsg struct {
	// gen is the model's summaryGen at the moment the call was issued. The
	// session can rotate while a call is in flight, and a summary computed
	// over the old session's events says nothing about the new one; Update
	// drops a message whose gen no longer matches.
	gen     int
	summary Summary
	err     error
	at      time.Time
}

// summarizerMsg is the completion of one lazy acquisition attempt. s is nil
// when the key still could not be read.
type summarizerMsg struct {
	s  *Summarizer
	at time.Time
}

type model struct {
	// Config
	jsonlPath string
	// sessionID is "" in waiting mode: the project had no transcript at
	// startup (see waitingTranscript) and the head is waiting for the first
	// one to appear. switchSession sets it when rotation adopts a real file.
	sessionID string

	// superseded maps a session id to the id its transcript says it
	// continued in (see continuation.go). Kept across rotations: after the
	// head follows a park, the pane map still names the old file, and only
	// this memory stops the next poll rotating straight back.
	superseded map[string]string

	// waitingSince anchors StateWaiting's duration and publish timestamp — a
	// fixed instant, so maybePublishState's anchored-Since guard publishes
	// the waiting state once, not every tick. Zero outside waiting mode.
	waitingSince time.Time

	// followActive makes the monitor re-bind to the most-recently-active
	// .jsonl in the project dir each poll, so it follows a session that
	// rotates underneath it (new session, /clear, resume, compaction).
	// Disabled when an explicit --session was given (the user pinned it).
	followActive bool

	// selfPane/paneDir drive pane-accurate binding: when running inside
	// tmux, each poll prefers the transcript the SessionStart/
	// UserPromptSubmit hook recorded for the sibling claude pane over the
	// MRA glob. The glob cross-binds when two envs share a repo and goes
	// permanently stale when claude runs in a worktree (transcripts land
	// in a different encoded project dir).
	selfPane string
	paneDir  string

	// askDir is where the ask hook drops pending-AskUserQuestion
	// markers. Tests point it at a temp dir; "" disables the override.
	askDir string

	// permit tracks whether the claude pane has confirmed the permission
	// dialog the hook's marker (same dir) announced — see permit.go.
	permit permitWatch
	// quiet watches the pane for a dialog no hook announced, while the
	// transcript is still and the state says busy — or Idle with the trail
	// the account dialog leaves (permit.go, blocked.go). quietArmed and
	// quietLast are the inputs recompute saw, after askOverride and before
	// the permit and quiet overrides.
	quiet      quietWatch
	quietArmed bool
	quietLast  time.Time
	// trust tracks whether the claude pane is showing the folder trust
	// dialog, which blocks a session before any hook or transcript exists —
	// see trust.go. claudeUnmapped is the poll's half of its gate: a claude
	// pane was seen and the hook has written no map for it.
	trust          trustWatch
	claudeUnmapped bool

	// publishedState is the last @claudemux_state value pushed to tmux, so the
	// poll loop republishes only on change — one subprocess per transition,
	// not per tick.
	publishedState string

	// Reboot-restore heartbeat (headrecord.go). recordName is the tmux
	// session name the last record was written under — what teardown
	// deletes. lastRecordAt/lastRecordState drive recordDue.
	recordName      string
	lastRecordAt    time.Time
	lastRecordState string
	lastRecordDefer string
	// recordRetry makes recordDue true for one more write. Set on these
	// paths: abortKillFailed on an explicit kill failure (not its deadline
	// path), whose own write may fail without a message; the recordRetryMsg
	// handler, for a deadline abort whose session lookup or has-session
	// check failed (writeRecordIfSessionStandsCmd); and the late
	// killFailedMsg path, a kill failing after its deadline abort. A
	// deadline-abort rewrite whose has-session check finds the session
	// standing does not set it: that write has no retry
	// of its own (a head that survives rewrites it at its next heartbeat).
	// It buys one immediate retry, by the next poll, rather than waiting out
	// sessionRecordInterval. It is one-shot, not "until a write lands": the
	// poll clears it as it issues that retry (and a recordWrittenMsg clears
	// it if the rewrite landed first), so a retry that fails too falls back
	// to the normal heartbeat cadence.
	recordRetry bool

	// publishedSince is the Since of the last publish. Paired with
	// publishedState in maybePublishState's guard so a value-identical
	// transition with a new anchored Since (Idle -> busy blip -> Idle)
	// still republishes @claudemux_state_since.
	publishedSince time.Time
	// publishedStay is the #stay mark of the last state publish (see
	// stayMarkerOption), part of the same guard.
	publishedStay bool
	// publishedClosing is the last @claudemux_closing value pushed to tmux
	// (closingPublishValue), "" when the option is unset.
	publishedClosing string

	// publishedContext/-Summary/-Prompt/-Model are the last-published info
	// option values (context as integer percent; -1 = never published, since 0
	// is a legal percent). Same publish-on-change contract as publishedState.
	publishedContext int
	publishedSummary string
	publishedPrompt  string
	publishedModel   string
	// publishedPR is the last @claudemux_pr value published. It starts ""
	// like the option itself, so a session that never links a PR publishes
	// nothing.
	publishedPR string

	// prStatuses is the last status fetched for each linked PR, keyed
	// "owner/repo#N" (see prstatus.go). Its HeadRef decides which linked PR
	// the session owns (currentPR); the owned PR's entry colours the chip, and
	// is looked up by that PR's own key, so a session that moves to a second
	// PR never shows the first one's status against the new number. Replaced,
	// never written into (withPRStatus).
	prStatuses map[string]PRStatus

	// sessionCwd is the latest cwd the *main* session recorded in its
	// transcript (last non-sidechain entry's cwd), recomputed from the event
	// ring each poll. It — not tmux's pane cwd — drives the worktree chip: the
	// claude process never chdir's when the agent enters a worktree (the
	// EnterWorktree/ExitWorktree and cd-in-a-tool paths all leave the OS
	// process where it launched), so tmux's pane_current_path stays pinned to
	// the base repo, while the transcript's cwd faithfully tracks every move
	// in and out. Subagent sidechains are excluded so a Task running off in
	// its own worktree doesn't hijack the head's chip.
	sessionCwd string

	// sessionBranch is the branch the *main* session last recorded. Derived
	// the same way as sessionCwd and from the same transcript entries — see
	// lastGitBranch.
	sessionBranch string

	// cmdWorktree is the worktree the session is driving *at arm's length* —
	// its cwd stays in the main repo while its commands reach into a linked
	// worktree by explicit path (git -C <wt>, cd <wt> && …, container names).
	// Recomputed each poll from the recent command window; "" when no single
	// worktree dominates. Only consulted when sessionCwd itself isn't a
	// worktree (see worktreeChip).
	cmdWorktree string

	// worktreeTab is the tab label derived from the worktree this session
	// created for itself — its name with dashes turned back into spaces. Set
	// only when the head OBSERVES the session move from outside a worktree into
	// one, which is the signature of the worktree hook having worked
	// and therefore of a task-derived name. A session already in a worktree at
	// startup is left alone: its name predates this feature (or was made by
	// hand), and rendering "lovely wandering lovelace" as the tab would be
	// strictly worse than the Haiku label it would replace.
	//
	// sawNonWorktreeCwd records that the session was once observed OUTSIDE a
	// worktree, which is the first half of that transition.
	worktreeTab       string
	sawNonWorktreeCwd bool

	// tabHaikuWins latches on the first time the summarizer REPLACES an
	// established topic, handing the tab to Haiku's label permanently. It
	// reuses the summary prompt's own stability rule ("KEEP IT VERBATIM unless
	// the human has genuinely changed goals") as the "materially different"
	// test, rather than inventing a string-similarity metric. A first summary
	// establishing a topic is not a change.
	tabHaikuWins bool
	// lastTopic is the topic tabHaikuWins compares against.
	lastTopic string

	// Persistent state
	reader    *EventReader
	allEvents []Event // bounded ring (cap 1000)
	// bg holds background tasks this session launched and has not seen finish.
	// Accumulated from new events as they arrive — see bgTracker for why it
	// cannot be recomputed from allEvents.
	bg bgTracker
	// rateLimitsPath is the 5h/wk cache this head reads: ours
	// (~/.claude/claudemux/rate-limits.json), abtop's file as the migration
	// fallback while ours does not exist yet, or ONDECK_RATE_LIMITS_PATH.
	// Re-resolved on every tick while it holds the fallback — see
	// refreshedRateLimitsPath.
	rateLimitsPath  string
	claudeConfigDir string // CLAUDE_CONFIG_DIR of this pane's account; "" = ~/.claude
	usageCachePath  string // ~/.claude/claudemux/usage.json or override
	// account / accountColor label the meters line with this head's Claude
	// account. Both are empty unless more than one account is configured, so
	// single mode renders exactly as before.
	account      string
	accountColor string
	// accountLabel is the account's display label (Label), drawn in the badge
	// in place of account, which stays the key everything else uses.
	accountLabel string
	pctSamples   []pctSample // 5h-window snapshots over time, for burn-rate

	// Latest snapshot
	state       State
	modelName   string
	contextPct  float64
	firstPrompt string
	lastPrompt  string
	// lastTyped is the newest prompt from a real `user` turn — see
	// lastTypedPrompt. The teardown watch reads it and statepub.go publishes
	// it as the pane's prompt option; the head's own display uses lastPrompt.
	lastTyped string
	// lastTypedPeer marks lastTyped as a peer session's message rather than
	// something typed into this pane.
	lastTypedPeer bool
	// lastWrapSkill is the tool_use id of the newest main-chain Skill call
	// that runs the wrap-up command — see lastWrapUpSkill. A second arming
	// signal beside lastTyped, read on its edge the same way.
	lastWrapSkill string
	// turnStays is whether the current turn asked the conductor to leave
	// the human here (a #stay prompt, a "Chat about this" answer or a `!`
	// command) — see turnStays in staymark.go. Published with the state.
	turnStays bool
	// stayArm is the switcher's armed stay for this head (stayarm.go), as
	// the last poll read it and settleStayArm moved it on.
	stayArm stayArm
	summary Summary
	// firstReply is the reader's FirstReply, the summarizer's second anchor
	// line beside firstPrompt.
	firstReply string
	// carriedTopic is the topic this session's previous head published in its
	// session record, read once at startup. It stands in as prevTopic until
	// this head lands a summary of its own, so a head restart (binwatch
	// restarts every head on `go install`) does not ask the model to name
	// the session from scratch off whatever step it is in right now.
	carriedTopic string
	rateLimits   RateLimits
	rateOK       bool
	// modelWindows are the per-model weekly limits from the usage cache. Empty
	// whenever the pull path is unavailable or broken, which must never affect
	// the 5h/wk gauges above.
	modelWindows    []ModelWindow
	credits         PrepaidCredits
	creditsLoading  bool
	creditCheckedAt time.Time
	// usageQuietUntil suspends the SPAWN half of the usage loop until the
	// given time, after an answer that could produce nothing to render: a
	// rate_limits_available:false verdict this pane fetched itself (API key,
	// Bedrock, Vertex, missing profile scope) or a plan with no model-scoped
	// window at all. The cache half keeps running throughout, so rows another
	// pane fetches still appear here, and the window expires so a `claude
	// login` or a plan that gains a model window recovers without a restart.
	// See usageMaySpawn.
	usageQuietUntil time.Time
	// conductRaw is the last-read @claudemux_conducting value, parsed at
	// render time (not poll time) so its heartbeat keeps decaying against the
	// clock even if polls stall — see conductChip.
	conductRaw string
	// deferMark is the last good read of this session's defer: the
	// @claudemux_defer value (Raw, "1" or "wait" when deferred), the blocker
	// typed for it (Reason, shown in the chip) and the link to the session it
	// waits on. A failed read keeps the previous mark rather than zeroing it.
	// Unlike conductRaw there is no pending/optimistic layer for it — see the
	// defer-toggle brief: a one-poll lag on the chip is fine.
	deferMark deferMark
	// fleet/fleetOK are the last poll's session listing, which the defer
	// watcher judges the blocker from. fleetOK false means the listing failed
	// and must never be read as the blocker being gone.
	fleet   []fleetRow
	fleetOK bool
	// asleep is the last poll's sleep records: a sleeping blocker holds.
	asleep sleepingSet
	// deferWatch is the grace-period machine for a linked defer (deferwatch.go).
	deferWatch deferWatch
	// events reads the named-event log for event defers; nil when the log's
	// path could not be resolved, which holds every event defer.
	events *eventLogReader
	// deferAutoNudge is defer.auto_nudge: whether a release also types a
	// prompt into the claude pane. The clear itself always happens.
	deferAutoNudge bool
	// deferRelease is the release in flight (watchClear or watchClearNudge),
	// watchNone when there is none. While one is in flight the watcher is not
	// stepped, so a mark that still reads set from a poll racing the clear
	// cannot release twice; a poll that reads the mark unset ends it.
	deferRelease deferWatchAction
	// deferNudgeSpent records that a release for the current defer already
	// tried the nudge but failed to clear the mark. The retry clears without
	// typing the prompt again. Forgotten once a poll reads the mark unset.
	deferNudgeSpent bool
	// deferDoneNote says which blocker finished or closed, shown in the defer
	// chip slot from the release until this session's next turn starts.
	deferDoneNote string
	// deferPrompting means `d` or `D` is collecting a blocker: the defer chip
	// slot shows deferInput with a cursor, and every key is routed to the
	// prompt until enter (defer with it) or esc (leave the mark alone). `D`
	// seeds deferInput with the recorded blocker; `d` always starts empty.
	deferPrompting bool
	deferInput     string
	// deferClearing turns that prompt around: `d` on a deferred session asks
	// what unblocked it rather than for a blocker, and enter clears the defer
	// and tells the session. deferWas is the blocker recorded when it opened,
	// kept because the poll may refresh deferMark.Reason while the user types.
	deferClearing bool
	deferWas      string
	// eventNote is the new-event hint (newEventHint) after enter defers on an
	// event nobody has emitted yet. The chip slot shows it ahead of the chip
	// until the next key, so it outlives the poll that reads the new mark,
	// but only while the defer still waits on eventNoteName: once the event
	// fires and the defer is released, the hint would tell the user to do
	// what already happened, and hide the done note.
	eventNote, eventNoteName string
	// undeferNote means the last undefer's message could not be typed into
	// claude's prompt, so the session is still deferred; the chip says so
	// until the next key.
	undeferNote bool
	// deferComplete is the prompt's Tab cycle (defercomplete.go).
	// deferEditValue is the mark `D` found when it opened on a deferred
	// session, "" for a new defer: enter keeps that value, and the link
	// unless the text names a new one.
	deferComplete  deferCompleter
	deferEditValue string
	// deferSleeping turns the blocker prompt into the sleep prompt (`s`/`S`):
	// enter defers and shuts the session down. sleepWait keeps a WAIT mark's
	// wait flag across `S`. sleepNote is the refusal or failure shown on the
	// chip line until the next key.
	deferSleeping bool
	sleepWait     bool
	sleepNote     string
	// conductPendingMode holds the mode this head's space key just asked the
	// lobby for, shown in place of conductRaw until a poll confirms it or
	// conductPendingUntil passes. Without it the chip would answer a keypress
	// only after this head's poll AND the lobby's — up to two beats of looking
	// broken — and would flicker back in between, since a poll already in
	// flight when space was pressed still carries the pre-toggle value.
	conductPendingMode  string
	conductPendingUntil time.Time

	// UI
	lastUpdate  time.Time
	width       int
	height      int
	ready       bool
	helpVisible bool
	helpOffset  int
	polling     bool
	summarizer  *Summarizer
	// summaryCfg is kept so a keyless startup can retry summarizer
	// construction later (see shouldAcquireSummarizer): the common cause is a
	// locked 1Password FIFO at launch, which unlocks minutes later.
	summaryCfg         SummaryConfig
	acquiringKey       bool
	keyAttempts        int
	lastKeyAttemptAt   time.Time
	minSummaryInterval time.Duration
	tabTitle           bool
	// showLast/showFirst are head.show_last / head.show_first: the raw-prompt
	// context rows drawn under the summary pair. bin/ondeck sizes the pane
	// from the same two values (HeadConfig.Rows), so a row turned on here has
	// the height to render in — but View still sizes to the pane it actually
	// has, since nothing stops a user resizing it by hand.
	showLast  bool
	showFirst bool
	// tabPinned holds the window name and the session's project colors at
	// their launch-time values, suppressing the summary-driven rename until
	// it is toggled off. Deliberately not persisted: a head restart already
	// re-renders the session's identity from scratch, and a pin that outlived
	// the process would be a setting rather than a gesture.
	tabPinned bool
	// restart records that the user asked for a re-exec rather than a quit.
	// The TUI exits either way — main reads this once p.Run() has returned and
	// restored the terminal, then replaces the process. See restartSelf.
	restart bool
	// launchBin is the on-disk binary this process started as; each tick
	// compares it against the file so a rebuilt head re-execs itself — the
	// R key's job, without waiting for a human to remember. launchBinOK
	// false (stamping failed) disables the feature for this process.
	launchBin   binStamp
	launchBinOK bool
	// Teardown state: `x` wraps the session up and kills its tmux session.
	// See teardown.go. Like tabPinned, this is deliberately not persisted —
	// an armed kill that survived a head restart would be a trap.
	teardown teardownPhase
	// teardownCmdText is teardown.command from config, typed into the claude
	// pane on the first press. Empty means skip that step entirely.
	teardownCmdText string
	// teardownAt stamps the current phase, so the submit and exit deadlines
	// measure from the transition rather than from process start.
	teardownAt time.Time
	// teardownPrompt is lastTyped as it stood when the wrap-up was sent. A
	// change in lastTyped is one of the two signals that the keystrokes
	// actually reached claude (the other is the session going busy).
	//
	// lastTyped rather than lastPrompt because the wrap-up is a bare slash
	// command, and those are shadowed out of lastPrompt within the same poll
	// batch — see lastTypedPrompt. Against lastPrompt this signal could never
	// fire for a `/done`, leaving the busy edge to carry the whole burden.
	teardownPrompt    string
	teardownSubmitted bool
	// teardownArmedBusy records that claude was already mid-turn when the
	// teardown was armed. Without it, "claude is busy" would certify a
	// submission that never happened — the busy state predates the keystrokes.
	// Cleared as soon as the turn ends, so a LATER busy edge still counts.
	teardownArmedBusy bool
	// teardownBlocked records that the turn ended with the worktree still
	// standing — a wrap-up that bailed. It drives the status chip; the gate
	// simply stays shut.
	teardownBlocked bool
	// teardownBlockReason is why an auto-armed non-worktree gate is shut
	// ("dirty tree", "unpushed", ...). Rendered beside the blocked chip with
	// the target directory's name appended (teardownChipText); empty for
	// worktree blocks, whose reason is always the same (the
	// worktree still exists).
	teardownBlockReason string
	teardownProbing     bool
	// teardownKillEscAt stamps the last esc pressed while the kill was in
	// flight, which it cannot stop: for teardownNoteTTL the Exiting chip says
	// so (teardownChipText) rather than leaving the key unanswered.
	teardownKillEscAt time.Time
	// teardownKillAt stamps the start of the kill, set only when a kill was
	// actually issued (zero otherwise); non-zero is the kill in flight (see
	// killing). A kill still unresolved teardownKillTimeout later aborts as a
	// failed kill (see abortKillFailed): kill-session can exit 0 and leave the
	// head standing (a grouped session whose windows live on), and without a
	// deadline the head would sit in Exiting forever, publishing no verdict
	// and refusing every later request as "already exiting".
	teardownKillAt time.Time
	// teardownExitPane is the pane /exit was typed into, reported by its
	// teardownSentMsg. The exit wait watches this pane and no other (see
	// paneExited); until it is known there is nothing to probe.
	teardownExitPane string
	// teardownSentUnverified records that the current exit's send answered
	// success flagged unverified (teardownSentMsg.unverified): its Enter's
	// send-keys failed and nothing confirmed it landed, so /exit may still
	// sit typed. Only the remote send produces one. While it is set any
	// abort out of the exit wait says /exit may be left typed, on the
	// phone's verdict and on the chip (abortTeardown); one that times out
	// also checks the prompt and clears it if it still holds /exit
	// (clearUnverifiedExitCmd). Reset with the other per-attempt fields, by
	// the commit and the abort, and when claude is seen gone (the /exit
	// landed).
	teardownSentUnverified bool
	// teardownEscaped records that the current exit's send answered success
	// after its Escape closed claude's dialog (teardownSentMsg.dialogClosed
	// on a success): a permission prompt was rejected or a question
	// dismissed. While it is set a remote abort out of the exit wait says
	// "dialog closed, then " ahead of its reason, on the phone's verdict, on
	// the chip and in its warning line (abortTeardownWith); a timeout's
	// clear of an unverified /exit keeps it on the chip note that replaces
	// the abort's (unverifiedExitClearedMsg.escaped). Reset with
	// teardownSentUnverified: by the commit and the abort, and when claude
	// is seen gone.
	teardownEscaped bool
	// teardownLate: the exit wait ran past teardownExitTimeout after a send
	// that is known to have submitted /exit (a teardownExitPane, not
	// unverified), and is still waiting. claude can take that long to go
	// (its SessionEnd hooks run first: about 30s was seen 2026-12-17), and
	// giving up then left the session standing with a head and no claude.
	// The wait now goes on, with the chip saying "still closing", until
	// claude leaves its pane (the session closes as usual), esc at the
	// status pane, or new work in the session (a prompt; a rotation, which
	// switchSession aborts on). Nothing is published to the phone at the
	// timeout: an abort later publishes its own reason, a close needs none.
	// Reset by the commit and the abort.
	teardownLate bool
	// teardownProbeAt stamps the last ready-gate probe that was issued, so a
	// blocked teardown can back off to teardownBlockedProbeInterval instead of
	// forking git every second for as long as it sits on screen.
	teardownProbeAt time.Time
	// teardownAuto records that this teardown was armed by the head itself,
	// off a wrap-up command the user typed into the claude pane, rather than
	// by an `x` press. It only drives the status chip — every transition out
	// of teardownSent is identical for both paths — but the chip must say so:
	// `x` becoming live is otherwise unannounced for a user who never pressed
	// anything.
	teardownAuto bool
	// teardownWorkDir / teardownInWorktree are the ready gate's target,
	// captured from the SESSION's cwd when `x` first arms a teardown — not
	// from workDir below. The head process is started by bin/ondeck with
	// `-c "$work_dir"` (the main checkout) while `claude --worktree` chdirs
	// itself into .claude/worktrees/<name>, so for every worktree session the
	// head's own cwd is the wrong directory to watch: it is never deleted, and
	// worktreeNameForCwd on it is "". sessionCwd is the directory the wrap-up
	// will actually remove (it is what drives the worktree chip, for the same
	// reason). Captured at ARM time rather than per probe because by the time
	// the gate is being evaluated the wrap-up may already have deleted the
	// directory — and once claude exits, sessionCwd stops being refreshed.
	// The one case where workDir wins over a known sessionCwd is a cwd that
	// has left the launch repo altogether — see captureTeardownTarget.
	teardownWorkDir    string
	teardownInWorktree bool
	// teardownNote is the reason the last teardown aborted, shown for
	// teardownNoteTTL and then dropped.
	teardownNote   string
	teardownNoteAt time.Time
	// teardownNoteLeftTyped marks teardownNote as carrying a "left typed in
	// prompt" warning (a leftTyped send answer), held alone in
	// teardownNoteWarning: setTeardownNote, which every remote refusal's note
	// (the "already exiting" one included) goes through, and abortTeardown
	// show the warning followed by only their own note, rather than replacing
	// it, while it is within teardownNoteTTL. A remote commit keeps it; a
	// send's success answer (its C-u ran) clears it.
	teardownNoteLeftTyped bool
	teardownNoteWarning   string
	// endRequestSeen is the last remote end request this head consumed
	// (handleEndRequest), raw. The unset it issues lands asynchronously, so
	// the next poll can still read the same value; this is what stops it
	// being judged twice.
	endRequestSeen string
	// endRemoteAt is the stamp of the remote end request whose commit is in
	// flight (teardownExiting reached through handleEndRequest), zero when
	// the exit in flight, if any, came from the keys. An abort of that exit
	// is published back to the phone as a failed verdict keyed by it (see
	// abortTeardown, endResultOption).
	endRemoteAt time.Time
	// endExitCancel is the in-flight exit's cancel signal (the desk's or the
	// remote's), nil when none: remoteExitCmd checks it before the Escape,
	// before typing /exit, and again before the Enter, teardownSendCmd before
	// the Enter, and abortTeardown sets it, so an esc at the pane (or a
	// rotation) while the send is still settling types nothing (or clears
	// what it typed). A pointer because the model is
	// copied by value on every Update; the cmd and the model must share one
	// flag.
	endExitCancel *atomic.Bool
	// teardownGen counts teardown arms and exit commits. newModel starts it
	// at 1, so gen 0 (an untagged message) is never current, and every arm
	// (x, the auto-arm, a reopen, a direct arm) and every commit bumps it.
	// Every send and probe they issue is tagged with it (tagTeardownSent,
	// tagTeardownProbe, tagKillFailed), and the handlers drop an answer
	// whose gen is not the current one: a late answer from a cancelled
	// attempt must not be read as the current attempt's, even when that
	// attempt is in the same phase.
	teardownGen int
	// endResults are endResultOption values queued this Update, written by
	// Update's flush after the step that queued them returns. Only Update
	// flushes them: a path that calls update directly (a test) leaves them
	// queued.
	endResults []string
	// startedAt is when this head was constructed. An end request stamped
	// before it was written for a previous head of this session (left behind
	// by a restart) and must never end the session the user has since resumed.
	startedAt time.Time
	// claudeRestartArmed is the `c` ladder: armed by one press, committed by
	// `c` (resume) or `n` (new session), cancelled by esc. See claudereboot.go.
	// Not persisted across a head restart, for the same reason teardown isn't.
	claudeRestartArmed bool
	// claudeRestartNote / claudeRestartNoteAt are the last respawn's outcome,
	// shown on the chip for teardownNoteTTL.
	claudeRestartNote   string
	claudeRestartNoteAt time.Time
	// claudeRestartBusy: a fired restart has not reported back yet. `c` does
	// not arm meanwhile, so a second press cannot split a second claude
	// before the first restart's pane id reaches claudePane.
	claudeRestartBusy bool
	// shellSplitSize is how wide `t` opens its shell pane, resolved once at
	// startup (see shellSplitSize). shellSplitNote / shellSplitNoteAt are a
	// failed split's reason, shown on the chip for teardownNoteTTL.
	shellSplitSize   string
	shellSplitNote   string
	shellSplitNoteAt time.Time
	// claudePane is the claude pane the poll last saw, kept after the pane
	// stops being listed: a claude that exited leaves a dead pane behind that
	// listPanes filters out but that a restart still needs to respawn into.
	// After a clean exit it names a pane tmux has already removed; it still
	// marks that a claude ran here (claudeGoneFrom), and restartClaudeCmd
	// asks tmux whether the pane exists before using it. A restart that
	// started claude sets it too (claudeRestartMsg.pane).
	claudePane string
	// claudeGone: the last poll's tmux read succeeded, found no live claude
	// pane in this session, and a claude had run here (see claudeGoneFrom).
	// The chip then says so and offers `c`. A poll whose read failed leaves
	// it as it was, and so does one that started before the last successful
	// restart (restartGen).
	claudeGone bool
	// restartGen counts restarts that started claude in a pane. Each poll
	// carries the value it started with (claudePollOut.restartGen); one that
	// started before a restart read tmux before claude was there, and its
	// claudeGone would flash "no claude pane" over a claude that is starting.
	// A poll started after it reads a snapshot taken after the split or
	// respawn (both call noteTmuxWrite), so no wall-clock window is needed.
	restartGen int
	// launchRec is the launch record the head has observed (command, cwd,
	// session): read from the head's own pane at startup and refreshed by
	// the poll while it follows a live claude with a transcript; it is what
	// `c` relaunches from when tmux removed the claude pane. launchRecPane is
	// what the head pane holds, which lags launchRec after a write tmux
	// refused until the poll's retry lands (mirrorLaunchRecord).
	// launchRecUnread: the startup read of the pane failed, so the poll
	// re-reads it while the record is still empty (seedLaunchState). See
	// clauderecreate.go.
	launchRec       launchRecord
	launchRecPane   launchRecord
	launchRecUnread bool
	// claudePaneUnfound: the startup search for the pane carrying claude's
	// command (findClaudePane) got no answer from tmux, so the poll searches
	// again while the head still has no claude pane (seedLaunchState).
	claudePaneUnfound bool
	// cmdMissPane is the claude pane whose command the poll could not
	// recover, so it does not ask again until the pane changes (see
	// mirrorLaunchRecord).
	cmdMissPane string
	// launchLayout is the launcher's launch.layout, normalised
	// (launchLayoutOf); launchShellSize its shell size, "" for the layout's
	// default — of the two, only the shell size has a project override. A
	// recreated claude pane goes back where the layout had it.
	launchLayout    launchLayout
	launchShellSize string
	// headRows is the head's configured height (HeadConfig.Rows, the same
	// value the launcher sized its pane to); a recreate gives the head back
	// these rows. 0 when unknown (a model not built by newModel).
	headRows int

	// workDir is the head process's OWN launch directory with symlinks
	// resolved — which is NOT necessarily where the session is working (see
	// teardownWorkDir above). It is captured at startup because the wrap-up
	// command may delete it out from under this process: once it is gone
	// os.Getwd() fails, so it cannot be re-derived at the moment it is needed.
	// It serves as the fallback gate target when no sessionCwd has been
	// observed yet or the session's cwd has left the launch repo (see
	// captureTeardownTarget), and as the directory `r` resets the tab from.
	//
	// mainCheckout is captured at startup for the same reason — there is no
	// valid cwd left to run git from. It needs no session-cwd equivalent:
	// captureTeardownTarget drops a session cwd that git places in another
	// repository or in none, so this is normally still the right place to run
	// `git worktree list`. That is not a guarantee: a cwd git could not place
	// at arm time, or a worktree that had already vanished, is kept without
	// being confirmed as this repo's (see cwdLeftLaunchRepo, which also uses
	// this field to identify the launch repo).
	//
	// inWorktree describes workDir, and is likewise only the gate's fallback.
	workDir      string
	mainCheckout string
	inWorktree   bool

	// projectEmoji and projectName are workDir's config `emoji:` and `name:`,
	// read once at startup: like the color, they come from a file that does not
	// change under a running session. projectEmoji is "" when none is declared
	// or the value is rejected (see validProjectEmoji).
	projectEmoji string
	// projectDescription is the config's `description:`, published once at
	// start as @claudemux_description for the web status page.
	projectDescription string
	projectName        string

	// sessionName and lineage are this head's tmux session and the handoff
	// chain above it (root first, parent last), re-read every poll: unlike the
	// project config, ancestors come and go under a running session. Empty
	// lineage means no live parent — see lineage.go.
	sessionName string
	lineage     []crumb

	// worktreePending records that bin/ondeck marked this session as wanting
	// a worktree (CLAUDEMUX_WORKTREE_PENDING). The launcher no longer creates
	// one; the worktree hook asks the model to — right before its
	// first change, not before. A marked session is therefore EXPECTED to run
	// turn after turn outside a worktree while it reads and investigates. The
	// failure the marking exists to prevent is work landing in the SHARED
	// checkout, so that is what the chip warns about: the main checkout's
	// `git status` growing past the baseline snapshotted at startup while the
	// session is still outside a worktree. See worktreedirty.go.
	worktreePending bool
	// mainStatusBaseline is `git status --porcelain` of mainCheckout as it was
	// when this head started; mainStatusBaselineOK says the snapshot was
	// actually taken (no baseline means no warning, never "assume clean").
	// mainStatusBaselineAt is when that snapshot started: shared answers
	// older than it are not compared against it (see sharedMainStatus).
	// mainDirtied latches once a probe sees a line the baseline lacked.
	mainStatusBaseline   string
	mainStatusBaselineOK bool
	mainStatusBaselineAt time.Time
	mainDirtied          bool
	mainDirtyProbing     bool
	mainDirtyProbeAt     time.Time

	summarizing   bool
	lastSummaryAt time.Time
	// summaryGen identifies the session a summarize call was issued for. It is
	// bumped on every switchSession, so a reply that lands after a rotation can
	// be recognized as belonging to the previous session and dropped.
	summaryGen int
	// summaryRetry records that a summarize call failed retryably while the
	// pane had no summary at all — the fallback display, with no edge
	// guaranteed to ever fire again (an idle session has none). The dataMsg
	// handler turns it into a fresh call once summaryRetryFloor elapses.
	summaryRetry bool
	// summaryNotice is why summaries stopped when the fix is the user's: a
	// pinned summary.model the API no longer serves, or calls the API (often
	// a gateway that does not serve the model) keeps refusing with a client
	// error. It takes the bottom context row on the keyless fallback, and a
	// summary that lands clears it.
	summaryNotice string
	// summaryClientErrs counts summary calls in a row refused with a client
	// error (summaryClientError); at summaryClientErrNotice it sets
	// summaryNotice. A summary that lands resets it.
	summaryClientErrs int
	// lastSummaryEvents is how much transcript the last ISSUED call saw: the
	// number of content events (see contentEvents) present at that moment.
	// shouldSummarizeFromGrowth measures new content against it, so it is the
	// companion of lastSummaryAt — one says when the last call went out, this
	// says what it had to work with. Reset per session by switchSession.
	lastSummaryEvents int
	err               error
}

func newModel(cfg Config, jsonlPath, sessionID string, followActive bool) model {
	r := newEventReader(jsonlPath)
	r.SeedFromEnd(500)
	seeded, _ := r.Seeded()

	summarizer := newSummarizer(cfg.Summary)
	acct, acctDir := sessionAccountFor(cfg.Claude)
	multi := cfg.Claude.Multi()

	var badgeAcct, badgeColor, badgeLabel string
	if multi {
		badgeAcct, badgeColor, badgeLabel = acct, accountColor(cfg.Claude, acct), cfg.Claude.Label(acct)
	}

	m := model{
		account:      badgeAcct,
		accountColor: badgeColor,
		accountLabel: badgeLabel,
		jsonlPath:    jsonlPath,
		sessionID:    sessionID,
		followActive: followActive,
		selfPane:     os.Getenv("TMUX_PANE"),
		paneDir:      paneMapDir(),
		askDir:       askMarkerDir(),
		// -1: 0 is a legal context percent, so it can't double as "unset".
		publishedContext: -1,
		reader:           r,
		allEvents:        seeded,
		bg:               newBgTracker(),
		rateLimitsPath:   sessionRateLimitsPath(acct, multi),
		usageCachePath:   usageCachePathFor(acct, multi),
		claudeConfigDir:  acctDir,
		firstPrompt:      r.FirstPrompt(),
		firstReply:       r.FirstReply(),
		carriedTopic:     recordedTopic(sessionRecordDir(), sessionID),
		// Init always issues the first poll itself (see Init below), so the
		// flag starts held to prevent the first 1s tick from firing a second,
		// concurrent poll that races on EventReader.offset.
		polling:            true,
		summarizer:         summarizer,
		summaryCfg:         cfg.Summary,
		minSummaryInterval: cfg.Summary.MinInterval.Duration,
		tabTitle:           cfg.Summary.TabTitle,
		showLast:           cfg.Head.ShowLast,
		showFirst:          cfg.Head.ShowFirst,
		teardownCmdText:    cfg.Teardown.Command,
		deferAutoNudge:     cfg.Defer.AutoNudge,
		events:             eventReaderFor(eventLogPath()),
		shellSplitSize:     shellSplitSize("", cfg.Launch.ShellSize),
		launchLayout:       launchLayoutOf(cfg.Launch.Layout),
		launchShellSize:    declaredShellSize("", cfg.Launch.ShellSize),
		headRows:           cfg.Head.Rows(),
		startedAt:          time.Now(),
		// Whatever @claudemux_closing holds was left by an earlier head
		// (restarted or crashed mid-teardown, which is not carried over):
		// the first tick's publish unsets it.
		publishedClosing: closingUnknown,
		// 1, not 0: an untagged message carries gen 0, which must never
		// match a real arm or commit (each bumps it further).
		teardownGen: 1,
		// Init fires the seed summarize call when summarizer != nil and a
		// session is actually bound (see Init below); this flag must already
		// be held at that point, for the same reason polling starts true
		// above — Init has a value receiver and cannot set it itself, so a
		// fast busy→idle edge on the very first poll would otherwise race a
		// second concurrent call against the seed call. In waiting mode
		// (sessionID "") Init does NOT fire — there is nothing to summarize —
		// so the flag must not be held either, or it would never clear and
		// block every future call. Same for a bound transcript that has no
		// content event yet — see canSummarize for why a call on nothing is
		// worse than no call.
		summarizing: summarizer != nil && sessionID != "" && hasContentEvent(seeded),
	}
	m.superseded = noteContinuations(m.superseded, sessionID, seeded)
	m.launchBin, m.launchBinOK = launchBinStamp()
	if m.summarizing {
		// Init's seed is issued from a value receiver that cannot stamp itself,
		// so the baseline is set here alongside the in-flight flag above — the
		// two must always move together (see issueSummarize).
		m.lastSummaryEvents = len(contentEvents(seeded))
	}
	if summarizer == nil {
		// Startup itself was an acquisition attempt; stamp it so the lazy
		// loop's first re-attempt waits a full floor rather than one tick.
		m.lastKeyAttemptAt = time.Now()
	}
	if sessionID == "" {
		m.waitingSince = time.Now()
	}
	// Captured while the directory still exists — see the workDir field.
	if wd, err := os.Getwd(); err == nil {
		if resolved, err := filepath.EvalSymlinks(wd); err == nil {
			wd = resolved
		}
		m.workDir = wd
		m.inWorktree = worktreeNameForCwd(wd) != ""
		m.mainCheckout = mainCheckoutFor(wd)
		cfg := projectConfigPath(wd)
		m.projectEmoji = projectDeclaredEmoji(cfg)
		m.projectDescription = projectDeclaredDescription(cfg)
		m.projectName = projectDeclaredName(cfg)
		m.shellSplitSize = shellSplitSize(cfg, m.shellSplitSize)
		m.launchShellSize = declaredShellSize(cfg, m.launchShellSize)
	}
	m.worktreePending = os.Getenv("CLAUDEMUX_WORKTREE_PENDING") != ""
	if m.worktreePending {
		// The baseline the dirty-main warning compares against. Taken only for
		// marked sessions (nobody else gets the warning) and only here, while
		// the directory still exists — the same reasoning as workDir above. A
		// head restarted mid-session re-baselines to whatever main looks like
		// then; that loses a warning that was already showing, which is the
		// same graceful degradation the worktree tab label accepts.
		ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		m.mainStatusBaselineAt = time.Now()
		m.mainStatusBaseline, m.mainStatusBaselineOK = mainStatusSnapshot(ctx, m.mainCheckout)
		cancel()
	}
	// The tracker starts from what the transcript already shows: heads
	// restart and rotate while background work is out, and an unseeded
	// tracker would call such a session Idle — the conductor then escorts
	// the user into a session that is busy. Replaying the seed is sound:
	// completions always postdate their launches, so any launch inside the
	// end-anchored seed window has its completion inside it too (or still
	// pending), and expiry drops anything genuinely stale.
	m.bg.subagentsDir = subagentsDirFor(jsonlPath)
	m.bg.observe(seeded, time.Now())
	m.recomputeFromEvents(time.Now())
	return m
}

func (m *model) recomputeFromEvents(now time.Time) {
	bgCount, bgOldest := m.bg.outstanding(now)
	m.state = classifyState(m.allEvents, bgCount, bgOldest, m.bg.unsure(), now)
	m.state = askOverride(m.state, m.allEvents, askMarkerTime(m.askDir, m.sessionID))
	m.quietArmed = quietArmed(m.state, m.allEvents)
	m.quietLast = lastEventTime(m.allEvents)
	m.quiet.rebind(m.quietArmed, m.quietLast)
	permit := readPermitMarker(m.askDir, m.sessionID)
	m.state = permitOverride(m.state, permit, m.permit.confirmed(permit))
	m.state = quietOverride(m.state, m.quiet)
	if !m.waitingSince.IsZero() {
		// Waiting mode: no transcript exists yet, so classifyState's empty-ring
		// "Idle" is a lie — nothing is waiting on the human, Claude is booting.
		// Keyed on the anchor, not sessionID == "": the anchor is set only by
		// newModel's explicit waiting entry and cleared by switchSession, so a
		// model built some other way without an ID doesn't read as waiting.
		m.state = State{Kind: StateWaiting, Since: m.waitingSince, Anchored: true}
		m.state = trustOverride(m.state, m.trust)
	}
	for i := len(m.allEvents) - 1; i >= 0; i-- {
		// Skip placeholder models like "<synthetic>" (error/bookkeeping
		// events) — show the last real API model instead.
		if mm := m.allEvents[i].Model; mm != "" && !strings.HasPrefix(mm, "<") {
			m.modelName = mm
			break
		}
	}
	if last := lastUsage(m.allEvents); last != nil {
		m.contextPct = contextPercent(m.modelName, *last)
	}
	m.lastPrompt = lastUserPrompt(m.allEvents)
	m.lastTyped, m.lastTypedPeer = lastTypedPrompt(m.allEvents)
	m.lastWrapSkill = lastWrapUpSkill(m.allEvents, m.teardownCmdText)
	m.turnStays = turnStays(m.allEvents) || stayArmHolds(m.stayArm, m.allEvents)
	if m.reader != nil {
		m.firstPrompt = m.reader.FirstPrompt()
		m.firstReply = m.reader.FirstReply()
	}
	m.sessionCwd = lastMainCwd(m.allEvents, m.sessionCwd)
	m.sessionBranch = lastGitBranch(m.allEvents, m.sessionBranch)
	m.cmdWorktree = commandWorktree(m.sessionCwd, m.allEvents, now)
	m.observeWorktreeTransition()
}

// lastMainCwd returns the cwd of the most recent main-session (non-sidechain)
// event that carries one, scanning the ring newest-first. prev is returned
// unchanged when the ring holds no such event this poll — a tail of pure
// sidechain (subagent) activity must not blank the chip, and a not-yet-seeded
// ring must not clear a cwd already known. It only ever moves forward to a real
// observed cwd.
func lastMainCwd(events []Event, prev string) string {
	for i := len(events) - 1; i >= 0; i-- {
		if e := events[i]; e.Cwd != "" && !e.IsSidechain {
			return e.Cwd
		}
	}
	return prev
}

// lastGitBranch returns the branch of the most recent main-session
// (non-sidechain) event that carries one, scanning the ring newest-first. It
// mirrors lastMainCwd exactly, for the same two reasons: a subagent working in
// another worktree must not hijack the chip, and a poll that brings no usable
// event must keep the branch already known rather than blanking it.
//
// A detached HEAD is recorded by Claude Code as the literal string "HEAD".
// Reporting that verbatim would read as a branch named HEAD, so it is mapped
// here — the honest answer to "what branch is this session on" is "detached".
func lastGitBranch(events []Event, prev string) string {
	for i := len(events) - 1; i >= 0; i-- {
		if e := events[i]; e.GitBranch != "" && !e.IsSidechain {
			if e.GitBranch == "HEAD" {
				return "detached"
			}
			return e.GitBranch
		}
	}
	return prev
}

// transcriptSessionID is the session id a transcript path names — Claude Code
// writes every transcript as <session-id>.jsonl, so it is the base name minus
// the extension.
func transcriptSessionID(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

// moveSession re-binds the reader when the SAME session's transcript shows up
// at a new path. Claude Code homes a transcript under the project slug of the
// session's cwd, so EnterWorktree and ExitWorktree both move the file
// mid-session — same session id, different directory.
//
// Everything session-scoped survives, because it is the same conversation:
// the summary, the context gauge, and above all an armed teardown watch.
// Routing a move through switchSession instead killed the watch at exactly
// the wrong moment — a /done wrap-up's own ExitWorktree step moved the
// transcript, the false "rotation" aborted the watch, and the worktree
// removal seconds later went unobserved, so the gate never opened.
//
// The ring is reseeded from the new path rather than kept: the old reader may
// have missed events written between its last successful tail and the move,
// and the file at the new path carries them all.
func (m *model) moveSession(jsonlPath string, now time.Time) {
	teardownLogf("move phase=%v from=%s to=%s", m.teardown, m.jsonlPath, jsonlPath)
	r := newEventReader(jsonlPath)
	r.SeedFromEnd(500)
	seeded, _ := r.Seeded()
	m.superseded = noteContinuations(m.superseded, m.sessionID, seeded)
	m.jsonlPath = jsonlPath
	m.reader = r
	m.allEvents = seeded
	m.firstPrompt = r.FirstPrompt()
	m.firstReply = r.FirstReply()
	// The tracker's liveness source is derived from the transcript path, so a
	// move invalidates it: left pointing at the old directory, every later
	// agent launch stats a file that will never appear and expires via
	// bgAgentSpawnGrace ~2 minutes in, calling a busy session Idle. Entering a
	// worktree moves the transcript to a different project directory, which is
	// exactly this case, and the session then runs for hours under the stale
	// path.
	//
	// The tracked tasks are KEPT, unlike switchSession's clean slate: this is
	// the same session at a new path, so work it launched before the move is
	// still running after it. Re-observing the reseed on top is idempotent —
	// launches and completions replay in order — and recovers anything the old
	// reader missed between its last tail and the move.
	m.bg.subagentsDir = subagentsDirFor(jsonlPath)
	m.bg.observe(seeded, now)
	m.recomputeFromEvents(now)
}

// switchSession re-binds the monitor to a different session .jsonl: it opens a
// fresh reader, re-seeds from the end, and recomputes all derived state.
// Called when the active session rotates and the monitor is in follow-active
// mode. It returns the summarize command to run for the new session (nil when
// the guards say no); the caller MUST return that command, or the rotated pane
// sits on the raw-prompt fallback until the next turn boundary.
func (m *model) switchSession(jsonlPath string, now time.Time) tea.Cmd {
	// An armed teardown does not survive a rotation. It was armed against the
	// session that just went away: its wrap-up went to that session's pane, and
	// teardownPrompt refers to that session's transcript. Recomputing below
	// gives lastPrompt the NEW session's value, which the next tick would read
	// as "the prompt changed, so the wrap-up must have submitted" — silently
	// certifying a submission that never happened and removing the only bound
	// on how long teardownSent can sit there. Aborting says why instead.
	//
	// Except while the kill is in flight (killing), as with esc: claude
	// is gone and kill-session is running, so the kill usually still lands.
	// Aborting would publish "failed" to the phone and rewrite the session
	// record for a session about to vanish. The kill's own outcome
	// (killFailedMsg, or the teardownKillTimeout deadline) settles it.
	teardownLogf("switchSession phase=%v from=%s to=%s", m.teardown, m.jsonlPath, jsonlPath)
	switch {
	case m.teardown == teardownExiting && m.killing():
		teardownLogf("switchSession: not aborting, the kill is in flight gen=%d", m.teardownGen)
	case m.teardown != teardownIdle:
		*m = m.abortTeardown("session rotated", now)
	}

	// Rotation can land on the waiting placeholder: the sibling pane's map
	// names a session that has not written its transcript yet (see
	// bindCandidates). That is waiting mode entered mid-life — same marker as
	// newModel's, sessionID "" and an anchored waitingSince — so the pane says
	// Starting instead of carrying the session just left.
	waiting := isWaitingTranscript(jsonlPath)
	sessionID := transcriptSessionID(jsonlPath)
	if waiting {
		sessionID = ""
	}
	r := newEventReader(jsonlPath)
	r.SeedFromEnd(500)
	seeded, _ := r.Seeded()

	m.jsonlPath = jsonlPath
	m.sessionID = sessionID
	m.superseded = noteContinuations(m.superseded, sessionID, seeded)
	// Adopting a real session ends waiting mode (recomputeFromEvents keys on
	// the anchor, so a stale one must not linger into a later rebind).
	m.waitingSince = time.Time{}
	if waiting {
		m.waitingSince = now
	}
	m.reader = r
	m.allEvents = seeded
	m.firstPrompt = r.FirstPrompt()
	m.firstReply = r.FirstReply()
	// Clean slate: the new session's own cwd must come from its own events, not
	// linger from the session we just left. Its seed always carries one.
	m.sessionCwd = ""
	m.sessionBranch = ""
	// Same for the context gauge and model: recomputeFromEvents only overwrites
	// them when the new ring carries a usage/model event, and a just-started
	// session (only the first user prompt on disk) carries neither — without
	// this reset the old session's near-full ctx% renders against the new one.
	m.contextPct = 0
	m.modelName = ""

	// The new session starts clean: the old session's topic must not survive as
	// the next call's prevTopic, because summarySystemPrompt tells the model to
	// keep a previous topic verbatim unless the session has clearly moved on.
	// Bumping the generation marks any call still in flight over the old
	// session's events as stale (see the summaryMsg case in Update).
	//
	// lastSummaryAt is deliberately NOT reset: the rate floor is a global
	// invariant on API calls, not a per-session one. Zeroing it would make
	// now.Sub(lastSummaryAt) ~2000 years, so a session-rotation flap could fire
	// a call on every edge with no floor at all. That invariant also depends on
	// the summaryMsg handler advancing lastSummaryAt unconditionally, even for a
	// stale reply — a rotation flap makes every reply land stale, and if the
	// floor only advanced for a kept reply it would freeze at whatever value is
	// here, which is exactly the same no-floor-at-all failure this comment
	// warns against.
	m.summary = Summary{}
	m.carriedTopic = recordedTopic(sessionRecordDir(), sessionID)
	m.bg = newBgTracker()
	// Same seeding rationale as newModel: the rotated-to session may have
	// work out that only its transcript knows about.
	m.bg.subagentsDir = subagentsDirFor(jsonlPath)
	m.bg.observe(seeded, now)
	m.worktreeTab = ""
	m.sawNonWorktreeCwd = false
	m.tabHaikuWins = false
	m.lastTopic = ""
	m.summaryRetry = false
	// The growth baseline IS per-session, unlike lastSummaryAt above: it counts
	// this session's transcript, and the session we just left may have carried
	// hundreds of events where this one carries two. Left alone, the delta goes
	// negative and the new pane could never fire its own first call. The seed
	// below re-stamps it when it is allowed to go out.
	m.lastSummaryEvents = 0
	m.summaryGen++

	m.recomputeFromEvents(now)

	// Seed the new session's status lines now — mirroring what Init does at
	// startup — rather than leaving the pane on the raw-prompt fallback until the
	// next busy→idle edge. Still interval-guarded, and the flag is held here
	// because the pointer receiver can (unlike Init's value receiver). Not in
	// waiting mode: the placeholder has nothing to summarize, and the seed
	// fires when the real transcript is adopted — same rule as Init.
	if waiting || !m.canSummarize(now) {
		return nil
	}
	return m.issueSummarize()
}

func lastUsage(events []Event) *Usage {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Usage != nil {
			return events[i].Usage
		}
	}
	return nil
}

// genuinePrompt reports whether e carries text the human actually sent.
// Harness bookkeeping also arrives as user turns: isMeta caveat notices,
// injected task notifications / system reminders (text starts with "<" —
// humans don't open messages with XML). Slash commands pass; callers that
// want to de-prioritize them do so themselves. A peer session's brief is the
// one isMeta record that counts: it is the request a handed-off session was
// started for, standing in for the human's (see Event.PeerBrief).
func genuinePrompt(e Event) bool {
	if e.Type != "last-prompt" && e.Type != "user" {
		return false
	}
	if (e.IsMeta && !e.PeerBrief) || e.IsCompactSummary || e.UserText == "" {
		return false
	}
	return !strings.HasPrefix(strings.TrimSpace(e.UserText), "<")
}

// lastUserPrompt returns the text of the most recent thing the user sent.
// Claude Code emits an explicit `last-prompt` event holding the clean prompt
// text; real `user` turns also carry it as plain-string content (tool_result
// turns leave UserText empty, so they're skipped). Whichever is newest in the
// event stream wins. Harness bookkeeping (isMeta notices, injected XML) is
// filtered out via genuinePrompt.
func lastUserPrompt(events []Event) string {
	for i := len(events) - 1; i >= 0; i-- {
		if genuinePrompt(events[i]) {
			return events[i].UserText
		}
	}
	return ""
}

// lastTypedPrompt returns the text of the most recent prompt delivered as a
// real `user` turn: typed into the pane, or sent by a peer session (fromPeer).
//
// This is deliberately narrower than lastUserPrompt, which also accepts Claude
// Code's `last-prompt` bookkeeping events. Those are written for the status
// line's benefit and never carry a bare slash command: invoking `/done` emits
// a `user` turn holding the command, immediately followed by a `last-prompt`
// event repeating the PREVIOUS typed prompt. Both arrive in the same poll
// batch, so a newest-first scan that accepts last-prompt events reports the
// older text and the command is never observable at all — the bug that made
// autoArmTeardown dead code. Restricting the scan to `user` turns makes the
// command visible; the display path keeps the broader scan, which is right for
// it (a bare command says nothing about what the session is doing).
//
// fromPeer reports that the prompt is another session's message (see
// Event.PeerBrief) rather than something typed into this pane. Such a message
// is a prompt for every display purpose, but it is never a slash command being
// run: see typedTeardownCommand, which every wrap-up check goes through.
func lastTypedPrompt(events []Event) (text string, fromPeer bool) {
	for i := len(events) - 1; i >= 0; i-- {
		if e := events[i]; e.Type == "user" && genuinePrompt(e) {
			return e.UserText, e.PeerBrief
		}
	}
	return "", false
}

// firstUserPrompt returns the oldest thing the human sent — the session's
// context line. Slash commands like "/clear" say nothing about what the
// session is for, so non-command prompts win; a command is returned only
// when the session has nothing else (e.g. a window whose whole purpose is
// one slash command).
func firstUserPrompt(events []Event) string {
	fallback := ""
	for _, e := range events {
		if !genuinePrompt(e) {
			continue
		}
		if !strings.HasPrefix(e.UserText, "/") {
			return e.UserText
		}
		if fallback == "" {
			fallback = e.UserText
		}
	}
	return fallback
}

// firstAssistantReply returns the main chain's first assistant text after the
// prompt whose text is first. It is the other half of the summarizer's
// anchor: a first prompt is often too terse to name the goal on its own
// ("[Image #1]", "go", a pasted error), and the reply to it is where the
// session first says in words what it is about. A slash-command first prompt
// gets no reply — what answers "/clear" says nothing about the session.
func firstAssistantReply(events []Event, first string) string {
	if first == "" || strings.HasPrefix(first, "/") {
		return ""
	}
	seen := false
	for _, e := range events {
		if !seen {
			seen = genuinePrompt(e) && e.UserText == first
			continue
		}
		if mainChainText(e) {
			return e.UserText
		}
	}
	return ""
}

// mainChainText reports whether e is assistant text the human saw. Subagent
// (sidechain) text answers a brief, not the human, so it never counts.
func mainChainText(e Event) bool {
	return e.Type == "assistant" && !e.IsSidechain && strings.TrimSpace(e.UserText) != ""
}

func (m model) Init() tea.Cmd {
	// The usage loop is deliberately its own self-rescheduling cycle
	// (usageMsg → usageTick → usageTickMsg) rather than a rider on pollData:
	// the dataMsg case has several early returns and no command accumulator,
	// so a command appended there would be dropped on most paths.
	//
	// This first call can only ever READ the cache: rateOK is false until the
	// first poll lands, so usageMaySpawn says no. That is the right answer
	// anyway — a fleet coming up together would otherwise race to spawn before
	// any of them knows whether it can render a meter line at all.
	cmds := []tea.Cmd{m.pollData(), m.tick(), usageCmd(m.usageCachePath, m.rateLimitsPath, m.claudeConfigDir, m.usageMaySpawn(time.Now())), prStatusTickCmd()}
	// The PR status loop, like the usage loop, reschedules itself (prTickMsg);
	// a transcript that already links a PR gets its status (and head branch,
	// which decides ownership) now, not a tick in.
	if c := m.prStatusCmds(); c != nil {
		cmds = append(cmds, c)
	}
	// The project color is static for the life of a session, so it is published
	// once here rather than from the per-tick publish path.
	if c := publishColorCmd(m.selfPane, m.workDir); c != nil {
		cmds = append(cmds, c)
	}
	// The badge likewise. An empty one is still published: a head restarted
	// after its project dropped `emoji:` must overwrite the old value, the
	// reason publishOptionCmd never skips "".
	if c := publishOptionCmd(m.selfPane, infoEmojiOption, m.projectEmoji); c != nil {
		cmds = append(cmds, c)
	}
	if c := publishOptionCmd(m.selfPane, infoDescriptionOption, m.projectDescription); c != nil {
		cmds = append(cmds, c)
	}
	// The name too, for a child head's breadcrumb (lineage.go).
	if c := publishOptionCmd(m.selfPane, infoNameOption, m.projectName); c != nil {
		cmds = append(cmds, c)
	}
	// A head always starts with no teardown in flight, so whatever a previous
	// head left in the closing mark is stale: without this, a session whose
	// head restarted mid-wrap-up would sit in the lobby's closing list forever.
	if c := publishClosingCmd(m.selfPane, ""); c != nil {
		cmds = append(cmds, c)
	}
	// The seed call goes out exactly when newModel held the in-flight flag
	// for it: a summarizer exists, a real session is bound (not waiting
	// mode), and its transcript has something to describe. Keying on the
	// flag itself is what keeps the two in lockstep — Init has a value
	// receiver and cannot set the flag, so it must not decide on its own.
	if m.summarizing {
		cmds = append(cmds, m.summarize())
	}
	return tea.Batch(cmds...)
}

func (m model) tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

// usageCheckInterval is how often the loop re-examines the usage cache. The
// check is a file read; only a cache older than usageTTL becomes a spawn, so
// checking every minute costs nothing while keeping a cache another pane just
// refreshed from sitting unnoticed for a quarter of an hour.
const usageCheckInterval = time.Minute

type usageTickMsg struct{}

type usageMsg struct {
	usage PlanUsage
	err   error
}

// usageQuietPeriod is how long a pane stays off the SPAWN path after an answer
// that can produce nothing to render.
//
// A spawn is not free: ~2.2s of Claude Code plus every SessionStart hook the
// user has installed. Repeating that every usageTTL forever, to be told the
// same nothing, is the cost this window exists to cap — six hours takes it
// from 96 spawns a day to four. It is a delay and never a latch:
// rate_limits_available:false can be fixed by a `claude login`, and a plan can
// gain a model-scoped window, neither of which restarts this process. The
// cache half of the loop keeps running throughout at zero spawn cost, so rows
// another pane fetches show up here within the check interval regardless.
const usageQuietPeriod = 6 * time.Hour

// usageMaySpawn reports whether this tick may spawn a Claude Code, as opposed
// to merely re-reading the shared cache.
//
// Two gates, both of them recoverable states rather than latches:
//
//   - rateOK. The gauge line renders only when the 5h/wk push path has data
//     (rateGaugeParts returns an empty set otherwise), so a pane without it
//     shows no meters at all — and a model row appended to a line that is
//     never drawn is worth exactly nothing. This is the ordinary state of a
//     user who kept their own statusline, which setStatusLine deliberately
//     declines to take over: without this gate that user spawns a Claude Code
//     every fifteen minutes, forever, for no visible output. It clears itself
//     the moment the push path starts working, since rateOK is recomputed from
//     every poll.
//   - quietUntil. See usageQuietPeriod.
func usageMaySpawn(rateOK bool, quietUntil, now time.Time) bool {
	return rateOK && !now.Before(quietUntil)
}

func (m model) usageMaySpawn(now time.Time) bool {
	return usageMaySpawn(m.rateOK, m.usageQuietUntil, now)
}

// usageCmd reads the shared cache and, when allowSpawn and the cache has aged
// past usageTTL, spawns a Claude Code to refresh it. The lock inside
// refreshUsageCache keeps concurrent panes to one spawn between them.
//
// allowSpawn false makes this a pure file read: the rows another pane cached
// are still picked up, but nothing is spawned. That is what keeps a pane which
// can show nothing (usageMaySpawn) from paying for answers it cannot render,
// without ever cutting it off from an answer someone else paid for.
//
// The per-model rows are its product. As a side effect a successful spawn
// backfills rateLimitsPath (only when that cache is missing or stale, see
// backfillRateLimits), so an account with no live session still gets 5h/wk
// meters. Every failure mode degrades to no model rows and leaves the
// 5h/wk gauges as they were.
func usageCmd(cachePath, rateLimitsPath, configDir string, allowSpawn bool) tea.Cmd {
	return func() tea.Msg {
		if cachePath == "" {
			// No home directory to cache under. Refusing here matters: with an
			// empty path refreshUsageCache would take its lock in the process's
			// cwd and spawn a Claude Code it can never cache the answer from.
			return usageMsg{err: errors.New("no usage cache path")}
		}
		now := time.Now()
		cached, fresh := readUsageCache(cachePath, now)
		if fresh || !allowSpawn {
			return usageMsg{usage: cached}
		}
		usage, err := refreshUsageCache(context.Background(), cachePath, rateLimitsPath, usageClaudeBin(), configDir, now)
		return usageMsg{usage: usage, err: err}
	}
}

// usageTick schedules the next cache check.
func usageTick() tea.Cmd {
	return tea.Tick(usageCheckInterval, func(time.Time) tea.Msg { return usageTickMsg{} })
}

// usageAnswered reports whether a usage result is a real answer rather than
// the empty value a lost single-flight race hands back. refreshUsageCache's
// loser returns whatever is on disk — which is PlanUsage{} when no cache
// exists yet — so assigning its Models unconditionally would wipe rows this
// pane already has. Every genuine answer, including a subscriber with no
// per-model windows at all, carries a FetchedAt.
func usageAnswered(u PlanUsage) bool {
	return !u.FetchedAt.IsZero() || len(u.Models) > 0
}

func (m model) pollData() tea.Cmd {
	reader := m.reader
	rlPath := m.rateLimitsPath
	selfPane := m.selfPane
	in := m.claudePollIn()
	return func() tea.Msg {
		// One shared read answers every tmux question this poll asks; see
		// tmuxsnap.go for why it is not six execs of our own.
		var hp headPoll
		if selfPane != "" {
			cctx, ccancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
			hp = sharedPoll(cctx, selfPane)
			ccancel()
		}
		cs := pollClaude(hp, in, mirrorLaunchRecord)
		newEvents, _ := reader.Tail()
		// After the tail, never before: see stayarm.go for the race.
		arm := readStayArm(stayArmPath(stayArmDirFn(), selfPane))
		rl, rlErr := readRateLimits(rlPath)
		msg := dataMsg{
			time:          time.Now(),
			newEvents:     newEvents,
			rateLimits:    rl,
			rateLimitErr:  rlErr,
			claudePollOut: cs,
			asleep:        sleepingSetOf(readSleepRecords(sleepDirFn())),
			stayArm:       arm,
			stayArmRead:   selfPane != "",
		}
		applyHeadPoll(hp, &msg)
		return msg
	}
}

// claudePollIn copies what pollClaude needs out of the model, before the
// poll's goroutine starts (superseded is cloned: the goroutine must not share
// the model's map).
func (m model) claudePollIn() claudePollIn {
	superseded := make(map[string]string, len(m.superseded))
	for k, v := range m.superseded {
		superseded[k] = v
	}
	in := claudePollIn{
		follow:        m.followActive,
		selfPane:      m.selfPane,
		paneDir:       m.paneDir,
		lastPane:      m.claudePane,
		jsonlPath:     m.jsonlPath,
		projectsDir:   claudeProjectsPath(),
		waitingSince:  m.waitingSince,
		superseded:    superseded,
		launchRec:     m.launchRec,
		launchRecPane: m.launchRecPane,
		cmdMissPane:   m.cmdMissPane,
		restartGen:    m.restartGen,
		// An exit in flight: no MRU fallback (fallbackGuard). The kill is
		// part of it.
		exiting:     m.teardown == teardownExiting,
		sessionName: m.sessionName,
	}
	if m.launchRecUnread {
		in.readRecord = pollReadLaunchRecord
	}
	if m.claudePaneUnfound {
		in.findPane = findClaudePane
	}
	return in
}

// claudePollIn is what pollClaude needs from the model, copied before the
// poll's goroutine starts (model.claudePollIn).
type claudePollIn struct {
	follow            bool
	selfPane, paneDir string
	lastPane          string // the claude pane the model last saw
	jsonlPath         string
	projectsDir       string
	waitingSince      time.Time
	superseded        map[string]string
	launchRec         launchRecord // the record the head has observed
	launchRecPane     launchRecord // the record the head pane holds (see mirrorLaunchRecord)
	cmdMissPane       string
	// readRecord re-reads the head pane's record; nil unless the startup
	// read failed (launchRecUnread). Called only while the record is still
	// empty and tmux lists no live claude: then the record is all a restart
	// has to go on, and nothing else will fill it.
	readRecord func(selfPane string) (launchRecord, error)
	// findPane repeats the startup search for the pane carrying claude's
	// command (findClaudePane); nil unless that search got no answer
	// (claudePaneUnfound). Called only for a following head with no claude
	// pane while tmux lists no live claude: the state in which the found pane
	// is what keeps claudeGoneFrom from relying on the record alone.
	findPane   func(self string) (id string, dead, ok bool)
	restartGen int // the model's restartGen when the poll started; echoed back
	// exiting: this session's /exit is in flight (see fallbackGuard).
	exiting bool
	// sessionName is the tmux session's name as the model last read it,
	// for when this poll's read has none: whose session record is the
	// head's own (heldByOthersFn).
	sessionName string
}

// claudePollOut is pollClaude's answer, the claude half of a dataMsg.
type claudePollOut struct {
	activeJSONL   string // a transcript to rotate to, "" to keep the binding
	claudePane    string // the live claude pane bound to, "" when none was seen
	unmapped      bool   // a claude pane was seen, and the hook has written no map for it
	claudeGone    bool   // tmux answered, the session has no live claude pane, and a claude had run here (claudeGoneFrom); valid when claudeGoneOK
	claudeGoneOK  bool   // the tmux read behind claudeGone succeeded; false keeps the last value
	launchRec     launchRecord
	launchRecPane launchRecord // what the head pane holds after this poll
	launchRecRead bool         // readRecord answered: the startup read's failure is made good
	// foundPaneRead: findPane answered (or the search is moot: a claude pane
	// is known or listed live), so the startup search's failure is made good;
	// foundPane is the pane it found, "" for none.
	foundPaneRead bool
	foundPane     string
	cmdMissPane   string // the claude pane whose command could not be recovered, "" when none (see mirrorLaunchRecord)
	// restartGen is the model's restartGen when this poll started. A poll
	// that started before a restart succeeded read tmux before claude was
	// there, so its claudeGone is ignored (see model.restartGen).
	restartGen int
}

// mirrorFunc is mirrorLaunchRecord's shape, injected so a test can see
// whether the poll mirrored.
type mirrorFunc func(selfPane, claudePane, cwd, session string, have, onPane launchRecord, cmdMissPane string) (launchRecord, launchRecord, string)

// pollClaude is the part of a poll that reads the shared tmux snapshot for
// claude. Following the session's rotation: which pane and transcript to
// follow (a newer .jsonl in the project dir is surfaced as activeJSONL for
// Update to re-bind to; "" when nothing newer exists). Whether claude is
// gone. And keeping the head pane's launch record current (mirror) while
// there is a live claude with a real transcript to copy it from — never for
// a waiting placeholder, whose session has not started.
//
// A head pinned with --session (follow false) does none of the following:
// it tracks no claude pane, so claudeGoneFrom has no lastPane for it and
// reports gone only when the head pane's record names a session; and it
// never mirrors, so a recreate from it relaunches whatever the launcher or
// an earlier following head left on its pane. Tracking a pane for it would
// also switch on the permit, quiet and trust probes (which aim at
// claudePane) for a head that may not be watching that pane's session. The
// launcher never pins a head; this is the manual `--session` case.
func pollClaude(hp headPoll, in claudePollIn, mirror mirrorFunc) claudePollOut {
	out := claudePollOut{
		claudeGoneOK:  hp.ok,
		launchRec:     in.launchRec,
		launchRecPane: in.launchRecPane,
		cmdMissPane:   in.cmdMissPane,
		restartGen:    in.restartGen,
	}
	noLive := hp.ok && len(claudePaneCandidates(hp.listing, in.selfPane)) == 0
	if in.readRecord != nil && noLive && in.launchRec == (launchRecord{}) {
		if rec, err := in.readRecord(in.selfPane); err == nil {
			out.launchRec, out.launchRecPane, out.launchRecRead = rec, rec, true
		}
	}
	lastPane := in.lastPane
	if in.follow && in.findPane != nil && hp.ok {
		if lastPane != "" || !noLive {
			// The search is moot: the head has a claude pane, or the poll
			// is about to bind one from the live listing.
			out.foundPaneRead = true
		} else if id, _, ok := in.findPane(in.selfPane); ok {
			out.foundPaneRead, out.foundPane = true, id
			// This poll's verdict uses it too, as the seeded pane would have.
			lastPane = id
		}
	}
	out.claudeGone = claudeGoneFrom(hp, in.selfPane, lastPane, out.launchRec)
	if !in.follow {
		return out
	}
	mapped, cwd, pane, ok := mappedTranscriptFrom(hp.listing, in.selfPane, in.paneDir)
	out.claudePane = pane
	out.unmapped = ok && mapped == ""
	own := in.sessionName
	if hp.sessionName != "" {
		own = hp.sessionName
	}
	guard := fallbackGuard{
		exiting: in.exiting,
		held:    heldByOthersFn(in.paneDir, heartbeatDirFn(), ownPanes(hp.listing, in.selfPane, in.lastPane, pane), own),
	}
	if next, via := followTargetWith(mapped, ok, out.claudeGone, in.jsonlPath, in.waitingSince, in.superseded, in.projectsDir, guard); next != "" {
		teardownLogf("rotate via=%s pane=%s cwd=%s from=%s to=%s", via, pane, cwd, in.jsonlPath, next)
		out.activeJSONL = next
	}
	if ok && mapped != "" && !isWaitingTranscript(mapped) {
		out.launchRec, out.launchRecPane, out.cmdMissPane = mirror(in.selfPane, pane, cwd, transcriptSessionID(mapped), out.launchRec, out.launchRecPane, out.cmdMissPane)
	} else if out.launchRec != out.launchRecPane {
		// An earlier write tmux refused: retry the write alone, with or
		// without a claude to observe.
		out.launchRec, out.launchRecPane, out.cmdMissPane = mirror(in.selfPane, "", "", "", out.launchRec, out.launchRecPane, out.cmdMissPane)
	}
	return out
}

// applyHeadPoll copies the shared tmux read into msg: the lobby's conduct
// heartbeat, this session's defer mark, its remote end request, its lineage
// and the fleet. hp.ok is false only when the head is outside tmux, when the
// batched exec failed, or when this head's row was missing or had no session
// name (see forPane); a leader whose snapshot predates its own defer write
// answers from a fresh read instead (see sharedPoll). A failed read sets
// conductMissed and leaves every *OK flag false. Update then keeps the last
// conduct heartbeat, defer mark, session name and lineage, but marks the
// fleet unknown (fleet nil, fleetOK false), which judgeBlocker never takes
// as evidence that a blocker is gone.
func applyHeadPoll(hp headPoll, msg *dataMsg) {
	if !hp.ok {
		msg.conductMissed = true
		return
	}
	msg.conductRaw = hp.conduct
	msg.deferMark, msg.deferMarkOK = hp.mark, true
	msg.endRequest = hp.endReq
	msg.sessionName, msg.lineage, msg.lineageOK = hp.sessionName, hp.lineage, true
	msg.fleet, msg.fleetOK = hp.fleet, true
}

type dataMsg struct {
	time time.Time
	// claudePollOut is the claude half (pollClaude): activeJSONL, non-empty
	// when a newer session file should be adopted; the claude pane; whether
	// claude is gone; the launch record.
	claudePollOut
	newEvents    []Event
	rateLimits   RateLimits
	rateLimitErr error
	conductRaw   string // raw @claudemux_conducting value ("" when unset), valid unless conductMissed
	// conductMissed: the conduct read failed; true keeps the last value. It is
	// inverted from the *OK flags below so a bare dataMsg (tests, and any
	// future producer that does not read tmux) still means "conductRaw is
	// what was read".
	conductMissed bool
	deferMark     deferMark   // this session's defer, valid when deferMarkOK
	deferMarkOK   bool        // the mark read succeeded; false keeps the last mark
	endRequest    string      // this session's raw end request, "" when none; only set when the self row was found
	fleet         []fleetRow  // every session, for judging a defer's blocker
	fleetOK       bool        // the listing succeeded; false is never "blocker gone"
	asleep        sleepingSet // sleep records read in the same poll
	sessionName   string      // this head's tmux session, valid when lineageOK
	lineage       []crumb     // handoff ancestors, root first, valid when lineageOK
	lineageOK     bool        // the lineage read succeeded; false keeps the last chain
	// stayArm is this head's armed-stay record, read AFTER the transcript
	// tail so a prompt in newEvents is never seen without an arm made
	// before it (see stayarm.go). stayArmRead is false outside tmux.
	stayArm     stayArm
	stayArmRead bool
}

// turnEndedByIdle reports whether kind reads as "the main thread's turn
// ended" for summarize purposes: genuinely Idle, or Idle except that work it
// launched is still running (Background). The two look the same to the
// human — there's nothing new to summarize either way — so folding them into
// one side of shouldSummarize's edge check means Idle<->Background never
// fires a spurious extra call by itself, while Thinking/Tool ending the turn
// as either Idle OR Background still does. Unsure is a turn-ended verdict
// too — Idle with doubt attached — so it sits on the same side.
//
// Blocked is on the other side, with Asking and Awaiting, so Idle → Blocked →
// Idle fires one call with nothing new to summarize. That is acceptable: the
// account dialog is rare, and canSummarize bounds the call like any other.
func turnEndedByIdle(kind StateKind) bool {
	return kind == StateIdle || kind == StateBackground || kind == StateUnsure
}

// shouldSummarize reports whether this poll crossed the busy → ended edge,
// which is usually a finished turn but not always: classifyState calls any
// assistant event carrying text Idle (or Background, if work is still
// outstanding), so an assistant that emits prose and then a tool call in
// separate JSONL events shows a mid-turn ended blip that also fires. That's
// acceptable — the in-flight flag serializes calls, and the rate floor
// (summary.min_interval) bounds how often they may fire, so short back-to-back
// edges can't hammer the API. Note the floor is user-configurable and may be
// set to 0, which disables it: the in-flight flag is then the only guard, and
// it serializes calls without bounding them.
func (m model) shouldSummarize(prevKind StateKind, now time.Time) bool {
	if !m.canSummarize(now) {
		return false
	}
	return !turnEndedByIdle(prevKind) && turnEndedByIdle(m.state.Kind)
}

// shouldRetrySummarize reports whether this poll should re-issue a summarize
// call that previously failed. Only fires while the pane still has no summary
// (an error landing over a good summary keeps the good one; the next edge
// refreshes it) and past both canSummarize's guards and the dedicated retry
// floor above.
func (m model) shouldRetrySummarize(now time.Time) bool {
	if !m.summaryRetry || m.summary != (Summary{}) {
		return false
	}
	if !m.canSummarize(now) {
		return false
	}
	return now.Sub(m.lastSummaryAt) >= summaryRetryFloor
}

// shouldSummarizeFromGrowth reports whether a pane that still has NO summary
// should fire a call because the transcript has grown, with no busy→ended edge
// involved. It exists because that edge is the only automatic trigger after the
// seed call, and a long first turn has none: the head's seed goes out at startup
// against an empty transcript, comes back a placeholder, and the pane then sits
// on the raw-prompt fallback for the whole run — minutes during which pressing
// `s` would produce a good summary immediately.
//
// Three things keep it from adding billed calls to a working session:
//   - it stops for good once any summary lands, so it is a FIRST-summary
//     mechanism, never a refresh;
//   - it needs new CONTENT since the last issued call, so a session sitting
//     idle on a transcript too thin to describe never re-fires — which is what
//     makes it safe where simply not clearing summaryRetry on a placeholder
//     would not be;
//   - it shares the retry floor, so the ceiling is one call per 30s until the
//     first summary lands.
//
// The content count is computed last because it walks the whole ring, and the
// cheap guards above already bound that walk to once per floor interval.
func (m model) shouldSummarizeFromGrowth(now time.Time) bool {
	if m.summary != (Summary{}) {
		return false
	}
	if !m.canSummarize(now) {
		return false
	}
	if now.Sub(m.lastSummaryAt) < summaryRetryFloor {
		return false
	}
	return len(contentEvents(m.allEvents))-m.lastSummaryEvents >= summaryGrowthMin
}

// issueSummarize marks a call as going out and returns it: the in-flight flag
// and the growth baseline must move together, or a stamp missed at one call
// site lets that site's call be re-fired on the very next poll.
func (m *model) issueSummarize() tea.Cmd {
	m.summarizing = true
	m.lastSummaryEvents = len(contentEvents(m.allEvents))
	return m.summarize()
}

// canSummarize reports whether a summarize call may be issued at all: the
// feature is enabled, no call is in flight, and the rate floor has elapsed.
// These guards hold for every caller — the busy→idle edge and a session
// rotation alike.
func (m model) canSummarize(now time.Time) bool {
	if m.summarizer == nil || m.summarizing {
		return false
	}
	if now.Sub(m.lastSummaryAt) < m.minSummaryInterval {
		return false
	}
	// Nothing to describe, no call. The tool call is forced and the prompt
	// forbids placeholders, so a transcript with no content event does not
	// fail cleanly — the model invents a label ("session setup", remix-2 on
	// 2026-09-10, seeded from a continuation stub that held only bookkeeping
	// records) and the head keeps it as a real summary. From there only a
	// busy→idle edge can replace it: shouldSummarizeFromGrowth declines while
	// a summary exists, and a long first turn has no edge for hours. Skipping
	// the call leaves the pane on the raw-prompt fallback with the growth rule
	// armed, which fires as soon as the first few content events land.
	//
	// Checked last: the walk stops at the first content event, which in any
	// live ring is near the front, but the cheap guards above still bound it.
	return hasContentEvent(m.allEvents)
}

// hasContentEvent reports whether the ring holds at least one record the
// summarizer would read — the same test contentEvents applies, stopped at the
// first hit rather than collecting them all.
func hasContentEvent(events []Event) bool {
	for _, e := range events {
		if genuinePrompt(e) {
			return true
		}
		if e.Type == "assistant" && (e.UserText != "" || len(e.ToolUses) > 0) {
			return true
		}
	}
	return false
}

// tabLabel picks the window label: the name the session gave its own worktree
// until Haiku has earned the tab, then Haiku's. Either side falls back to the
// other when empty, so a missing summary or a session that never made a
// worktree still gets whatever label exists.
func tabLabel(worktreeTab, haikuTab string, haikuWins bool) string {
	if haikuWins && haikuTab != "" {
		return haikuTab
	}
	if worktreeTab != "" {
		return worktreeTab
	}
	return haikuTab
}

// observeWorktreeTransition watches sessionCwd for the session entering a
// worktree, and adopts that worktree's name as the tab when it does. See the
// worktreeTab field for why only an observed transition counts.
func (m *model) observeWorktreeTransition() {
	name := worktreeNameForCwd(m.sessionCwd)
	if name == "" {
		if m.sessionCwd != "" {
			m.sawNonWorktreeCwd = true
		}
		return
	}
	if m.sawNonWorktreeCwd && m.worktreeTab == "" {
		m.worktreeTab = strings.ReplaceAll(name, "-", " ")
	}
}

// noteTopic records a landed summary's topic and latches tabHaikuWins when it
// REPLACES an established one.
func (m *model) noteTopic(topic string) {
	if topic == "" {
		return
	}
	if m.lastTopic != "" && topic != m.lastTopic {
		m.tabHaikuWins = true
	}
	m.lastTopic = topic
}

// tabCmdFor returns the window-rename command for a freshly landed summary, or
// nil when the tab title is disabled, the tab is pinned, we are not in tmux, or
// the label is empty.
func (m model) tabCmdFor(s Summary) tea.Cmd {
	if !m.tabTitle || m.tabPinned {
		return nil
	}
	return renameTabCmd(m.selfPane, m.tabText(s))
}

// tabText is the window label a summary produces: the tab tabLabel picks, with
// the project badge in front (see badgedTab).
func (m model) tabText(s Summary) string {
	return badgedTab(m.projectEmoji, tabLabel(m.worktreeTab, s.Tab, m.tabHaikuWins))
}

func (m model) summarize() tea.Cmd {
	s := m.summarizer
	first, reply := m.firstPrompt, m.firstReply
	events := m.allEvents
	prevTopic := m.summary.Topic
	if prevTopic == "" {
		prevTopic = m.carriedTopic
	}
	gen := m.summaryGen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), summaryCallTimeout)
		defer cancel()
		out, err := s.Summarize(ctx, first, reply, events, prevTopic)
		return summaryMsg{gen: gen, summary: out, err: err, at: time.Now()}
	}
}

// shouldAcquireSummarizer reports whether this tick should re-attempt
// summarizer construction: the feature is enabled but keyless (startup or a
// prior attempt found nothing), no attempt is in flight, and both the floor
// and the lifetime cap allow another one.
func (m model) shouldAcquireSummarizer(now time.Time) bool {
	if m.summarizer != nil || m.acquiringKey || !m.summaryCfg.Enabled {
		return false
	}
	if m.keyAttempts >= summarizerAcquireMax {
		return false
	}
	return now.Sub(m.lastKeyAttemptAt) >= summarizerAcquireFloor
}

// shouldAutoRestart reports whether this tick may re-exec into a rebuilt
// binary. Only from a quiet head: a teardown in flight must not be disarmed
// by a restart it didn't ask for (teardown state is deliberately not
// persisted — see the teardown fields).
func (m *model) shouldAutoRestart(now time.Time) bool {
	return m.teardown == teardownIdle && m.launchBinOK && binChanged(m.launchBin, now)
}

// acquireSummarizer re-runs newSummarizer off the Update loop: reading the
// key can block up to ~2s on a FIFO (envFileTimeout), which must never stall
// rendering.
func (m model) acquireSummarizer() tea.Cmd {
	cfg := m.summaryCfg
	return func() tea.Msg {
		return summarizerMsg{s: newSummarizer(cfg), at: time.Now()}
	}
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	// Remote end verdicts queued by this step (handleEndRequest's refusals,
	// abortTeardown of a remote exit) are written here, once, whichever of
	// update's many returns produced them.
	nm, ok := next.(model)
	if !ok {
		// update always returns a model today; if that ever changes, any
		// verdict this step queued would be lost without a trace.
		lost := "unknown"
		if pm, isPtr := next.(*model); isPtr && pm != nil {
			lost = fmt.Sprint(len(pm.endResults))
		}
		warnLogf("Update: step returned %T, not model; %s queued end result(s) not written", next, lost)
		return next, cmd
	}
	if len(nm.endResults) > 0 {
		// One option holds one verdict, and concurrent writes of several
		// would land in no fixed order, so only one is written: the verdict
		// for the newest request (see newestEndResult), which is the one the
		// phone is waiting on. The phone waiting on any other never sees it,
		// so each drop goes to the always-on warning log.
		keep := newestEndResult(nm.endResults)
		for i, v := range nm.endResults {
			if i != keep {
				warnLogf("remote end: verdict %q replaced by %q in the same step; not written", v, nm.endResults[keep])
			}
		}
		write := nm.endResults[keep]
		nm.endResults = nil
		return nm, tea.Batch(cmd, endResultCmd(nm.selfPane, write))
	}
	return next, cmd
}

// newestEndResult is the index in results (endResultOption values) of the
// verdict for the newest request stamp, the later one on a tie. A value
// whose stamp does not parse (endResultValue never writes one) is never
// preferred; with none readable it is the last queued.
func newestEndResult(results []string) int {
	keep := len(results) - 1
	var best int64
	found := false
	for i, v := range results {
		at, _, _, ok := parseEndResult(v)
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(at, 10, 64)
		if err != nil {
			continue
		}
		if !found || n >= best {
			best, keep, found = n, i, true
		}
	}
	return keep
}

func (m model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case sleepFailedMsg:
		m.sleepNote = "sleep failed: " + msg.err.Error()
		return m, nil

	case undeferDoneMsg:
		// The message could not be typed, so the session is still deferred;
		// the chip says so until the next key.
		m.undeferNote = !msg.sent
		return m, nil

	case tea.KeyMsg:
		// Any key acknowledges the undefer note.
		m.undeferNote = false
		m.sleepNote = ""
		m.eventNote, m.eventNoteName = "", ""
		if m.helpVisible {
			return m.headHelpKey(msg)
		}
		if m.deferPrompting {
			return m.deferPromptKey(msg)
		}
		if m.claudeRestartArmed {
			return m.claudeRestartArmedKey(msg.String())
		}
		switch msg.String() {
		case "?":
			m.helpVisible = true
			m.helpOffset = 0
			return m, nil
		case "q", "ctrl+c":
			return m, tea.Quit
		case "c":
			return m.claudeRestartKey()
		case "esc":
			// esc cancels an armed teardown and does nothing else. It used to
			// quit the head when nothing was armed, and a quit closes the pane
			// (remain-on-exit is `failed`), so a reflexive esc in the head
			// left the session headless. q quits; esc only backs out. An
			// empty note is a no-op for teardownChip's TTL branch, so this
			// doesn't leave a stray abort reason on the status line.
			if m.teardown != teardownIdle {
				if m.killing() {
					// claude is already gone and the kill is running: it
					// cannot be called back, and an abort here would only
					// publish a false verdict. The kill lands (taking the
					// head) or fails and aborts on its own, bounded by
					// teardownKillTimeout. The chip says why the key did
					// nothing (teardownKillEscNote).
					teardownLogf("esc ignored: the kill is in flight gen=%d", m.teardownGen)
					m.teardownKillEscAt = time.Now()
					return m, nil
				}
				return m.abortTeardown("", time.Now()), nil
			}
			return m, nil
		case "R":
			// Restart in place: quit, and let main re-exec the binary from
			// disk. Without it the only way to pick up a rebuilt head is to
			// quit — which closes the pane, since remain-on-exit is `failed`
			// and a clean quit is not a failure — and relaunch the session.
			//
			// Deliberately allowed from any teardown phase. Teardown state is
			// not persisted across a restart by design (see the teardown
			// fields), so this disarms rather than carries anything over —
			// the safe direction for a key sequence that ends in kill-session.
			m.restart = true
			return m, tea.Quit
		case "s", "S":
			// Sleep: defer this session and shut it down, leaving a record
			// the lobby can wake it from. The blocker prompt in sleep mode;
			// `S` pre-fills the recorded blocker (and keeps a WAIT mark's
			// wait flag), `s` starts empty. Enter runs the idle gate
			// (deferPromptKey).
			if m.selfPane == "" {
				return m, nil
			}
			m.deferPrompting = true
			m.deferSleeping = true
			m.deferClearing = false
			m.deferInput = ""
			m.deferComplete.reset()
			m.deferEditValue = ""
			m.sleepWait = false
			if msg.String() == "S" && isDeferValue(m.deferMark.Raw) {
				m.deferInput = sanitizeDeferReason(m.deferMark.Reason)
				m.sleepWait = m.deferMark.Raw == deferWaitValue
				m.deferEditValue = m.deferMark.Raw
			}
			return m, nil
		case "u":
			// Force a Haiku refresh. Deliberately skips the rate floor that
			// canSummarize applies: the floor exists to bound automatic,
			// edge-driven calls, and a key the human pressed is neither — a
			// refresh that silently did nothing because an edge fired twenty
			// seconds ago would be indistinguishable from a broken key.
			//
			// The other two guards still hold. No summarizer means no API key
			// and nothing to call; the in-flight flag means a mashed key
			// cannot put two billed calls in the air at once.
			if m.summarizer == nil || m.summarizing {
				return m, nil
			}
			return m, m.issueSummarize()
		case " ":
			// Toggle fleet conduct mode from here — the same thing space does
			// in the lobby, so the key means one thing wherever you press it.
			// The head owns none of that state: it publishes a request and the
			// lobby applies it (see conductRequestOption).
			//
			// Only while a live lobby is publishing. With no conductor running
			// there is nothing to toggle, and a request nobody will read would
			// leave the chip flashing a mode that never took effect.
			now := time.Now()
			if _, ok := parseConductValue(m.conductRaw, now); !ok {
				return m, nil
			}
			// The direction is read off what is on SCREEN (pending flip
			// included, via conductRawFor), not off the last poll: mashing
			// space twice must come back to where it started rather than
			// re-sending the same direction twice. Always parseable here —
			// conductRawFor returns either the always-fresh pending forgery or
			// the conductRaw the liveness gate above just accepted.
			mode, _ := parseConductValue(m.conductRawFor(now), now)
			if conductOn(mode) {
				m.conductPendingMode = "standby"
			} else {
				m.conductPendingMode = "conducting"
			}
			m.conductPendingUntil = now.Add(conductPendingWindow)
			return m, requestConductToggleCmd(now)
		case "d":
			// Toggle this session's own defer mark. Both directions open a
			// prompt (see deferPromptKey): setting asks for the blocker,
			// clearing asks what unblocked it. `D` below re-opens the
			// blocker prompt on an already-deferred session to edit the
			// blocker rather than clear it. Unlike
			// space there is no pending/optimistic layer here — deferMark
			// simply lags one poll behind the change, which the brief
			// accepts. No-op outside tmux: there is no owning session to mark.
			if m.selfPane == "" {
				return m, nil
			}
			m.deferPrompting = true
			m.deferInput = ""
			m.deferComplete.reset()
			m.deferEditValue = ""
			m.deferClearing = false
			if isDeferValue(m.deferMark.Raw) {
				// Clearing asks why first, so the session learns its wait
				// is over (see deferPromptKey).
				m.deferClearing = true
				m.deferWas = m.deferMark.Reason
			}
			return m, nil
		case "D":
			// Edit the blocker without clearing the defer: the same prompt
			// `d` opens, pre-filled with what is recorded now, so a blocker
			// that changed ("waiting on Ana" → "waiting on CI") can be
			// corrected in place instead of cleared and re-typed. On a
			// session that isn't deferred there is nothing to edit, so this
			// is exactly `d`'s prompt with an empty line — enter defers.
			if m.selfPane == "" {
				return m, nil
			}
			m.deferPrompting = true
			m.deferClearing = false
			m.deferInput = ""
			m.deferComplete.reset()
			m.deferEditValue = ""
			if isDeferValue(m.deferMark.Raw) {
				m.deferInput = sanitizeDeferReason(m.deferMark.Reason)
				m.deferEditValue = m.deferMark.Raw
			}
			return m, nil
		case "t":
			// Open a shell to the right of claude — the shell-right layout's
			// pane, on demand: for a no-shell session, a shell that was
			// closed, or a second one. No-op outside tmux.
			if m.selfPane == "" {
				return m, nil
			}
			m.shellSplitNote = ""
			return m, splitShellCmd(m.selfPane, m.paneDir, m.claudePane, m.shellSplitSize)
		case "p":
			// Up the handoff chain to the session that launched this one. No-op
			// without a live parent (lineage is empty) or outside tmux.
			if m.selfPane == "" || len(m.lineage) == 0 {
				return m, nil
			}
			return m, switchToParentCmd(m.lineage[len(m.lineage)-1].Session)
		case "x":
			return m.teardownKey()
		case "X":
			return m.teardownDirectKey()
		case "r":
			m.tabPinned = !m.tabPinned
			if m.tabPinned {
				// The startup capture, not os.Getwd(): a wrap-up that removed
				// the launch directory makes os.Getwd() fail, and `r` would
				// then pin without ever resetting. workDir is captured for
				// exactly that failure — see the field.
				if m.workDir == "" {
					// Nothing to resolve a color or a name from. The pin still
					// takes effect: it is a statement about this program's own
					// future behavior and must not depend on the filesystem.
					return m, nil
				}
				return m, resetTabCmd(m.selfPane, m.workDir)
			}
			// Unpinning hands control back immediately rather than leaving the
			// tab stale until the next summary lands.
			return m, m.tabCmdFor(m.summary)
		}

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.ready = true

	case tickMsg:
		cmds := []tea.Cmd{m.tick()}
		// Re-resolved every tick while this head is still on abtop's file, so
		// a pane that started in the upgrade gap — `hook ensure` has claimed
		// the statusLine slot, stopping abtop's shim, but Claude Code has not
		// rendered a statusline yet, so our cache does not exist — migrates to
		// our cache the moment it appears instead of showing abtop's frozen
		// last numbers for the rest of the pane's life. Confident stale
		// numbers are worse than none. Costs one stat per tick, and only until
		// the migration happens.
		m.rateLimitsPath = refreshedRateLimitsPath(m.rateLimitsPath)
		if m.shouldAcquireSummarizer(time.Time(msg)) {
			m.acquiringKey = true
			m.keyAttempts++
			m.lastKeyAttemptAt = time.Time(msg)
			cmds = append(cmds, m.acquireSummarizer())
		}
		if !m.polling {
			m.polling = true
			cmds = append(cmds, m.pollData())
		}

		now := time.Time(msg)
		// The verdict lands in m.permit and is read by the next poll's
		// recompute, so a dialog shows within about two ticks, and clears
		// within one capture interval (sooner when the transcript moves).
		m.permit.transcriptMoved(m.quietLast)
		if permit := readPermitMarker(m.askDir, m.sessionID); m.permit.probeDue(permit, m.claudePane, now) {
			m.permit.probing = true
			cmds = append(cmds, permitProbeCmd(m.claudePane, permit.At))
		}
		if m.quiet.probeDue(m.quietArmed, m.quietLast, m.claudePane, now) {
			m.quiet.probing = true
			cmds = append(cmds, quietProbeCmd(m.claudePane, m.quiet.anchor))
		}
		if m.trust.probeDue(!m.waitingSince.IsZero(), m.claudeUnmapped, m.claudePane, now) {
			m.trust.started(now)
			cmds = append(cmds, trustProbeCmd(m.claudePane))
		}
		// The verdict lands in m.bg and is read by the next poll's recompute.
		for id, path := range m.bg.shellProbesDue(now) {
			cmds = append(cmds, shellProbeCmd(id, path))
		}
		if c := m.maybePublishClosing(); c != nil {
			cmds = append(cmds, c)
		}
		if m.recordDue(now) {
			m.recordRetry = false
			m.lastRecordAt = now
			m.lastRecordState = statePublishValue(m.state)
			m.lastRecordDefer = m.recordDeferKey()
			cmds = append(cmds, writeRecordCmd(m.selfPane, sessionRecordDir(), m.sessionRecordFor(now), now))
		}
		if m.shouldAutoRestart(now) {
			m.restart = true
			return m, tea.Quit
		}
		if m.mainDirtyProbeDue(now) {
			m.mainDirtyProbing = true
			m.mainDirtyProbeAt = now
			cmds = append(cmds, mainDirtyProbeCmd(m.mainCheckout, m.mainStatusBaseline, m.mainStatusBaselineAt))
		}
		switch m.teardown {
		case teardownSent:
			// Evidence the keystrokes landed: claude went busy, or a new
			// prompt appeared in the transcript. A busy state that predates
			// the keystrokes (teardownArmedBusy) proves nothing, so it is
			// excluded until the turn it was armed during actually ends —
			// after that, a LATER busy edge is real evidence again.
			if m.teardownArmedBusy && teardownTurnEnded(m.state.Kind) {
				m.teardownArmedBusy = false
			}
			if !m.teardownSubmitted &&
				(m.lastTyped != m.teardownPrompt ||
					(!teardownTurnEnded(m.state.Kind) && !m.teardownArmedBusy)) {
				m.teardownSubmitted = true
			}
			if !m.teardownSubmitted && now.Sub(m.teardownAt) >= teardownSubmitTimeout {
				return m.abortTeardown("wrap-up didn't submit", now), tea.Batch(cmds...)
			}
			if !m.teardownProbing && m.teardownProbeDue(now) {
				m.teardownProbing = true
				m.teardownProbeAt = now
				cmds = append(cmds, tagTeardownProbe(m.teardownGen, teardownProbeCmd(m.teardownWorkDir, m.mainCheckout,
					m.teardownAuto && !m.teardownInWorktree)))
			}
		case teardownExiting:
			if m.killing() {
				// claude is gone and the kill is running; its failure, if
				// any, aborts through killFailedMsg. A kill that has neither
				// landed nor failed by teardownKillTimeout counts as failed:
				// the session (or the head's pane) outlived it, though the
				// kill may yet land (see abortKillFailed's deadline).
				if now.Sub(m.teardownKillAt) >= teardownKillTimeout {
					warnLogf("kill unresolved after %v gen=%d; aborting", now.Sub(m.teardownKillAt), m.teardownGen)
					var rec tea.Cmd
					m, rec = m.abortKillFailed(now, true)
					return m, tea.Batch(append(cmds, rec)...)
				}
				break
			}
			if now.Sub(m.teardownAt) >= teardownExitTimeout && m.teardownExitPane != "" && !m.teardownSentUnverified {
				// /exit was submitted: claude is on its way out, only slow.
				// Keep waiting (see teardownLate).
				if !m.teardownLate {
					m.teardownLate = true
					teardownLogf("exit wait past %v; still closing gen=%d pane=%s", teardownExitTimeout, m.teardownGen, m.teardownExitPane)
				}
			} else if now.Sub(m.teardownAt) >= teardownExitTimeout {
				// An unverified send (see teardownSentUnverified) may have
				// left /exit typed: abortTeardown says so on the verdict and
				// the chip, synchronously, and the check-and-clear below
				// runs after. The clear writes its outcome to the warning log
				// itself; its answer (unverifiedExitClearedMsg) only updates
				// the chip, for this gen while idle: the verdict is already
				// out and stays conservative.
				// escaped is read here too, before the abort resets it: the
				// clear's answer keeps the abort's "dialog closed, then ",
				// and only for a remote end, the only abort that adds the
				// prefix.
				pane, unverified := m.teardownExitPane, m.teardownSentUnverified
				escaped := m.teardownEscaped && !m.endRemoteAt.IsZero()
				m = m.abortTeardown("claude didn't exit", now)
				if unverified && pane != "" {
					cmds = append(cmds, clearUnverifiedExitCmd(pane, m.teardownGen, m.teardownNote, escaped))
				}
				return m, tea.Batch(cmds...)
			}
			if !m.teardownProbing && m.teardownExitPane != "" {
				m.teardownProbing = true
				cmds = append(cmds, claudeGoneCmd(m.selfPane, m.teardownExitPane, m.teardownGen))
			}
		}
		return m, tea.Batch(cmds...)

	case dataMsg:
		m.polling = false
		// Ahead of the rotation early-returns below: the conduct chip must
		// track the lobby regardless of which transcript this head is bound to.
		// A failed read keeps the last value rather than blanking the chip and
		// disarming the space-key gate for a tick; the heartbeat's own age
		// check (conductStaleAfter, judged at render time) still retires a
		// value that stops being refreshed.
		if !msg.conductMissed {
			m.conductRaw = msg.conductRaw
		}
		if msg.deferMarkOK {
			m.deferMark = msg.deferMark
		}
		m.fleet, m.fleetOK = msg.fleet, msg.fleetOK
		m.asleep = msg.asleep
		if msg.claudePane != "" {
			m.claudePane = msg.claudePane
		}
		m.claudeUnmapped = msg.unmapped
		// A poll that started before the last successful restart says
		// nothing about the claude that restart started (see restartGen).
		if msg.claudeGoneOK && msg.restartGen == m.restartGen {
			m.claudeGone = msg.claudeGone
		}
		// Defensive: the poll's record already starts from m.launchRec, but a
		// producer that sends a partial one must not erase known fields. Nor
		// does it resurrect a cwd the mirror cleared on a session change:
		// mergeLaunchRecord never carries a cwd across sessions.
		m.launchRec = mergeLaunchRecord(m.launchRec, msg.launchRec)
		m.launchRecPane = mergeLaunchRecord(m.launchRecPane, msg.launchRecPane)
		if msg.launchRecRead {
			m.launchRecUnread = false
		}
		if msg.foundPaneRead {
			m.claudePaneUnfound = false
			if msg.foundPane != "" && m.claudePane == "" && m.followActive {
				m.claudePane = msg.foundPane
			}
		}
		m.cmdMissPane = msg.cmdMissPane
		if msg.lineageOK {
			m.sessionName, m.lineage = msg.sessionName, msg.lineage
		}
		// A poll that agrees with an outstanding space retires it early, so the
		// chip stops being a promise the moment it becomes a fact. Compared by
		// conductOn, not by mode string: the lobby may answer a "conducting"
		// request with "paused", which is the same thing to this chip.
		if m.conductPendingMode != "" && !msg.conductMissed {
			if mode, ok := parseConductValue(msg.conductRaw, msg.time); ok &&
				conductOn(mode) == conductOn(m.conductPendingMode) {
				m.conductPendingMode = ""
			}
		}
		// Session rotated: re-bind to the newer file and discard this batch's
		// events (they were tailed from the old reader). They refresh on the
		// next poll.
		if msg.activeJSONL != "" && msg.activeJSONL != m.jsonlPath {
			// Same session id at a new path is a move, not a rotation — see
			// moveSession. The auto-arm edge and the ready-phase resume check
			// are mirrored from the normal path below: the reseed can carry a
			// prompt the old reader never delivered, and a wrap-up in it must
			// still arm just as a post-ready prompt must still disarm.
			if transcriptSessionID(msg.activeJSONL) == m.sessionID {
				prevTyped, prevSkill := m.lastTyped, m.lastWrapSkill
				m.moveSession(msg.activeJSONL, msg.time)
				m.autoArmTeardown(prevTyped, prevSkill, msg.time)
				if m.teardown == teardownReady && m.lastTyped != prevTyped &&
					!m.typedTeardownCommand() {
					m = m.reopenTeardownGate(msg.time)
				}
				if m.teardown == teardownDirect && m.lastTyped != prevTyped {
					m = m.abortTeardown("session resumed", msg.time)
				}
				m.lastUpdate = msg.time
				return m, nil
			}
			cmd := m.switchSession(msg.activeJSONL, msg.time)
			m.lastUpdate = msg.time
			return m, cmd
		}
		if len(msg.newEvents) > 0 {
			m.superseded = noteContinuations(m.superseded, m.sessionID, msg.newEvents)
			m.bg.observe(msg.newEvents, msg.time)
			m.allEvents = append(m.allEvents, msg.newEvents...)
			if len(m.allEvents) > 1000 {
				m.allEvents = m.allEvents[len(m.allEvents)-1000:]
			}
		}
		if msg.rateLimitErr == nil {
			m.rateLimits = msg.rateLimits
			m.rateOK = true
			if used := msg.rateLimits.FiveHour.usedExact(); len(m.pctSamples) == 0 || m.pctSamples[len(m.pctSamples)-1].pct != used {
				m.pctSamples = append(m.pctSamples, pctSample{at: msg.time, pct: used})
			}
			m.pctSamples = trimSamples(m.pctSamples, msg.time.Add(-1*time.Hour))
		} else {
			m.rateOK = false
		}
		prevKind := m.state.Kind
		// Captured before the recompute so the arming check below can see the
		// EDGE rather than the value — see autoArmTeardown.
		prevTyped, prevSkill := m.lastTyped, m.lastWrapSkill
		// The armed stay settles against this poll's events before the
		// recompute folds it into turnStays, so the state and its stay are
		// published together below.
		armCmd := m.settleStayArm(msg.stayArm, msg.stayArmRead, msg.time)
		m.recomputeFromEvents(msg.time)
		pubCmd := m.maybePublishState(msg.time)
		infoCmds := m.maybePublishInfo()
		// After the recompute, so the watcher judges this session by the state
		// this poll just read; folded into allPub so every return below keeps it.
		deferCmd := m.watchDefer(msg.time, msg.deferMarkOK)
		allPub := tea.Batch(append(infoCmds, pubCmd, deferCmd, armCmd, startCreditRefresh(m.rateOK, m.rateLimits, m.modelWindows, &m.creditsLoading, m.creditCheckedAt, msg.time, m.claudeConfigDir))...)
		m.lastUpdate = msg.time
		m.autoArmTeardown(prevTyped, prevSkill, msg.time)
		// A ready gate is evidence gathered at the moment it opened, not a
		// standing guarantee: if the session keeps going after that (a new
		// prompt lands that is not the wrap-up itself), the evidence may be
		// stale by the time `x` is pressed — the clean/pushed tree a probe
		// saw at noon says nothing about unpushed work made since. So the
		// gate closes and must be re-earned from a fresh probe — see
		// reopenTeardownGate for why that is back to watching, not idle.
		switch m.teardown {
		case teardownReady:
			if m.lastTyped != prevTyped && !m.typedTeardownCommand() {
				return m.reopenTeardownGate(msg.time), allPub
			}
		case teardownDirect:
			// No wrap-up exception here, unlike the ready phase above: a
			// direct arm is a standing decision to end this session, and the
			// wrap-up command starting up is precisely when a one-keystroke
			// kill must stop being armed.
			if m.lastTyped != prevTyped {
				return m.abortTeardown("session resumed", msg.time), allPub
			}
		case teardownExiting:
			// A prompt after the /exit was committed means claude did not
			// go and the session is in use again: the close is off, or a
			// claude that leaves later (/exit typed again, a crash) would
			// take the session with it. The /exit itself, or the wrap-up
			// command, should either reach the transcript late, is not new
			// work. Not once the kill runs: claude was already gone then.
			if !m.killing() && m.lastTyped != prevTyped && m.lastTyped != exitCommandText &&
				!m.typedTeardownCommand() {
				return m.abortTeardown("session resumed", msg.time), allPub
			}
		}
		// A remote end request is judged here, after the recompute and the
		// gate checks above, not where the defer mark is applied: `end` rides
		// on a ready gate and `force` on a resting state, and both must be
		// this poll's reading, not the last one's. The polls that return
		// early (a rotation or move, a gate reopened, or a direct arm
		// aborted) leave the request unconsumed; the next poll, a second
		// later, judges it against the phase they left behind.
		var endCmd tea.Cmd
		m, endCmd = m.handleEndRequest(msg.endRequest, msg.time)
		allPub = tea.Batch(allPub, endCmd)
		if m.shouldSummarize(prevKind, msg.time) {
			return m, tea.Batch(m.issueSummarize(), allPub)
		}
		if m.shouldRetrySummarize(msg.time) {
			return m, tea.Batch(m.issueSummarize(), allPub)
		}
		// Last, so it only ever speaks for a poll the two above declined: a
		// pane with no summary and a transcript that has grown since its last
		// call, mid-turn, with no edge coming for however long the turn runs.
		if m.shouldSummarizeFromGrowth(msg.time) {
			return m, tea.Batch(m.issueSummarize(), allPub)
		}
		return m, allPub

	case deferReleasedMsg:
		// A failed clear leaves the mark set, so the watcher must be free to
		// try again; the nudge, though, may already have been typed, and a
		// second copy would land as a new prompt. The retry only clears.
		if !msg.cleared {
			m.deferRelease = watchNone
			m.deferNudgeSpent = true
		}
		return m, nil

	case permitProbeMsg:
		m.permit.observe(msg.at, msg.up, msg.ok)
		return m, nil

	case quietProbeMsg:
		m.quiet.observe(msg.anchor, msg.dialog, msg.ok, time.Now())
		return m, nil

	case trustProbeMsg:
		m.trust.observe(msg.up, msg.ok, time.Now())
		return m, nil

	case shellProbeMsg:
		m.bg.observeShellProbe(msg.id, msg.path, msg.alive, msg.ok, time.Now())
		return m, nil

	case summarizerMsg:
		m.acquiringKey = false
		if msg.s == nil || m.summarizer != nil {
			return m, nil
		}
		m.summarizer = msg.s
		// Seed the status lines now, mirroring Init and switchSession: the
		// session may sit idle indefinitely, so waiting for an edge could mean
		// waiting forever — the exact failure lazy acquisition exists to fix.
		if !m.canSummarize(msg.at) {
			return m, nil
		}
		return m, m.issueSummarize()

	case summaryMsg:
		// Clear the in-flight flag FIRST and unconditionally: this message is
		// the call's completion whatever else we do with it, and returning
		// early with the flag still held would wedge the summarizer for the
		// life of the process.
		m.summarizing = false
		// Advance the rate floor FIRST and unconditionally, same reasoning as
		// clearing the in-flight flag above: the call was issued and billed
		// whatever we do with its result. Advancing only for a kept (non-stale)
		// reply leaves the floor stuck at its initial value under a
		// session-rotation flap, where the reply always lands after the next
		// rotation and so is always stale, which makes canSummarize permanently
		// true and fires a fresh call on every single rotation, unbounded.
		m.lastSummaryAt = msg.at
		// Stale: the session rotated while this call was in flight, so its
		// topic/now describe a session we are no longer watching. Drop it —
		// storing it would also make it the next call's prevTopic, which the
		// prompt asks the model to keep verbatim.
		if msg.gen != m.summaryGen {
			return m, nil
		}
		if msg.err == nil {
			m.noteTopic(msg.summary.Topic)
			m.summaryRetry = false
			m.summaryNotice = ""
			m.summaryClientErrs = 0
			m.summary = msg.summary
			return m, m.tabCmdFor(msg.summary)
		}
		// A placeholder reply can only recur until new events arrive, so it does
		// not arm the retry flag; every other failure is worth retrying — but
		// only when the pane is showing the raw-prompt fallback, where staying
		// broken is otherwise permanent for an idle session. A placeholder
		// CLEARS the flag rather than merely not setting it: a transport failure
		// may have armed it, and the retry that then lands a placeholder proves
		// the transcript is too thin — looping further bills a call every floor
		// interval that can only fail the same way.
		//
		// What picks the pane back up when those new events DO arrive is
		// shouldSummarizeFromGrowth, not an edge. This comment used to say the
		// events would bring their own edge, and that is false for the case a
		// placeholder is most likely to come from: the seed call fired at
		// startup against an empty transcript, followed by a first turn that
		// runs for minutes without ever crossing busy→ended.
		//
		// A refused or cut-off answer is the same: the model would answer
		// the same transcript the same way.
		var gone *modelGoneError
		if errors.As(msg.err, &gone) {
			m.summaryNotice = gone.Notice()
		} else if notice, ok := summaryClientError(msg.err); ok {
			m.summaryClientErrs++
			if m.summaryClientErrs >= summaryClientErrNotice {
				m.summaryNotice = notice
			}
		}
		if errors.Is(msg.err, errPlaceholderSummary) || errors.Is(msg.err, errModelRefused) || errors.Is(msg.err, errAnswerCutOff) {
			m.summaryRetry = false
		} else if m.summary == (Summary{}) {
			m.summaryRetry = true
		}

	case claudeRestartMsg:
		m.claudeRestartNote = msg.note
		m.claudeRestartNoteAt = time.Now()
		m.claudeRestartBusy = false
		// The pane claude now runs in: a recreated one the poll has not seen,
		// and may never list if that claude dies at once (see
		// claudeRestartMsg). The next `c` then respawns it in place.
		//
		// Not for a pinned head, which tracks no claude pane (pollClaude): the
		// permit, quiet and trust probes aim at claudePane, and after `n` that
		// pane runs a session the pinned head is not watching. Its next `c`
		// still finds the restarted pane, live or dead, by the claude command
		// option it carries (findClaudePane): a recreate sets it, and the
		// launcher set it on every pane it started, which a respawn keeps.
		// (A pane from before the launcher recorded the option has none; a
		// pinned head on one is left as it was before this pane was known.)
		if msg.pane != "" {
			if m.followActive {
				m.claudePane = msg.pane
			}
			// claude is starting there; a poll already in flight may still
			// say it is gone, and is ignored (see restartGen).
			m.claudeGone = false
			m.restartGen++
		}

	case shellSplitMsg:
		m.shellSplitNote = msg.note
		m.shellSplitNoteAt = time.Now()

	case teardownSentMsg:
		if msg.leftTyped {
			// Text sits unsubmitted in claude's prompt: say so on the chip
			// even if this answer is dropped below, or the next Enter at the
			// desk submits it unannounced. A current answer aborts with the
			// same note.
			m = m.setLeftTypedNote(msg.note, time.Now())
			teardownLogf("send answer left text typed: phase=%v gen=%d note=%q", m.teardown, msg.gen, msg.note)
		}
		// showDropped puts a dropped answer's dialog-closed note on the chip:
		// the Escape answered a dialog before the commit was cancelled, and
		// nothing else says so. A note that is not left-typed joins any
		// live left-typed warning, after it (setTeardownNote). A left-typed
		// note is already on the chip (above) as the warning itself,
		// replacing any live one: its send's C-u ran first, so the text the
		// earlier warning was about was erased.
		//
		// A dropped SUCCESS (pane set) means the keys went in after all (an
		// unverified one: may have): the cancel came too late to stop the
		// Enter. Nothing else would say so,
		// and for "/exit" claude may now exit under a chip that reads idle.
		// One sent after an Escape (dialogClosed) says the dialog closed too.
		showDropped := func(m model) model {
			late := func(note string) string {
				if msg.dialogClosed {
					return dialogClosedPrefix + note
				}
				return note
			}
			if msg.pane != "" && msg.unverified {
				// Nothing confirmed the Enter: /exit was submitted, or still
				// sits typed. A warning either way, kept like a left-typed
				// one; nothing is typed to clear it, since the attempt it
				// belonged to is over and someone may be using the prompt.
				// The warning is the bare teardownSentUnverifiedLateNote,
				// after any other live left-typed warning (both may hold),
				// unless that warning already holds it as one of its
				// "; "-separated parts (it then stays as is); an Escape before it goes in the note
				// after the warning, so a later note rebuilt from the
				// warning (setTeardownNote) does not repeat the
				// dialog-closed part.
				warnLogf("unverified send landed after a cancel: %q to %s may be submitted or left typed phase=%v gen=%d current=%d dialogClosed=%v", msg.sent, msg.pane, m.teardown, msg.gen, m.teardownGen, msg.dialogClosed)
				now := time.Now()
				warn := teardownSentUnverifiedLateNote
				if live := m.leftTypedWarning(now); live != "" {
					if slices.Contains(strings.Split(live, "; "), warn) {
						warn = live
					} else {
						warn = live + "; " + warn
					}
				}
				note := ""
				if msg.dialogClosed {
					note = "dialog closed before " + msg.sent
				}
				m = m.withLeftTypedWarning(warn, note)
				m.teardownNoteAt = now
				return m
			}
			if msg.pane != "" {
				warnLogf("send landed after a cancel: %q submitted to %s phase=%v gen=%d current=%d dialogClosed=%v", msg.sent, msg.pane, m.teardown, msg.gen, m.teardownGen, msg.dialogClosed)
				return m.setTeardownNote(late(teardownSentLateNote(msg.sent)), time.Now())
			}
			if msg.dialogClosed && !msg.leftTyped {
				m = m.setTeardownNote(msg.note, time.Now())
			}
			return m
		}
		if m.teardown == teardownReady && msg.gen == m.teardownGen {
			// The current arm's own wrap-up answer, landing after the gate
			// opened on the transcript's evidence: nothing was cancelled, so
			// it is not reported as a late send. A success shows its C-u ran,
			// clearing any left-typed warning as the success path below
			// does. A failure is logged but changes nothing, since the gate
			// already proved the wrap-up ran: a left-typed one is already on
			// the chip (above) and in the warning log (teardownSendCmd); any
			// other goes to the warning log here, since nothing else records
			// that this send failed.
			teardownLogf("late wrap-up answer in ready gen=%d note=%q pane=%q", msg.gen, msg.note, msg.pane)
			if msg.note != "" && !msg.leftTyped {
				warnLogf("teardown: late wrap-up send failed after the gate opened gen=%d: %s", msg.gen, msg.note)
			}
			if msg.note == "" && msg.pane != "" && !msg.unverified {
				m = m.clearLeftTypedAfterSend()
			}
			return m, nil
		}
		if m.teardown != teardownSent && m.teardown != teardownExiting {
			// Cancelled while the send was in flight.
			teardownLogf("dropped send answer after cancel phase=%v gen=%d note=%q pane=%q", m.teardown, msg.gen, msg.note, msg.pane)
			return showDropped(m), nil
		}
		if msg.gen != m.teardownGen {
			// An answer for an earlier arm or commit, cancelled and replaced
			// while its send was in flight: it says nothing about this one.
			teardownLogf("dropped stale send answer gen=%d current=%d note=%q", msg.gen, m.teardownGen, msg.note)
			return showDropped(m), nil
		}
		if msg.note != "" {
			note := msg.note
			if m.teardown == teardownExiting && !msg.keepNote && !msg.blocked {
				// This send was the "/exit", not the wrap-up command — its
				// failure note ("wrap-up didn't submit") would be a lie here.
				// Reuse the exit-timeout wording instead of inventing a
				// fourth abort reason. A note that already names why the
				// send failed (keepNote: "a dialog is still open",
				// "couldn't submit /exit") is kept as is, and so is a
				// blocked note: it names the dialog the human has to answer
				// (see exitBlockedNote).
				note = "claude didn't exit"
			}
			// abortTeardown keeps a live left-typed warning (this answer's
			// own, set above, or one an earlier attempt left) ahead of the
			// note. A failure answer never clears one, even if its C-u ran:
			// erring toward the warning is the safe direction. A remote
			// send already wrote this failure's summary to the warning log
			// (remoteExitCmd): the abort does not write it again. A desk
			// answer's remoteExitWarned value is ignored: the abort warns
			// only when endRemoteAt is set.
			m = m.abortTeardownWith(note, time.Now(), remoteExitWarned(msg))
			return m, nil
		}
		if msg.unverified {
			// Nothing confirmed the Enter: /exit may still be typed, so this
			// is no proof that the prompt was cleared. The exit wait decides,
			// and an abort out of it says /exit may be left typed.
			teardownLogf("unverified send answer gen=%d pane=%q: waiting for the exit", msg.gen, msg.pane)
			m.teardownSentUnverified = true
		} else {
			m = m.clearLeftTypedAfterSend()
		}
		if msg.dialogClosed {
			// The Escape closed claude's dialog before the /exit: an abort
			// out of the exit wait says so (see teardownEscaped).
			m.teardownEscaped = true
		}
		if m.teardown == teardownExiting {
			m.teardownExitPane = msg.pane
		}

	case unverifiedExitClearedMsg:
		return m.applyUnverifiedExitCleared(msg, time.Now()), nil

	case mainDirtyMsg:
		m.mainDirtyProbing = false
		if msg.dirtied {
			// One-way: the main checkout was dirtied on this session's watch.
			// Later probes are pointless (mainDirtyProbeDue stops them), and
			// a cleanup that makes the tree match the baseline again does not
			// un-happen the edit that was made there.
			m.mainDirtied = true
		}
		return m, nil

	case teardownProbeMsg:
		if m.teardown != teardownSent {
			// A late ready-gate probe: teardownProbing now belongs to
			// whatever this phase has in flight (the exit wait's claudeGone
			// probe); the commit and the abort each cleared it already.
			return m, nil
		}
		if msg.gen != m.teardownGen {
			// A probe from an earlier arm (esc, then a re-arm, while it was in
			// flight): its evidence is for the old arm, and teardownProbing
			// belongs to the current arm's own probe, so it is left alone.
			teardownLogf("dropped stale ready-gate probe gen=%d current=%d", msg.gen, m.teardownGen)
			return m, nil
		}
		m.teardownProbing = false
		if m.teardownAuto && !m.teardownInWorktree {
			// Auto-armed without worktree evidence: the gate needs the
			// wrap-up's own success bar. Same freshness requirement as the
			// worktree path below.
			//
			// A probe issued before an esc → re-arm boundary can still land
			// here after the model has moved on; checkedClean is what marks
			// it as answering the cleanliness question at all — without it, a
			// worktree-mode probe's zero-value cleanReason ("") would read as
			// "clean" and could open the gate on evidence that was never
			// gathered.
			if !msg.checkedClean {
				return m, nil
			}
			if m.teardownSubmitted && teardownAutoGateOpen(m.state.Kind, false, false, msg.cleanReason) {
				m.teardown = teardownReady
				m.teardownAt = time.Now()
				m.teardownBlocked = false
				m.teardownBlockReason = ""
				return m, nil
			}
			m.teardownBlocked = m.teardownSubmitted && teardownTurnEnded(m.state.Kind) && msg.cleanReason != ""
			if m.teardownBlocked {
				m.teardownBlockReason = msg.cleanReason
			}
			return m, nil
		}
		// A stale probe from the other mode is the same risk as above, mirror
		// image: this path wants a worktree-goneness reading, so a probe that
		// actually checked cleanliness is ignored rather than misread as
		// worktreeGone's zero value (false, which is at least safe — but only
		// by accident, and the next tick re-probes properly either way).
		if msg.checkedClean {
			return m, nil
		}
		// teardownSubmitted is required, not just the gate: m.state.Kind is
		// only as fresh as the last dataMsg, so a probe returning a second
		// after arming can be judged against a StateIdle that was captured
		// before the wrap-up command was even typed. Without this, the gate
		// would open — and invite the irreversible second press — while the
		// wrap-up had barely started. It cannot deadlock: an empty
		// teardown.command sets teardownSubmitted at arm time, and a wrap-up
		// that never submits aborts at teardownSubmitTimeout.
		if m.teardownSubmitted && teardownGateOpen(m.state.Kind, m.teardownInWorktree, msg.worktreeGone) {
			m.teardown = teardownReady
			m.teardownAt = time.Now()
			m.teardownBlocked = false
			m.teardownBlockReason = ""
			return m, nil
		}
		// The turn is over and the worktree is still there: the wrap-up
		// bailed. Say so and keep polling — the user may still be answering.
		// Same freshness requirement as the gate above, for the same reason
		// and one more: "worktree still present" would otherwise accuse a
		// wrap-up that has not started yet, and it also throttles the probe
		// (teardownProbeDue).
		m.teardownBlocked = m.teardownSubmitted &&
			m.teardownInWorktree && teardownTurnEnded(m.state.Kind)

	case recordWrittenMsg:
		// A tmux session renamed since the last heartbeat now has a record
		// under both names pointing at the same conversation — delete the
		// stale one so a reboot within lostClusterWindow of the rename
		// doesn't offer to resume the same session_id twice.
		if m.recordName != "" && msg.name != m.recordName {
			removeSessionRecord(sessionRecordDir(), m.recordName)
		}
		m.recordName = msg.name
		if msg.at.After(m.lastRecordAt) {
			m.lastRecordAt = msg.at
		}
		m.recordRetry = false
		return m, nil

	case recordRetryMsg:
		m.recordRetry = true
		return m, nil

	case claudeGoneMsg:
		if msg.gen != m.teardownGen {
			// A probe from an earlier exit wait, superseded by a newer arm or
			// commit while in flight: it says nothing about this one, and
			// teardownProbing belongs to the current phase's own probe (every
			// gen bump leaves it false), so it is left alone. No kill.
			teardownLogf("dropped stale claude-gone probe gen=%d current=%d gone=%v", msg.gen, m.teardownGen, msg.gone)
			return m, nil
		}
		m.teardownProbing = false
		if m.teardown == teardownIdle && msg.gone && msg.gen != 0 {
			// The probe was in flight when this exit wait aborted, and claude
			// has since left its pane: the /exit landed after all, but the
			// abort already told the phone the session stays. Nothing kills
			// it now (nobody asked any more); the warning log says why the
			// session went quiet. This fires only if a probe was in flight
			// at the abort: claude leaving later goes unnoticed here.
			warnLogf("claude exited after the end was aborted; session left standing gen=%d self=%s jsonl=%s",
				msg.gen, m.selfPane, m.jsonlPath)
			return m, nil
		}
		if m.teardown != teardownExiting || !msg.gone || m.killing() {
			return m, nil
		}
		// claude has left the pane, so an unverified /exit did land: a
		// failed kill from here on must not say it may be left typed.
		m.teardownSentUnverified = false
		m.teardownEscaped = false
		// Ended on purpose: kept in closed/ for undo, never offered by
		// reboot restore. Moved before the kill, since a kill that lands
		// takes the head with it; a failed kill writes the heartbeat record
		// back and drops the closed copy (abortKillFailed, killFailedMsg).
		if err := closeSessionRecord(heartbeatDirFn(), closedDirFn(), m.recordName, time.Now()); err != nil {
			warnLogf("couldn't keep closed session record name=%s err=%v", m.recordName, err)
		}
		kill := tagKillFailed(m.teardownGen, killSessionCmd(m.selfPane))
		if kill != nil {
			// The deadline's start, only for a kill actually issued.
			m.teardownKillAt = time.Now()
		}
		return m, kill

	case killFailedMsg:
		if m.teardown == teardownIdle && msg.gen == m.teardownGen {
			// This commit's kill, failing after the teardownKillTimeout
			// deadline already aborted it. That abort wrote the record back
			// only if has-session then said the session stood; this failure
			// says it does, so write it now (with a retry, as
			// abortKillFailed does) rather than leave the session out of
			// reboot restore until the next heartbeat.
			warnLogf("kill failed after its deadline abort gen=%d err=%v; rewriting the session record", msg.gen, msg.err)
			if m.selfPane == "" || m.sessionID == "" {
				return m, nil
			}
			now := time.Now()
			m.dropClosedRecordFn()()
			m.recordRetry = true
			return m, writeRecordCmd(m.selfPane, sessionRecordDir(), m.sessionRecordFor(now), now)
		}
		if m.teardown != teardownExiting {
			logf := teardownLogf
			if msg.gen != m.teardownGen {
				// An earlier commit's kill failing after a re-arm: the
				// session it was to end still stands, and nothing else
				// records that.
				logf = warnLogf
			}
			logf("dropped kill failure outside exiting phase=%v gen=%d current=%d err=%v", m.teardown, msg.gen, m.teardownGen, msg.err)
			return m, nil
		}
		if msg.gen != m.teardownGen {
			warnLogf("dropped stale kill failure gen=%d current=%d err=%v", msg.gen, m.teardownGen, msg.err)
			return m, nil
		}
		// claude has exited but the session still stands: say so, rather
		// than let the exit wait time out as "claude didn't exit".
		return m.abortKillFailed(time.Now(), false)

	case creditMsg:
		m.credits = mergeCreditResult(m.credits, msg.credits, time.Now())
		m.creditsLoading = false
		m.creditCheckedAt = creditReadStamp(msg.credits, time.Now())
		return m, nil
	case prTickMsg:
		// A file read most ticks; sharedPRStatus decides when gh runs.
		// A newly linked PR waits at most one tick for the head-branch lookup
		// that decides whether it is the session's.
		return m, tea.Batch(m.prStatusCmds(), prStatusTickCmd())

	case prStatusMsg:
		m.prStatuses = m.withPRStatus(msg.key, msg.status)
		return m, nil

	case usageTickMsg:
		// The tick itself never stops: it is a file read, and it is how a pane
		// picks up rows another pane fetched. Whether it may also SPAWN is the
		// single gate in usageMaySpawn.
		return m, usageCmd(m.usageCachePath, m.rateLimitsPath, m.claudeConfigDir, m.usageMaySpawn(time.Now()))

	case usageMsg:
		if msg.err != nil {
			// get_usage is Experimental and the spawn can fail for a dozen
			// reasons. Keep whatever rows we already have, tell the user
			// nothing, and try again on the next tick.
			return m, usageTick()
		}
		if !usageAnswered(msg.usage) {
			// A lost single-flight race with an empty cache on disk. Keep the
			// rows we have rather than blanking them, and try again.
			return m, usageTick()
		}
		if !msg.usage.Fetched {
			// A cache read: this pane's credentials and this pane's plan had
			// nothing to do with it. Take the rows — that is how a pane picks
			// up what another pane fetched — and touch nothing else. The spawn
			// window is a statement about OUR credentials and OUR plan, and
			// re-deriving it from a file on every tick would break it both
			// ways: one pane's Bedrock verdict would quiet all of them, and a
			// cache that keeps reading back "no rows" would re-arm the window
			// on every read, turning a six-hour delay into the permanent latch
			// this replaced.
			m.modelWindows = msg.usage.Models
			return m, usageTick()
		}
		if !msg.usage.Available {
			// Not a Claude.ai subscriber SESSION — this pane's own credentials
			// (API key, Bedrock, Vertex, missing scope). Quiet the spawns and
			// leave modelWindows alone: the verdict is about this process, not
			// about the account, so rows another pane fetched for the same
			// machine stay on screen.
			m.usageQuietUntil = msg.usage.FetchedAt.Add(usageQuietPeriod)
			return m, usageTick()
		}
		m.modelWindows = msg.usage.Models
		if usageNothingToShow(msg.usage) {
			// A real answer of ours with no model rows and no weekly window —
			// nothing here renders (a weekly window backfills the meters, so
			// it keeps the loop going), so
			// back the spawns off rather than paying for the same nothing
			// every usageTTL for the life of the pane.
			m.usageQuietUntil = msg.usage.FetchedAt.Add(usageQuietPeriod)
		} else {
			m.usageQuietUntil = time.Time{}
		}
		return m, usageTick()
	}

	return m, nil
}

func (m model) View() string {
	if !m.ready {
		return "Loading..."
	}
	if m.helpVisible {
		return renderHeadHelp(m.width, m.height, m.helpOffset)
	}

	// Pin the status block to the TOP of the pane: state and meters lead,
	// prompt context follows as room allows. Below height 2 there's no room
	// for a split state/meters view, so fall back to today's single packed
	// statusbar (branch and worktree chips included, capped at
	// packedChipCells display cells).
	now := time.Now()
	var lines []string
	switch {
	case m.height <= 1:
		lines = []string{renderStatusbar(m, now, m.worktreeChip())}
	case m.height == 2:
		lines = []string{renderStateLine(m, now), renderMetersLine(m, now)}
	default: // height >= 3
		// Context rows fill whatever is left under the state and meters lines,
		// in contextRows order — subject first, so a pane too short for the
		// whole set drops from the BOTTOM, losing the least specific rows.
		rows := m.contextRows()
		room := m.height - 2
		if room == 1 && len(rows) > 1 && strings.TrimSpace(rows[0].text) == "" {
			// One row, and the SUBJECT is the empty one: rendering its "—"
			// placeholder over a populated row below would trade real context
			// for none. The only case where the subject does not lead.
			rows = rows[1:]
		}
		if len(rows) > room {
			rows = rows[:room]
		}
		lines = []string{renderStateLine(m, now), renderMetersLine(m, now)}
		for i, r := range rows {
			lines = append(lines, renderPromptLine(r.label, r.text, m.width, i == 0))
		}
	}
	fill := m.height - len(lines)
	if fill < 0 {
		fill = 0
	}
	return strings.Join(lines, "\n") + strings.Repeat("\n", fill)
}

// summarized reports whether the Haiku summary is driving the pane's leading
// two context rows, as opposed to the keyless first/last fallback. Both halves
// have to be present: promptRows will not mix a topic with a raw prompt.
func (m model) summarized() bool {
	return m.summary.Topic != "" && m.summary.Now != ""
}

// promptRows resolves the two leading context rows. The Haiku summary is
// preferred; with no summary yet — no API key, a failed call, or nothing back —
// the pane falls back to the raw first/last prompts, so nothing regresses
// without a key.
//
// The top row is the SUBJECT in both cases (the topic, or the prompt that
// opened the session) and the bottom row qualifies it. View leans on that:
// the top row is the emphasized one, and the one that survives when only a
// single context row fits.
func (m model) promptRows() (topLabel, top, bottomLabel, bottom string) {
	if m.summarized() {
		return "topic", m.summary.Topic, "now  ", m.summary.Now
	}
	if m.summaryNotice != "" {
		return "first", m.firstPrompt, "note ", m.summaryNotice
	}
	return "first", m.firstPrompt, "last ", m.lastPrompt
}

// contextRow is one labelled line of prompt context under the meters.
type contextRow struct {
	label string
	text  string
}

// contextRows is every context row this pane wants to draw, in top-to-bottom
// order: the summary pair from promptRows, then the raw prompts head.show_last
// and head.show_first turn on.
//
// The order is deliberate and runs oldest-LAST. `last` sits directly under the
// summary because it is the row that moves — the thing you just typed, next to
// the summarizer's account of it — while `first` has stopped changing by the
// time a session is long enough to need either, so it goes at the bottom where
// dropping it costs least. View sizes off this list from the top, and
// bin/ondeck sizes the PANE off the same config (see HeadConfig.Rows), so
// under normal launches the whole list fits.
//
// On the keyless fallback the two leading rows already ARE first/last, so the
// toggles are skipped rather than printing the same prompt twice.
func (m model) contextRows() []contextRow {
	topLabel, top, bottomLabel, bottom := m.promptRows()
	rows := []contextRow{{topLabel, top}, {bottomLabel, bottom}}
	if !m.summarized() {
		return rows
	}
	if m.showLast {
		rows = append(rows, contextRow{"last ", m.lastPrompt})
	}
	if m.showFirst {
		rows = append(rows, contextRow{"first", m.firstPrompt})
	}
	return rows
}

// renderPromptLine renders a single prompt as a background-filled line,
// collapsing whitespace and truncating to width. The label (e.g. "first" or
// "last") is shown dimmed before the prompt text to disambiguate stacked
// lines. emphasized lifts the prompt text — not the label or the marker — to
// promptEmphasisStyle, which is how the subject row outranks the row below it.
func renderPromptLine(label, prompt string, width int, emphasized bool) string {
	if width < 1 {
		width = 1
	}
	text := strings.Join(strings.Fields(prompt), " ")
	if text == "" {
		text = "—"
	}
	prefix := "❯ "
	if label != "" {
		prefix = label + " ❯ "
	}

	avail := width - 2 // columns inside the " "..." " padding below
	if avail < 1 {
		avail = 1
	}

	// Truncate the plain string (no ANSI escapes) so rune counting stays
	// accurate, then style the surviving fragments. Split at the prefix so the
	// label and the text can be styled independently; a truncation short enough
	// to bite into the prefix itself leaves nothing to emphasize and takes the
	// whole line as head.
	content := truncateRunes(prefix+text, avail)
	head, tail := content, ""
	if pr := []rune(prefix); len([]rune(content)) > len(pr) {
		head, tail = prefix, string([]rune(content)[len(pr):])
	}

	// Every fragment is styled explicitly, including the gray ones. lipgloss
	// terminates an inner Render with a full reset, which clears the OUTER
	// promptStyle's foreground for everything after it — so a line that let
	// the wrapper below color its text lost that color from the label onward
	// and rendered the rest at the terminal's default foreground. That is the
	// same foreground the emphasized row inherits, which would collapse the
	// two rows' colors into one and leave weight as the only difference.
	textStyle := promptStyle
	if emphasized {
		textStyle = promptEmphasisStyle
	}
	if label != "" && strings.HasPrefix(head, label) {
		head = promptLabelStyle.Render(label) + promptStyle.Render(strings.TrimPrefix(head, label))
	} else {
		head = promptStyle.Render(head)
	}
	if tail != "" {
		tail = textStyle.Render(tail)
	}
	return promptStyle.Width(width).Render(" " + head + tail + " ")
}

// clipLine is the final guard applied to a fully-assembled line just before
// it's handed to a lipgloss Style.Width(w).Render() call. lipgloss WRAPS
// content wider than the styled width onto multiple terminal lines rather
// than clipping it, which breaks View's one-row-per-line invariant. clipLine
// returns line unchanged when it already fits in width display cells;
// otherwise it ANSI/display-width-aware truncates it down to width (ellipsis
// included), so the rendered cell width can never exceed width.
func clipLine(line string, width int) string {
	if width < 0 {
		width = 0
	}
	if lipgloss.Width(line) <= width {
		return line
	}
	return ansi.Truncate(line, width, "…")
}

// defaultBarW is the gauge bar width used everywhere except the dedicated
// meters line, which grows its bars to fill the pane (see renderMetersLine).
const defaultBarW = 10

// ctxSegment renders the "ctx <bar> <pct>%" gauge segment shared by
// renderStatusbar and renderMetersLine. barW is the bar's cell width.
func ctxSegment(m model, barW int) string {
	return fmt.Sprintf("ctx %s %d%%",
		renderBar(barW, m.contextPct, thresholdColor(m.contextPct)),
		int(m.contextPct+0.5))
}

// truncateRunes clips s to at most max runes, marking elision with an ellipsis.
func truncateRunes(s string, max int) string {
	if max < 1 {
		max = 1
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}

// teardownChipText renders this model's teardown chip, or "" when there is
// nothing to show.
//
// A cleanliness block names the directory it was read from — the basename of
// the gate target, which is a subdirectory's own name when the session sits
// below its checkout's root, and nothing when no target is known: the gate may be
// judging a directory other than the one the user is looking at, and "dirty
// tree" alone sends them to check the wrong one.
func (m model) teardownChipText(now time.Time) string {
	if m.teardown == teardownExiting && m.killing() &&
		!m.teardownKillEscAt.IsZero() && now.Sub(m.teardownKillEscAt) < teardownNoteTTL {
		return "⏻ " + teardownKillEscNote
	}
	if m.teardown == teardownExiting && m.teardownLate && !m.killing() {
		return "⏻ " + stillClosingNote + teardownEscHint
	}
	reason := m.teardownBlockReason
	if reason != "" && m.teardownWorkDir != "" {
		reason += " in " + filepath.Base(m.teardownWorkDir)
	}
	return teardownChip(m.teardown, m.teardownBlocked, m.teardownAuto, reason, m.teardownNote, m.teardownNoteAt, now)
}

// teardownSentUnverifiedLateNote is the chip's warning for an unverified
// send answer (teardownSentMsg.unverified) dropped after its attempt was
// cancelled: the /exit may have been submitted, or may still sit typed.
const teardownSentUnverifiedLateNote = "/exit may be submitted or left typed in prompt"

// teardownSentLateNote is the chip note for a send whose success answer
// arrived after its attempt was cancelled: sent (the text submitted) went in
// regardless.
func teardownSentLateNote(sent string) string {
	if sent == exitCommandText {
		return "/exit was already sent; claude may exit"
	}
	if sent == "" {
		return "the keys were already sent"
	}
	return "wrap-up was already sent"
}

// killing reports the kill in flight: claudeGoneMsg reported claude gone and
// started killSessionCmd (teardownKillAt is set). While it holds the exit
// wait neither re-probes (each probe would start another kill) nor applies
// teardownExitTimeout (a "claude didn't exit" abort would publish a false
// failed verdict while the kill is still running), and esc is ignored
// (claude is already gone and the kill cannot be called back), as is a
// session rotation (switchSession). Any abortTeardown ends it (a
// killFailedMsg, the teardownKillTimeout deadline), and so does a new
// commit; a kill that lands takes the head with the session.
func (m model) killing() bool { return !m.teardownKillAt.IsZero() }

// teardownKillEscNote answers an esc pressed while the kill is in flight.
const teardownKillEscNote = "closing the tmux session; esc can't stop it"

const (
	summarizingChip = "⟳ summarizing"
	pinnedChip      = "⬚ pinned"
)

// statusChip picks the one chip both status layouts have room for. The order is
// transient-and-actionable, then transient, then ambient:
//
//   - an armed teardown is the only one the user must answer;
//   - the claude-restart ladder (armed prompt, or a fresh outcome note) is
//     the answer to a key the user just pressed;
//   - claudeGoneChip: with no claude running, nothing below it is current;
//   - a refresh in flight is the sole feedback that `s` registered, and it
//     clears itself within a second or two;
//   - the pin is a mode that stays until toggled, and its effect is visible in
//     the tab itself, so it is the one that can afford to yield.
//
// Shared by renderStateLine and renderStatusbar so the two layouts cannot
// disagree about which chip won.
func (m model) statusChip(now time.Time) string {
	if td := m.teardownChipText(now); td != "" {
		return td
	}
	if rc := claudeRestartChip(m.claudeRestartArmed, m.claudeRestartBusy, m.resumableSession() != "", m.claudeRestartNote, m.claudeRestartNoteAt, now); rc != "" {
		return rc
	}
	if m.claudeGone {
		return claudeGoneChip
	}
	if sc := shellSplitChip(m.shellSplitNote, m.shellSplitNoteAt, now); sc != "" {
		return sc
	}
	if m.summarizing {
		return summarizingChip
	}
	if m.tabPinned {
		return pinnedChip
	}
	return ""
}

// conductRawFor is the conduct value the chip should render at now: a pending
// space request's mode while its window stands, else the last real read. The
// pending value is minted fresh on every call rather than stored, so it can
// never go stale under a slow render — the window, not a heartbeat, is what
// ends it. Shared by renderStateLine and renderStatusbar, like statusChip.
func (m model) conductRawFor(now time.Time) string {
	if m.conductPendingMode != "" && now.Before(m.conductPendingUntil) {
		return conductPublishValue(m.conductPendingMode, now)
	}
	return m.conductRaw
}

// renderStatusbar packs state and budget info onto a single
// background-filled line at the bottom of the pane. Between the model and
// ctx segments it shows a chip segment assembled by chipSegment from two
// independent sources — m.sessionBranch for the branch half and chip (the
// worktree name, if non-empty) for the worktree half — capped to
// packedChipCells display cells, since this packed layout has no real width
// budget to hand chipSegment (the right-hand gauges are sized after this
// point).
func renderStatusbar(m model, now time.Time, chip string) string {
	dot := stateEmoji(m.state.Kind)
	durStr := "0:00"
	if !m.state.Since.IsZero() {
		durStr = formatDuration(now.Sub(m.state.Since))
	}

	leftParts := []string{fmt.Sprintf("%s %s %s", dot, m.state.Label(), durStr)}
	if m.modelName != "" {
		leftParts = append(leftParts, shortModel(m.modelName))
	}
	// The pin sits ahead of the chip, not after it: clipLine (below) only ever
	// truncates from the right, so whichever of the two is closer to the tail
	// disappears first as the pane narrows. The pin is the protected one,
	// because it reports a mode the user switched ON and can only turn off from
	// this pane — losing it would leave the tab frozen with nothing on screen
	// saying why. The worktree chip is merely descriptive and is re-derivable
	// from the session itself, so it is the one that should vanish first.
	//
	// Which of teardown / refresh / pin gets that slot is statusChip's call,
	// shared with renderStateLine so the two layouts cannot disagree. All of
	// them sit ahead of the worktree chip for the clipping reason above.
	if c := m.statusChip(now); c != "" {
		leftParts = append(leftParts, c)
	}
	if c := conductChipFor(m.conductRawFor(now), now, m.stayingTurn(), m.stayArm.waiting(now)); c != "" {
		leftParts = append(leftParts, c)
	}
	if c := m.deferChipText(); c != "" {
		leftParts = append(leftParts, c)
	}
	if c := m.prChipText(); c != "" {
		leftParts = append(leftParts, c)
	}
	if chip == noWorktreeWarning {
		// No glyph: this message is about having NO worktree, and the branch
		// chip below still renders beside it.
		leftParts = append(leftParts, chip)
		chip = ""
	}
	// This packed layout has no width budget to hand out — the right-hand
	// gauges are sized after this point — so the chips get a fixed cap and
	// clipLine remains the final guard, exactly as the single chip did before.
	// The cap is in display CELLS now, not runes: the old truncateRunes(chip,
	// 24) under-truncated a wide-rune name to 48 cells.
	if chips := chipSegment(m.sessionBranch, chip, packedChipCells); chips != "" {
		leftParts = append(leftParts, chips)
	}
	leftParts = append(leftParts, ctxSegment(m, defaultBarW))

	gs := rateGaugeParts(m, now, defaultBarW)
	rightParts := gs.parts

	left := strings.Join(leftParts, " · ")
	right := strings.Join(rightParts, " · ")
	leftW := lipgloss.Width(left)
	rightW := lipgloss.Width(right)

	var line string
	switch {
	case right == "":
		line = " " + left + " "
	case leftW+rightW+4 <= m.width:
		// Plenty of room — right-align the right group with a stretched gap.
		pad := m.width - leftW - rightW - 2
		if pad < 1 {
			pad = 1
		}
		line = " " + left + strings.Repeat(" ", pad) + right + " "
	case leftW+rightW+5 <= m.width:
		// Tight but everything fits inline with a single ` · ` joiner.
		line = " " + left + " · " + right + " "
	default:
		if gs.bars != nil {
			right = selectedGauges(gs, fitGaugeIndexes(gs, m.width-leftW-5))
			if leftW+lipgloss.Width(right)+5 <= m.width {
				line = " " + left + " · " + right + " "
			} else if gs.creditIndex < 0 || gs.creditIndex >= len(gs.parts) {
				line = " " + left + " "
			} else {
				line = " " + gs.parts[gs.creditIndex] + " "
			}
			break
		}
		// Too narrow even inline. Drop right-group items from the end
		// (eta → model rows → wk → burn → 5h) until packing left + " · " + right
		// fits.
		softLeft := gs.softIdx > 0
		for len(rightParts) > 0 {
			right = strings.Join(rightParts, " · ")
			if leftW+lipgloss.Width(right)+5 <= m.width {
				break
			}
			if softLeft && len(rightParts) > gs.softIdx-1 {
				// The off placeholder carries no budget: it goes first.
				rightParts = append(append([]string{}, rightParts[:gs.softIdx-1]...), rightParts[gs.softIdx:]...)
				softLeft = false
				continue
			}
			rightParts = rightParts[:len(rightParts)-1]
		}
		if len(rightParts) == 0 {
			line = " " + left + " "
		} else {
			line = " " + left + " · " + right + " "
		}
	}
	return statusbarStyle.Width(m.width).Render(clipLine(line, m.width))
}

// gaugeSet holds meter slots and the bars to widen when fitting them.
// A credit replacement stays in its original slot and survives narrowing.
type gaugeSet struct {
	// parts are in the fixed order callers drop from the end of:
	// 5h, wk, model rows…, eta.
	parts []string
	// barred is how many LEADING parts carry a bar. The eta is the only
	// bar-less part and is always last, so this is len(parts) or len(parts)-1.
	barred int
	// bars overrides the leading-bar convention for a credit replacement.
	bars        []bool
	creditIndex int // protected from width fitting when bars is non-nil
	// softIdx is 1 + the index of a part that carries no budget (the
	// collapsed "5h off"): fitting drops it before anything else. 0 = none.
	softIdx int
	// noBar lists leading parts that sit among the barred ones but draw no
	// bar (the off placeholders), so bar growth does not count them.
	noBar []int
}

func (gs gaugeSet) hasNoBar(i int) bool {
	for _, n := range gs.noBar {
		if n == i {
			return true
		}
	}
	return false
}

// rateGaugeParts builds the right-group budget gauges — 5h, wk, any per-model
// weekly rows, and (when there's enough burn-rate signal) a "empty in X" ETA —
// in the fixed order callers drop from when space is tight: eta, then model
// rows, then wk, then burn, then 5h. Returns an empty set when rate-limit data isn't
// available (m.rateOK == false). Shared by renderStatusbar and
// renderMetersLine so both panels build the identical gauge text from the same
// rules. barW is each gauge's bar cell width.
func rateGaugeParts(m model, now time.Time, barW int) gaugeSet {
	if !m.rateOK {
		return gaugeSet{}
	}
	return creditGauges(m.rateLimits, m.modelWindows, m.pctSamples, now, barW, m.credits)
}

// rateGauges is the model-independent core of rateGaugeParts, shared with the
// switchboard (swMetersLine) so both panels build the identical gauge text
// from the same raw data.
func rateGauges(rl RateLimits, models []ModelWindow, samples []pctSample, now time.Time, barW int) gaugeSet {
	return rateGaugesMode(rl, models, samples, now, barW, fiveHourModeFor(rl))
}

// fiveHourMode is how the 5h window is drawn.
type fiveHourMode int

const (
	// fiveHourOn draws the 5h bar and the burn gauge as usual.
	fiveHourOn fiveHourMode = iota
	// fiveHourOffPadded keeps the 5h and burn slots, dimmed ("off", "—"), so
	// the later columns still line up with rows whose window is on.
	fiveHourOffPadded
	// fiveHourOffCollapsed replaces the 5h slot with a short "5h off" and
	// drops the burn gauge.
	fiveHourOffCollapsed
)

// fiveHourOff reports whether an account has no 5h window: its cache read
// cleanly (callers check that) and the window carries no reset time. A real
// window always has one.
func fiveHourOff(rl RateLimits) bool {
	return rl.FiveHour.ResetsAt.Unix() <= 0
}

// fiveHourModeFor is the mode for a surface showing a single account: on, or
// collapsed when the window is off.
func fiveHourModeFor(rl RateLimits) fiveHourMode {
	if fiveHourOff(rl) {
		return fiveHourOffCollapsed
	}
	return fiveHourOn
}

// rateGaugesMode is rateGauges with the 5h mode chosen by the caller.
func rateGaugesMode(rl RateLimits, models []ModelWindow, samples []pctSample, now time.Time, barW int, mode fiveHourMode) gaugeSet {
	// Bars are colored by pace to the reset, not by fill (paceColor): a
	// nearly-full week that will end under the limit is not an alarm, and a
	// half-full one that will not is.
	fhPct := float64(rl.FiveHour.UsedPercent)
	wkPct := float64(rl.SevenDay.UsedPercent)
	// The spike-o-meter follows 5h because it is that bar's derivative: how
	// hard the window is filling right now, as percent of it per hour.
	// paceColor is the window-averaged view; this is the instant one. It
	// stays on the line at 0%/h when idle so the gauges beside it don't
	// reflow every time a turn starts or ends.
	perHour := burnPctPerHour(samples, now)
	wk := fmt.Sprintf("wk %s %d%%→%s",
		renderWeekBar(barW, wkPct, paceColor(rl.SevenDay.UsedPercent, rl.SevenDay.ResetsAt, weekWindow, now), rl.SevenDay.ResetsAt, now),
		rl.SevenDay.UsedPercent,
		rl.SevenDay.ResetsAt.Local().Format("Mon"))
	var parts []string
	soft, noBar := 0, []int(nil)
	switch mode {
	case fiveHourOffCollapsed:
		parts = []string{swStatusStyle.Render("5h off"), wk}
		soft, noBar = 1, []int{0}
	case fiveHourOffPadded:
		parts = []string{"5h " + swStatusStyle.Render("off"), "burn " + swStatusStyle.Render("—"), wk}
		noBar = []int{0, 1}
	default:
		parts = []string{
			fmt.Sprintf("5h %s %d%%→%s",
				renderBar(barW, fhPct, paceColor(rl.FiveHour.UsedPercent, rl.FiveHour.ResetsAt, fiveHourWindow, now)),
				rl.FiveHour.UsedPercent,
				rl.FiveHour.ResetsAt.Local().Format("3:04p")),
			fmt.Sprintf("burn %s %.0f%%/h", renderBar(barW, burnFillPct(perHour), burnColor(perHour)), perHour),
			wk,
		}
	}
	// Per-model weekly rows sit here — after wk, before the eta — so that the
	// drop-from-the-end order comes out as eta, models, wk, burn, 5h.
	for _, mw := range models {
		pct := float64(mw.UsedPercent)
		seg := fmt.Sprintf("%s %s %d%%",
			modelMeterLabel(mw.Name), renderWeekBar(barW, pct, paceColor(mw.UsedPercent, mw.ResetsAt, weekWindow, now), mw.ResetsAt, now), mw.UsedPercent)
		// A row with a percent but no parseable reset time still earns its
		// meter; only the arrow is dropped.
		if !mw.ResetsAt.IsZero() {
			seg += "→" + mw.ResetsAt.Local().Format("Mon")
		}
		parts = append(parts, seg)
	}
	barred := len(parts)

	rate := burnRatePctPerMin(samples, now)
	if rate > 0 && mode == fiveHourOn {
		eta := etaToEmptyPct(rl.FiveHour.UsedPercent, rate)
		if eta > 0 && now.Add(eta).Before(rl.FiveHour.ResetsAt) {
			parts = append(parts, "empty in "+formatDuration(eta))
		}
	}
	return gaugeSet{parts: parts, barred: barred, softIdx: soft, noBar: noBar}
}

// modelMeterLabelCells bounds a model gauge's label. The name is whatever the
// server sent, so a pathological one must not be allowed to eat the meter
// line; 12 is far above every name seen in practice ("Sonnet" is the longest
// at 6), so in real use this never truncates.
const modelMeterLabelCells = 12

// modelMeterLabel renders a server-supplied model label as a gauge prefix,
// lowercased to sit at the same weight as "5h", "wk" and "ctx" beside it:
// "Fable" → "fable", "Opus" → "opus".
//
// The name is spelled out rather than abbreviated. It used to be cut to three
// cells for compactness, which produced "fab" — read as noise next to "5h" and
// "wk" rather than as the name of a model, which is the whole point of the
// gauge. The meter line has a drop order for when space is genuinely tight;
// buying a few cells by making every label unreadable is not a trade worth
// making.
//
// The truncation counts runes rather than bytes so a non-ASCII label cannot be
// cut mid-rune into mojibake.
func modelMeterLabel(name string) string {
	lower := []rune(strings.ToLower(name))
	if len(lower) > modelMeterLabelCells {
		lower = lower[:modelMeterLabelCells]
	}
	return string(lower)
}

// Chip glyphs. "⎇" is a branch symbol and now means the branch; the worktree
// takes "⌂". Until this change the branch glyph fronted the WORKTREE name,
// which is how a session on `lobby-preview` inside the `align-context-meters`
// worktree came to report only the latter.
const (
	branchGlyph       = "⎇ "
	worktreeGlyph     = "⌂ "
	worktreeGlyphBare = "⌂"
	chipSep           = " · "
)

// packedChipCells caps the chips in the packed single-line layout, which
// cannot compute a real budget: its right-hand gauges are sized after the
// left group is built. 40 cells is the old 24-rune worktree cap plus room for
// a branch beside it.
const packedChipCells = 40

// chipSegment assembles the branch and worktree chips into at most avail
// display cells.
//
// The degradation order is fixed: the worktree name truncates, then falls back
// to its bare glyph, then the branch name truncates, then the branch drops
// entirely. The asymmetry is deliberate — a bare "⌂" still carries information
// (you are in a worktree) while a bare "⎇" carries none, since a session is
// always on some branch. The worktree name is also recoverable elsewhere: it
// names the tmux tab until Haiku takes over. The branch is nowhere else.
func chipSegment(branch, worktree string, avail int) string {
	if avail < 1 {
		return ""
	}
	b, w := "", ""
	if branch != "" {
		b = branchGlyph + branch
	}
	if worktree != "" {
		w = worktreeGlyph + worktree
	}

	switch {
	case b == "" && w == "":
		return ""
	case w == "":
		return fitChip(b, branchGlyph, "", avail)
	case b == "":
		return fitChip(w, worktreeGlyph, worktreeGlyphBare, avail)
	}

	sepW := lipgloss.Width(chipSep)
	bareW := lipgloss.Width(worktreeGlyphBare)
	bw := lipgloss.Width(b)

	// Rung 1: both in full.
	if bw+sepW+lipgloss.Width(w) <= avail {
		return b + chipSep + w
	}
	// Rung 2: truncate the worktree name, so long as a real character of it
	// survives; otherwise fall through to Rung 3's honest bare glyph.
	if t, ok := truncNamed(w, worktreeGlyph, avail-bw-sepW); ok {
		return b + chipSep + t
	}
	// Rung 3: the worktree down to its bare glyph.
	if bw+sepW+bareW <= avail {
		return b + chipSep + worktreeGlyphBare
	}
	// Rung 4: truncate the branch, still keeping the worktree glyph — and, as
	// in Rung 2, only if a real character of the branch name survives.
	if t, ok := truncNamed(b, branchGlyph, avail-sepW-bareW); ok {
		return t + chipSep + worktreeGlyphBare
	}
	// Rung 5: the worktree glyph alone.
	if bareW <= avail {
		return worktreeGlyphBare
	}
	return ""
}

// truncNamed fits chip (glyph + space + name) into room cells and reports
// whether any character of the NAME survived. Measuring the truncated result
// is the whole point: computing "will a character fit" from room alone is
// rune-count logic in disguise, and a two-cell first character defeats it.
// When it reports false the caller must degrade a rung rather than emit the
// result, which would be a glyph plus an ellipsis claiming elided content that
// never had room to exist.
func truncNamed(chip, glyph string, room int) (string, bool) {
	if room < 1 {
		return "", false
	}
	if lipgloss.Width(chip) <= room {
		return chip, true
	}
	t := ansi.Truncate(chip, room, "…")
	return t, lipgloss.Width(t) > lipgloss.Width(glyph)+1
}

// fitChip renders a lone chip within avail. bare is what remains when not even
// a truncated name fits — callers pass the worktree's glyph, which means
// something on its own, and "" for the branch, whose glyph does not.
func fitChip(chip, glyph, bare string, avail int) string {
	if t, ok := truncNamed(chip, glyph, avail); ok {
		return t
	}
	// No character of the name survives, so fall back to bare. At avail == 2
	// this leaves a cell unspent for the worktree, and that is correct, not an
	// optimization waiting to happen: the only way to fill both cells is "⌂…",
	// the very nameless-ellipsis form this ladder exists to prevent.
	if lipgloss.Width(bare) <= avail {
		return bare
	}
	return ""
}

// renderStateLine renders the top line of the new split layout: the state
// emoji, label, duration, model name, project badge, and (when the session has a branch
// and/or runs in a worktree) the branch and worktree chips assembled by
// chipSegment — given a real, computed width budget here, unlike the packed
// single-line statusbar's fixed cell cap. Only if the assembled line still
// doesn't fit the pane width does the chip segment itself shrink, via
// chipSegment's own degradation ladder; the state/model text never does.
func renderStateLine(m model, now time.Time) string {
	dot := stateEmoji(m.state.Kind)
	durStr := "0:00"
	if !m.state.Since.IsZero() {
		durStr = formatDuration(now.Sub(m.state.Since))
	}

	parts := []string{fmt.Sprintf("%s %s %s", dot, m.state.Label(), durStr)}
	if m.modelName != "" {
		parts = append(parts, shortModel(m.modelName))
	}
	if c := m.statusChip(now); c != "" {
		parts = append(parts, c)
	}
	if c := conductChipFor(m.conductRawFor(now), now, m.stayingTurn(), m.stayArm.waiting(now)); c != "" {
		parts = append(parts, c)
	}
	if c := m.deferChipText(); c != "" {
		parts = append(parts, c)
	}
	if b := breadcrumbText(m.lineage, m.projectEmoji, m.projectName, m.sessionName); b != "" {
		parts = append(parts, b)
	}
	// The PR follows the breadcrumb, as it follows the name in the lobby: it
	// identifies the work. It sits with the text that never shrinks, ahead of
	// the branch/worktree chips, which give way first as the pane narrows.
	if c := m.prChipText(); c != "" {
		parts = append(parts, c)
	}

	chip := m.worktreeChip()
	if chip == noWorktreeWarning {
		// Put the warning in with the state/model text, which never shrinks,
		// rather than the chip slot below, which is the first thing to give
		// way as the pane narrows. A worktree NAME is fine to lose — it is
		// re-derivable from the session. This warning is the entire visible
		// mitigation for a design risk and must not be the first casualty.
		// The branch chip still renders beside it: knowing which branch a
		// worktree-less session sits on is exactly what you need to act.
		parts = append(parts, chip)
		chip = ""
	}
	left := strings.Join(parts, " · ")

	avail := m.width - 2 // columns inside the " "..." " padding below
	if avail < 1 {
		avail = 1
	}
	sep := " · "
	chipAvail := avail - lipgloss.Width(left) - lipgloss.Width(sep)
	chips := ""
	if chipAvail > 0 {
		chips = chipSegment(m.sessionBranch, chip, chipAvail)
	}
	if chips == "" {
		return statusbarStyle.Width(m.width).Render(clipLine(" "+left+" ", m.width))
	}
	return statusbarStyle.Width(m.width).Render(clipLine(" "+left+sep+chips+" ", m.width))
}

// accountBadge is the account name in its colour plus one space: the badge
// the head's meters line and the lobby's meter rows and session rows share,
// so all of them look alike. "" for no account (single-account mode).
func accountBadge(name, hex string) string {
	if name == "" {
		return ""
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(name) + " "
}

// renderMetersLine renders the second line of the new split layout: the ctx
// bar followed by the same right-group budget gauges renderStatusbar packs
// on the right (5h, wk, per-model rows, eta), here joined left-to-right with
// " · " (no right-alignment needed since it has the full line to itself).
// Width fitting drops from the end while protecting a credit replacement.
// Surviving bars widen to consume the leftover columns.
func renderMetersLine(m model, now time.Time) string {
	avail := max(1, m.width-2)
	label := m.accountLabel
	if label == "" {
		label = m.account
	}
	badge := accountBadge(label, m.accountColor)
	if badge != "" {
		avail = max(1, avail-lipgloss.Width(badge))
	}
	build := func(barW int) gaugeSet {
		gs := rateGaugeParts(m, now, barW)
		out := gaugeSet{parts: append([]string{ctxSegment(m, barW)}, gs.parts...), barred: gs.barred + 1}
		if gs.softIdx > 0 {
			out.softIdx = gs.softIdx + 1
		}
		for _, n := range gs.noBar {
			out.noBar = append(out.noBar, n+1)
		}
		if gs.bars != nil {
			out.bars = append([]bool{true}, gs.bars...)
			out.creditIndex = gs.creditIndex + 1
		}
		return out
	}
	return statusbarStyle.Width(m.width).Render(clipLine(" "+badge+fitGaugeLine(build, avail)+" ", m.width))
}

// renderBar draws a styled progress bar at pct (0-100) with given width and
// solid fill color. Uses bubbles/progress for consistent character rendering.
func renderBar(width int, pct float64, color string) string {
	p := progress.New(
		progress.WithSolidFill(color),
		progress.WithoutPercentage(),
		progress.WithWidth(width),
	)
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return p.ViewAs(pct / 100.0)
}

// thresholdColor returns the bar fill color for a usage percentage:
// green default, yellow >=70, red >=85.
func thresholdColor(pct float64) string {
	switch {
	case pct >= 85:
		return "#EF4444"
	case pct >= 70:
		return "#FFCC00"
	default:
		return "#04B575"
	}
}

// shortModel renders a model id as "<family> <major>.<minor>" with an
// optional " 1M" suffix for the [1m] context variant. Examples:
//
//	claude-opus-4-7        → "opus 4.7"
//	claude-opus-4-7[1m]    → "opus 4.7 1M"
//	claude-haiku-4-5-20251 → "haiku 4.5"
//	(empty)                → "—"
func shortModel(m string) string {
	if m == "" {
		return "—"
	}
	suffix := ""
	if strings.HasSuffix(m, "[1m]") {
		suffix = " 1M"
		m = strings.TrimSuffix(m, "[1m]")
	}
	m = strings.TrimPrefix(m, "claude-")
	parts := strings.Split(m, "-")
	// A date stamp (8 digits) is never a minor version: "opus-5-20260101"
	// is major-only, not "opus 5.20260101".
	isMinor := func(s string) bool { return allDigits(s) && len(s) < 8 }
	if len(parts) >= 3 && allDigits(parts[1]) && isMinor(parts[2]) {
		return parts[0] + " " + parts[1] + "." + parts[2] + suffix
	}
	if len(parts) >= 2 && allDigits(parts[1]) {
		return parts[0] + " " + parts[1] + suffix
	}
	return m + suffix
}

// worktreeName extracts the Claude worktree name from a transcript path.
// Worktree sessions write transcripts under an encoded project dir that
// embeds the worktree location, e.g.
// ".../projects/-Users-x-repo--claude-worktrees-<name>/<session>.jsonl".
// Returns "" for non-worktree sessions.
func worktreeName(jsonlPath string) string {
	const marker = "--claude-worktrees-"
	dir := filepath.Base(filepath.Dir(jsonlPath))
	i := strings.LastIndex(dir, marker)
	if i < 0 {
		return ""
	}
	return dir[i+len(marker):]
}

// worktreeNameFromCwd extracts the Claude worktree name from a live cwd path,
// e.g. "/Users/x/repo/.claude/worktrees/feature-branch/sub/dir" -> "feature-branch". Only
// the single path component immediately after the marker is used, so a
// deeper cwd within the worktree still resolves to the worktree's own name.
// Returns "" when cwd doesn't contain the marker, or when nothing follows it.
func worktreeNameFromCwd(cwd string) string {
	const marker = "/.claude/worktrees/"
	i := strings.Index(cwd, marker)
	if i < 0 {
		return ""
	}
	rest := cwd[i+len(marker):]
	if rest == "" {
		return ""
	}
	if j := strings.Index(rest, "/"); j >= 0 {
		return rest[:j]
	}
	return rest
}

// observedWorktree selects the worktree chip's source of truth, in priority
// order:
//
//  1. sessionCwd genuinely inside a worktree — the session was launched there
//     or entered via native EnterWorktree. worktreeNameForCwd sees both
//     Claude's ".claude/worktrees" layout and plain `git worktree add`
//     siblings. This tracks the session in and out turn by turn, so a base-repo
//     cwd correctly yields no chip here even while the transcript still lives
//     under a worktree-encoded project dir from an earlier turn.
//  2. cmdWorktree — the session's cwd is the main repo but its recent commands
//     drive a linked worktree by explicit path (the common flow: an agent works
//     a worktree at arm's length, never chdir'ing into it).
//  3. The transcript-path fallback (native encoding only), used solely before
//     the first event is seeded, when no cwd is known yet.
//
// Returns "" for neither — the session is not in, and not driving at arm's
// length, any worktree.
func (m model) observedWorktree() string {
	if m.sessionCwd != "" {
		if name := worktreeNameForCwd(m.sessionCwd); name != "" {
			return name
		}
		return m.cmdWorktree
	}
	return worktreeName(m.jsonlPath)
}

// noWorktreeWarning is the exact text the chip slot shows when a marked
// session has dirtied the main checkout without entering a worktree. It carries
// its own "⚠" and takes no chip glyph — it is not a worktree name, so "⌂ "
// would be a lie. The branch chip is unaffected and still renders beside it:
// which branch a worktree-less session sits on is exactly what you need to
// act. renderStatusbar/renderStateLine give the warning priority over clipping —
// unlike a worktree name, it is not "merely descriptive": it is the entire
// user-visible mitigation for the risk this design accepts.
//
// It no longer fires merely because a turn ended outside a worktree: since the
// hook defers the worktree to the first change, that is the normal shape of an
// investigation, not a skipped call. See worktreedirty.go.
const noWorktreeWarning = "⚠ no worktree"

// worktreeChipText decides what the worktree chip slot shows. A real worktree
// always wins: the warning is only for a marked session that has not got one
// AND has already dirtied the main checkout (mainDirtied).
func worktreeChipText(chip string, pending, mainDirtied bool) string {
	if chip != "" {
		return chip
	}
	if pending && mainDirtied {
		return noWorktreeWarning
	}
	return ""
}

func (m model) worktreeChip() string {
	return worktreeChipText(m.observedWorktree(), m.worktreePending, m.mainDirtied)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("0:%02d", int(d.Seconds()))
	}
	if d < time.Hour {
		mins := int(d.Minutes())
		secs := int(d.Seconds()) - mins*60
		return fmt.Sprintf("%d:%02d", mins, secs)
	}
	h := int(d.Hours())
	mins := int(d.Minutes()) - h*60
	return fmt.Sprintf("%dh%dm", h, mins)
}

// deferPromptKey handles a key while `d` or `D` is collecting a blocker, or
// `d` on a deferred session is collecting what unblocked it.
// enter defers with whatever was typed (an empty blocker still defers — the
// reason is a note, not a gate); esc and ctrl+c back out without changing
// anything, which for a `D` edit leaves the recorded blocker as it was. Every
// other key edits the text, so q or esc can't quit the pane mid-sentence;
// Tab and Shift+Tab complete other sessions' names (deferPromptEdit). In the
// undefer direction enter goes to undeferEnter and the text is plain: there is
// nothing to complete.
func (m model) deferPromptKey(msg tea.KeyMsg) (model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+c":
		m.closeDeferPrompt()
		return m, nil
	case "enter":
		if m.deferClearing {
			return m.undeferEnter()
		}
		if m.deferSleeping {
			return m.sleepEnter()
		}
		input, editValue := m.deferInput, m.deferEditValue
		m.closeDeferPrompt()
		self, rows := m.deferScope()
		cmd := deferSubmitCmd(m.selfPane, editValue, input, self, rows, time.Now(), m.currentEvent())
		m.eventNote, m.eventNoteName = newEventNote(m.events, input, self, rows)
		return m, cmd
	}
	if m.deferClearing {
		// What unblocked it is free text: no session names to complete.
		m.deferInput = deferInputKey(m.deferInput, msg)
		return m, nil
	}
	self, rows := m.deferScope()
	m.deferInput = deferPromptEdit(m.deferInput, &m.deferComplete, msg, deferCandidates(self, rows, eventNamesOf(m.events)))
	return m, nil
}

// closeDeferPrompt leaves the prompt, resetting every field it used so the
// next `d` cannot inherit a stale clearing flag or blocker.
func (m *model) closeDeferPrompt() {
	m.deferPrompting = false
	m.deferClearing = false
	m.deferInput = ""
	m.deferWas = ""
	m.deferComplete.reset()
	m.deferEditValue = ""
	m.deferSleeping = false
	m.sleepWait = false
}

// sleepEnter is enter in the sleep prompt. A session that is not plainly idle
// is refused: the prompt stays open with its text and the chip says why.
// Otherwise the head's own record is built here and the sleep runs off the
// Update loop; the head dies with its session, so no result comes back.
func (m model) sleepEnter() (model, tea.Cmd) {
	if why := sleepRefusal(statePublishValue(m.state)); why != "" {
		m.sleepNote = why
		return m, nil
	}
	self, rows := m.deferScope()
	reason, link, ev := deferSubmit(m.deferInput, self, rows, time.Now())
	ev = keepEventSince(ev, m.currentEvent())
	if !ev.set() {
		link = sleepLinkFor(m.deferEditValue, link, m.deferMark.Link)
	}
	wait := m.sleepWait
	m.closeDeferPrompt()
	sess := swSession{
		Name:    m.sessionName,
		Emoji:   m.projectEmoji,
		Model:   m.modelName,
		Summary: sanitizeOptionValue(m.summary.Now),
		Context: int(m.contextPct),
	}
	rec := sleepRecordFor(m.sessionRecordFor(time.Now()), sess, m.paneSessionID(), reason, link, ev, wait, time.Now())
	return m, headSleepCmd(rec, m.selfPane, m.workDir)
}

// currentEvent is the event this session's defer waits on now, none when
// it is not deferred.
func (m model) currentEvent() deferEvent {
	if !isDeferValue(m.deferMark.Raw) {
		return deferEvent{}
	}
	return m.deferMark.Event
}

// paneSessionID is the session id the claude pane's hook recorded, "" when
// there is none; it is fresher than the head's own after a /clear.
func (m model) paneSessionID() string {
	if pm, ok := readPaneRecord(paneMapDir(), m.claudePane); ok {
		return pm.SessionID
	}
	return ""
}

// undeferEnter is enter in the undefer prompt. A blank line clears the defer
// and says nothing. Text clears it and tells the session — unless the session
// cannot take typed text right now, in which case nothing happens and the
// prompt, with its input, stays open so the chip can say why.
func (m model) undeferEnter() (model, tea.Cmd) {
	if strings.TrimSpace(m.deferInput) == "" {
		m.closeDeferPrompt()
		return m, setDeferCmd(m.selfPane, false, "")
	}
	if undeferBlocked(statePublishValue(m.state), m.claudePane) != "" {
		return m, nil
	}
	msg := undeferMessage(m.deferWas, m.deferInput)
	m.closeDeferPrompt()
	return m, undeferCmd(m.selfPane, m.claudePane, m.sessionName, msg)
}

// deferScope is this head's own session and the sessions its blocker can
// name. Both are empty until a poll has read the session name and a good
// listing: without its own name the head would offer itself, and a failed
// listing would link against sessions that may be gone. Only rows that publish
// an ondeck state are in scope, matching the lobby's list: the lobby's own
// session and plain tmux sessions are not blockers anyone hands work to. The
// filter lives here, not in parseFleet, because the watcher needs every row to
// tell a gone blocker from a present one.
//
// Sleeping sessions (the sleep records this poll read, m.asleep) are in
// scope too, after the live ones, with their recorded stamp: the lobby's
// list shows them, and a link to one holds until it wakes. A record whose
// name a live session now has is left out; the live session is the blocker.
func (m model) deferScope() (self string, rows []fleetRow) {
	if m.sessionName == "" || !m.fleetOK {
		return "", nil
	}
	live := make(map[string]bool, len(m.fleet))
	for _, r := range m.fleet {
		live[r.Name] = true
		if r.State != "" {
			rows = append(rows, r)
		}
	}
	names := make([]string, 0, len(m.asleep))
	for name := range m.asleep {
		if !live[name] && name != m.sessionName {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		rows = append(rows, fleetRow{Name: name, Created: m.asleep[name], Deferred: true})
	}
	return m.sessionName, rows
}

// deferChipText is the defer chip slot for both statusbar layouts: the
// blocker prompt while one is being typed, else the chip for the published
// mark, else the note that a blocker just finished — which explains why an
// idle session left defer on its own.
func (m model) deferChipText() string {
	if m.deferPrompting && m.deferClearing {
		text := undeferPromptText(m.deferInput)
		if why := undeferBlocked(statePublishValue(m.state), m.claudePane); why != "" {
			text += " (can't send: " + why + ")"
		}
		return swDeferStyle.Render(text)
	}
	if m.deferPrompting {
		self, rows := m.deferScope()
		_, link, ev := deferSubmit(m.deferInput, self, rows, time.Now())
		if m.deferSleeping {
			text := sleepPromptText(m.deferInput, link.set() || ev.set())
			if m.sleepNote != "" {
				text += " (" + m.sleepNote + ")"
			}
			return swDeferStyle.Render(text)
		}
		return swDeferStyle.Render(deferPromptText(m.deferInput, link.set() || ev.set()))
	}
	if m.sleepNote != "" {
		return swDeferStyle.Render("◆ " + m.sleepNote)
	}
	// Only while the mark is still set: once it clears some other way the
	// note would be a lie, and would hide the done note.
	if m.undeferNote && isDeferValue(m.deferMark.Raw) {
		return swDeferStyle.Render("◆ " + undeferNotSent)
	}
	if m.eventNote != "" && isDeferValue(m.deferMark.Raw) && m.deferMark.Event.Name == m.eventNoteName {
		return swDeferStyle.Render(m.eventNote)
	}
	if c := deferChip(m.deferMark.Raw, m.deferMark.Reason); c != "" {
		return c
	}
	return m.deferDoneNote
}

// deferOwnState is the one place the defer watcher's view of this session is
// classified. idle is the plain idle-at-prompt state only: StateIdle already
// excludes an open question (Asking), a permission dialog (permitOverride's
// Awaiting), booting (Waiting) and background work (Background/Unsure), and
// only there may a nudge be typed. working is mid-turn as the teardown watch
// counts it (Thinking, Tool, Compacting), minus a Tool that is an open
// AskUserQuestion, which is the human's turn, not the session's.
func deferOwnState(s State) (idle, working bool) {
	idle = s.Kind == StateIdle
	working = !teardownTurnEnded(s.Kind) && !isWaiting(statePublishValue(s))
	return idle, working
}

// watchDefer folds one poll into the defer watcher and returns the tmux work
// it calls for: marking the blocker seen, or releasing the defer. markOK is
// whether this poll's mark read succeeded; m.deferMark holds the last good
// mark either way.
func (m *model) watchDefer(now time.Time, markOK bool) tea.Cmd {
	idle, working := deferOwnState(m.state)
	if markOK && !isDeferValue(m.deferMark.Raw) {
		// The mark is gone, by our release or anyone's: nothing is in flight
		// and the next defer gets its own nudge.
		m.deferRelease, m.deferNudgeSpent = watchNone, false
	}
	if markOK && isDeferValue(m.deferMark.Raw) && m.deferRelease == watchNone {
		// A defer is set that is not ours to release yet: whatever finished
		// before it is old news, and must not resurface once it clears.
		m.deferDoneNote = ""
	}
	var cmd tea.Cmd
	act, gone := watchNone, false
	var emitted eventEntry
	if m.deferRelease == watchNone {
		verdict := blockerHold
		switch {
		case m.deferMark.Link.set():
			verdict = judgeBlocker(m.deferMark.Link, m.deferMark.Seen, m.fleet, m.fleetOK, m.asleep)
		case m.deferMark.Event.set():
			var latest map[string]eventEntry
			ok := false
			if m.events != nil {
				latest, ok = m.events.Latest()
			}
			verdict, emitted = judgeEvent(m.deferMark.Event, latest, ok)
		}
		act, gone = m.deferWatch.step(deferWatchInput{
			Now: now, Mark: m.deferMark, MarkOK: markOK, Verdict: verdict,
			OwnIdle: idle, OwnWorking: working,
			NudgeEnabled: m.deferAutoNudge && !m.deferNudgeSpent,
		})
	}
	switch act {
	case watchMarkSeen:
		cmd = deferSeenCmd(m.selfPane)
	case watchClear, watchClearNudge:
		var text string
		if ev := m.deferMark.Event; ev.set() && !m.deferMark.Link.set() {
			text = deferEventNudgeText(ev.Name, emitted.Note, m.deferMark.Reason)
			m.deferDoneNote = deferEventDoneChip(ev.Name)
			m.eventNote, m.eventNoteName = "", ""
		} else {
			blocker := m.deferMark.Link.On
			text = deferNudgeText(blocker, gone, m.deferMark.Reason)
			m.deferDoneNote = deferDoneChip(blocker, gone)
		}
		cmd = deferReleaseCmd(m.selfPane, m.paneDir, text, act == watchClearNudge)
		m.deferRelease = act
		return cmd
	}
	if working {
		m.deferDoneNote = ""
	}
	return cmd
}

// teardownKey advances the teardown state machine one press of `x`.
//
// Only two phases accept a press: idle arms the wrap-up, ready commits to the
// kill. The two waiting phases ignore it — a key that does nothing beats a key
// that does something surprising while the pane is mid-sequence.
func (m model) teardownKey() (model, tea.Cmd) {
	switch m.teardown {
	case teardownIdle:
		if m.selfPane == "" {
			return m, nil // not in tmux: nothing to type into, nothing to kill
		}
		if m.state.Kind == StateBlocked {
			// The wrap-up's text would be refused and its Enter would pick
			// whichever choice the dialog has selected — by default, exiting
			// Claude Code. Say why nothing happened instead.
			m.teardownNote = teardownBlockedNote(m.state.ToolName)
			m.teardownNoteAt = time.Now()
			return m, nil
		}
		// Invariant: every path that bumps teardownGen into teardownSent
		// (this arm, the auto-arm, reopenTeardownGate) must leave
		// teardownProbing false. The teardownProbeMsg handler drops a probe
		// of an older gen without touching teardownProbing, so a flag left
		// set by the old arm's probe would keep the tick from ever issuing
		// this arm's, and the gate would never open. From idle it already
		// is false: every abort clears it.
		m.teardown = teardownSent
		m.teardownGen++
		m.teardownAt = time.Now()
		m.teardownPrompt = m.lastTyped
		m.teardownArmedBusy = !teardownTurnEnded(m.state.Kind)
		m.teardownBlocked = false
		m.teardownBlockReason = ""
		m.teardownProbeAt = time.Time{}
		m.teardownNote = ""
		m.clearLeftTyped()
		m.teardownAuto = false
		m.captureTeardownTarget()
		if m.teardownCmdText == "" {
			// Nothing was typed, so there is no submission to wait for; the
			// gate is all that stands between here and ready.
			m.teardownSubmitted = true
			return m, nil
		}
		m.teardownSubmitted = false
		// The state check above is only as fresh as the last poll; the send
		// looks at the pane itself before it types (see teardownWrapUpCmd).
		return m, tagTeardownSent(m.teardownGen, teardownWrapUpCmd(m.selfPane, m.paneDir, m.teardownCmdText))

	case teardownReady:
		return m.commitTeardownExit(time.Now())
	}
	return m, nil
}

// commitTeardownExit is the shared last step of every ladder: type /exit and
// wait for claude to go (the tick's claudeGone probe then kills the session).
// One place, so the keys and the remote end request cannot drift apart on
// what "committed" means.
//
// The desk's send gets a cancel signal of its own, as the remote's does
// (commitRemoteExit): an esc during teardownKeyDelay sets it (abortTeardown)
// and the Enter is not sent.
//
// A cancelled send then clears its typed /exit (a C-u) from its own
// goroutine and reads the box back. After the esc that takes up to
// teardownKeyDelay, then the C-u, then up to exitClearReads read-back
// captures (teardownKeyDelay before the first, exitClearRetryDelay between
// the rest): up to four tmux calls on the desk's send, and five on the
// remote's, which also captures the box once before its Enter. Each call is
// bounded by teardownTmuxTimeout, milliseconds in practice. In theory a
// re-commit (esc, then X X, or a remote request) inside that window could
// have its own C-u, /exit and Enter interleave with that stray C-u. In
// practice it usually does not: a re-commit takes a fresh arm and commit
// (two key presses after the esc, or a remote tap the head reads only on its
// next poll, within ~1s), which is usually slower than the window. The
// guarantee is the fallback, not the timing: if it does interleave, the
// stray C-u lands before the new text (harmless), between the text and
// the Enter (the desk's Enter submits an empty prompt, claude stays up and
// the exit times out; the remote send reads the box before its Enter and
// refuses an empty one), or after the Enter (an empty prompt, or no
// claude): a failed exit at worst, never a submitted draft.
//
// The read-back captures can likewise see the /exit a quick re-commit has
// just typed, and so report the cancelled send's /exit as left typed when
// it was in fact cleared. That answer is from a superseded generation, so
// the handler drops it (gen): at most a stale "left typed" note on the chip
// and a line in the warning log, never a changed teardown.
func (m model) commitTeardownExit(now time.Time) (model, tea.Cmd) {
	cancel := new(atomic.Bool)
	return m.commitTeardownExitWith(now, time.Time{}, cancel, teardownSendCmd(m.selfPane, m.paneDir, exitCommandText, cancel))
}

// commitTeardownExitWith is commitTeardownExit with the caller's own /exit
// send: both remote verbs use remoteExitCmd (via commitRemoteExit), which
// checks the screen before typing (and, for force only, since end never
// commits over a dialog, closes an open one with Esc first); the keys never
// do either. send must report through a teardownSentMsg like
// teardownSendCmd, since the exit wait keys on it; it is tagged with this
// commit's teardownGen. remoteAt is the remote request's stamp (zero from
// the keys) and cancel the send's cancel signal: both are recorded for
// abortTeardown.
//
// teardownProbing is cleared: a ready-gate probe still in flight from
// teardownSent answers a question this phase no longer asks (its handler
// ignores it outside teardownSent), and the exit wait must not wait on it.
func (m model) commitTeardownExitWith(now, remoteAt time.Time, cancel *atomic.Bool, send tea.Cmd) (model, tea.Cmd) {
	m.teardown = teardownExiting
	m.teardownGen++
	m.teardownExitPane = ""
	m.teardownSentUnverified = false
	m.teardownEscaped = false
	m.teardownLate = false
	m.teardownAt = now
	m.endRemoteAt = remoteAt
	m.endExitCancel = cancel
	m.teardownKillAt = time.Time{}
	m.teardownKillEscAt = time.Time{}
	m.teardownProbing = false
	return m, tagTeardownSent(m.teardownGen, send)
}

// teardownDirectKey advances the direct teardown ladder one press of `X`.
//
// Two presses, no wrap-up, no gate: the first arms, the second commits to the
// same exit-then-kill sequence the gated ladder ends with. See teardownDirect
// for why a ladder that skips the evidence exists at all.
//
// The two ladders are deliberately disjoint. `X` does nothing from
// teardownSent / teardownReady / teardownExiting, and `x` does nothing from
// teardownDirect (teardownKey's switch simply has no case for it), so a
// wrap-up in flight can never be committed by the key that skips wrap-ups, and
// an arm that proved nothing can never be mistaken for one that did. `esc`
// cancels either.
func (m model) teardownDirectKey() (model, tea.Cmd) {
	switch m.teardown {
	case teardownIdle:
		if m.selfPane == "" {
			return m, nil // not in tmux: nothing to kill, same as teardownKey
		}
		teardownLogf("direct-arm jsonl=%s", m.jsonlPath)
		m.teardown = teardownDirect
		m.teardownGen++
		m.teardownAt = time.Now()
		// Nothing is probed on this ladder, so the fields the gate uses are
		// cleared rather than captured: a stale blocked/auto reading left over
		// from an earlier attempt must not reach the chip.
		m.teardownBlocked = false
		m.teardownBlockReason = ""
		m.teardownAuto = false
		m.teardownNote = ""
		m.clearLeftTyped()
		return m, nil

	case teardownDirect:
		teardownLogf("direct-commit jsonl=%s", m.jsonlPath)
		return m.commitTeardownExit(time.Now())
	}
	return m, nil
}

// claudeRestartKey handles `c` with nothing armed: it arms the restart
// ladder. Only inside tmux (there is no pane to respawn otherwise) and only
// from a quiet head — the two ladders never cross, the same way `x` and `X`
// never do, so a restart can never be armed under a teardown mid-sequence.
//
// Nor while a fired restart is still in flight (claudeRestartBusy): until it
// reports back, claudePane may still name a removed pane, and a second
// restart would split a second claude.
func (m model) claudeRestartKey() (model, tea.Cmd) {
	if m.selfPane == "" || m.teardown != teardownIdle || m.claudeRestartBusy {
		return m, nil
	}
	m.claudeRestartArmed = true
	m.claudeRestartNote = ""
	return m, nil
}

// claudeRestartArmedKey handles every key while the restart ladder is armed.
// `c` resumes resumableSession() (the followed session, or the launch
// record's once claude is gone), `n` starts a new one, esc cancels. `q`
// and `R` keep their meaning — quitting and the head's own re-exec both
// disarm by ending the process, and a fleet restart typed in by the lobby
// must not be swallowed. Everything else is swallowed on purpose: `x` and
// `X` in particular, so the key that arms a kill cannot land while the chip
// is asking a different question.
func (m model) claudeRestartArmedKey(key string) (model, tea.Cmd) {
	switch key {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "R":
		m.restart = true
		return m, tea.Quit
	case "esc":
		m.claudeRestartArmed = false
		return m, nil
	case "c":
		id := m.resumableSession()
		if id == "" {
			return m, nil // nothing to resume, and the chip doesn't offer it
		}
		return m.fireClaudeRestart(id)
	case "n":
		return m.fireClaudeRestart("")
	}
	return m, nil
}

// resumableSession is the session `c` resumes: the one the head follows, or,
// when the session has no claude left (claudeGone) and the head is bound to
// nothing (a head re-executed after its claude pane closed), the session the
// head pane's launch record names. Only then: after `n` or /clear the head
// also waits with no session bound, but the record still names the session
// that was just replaced, and resuming it would kill the fresh claude.
func (m model) resumableSession() string {
	if m.sessionID != "" {
		return m.sessionID
	}
	if m.claudeGone {
		return m.launchRec.session
	}
	return ""
}

// fireClaudeRestart disarms, marks a restart in flight (claudeRestartBusy,
// with "restarting…" on the chip until the outcome lands), and respawns or
// recreates the claude pane, resuming resumeID when it is non-empty.
func (m model) fireClaudeRestart(resumeID string) (model, tea.Cmd) {
	m.claudeRestartArmed = false
	m.claudeRestartBusy = true
	m.claudeRestartNote, m.claudeRestartNoteAt = "restarting…", time.Now()
	// Where a recreated claude starts (a respawn keeps its pane's): the
	// launch record's cwd when it belongs to the session being restarted
	// (the resumed one, else the followed one — cwdFor), else the followed
	// session's. Passed on its own rather than written into the record,
	// whose cwd belongs to its session (mergeLaunchRecord).
	session := resumeID
	if session == "" {
		session = m.sessionID
	}
	cwd := m.launchRec.cwdFor(session)
	if cwd == "" {
		cwd = m.sessionCwd
	}
	// Resuming: the recreate starts where `claude --resume` finds the
	// transcript, which is not always the pane's last cwd (resumeDirFor,
	// applied in the restart's goroutine by recreateCwd). The followed
	// session's transcript is in hand; the launch record's (a head
	// re-executed after its claude went) is looked up by id there, off the
	// UI goroutine.
	transcript := ""
	if resumeID != "" && resumeID == m.sessionID {
		transcript = m.jsonlPath
	}
	return m, restartClaudeCmd(restartRequest{
		selfPane: m.selfPane,
		paneDir:  m.paneDir,
		// The head's own launch dir is where a recreated claude starts when
		// its cwd is gone; m.paneDir is only the pane-map dir.
		launchDir: m.workDir,
		cwd:       cwd,
		lastPane:  m.claudePane,
		resumeID:  resumeID,
		rec:       m.launchRec,
		shape: headShape{
			rows:      m.headRows,
			layout:    m.launchLayout,
			shellSize: m.launchShellSize,
		},
		sessionCwd:  m.sessionCwd,
		transcript:  transcript,
		projectsDir: claudeProjectsPath(),
	})
}

// autoArmTeardown arms the teardown watch when the user ran the wrap-up
// command in the claude pane themselves, without pressing `x`.
//
// Typing `/done` by hand is the same act as the first `x` press — the wrap-up
// runs, the worktree goes away — but with nothing watching, so the session is
// left sitting in a directory that no longer exists. Pressing `x` afterwards
// would re-type the command and run the whole wrap-up a second time. Arming
// from the transcript instead makes the two routes converge on the same state
// machine.
//
// The signal is lastTyped, NOT lastPrompt. lastPrompt also accepts Claude
// Code's `last-prompt` bookkeeping events, which are written immediately after
// a bare slash-command turn and carry the previous typed prompt — see
// lastTypedPrompt. Reading lastPrompt here meant the wrap-up was shadowed
// within the same poll batch and this function never fired at all.
//
// prevTyped is lastTyped as it stood before this poll's recompute. The check
// fires on the EDGE, not the value: lastTyped keeps a prompt until the next
// one lands, so matching on the value alone would re-arm on every tick for as
// long as the wrap-up is the newest prompt — including immediately after `esc`
// cancelled it, which would make cancelling impossible. The cost is that a
// second identical wrap-up typed back-to-back (same string, no edge) does not
// re-arm; `x` remains available for that.
//
// Only from teardownIdle: a teardown already in flight — including one the
// head itself started with `x`, whose command reaches the transcript as this
// very prompt — has its own submission evidence and must not be restarted.
//
// Arms for worktree and non-worktree sessions alike. A wrap-up typed by hand
// is submitted the moment it is seen, so what makes the second `x` safe to
// offer is the ready gate, not whether arming happened at all — see
// teardownAutoGateOpen. In a worktree the gate requires the worktree to be
// gone, which is real evidence the wrap-up succeeded. Without one there is no
// such evidence, so the gate instead requires the wrap-up's own success bar —
// a clean, pushed tree — before offering the kill; a dirty reading blocks and
// keeps polling rather than declining to arm. `x` is unchanged for everything
// else.
//
// The wrap-up also arms when Claude runs it as a skill (prevSkill is
// lastWrapSkill before the recompute, read on its edge like prevTyped). A
// user who asks for it in prose ("ok, let's /done this") never types the bare
// command, so the typed check above cannot see it; the Skill call that prose
// produces is the same act, recorded by the harness rather than the user.
func (m *model) autoArmTeardown(prevTyped, prevSkill string, now time.Time) {
	if m.teardown != teardownIdle {
		return
	}
	if m.selfPane == "" {
		return // not in tmux: nothing to kill, same as teardownKey
	}
	typed := m.lastTyped != prevTyped && m.typedTeardownCommand()
	skill := m.lastWrapSkill != prevSkill && m.lastWrapSkill != ""
	if !typed && !skill {
		return
	}
	m.captureTeardownTarget()
	teardownLogf("auto-arm prompt=%q skill=%v worktree=%v cwd=%s",
		m.lastTyped, skill && !typed, m.teardownInWorktree, m.teardownWorkDir)
	m.teardown = teardownSent
	m.teardownGen++
	m.teardownAt = now
	m.teardownPrompt = m.lastTyped
	// Submitted, not pending: the prompt IS the evidence — it only reached the
	// transcript because claude accepted it. Leaving this false would start the
	// 10s submit deadline against a command already running and abort the watch
	// mid-wrap-up with "wrap-up didn't submit". There is likewise nothing to
	// send, so no teardownSendCmd: typing it again is the duplicate run this
	// exists to prevent.
	m.teardownSubmitted = true
	m.teardownArmedBusy = false
	m.teardownBlocked = false
	m.teardownBlockReason = ""
	m.teardownProbeAt = time.Time{}
	m.teardownNote = ""
	m.clearLeftTyped()
	m.teardownAuto = true
}

// typedTeardownCommand reports whether the newest prompt is the user running
// the wrap-up command in this pane.
//
// A peer session's message that merely opens with the command's name — a
// delegate reporting "/done completed for PR #126: ..." — is prose about a
// wrap-up somewhere else. It must neither arm the watch (AG-1482: it did, on a
// session mid-work) nor pass as "the wrap-up itself" and keep an open gate
// open: for this session it is new work arriving.
func (m model) typedTeardownCommand() bool {
	return !m.lastTypedPeer && teardownCommandTyped(m.lastTyped, m.teardownCmdText)
}

// captureTeardownTarget records the directory the ready gate will watch, and
// whether it is a linked worktree, for the teardown being armed right now.
//
// The session's cwd is authoritative and the head's own cwd is only the
// fallback — see the teardownWorkDir field for why they differ. The fallback
// matters for the window before the first main-session event has been read
// (sessionCwd is ""), where the head's launch directory is the best available
// guess and is exactly right for a non-worktree session.
//
// Symlinks are resolved because worktreeListed compares cleaned, resolved
// paths: git prints resolved paths, and on macOS a transcript cwd under
// /var/... is really /private/var/..., which would otherwise never match and
// would leave the gate permanently shut.
//
// The session's cwd is only authoritative while it is still in the repo the
// session was launched in. The transcript cwd follows every shell `cd`, so a
// session that wandered into an unrelated repo would otherwise have its
// wrap-up judged on that repo — a clean, pushed session held at "blocked
// (dirty tree)" by a directory it had merely visited (AG-1482). A cwd that has
// left the launch repo falls back to the launch directory, same as no cwd.
func (m *model) captureTeardownTarget() {
	wd := m.sessionCwd
	if wd == "" {
		wd = m.workDir
	}
	if resolved, err := filepath.EvalSymlinks(wd); err == nil {
		wd = resolved
	}
	inWorktree := worktreeNameForCwd(wd) != ""
	if cwdLeftLaunchRepo(wd, inWorktree, m.workDir, m.mainCheckout) {
		wd = m.workDir
		inWorktree = m.inWorktree
	}
	m.teardownWorkDir = wd
	m.teardownInWorktree = inWorktree
}

// cwdLeftLaunchRepo reports whether cwd, the session's resolved working
// directory, is outside the repository the head was launched in (workDir,
// whose main checkout is mainCheckout).
//
// A head with no known launch checkout — launched outside any repo, or whose
// startup git call failed — has nothing to prefer, so nothing counts as having
// left it. Otherwise the two repos are compared by main checkout, which a
// checkout shares with its subdirectories and with every one of its linked
// worktrees.
//
// Only a positive answer moves the target, because moving it swaps which
// evidence opens a gate on a kill-session:
//
//   - Git places the cwd in another repository: left.
//   - Git's discovery finds no repository above the cwd: left. There is no
//     tree to judge.
//   - The cwd is gone. If it is recognizably a worktree — by its
//     `.claude/worktrees/` path, or a name cached while it was alive — it is
//     exactly the target the worktree gate needs, so it stays (it is taken to
//     be this session's own: a vanished worktree cannot be attributed to a
//     repo). A vanished directory not known to be a worktree, which includes
//     a `git worktree add` sibling this head never saw alive, has no tree to
//     judge: left.
//   - Git could not answer (missing, timed out, any other failure): NOT left.
//     A `git worktree add` sibling has no marker in its path, so the same
//     outage also makes it look like a plain directory; falling back then
//     would let a clean main checkout open the gate while the session's real
//     worktree stands dirty. Keeping the cwd is the old behaviour: the probes
//     block for as long as git cannot answer, and judge the session's cwd as
//     before once it can.
//
// The cost of falling back is stated plainly: work the session did somewhere
// its cwd no longer points — another repository, or a linked worktree of this
// one that it has since `cd`'d out of the repo from — is not judged. The gate
// vouches for the launch checkout, not for everything the shell visited.
func cwdLeftLaunchRepo(cwd string, inWorktree bool, workDir, mainCheckout string) bool {
	if workDir == "" || mainCheckout == "" || cwd == workDir {
		return false
	}
	owner, placement := repoOwnerOf(cwd)
	switch placement {
	case repoOwned:
		return !samePath(owner, mainCheckout)
	case repoNone:
		return true
	case repoGone:
		return !inWorktree
	}
	return false
}

// samePath compares two directories with symlinks resolved, so a path git
// printed and one read from elsewhere agree (/var vs /private/var on macOS).
func samePath(a, b string) bool {
	if r, err := filepath.EvalSymlinks(a); err == nil {
		a = r
	}
	if r, err := filepath.EvalSymlinks(b); err == nil {
		b = r
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// teardownProbeDue reports whether the ready gate should be sampled on this
// tick. See teardownBlockedProbeInterval: every tick until a blocked reading
// lands, then at a much lower rate for as long as it stays blocked.
func (m model) teardownProbeDue(now time.Time) bool {
	if !m.teardownBlocked {
		return true
	}
	return now.Sub(m.teardownProbeAt) >= teardownBlockedProbeInterval
}

// reopenTeardownGate closes an open ready gate and goes back to watching the
// wrap-up (teardownSent), so the gate has to be earned again from a fresh
// probe.
//
// Back to watching, not idle: the new prompt is very often the wrap-up's own
// continuation. A gate that needs no worktree evidence — a manual `x` outside
// a worktree, or an auto-arm whose clean/pushed bar the main checkout already
// meets — opens the moment /done stops to ask "proceed with cleanup?", and the
// "yes" that answers it is a new prompt. Aborting there dropped the teardown
// while the wrap-up was still running, and nothing re-armed it, so `x` was
// never offered once the cleanup finished.
//
// Resumed unrelated work lands here too and costs nothing: the gate reopens
// only on the same evidence it demanded the first time, after that work's turn
// ends, and esc still cancels.
func (m model) reopenTeardownGate(now time.Time) model {
	teardownLogf("reopen gate prompt=%q jsonl=%s", m.lastTyped, m.jsonlPath)
	m.teardown = teardownSent
	m.teardownGen++
	m.teardownAt = now
	m.teardownPrompt = m.lastTyped
	m.teardownSubmitted = true
	m.teardownArmedBusy = false
	m.teardownBlocked = false
	m.teardownBlockReason = ""
	m.teardownProbing = false
	m.teardownProbeAt = time.Time{}
	return m
}

// killFailedNote is the abort reason for a kill that left the session (or the
// head's pane) standing, whether it failed outright (killFailedMsg) or never
// resolved within teardownKillTimeout.
const killFailedNote = "couldn't close the tmux session"

// dropClosedRecordFn returns a func removing this session's closed/ entry,
// for a close whose kill failed and left the session standing. The path is
// resolved now so the func is safe to run from a tea.Cmd.
func (m model) dropClosedRecordFn() func() {
	path := closedRecordFile(closedDirFn(), m.sessionID)
	return func() { removeClosedRecord(path) }
}

// abortKillFailed is the one abort for a failed kill: killFailedMsg and the
// teardownKillTimeout deadline both come here. claude has exited but the
// session outlived the kill, so the teardown returns to idle with
// killFailedNote (published back to the phone as a failed verdict for a
// remote commit, see abortTeardown), and the session record, removed ahead
// of the kill, is written back now rather than at the next heartbeat.
//
// deadline marks the teardownKillTimeout path. There the kill may still land,
// so the record is written only once has-session confirms the session still
// stands (writeRecordIfSessionStandsCmd), and no retry is owed unless the
// session lookup or the has-session check fails (recordRetryMsg):
// otherwise a head that survives rewrites it at its next heartbeat. An
// explicit killFailedMsg is proof enough, so its write is unconditional.
//
// lastRecordAt, lastRecordState and lastRecordDefer (recordDue's bookkeeping,
// which the heartbeat advances as it issues a write) are not advanced here;
// lastRecordAt moves only once this write's recordWrittenMsg lands. For an
// explicit failure recordRetry is set, buying one immediate retry: if this
// write fails (writeRecordCmd then returns no message), the next poll writes
// again instead of waiting out sessionRecordInterval. That poll clears
// recordRetry as it issues its write, so it is one retry, after which the
// normal cadence resumes.
func (m model) abortKillFailed(now time.Time, deadline bool) (model, tea.Cmd) {
	m = m.abortTeardown(killFailedNote, now)
	if m.selfPane == "" || m.sessionID == "" {
		return m, nil
	}
	// The close moved the record into closed/; the session survived, so it
	// must not also be offered for undo.
	if deadline {
		return m, writeRecordIfSessionStandsThenCmd(m.selfPane, sessionRecordDir(), m.sessionRecordFor(now), now, m.dropClosedRecordFn())
	}
	m.dropClosedRecordFn()()
	m.recordRetry = true
	return m, writeRecordCmd(m.selfPane, sessionRecordDir(), m.sessionRecordFor(now), now)
}

// abortTeardown returns to idle with a reason on the status line. Nothing that
// already happened is undone — the wrap-up command has run, and only this
// program's own sequencing stops.
//
// An exit committed by a remote end request (endRemoteAt set) that aborts is
// also published back to the phone as a failed verdict with this note as its
// reason, and written to the warning log; the phone otherwise only sees the
// session stay listed. Its send's cancel signal is set too, so a remote
// /exit still settling types nothing.
//
// An exit wait whose send was unverified (teardownSentUnverified: its Enter
// failed and nothing confirmed it landed) that aborts, for whatever reason
// (a timeout, an esc, a rotation), may leave /exit typed: the verdict's
// reason says so after the note (remoteExitLeftTypedNote, "/exit may be
// left typed in prompt"), and the chip carries it as a left-typed warning.
// That is conservative. Only an abort that times out also checks the prompt
// and clears it if it still holds /exit (clearUnverifiedExitCmd, issued by
// the caller), and only the chip and the warning log learn that outcome; the
// phone keeps the wording.
//
// A remote exit wait whose send's Escape closed claude's dialog
// (teardownEscaped) that aborts says "dialog closed, then " ahead of its
// reason, on the verdict, on the chip and in its warning line; for an esc
// at the pane, which otherwise leaves no note of its own, the chip reads
// "dialog closed, then cancelled at the status pane" (after any live
// left-typed warning). The flag is
// reset here, so a caller that needs it afterwards (the timeout's
// clearUnverifiedExitCmd, whose chip note keeps the prefix) reads it first.
func (m model) abortTeardown(note string, now time.Time) model {
	return m.abortTeardownWith(note, now, false)
}

// abortTeardownWith is abortTeardown for an abort whose cause may already be
// in the warning log: alreadyWarned (a remote send answer whose own summary
// line went there, remoteExitWarned) keeps the abort from writing a second
// "exit aborted" line for the same failure.
func (m model) abortTeardownWith(note string, now time.Time, alreadyWarned bool) model {
	unverified := m.teardown == teardownExiting && m.teardownSentUnverified
	escaped := m.teardown == teardownExiting && m.teardownEscaped
	m.teardownSentUnverified = false
	m.teardownEscaped = false
	m.teardownLate = false
	teardownLogf("abort phase=%v note=%q submitted=%v blocked=%v unverified=%v escaped=%v jsonl=%s",
		m.teardown, note, m.teardownSubmitted, m.teardownBlocked, unverified, escaped, m.jsonlPath)
	// An unverified exit's note joins any live left-typed warning as its own
	// "; "-separated part (as showDropped does), so the chip says /exit may
	// be left typed even behind an older warning.
	warn := m.leftTypedWarning(now)
	if unverified && !slices.Contains(strings.Split(warn, "; "), remoteExitLeftTypedNote) {
		if warn == "" {
			warn = remoteExitLeftTypedNote
		} else {
			warn += "; " + remoteExitLeftTypedNote
		}
	}
	if m.endExitCancel != nil {
		m.endExitCancel.Store(true)
		m.endExitCancel = nil
	}
	if m.teardown == teardownExiting && !m.endRemoteAt.IsZero() {
		reason := note
		if reason == "" {
			reason = "cancelled at the status pane" // esc at the pane
		}
		if escaped {
			// The send's Escape closed claude's dialog before the /exit,
			// and nothing else says so: the success answer wrote no
			// warning line, and the chip would read as if nothing was
			// answered. The line below is the only one, since a success
			// left nothing already warned.
			reason = dialogClosedPrefix + reason
			note = reason
		}
		if unverified {
			reason += "; " + remoteExitLeftTypedNote
		}
		if !alreadyWarned {
			warnLogf("remote end: exit aborted reason=%q self=%s jsonl=%s", reason, m.selfPane, m.jsonlPath)
		}
		m = m.publishEndResult(m.endRemoteAt, endVerdictFailed, reason)
	}
	m.endRemoteAt = time.Time{}
	m.teardown = teardownIdle
	m.teardownBlocked = false
	m.teardownBlockReason = ""
	m.teardownProbing = false
	m.teardownKillAt = time.Time{}
	m.teardownExitPane = ""
	m.teardownSubmitted = false
	m.teardownArmedBusy = false
	m.teardownAuto = false
	// A live "left typed in prompt" warning stays ahead of the reason: the
	// abort does not clear the prompt, so the next Enter at the desk would
	// still submit what was left there.
	m = m.withLeftTypedWarning(warn, note)
	m.teardownNoteAt = now
	return m
}

// eventReaderFor is the head's event-log reader, nil when there is no path.
func eventReaderFor(path string) *eventLogReader {
	if path == "" {
		return nil
	}
	return newEventLogReader(path)
}
