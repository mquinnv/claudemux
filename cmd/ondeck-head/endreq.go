package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// End requests: the phone remote (a different process from every head) asks a
// session to wind itself down by writing one session-scoped tmux option, which
// the head reads through the shared snapshot poll like its defer mark. The
// remote cannot do the teardown itself: only the head knows whether claude is
// resting, whether unpushed work is being asked about, and how to /exit
// cleanly, so the request carries intent and the head decides.
//
// Session-scoped (set with -t, never -g), unlike the fleet-wide conduct
// request: the target is one session, and a global option would be read by
// every head at once.
const endRequestOption = "@claudemux_end_request"

// endVerb is what a request asks for. end is the polite path and only acts
// once the head's own teardown has reached ready; force skips the wrap-up and
// commits to /exit from a resting session, which is how a blocked wrap-up
// asking about unpushed work gets overridden from the phone. Both go through
// remoteExitCmd: a check of the screen, an Esc only when both the screen and
// the state show a dialog (only force can commit over one) and a second
// check, then /exit.
type endVerb string

const (
	endVerbEnd   endVerb = "end"
	endVerbForce endVerb = "force"
	// endVerbWrap is the switcher's "Wrap up": the first `x`, which types
	// the wrap-up into claude and arms the teardown (teardownKey). It ends
	// nothing by itself; the session is ended later by the final `x` (or
	// an end request) once the gate has opened.
	endVerbWrap endVerb = "wrap"
)

// endRequestMaxAge bounds how long a written request stays live. The head
// polls about once a second, so anything older is a request nobody is waiting
// on. A leftover from before a head restart, which must never end a session
// the user has since resumed, is not this bound's job: it can be younger than
// endRequestMaxAge (a quick restart), and is refused by its stamp predating
// the head's own start (model.startedAt; see handleEndRequest). It stays
// under the page's 25s "did not end" follow-up (END_FOLLOWUP_MS), so no
// commit can start after the page has already said the session stayed up.
// That guarantee depends on the page starting its follow-up timer only after
// the request is stamped (once handleEnd has answered with the stamp): a
// timer started earlier would eat into the 5s margin.
const endRequestMaxAge = 20 * time.Second

// endRequestValue is "<verb> <unix-nanos>". Nanoseconds because the value is
// also the head's already-handled marker: two taps inside one second must not
// collapse into one token and swallow the second.
func endRequestValue(verb endVerb, now time.Time) string {
	return string(verb) + " " + endRequestStamp(now)
}

// endRequestStamp is a request's stamp as written: decimal unix nanos. The
// one formatter for both the tmux value (endRequestValue) and the stamp
// handleEnd returns to the page (remoteEndOK.At), which the page matches
// against the verdict's own At, so the two must never drift.
func endRequestStamp(t time.Time) string {
	return strconv.FormatInt(t.UnixNano(), 10)
}

// parseEndRequest decodes a published value. ok=false for absent, malformed,
// an unknown verb, or a stamp ≤ 0 (no request was ever sent at or before the
// epoch; parseEndResult rejects the same). A request this head cannot name
// is dropped rather than guessed at, since it ends sessions.
func parseEndRequest(v string) (verb endVerb, at time.Time, ok bool) {
	fields := strings.Fields(v)
	if len(fields) != 2 {
		return "", time.Time{}, false
	}
	verb = endVerb(fields[0])
	if verb != endVerbEnd && verb != endVerbForce && verb != endVerbWrap {
		return "", time.Time{}, false
	}
	ns, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || ns <= 0 {
		return "", time.Time{}, false
	}
	return verb, time.Unix(0, ns), true
}

// endRequestArgs is the tmux argv writing a request to the session that owns
// pane (the web remote passes the target's head pane; a session with no head
// is refused upstream, since nothing would read the request). The same
// invocation first unsets any earlier verdict (endResultOption), so a result
// an older request left is never read as this one's. ok=false without a
// pane: a target-less set-option would land on whatever session tmux
// guesses, and this one ends sessions.
func endRequestArgs(pane string, verb endVerb, now time.Time) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	return []string{
		"set-option", "-t", pane, "-u", endResultOption, ";",
		"set-option", "-t", pane, endRequestOption, endRequestValue(verb, now),
	}, true
}

// endRequestClearArgs is the tmux argv consuming the request raw, so a
// handled (or refused) one is not re-read on the next poll or after a head
// restart.
//
// The unset lands asynchronously, after the poll that read raw, and the
// phone may have written a newer request in between; an unconditional unset
// would wipe that one out unread. So the unset is conditional on the option
// still holding raw: tmux's if-shell -F evaluates
// #{==:#{@claudemux_end_request},<raw>} in the pane's context, without a
// shell, and runs the unset only on a match (pinned against a real server by
// TestEndRequestClearArgsAgainstRealTmux).
//
// raw is spliced into a tmux format, so the conditional form is used only
// for a value made of nothing a format or tmux's command parser treats
// specially (endRequestRawSafe): every value endRequestValue writes. Any
// other value (garbage someone else wrote) is unset unconditionally, and for
// it the race above remains; it is only reachable if a garbage write and a
// real request land within one poll of each other.
func endRequestClearArgs(pane, raw string) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	unset := []string{"set-option", "-t", pane, "-u", endRequestOption}
	if !endRequestRawSafe(raw) || !endRequestRawSafe(pane) {
		return unset, true
	}
	return []string{
		"if-shell", "-F", "-t", pane,
		"#{==:#{" + endRequestOption + "}," + raw + "}",
		strings.Join(unset, " "),
	}, true
}

// endRequestRawSafe reports whether v (the request value, or the pane id)
// can be spliced into endRequestClearArgs' format and command string as is:
// non-empty, and only ASCII letters, digits, spaces and '%' (a pane id).
// That excludes the format's '#', ',', '{' and '}', and the command parser's
// quotes, ';', '\', '$' and '~'.
func endRequestRawSafe(v string) bool {
	if v == "" {
		return false
	}
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == ' ', r == '%':
		default:
			return false
		}
	}
	return true
}

// endRequestClearCmd consumes the request raw in tmux, only if the option
// still holds it (see endRequestClearArgs): fire-and-forget under the usual
// tmux deadline. A failed unset goes to the always-on warning log (warnLogf)
// and is otherwise safe: endRequestSeen
// already stops this head re-judging the value, and a later head refuses it
// as older than its own start. nil outside tmux.
func endRequestClearCmd(pane, raw string) tea.Cmd {
	args, ok := endRequestClearArgs(pane, raw)
	if !ok {
		return nil
	}
	return func() tea.Msg {
		if err := (execRemoteTmux{}).run(args); err != nil {
			warnLogf("remote end: unsetting the request failed (endRequestSeen still holds it): %v", err)
		}
		return nil
	}
}

// endResultOption is the head's verdict on a remote end request it did not
// carry through, published back for the phone: "<request-unix-nanos>
// <refused|failed> <reason words>". The nanos are the request's own stamp,
// which handleEnd also returned to the page, so the page can tell its
// request's verdict from an older one. refused: the head declined the request
// as it stood. failed: it committed, and the exit then aborted, for example
// because the screen check refused, /exit could not be typed or submitted,
// claude did not exit in time, or someone pressed esc at the status pane.
// Nothing is written on success, since the session is then gone. The
// requests that get no verdict at all (unreadable, far out of the window, no
// pane to write to) are listed once, on handleEndRequest, which decides them.
//
// A request that arrives while the session is already exiting is refused as
// "already exiting" under its own stamp; the exit in flight reports its own
// outcome under its own. Session-scoped like the request; handleEnd's next
// write unsets it.
const endResultOption = "@claudemux_end_result"

// endVerdict is the second word of an endResultOption value.
type endVerdict string

const (
	endVerdictRefused endVerdict = "refused"
	endVerdictFailed  endVerdict = "failed"
)

// endResultValue builds an endResultOption value. The reason is folded to
// single-spaced words (no tabs or newlines: the lobby's session listing is
// tab-separated) and is never empty.
func endResultValue(at time.Time, verdict endVerdict, reason string) string {
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" {
		reason = "no reason given"
	}
	return fmt.Sprintf("%s %s %s", endRequestStamp(at), verdict, reason)
}

// parseEndResult decodes an endResultOption value; ok=false for absent or
// malformed. at is the request's nanos as written, kept a string so the page
// compares it with what handleEnd returned without a float64 round trip.
func parseEndResult(v string) (at string, verdict endVerdict, reason string, ok bool) {
	fields := strings.Fields(v)
	if len(fields) < 3 {
		return "", "", "", false
	}
	// A stamp is a request's unix nanos: zero or negative names no request
	// anyone sent.
	if n, err := strconv.ParseInt(fields[0], 10, 64); err != nil || n <= 0 {
		return "", "", "", false
	}
	verdict = endVerdict(fields[1])
	if verdict != endVerdictRefused && verdict != endVerdictFailed {
		return "", "", "", false
	}
	return fields[0], verdict, strings.Join(fields[2:], " "), true
}

// endResultArgs is the tmux argv publishing value on pane's session.
func endResultArgs(pane, value string) ([]string, bool) {
	if pane == "" || value == "" {
		return nil, false
	}
	return []string{"set-option", "-t", pane, endResultOption, value}, true
}

// endResultCmd publishes one verdict, fire-and-forget under the usual tmux
// deadline. A failed write leaves the phone with its own backstop ("did not
// end; check its status pane"), so it goes to the always-on warning log
// (warnLogf) and is not retried. nil outside tmux.
func endResultCmd(pane, value string) tea.Cmd {
	args, ok := endResultArgs(pane, value)
	if !ok {
		return nil
	}
	return func() tea.Msg {
		if err := (execRemoteTmux{}).run(args); err != nil {
			warnLogf("remote end: publishing result %q failed: %v", value, err)
		}
		return nil
	}
}

// publishEndResult queues a verdict for Update to write (Update's endResults
// flush is the only writer), so the paths that reach one (handleEndRequest's
// refusals, and abortTeardown, which returns no cmd) need not thread a cmd
// through.
func (m model) publishEndResult(at time.Time, verdict endVerdict, reason string) model {
	m.endResults = append(append([]string(nil), m.endResults...), endResultValue(at, verdict, reason))
	return m
}

// remoteEndAllowed is the `end` state gate the head (handleEndRequest), the
// server (handleEnd, over publishedStateKind) and the page (endMode's
// waiting && !dialog, pinned by TestRemotePageEndButton) all apply: only a
// claude at rest at its prompt. Unlike force, end never dismisses a dialog,
// and Error, Background and Unsure are not rest: the polite verb carries no
// authority to override anything.
func remoteEndAllowed(kind StateKind) bool {
	return kind == StateIdle
}

// remoteForceAllowed is the one force gate the head (handleEndRequest), the
// server (handleEnd, over publishedStateKind) and the page (FORCE_RESTING,
// pinned by TestRemotePageEndButton) all apply. Mid-turn is refused because
// /exit would be typed into a running turn. Starting (StateWaiting: no
// transcript yet) is refused too: claude's startup dialogs (folder trust,
// .mcp.json server approval) sit on that screen, and /exit's Enter would
// confirm the highlighted consent.
//
// Blocked (the account dialog) is refused too: it takes no typed text, and
// the Escape force would send first exits Claude Code there.
//
// An allow-list, so a StateKind added later is refused until it is decided
// here (TestRemoteForceAllowed walks every kind).
func remoteForceAllowed(kind StateKind) bool {
	switch kind {
	case StateIdle, StateAwaiting, StateAsking, StateError, StateBackground, StateUnsure:
		return true
	}
	return false
}

// remoteExitDismissArgs is what must reach pane before a remote force types
// /exit: one Escape when claude is stopped on a dialog (a permission prompt
// or a question), nothing otherwise. sendPromptKeys' C-u, "/exit", Enter
// typed into an open dialog would have the Enter confirm whatever option is
// highlighted (approving a tool call, picking "discard"), unseen by the
// person on the phone. With no dialog open an Escape is not harmless: a
// second one at an empty prompt opens claude's rewind menu, so it is sent
// only when the state says a dialog is up, and remoteExitCmd further sends
// it only when the screen shows one too.
func remoteExitDismissArgs(pane string, kind StateKind) [][]string {
	if pane == "" || !teardownAwaitingAnswer(kind) {
		return nil
	}
	return [][]string{{"send-keys", "-t", pane, "Escape"}}
}

// remoteExitScreenUnreadNote is remoteExitScreenNote's refusal for a capture
// that failed or came back blank.
const remoteExitScreenUnreadNote = "couldn't read the screen"

// remoteExitScreenNote judges a plain capture of the claude pane (and the
// capture's error) taken right before a remote /exit: "" when the screen
// shows no dialog and /exit may be typed, otherwise why nothing is typed.
// The state the commit was judged on is a poll old and the Esc may not have
// closed what it was sent to, so the screen itself is the last check: /exit's
// Enter into any dialog (a permission prompt, a question) would confirm
// whatever option is highlighted, unseen from the phone. Startup consents are
// kept out by the state gate (remoteStartingReason, remoteForceAllowed); this
// check catches them only when they look like a dialog parsePaneDialog or
// permissionDialogUp knows. Every doubt refuses: an unreadable or blank pane,
// Claude Code's account dialog (accountDialogUp, as remoteExitAccountNote,
// even with "Exit Claude Code" selected: the phone cannot see the
// selection), any dialog those see, recognised or not, and a turn that
// started since the poll (claude's working indicator, see claudeWorkingUp).
func remoteExitScreenNote(capture string, err error) string {
	if err != nil || strings.TrimSpace(capture) == "" {
		return remoteExitScreenUnreadNote
	}
	if accountDialogUp(capture) {
		return remoteExitAccountNote
	}
	if remoteDialogUp(capture) {
		return remoteExitDialogOpenNote
	}
	if claudeWorkingUp(capture) {
		return "claude is working"
	}
	return ""
}

// remoteExitAccountNote is remoteExitScreenNote's refusal of a screen showing
// Claude Code's account dialog. remoteExitCmd sends that screen no Escape:
// on the account dialog Escape exits Claude Code, and Enter confirms the
// selected row.
var remoteExitAccountNote = "claude is " + blockedWhy(blockedAccount)

// remoteExitDialogOpenNote is remoteExitScreenNote's refusal of a screen
// showing a dialog. After remoteExitCmd's Escape it reads "Escape sent, but
// a dialog is still open": the Escape went in, but whether it closed the
// dialog it was sent to (and another opened) or nothing closed is not known.
const remoteExitDialogOpenNote = "a dialog is still open"

// remoteDialogUp reports whether capture shows a dialog parsePaneDialog or
// permissionDialogUp knows: the one test both remoteExitScreenNote's refusal
// and remoteExitCmd's Escape use, so an Escape is never sent over a screen
// that shows no dialog (a running turn it would interrupt, say).
func remoteDialogUp(capture string) bool {
	return parsePaneDialog(capture).Kind != dialogNone || permissionDialogUp(capture)
}

// claudeWorkingUp reports whether capture shows claude's working indicator
// ("✻ Cogitating… (12s · esc to interrupt)"), which sits just above the
// prompt box while a turn runs. Only the last remoteWorkingTailLines
// non-blank lines count, so the words scrolled up into the conversation are
// not read as a running turn.
func claudeWorkingUp(capture string) bool {
	lines := strings.Split(capture, "\n")
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < remoteWorkingTailLines; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		seen++
		if strings.Contains(lines[i], "esc to interrupt") {
			return true
		}
	}
	return false
}

// remoteWorkingTailLines bounds claudeWorkingUp's search. What sits under the
// indicator while a turn runs: a todo list (ten items is ordinary), the
// effort line, the prompt box (two rules around the input, which a typed
// draft makes taller), the mode line and a statusline of one or more lines.
// Ten todos and a two-line statusline already come to 18 non-blank lines,
// leaving 20 no room for a longer list or a draft, so the bound is 30. A
// larger bound only risks reading the words scrolled up into the
// conversation as a running turn, which refuses (the safe direction).
const remoteWorkingTailLines = 30

// remoteExitCancelledNote is what a remote /exit send reports when the
// commit it serves was aborted (esc at the pane, a rotation) before its
// Enter: either nothing was typed, or the typed /exit was cleared again. The
// handler drops it (the phase or gen no longer matches); it is named only
// for the log and the tests. After an Escape it comes prefixed "dialog
// closed, then " and flagged dialogClosed, which the handler does show.
// Either way the answer is flagged cancelled (teardownSentMsg.cancelled):
// remoteExitWarned reads that flag and dialogClosed, not this text. A plain
// cancel writes no summary line (its abort already logged why); one after
// an Escape does, since the abort's line cannot know an Escape was sent, so
// nothing else records that claude's dialog was answered.
const remoteExitCancelledNote = "cancelled before typing"

// remoteExitNotClearedNote is remoteExitCmd's refusal when the input box,
// read again after "/exit" was typed, holds anything else: C-u clears only
// the cursor's line, so part of a draft survived (a multi-line one that grew
// after the first check, say, or one whose cursor sat mid-line), and the
// Enter would have submitted it with /exit. The typed line is cleared again
// and nothing is submitted.
const remoteExitNotClearedNote = "prompt not empty after clearing"

// remoteExitMultiLineNote is remoteExitPromptNote's refusal of a box that
// spans more than one row: C-u clears only the cursor's line, so the rest of
// the draft would be left, and the check after typing would refuse anyway,
// with part of the draft already erased. A long one-line draft that wraps
// onto a second row reads the same and is refused too: claude draws its own
// wraps as separate rows, and capture's -J joins only tmux's own wraps (a
// line longer than the pane), not claude's, so the screen cannot tell a wrap
// from a newline.
const remoteExitMultiLineNote = "prompt holds a multi-line draft"

// remoteExitVimNormalNote is remoteExitPromptNote's refusal of a box in vim
// NORMAL mode, and remoteExitVimUnknownNote replaces it when that reading
// rests on a vim mode assumed because claude's config could not be read
// (see remoteExitVimMode): the person on the phone should fix the config,
// not look for a mode the prompt may not be in.
const (
	remoteExitVimNormalNote  = "prompt is in vim normal mode"
	remoteExitVimUnknownNote = "couldn't read claude's editor setting"
)

// remoteExitVimMode reports whether claude's editor is in vim mode, the
// claudeVimMode rule (assumed on when no config parses), and whether it was
// assumed (no config file parsed) rather than read. A var so tests pin it
// instead of reading the real home's config.
//
// The head reads its own config dir (its CLAUDE_CONFIG_DIR, else its home),
// which may differ from the claude pane's when that claude was started with
// another CLAUDE_CONFIG_DIR; the web remote's own vimMode has the same
// limit.
//
// homeErr is os.UserHomeDir's error, nil when it resolved: with no home the
// config is looked for only under CLAUDE_CONFIG_DIR, and the assumed-vim
// warning names the error (only when there is one).
var remoteExitVimMode = func() (vim, assumed bool, homeErr error) {
	home, err := os.UserHomeDir()
	v, parsed := claudeVimModeDetail(os.Getenv, home)
	return vimModeFrom(v, parsed), !parsed, err
}

// remoteExitPromptNote judges the input box in a capture-pane -e of the
// claude pane (raw, escapes kept) before a remote /exit is typed: "" when it
// may be typed into, otherwise why not. It uses the web remote's own reading
// (remotePromptState): a box in vim NORMAL mode would run "/exit" as motions,
// and a screen with no recognisable box gives nothing to check the typed
// text against afterwards. A one-line draft is fine here: C-u clears it, and
// remoteExitCmd checks the box again before the Enter. A draft spanning more
// than one row is refused (remoteExitMultiLineNote).
func remoteExitPromptNote(raw string, vim bool) string {
	switch _, code := remotePromptState(raw, vim); code {
	case "vim_normal":
		return remoteExitVimNormalNote
	case "unrecognized":
		return "the prompt isn't recognised"
	case "draft":
		// remotePromptState found the "❯" line under the top rule; a box
		// promptBoxText cannot read as one line spans several rows.
		if _, ok := promptBoxText(raw); !ok {
			return remoteExitMultiLineNote
		}
	}
	return ""
}

// promptBoxRows is claude's input box in a capture-pane -e (raw, escapes
// kept): the raw lines between the last two rules, nil when there are not
// two rules. Once "/exit" is typed claude draws its command menu ABOVE the
// box (see testdata/prompt_exit_typed.txt), with a "❯ /exit" row of its own;
// the menu has no rules, so taking the last two rules skips it and its "❯"
// row is never read as the box. Unlike promptEmpty it does not bound what
// follows the bottom rule: nothing has been seen drawn there but the footer,
// and leaving it unbounded is a precaution against a menu or hint that
// someday is.
func promptBoxRows(raw string) []string {
	rawLines, top, bottom := promptBoxBounds(raw)
	if top < 0 {
		return nil
	}
	return rawLines[top+1 : bottom]
}

// promptBoxBounds splits raw (a capture-pane -e) into lines and finds the
// box's top and bottom rules: the last two rule lines. top is -1 when there
// are not two.
func promptBoxBounds(raw string) (rawLines []string, top, bottom int) {
	rawLines = strings.Split(strings.TrimRight(raw, "\n \t"), "\n")
	bottom, top = -1, -1
	for i := len(rawLines) - 1; i >= 0; i-- {
		if !isRuleLine(ansi.Strip(rawLines[i])) {
			continue
		}
		if bottom < 0 {
			bottom = i
			continue
		}
		top = i
		break
	}
	return rawLines, top, bottom
}

// promptMenuWindow bounds how far above the box's top rule promptMenuOK
// looks for claude's command menu: more rows than the menu draws (a handful
// of commands, each with a description of up to two rows). A block that
// reaches it without promptMenuOK finding the block's end refuses.
const promptMenuWindow = 24

// promptMenuDescIndent is the least indent promptMenuShaped takes for a
// menu description's continuation row: claude draws those in the menu's
// description column (column 68 in testdata/prompt_exit_typed.txt), far right
// of the command column (indent 2 for the "❯" row, 4 for the others).
const promptMenuDescIndent = 8

// promptMenuShaped reports whether line (stripped) could be a row of
// claude's command menu, as testdata/prompt_exit_typed.txt draws it: a
// command row (its text starting with "/", or with "❯" for the highlighted
// one), or a description's continuation row (indented at least
// promptMenuDescIndent). Anything else (transcript text at the left margin
// or a shallow indent, such as "⏺ …", "  ⎿ …" or wrapped prose) is not.
func promptMenuShaped(line string) bool {
	trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "❯") {
		return true
	}
	return utf8.RuneCountInString(line)-utf8.RuneCountInString(trimmed) >= promptMenuDescIndent
}

// promptMenuOK reports whether claude's command menu, when one is drawn
// above the input box (a capture-pane -e, raw), has /exit highlighted: with
// the menu up, the Enter runs the highlighted command, not the box's text.
// No menu is fine.
//
// The heuristic: the menu is the block of non-blank rows directly on top of
// the box's top rule, ending at the first blank row, an earlier rule, a row
// that is not menu-shaped (promptMenuShaped: transcript text the menu sits
// against), or the top of the screen. Only that block is read. In it, a row
// whose stripped text starts with "❯" is the highlighted one, and it must be
// "/exit" followed by whitespace or the end of the row (not "/exit-foo"). A
// block that runs on for promptMenuWindow rows without reaching any of those
// ends is longer than any menu claude draws, so what it is cannot be told:
// it refuses (fails closed).
//
// At the idle input box (every idle capture in testdata;
// prompt_asking.txt is the dialog counter-example) claude leaves a blank row
// between the conversation and the box, so a "❯" in an old transcript line
// (a past prompt) sits above that blank row and is never read as the menu.
// That is not true of every screen: a dialog's screen can put a "❯"
// transcript row directly on a rule. A stray "❯" row read as the menu
// refuses (unless it reads /exit), which is the safe direction. The blind
// spots run the other way: a menu drawn with no "❯" row at all, with a blank
// row inside it, or with a row promptMenuShaped does not recognise (a
// description wrapped at a shallow indent on a narrow terminal, say), with
// the "❯" row above that blank or that row, reads as "no menu" and passes.
// claude has not been seen drawing any of those, and the box check
// (promptBoxText) still requires exactly "/exit" in the box. Ending the block
// at a non-menu row is what lets a menu drawn straight against a long block
// of transcript pass, rather than run into the promptMenuWindow cap.
func promptMenuOK(raw string) bool {
	rawLines, top, _ := promptBoxBounds(raw)
	if top < 0 {
		return true // no box: promptBoxText refuses that on its own
	}
	for i := top - 1; ; i-- {
		if i < 0 {
			return true // the top of the screen ends the block
		}
		if i < top-promptMenuWindow {
			// promptMenuWindow rows and no end in sight: not a menu this
			// heuristic can read.
			return false
		}
		line := ansi.Strip(rawLines[i])
		if strings.TrimSpace(line) == "" || isRuleLine(line) {
			return true
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "❯")
		if !ok {
			if !promptMenuShaped(line) {
				return true // transcript text: the block ended below it
			}
			continue
		}
		after, ok := strings.CutPrefix(strings.TrimSpace(rest), exitCommandText)
		if !ok || (after != "" && !unicode.IsSpace([]rune(after)[0])) {
			return false
		}
	}
}

// remoteExitMenuNote is remoteExitSend's refusal when claude's command menu
// is drawn with something other than /exit highlighted (see promptMenuOK):
// the Enter would run that command instead.
const remoteExitMenuNote = "the command menu didn't select /exit"

// promptBoxText is the text in claude's input box in a capture-pane -e (raw,
// escapes kept): the one line between the last two rules, after the "❯",
// with dim ghost text (a placeholder or a suggested prompt) read as "". ok is
// false when there is no such box, or it holds more (or fewer) than one
// line.
func promptBoxText(raw string) (text string, ok bool) {
	rows := promptBoxRows(raw)
	if len(rows) != 1 {
		return "", false
	}
	rest, found := strings.CutPrefix(strings.TrimSpace(ansi.Strip(rows[0])), "❯")
	if !found {
		return "", false
	}
	if dimOnly(rows[0]) {
		return "", true
	}
	return strings.TrimSpace(rest), true
}

// promptBoxHolds reports whether any row of claude's input box (see
// promptBoxRows) contains text: what textLeftAfterClear reads after a clear
// (in its clearCheckText mode), to tell whether the text is still there.
func promptBoxHolds(raw, text string) bool {
	for _, row := range promptBoxRows(raw) {
		if strings.Contains(ansi.Strip(row), text) {
			return true
		}
	}
	return false
}

// promptBoxEmpty reports whether claude's input box reads empty: one row,
// nothing after the "❯" but dim ghost text (see promptBoxText).
func promptBoxEmpty(raw string) bool {
	text, ok := promptBoxText(raw)
	return ok && text == ""
}

// stripLines is raw with every line's escapes removed: the plain capture the
// dialog and working checks read, from the one capture-pane -e the prompt
// checks need.
func stripLines(raw string) string {
	lines := strings.Split(raw, "\n")
	for i, l := range lines {
		lines[i] = ansi.Strip(l)
	}
	return strings.Join(lines, "\n")
}

// remoteExitCmd is the remote paths' (end and force) /exit send. kind is the
// state the commit was judged on; cancelled is the commit's own abort signal
// (model.endExitCancel), set by abortTeardown. All of it runs inside the
// cmd, off the Update loop:
//
//  1. The pane is captured (escapes kept, for the prompt checks; the dialog
//     checks read it stripped) and judged by remoteExitScreenNote. An
//     unreadable or blank screen refuses.
//  2. Only when the state says claude is stopped on a dialog
//     (remoteExitDismissArgs: force from a question or a permission prompt;
//     end never commits there) AND that screen shows some dialog is one
//     Escape sent (only if the commit was not cancelled first), then
//     remoteEscapeSettle waited (the web remote's own pause after closing a
//     dialog before typing into the prompt it reveals), and the screen
//     captured and judged again. The check is that a dialog is on
//     screen while the state says one is up, not that it is the same dialog
//     (another may have replaced it since the poll); either way an Escape
//     only rejects or dismisses, never approves. A dialog over a state that
//     says none is up (it opened since the poll) is refused, never
//     dismissed: nobody judged it. Claude Code's account dialog is refused
//     on either capture and gets no Escape whatever the state says
//     (remoteExitAccountNote): Escape there exits Claude Code.
//     A state that says a dialog is up over a screen showing none gets no
//     Escape at all (the dialog already went; a stray Escape at an empty
//     prompt is not harmless, see remoteExitDismissArgs) and proceeds on the
//     clean screen.
//  3. The input box on that screen is judged by remoteExitPromptNote: vim
//     NORMAL mode, a draft spanning more than one row, or no box it
//     recognises, refuses before anything is typed. A vim NORMAL reading
//     that rests on an assumed vim mode (no claude config parsed) refuses as
//     remoteExitVimUnknownNote instead.
//  4. Only then does sendPromptKeys send C-u and "/exit", and only if the
//     commit was not cancelled meanwhile. Right before the Enter the signal
//     is read again, the box captured again, and the signal read once more:
//     the Enter goes only to a box holding exactly "/exit" (promptBoxText),
//     with no command menu highlighting anything else (promptMenuOK). A box
//     that cannot be captured refuses as "couldn't read the prompt"; anything
//     else in it (what C-u left of a draft, say) refuses as
//     remoteExitNotClearedNote, and a menu on another command as
//     remoteExitMenuNote. A failed, cancelled or refused Enter leaves
//     "/exit" typed in the prompt, and a failed literal send may leave part
//     of it, so each is cleared best-effort; after every clear that tmux
//     took the box is read again (textLeftAfterClear, after a settle
//     delay). After a whole "/exit" (a cancel, a refusal, a failed Enter),
//     an "/exit" still in it, or a box that cannot be read or found, is
//     taken to mean it was left typed. After a failed literal send, which
//     may have typed only part of it ("/ex"), the box must read empty
//     (clearCheckEmpty): anything left in it, a box spanning several rows
//     included, is taken to mean it was left typed. A failed Enter is first
//     checked against the box (exitSubmittedDespiteEnterError): a box that
//     reads empty within the settle reads, or a pane claude has left,
//     confirms that a timed-out send-keys delivered the Enter after all, so
//     nothing is cleared and the send answers as a success, with a warning
//     logged; the exit wait then decides as for any submitted /exit. A
//     screen that shows no box on some read, but never a box with anything
//     in it, is unverified: claude may be shutting down, or something (a
//     dialog, a redraw) covers a box still holding /exit. Nothing is cleared
//     then either (a C-u could land in whatever covers it), and the send
//     answers as a success flagged unverified: the exit wait decides. Any
//     abort out of it says /exit may be left typed; one that times out also
//     checks the prompt and clears it if it still holds /exit
//     (clearUnverifiedExitCmd; see model.teardownSentUnverified).
//
// From step 2's Escape on, a refusal, a failed send or a cancel says the
// Escape went in ("dialog closed, then …", or "Escape sent, but …" when a
// dialog is still up or the screen can't be read) and is flagged
// dialogClosed (see afterEscape inside). A success after the Escape carries
// no note but is flagged dialogClosed too, so an abort out of its exit wait
// says the dialog was closed (model.teardownEscaped). An Escape whose
// send-keys fails types nothing more: the screen is read again
// (remoteEscapeLanded), and one showing no dialog answers
// remoteExitEscapeErrNote, flagged dialogClosed (the Escape may have been
// sent); one that cannot be read, or reads blank, answers
// remoteExitEscapeUnknownNote, flagged dialogClosed too (nobody knows);
// one still showing a dialog "dialog didn't close". The tmux error goes to
// the warning log either way.
//
// A current commit's failure keeps its note on the chip (keepNote) rather
// than reading as "claude didn't exit", and reaches the phone as the abort's
// reason (see abortTeardown). A send whose commit was already cancelled is
// dropped by the handler, except that a "left typed" warning (leftTyped) or
// a dialog the Escape already answered (dialogClosed) is still shown on the
// chip. The desk keys keep teardownSendCmd: someone at the pane can see the
// screen.
//
// Every failure answer but a plain cancel that left nothing typed (whose
// abort already logged why; a cancel after an Escape is still logged, since
// the abort's line cannot know an Escape was sent, so nothing else records
// that claude's dialog was answered) writes one summary line to the warning
// log here, naming self and jsonl (the session's transcript), a left-typed
// one with why the box was not verified clear; a success, after an Escape or
// not, writes no summary line. The send itself adds at most one line of its
// own (tmux's error, or why vim mode was assumed), and, for a failed Escape,
// one saying why the dialog could not be checked. abortTeardown does not
// repeat the summary (see abortTeardownWith's alreadyWarned).
func remoteExitCmd(selfPane, paneDir, jsonl string, kind StateKind, cancelled *atomic.Bool) tea.Cmd {
	return func() tea.Msg {
		msg, why := remoteExitSend(selfPane, paneDir, kind, cancelled)
		switch {
		case msg.leftTyped:
			warnLogf("remote end: /exit may be left typed in claude's prompt (self=%s jsonl=%s): %s: %s", selfPane, jsonl, msg.note, why)
		case remoteExitWarned(msg):
			warnLogf("remote end: exit not sent (self=%s jsonl=%s): %s", selfPane, jsonl, msg.note)
		}
		return msg
	}
}

// remoteExitWarned reports whether remoteExitCmd writes msg's summary line to
// the warning log: every failure answer but a plain cancel (msg.cancelled, no
// Escape before it) that left nothing typed, whose abort (abortTeardown)
// already logged why. A cancel after an Escape (dialogClosed) is logged: the
// abort's line cannot know an Escape was sent, so nothing else records that
// claude's dialog was answered. A success (no note), dialogClosed or not, is
// not: an abort out of its exit wait writes its own line (abortTeardownWith).
func remoteExitWarned(msg teardownSentMsg) bool {
	return msg.leftTyped || (msg.note != "" && (msg.dialogClosed || !msg.cancelled))
}

// remoteExitSend is remoteExitCmd's send, before its summary warning. why is
// set with every left-typed answer: why the box was not verified clear.
func remoteExitSend(selfPane, paneDir string, kind StateKind, cancelled *atomic.Bool) (msg teardownSentMsg, why string) {
	msg = func() teardownSentMsg {
		dismissed := false // the Escape was sent and tmux took it
		isCancelled := func(step string) bool {
			if cancelled != nil && cancelled.Load() {
				teardownLogf("remote end: commit cancelled before %s (self=%s dismissed=%v)", step, selfPane, dismissed)
				return true
			}
			return false
		}
		_, _, pane, ok := mappedTranscript(selfPane, paneDir)
		if !ok || pane == "" {
			teardownLogf("remote end: no claude pane to type /exit into (self=%s)", selfPane)
			return teardownSentMsg{note: "no claude pane", keepNote: true}
		}
		raw, err := execRemoteTmux{}.capture(pane, true, 0)
		capture := stripLines(raw)
		note := remoteExitScreenNote(capture, err)
		// Only a screen that shows a dialog gets the Escape; any other refusal
		// ("claude is working": a turn that resumed since the poll) is
		// returned as is, since an Escape there would interrupt the turn. The
		// account dialog gets none either (remoteExitAccountNote): Escape
		// there exits Claude Code.
		if dismiss := remoteExitDismissArgs(pane, kind); note != "" && err == nil &&
			remoteDialogUp(capture) && !accountDialogUp(capture) && len(dismiss) > 0 {
			if isCancelled("the Escape") {
				return teardownSentMsg{note: remoteExitCancelledNote, keepNote: true, cancelled: true}
			}
			for _, args := range dismiss {
				if err := (execRemoteTmux{}).run(args); err != nil {
					// Typing /exit into a dialog that may still be open is the
					// hazard this exists to avoid, so a failed dismiss sends
					// nothing; the Exiting handler aborts the teardown on the
					// note. A send-keys that failed (timed out, say) may still
					// have delivered the Escape, though, so the screen is read
					// again. One showing no dialog, or one that can't be read,
					// answers flagged dialogClosed (the chip shows it even after
					// a cancel): the dialog closed, or may have. One still
					// showing a dialog answers "dialog didn't close". Nothing
					// more is typed either way.
					warnLogf("remote end: dismissing the dialog on %s failed: %v", pane, err)
					switch remoteEscapeLanded(pane) {
					case escapeDialogClosed:
						return teardownSentMsg{note: remoteExitEscapeErrNote, keepNote: true, dialogClosed: true}
					case escapeDialogUp:
						return teardownSentMsg{note: "dialog didn't close", keepNote: true}
					default: // escapeUnknown, or anything unlisted
						// The Escape may have closed the dialog: say so
						// (dialogClosed) rather than claim it is still up.
						return teardownSentMsg{note: remoteExitEscapeUnknownNote, keepNote: true, dialogClosed: true}
					}
				}
			}
			dismissed = true
			teardownLogf("remote end: Escape sent on %s (state=%v)", pane, kind)
			remoteEscapeSleep(remoteEscapeSettle)
			raw, err = execRemoteTmux{}.capture(pane, true, 0)
			capture = stripLines(raw)
			note = remoteExitScreenNote(capture, err)
		}
		// afterEscape is the answer for a refusal, a failed send or a cancel
		// from here on.
		// After an Escape it says the dialog was answered (a question
		// dismissed, a permission prompt rejected), since otherwise the
		// refusal would read as if nothing on the pane was touched, and is
		// flagged dialogClosed so the handler shows it even when a cancel
		// meanwhile makes it drop the answer: claude's state changed with
		// nobody watching. A dialog still on screen after the Escape, or a
		// screen that can't be read, says only that the Escape went in.
		afterEscape := func(note string, leftTyped bool) teardownSentMsg {
			if !dismissed {
				return teardownSentMsg{note: note, keepNote: true, leftTyped: leftTyped}
			}
			full := dialogClosedPrefix + note
			if note == remoteExitDialogOpenNote || note == remoteExitScreenUnreadNote {
				full = "Escape sent, but " + note
			}
			return teardownSentMsg{note: full, keepNote: true, leftTyped: leftTyped, dialogClosed: true}
		}
		// cancelledAfterEscape is afterEscape's answer for a cancel that left
		// nothing typed, flagged cancelled (see remoteExitWarned).
		cancelledAfterEscape := func() teardownSentMsg {
			msg := afterEscape(remoteExitCancelledNote, false)
			msg.cancelled = true
			return msg
		}
		if note != "" {
			teardownLogf("remote end: screen check on %s refused: %s (state=%v capture err=%v dismissed=%v)", pane, note, kind, err, dismissed)
			return afterEscape(note, false)
		}
		// The input box itself: C-u clears only the cursor's line, and in vim
		// NORMAL mode "/exit" would run as motions, so either way the Enter
		// could submit text nobody on the phone saw.
		vim, assumed, homeErr := remoteExitVimMode()
		note = remoteExitPromptNote(raw, vim)
		// A fresh read: remoteExitVimMode reads the config per call, so vim
		// mode turned off by /vim since the head started is seen here.
		if note == remoteExitVimNormalNote && vim && !assumed && vimNormalEmptyBox(raw) {
			// Known vim mode and an empty box: press "i" instead of refusing.
			teardownLogf("remote end: prompt on %s is in vim NORMAL mode, pressing i", pane)
			if isCancelled("pressing i") {
				return cancelledAfterEscape()
			}
			nraw, entered, cleaned, ierr := vimEnterInsert(
				func() error { return (execRemoteTmux{}).run([]string{"send-keys", "-t", pane, "i"}) },
				func() (string, error) { return execRemoteTmux{}.capture(pane, true, 0) },
				func() error { return (execRemoteTmux{}).run([]string{"send-keys", "-t", pane, "BSpace"}) },
				teardownKeySleep)
			switch {
			case ierr != nil:
				warnLogf("remote end: pressing i on %s failed: %v", pane, ierr)
				return afterEscape("couldn't leave vim normal mode: "+ierr.Error(), false)
			case entered:
				raw = nraw
				note = remoteExitPromptNote(raw, vim)
			default:
				note += vimInsertNote(cleaned)
			}
		}
		if note != "" {
			if note == remoteExitVimNormalNote && assumed {
				// The box reads as NORMAL only because no footer says INSERT
				// and vim mode was assumed on: claude's config did not parse.
				why := "no claude config file parsed"
				if homeErr != nil {
					why += fmt.Sprintf(" (home dir unresolved: %v)", homeErr)
				}
				warnLogf("remote end: refusing on %s: %s, so vim mode was assumed and the prompt reads as NORMAL", pane, why)
				note = remoteExitVimUnknownNote
			}
			teardownLogf("remote end: prompt check on %s refused: %s (dismissed=%v)", pane, note, dismissed)
			return afterEscape(note, false)
		}
		if isCancelled("typing /exit") {
			return cancelledAfterEscape()
		}
		// refusal is set by beforeEnter when the box, read again after the
		// literal, holds anything but exactly "/exit" (what is left of a
		// draft, or a cursor C-u did not reach), cannot be read, or sits
		// under a command menu highlighting another command.
		refusal := ""
		beforeEnter := func() bool {
			if cancelled != nil && cancelled.Load() {
				return false
			}
			raw, err := execRemoteTmux{}.capture(pane, true, 0)
			text, ok := promptBoxText(raw)
			switch {
			case err != nil:
				refusal = "couldn't read the prompt"
			case !ok || text != exitCommandText:
				refusal = remoteExitNotClearedNote
			case !promptMenuOK(raw):
				refusal = remoteExitMenuNote
			default:
				// The capture took a tmux round trip: a cancel that landed
				// meanwhile still stops the Enter.
				return cancelled == nil || !cancelled.Load()
			}
			teardownLogf("remote end: not submitting on %s: %s (box=%q ok=%v err=%v)", pane, refusal, text, ok, err)
			return false
		}
		err = sendPromptKeys(pane, exitCommandText, beforeEnter)
		if errors.Is(err, errPromptKeysCancelled) {
			// A refusal (beforeEnter's) or a cancel: either way /exit sits
			// typed and unsubmitted. The C-u clears only the cursor's line,
			// so the box is read again after it: an /exit still there, or a
			// box that cannot be read or found, counts as left typed.
			if refusal == "" {
				teardownLogf("remote end: commit cancelled before the Enter on %s; clearing /exit (dismissed=%v)", pane, dismissed)
			}
			if err := clearUnsubmitted(pane, exitCommandText); err != nil {
				why = clearFailedWhyFor(err)
				return afterEscape(remoteExitLeftTypedNote, true)
			}
			if why = exitLeftAfterClear(pane); why != "" {
				teardownLogf("remote end: /exit may be left in %s's prompt: %s", pane, why)
				return afterEscape(remoteExitLeftTypedNote, true)
			}
			if refusal != "" {
				return afterEscape(refusal, false)
			}
			return cancelledAfterEscape()
		}
		if err != nil {
			stage := promptKeysFailedAt(err)
			// The tmux error goes to the warning log once: as "may have been
			// submitted" below when the Enter landed anyway, otherwise here.
			if stage != promptStageEnter {
				warnLogf("remote end: typing /exit into %s failed: %v", pane, err)
			}
			switch stage {
			case promptStageEnter:
				// A send-keys that timed out may still have delivered the
				// Enter: a box that now reads empty (it held exactly /exit
				// just before), or claude has left the pane, confirms
				// claude took it. A screen that shows no box at all while
				// never showing one with anything in it is unverified:
				// claude may be mid-shutdown, or something covers a box
				// still holding /exit. Either way nothing is cleared, and
				// the exit wait decides: claude exits, or the wait times
				// out as "claude didn't exit" (for an unverified send, any
				// abort says /exit may be left typed, and a timeout also
				// clears it if the prompt still holds it).
				switch outcome, reason := exitSubmittedDespiteEnterError(selfPane, pane); outcome {
				case exitSubmitConfirmed:
					warnLogf("remote end: /exit may have been submitted (Enter timed out) on %s (%s): %v", pane, reason, err)
					return teardownSentMsg{pane: pane, sent: exitCommandText, dialogClosed: dismissed}
				case exitSubmitUnverified:
					warnLogf("remote end: /exit may have been submitted (Enter timed out) on %s (unverified: %s): %v", pane, reason, err)
					return teardownSentMsg{pane: pane, sent: exitCommandText, unverified: true, dialogClosed: dismissed}
				default:
					warnLogf("remote end: submitting /exit on %s failed (%s): %v", pane, reason, err)
				}
				// "/exit" is in the prompt, unsubmitted: the next Enter anyone
				// presses would end the session after the phone was told it
				// stayed up. Clear it, check it went, and say on the chip if
				// it did not.
				if err := clearUnsubmitted(pane, exitCommandText); err != nil {
					why = clearFailedWhyFor(err)
					return afterEscape("/exit typed but not submitted", true)
				}
				if why = exitLeftAfterClear(pane); why != "" {
					teardownLogf("remote end: /exit may be left in %s's prompt: %s", pane, why)
					return afterEscape(remoteExitLeftTypedNote, true)
				}
				return afterEscape("couldn't submit /exit", false)
			case promptStageText:
				// A send-keys -l killed part-way may have typed some of
				// it, which a search for the whole "/exit" would miss: the
				// box must read empty.
				if err := clearUnsubmitted(pane, exitCommandText); err != nil {
					why = clearFailedWhyFor(err)
					return afterEscape(remoteExitLeftTypedNote, true)
				}
				if why = textLeftAfterClear(pane, exitCommandText, clearCheckEmpty); why != "" {
					teardownLogf("remote end: /exit may be left in %s's prompt: %s", pane, why)
					return afterEscape(remoteExitLeftTypedNote, true)
				}
			}
			return afterEscape("couldn't type /exit", false)
		}
		return teardownSentMsg{pane: pane, sent: exitCommandText, dialogClosed: dismissed}
	}()
	return msg, why
}

// clearFailedWhy is the left-typed reason when tmux did not take the C-u
// meant to clear the text (clearUnsubmitted's error): nothing was cleared.
const clearFailedWhy = "the clear (C-u) failed"

// clearFailedWhyFor is clearFailedWhy with the error that failed the C-u.
func clearFailedWhyFor(err error) string {
	return clearFailedWhy + ": " + err.Error()
}

// remoteExitLeftTypedNote is remoteExitSend's left-typed answer: /exit may
// still sit typed, unsubmitted, in claude's prompt.
const remoteExitLeftTypedNote = "/exit may be left typed in prompt"

// dialogClosedPrefix goes ahead of a note when an Escape closed claude's
// dialog before what the note reports (see teardownSentMsg.dialogClosed).
const dialogClosedPrefix = "dialog closed, then "

// remoteExitEscapeErrNote is remoteExitSend's answer when the dismiss
// Escape's send-keys failed but the screen read again shows no dialog: the
// Escape may have been sent, and nothing was typed after it.
const remoteExitEscapeErrNote = "Escape may have been sent: dialog closed, /exit not typed"

// remoteExitEscapeUnknownNote is remoteExitSend's answer when the dismiss
// Escape's send-keys failed and the screen read again could not be judged
// (a failed or blank capture): the Escape may or may not have closed the
// dialog, and nothing was typed after it.
const remoteExitEscapeUnknownNote = "Escape failed; couldn't check the dialog"

// escapeCheck is remoteEscapeLanded's reading of the screen after a failed
// dismiss Escape. The zero value is escapeUnknown: nothing was read.
type escapeCheck int

const (
	// escapeUnknown: the capture failed or came back blank, so nothing says
	// whether the dialog is still up.
	escapeUnknown escapeCheck = iota
	// escapeDialogClosed: the screen was read, is not blank, and shows no
	// dialog: the Escape landed despite its error.
	escapeDialogClosed
	// escapeDialogUp: the screen shows a dialog still open.
	escapeDialogUp
)

// remoteEscapeSleep is the pause of remoteEscapeSettle after a dismiss
// Escape: a var so tests that need no real settle (a fake tmux) skip it.
// Tests that cancel inside that window restore time.Sleep.
var remoteEscapeSleep = time.Sleep

// remoteEscapeLanded reads pane again after a failed dismiss Escape, once
// remoteEscapeSettle has passed (see escapeCheck). A failed capture and a
// blank one each go to the warning log, separately.
func remoteEscapeLanded(pane string) escapeCheck {
	return remoteEscapeLandedWith(pane, func() (string, error) {
		return execRemoteTmux{}.capture(pane, true, 0)
	}, remoteEscapeSleep)
}

// remoteEscapeLandedWith is remoteEscapeLanded over capture, pausing with
// sleep.
func remoteEscapeLandedWith(pane string, capture func() (string, error), sleep func(time.Duration)) escapeCheck {
	sleep(remoteEscapeSettle)
	raw, err := capture()
	if err != nil {
		warnLogf("remote end: reading %s after the failed Escape failed: %v", pane, err)
		return escapeUnknown
	}
	screen := stripLines(raw)
	if strings.TrimSpace(screen) == "" {
		warnLogf("remote end: reading %s after the failed Escape gave a blank screen", pane)
		return escapeUnknown
	}
	if remoteDialogUp(screen) {
		return escapeDialogUp
	}
	return escapeDialogClosed
}

// exitLeftAfterClear is textLeftAfterClear for a whole /exit.
func exitLeftAfterClear(pane string) string {
	return textLeftAfterClear(pane, exitCommandText, clearCheckText)
}

// clearCheck selects what textLeftAfterClear takes as the text left typed.
type clearCheck int

const (
	// clearCheckText: a box row containing the whole text (promptBoxHolds, a
	// per-row strings.Contains). For text that was typed whole: a cancel, a
	// refusal, or a failed Enter. Text wrapped across rows, or only part of
	// it, is not found by it.
	clearCheckText clearCheck = iota
	// clearCheckEmpty: anything but a box that reads empty (promptBoxText ok
	// and ""), so a box spanning several rows counts as holding text. For a
	// failed literal send, which may have typed only a prefix ("/ex").
	clearCheckEmpty
)

// textLeftAfterClear reads pane's input box after the C-u that cleared an
// unsubmitted text (/exit, or the desk's wrap-up command): "" when the box
// was read and does not hold the text, otherwise why it may still be there.
// What counts as holding it is check's: with clearCheckText a box row that
// contains the whole text (a per-row strings.Contains, promptBoxHolds), with
// clearCheckEmpty anything but a box that reads empty (for a failed literal
// send, which may have typed only part of the text). A capture that fails,
// or a box that cannot be found, is not taken as cleared: nothing was
// verified.
//
// claude redraws asynchronously, so a capture taken the moment the C-u's
// send-keys returns can still show the text it is about to erase. The box
// is therefore read only after teardownKeyDelay, and then up to
// exitClearReads times, exitClearRetryDelay apart: the first clean read
// answers "", and only a box that reads as holding the text (or unreadable,
// or missing) every time is reported, with the last read's reason. Blocks
// for up to about half a second plus the captures: call it off the Update
// loop.
func textLeftAfterClear(pane, text string, check clearCheck) string {
	return textLeftAfterClearWith(text, check, func() (string, error) {
		return execRemoteTmux{}.capture(pane, true, 0)
	}, exitClearSleep)
}

// exitSubmitOutcome is exitSubmittedDespiteEnterError's answer.
type exitSubmitOutcome int

const (
	// exitNotSubmitted: a read saw a box holding something, or no read saw
	// anything (every capture failed or came back blank). /exit is taken as
	// typed and unsubmitted: the caller clears it.
	exitNotSubmitted exitSubmitOutcome = iota
	// exitSubmitConfirmed: the box read empty, or claude has left the pane.
	exitSubmitConfirmed
	// exitSubmitUnverified: at least one non-blank read found no box, and no
	// read found one holding anything. claude may be shutting down (it
	// unmounts the prompt as /exit starts), or a dialog or redraw covers a
	// box that still holds /exit: nothing tells the two apart yet.
	exitSubmitUnverified
)

// exitSubmittedDespiteEnterError judges whether claude took a typed /exit
// whose Enter failed, and says why (for the warning log). Only
// remoteExitSend asks: its beforeEnter read the box holding exactly /exit
// right before that Enter, so an empty box now means the Enter reached
// claude anyway (a send-keys that ran out its teardownTmuxTimeout after
// delivering the key, say). claude redraws asynchronously, so, as
// textLeftAfterClear does, it reads the box only after teardownKeyDelay and
// then up to exitClearReads times, exitClearRetryDelay apart (all through
// exitClearSleep). Each read is one of:
//
//   - a box that reads empty: exitSubmitConfirmed at once;
//   - a box holding anything (/exit still, other text, or several rows):
//     /exit was seen unsubmitted;
//   - a non-blank screen with no box: noted, then the pane is checked as
//     below;
//   - a failed capture, or a blank one (no screen to judge): only the pane
//     is checked.
//
// The pane check (paneExited over selfPane's listPanes, the exit wait's own
// probe) answers exitSubmitConfirmed at once for a pane claude has left,
// since /exit has already run.
//
// After the last read the answer is exitNotSubmitted if any read saw a box
// holding something, or if no read saw a screen at all: the caller then
// clears and reports as for any failed Enter. Otherwise (at least one
// non-blank read found no box, none found one holding anything) it is
// exitSubmitUnverified, and the caller clears nothing (the Enter may have
// landed, and a C-u could land in whatever covers the box): the exit wait
// decides. Any abort out of it says /exit may be left typed; one that times
// out also checks the prompt and clears it if it still holds /exit
// (clearUnverifiedExitCmd; see model.teardownSentUnverified). Failed and blank
// captures go to teardownLogf. The desk's send (teardownSend) does not ask,
// since it never read the box before its Enter; someone at the pane sees
// what happened.
func exitSubmittedDespiteEnterError(selfPane, pane string) (exitSubmitOutcome, string) {
	return exitSubmittedDespiteEnterErrorWith(pane, func() (string, error) {
		return execRemoteTmux{}.capture(pane, true, 0)
	}, func() bool {
		return paneExited(listPanes(selfPane), pane)
	}, exitClearSleep)
}

// exitSubmittedDespiteEnterErrorWith is exitSubmittedDespiteEnterError over
// capture and gone (whether claude has left the pane), pausing with sleep.
func exitSubmittedDespiteEnterErrorWith(pane string, capture func() (string, error), gone func() bool, sleep func(time.Duration)) (exitSubmitOutcome, string) {
	sawText := false  // a read found a box holding something
	sawNoBox := false // a non-blank capture found no box
	for i := 0; i < exitClearReads; i++ {
		if i == 0 {
			sleep(teardownKeyDelay)
		} else {
			sleep(exitClearRetryDelay)
		}
		raw, err := capture()
		switch {
		case err != nil:
			teardownLogf("remote end: reading %s's prompt after the failed Enter failed: %v", pane, err)
		case strings.TrimSpace(ansi.Strip(raw)) == "":
			teardownLogf("remote end: reading %s's prompt after the failed Enter gave a blank screen", pane)
		case promptBoxRows(raw) == nil:
			sawNoBox = true
		default:
			if text, ok := promptBoxText(raw); ok && text == "" {
				return exitSubmitConfirmed, "the prompt box read empty"
			}
			sawText = true
			continue
		}
		if gone() {
			teardownLogf("remote end: claude has left %s after the failed Enter", pane)
			return exitSubmitConfirmed, "claude has left the pane"
		}
	}
	switch {
	case sawText:
		return exitNotSubmitted, "the prompt box still held text"
	case sawNoBox:
		teardownLogf("remote end: no prompt box on %s after the failed Enter, and none seen holding anything; unverified, leaving it to the exit wait", pane)
		return exitSubmitUnverified, "no prompt box on screen, and none seen holding anything"
	}
	return exitNotSubmitted, "the prompt couldn't be read"
}

// exitClearReads and exitClearRetryDelay bound the re-reads of both
// textLeftAfterClear (after a C-u) and exitSubmittedDespiteEnterError (after
// a failed Enter): three reads, the last about half a second after the key.
const (
	exitClearReads      = 3
	exitClearRetryDelay = 125 * time.Millisecond
)

// exitClearSleep is the pause before each read of textLeftAfterClear and
// exitSubmittedDespiteEnterError: a var so tests record the delays instead
// of waiting them out.
var exitClearSleep = time.Sleep

// textLeftAfterClearWith is textLeftAfterClear over capture, pausing with
// sleep: teardownKeyDelay before the first read, exitClearRetryDelay before
// each later one.
func textLeftAfterClearWith(text string, check clearCheck, capture func() (string, error), sleep func(time.Duration)) string {
	why := ""
	for i := 0; i < exitClearReads; i++ {
		if i == 0 {
			sleep(teardownKeyDelay)
		} else {
			sleep(exitClearRetryDelay)
		}
		raw, err := capture()
		if err != nil {
			why = fmt.Sprintf("reading the prompt after the clear failed: %v", err)
			continue
		}
		if promptBoxRows(raw) == nil {
			why = "no prompt box found after the clear"
			continue
		}
		switch check {
		case clearCheckText:
			if !promptBoxHolds(raw, text) {
				return ""
			}
			why = text + " still in the prompt after the clear"
		case clearCheckEmpty:
			if promptBoxEmpty(raw) {
				return ""
			}
			why = "the prompt isn't empty after the clear (part of " + text + " may be in it)"
		default:
			// Nothing to judge the box by: never taken as cleared.
			why = fmt.Sprintf("unknown clear check %d", check)
		}
	}
	return why
}

// handleEndRequest judges one poll's end request (raw, "" when none) and
// returns the cmds it needs: the unset that consumes it and, when it is acted
// on, the /exit. It commits through the same commitTeardownExitWith the keys
// reach, but with its own screen-checked send (remoteExitCmd) in place of the
// keys' teardownSendCmd; everything after that (the claudeGone probe, the
// kill, the closing publish of "exiting") is the existing teardown machinery.
// A commit records the request's stamp (endRemoteAt) so a later abort can be
// published back as a failed verdict; a refusal of a readable, in-window
// request (or of one only just past the window, "request expired") publishes
// a refused one (see endResultOption), including one that arrives while the
// session is already exiting ("already exiting"). No verdict is published
// for:
//
//   - one read by a head with no pane (there is nowhere to write it, nor any
//     session to end), checked before anything else, so no verdict is ever
//     queued only to be dropped;
//   - an unreadable request;
//   - one more than 2×endRequestMaxAge old, or stamped in the future beyond
//     endRequestMaxAge;
//   - one past the window that also predates this head's start.
//
// Every new non-empty value is consumed whether or not it is acted on,
// garbage included: this path ends sessions, so a mark the head cannot read,
// or one too old to be what anyone is waiting on, is dropped rather than left
// for a later phase or a later head to act on. (A head with no pane cannot
// consume anything; it only records the value as seen.)
func (m model) handleEndRequest(raw string, now time.Time) (model, tea.Cmd) {
	if raw == "" || raw == m.endRequestSeen {
		return m, nil
	}
	m.endRequestSeen = raw
	if m.selfPane == "" {
		// No verdict and no unset: without a pane there is nowhere to write
		// either. First, so none of the checks below queues a verdict that
		// could never be published.
		warnLogf("remote end: ignored %q phase=%v: no pane", raw, m.teardown)
		return m, nil
	}
	consume := endRequestClearCmd(m.selfPane, raw)
	verb, at, ok := parseEndRequest(raw)
	if !ok {
		warnLogf("remote end: dropped unreadable request %q", raw)
		return m, consume
	}
	// Both directions: the remote and the head share a clock, so a request
	// stamped well in the future is as suspect as one well in the past.
	if age := now.Sub(at); age > endRequestMaxAge || age < -endRequestMaxAge {
		teardownLogf("remote end: dropped stale request %q age=%v", raw, age)
		// Only just stale (a slow poll, a busy head): the phone may still be
		// waiting, so say why. Older, future-stamped, or from before this
		// head started, nobody is: those only go to the debug log.
		if age <= 2*endRequestMaxAge && age > 0 && !at.Before(m.startedAt) {
			return m.refuseEndRequest("request expired", raw, at, now), consume
		}
		return m, consume
	}
	if at.Before(m.startedAt) {
		// In window, so the phone may still be waiting: say why.
		teardownLogf("remote end: dropped request %q from before this head started at %v", raw, m.startedAt)
		return m.publishEndResult(at, endVerdictRefused, "its status pane restarted"), consume
	}
	if m.teardown == teardownExiting {
		// The exit already in flight reports its own outcome under its own
		// stamp; this request gets a verdict of its own, or the phone that
		// sent it would wait on nothing. The chip notes it too, so nobody at
		// the pane wonders about it.
		return m.refuseEndRequest("already exiting", raw, at, now), consume
	}
	switch verb {
	case endVerbEnd:
		// The polite verb carries no authority of its own: it is the remote
		// pressing the final `x`, so it needs the same evidence the key does.
		if m.teardown != teardownReady {
			return m.refuseEndRequest("not ready", raw, at, now), consume
		}
		if reason := m.remoteStartingReason(); reason != "" {
			return m.refuseEndRequest(reason, raw, at, now), consume
		}
		// Stricter than the key: someone at the pane can see a dialog that
		// opened after the gate did; the phone cannot, and /exit's Enter
		// would answer it. Only a session genuinely at rest takes `end`.
		if m.state.Kind == StateBlocked {
			return m.refuseEndRequest("claude is "+blockedWhy(m.state.ToolName), raw, at, now), consume
		}
		if !remoteEndAllowed(m.state.Kind) {
			return m.refuseEndRequest("claude is busy", raw, at, now), consume
		}
		teardownLogf("remote end: commit from ready jsonl=%s", m.jsonlPath)
		// The `c` ladder never crosses a teardown (claudeRestartKey); a commit
		// that did not come through the keys must disarm it, or a later `c`
		// would respawn claude mid-exit.
		m.claudeRestartArmed = false
		// The same clearing force does: a note still on the chip (an earlier
		// refusal) belongs to an earlier attempt, not to this commit. A live
		// left-typed warning stays until a send shows its C-u ran (see
		// clearNoteForRemoteCommit).
		m = m.clearNoteForRemoteCommit(now)
		// remoteExitCmd, not the keys' send: it reads the screen before
		// typing, since a dialog may have opened since the last poll.
		var exit tea.Cmd
		m, exit = m.commitRemoteExit(now, at)
		return m, tea.Batch(consume, exit)
	case endVerbWrap:
		// The first `x`, asked from the switcher. The head decides as the key
		// does, plus the checks a sender who cannot see the screen needs:
		// nothing is typed into a startup dialog, and a wrap-up already
		// under way is not started again.
		if m.teardown != teardownIdle {
			return m.refuseEndRequest("a wrap-up is already under way", raw, at, now), consume
		}
		if reason := m.remoteStartingReason(); reason != "" {
			return m.refuseEndRequest(reason, raw, at, now), consume
		}
		if m.state.Kind == StateBlocked {
			return m.refuseEndRequest("claude is "+blockedWhy(m.state.ToolName), raw, at, now), consume
		}
		teardownLogf("remote wrap: arm from switcher jsonl=%s", m.jsonlPath)
		var arm tea.Cmd
		m, arm = m.teardownKey()
		return m, tea.Batch(consume, arm)
	case endVerbForce:
		// Mid-turn, /exit would be typed into a running turn; still starting,
		// it would answer a startup dialog (see remoteForceAllowed). A resting
		// session (idle, or stopped on a question such as a blocked wrap-up
		// asking about unpushed work) is exactly what force exists for.
		if reason := m.remoteStartingReason(); reason != "" {
			return m.refuseEndRequest(reason, raw, at, now), consume
		}
		if m.state.Kind == StateBlocked {
			// Its Esc exits Claude Code and it refuses typed text: nothing
			// force does is safe there, and waiting will not clear it.
			return m.refuseEndRequest("claude is "+blockedWhy(m.state.ToolName), raw, at, now), consume
		}
		if !remoteForceAllowed(m.state.Kind) {
			return m.refuseEndRequest("claude is busy", raw, at, now), consume
		}
		// The wrap-up's keys have landed but its turn has not visibly started
		// (teardownSubmitted is still false): the state read above predates
		// it, and /exit would be typed into a wrap-up that is about to run.
		if m.teardown == teardownSent && !m.teardownSubmitted {
			return m.refuseEndRequest("the wrap-up is starting", raw, at, now), consume
		}
		teardownLogf("direct-commit (remote) phase=%v jsonl=%s", m.teardown, m.jsonlPath)
		// The same clearing teardownDirectKey's arm does, for the same reason:
		// whatever the gate last read (blocked, its reason, auto) is stale the
		// moment the gate is skipped, and must not reach the chip.
		m.teardownBlocked = false
		m.teardownBlockReason = ""
		m.teardownAuto = false
		m = m.clearNoteForRemoteCommit(now) // see the end case
		m.claudeRestartArmed = false        // see the end case
		// A dialog open on the pane (the blocked wrap-up's question is the
		// common case) is closed before /exit is typed, and the screen is
		// checked before typing; see remoteExitCmd.
		var exit tea.Cmd
		m, exit = m.commitRemoteExit(now, at)
		return m, tea.Batch(consume, exit)
	default:
		// parseEndRequest admits only the verbs above; a new one must be
		// decided here, not fall through to nothing.
		return m.refuseEndRequest("unknown request", raw, at, now), consume
	}
}

// commitRemoteExit commits the exit for the remote request stamped at, with
// remoteExitCmd as the send and a fresh cancel signal that abortTeardown
// sets, so an esc at the pane while the send is still settling types
// nothing.
func (m model) commitRemoteExit(now, at time.Time) (model, tea.Cmd) {
	cancel := new(atomic.Bool)
	return m.commitTeardownExitWith(now, at, cancel, remoteExitCmd(m.selfPane, m.paneDir, m.jsonlPath, m.state.Kind, cancel))
}

// remoteStartingReason is why the session counts as still starting for a
// remote end, "" when it does not. trustOverride publishes the folder-trust
// dialog as Awaiting, which the server lets force through; the head knows it
// is a startup consent that /exit's Enter would accept, and says so.
func (m model) remoteStartingReason() string {
	switch {
	case m.state.Kind == StateAwaiting && m.state.ToolName == trustToolName:
		return "the folder trust prompt is open"
	case m.state.Kind == StateWaiting:
		return "claude is still starting"
	}
	return ""
}

// refuseEndRequest leaves the teardown where it was, says why on the chip
// (for teardownNoteTTL, like an abort's reason) and publishes the same reason
// back to the phone as a refused verdict for the request stamped at.
func (m model) refuseEndRequest(reason, raw string, at, now time.Time) model {
	note := "remote end refused: " + reason
	teardownLogf("remote end: %s request=%q phase=%v state=%v jsonl=%s",
		note, raw, m.teardown, m.state.Kind, m.jsonlPath)
	m = m.setTeardownNote(note, now)
	return m.publishEndResult(at, endVerdictRefused, reason)
}

// setTeardownNote puts note on the chip for teardownNoteTTL. A "left typed in
// prompt" warning still on the chip guards the next Enter at the desk, so the
// note joins it rather than replacing it (and the warning's flag stays);
// otherwise the note replaces whatever was there and clears the flag. Only
// the warning and the latest note are shown: the note is rebuilt from the
// warning each time, so repeated refusals do not pile up behind it.
// abortTeardown keeps a live warning the same way.
func (m model) setTeardownNote(note string, now time.Time) model {
	m = m.withLeftTypedWarning(m.leftTypedWarning(now), note)
	m.teardownNoteAt = now
	return m
}

// setLeftTypedNote puts a "left typed in prompt" warning on the chip, marked
// so later notes join it rather than hide it (see setTeardownNote).
func (m model) setLeftTypedNote(note string, now time.Time) model {
	m.teardownNote = note
	m.teardownNoteAt = now
	m.teardownNoteLeftTyped = true
	m.teardownNoteWarning = note
	return m
}

// leftTypedWarning is the "left typed in prompt" warning still live on the
// chip at now, "" when there is none or it has outlived teardownNoteTTL.
// teardownNoteWarning holds it; a flagged note without one (set directly)
// counts as the warning itself.
func (m model) leftTypedWarning(now time.Time) string {
	if !m.teardownNoteLeftTyped || m.teardownNote == "" || now.Sub(m.teardownNoteAt) >= teardownNoteTTL {
		return ""
	}
	if m.teardownNoteWarning != "" {
		return m.teardownNoteWarning
	}
	return m.teardownNote
}

// withLeftTypedWarning sets the chip's note to note, after warn when warn (a
// live left-typed warning) is not "", keeping the warning flagged; with no
// warning it is note alone and the flag is cleared. teardownNoteAt is the
// caller's to set.
func (m model) withLeftTypedWarning(warn, note string) model {
	if warn == "" {
		m.teardownNote = note
		m.clearLeftTyped()
		return m
	}
	m.teardownNote = warn
	if note != "" && note != warn {
		m.teardownNote = warn + "; " + note
	}
	m.teardownNoteLeftTyped = true
	m.teardownNoteWarning = warn
	return m
}

// clearLeftTyped drops the left-typed mark: the text it warned about is known
// to be gone (a send's C-u went through), or a desk arm owns the prompt now.
func (m *model) clearLeftTyped() {
	m.teardownNoteLeftTyped = false
	m.teardownNoteWarning = ""
}

// clearLeftTypedAfterSend is a current send's success: its C-u went through,
// so nothing an earlier attempt left typed is still in the prompt. The
// warning leaves the chip (when it is all the chip shows) and its mark goes.
func (m model) clearLeftTypedAfterSend() model {
	if m.teardownNoteLeftTyped {
		if m.teardownNote == m.leftTypedWarning(time.Now()) {
			m.teardownNote = ""
		}
		m.clearLeftTyped()
	}
	return m
}

// clearNoteForRemoteCommit clears the chip for a remote commit: a note from
// an earlier attempt (a refusal) does not belong to it. A live left-typed
// warning stays, alone: remoteExitCmd may refuse before its C-u (a dialog, a
// running turn, no pane), and then /exit may still sit typed in the prompt.
// It is dropped only when a send's success answer shows the C-u ran (the
// teardownSentMsg handler).
func (m model) clearNoteForRemoteCommit(now time.Time) model {
	return m.withLeftTypedWarning(m.leftTypedWarning(now), "")
}

// unverifiedClear is clearUnverifiedExitCmd's outcome. The zero value is
// unverifiedClearLeft: nothing showed /exit gone.
type unverifiedClear int

const (
	// unverifiedClearLeft: /exit may still sit typed (the box could not be
	// read or found, a dialog covers it, or the C-u failed or was not read
	// back clean). why says which.
	unverifiedClearLeft unverifiedClear = iota
	// unverifiedClearDone: the box held exactly /exit, the C-u went in, and
	// the box read back without it.
	unverifiedClearDone
	// unverifiedClearNotOurs: the box was read and holds something other
	// than /exit (a draft typed during the wait, or nothing at all): /exit
	// is not there, and what is there is not the head's to erase, so it was
	// left alone.
	unverifiedClearNotOurs
)

func (u unverifiedClear) String() string {
	switch u {
	case unverifiedClearDone:
		return "cleared"
	case unverifiedClearNotOurs:
		return "not ours"
	}
	return "left"
}

// unverifiedExitClearedMsg is clearUnverifiedExitCmd's answer for the exit
// whose teardownGen was gen: its outcome on pane, why /exit may still be
// typed (unverifiedClearLeft) or why the box was left alone
// (unverifiedClearNotOurs), abortNote, the chip note the abort that issued
// the clear left, and escaped, whether that exit wait followed an Escape
// that closed claude's dialog (model.teardownEscaped, read before the abort
// reset it; see applyUnverifiedExitCleared).
type unverifiedExitClearedMsg struct {
	gen       int
	pane, why string
	outcome   unverifiedClear
	abortNote string
	escaped   bool
}

// unverifiedExitClearedNote is the chip note once the clear after an
// unverified exit's timeout was read back clean.
const unverifiedExitClearedNote = "claude didn't exit; /exit cleared from prompt"

// unverifiedExitNotOursNote is the chip note when the prompt, read after an
// unverified exit's timeout, no longer held /exit: it was left alone.
const unverifiedExitNotOursNote = "claude didn't exit; /exit not in prompt"

// clearUnverifiedExitCmd checks, and clears, the prompt of an exit whose
// send was unverified (see model.teardownSentUnverified) and whose exit wait
// timed out: /exit may still sit typed there, since nothing confirmed its
// Enter. See clearUnverifiedExitWith for what it does on which screen.
// abortNote is the chip note the timeout's abort left, carried back for
// applyUnverifiedExitCleared, as is escaped (see unverifiedExitClearedMsg).
// The abort has already told the phone and the chip that /exit may be left
// typed; every outcome goes to the warning log, so the log's last word on
// the attempt is this one. Blocks for the captures and the C-u: call it off
// the Update loop.
func clearUnverifiedExitCmd(pane string, gen int, abortNote string, escaped bool) tea.Cmd {
	return func() tea.Msg {
		outcome, why := clearUnverifiedExitWith(pane, escaped, func() (string, error) {
			return execRemoteTmux{}.capture(pane, true, 0)
		}, func() error {
			return clearUnsubmitted(pane, exitCommandText)
		}, func() string {
			return exitLeftAfterClear(pane)
		})
		return unverifiedExitClearedMsg{gen: gen, pane: pane, why: why, outcome: outcome, abortNote: abortNote, escaped: escaped}
	}
}

// clearUnverifiedExitWith is clearUnverifiedExitCmd's check and clear, over
// capture (the screen, escapes kept), clear (the C-u) and readBack (the box
// read again after it: exitLeftAfterClear's "" or why). The screen is read
// first, and the C-u goes only to a box holding exactly /exit with no dialog
// up, so it can neither land in a dialog nor erase a draft typed during the
// wait:
//
//   - a failed capture, a blank screen, no box (or one spanning several
//     rows), or a dialog up: nothing is sent, and the answer is
//     unverifiedClearLeft with why;
//   - a box holding /exit with more typed after it: nothing is sent (a C-u
//     would erase the draft too), and the answer is unverifiedClearLeft,
//     since the next Enter may still submit /exit;
//   - a box holding anything else (a draft, or nothing): nothing is sent,
//     and the answer is unverifiedClearNotOurs: /exit is not there;
//   - a box holding exactly /exit: one C-u, then the read-back (as after
//     any whole /exit, clearCheckText). A failed C-u, or a read-back still
//     finding /exit (or no box), is unverifiedClearLeft; a clean one is
//     unverifiedClearDone.
//
// One window remains: the C-u follows the read by one tmux round trip, and
// a key typed at the desk, or a dialog opened, in between still meets it (a
// C-u erases only the cursor's line, back to its start). That is
// milliseconds, against the exit wait's whole teardownExitTimeout a blind
// C-u would cover. Every outcome writes one warning line, which records
// escaped as dialogClosed (the exit wait followed an Escape that closed
// claude's dialog).
func clearUnverifiedExitWith(pane string, escaped bool, capture func() (string, error), clear func() error, readBack func() string) (unverifiedClear, string) {
	left := func(why string) (unverifiedClear, string) {
		warnLogf("remote end: /exit may be left typed in claude's prompt on %s (unverified Enter, no exit): %s (dialogClosed=%v)", pane, why, escaped)
		return unverifiedClearLeft, why
	}
	raw, err := capture()
	if err != nil {
		return left(fmt.Sprintf("couldn't read the prompt: %v", err))
	}
	if remoteDialogUp(stripLines(raw)) {
		return left("a dialog is up; not cleared")
	}
	text, ok := promptBoxText(raw)
	if !ok {
		if promptBoxRows(raw) != nil {
			return left("the prompt box spans several rows; not cleared")
		}
		return left(unverifiedExitNoBoxWhy)
	}
	if text != exitCommandText && strings.HasPrefix(text, exitCommandText) {
		// The next Enter may still submit /exit with this tail.
		return left("the prompt holds /exit plus other text; not cleared")
	}
	if text != exitCommandText {
		why := "the prompt holds other text"
		if text == "" {
			why = "the prompt is empty"
		}
		warnLogf("remote end: /exit is no longer in claude's prompt on %s (unverified Enter, no exit): %s; not ours to clear, left alone (dialogClosed=%v)", pane, why, escaped)
		return unverifiedClearNotOurs, why
	}
	if err := clear(); err != nil {
		return left(clearFailedWhyFor(err))
	}
	if why := readBack(); why != "" {
		return left(why)
	}
	warnLogf("remote end: cleared the unverified /exit from claude's prompt on %s after the exit wait; read back clean (dialogClosed=%v)", pane, escaped)
	return unverifiedClearDone, ""
}

// unverifiedExitNoBoxWhy is clearUnverifiedExitWith's why for a screen with
// no prompt box on it (blank included): nothing was cleared.
const unverifiedExitNoBoxWhy = "no prompt box on screen; not cleared"

// applyUnverifiedExitCleared takes clearUnverifiedExitCmd's answer. The
// verdict is already out (abortTeardown) and stays as it was: the phone
// keeps "/exit may be left typed in prompt". Only the chip changes, and only
// while nothing has happened since: the answer's gen is still current and
// the teardown idle. Otherwise it is only logged, a Left answer included: the
// clear itself already wrote its outcome to the warning log.
//
//   - unverifiedClearLeft: the left-typed warning stays. If it has left the
//     chip, it is put back ahead of whatever note is still live there
//     (withLeftTypedWarning), not over it.
//   - unverifiedClearDone and unverifiedClearNotOurs: /exit is not in the
//     prompt. If the chip still shows exactly what the abort left
//     (abortNote), it is replaced by unverifiedExitClearedNote or
//     unverifiedExitNotOursNote, with "dialog closed, then " ahead of it
//     when the exit wait followed an Escape (msg.escaped), as the abort's
//     own note had. If something has joined it since (a
//     refusal), only the left-typed warning is dropped, and only when the
//     warning reads remoteExitLeftTypedNote; the rest stays (or, if nothing
//     is left, the cleared or not-ours note, prefixed as above, takes its
//     place). Otherwise the
//     chip is left as it is.
//
// teardownNoteAt is set only when the note changes, so a new result shows
// for a full teardownNoteTTL while a note left untouched keeps its own
// expiry.
func (m model) applyUnverifiedExitCleared(msg unverifiedExitClearedMsg, now time.Time) model {
	if msg.gen != m.teardownGen || m.teardown != teardownIdle {
		teardownLogf("unverified exit clear answer dropped: gen=%d current=%d phase=%v outcome=%v why=%q",
			msg.gen, m.teardownGen, m.teardown, msg.outcome, msg.why)
		return m
	}
	switch msg.outcome {
	case unverifiedClearDone, unverifiedClearNotOurs:
		note := unverifiedExitClearedNote
		if msg.outcome == unverifiedClearNotOurs {
			note = unverifiedExitNotOursNote
		}
		if msg.escaped {
			// The abort's note said the Escape closed the dialog; its
			// replacement keeps saying so. The constants never carry the
			// prefix, so it goes on once.
			note = dialogClosedPrefix + note
		}
		switch {
		case m.teardownNote == msg.abortNote:
			m.clearLeftTyped()
			m.teardownNote = note
			m.teardownNoteAt = now
		// A compound warning (an older left-typed warning with
		// remoteExitLeftTypedNote joined to it, abortTeardownWith) never
		// matches here: once a note has joined it, the chip keeps the
		// whole warning. That is conservative and intended.
		case m.teardownNoteLeftTyped && m.teardownNoteWarning == remoteExitLeftTypedNote:
			rest := strings.TrimPrefix(strings.TrimPrefix(m.teardownNote, m.teardownNoteWarning), "; ")
			if rest == "" {
				rest = note
			}
			m.clearLeftTyped()
			m.teardownNote = rest
			m.teardownNoteAt = now
		}
	default:
		if m.leftTypedWarning(now) == "" {
			other := ""
			if now.Sub(m.teardownNoteAt) < teardownNoteTTL {
				other = m.teardownNote
			}
			m = m.withLeftTypedWarning(remoteExitLeftTypedNote, other)
			m.teardownNoteAt = now
		}
	}
	return m
}
