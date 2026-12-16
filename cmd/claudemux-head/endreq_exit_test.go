package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// fakeEndTmux is a `tmux` on PATH that logs each call's argv, one line per
// call, and answers just enough for remoteExitCmd: a pane listing with a
// head (%0) and a claude pane (%1) in one window, the screen fixture for
// capture-pane, and success for every send. Env vars make single steps fail:
// FAKE_NO_PANES (empty listing), FAKE_FAIL_ESC (the Escape send;
// FAKE_FAIL_ESC_LANDS fails it after it took effect, applying FAKE_AFTER_ESC),
// FAKE_FAIL_SEND (the literal /exit send), FAKE_FAIL_ENTER (the Enter),
// FAKE_FAIL_RECLEAR (a C-u sent after the literal or the Enter failed),
// FAKE_FAIL_CLEAR (a C-u sent after the literal landed, such as the clear
// after a cancel before the Enter), FAKE_FAIL_FIRST_CLEAR (the C-u sent
// before any text) and FAKE_FAIL_KILL (kill-session). The kill's session
// lookup (display-message of #{session_id}) fails with FAKE_FAIL_LOOKUP and
// answers nothing with FAKE_EMPTY_LOOKUP; has-session (the kill's re-check)
// reports the session gone unless FAKE_KILL_SURVIVES, and fails some other
// way (deciding nothing) with FAKE_HAS_SESSION_ERR. FAKE_AFTER_ESC names a
// file whose contents become the screen once an Escape lands, so a test can
// show a dialog that closes, FAKE_ESC_MARK a file created once an Escape
// lands, and FAKE_TEXT_MARK a file created once the literal text is sent.
// Once the literal text is sent, captures show it typed: the last line
// holding "❯" (the input box) reads "❯ <text>", until a C-u lands.
// FAKE_AFTER_TEXT instead names a file whose contents become the screen then
// (a draft C-u left behind, say), and FAKE_AFTER_CLEAR one whose contents
// become the screen once a C-u lands after the text. With
// FAKE_FAIL_CAPTURE_AFTER_TEXT every capture after the text fails, with
// FAKE_FAIL_FIRST_CAPTURE_AFTER_TEXT only the first one does, and with
// FAKE_ENTER_LANDS a failing Enter (FAKE_FAIL_ENTER) still takes the typed
// text out of the box, as a send-keys that timed out after delivering the
// key would. FAKE_ENTER_LANDS_LATE makes a failing Enter take the text out
// only after the next capture (which still shows it), as claude redrawing
// late would; FAKE_CLAUDE_EXITS_ON_ENTER makes a failing Enter take claude's
// pane away (later captures fail with "can't find pane" and list-panes no
// longer lists %1); with FAKE_FAIL_CAPTURE_AFTER_ENTER every capture after a
// failing Enter fails, and FAKE_AFTER_ENTER names a file whose contents
// become the screen once a failing Enter is sent (the typed text gone with
// the old screen: a dialog drawn over the box, say). With
// FAKE_FAIL_OPTIONS every set-option and if-shell (the request's unset, the
// verdict's write) fails. FAKE_PRETYPED, set before the first capture, shows
// its text typed in the box from that capture on (until a C-u lands), as if
// it had been typed before the test began. It pins
// remoteExitVimMode on (read from a parsed config), makes the settle sleeps
// (teardownKeySleep, remoteEscapeSleep, exitClearSleep) instant (a test
// that cancels inside one restores it: realSettleSleeps), sends the warning
// log to a temp dir (a test that reads it sets its own), and returns the
// log's path.
func fakeEndTmux(t *testing.T, screen string) string {
	t.Helper()
	bin, dir := t.TempDir(), t.TempDir()
	log := filepath.Join(dir, "tmux.log")
	screenFile := filepath.Join(dir, "screen.txt")
	sendFailed := filepath.Join(dir, "send-failed")
	firstCaptureFailed := filepath.Join(dir, "first-capture-failed")
	textSent := filepath.Join(dir, "text-sent")
	typedFile := filepath.Join(dir, "typed")
	enterFailed := filepath.Join(dir, "enter-failed")
	enterLate := filepath.Join(dir, "enter-late")
	paneGone := filepath.Join(dir, "pane-gone")
	pretyped := filepath.Join(dir, "pretyped")
	if err := os.WriteFile(screenFile, []byte(screen), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$1" in
list-panes)
	if [ -e "` + paneGone + `" ]; then
		printf '%%0 @1 claudemux-head /tmp\n'
	else
		[ -n "$FAKE_NO_PANES" ] || printf '%%0 @1 claudemux-head /tmp\n%%1 @1 claude /tmp\n'
	fi
	exit 0 ;;
display-message)
	case "$*" in *session_id*)
		[ -n "$FAKE_FAIL_LOOKUP" ] && { echo "fake: lookup refused" >&2; exit 1; }
		[ -n "$FAKE_EMPTY_LOOKUP" ] && exit 0 ;;
	esac
	echo 0
	exit 0 ;;
has-session)
	[ -n "$FAKE_KILL_SURVIVES" ] && exit 0
	[ -n "$FAKE_HAS_SESSION_ERR" ] && { echo "fake: lost server connection" >&2; exit 1; }
	echo "fake: can't find session" >&2
	exit 1 ;;
capture-pane)
	[ -n "$FAKE_PRETYPED" ] && [ ! -e "` + pretyped + `" ] && {
		printf '%s' "$FAKE_PRETYPED" > "` + typedFile + `"; : > "` + pretyped + `"; }
	[ -e "` + paneGone + `" ] && { echo "can't find pane: %1" >&2; exit 1; }
	[ -n "$FAKE_FAIL_CAPTURE_AFTER_ENTER" ] && [ -e "` + enterFailed + `" ] && { echo "fake: capture refused" >&2; exit 1; }
	[ -n "$FAKE_FAIL_CAPTURE_AFTER_TEXT" ] && [ -e "` + textSent + `" ] && { echo "fake: capture refused" >&2; exit 1; }
	[ -n "$FAKE_FAIL_FIRST_CAPTURE_AFTER_TEXT" ] && [ -e "` + textSent + `" ] && [ ! -e "` + firstCaptureFailed + `" ] && {
		: > "` + firstCaptureFailed + `"; echo "fake: capture refused" >&2; exit 1; }
	if [ -e "` + typedFile + `" ]; then
		awk -v t="$(cat "` + typedFile + `")" '{ l[NR] = $0; if (index($0, "❯")) last = NR }
			END { for (i = 1; i <= NR; i++) print (i == last ? "❯ " t : l[i]) }' "` + screenFile + `"
	else
		cat "` + screenFile + `"
	fi
	[ -e "` + enterLate + `" ] && rm -f "` + enterLate + `" "` + typedFile + `"
	exit 0 ;;
send-keys)
	case "$*" in *Escape*)
		[ -n "$FAKE_FAIL_ESC" ] && { echo "fake: escape refused" >&2; exit 1; }
		[ -n "$FAKE_FAIL_ESC_LANDS" ] && {
			[ -n "$FAKE_AFTER_ESC" ] && cp "$FAKE_AFTER_ESC" "` + screenFile + `"
			echo "fake: escape timed out" >&2; exit 1; }
		[ -n "$FAKE_AFTER_ESC" ] && cp "$FAKE_AFTER_ESC" "` + screenFile + `"
		[ -n "$FAKE_ESC_MARK" ] && : > "$FAKE_ESC_MARK"
		exit 0 ;;
	esac
	case "$*" in "send-keys -t %1 i")
		[ -n "$FAKE_FAIL_I" ] && { echo "fake: i refused" >&2; exit 1; }
		[ -n "$FAKE_AFTER_I" ] && cp "$FAKE_AFTER_I" "` + screenFile + `"
		exit 0 ;;
	esac
	case "$*" in *" -l "*)
		[ -n "$FAKE_FAIL_SEND" ] && { : > "` + sendFailed + `"; exit 1; }
		: > "` + textSent + `"
		if [ -n "$FAKE_AFTER_TEXT" ]; then
			cp "$FAKE_AFTER_TEXT" "` + screenFile + `"
		else
			args="$*"
			printf '%s' "${args##* -- }" > "` + typedFile + `"
		fi
		[ -n "$FAKE_TEXT_MARK" ] && : > "$FAKE_TEXT_MARK" ;;
	esac
	case "$*" in *" Enter") [ -n "$FAKE_FAIL_ENTER" ] && {
		[ -n "$FAKE_ENTER_LANDS" ] && rm -f "` + typedFile + `"
		[ -n "$FAKE_AFTER_ENTER" ] && { rm -f "` + typedFile + `"; cp "$FAKE_AFTER_ENTER" "` + screenFile + `"; }
		[ -n "$FAKE_ENTER_LANDS_LATE" ] && : > "` + enterLate + `"
		[ -n "$FAKE_CLAUDE_EXITS_ON_ENTER" ] && : > "` + paneGone + `"
		: > "` + enterFailed + `"
		: > "` + sendFailed + `"; exit 1; } ;; esac
	case "$*" in *" C-u")
		[ -n "$FAKE_FAIL_RECLEAR" ] && [ -e "` + sendFailed + `" ] && exit 1
		[ -n "$FAKE_FAIL_CLEAR" ] && [ -e "` + textSent + `" ] && exit 1
		[ -n "$FAKE_FAIL_FIRST_CLEAR" ] && [ ! -e "` + textSent + `" ] && [ ! -e "` + sendFailed + `" ] && exit 1
		rm -f "` + typedFile + `"
		[ -n "$FAKE_AFTER_CLEAR" ] && [ -e "` + textSent + `" ] && cp "$FAKE_AFTER_CLEAR" "` + screenFile + `" ;;
	esac
	exit 0 ;;
kill-session)
	[ -n "$FAKE_FAIL_KILL" ] && { echo "fake: kill refused" >&2; exit 1; }
	exit 0 ;;
set-option|if-shell)
	[ -n "$FAKE_FAIL_OPTIONS" ] && { echo "fake: option refused" >&2; exit 1; }
	exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The prompt checks read vim mode from claude's config: pin it on (the
	// strictest reading, as with no config at all) rather than read the
	// real home's.
	pinRemoteExitVimMode(t, true, false)
	// The read-back after a clear waits for claude's redraw, and the sends
	// settle before the Enter and after an Escape: skip the waits.
	pinExitClearSleep(t)
	pinSettleSleeps(t, func(time.Duration) {})
	// Every failure answer writes a warning: never to the real home's log.
	t.Setenv(warnLogDirEnv, t.TempDir())
	// The kill paths write session records through this fake.
	resetRecordWriteHealth(t)
	for _, env := range []string{"FAKE_AFTER_TEXT", "FAKE_AFTER_CLEAR", "FAKE_FAIL_CAPTURE_AFTER_TEXT", "FAKE_NO_PANES", "FAKE_FAIL_ESC", "FAKE_FAIL_SEND", "FAKE_FAIL_ENTER", "FAKE_FAIL_RECLEAR", "FAKE_FAIL_CLEAR", "FAKE_AFTER_ESC", "FAKE_ESC_MARK", "FAKE_TEXT_MARK", "FAKE_FAIL_KILL", "FAKE_FAIL_FIRST_CLEAR", "FAKE_FAIL_LOOKUP", "FAKE_EMPTY_LOOKUP", "FAKE_KILL_SURVIVES", "FAKE_FAIL_OPTIONS", "FAKE_FAIL_FIRST_CAPTURE_AFTER_TEXT", "FAKE_ENTER_LANDS", "FAKE_HAS_SESSION_ERR", "FAKE_ENTER_LANDS_LATE", "FAKE_CLAUDE_EXITS_ON_ENTER", "FAKE_FAIL_CAPTURE_AFTER_ENTER", "FAKE_FAIL_ESC_LANDS", "FAKE_AFTER_I", "FAKE_FAIL_I", "FAKE_AFTER_ENTER", "FAKE_PRETYPED"} {
		t.Setenv(env, "")
	}
	return log
}

// pinRemoteExitVimMode makes remoteExitVimMode answer vim and assumed for the
// rest of the test, rather than read the real home's claude config.
func pinRemoteExitVimMode(t *testing.T, vim, assumed bool) {
	t.Helper()
	prev := remoteExitVimMode
	remoteExitVimMode = func() (bool, bool, error) { return vim, assumed, nil }
	t.Cleanup(func() { remoteExitVimMode = prev })
}

// pinSettleSleeps sets teardownKeySleep and remoteEscapeSleep to sleep for
// the rest of the test.
func pinSettleSleeps(t *testing.T, sleep func(time.Duration)) {
	t.Helper()
	prevKey, prevEsc := teardownKeySleep, remoteEscapeSleep
	teardownKeySleep, remoteEscapeSleep = sleep, sleep
	t.Cleanup(func() { teardownKeySleep, remoteEscapeSleep = prevKey, prevEsc })
}

// realSettleSleeps restores the real settle sleeps fakeEndTmux skips, for a
// test that cancels inside one: its goroutine needs the window to land in.
func realSettleSleeps(t *testing.T) {
	t.Helper()
	pinSettleSleeps(t, time.Sleep)
}

// pinExitClearSleep makes textLeftAfterClear's pauses instant for the rest
// of the test and returns the delays it was asked for, in order.
func pinExitClearSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var delays []time.Duration
	prev := exitClearSleep
	exitClearSleep = func(d time.Duration) { delays = append(delays, d) }
	t.Cleanup(func() { exitClearSleep = prev })
	return &delays
}

// tmuxCalls is the fake's log minus the pane-mapping lookups (list-panes,
// display-message), which say nothing about what reached the claude pane.
func tmuxCalls(t *testing.T, log string) []string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" || strings.HasPrefix(line, "list-panes") || strings.HasPrefix(line, "display-message") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// The remote /exit sequence, step by step: the screen is captured first; an
// Escape goes only to a dialog both the screen and the state show, followed
// by a second capture; and only a dialog-free screen gets C-u, /exit, Enter.
// Every failure keeps its own note (keepNote) and types nothing further,
// except that a C-u follows a failed Enter or a failed literal send (and, in
// TestRemoteExitCmdCancelledBeforeEnter, a cancel before the Enter) to clear
// what may be typed of /exit.
func TestRemoteExitCmdSequence(t *testing.T) {
	prompt := readFixture(t, "prompt_empty.txt")
	dialog := readFixture(t, "dialog_permit_bash.txt")
	account := readFixture(t, "dialog_account.txt")
	working := "✻ Cogitating… (3s · esc to interrupt)\n" + prompt
	normal := readFixture(t, "prompt_normal.txt")
	draft := readFixture(t, "prompt_draft.txt")
	// A NORMAL-mode box (no INSERT footer) that holds a draft.
	normalDraft := strings.Replace(draft, "-- INSERT --", "", 1)
	const draftLine = "❯\u00a0please look at the half typed draft"
	if !strings.Contains(draft, draftLine) {
		t.Fatalf("prompt_draft.txt no longer holds %q", draftLine)
	}
	survived := strings.Replace(draft, draftLine, draftLine+"\n  /exit", 1)
	twoLine := strings.Replace(draft, draftLine, draftLine+"\n  and a second line", 1)
	// menuScreen is a box holding /exit under rows drawn above its top rule
	// (claude's command menu, or old conversation), as promptMenuOK reads.
	rule := strings.Repeat("─", 40)
	menuScreen := func(above, box string) string {
		return "earlier output\n\n" + above + rule + "\n" + box + "\n" + rule + "\n\n  -- INSERT --\n"
	}
	menuOther := menuScreen("    /exit       Exit the CLI\n  ❯ /export     Export the conversation\n", "❯ /exit")
	menuCleared := menuScreen("", "❯ ")
	// An old prompt in the conversation, a blank row above the box: not a
	// menu, so the Enter goes in.
	oldPrompt := menuScreen("❯ /export the last answer\n\n", "❯ /exit")
	const (
		esc     = "send-keys -t %1 Escape"
		capture = "capture-pane -p -J -t %1 -e"
		clear   = "send-keys -t %1 C-u"
		press   = "send-keys -t %1 i"
		bspace  = "send-keys -t %1 BSpace"
		exit    = "send-keys -t %1 -l -- /exit"
		enter   = "send-keys -t %1 Enter"
	)
	cases := []struct {
		name      string
		kind      StateKind
		screen    string
		env       []string // the FAKE_* switches to turn on
		afterEsc  string   // the screen once the Escape lands ("": unchanged)
		afterText string   // the screen once the text lands ("": the box reads "❯ /exit")
		// afterClear is the screen once a C-u after the text lands ("": the
		// typed /exit goes, any afterText screen stays).
		afterClear string
		// afterEnter is the screen once a failing Enter is sent (FAKE_FAIL_ENTER).
		afterEnter string
		afterI     string // the screen once an "i" lands ("": unchanged)
		vimOff     bool   // claude's config says vim mode is off
		vimAssumed bool   // vim mode on, assumed: no config parsed
		wantCalls  []string
		wantMsg    teardownSentMsg
	}{
		// The success after an Escape is flagged dialogClosed: an abort out
		// of the exit wait then says the dialog was closed.
		{name: "dialog closed then exit", kind: StateAsking, screen: dialog, afterEsc: prompt,
			wantCalls: []string{capture, esc, capture, clear, exit, capture, enter}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit", dialogClosed: true}},
		{name: "at rest: no Escape", kind: StateIdle, screen: prompt,
			wantCalls: []string{capture, clear, exit, capture, enter}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		// The state is a poll old: the dialog it saw has already gone, so no
		// Escape (a stray one at an empty prompt is not harmless) and /exit
		// goes in on the clean screen.
		{name: "state says dialog, screen shows none: no Escape", kind: StateAsking, screen: prompt,
			wantCalls: []string{capture, clear, exit, capture, enter}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		// The screen is read again after the failure: the dialog is still
		// there, so the Escape did nothing.
		{name: "failed Escape sends nothing more", kind: StateAwaiting, screen: dialog, env: []string{"FAKE_FAIL_ESC"},
			wantCalls: []string{capture, esc, capture}, wantMsg: teardownSentMsg{note: "dialog didn't close", keepNote: true}},
		// The Escape's send-keys failed but the dialog went anyway: the
		// answer says the Escape may have been sent, still types nothing, and
		// is flagged dialogClosed. TestRemoteExitCmdEscapeErrorWarns pins its
		// warning.
		{name: "failed Escape that closed the dialog", kind: StateAwaiting, screen: dialog, afterEsc: prompt, env: []string{"FAKE_FAIL_ESC_LANDS"},
			wantCalls: []string{capture, esc, capture}, wantMsg: teardownSentMsg{note: remoteExitEscapeErrNote, keepNote: true, dialogClosed: true}},
		// The Escape closed the dialog but claude went straight back to work:
		// nothing is typed into the running turn.
		{name: "Escape reveals a running turn: no keys", kind: StateAsking, screen: dialog, afterEsc: working,
			wantCalls: []string{capture, esc, capture}, wantMsg: teardownSentMsg{note: "dialog closed, then claude is working", keepNote: true, dialogClosed: true}},
		{name: "dialog still on screen sends no keys", kind: StateAsking, screen: dialog,
			wantCalls: []string{capture, esc, capture}, wantMsg: teardownSentMsg{note: "Escape sent, but a dialog is still open", keepNote: true, dialogClosed: true}},
		// The Escape went in but the screen could not be read again: nothing
		// says the dialog closed, so the refusal says only that the Escape
		// was sent, still flagged dialogClosed.
		{name: "Escape then unreadable screen", kind: StateAsking, screen: dialog, afterEsc: "\n",
			wantCalls: []string{capture, esc, capture}, wantMsg: teardownSentMsg{note: "Escape sent, but couldn't read the screen", keepNote: true, dialogClosed: true}},
		// The state says a dialog is up, but claude resumed since the poll:
		// an Escape would interrupt the running turn, so nothing is sent.
		{name: "state says dialog, screen shows a running turn: no Escape", kind: StateAsking,
			screen:    working,
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: "claude is working", keepNote: true}},
		{name: "dialog opened since the poll is not dismissed", kind: StateIdle, screen: dialog,
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: "a dialog is still open", keepNote: true}},
		// Claude Code's account dialog: Escape there exits Claude Code and
		// Enter confirms the selected row, so nothing at all is sent, whether
		// the state says claude is at rest or on a dialog.
		{name: "account dialog at rest: no keys", kind: StateIdle, screen: account,
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: "claude is on Claude Code's account dialog", keepNote: true}},
		{name: "account dialog while asking: no Escape", kind: StateAsking, screen: account,
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: "claude is on Claude Code's account dialog", keepNote: true}},
		{name: "blank screen refuses", kind: StateAsking, screen: "",
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: "couldn't read the screen", keepNote: true}},
		// A killed literal send may have typed part of /exit: it is cleared.
		// The clear is read back (the box shows no /exit): nothing was typed.
		{name: "send failure clears", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_SEND"},
			wantCalls: []string{capture, clear, exit, clear, capture}, wantMsg: teardownSentMsg{note: "couldn't type /exit", keepNote: true}},
		// The clear lands, but the box read back still holds /exit every
		// time: left typed. (The fake cannot show a partial literal, so the
		// screen holds /exit throughout: a one-line draft the first check
		// lets through, which no C-u in this fake erases.)
		{name: "send failure whose clear leaves /exit in the box", kind: StateIdle, screen: strings.Replace(prompt, "❯", "❯ /exit", 1), env: []string{"FAKE_FAIL_SEND"},
			wantCalls: []string{capture, clear, exit, clear, capture, capture, capture}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		{name: "send and clear failure may leave /exit typed", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_SEND", "FAKE_FAIL_RECLEAR"},
			wantCalls: []string{capture, clear, exit, clear}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		// A failed Enter: the box still holds /exit, so it was not
		// submitted; the clear lands and is read back clean.
		// (exitSubmittedDespiteEnterError reads the box up to three times
		// first, each read still showing /exit.)
		{name: "Enter failure clears the typed /exit", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_ENTER"},
			wantCalls: []string{capture, clear, exit, capture, enter, capture, capture, capture, clear, capture}, wantMsg: teardownSentMsg{note: "couldn't submit /exit", keepNote: true}},
		{name: "Enter and clear failure leaves /exit typed", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_ENTER", "FAKE_FAIL_RECLEAR"},
			wantCalls: []string{capture, clear, exit, capture, enter, capture, capture, capture, clear}, wantMsg: teardownSentMsg{note: "/exit typed but not submitted", keepNote: true, leftTyped: true}},
		// Every capture after the failed Enter fails: nothing shows the Enter
		// landed (an unreadable screen is not claude gone, since the pane still
		// lists), so /exit is cleared, and the read-back fails too: left typed.
		{name: "Enter failure with captures failing after it", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_ENTER", "FAKE_FAIL_CAPTURE_AFTER_ENTER"},
			wantCalls: []string{capture, clear, exit, capture, enter, capture, capture, capture, clear, capture, capture, capture}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		// The failed Enter landed, but claude redrew late: the first read
		// still shows /exit, the second an empty box. Submitted.
		{name: "Enter that failed but landed, redrawn late, is a success", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_ENTER", "FAKE_ENTER_LANDS_LATE"},
			wantCalls: []string{capture, clear, exit, capture, enter, capture, capture}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		// The failed Enter landed and claude already exited: the capture
		// fails and the pane no longer lists. Submitted.
		{name: "Enter that failed but claude left the pane is a success", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_ENTER", "FAKE_CLAUDE_EXITS_ON_ENTER"},
			wantCalls: []string{capture, clear, exit, capture, enter, capture}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		// A literal send killed part-way left "/ex" in the box (the fake shows
		// it as a one-line draft the first check lets through, which no C-u in
		// this fake erases). A search for the whole "/exit" would read the box
		// as cleared; it must read empty, so this is left typed.
		{name: "send failure leaving a partial /ex is left typed", kind: StateIdle, screen: strings.Replace(prompt, "❯", "❯ /ex", 1), env: []string{"FAKE_FAIL_SEND"},
			wantCalls: []string{capture, clear, exit, clear, capture, capture, capture}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		// The clear lands, but /exit is still in the box every time it is
		// read back.
		{name: "Enter failure whose clear leaves /exit in the box", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_ENTER"},
			afterClear: readFixture(t, "prompt_exit_typed.txt"),
			wantCalls:  []string{capture, clear, exit, capture, enter, capture, capture, capture, clear, capture, capture, capture}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		// The Enter's send-keys failed, but the box it had just been read
		// holding /exit now reads empty: claude took the Enter. Nothing is
		// cleared, and the send answers as a success, so the exit wait
		// decides.
		{name: "Enter that failed but landed is a success", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_ENTER", "FAKE_ENTER_LANDS"},
			wantCalls: []string{capture, clear, exit, capture, enter, capture}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		// The failed Enter's screen shows no box at all on every read (a
		// dialog drawn over it, or claude shutting down): unverified. Nothing
		// is cleared (no C-u: it could land in whatever covers the box), and
		// the send answers success flagged unverified; the exit wait decides.
		{name: "Enter failure with no box after it is unverified", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_ENTER"},
			afterEnter: "some output\nand no input box\n",
			wantCalls:  []string{capture, clear, exit, capture, enter, capture, capture, capture}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit", unverified: true}},
		// A blank screen after the failed Enter is no reading at all, not a
		// missing box: /exit is taken as unsubmitted and cleared.
		{name: "Enter failure with a blank screen after it clears", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_ENTER"},
			afterEnter: "\n\n",
			wantCalls:  []string{capture, clear, exit, capture, enter, capture, capture, capture, clear, capture, capture, capture}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		// The Escape's send-keys failed and the screen read again is blank:
		// nobody knows whether the dialog closed, so the answer says so,
		// flagged dialogClosed, and nothing more is typed.
		{name: "failed Escape with a blank screen after it", kind: StateAwaiting, screen: dialog, afterEsc: "\n", env: []string{"FAKE_FAIL_ESC_LANDS"},
			wantCalls: []string{capture, esc, capture}, wantMsg: teardownSentMsg{note: remoteExitEscapeUnknownNote, keepNote: true, dialogClosed: true}},
		// The box read before the Enter could not be captured, and the read
		// after the clear is clean: the plain refusal.
		{name: "unreadable prompt after typing, clear verified", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_FIRST_CAPTURE_AFTER_TEXT"},
			wantCalls: []string{capture, clear, exit, capture, clear, capture}, wantMsg: teardownSentMsg{note: "couldn't read the prompt", keepNote: true}},
		{name: "no claude pane", kind: StateIdle, screen: prompt, env: []string{"FAKE_NO_PANES"},
			wantCalls: nil, wantMsg: teardownSentMsg{note: "no claude pane", keepNote: true}},
		// The C-u ahead of the text fails: nothing was typed, so nothing is
		// cleared and the note says /exit never went in.
		{name: "first clear failure types nothing", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_FIRST_CLEAR"},
			wantCalls: []string{capture, clear}, wantMsg: teardownSentMsg{note: "couldn't type /exit", keepNote: true}},
		// vim NORMAL mode (vim on, no "-- INSERT --" in the footer): "/exit"
		// would run as motions, so nothing is typed at all.
		// An EMPTY box with a config-known vim mode gets one "i" first; this
		// fake never shows INSERT, so after the bounded polls it still refuses.
		{name: "vim normal mode, INSERT never shows, refuses before typing", kind: StateIdle, screen: normal,
			wantCalls: []string{capture, press, capture, capture, capture, capture}, wantMsg: teardownSentMsg{note: "prompt is in vim normal mode (pressed i, but INSERT mode never showed)", keepNote: true}},
		{name: "vim normal empty box: i, then exit", kind: StateIdle, screen: normal, afterI: prompt,
			wantCalls: []string{capture, press, capture, clear, exit, capture, enter}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		{name: "vim normal empty box: failed i refuses", kind: StateIdle, screen: normal, env: []string{"FAKE_FAIL_I"},
			wantCalls: []string{capture, press}, wantMsg: teardownSentMsg{note: "couldn't leave vim normal mode: tmux send-keys: exit status 1: fake: i refused", keepNote: true}},
		// After the i the screen is judged again: INSERT but no recognisable
		// box (a dialog drew over it) types nothing.
		{name: "vim normal empty box: i, then a dialog: refuses", kind: StateIdle, screen: normal, afterI: dialog + "\n  -- INSERT --\n",
			wantCalls: []string{capture, press, capture}, wantMsg: teardownSentMsg{note: "the prompt isn't recognised", keepNote: true}},
		// An i that was typed as text is backspaced away.
		{name: "vim normal empty box: literal i is backspaced", kind: StateIdle, screen: normal, afterI: "out\n" + strings.Repeat("─", 40) + "\n❯ i\n" + strings.Repeat("─", 40) + "\n  ? for shortcuts\n",
			wantCalls: []string{capture, press, capture, capture, capture, capture, bspace}, wantMsg: teardownSentMsg{note: "prompt is in vim normal mode (pressed i, but it was typed as text; Backspace removed it)", keepNote: true}},
		// A NORMAL box holding a draft is never typed over.
		{name: "vim normal with a draft: no i", kind: StateIdle, screen: normalDraft,
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: "prompt is in vim normal mode", keepNote: true}},
		// No input box the remote recognises: nothing to check the typed
		// text against, so nothing is typed.
		{name: "unrecognised prompt refuses before typing", kind: StateIdle, screen: "some output\nand no input box\n",
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: "the prompt isn't recognised", keepNote: true}},
		// A one-line draft: C-u clears it, the box then holds exactly /exit,
		// and the Enter goes in.
		{name: "one-line draft is cleared, then exit", kind: StateIdle, screen: draft,
			wantCalls: []string{capture, clear, exit, capture, enter}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		// A multi-line draft: C-u clears only the cursor's line, so the box
		// still holds the draft's first line above /exit. No Enter: the
		// typed line is cleared and the send refuses.
		// The clear after the refusal lands, and the box read again holds
		// only what was left of the draft: the refusal stands.
		{name: "multi-line draft surviving C-u gets no Enter", kind: StateIdle, screen: draft, afterText: survived, afterClear: draft,
			wantCalls: []string{capture, clear, exit, capture, clear, capture}, wantMsg: teardownSentMsg{note: remoteExitNotClearedNote, keepNote: true}},
		// tmux took the clear, but the box read again still shows /exit.
		{name: "refusal whose clear leaves /exit in the box", kind: StateIdle, screen: draft, afterText: survived,
			wantCalls: []string{capture, clear, exit, capture, clear, capture, capture, capture}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		{name: "multi-line draft and a failed clear leaves /exit typed", kind: StateIdle, screen: draft, afterText: survived,
			env:       []string{"FAKE_FAIL_CLEAR"},
			wantCalls: []string{capture, clear, exit, capture, clear}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		// A draft already spanning two rows is refused before anything is
		// typed: C-u would erase one of its lines for nothing.
		{name: "multi-line draft refuses before typing", kind: StateIdle, screen: twoLine,
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: remoteExitMultiLineNote, keepNote: true}},
		// The box cannot be read after /exit was typed: no Enter, the line
		// is cleared, and the read after the clear fails too. Nothing shows
		// the clear worked, so /exit counts as left typed.
		{name: "unreadable prompt after typing, and after the clear, leaves /exit typed", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_CAPTURE_AFTER_TEXT"},
			wantCalls: []string{capture, clear, exit, capture, clear, capture, capture, capture}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		// The clear after a refusal lands, but the box cannot be found on
		// the screen read after it: not verified, so left typed.
		{name: "refusal whose clear leaves no box to read", kind: StateIdle, screen: draft, afterText: survived, afterClear: "some output\nand no input box\n",
			wantCalls: []string{capture, clear, exit, capture, clear, capture, capture, capture}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		// After an Escape, a refusal whose clear fails: the answer says both
		// that the dialog was closed and that /exit may be left typed.
		// TestRemoteExitCmdEscapeThenLeftTypedWarnsOnce pins its warning log.
		{name: "Escape then left typed", kind: StateAsking, screen: dialog, afterEsc: prompt, afterText: survived, env: []string{"FAKE_FAIL_CLEAR"},
			wantCalls: []string{capture, esc, capture, clear, exit, capture, clear},
			wantMsg:   teardownSentMsg{note: "dialog closed, then /exit may be left typed in prompt", keepNote: true, leftTyped: true, dialogClosed: true}},
		// claude's command menu highlights another command: the Enter would
		// run it, so no Enter; the clear lands and the refusal stands.
		{name: "menu highlighting another command gets no Enter", kind: StateIdle, screen: prompt, afterText: menuOther, afterClear: menuCleared,
			wantCalls: []string{capture, clear, exit, capture, clear, capture}, wantMsg: teardownSentMsg{note: remoteExitMenuNote, keepNote: true}},
		// No menu, and an old prompt's "❯" above the blank row is not one.
		{name: "no menu above the box: exit", kind: StateIdle, screen: prompt, afterText: oldPrompt,
			wantCalls: []string{capture, clear, exit, capture, enter}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		{name: "unreadable prompt and a failed clear leaves /exit typed", kind: StateIdle, screen: prompt, env: []string{"FAKE_FAIL_CAPTURE_AFTER_TEXT", "FAKE_FAIL_CLEAR"},
			wantCalls: []string{capture, clear, exit, capture, clear}, wantMsg: teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}},
		// vim off: an empty box with no INSERT footer takes /exit.
		{name: "vim off at rest", kind: StateIdle, screen: prompt, vimOff: true,
			wantCalls: []string{capture, clear, exit, capture, enter}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		{name: "vim off, no INSERT footer, still exits", kind: StateIdle, screen: normal, vimOff: true,
			wantCalls: []string{capture, clear, exit, capture, enter}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		// vim mode assumed (no config parsed): the box reads as NORMAL only
		// for want of a footer, so the refusal names the config instead.
		{name: "assumed vim mode refuses as an unreadable setting", kind: StateIdle, screen: normal, vimAssumed: true,
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: remoteExitVimUnknownNote, keepNote: true}},
		// A real (sanitized) capture of claude with /exit typed (its command menu drawn
		// above the box): the box reads exactly /exit and the Enter goes in.
		{name: "real /exit typed screen", kind: StateIdle, screen: prompt, afterText: readFixture(t, "prompt_exit_typed.txt"),
			wantCalls: []string{capture, clear, exit, capture, enter}, wantMsg: teardownSentMsg{pane: "%1", sent: "/exit"}},
		// After an Escape the refusal says the dialog was closed.
		{name: "Escape then vim normal mode", kind: StateAsking, screen: dialog, afterEsc: normal,
			wantCalls: []string{capture, esc, capture, press, capture, capture, capture, capture}, wantMsg: teardownSentMsg{note: "dialog closed, then prompt is in vim normal mode (pressed i, but INSERT mode never showed)", keepNote: true, dialogClosed: true}},
		// After an Escape, a failed literal send (cleared and read back
		// clean), a failed Enter (cleared and read back clean), or a failed
		// Enter whose clear fails too (left typed) still says the dialog was
		// answered, flagged dialogClosed.
		{name: "Escape then send failure", kind: StateAsking, screen: dialog, afterEsc: prompt, env: []string{"FAKE_FAIL_SEND"},
			wantCalls: []string{capture, esc, capture, clear, exit, clear, capture},
			wantMsg:   teardownSentMsg{note: "dialog closed, then couldn't type /exit", keepNote: true, dialogClosed: true}},
		{name: "Escape then Enter failure", kind: StateAsking, screen: dialog, afterEsc: prompt, env: []string{"FAKE_FAIL_ENTER"},
			wantCalls: []string{capture, esc, capture, clear, exit, capture, enter, capture, capture, capture, clear, capture},
			wantMsg:   teardownSentMsg{note: "dialog closed, then couldn't submit /exit", keepNote: true, dialogClosed: true}},
		{name: "Escape then Enter and clear failure", kind: StateAsking, screen: dialog, afterEsc: prompt, env: []string{"FAKE_FAIL_ENTER", "FAKE_FAIL_RECLEAR"},
			wantCalls: []string{capture, esc, capture, clear, exit, capture, enter, capture, capture, capture, clear},
			wantMsg:   teardownSentMsg{note: "dialog closed, then /exit typed but not submitted", keepNote: true, leftTyped: true, dialogClosed: true}},
		// After an Escape, the left-typed answers of the other failure sites
		// say the dialog was answered too: a failed Enter whose clear lands
		// but leaves /exit in the box, a failed literal send whose clear
		// fails, and a failed literal send that left a partial "/ex" (the
		// fake shows it from the Escape on; see the row without an Escape).
		{name: "Escape then Enter failure whose clear leaves /exit in the box", kind: StateAsking, screen: dialog, afterEsc: prompt, env: []string{"FAKE_FAIL_ENTER"},
			afterClear: readFixture(t, "prompt_exit_typed.txt"),
			wantCalls:  []string{capture, esc, capture, clear, exit, capture, enter, capture, capture, capture, clear, capture, capture, capture},
			wantMsg:    teardownSentMsg{note: "dialog closed, then /exit may be left typed in prompt", keepNote: true, leftTyped: true, dialogClosed: true}},
		{name: "Escape then send and clear failure", kind: StateAsking, screen: dialog, afterEsc: prompt, env: []string{"FAKE_FAIL_SEND", "FAKE_FAIL_RECLEAR"},
			wantCalls: []string{capture, esc, capture, clear, exit, clear},
			wantMsg:   teardownSentMsg{note: "dialog closed, then /exit may be left typed in prompt", keepNote: true, leftTyped: true, dialogClosed: true}},
		{name: "Escape then send failure leaving a partial /ex", kind: StateAsking, screen: dialog, afterEsc: strings.Replace(prompt, "❯", "❯ /ex", 1), env: []string{"FAKE_FAIL_SEND"},
			wantCalls: []string{capture, esc, capture, clear, exit, clear, capture, capture, capture},
			wantMsg:   teardownSentMsg{note: "dialog closed, then /exit may be left typed in prompt", keepNote: true, leftTyped: true, dialogClosed: true}},
		// After an Escape, a failed Enter that landed (confirmed) or that
		// nothing verified (unverified) is a success flagged dialogClosed.
		{name: "Escape then Enter that failed but landed", kind: StateAsking, screen: dialog, afterEsc: prompt, env: []string{"FAKE_FAIL_ENTER", "FAKE_ENTER_LANDS"},
			wantCalls: []string{capture, esc, capture, clear, exit, capture, enter, capture},
			wantMsg:   teardownSentMsg{pane: "%1", sent: "/exit", dialogClosed: true}},
		{name: "Escape then Enter failure with no box after it", kind: StateAsking, screen: dialog, afterEsc: prompt, env: []string{"FAKE_FAIL_ENTER"},
			afterEnter: "some output\nand no input box\n",
			wantCalls:  []string{capture, esc, capture, clear, exit, capture, enter, capture, capture, capture},
			wantMsg:    teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, dialogClosed: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log := fakeEndTmux(t, c.screen)
			for _, env := range c.env {
				t.Setenv(env, "1")
			}
			if c.afterEsc != "" {
				f := filepath.Join(t.TempDir(), "after-esc.txt")
				if err := os.WriteFile(f, []byte(c.afterEsc), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_ESC", f)
			}
			if c.afterText != "" {
				f := filepath.Join(t.TempDir(), "after-text.txt")
				if err := os.WriteFile(f, []byte(c.afterText), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_TEXT", f)
			}
			if c.afterClear != "" {
				f := filepath.Join(t.TempDir(), "after-clear.txt")
				if err := os.WriteFile(f, []byte(c.afterClear), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_CLEAR", f)
			}
			if c.afterI != "" {
				f := filepath.Join(t.TempDir(), "after-i.txt")
				if err := os.WriteFile(f, []byte(c.afterI), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_I", f)
			}
			if c.afterEnter != "" {
				f := filepath.Join(t.TempDir(), "after-enter.txt")
				if err := os.WriteFile(f, []byte(c.afterEnter), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_ENTER", f)
			}
			if c.vimOff || c.vimAssumed {
				pinRemoteExitVimMode(t, !c.vimOff, c.vimAssumed)
			}
			msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", c.kind, new(atomic.Bool))()
			if got, ok := msg.(teardownSentMsg); !ok || got != c.wantMsg {
				t.Errorf("msg = %#v, want %#v", msg, c.wantMsg)
			}
			if got := tmuxCalls(t, log); !reflect.DeepEqual(got, c.wantCalls) {
				t.Errorf("tmux calls = %q, want %q", got, c.wantCalls)
			}
		})
	}
}

// A remote commit aborted (esc at the pane, a rotation) while its send is
// still settling types nothing: the send checks the commit's cancel signal
// before the Escape and before /exit, and abortTeardown sets it.
func TestRemoteExitCmdCancelled(t *testing.T) {
	prompt := readFixture(t, "prompt_empty.txt")
	dialog := readFixture(t, "dialog_permit_bash.txt")
	for _, c := range []struct {
		name   string
		kind   StateKind
		screen string
	}{
		{"before /exit", StateIdle, prompt},
		{"before the Escape", StateAsking, dialog},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := fakeEndTmux(t, c.screen)
			cancelled := new(atomic.Bool)
			cancelled.Store(true)
			msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", c.kind, cancelled)()
			if got, ok := msg.(teardownSentMsg); !ok || got.note != remoteExitCancelledNote || !got.cancelled || got.pane != "" {
				t.Errorf("msg = %#v, want the cancelled note", msg)
			}
			if got := tmuxCalls(t, log); !reflect.DeepEqual(got, []string{"capture-pane -p -J -t %1 -e"}) {
				t.Errorf("tmux calls = %q, want the capture only", got)
			}
		})
	}

	// The model side: an esc at the pane during a remote commit sets the
	// signal the in-flight send holds.
	m := endReqTestModel(teardownReady, StateIdle)
	now := time.Now()
	m.startedAt = now.Add(-time.Minute)
	m, _ = m.handleEndRequest(endRequestValue(endVerbEnd, now), now)
	sig := m.endExitCancel
	if m.teardown != teardownExiting || sig == nil || sig.Load() {
		t.Fatalf("phase=%v signal=%v, want a committed exit holding an unset signal", m.teardown, sig)
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !sig.Load() || next.(model).endExitCancel != nil {
		t.Errorf("signal set=%v held=%v after esc, want set and released", sig.Load(), next.(model).endExitCancel != nil)
	}
}

// A remote commit aborted while /exit sits typed in the key delay never gets
// its Enter: the signal is read again right before it, and the typed /exit
// is cleared.
func TestRemoteExitCmdCancelledBeforeEnter(t *testing.T) {
	log := fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	realSettleSleeps(t) // the cancel lands inside the settle
	mark := filepath.Join(t.TempDir(), "typed")
	t.Setenv("FAKE_TEXT_MARK", mark)
	cancelled := new(atomic.Bool)
	go func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if _, err := os.Stat(mark); err == nil {
				cancelled.Store(true) // inside the teardownKeyDelay before the Enter
				return
			}
		}
	}()
	msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateIdle, cancelled)()
	if got, ok := msg.(teardownSentMsg); !ok || got.note != remoteExitCancelledNote || !got.cancelled || got.pane != "" {
		t.Errorf("msg = %#v, want the cancelled note", msg)
	}
	want := []string{"capture-pane -p -J -t %1 -e", "send-keys -t %1 C-u", "send-keys -t %1 -l -- /exit", "send-keys -t %1 C-u", "capture-pane -p -J -t %1 -e"}
	if got := tmuxCalls(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("tmux calls = %q, want %q (no Enter, then a clear and a read of the box)", got, want)
	}
}

// A cancel before the Enter whose clear lands but leaves /exit in the box
// (read again after it) says /exit may be left typed, as a refusal's does.
func TestRemoteExitCmdCancelledBeforeEnterExitSurvivesClear(t *testing.T) {
	log := fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	realSettleSleeps(t) // the cancel lands inside the settle
	dir := t.TempDir()
	after := filepath.Join(dir, "after-text.txt")
	if err := os.WriteFile(after, []byte(readFixture(t, "prompt_exit_typed.txt")), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_AFTER_TEXT", after) // the screen stays so after the C-u
	mark := filepath.Join(dir, "typed")
	t.Setenv("FAKE_TEXT_MARK", mark)
	cancelled := new(atomic.Bool)
	go func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if _, err := os.Stat(mark); err == nil {
				cancelled.Store(true)
				return
			}
		}
	}()
	msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateIdle, cancelled)()
	want := teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}
	if got, ok := msg.(teardownSentMsg); !ok || got != want {
		t.Errorf("msg = %#v, want %#v", msg, want)
	}
	calls := []string{"capture-pane -p -J -t %1 -e", "send-keys -t %1 C-u", "send-keys -t %1 -l -- /exit", "send-keys -t %1 C-u",
		"capture-pane -p -J -t %1 -e", "capture-pane -p -J -t %1 -e", "capture-pane -p -J -t %1 -e"} // read back exitClearReads times
	if got := tmuxCalls(t, log); !reflect.DeepEqual(got, calls) {
		t.Errorf("tmux calls = %q, want %q", got, calls)
	}
}

// A left-typed answer after an Escape reaches the warning log exactly once:
// remoteExitCmd warns of it, and afterEscape, which warns of the other
// refusals after an Escape, stays quiet for it.
func TestRemoteExitCmdEscapeThenLeftTypedWarnsOnce(t *testing.T) {
	prompt := readFixture(t, "prompt_empty.txt")
	draft := readFixture(t, "prompt_draft.txt")
	const draftLine = "❯\u00a0please look at the half typed draft"
	survived := strings.Replace(draft, draftLine, draftLine+"\n  /exit", 1)
	fakeEndTmux(t, readFixture(t, "dialog_permit_bash.txt"))
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	dir := t.TempDir()
	afterEsc := filepath.Join(dir, "after-esc.txt")
	afterText := filepath.Join(dir, "after-text.txt")
	if err := os.WriteFile(afterEsc, []byte(prompt), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(afterText, []byte(survived), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_AFTER_ESC", afterEsc)
	t.Setenv("FAKE_AFTER_TEXT", afterText)
	t.Setenv("FAKE_FAIL_CLEAR", "1")
	msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateAsking, new(atomic.Bool))()
	want := teardownSentMsg{note: "dialog closed, then /exit may be left typed in prompt", keepNote: true, leftTyped: true, dialogClosed: true}
	if got, ok := msg.(teardownSentMsg); !ok || got != want {
		t.Errorf("msg = %#v, want %#v", msg, want)
	}
	b, err := os.ReadFile(filepath.Join(warnDir, warnLogName))
	if err != nil {
		t.Fatalf("warning log not written: %v", err)
	}
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, "left typed") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("warning log has %d left-typed lines, want 1:\n%s", n, b)
	}
}

// A cancel before the Enter whose clear then fails says /exit may be left
// typed, flagged leftTyped so the chip shows it even though the answer is
// dropped as cancelled.
func TestRemoteExitCmdCancelledBeforeEnterClearFails(t *testing.T) {
	log := fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	realSettleSleeps(t) // the cancel lands inside the settle
	t.Setenv("FAKE_FAIL_CLEAR", "1")
	mark := filepath.Join(t.TempDir(), "typed")
	t.Setenv("FAKE_TEXT_MARK", mark)
	cancelled := new(atomic.Bool)
	go func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if _, err := os.Stat(mark); err == nil {
				cancelled.Store(true)
				return
			}
		}
	}()
	msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateIdle, cancelled)()
	want := teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}
	if got, ok := msg.(teardownSentMsg); !ok || got != want {
		t.Errorf("msg = %#v, want %#v", msg, want)
	}
	calls := []string{"capture-pane -p -J -t %1 -e", "send-keys -t %1 C-u", "send-keys -t %1 -l -- /exit", "send-keys -t %1 C-u"}
	if got := tmuxCalls(t, log); !reflect.DeepEqual(got, calls) {
		t.Errorf("tmux calls = %q, want %q (no Enter, then a failed clear)", got, calls)
	}
}

// A remote commit aborted after its Escape landed (during the settle before
// the second capture) types nothing into the prompt the Escape revealed: the
// signal is read again before /exit, so no C-u, /exit or Enter follows. Its
// answer says the Escape closed a dialog, flagged dialogClosed so the chip
// shows it even though the answer is dropped as cancelled, and cancelled.
// It writes exactly one summary line: the abort's own line predates the
// Escape, so nothing else records that claude's dialog was answered.
func TestRemoteExitCmdCancelledAfterEscape(t *testing.T) {
	log := fakeEndTmux(t, readFixture(t, "dialog_permit_bash.txt"))
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	realSettleSleeps(t) // the cancel lands inside the settle
	dir := t.TempDir()
	after := filepath.Join(dir, "after-esc.txt")
	if err := os.WriteFile(after, []byte(readFixture(t, "prompt_empty.txt")), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_AFTER_ESC", after)
	mark := filepath.Join(dir, "escaped")
	t.Setenv("FAKE_ESC_MARK", mark)
	cancelled := new(atomic.Bool)
	go func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if _, err := os.Stat(mark); err == nil {
				cancelled.Store(true) // inside remoteEscapeSettle, before /exit
				return
			}
		}
	}()
	msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateAsking, cancelled)()
	want := teardownSentMsg{note: "dialog closed, then " + remoteExitCancelledNote, keepNote: true, dialogClosed: true, cancelled: true}
	if got, ok := msg.(teardownSentMsg); !ok || got != want {
		t.Errorf("msg = %#v, want %#v", msg, want)
	}
	w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
	if n := strings.Count(string(w), "remote end: exit not sent"); n != 1 || !strings.Contains(string(w), want.note) {
		t.Errorf("warning log = %q, want exactly one summary line naming %q", w, want.note)
	}
	calls := []string{"capture-pane -p -J -t %1 -e", "send-keys -t %1 Escape", "capture-pane -p -J -t %1 -e"}
	if got := tmuxCalls(t, log); !reflect.DeepEqual(got, calls) {
		t.Errorf("tmux calls = %q, want %q (nothing typed after the Escape)", got, calls)
	}
}

// remoteExitWarned: only a plain cancel that left nothing typed (or an
// answer with no note) skips the summary line.
func TestRemoteExitWarned(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  teardownSentMsg
		want bool
	}{
		{"plain cancel", teardownSentMsg{note: remoteExitCancelledNote, keepNote: true, cancelled: true}, false},
		{"cancel after Escape", teardownSentMsg{note: "dialog closed, then " + remoteExitCancelledNote, keepNote: true, dialogClosed: true, cancelled: true}, true},
		{"refusal", teardownSentMsg{note: "claude is working", keepNote: true}, true},
		{"left typed while cancelled", teardownSentMsg{note: remoteExitCancelledNote, keepNote: true, leftTyped: true, cancelled: true}, true},
		{"empty note", teardownSentMsg{}, false},
		{"success after Escape", teardownSentMsg{pane: "%1", sent: "/exit", dialogClosed: true}, false},
	} {
		if got := remoteExitWarned(tc.msg); got != tc.want {
			t.Errorf("%s: remoteExitWarned = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A screen refusal after the Escape landed, with the commit cancelled during
// the settle, is still flagged dialogClosed: the handler drops the answer
// as cancelled, and without the flag nothing would say the dialog was
// answered. The model side shows it on the chip.
func TestRemoteExitCmdRefusalAfterEscapeSurvivesCancel(t *testing.T) {
	prompt := readFixture(t, "prompt_empty.txt")
	log := fakeEndTmux(t, readFixture(t, "dialog_permit_bash.txt"))
	realSettleSleeps(t) // the cancel lands inside the settle
	dir := t.TempDir()
	after := filepath.Join(dir, "after-esc.txt")
	if err := os.WriteFile(after, []byte("✻ Cogitating… (3s · esc to interrupt)\n"+prompt), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_AFTER_ESC", after)
	mark := filepath.Join(dir, "escaped")
	t.Setenv("FAKE_ESC_MARK", mark)
	cancelled := new(atomic.Bool)
	go func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if _, err := os.Stat(mark); err == nil {
				cancelled.Store(true) // inside remoteEscapeSettle
				return
			}
		}
	}()
	msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateAsking, cancelled)()
	want := teardownSentMsg{note: "dialog closed, then claude is working", keepNote: true, dialogClosed: true}
	got, ok := msg.(teardownSentMsg)
	if !ok || got != want {
		t.Fatalf("msg = %#v, want %#v", msg, want)
	}
	calls := []string{"capture-pane -p -J -t %1 -e", "send-keys -t %1 Escape", "capture-pane -p -J -t %1 -e"}
	if c := tmuxCalls(t, log); !reflect.DeepEqual(c, calls) {
		t.Errorf("tmux calls = %q, want %q", c, calls)
	}
	// The commit was cancelled (phase idle): the dropped answer still
	// reaches the chip.
	m := teardownTestModel()
	m.teardown = teardownIdle
	next, _ := m.Update(got)
	if n := next.(model); n.teardownNote != want.note {
		t.Errorf("chip note = %q, want %q", n.teardownNote, want.note)
	}
}

// runCmdTree runs cmd and every cmd of any tea.BatchMsg it returns, in
// order, and returns the non-batch messages.
func runCmdTree(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		if msg == nil {
			return nil
		}
		return []tea.Msg{msg}
	}
	var out []tea.Msg
	for _, c := range batch {
		out = append(out, runCmdTree(c)...)
	}
	return out
}

// A force on a blocked wrap-up (teardownSent, submitted, stopped on its
// question) commits with the state it was judged on: remoteExitCmd gets
// StateAsking, so the dialog on screen gets its Escape before /exit is typed.
func TestForceOnBlockedWrapUpPassesCurrentKind(t *testing.T) {
	log := fakeEndTmux(t, readFixture(t, "dialog_permit_bash.txt"))
	after := filepath.Join(t.TempDir(), "after-esc.txt")
	if err := os.WriteFile(after, []byte(readFixture(t, "prompt_empty.txt")), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_AFTER_ESC", after)
	m := endReqTestModel(teardownSent, StateAsking)
	m.selfPane = "%0"
	m.paneDir = t.TempDir()
	m.teardownSubmitted = true
	m.teardownBlocked = true
	now := m.startedAt.Add(10 * time.Minute)
	m, cmd := m.handleEndRequest(endRequestValue(endVerbForce, now), now)
	if m.teardown != teardownExiting || cmd == nil {
		t.Fatalf("phase=%v cmd=%v, want a committed exit", m.teardown, cmd != nil)
	}
	var sent []teardownSentMsg
	for _, msg := range runCmdTree(cmd) {
		if s, ok := msg.(teardownSentMsg); ok {
			sent = append(sent, s)
		}
	}
	if want := (teardownSentMsg{pane: "%1", sent: "/exit", dialogClosed: true, gen: m.teardownGen}); len(sent) != 1 || sent[0] != want {
		t.Errorf("send answers = %#v, want one %#v", sent, want)
	}
	var calls []string
	for _, c := range tmuxCalls(t, log) {
		if !strings.HasPrefix(c, "if-shell") { // the request's consume
			calls = append(calls, c)
		}
	}
	want := []string{
		"capture-pane -p -J -t %1 -e",
		"send-keys -t %1 Escape",
		"capture-pane -p -J -t %1 -e",
		"send-keys -t %1 C-u",
		"send-keys -t %1 -l -- /exit",
		"capture-pane -p -J -t %1 -e",
		"send-keys -t %1 Enter",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("tmux calls = %q, want %q", calls, want)
	}
}

// A kill that fails after claude exited aborts the exit with its own reason,
// which a remote commit publishes as its verdict, instead of timing out as
// "claude didn't exit". A kill that succeeds returns nothing.
func TestKillSessionFailureAbortsExit(t *testing.T) {
	fakeEndTmux(t, "")
	if msg := killSessionCmd("%0")(); msg != nil {
		t.Errorf("successful kill returned %#v, want nil", msg)
	}
	t.Setenv("FAKE_FAIL_KILL", "1")
	msg := killSessionCmd("%0")()
	if kf, ok := msg.(killFailedMsg); !ok || kf.err == nil {
		t.Fatalf("msg = %#v, want killFailedMsg with the error", msg)
	}
	now := time.Now()
	reqAt := now.Add(-3 * time.Second)
	m := teardownTestModel()
	m.teardown = teardownExiting
	m.teardownAt = now.Add(-time.Second)
	m.endRemoteAt = reqAt
	next, _ := m.update(msg)
	got := next.(model)
	const reason = "couldn't close the tmux session"
	if got.teardown != teardownIdle || got.teardownNote != reason {
		t.Errorf("phase=%v note=%q, want aborted with %q", got.teardown, got.teardownNote, reason)
	}
	if want := []string{endResultValue(reqAt, endVerdictFailed, reason)}; !reflect.DeepEqual(got.endResults, want) {
		t.Errorf("results = %q, want %q", got.endResults, want)
	}
}

// A kill failure that arrives outside the exiting phase for an earlier
// commit, or for an earlier commit while exiting (stale gen), changes
// nothing. (This commit's own late failure, after its deadline abort, is
// TestKillFailedAfterDeadlineAbortRewritesRecord.)
func TestKillFailedIgnoredOutsideExitingOrStale(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownIdle
	m.teardownGen = 2
	next, _ := m.update(killFailedMsg{err: os.ErrClosed, gen: m.teardownGen - 1})
	if got := next.(model); got.teardown != teardownIdle || len(got.endResults) != 0 || got.teardownNote != "" {
		t.Errorf("outside exiting: phase=%v results=%q note=%q, want unchanged", got.teardown, got.endResults, got.teardownNote)
	}

	m = teardownTestModel()
	m.teardown = teardownReady
	m, _ = m.commitRemoteExit(time.Now(), time.Now().Add(-time.Second))
	next, _ = m.update(killFailedMsg{err: os.ErrClosed, gen: m.teardownGen - 1})
	if got := next.(model); got.teardown != teardownExiting || len(got.endResults) != 0 || got.teardownNote != "" {
		t.Errorf("stale gen: phase=%v results=%q note=%q, want the commit untouched", got.teardown, got.endResults, got.teardownNote)
	}
}

// This commit's kill failing after the teardownKillTimeout deadline already
// aborted it (phase idle, gen unchanged) says the session stands: the
// record is written back, with a retry, and the warning log says why.
func TestKillFailedAfterDeadlineAbortRewritesRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, "")
	m := teardownTestModel()
	m.selfPane = "%0"
	m.sessionID = "sess-1"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExit(time.Now())
	m.teardownKillAt = time.Now().Add(-2 * teardownKillTimeout)
	m, _ = m.abortKillFailed(time.Now(), true) // the deadline's abort
	if m.teardown != teardownIdle || m.recordRetry {
		t.Fatalf("phase=%v recordRetry=%v after the deadline abort, want idle and no retry", m.teardown, m.recordRetry)
	}
	next, cmd := m.update(killFailedMsg{err: os.ErrClosed, gen: m.teardownGen})
	got := next.(model)
	if !got.recordRetry || cmd == nil {
		t.Errorf("recordRetry=%v cmd=%v, want a record rewrite with a retry", got.recordRetry, cmd != nil)
	}
	if got.teardown != teardownIdle || len(got.endResults) != 0 {
		t.Errorf("phase=%v results=%q, want idle and no second verdict", got.teardown, got.endResults)
	}
}

// esc while the kill is in flight cannot stop it, and the chip says so
// rather than leaving the key unanswered.
func TestEscWhileKillingSaysSo(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownReady
	m, _ = m.commitTeardownExit(time.Now())
	m.teardownKillAt = time.Now()
	if chip := m.teardownChipText(time.Now()); strings.Contains(chip, teardownKillEscNote) {
		t.Fatalf("chip = %q before any esc", chip)
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	got := next.(model)
	if got.teardown != teardownExiting || !got.killing() {
		t.Errorf("phase=%v killing=%v after esc, want the kill left running", got.teardown, got.killing())
	}
	if chip := got.teardownChipText(time.Now()); chip != "⏻ "+teardownKillEscNote {
		t.Errorf("chip = %q, want the kill note", chip)
	}
	if chip := got.teardownChipText(time.Now().Add(teardownNoteTTL + time.Second)); chip != "⏻ exiting claude…" {
		t.Errorf("chip after the TTL = %q, want the plain exiting chip", chip)
	}
}

// A ready-gate probe landing after the commit (phase exiting) must not
// clear teardownProbing, which now marks the exit wait's own probe.
func TestLateReadyProbeKeepsExitProbeFlag(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownReady
	m.teardownProbing = true
	m, _ = m.commitTeardownExit(time.Now())
	if m.teardownProbing {
		t.Fatal("commit left the ready probe's teardownProbing set")
	}
	m.teardownProbing = true // the claudeGone probe in flight
	next, _ := m.update(teardownProbeMsg{checkedClean: true, gen: m.teardownGen})
	if got := next.(model); !got.teardownProbing {
		t.Error("a late ready probe cleared the exit wait's teardownProbing")
	}
}

// The kill is tagged with the commit's gen, and a current failure writes the
// session record back (it was removed ahead of the kill). lastRecordAt only
// advances once recordWrittenMsg confirms the write: a rewrite that fails
// (here the fake's display-message answers nothing usable) leaves the
// heartbeat due, so the next poll retries it, once: that poll clears
// recordRetry as it issues its write, and the normal cadence resumes.
func TestKillFailedTaggedAndRecordRewritten(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, "")
	t.Setenv("FAKE_FAIL_KILL", "1")
	m := teardownTestModel()
	m.selfPane = "%0"
	m.sessionID = "sess-1"
	before := time.Now().Add(-time.Minute)
	m.lastRecordAt = before
	m.teardown = teardownReady
	m, _ = m.commitTeardownExit(time.Now())
	next, cmd := m.update(claudeGoneMsg{gone: true, gen: m.teardownGen})
	m = next.(model)
	msg := cmd()
	kf, ok := msg.(killFailedMsg)
	if !ok || kf.gen != m.teardownGen {
		t.Fatalf("msg = %#v, want killFailedMsg tagged with gen %d", msg, m.teardownGen)
	}
	next, cmd = m.update(kf)
	got := next.(model)
	if got.teardown != teardownIdle || cmd == nil {
		t.Fatalf("phase=%v cmd=%v, want aborted with the record rewrite issued", got.teardown, cmd != nil)
	}
	if !got.lastRecordAt.Equal(before) {
		t.Errorf("lastRecordAt = %v, want %v until the write is confirmed", got.lastRecordAt, before)
	}
	if wm := cmd(); wm != nil {
		t.Fatalf("failed rewrite returned %#v, want nil", wm)
	}
	if !got.recordDue(time.Now()) {
		t.Error("recordDue = false after a failed rewrite, want the next heartbeat to retry")
	}
	// The same with a heartbeat only seconds old and nothing changed since:
	// the failed rewrite must still be retried by the next poll, not wait
	// out sessionRecordInterval.
	recent := m
	recent.lastRecordAt = time.Now().Add(-2 * time.Second)
	recent.lastRecordState = statePublishValue(recent.state)
	recent.lastRecordDefer = recent.recordDeferKey()
	next, cmd = recent.update(kf)
	r := next.(model)
	if cmd == nil {
		t.Fatal("no record rewrite issued")
	}
	if wm := cmd(); wm != nil {
		t.Fatalf("failed rewrite returned %#v, want nil", wm)
	}
	if !r.recordDue(time.Now()) {
		t.Error("recordDue = false after a failed rewrite over a fresh heartbeat, want the next poll to retry")
	}
	// The poll's own write takes over: recordDue's usual cadence resumes.
	nextTick := time.Now()
	nm, _ := r.update(tickMsg(nextTick))
	r = nm.(model)
	if r.recordRetry || !r.lastRecordAt.Equal(nextTick) {
		t.Errorf("after the retrying poll: recordRetry=%v lastRecordAt=%v, want cleared at %v", r.recordRetry, r.lastRecordAt, nextTick)
	}

	at := time.Now()
	next, _ = got.update(recordWrittenMsg{name: "s", at: at})
	got = next.(model)
	if !got.lastRecordAt.Equal(at) || got.recordRetry {
		t.Errorf("lastRecordAt = %v recordRetry=%v after the confirmed write, want %v and cleared", got.lastRecordAt, got.recordRetry, at)
	}
	// A confirmation older than the last heartbeat never moves it back.
	next, _ = got.update(recordWrittenMsg{name: "s", at: before})
	if got := next.(model); !got.lastRecordAt.Equal(at) {
		t.Errorf("lastRecordAt = %v after a stale confirmation, want %v", got.lastRecordAt, at)
	}
}

// The wrap-up arm's send is gen-tagged, so its failure is accepted: the arm
// aborts to idle saying the wrap-up could not be typed (its literal send
// failed).
func TestTeardownArmSendFailureAborts(t *testing.T) {
	fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	t.Setenv("FAKE_FAIL_SEND", "1")
	m := teardownTestModel()
	m.selfPane = "%0"
	m.paneDir = t.TempDir()
	m, cmd := m.teardownKey()
	if m.teardown != teardownSent || cmd == nil {
		t.Fatalf("phase=%v cmd=%v, want armed with a send", m.teardown, cmd != nil)
	}
	msg := cmd()
	if s, ok := msg.(teardownSentMsg); !ok || s.gen != m.teardownGen {
		t.Fatalf("msg = %#v, want tagged with gen %d", msg, m.teardownGen)
	}
	next, _ := m.Update(msg)
	if got := next.(model); got.teardown != teardownIdle || got.teardownNote != "couldn't type wrap-up" {
		t.Errorf("phase=%v note=%q, want idle and \"couldn't type wrap-up\"", got.teardown, got.teardownNote)
	}
}

// deskSendLook is the plain capture a desk send (teardownSend) takes before
// it types: the account-dialog check.
const deskSendLook = "capture-pane -p -t %1"

// deskVimLook is the escapes-kept capture that follows it when vim mode is
// on (fakeEndTmux pins it on): the vim NORMAL check (teardownVimGate).
const deskVimLook = "capture-pane -p -J -t %1 -e"

// A wrap-up send whose Enter fails clears the typed text and reads the box
// back; when that clear fails too, or the box still holds the text every
// time it is read back, the note says the text was left in the prompt.
func TestTeardownSendCmdEnterFailure(t *testing.T) {
	typed := []string{"send-keys -t %1 C-u", "send-keys -t %1 -l -- /done", "send-keys -t %1 Enter", "send-keys -t %1 C-u"}
	const capture = "capture-pane -p -J -t %1 -e"
	stuck := strings.Replace(readFixture(t, "prompt_empty.txt"), "❯", "❯ /done", 1)
	for _, c := range []struct {
		name       string
		env        []string
		afterClear string
		msg        teardownSentMsg
		calls      []string
	}{
		{"clear lands", []string{"FAKE_FAIL_ENTER"}, "", teardownSentMsg{note: "wrap-up didn't submit"}, append(typed[:4:4], capture)},
		{"clear fails", []string{"FAKE_FAIL_ENTER", "FAKE_FAIL_RECLEAR"}, "", teardownSentMsg{note: "wrap-up left typed in prompt", keepNote: true, leftTyped: true}, typed},
		{"clear lands, text stays", []string{"FAKE_FAIL_ENTER"}, stuck, teardownSentMsg{note: "wrap-up may be left typed in prompt", keepNote: true, leftTyped: true},
			append(typed[:4:4], capture, capture, capture)},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
			for _, env := range c.env {
				t.Setenv(env, "1")
			}
			if c.afterClear != "" {
				f := filepath.Join(t.TempDir(), "after-clear.txt")
				if err := os.WriteFile(f, []byte(c.afterClear), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_CLEAR", f)
			}
			if got := teardownSendCmd("%0", t.TempDir(), "/done", nil)(); got != c.msg {
				t.Errorf("msg = %#v, want %#v", got, c.msg)
			}
			// The send looks at the pane first (the account-dialog check).
			if got, want := tmuxCalls(t, log), append([]string{deskSendLook, deskVimLook}, c.calls...); !reflect.DeepEqual(got, want) {
				t.Errorf("tmux calls = %q, want %q", got, want)
			}
		})
	}
}

// A wrap-up send whose literal text fails is cleared too (a killed
// send-keys -l can leave part of it typed); a failed clear says so. One whose
// first C-u fails types nothing. Either way the wrap-up was never typed, so
// the note says that rather than "didn't submit" (the Enter's failure).
func TestTeardownSendCmdTextFailure(t *testing.T) {
	typed := []string{"send-keys -t %1 C-u", "send-keys -t %1 -l -- /done", "send-keys -t %1 C-u"}
	const capture = "capture-pane -p -J -t %1 -e"
	empty := readFixture(t, "prompt_empty.txt")
	// The fake shows text left in the box as a one-line draft no C-u in it
	// erases: part of the wrap-up ("/do"), or all of it.
	partial := strings.Replace(empty, "❯", "❯ /do", 1)
	whole := strings.Replace(empty, "❯", "❯ /done", 1)
	leftTyped := teardownSentMsg{note: "wrap-up may be left typed in prompt", keepNote: true, leftTyped: true}
	for _, c := range []struct {
		name   string
		screen string
		env    []string
		msg    teardownSentMsg
		calls  []string
	}{
		{"clear lands", empty, []string{"FAKE_FAIL_SEND"}, teardownSentMsg{note: "couldn't type wrap-up"}, append(typed[:3:3], capture)},
		{"clear fails", empty, []string{"FAKE_FAIL_SEND", "FAKE_FAIL_RECLEAR"}, teardownSentMsg{note: "wrap-up left typed in prompt", keepNote: true, leftTyped: true}, typed},
		{"first clear fails", empty, []string{"FAKE_FAIL_FIRST_CLEAR"}, teardownSentMsg{note: "couldn't type wrap-up"}, []string{"send-keys -t %1 C-u"}},
		// A partial text a search for the whole wrap-up would miss: the box
		// must read empty, so it is left typed.
		{"clear lands, partial text stays", partial, []string{"FAKE_FAIL_SEND"}, leftTyped, append(typed[:3:3], capture, capture, capture)},
		// The whole text is still found.
		{"clear lands, whole text stays", whole, []string{"FAKE_FAIL_SEND"}, leftTyped, append(typed[:3:3], capture, capture, capture)},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := fakeEndTmux(t, c.screen)
			for _, env := range c.env {
				t.Setenv(env, "1")
			}
			if got := teardownSendCmd("%0", t.TempDir(), "/done", nil)(); got != c.msg {
				t.Errorf("msg = %#v, want %#v", got, c.msg)
			}
			if got, want := tmuxCalls(t, log), append([]string{deskSendLook, deskVimLook}, c.calls...); !reflect.DeepEqual(got, want) {
				t.Errorf("tmux calls = %q, want %q", got, want)
			}
		})
	}
}

// The desk's /exit whose Enter fails but whose clear lands names /exit and
// keeps its note, rather than reading as the wrap-up's "didn't submit" or the
// handler's generic "claude didn't exit".
func TestTeardownSendCmdExitNotSubmitted(t *testing.T) {
	fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	t.Setenv("FAKE_FAIL_ENTER", "1")
	want := teardownSentMsg{note: "couldn't submit /exit", keepNote: true}
	got := teardownSendCmd("%0", t.TempDir(), "/exit", nil)()
	if got != want {
		t.Fatalf("msg = %#v, want %#v", got, want)
	}
	m := teardownTestModel()
	m.teardown = teardownExiting
	m.teardownAt = time.Now()
	next, _ := m.update(got)
	if g := next.(model); g.teardown != teardownIdle || g.teardownNote != "couldn't submit /exit" {
		t.Errorf("phase=%v note=%q, want aborted with \"couldn't submit /exit\"", g.teardown, g.teardownNote)
	}
}

// The desk's /exit that never got typed (its first C-u failed, or its literal
// send failed and the clear landed) says so and keeps its note, rather than
// reading as the wrap-up's "didn't submit" relabelled "claude didn't exit".
func TestTeardownSendCmdExitNotTyped(t *testing.T) {
	for _, c := range []struct {
		name  string
		env   string
		calls []string
	}{
		{"clear fails", "FAKE_FAIL_FIRST_CLEAR", []string{"send-keys -t %1 C-u"}},
		{"text fails, clear lands", "FAKE_FAIL_SEND",
			[]string{"send-keys -t %1 C-u", "send-keys -t %1 -l -- /exit", "send-keys -t %1 C-u", "capture-pane -p -J -t %1 -e"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
			t.Setenv(c.env, "1")
			want := teardownSentMsg{note: "couldn't type /exit", keepNote: true}
			got := teardownSendCmd("%0", t.TempDir(), "/exit", nil)()
			if got != want {
				t.Fatalf("msg = %#v, want %#v", got, want)
			}
			if calls, want := tmuxCalls(t, log), append([]string{deskSendLook, deskVimLook}, c.calls...); !reflect.DeepEqual(calls, want) {
				t.Errorf("tmux calls = %q, want %q", calls, want)
			}
			m := teardownTestModel()
			m.teardown = teardownExiting
			m.teardownAt = time.Now()
			next, _ := m.update(got)
			if g := next.(model); g.teardown != teardownIdle || g.teardownNote != "couldn't type /exit" {
				t.Errorf("phase=%v note=%q, want aborted with \"couldn't type /exit\"", g.teardown, g.teardownNote)
			}
		})
	}
}

// The desk's /exit goes through teardownSendCmd too: a stuck one is named
// as /exit, not as the wrap-up.
func TestTeardownSendCmdExitLeftTyped(t *testing.T) {
	fakeEndTmux(t, "")
	t.Setenv("FAKE_FAIL_ENTER", "1")
	t.Setenv("FAKE_FAIL_RECLEAR", "1")
	want := teardownSentMsg{note: "/exit left typed in prompt", keepNote: true, leftTyped: true}
	if got := teardownSendCmd("%0", t.TempDir(), "/exit", nil)(); got != want {
		t.Errorf("msg = %#v, want %#v", got, want)
	}
}

// A remote force commit made while the wrap-up's send was still in flight
// ignores that send's late answer: it carries the arm's gen.
func TestLateWrapUpAnswerAfterRemoteForceIgnored(t *testing.T) {
	now := time.Unix(1754700000, 0).Add(10 * time.Minute)
	m := endReqTestModel(teardownSent, StateIdle)
	m.teardownGen = 5
	m.teardownSubmitted = true
	m, _ = m.handleEndRequest(endRequestValue(endVerbForce, now), now)
	if m.teardown != teardownExiting || m.teardownGen == 5 {
		t.Fatalf("phase=%v gen=%d, want a force commit with a new gen", m.teardown, m.teardownGen)
	}
	next, _ := m.update(teardownSentMsg{note: "wrap-up didn't submit", gen: 5})
	if got := next.(model); got.teardown != teardownExiting || len(got.endResults) != 0 {
		t.Errorf("phase=%v results=%q, want the commit untouched", got.teardown, got.endResults)
	}
}

// A remote exit that succeeds (the keys land, then claude is gone) publishes
// no verdict: the session is about to disappear.
func TestRemoteExitSuccessPublishesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := teardownTestModel()
	m.teardown = teardownReady
	m, _ = m.commitRemoteExit(time.Now(), time.Now().Add(-time.Second))
	next, _ := m.update(teardownSentMsg{pane: "%7", gen: m.teardownGen})
	m = next.(model)
	if m.teardown != teardownExiting || m.teardownExitPane != "%7" || len(m.endResults) != 0 {
		t.Fatalf("phase=%v pane=%q results=%q, want exiting on %%7, no verdict", m.teardown, m.teardownExitPane, m.endResults)
	}
	next, cmd := m.update(claudeGoneMsg{gone: true, gen: m.teardownGen})
	if got := next.(model); len(got.endResults) != 0 || cmd == nil {
		t.Errorf("results=%q cmd=%v, want no verdict and the kill", got.endResults, cmd != nil)
	}
}

// A send answer from an earlier commit (cancelled and replaced while it was
// in flight) is dropped: the gen it carries is not the current commit's.
func TestTeardownSentMsgStaleGenIgnored(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownReady
	m, _ = m.commitTeardownExit(time.Now())
	stale := m.teardownGen
	m = m.abortTeardown("", time.Now())
	m.teardown = teardownReady
	m, _ = m.commitTeardownExit(time.Now())
	next, _ := m.Update(teardownSentMsg{note: "couldn't type /exit", keepNote: true, gen: stale})
	if got := next.(model); got.teardown != teardownExiting {
		t.Errorf("phase = %v, want the current commit untouched by the stale answer", got.teardown)
	}
	next, _ = m.Update(teardownSentMsg{pane: "%7", gen: stale})
	if got := next.(model); got.teardownExitPane != "" {
		t.Errorf("exit pane = %q, want a stale success ignored", got.teardownExitPane)
	}
	next, _ = m.Update(teardownSentMsg{pane: "%7", gen: m.teardownGen})
	if got := next.(model); got.teardownExitPane != "%7" {
		t.Errorf("exit pane = %q, want the current answer recorded", got.teardownExitPane)
	}
}

// A send answer that arrives after a cancel is dropped, but one saying text
// was left typed in claude's prompt still reaches the chip: the next Enter at
// the desk would submit it.
func TestLeftTypedAnswerAfterCancelShowsOnChip(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownIdle
	const note = "/exit may be left typed in prompt"
	next, _ := m.update(teardownSentMsg{note: note, keepNote: true, leftTyped: true})
	got := next.(model)
	if got.teardownNote != note || got.teardown != teardownIdle {
		t.Errorf("note=%q phase=%v, want %q on the chip and still idle", got.teardownNote, got.teardown, note)
	}
	if chip := got.teardownChipText(time.Now()); chip != "⏻ "+note {
		t.Errorf("chip = %q, want the left-typed note", chip)
	}
}

// A remote send whose Escape closed a dialog before its commit was cancelled
// is dropped, cancelled or stale, but its note still reaches the chip: the
// dialog was answered with nobody watching. A live left-typed warning stays
// ahead of it.
func TestDialogClosedAnswerAfterCancelShowsOnChip(t *testing.T) {
	const note = "dialog closed, then " + remoteExitCancelledNote
	t.Run("cancelled", func(t *testing.T) {
		m := teardownTestModel()
		m.teardown = teardownIdle
		next, _ := m.update(teardownSentMsg{note: note, keepNote: true, dialogClosed: true})
		got := next.(model)
		if got.teardown != teardownIdle {
			t.Errorf("phase = %v, want still idle", got.teardown)
		}
		if chip := got.teardownChipText(time.Now()); chip != "⏻ "+note {
			t.Errorf("chip = %q, want the dialog-closed note", chip)
		}
	})
	t.Run("stale gen", func(t *testing.T) {
		m := teardownTestModel()
		m.teardown = teardownReady
		m, _ = m.commitTeardownExit(time.Now())
		stale := m.teardownGen
		m = m.abortTeardown("", time.Now())
		m.teardown = teardownReady
		m, _ = m.commitTeardownExit(time.Now())
		next, _ := m.update(teardownSentMsg{note: note, keepNote: true, dialogClosed: true, gen: stale})
		got := next.(model)
		if got.teardown != teardownExiting {
			t.Errorf("phase = %v, want the current commit untouched", got.teardown)
		}
		if got.teardownNote != note {
			t.Errorf("note = %q, want %q", got.teardownNote, note)
		}
	})
	t.Run("keeps left-typed warning", func(t *testing.T) {
		m := teardownTestModel()
		m.teardown = teardownIdle
		const left = "/exit may be left typed in prompt"
		m = m.setLeftTypedNote(left, time.Now())
		next, _ := m.update(teardownSentMsg{note: note, keepNote: true, dialogClosed: true})
		got := next.(model)
		if want := left + "; " + note; got.teardownNote != want || !got.teardownNoteLeftTyped {
			t.Errorf("note=%q leftTyped=%v, want %q with the warning kept", got.teardownNote, got.teardownNoteLeftTyped, want)
		}
	})
}

// The commit's send is tagged with the commit's gen, so its answer is the
// one the handler accepts.
func TestCommitTagsSendWithGen(t *testing.T) {
	send := func() tea.Msg { return teardownSentMsg{pane: "%3"} }
	m := teardownTestModel()
	m.teardown = teardownReady
	m, cmd := m.commitTeardownExitWith(time.Now(), time.Time{}, nil, send)
	got, ok := cmd().(teardownSentMsg)
	if !ok || got.gen != m.teardownGen || got.gen == 0 {
		t.Errorf("answer = %#v, want tagged with gen %d", got, m.teardownGen)
	}
}

// remoteEndAllowed is the end gate the head, the server and the page share:
// only a claude at rest at its prompt. Every StateKind is listed, so a new
// one has to be decided here.
func TestRemoteEndAllowed(t *testing.T) {
	want := map[StateKind]bool{
		StateIdle:       true,
		StateThinking:   false,
		StateTool:       false,
		StateAwaiting:   false,
		StateError:      false,
		StateCompacting: false,
		StateBackground: false,
		StateAsking:     false,
		StateWaiting:    false,
		StateUnsure:     false,
		StateBlocked:    false,
	}
	// The same walk as TestRemoteForceAllowed: until statePublishValue has
	// no name for the kind, and at least through StateUnsure.
	k := StateIdle
	for ; k <= StateUnsure || statePublishValue(State{Kind: k, ToolName: "x"}) != ""; k++ {
		w, listed := want[k]
		if !listed {
			t.Errorf("StateKind %d (%q) is not listed: decide whether end may end it", k, statePublishValue(State{Kind: k}))
			continue
		}
		if got := remoteEndAllowed(k); got != w {
			t.Errorf("remoteEndAllowed(%v) = %v, want %v", k, got, w)
		}
	}
	if remoteEndAllowed(k) {
		t.Errorf("remoteEndAllowed(%d) = true for an unknown kind, want false", k)
	}
}

func TestEndResultRoundTrip(t *testing.T) {
	at := time.Unix(1754700000, 123456789)
	v := endResultValue(at, endVerdictRefused, "claude\tis\n busy")
	if v != "1754700000123456789 refused claude is busy" {
		t.Errorf("endResultValue = %q, want tabs and newlines folded", v)
	}
	gotAt, verdict, reason, ok := parseEndResult(v)
	if !ok || gotAt != "1754700000123456789" || verdict != endVerdictRefused || reason != "claude is busy" {
		t.Errorf("parseEndResult(%q) = %q %q %q %v", v, gotAt, verdict, reason, ok)
	}
	if v := endResultValue(at, endVerdictFailed, ""); v != "1754700000123456789 failed no reason given" {
		t.Errorf("empty reason = %q", v)
	}
	for _, bad := range []string{"", "123 refused", "abc refused busy", "123 maybe busy", "0 refused busy", "-5 failed busy"} {
		if _, _, _, ok := parseEndResult(bad); ok {
			t.Errorf("parseEndResult(%q) ok, want rejected", bad)
		}
	}
}

// A request the head refuses because it predates this head, but which is
// still young enough for the phone to be waiting on, is answered.
func TestHandleEndRequestPreStartInWindowAnswers(t *testing.T) {
	now := time.Unix(1754700000, 0).Add(10 * time.Minute)
	m := endReqTestModel(teardownReady, StateIdle)
	m.startedAt = now.Add(-time.Second)
	at := now.Add(-3 * time.Second)
	got, _ := m.handleEndRequest(endRequestValue(endVerbEnd, at), now)
	want := []string{endResultValue(at, endVerdictRefused, "its status pane restarted")}
	if got.teardown != teardownReady || !reflect.DeepEqual(got.endResults, want) {
		t.Errorf("phase=%v results=%q, want ready and %q", got.teardown, got.endResults, want)
	}
}

// An exit a remote request committed that then aborts is published back as
// failed, with the abort's own reason, keyed by the request's stamp. A
// keys-committed exit that aborts publishes nothing.
func TestRemoteExitAbortPublishesFailed(t *testing.T) {
	now := time.Now()
	reqAt := now.Add(-3 * time.Second)
	exiting := func(remote bool) model {
		m := teardownTestModel()
		m.teardown = teardownExiting
		m.teardownAt = now.Add(-time.Second)
		if remote {
			m.endRemoteAt = reqAt
		}
		return m
	}
	cases := []struct {
		name   string
		remote bool
		msg    tea.Msg
		want   []string
	}{
		{"screen check refused", true, teardownSentMsg{note: "a dialog is still open", keepNote: true},
			[]string{endResultValue(reqAt, endVerdictFailed, "a dialog is still open")}},
		{"send failed", true, teardownSentMsg{note: "couldn't type /exit", keepNote: true},
			[]string{endResultValue(reqAt, endVerdictFailed, "couldn't type /exit")}},
		{"Enter failed", true, teardownSentMsg{note: "/exit typed but not submitted", keepNote: true},
			[]string{endResultValue(reqAt, endVerdictFailed, "/exit typed but not submitted")}},
		{"claude didn't exit", true, tickMsg(now.Add(teardownExitTimeout)),
			[]string{endResultValue(reqAt, endVerdictFailed, "claude didn't exit")}},
		{"esc at the pane", true, tea.KeyMsg{Type: tea.KeyEsc},
			[]string{endResultValue(reqAt, endVerdictFailed, "cancelled at the status pane")}},
		{"keys-committed exit", false, teardownSentMsg{note: "a dialog is still open", keepNote: true}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			next, _ := exiting(c.remote).update(c.msg)
			got := next.(model)
			if got.teardown != teardownIdle {
				t.Fatalf("phase = %v, want aborted to idle", got.teardown)
			}
			if !reflect.DeepEqual(got.endResults, c.want) {
				t.Errorf("results = %q, want %q", got.endResults, c.want)
			}
			if !got.endRemoteAt.IsZero() {
				t.Errorf("endRemoteAt = %v, want cleared by the abort", got.endRemoteAt)
			}
		})
	}
}

// A keys commit after a remote one must not inherit the remote's stamp, nor
// its cancel signal: it gets a fresh one of its own.
func TestCommitTeardownExitClearsRemoteStamp(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownReady
	m.endRemoteAt = time.Now()
	old := new(atomic.Bool)
	m.endExitCancel = old
	got, _ := m.commitTeardownExit(time.Now())
	if !got.endRemoteAt.IsZero() || got.endExitCancel == nil || got.endExitCancel == old || got.endExitCancel.Load() {
		t.Errorf("endRemoteAt = %v cancel=%v after a keys commit, want zero and a fresh unset signal", got.endRemoteAt, got.endExitCancel)
	}
}

// The desk's commit holds a cancel signal like the remote's: an esc during
// teardownKeyDelay (abortTeardown sets it; TestRemoteExitCmdCancelled covers
// that side) stops the Enter, and the typed /exit is cleared again. A clear
// that fails says /exit may be left typed, flagged leftTyped, and warns.
func TestDeskCommitCancelledBeforeEnter(t *testing.T) {
	typed := []string{"send-keys -t %1 C-u", "send-keys -t %1 -l -- /exit", "send-keys -t %1 C-u"}
	const capture = "capture-pane -p -J -t %1 -e"
	for _, c := range []struct {
		name       string
		env        []string
		afterClear string // the screen once the clear after the text lands
		want       teardownSentMsg
		calls      []string
	}{
		// The clear lands and is read back clean.
		{"clear lands", nil, "", teardownSentMsg{note: teardownSendCancelledNote, keepNote: true}, append(typed[:3:3], capture)},
		{"clear fails", []string{"FAKE_FAIL_CLEAR"}, "", teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true}, typed},
		// tmux took the clear, but the box read back still holds /exit.
		{"clear lands, /exit stays", nil, readFixture(t, "prompt_exit_typed.txt"), teardownSentMsg{note: "/exit may be left typed in prompt", keepNote: true, leftTyped: true},
			append(typed[:3:3], capture, capture, capture)},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
			realSettleSleeps(t) // the esc lands inside the key delay
			for _, env := range c.env {
				t.Setenv(env, "1")
			}
			if c.afterClear != "" {
				f := filepath.Join(t.TempDir(), "after-clear.txt")
				if err := os.WriteFile(f, []byte(c.afterClear), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_CLEAR", f)
			}
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			mark := filepath.Join(t.TempDir(), "typed")
			t.Setenv("FAKE_TEXT_MARK", mark)
			m := teardownTestModel()
			m.teardown = teardownReady
			m.selfPane = "%0"
			m.paneDir = t.TempDir()
			m, cmd := m.commitTeardownExit(time.Now())
			sig := m.endExitCancel
			if sig == nil || cmd == nil {
				t.Fatalf("cancel=%v cmd=%v, want a signal and a send", sig, cmd != nil)
			}
			go func() {
				for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
					if _, err := os.Stat(mark); err == nil {
						sig.Store(true) // esc inside the key delay
						return
					}
				}
			}()
			msg := cmd()
			c.want.gen = m.teardownGen // the commit tags its send
			if got, ok := msg.(teardownSentMsg); !ok || got != c.want {
				t.Errorf("msg = %#v, want %#v", msg, c.want)
			}
			if got, want := tmuxCalls(t, log), append([]string{deskSendLook, deskVimLook}, c.calls...); !reflect.DeepEqual(got, want) {
				t.Errorf("tmux calls = %q, want %q (no Enter, then a clear)", got, want)
			}
			w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
			if warned := strings.Contains(string(w), "may be left typed"); warned != c.want.leftTyped {
				t.Errorf("warning log = %q, want a left-typed warning: %v", w, c.want.leftTyped)
			}
		})
	}
}

// A send whose success lands after its attempt was cancelled is dropped, but
// the keys went in: the chip and the warning log say so, since for /exit
// claude may now exit under a chip that reads idle.
func TestDroppedSuccessfulSendWarns(t *testing.T) {
	t.Setenv(warnLogDirEnv, t.TempDir())
	for _, c := range []struct {
		name  string
		phase teardownPhase
		gen   int // relative to the model's
	}{
		{"after a cancel", teardownIdle, 0},
		{"stale gen", teardownExiting, -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := teardownTestModel()
			m.teardown = c.phase
			m.teardownGen = 3
			next, _ := m.Update(teardownSentMsg{pane: "%1", sent: "/exit", gen: 3 + c.gen})
			got := next.(model)
			if want := "/exit was already sent; claude may exit"; got.teardownNote != want {
				t.Errorf("note = %q, want %q", got.teardownNote, want)
			}
			if got.teardown != c.phase {
				t.Errorf("phase = %v, want %v (the answer is still dropped)", got.teardown, c.phase)
			}
		})
	}
	b, err := os.ReadFile(filepath.Join(os.Getenv(warnLogDirEnv), warnLogName))
	if err != nil || !strings.Contains(string(b), "send landed after a cancel") {
		t.Errorf("warning log = %q (err %v), want the late send", b, err)
	}
}

// teardownSentLateNote names what a late success submitted: /exit, the
// wrap-up command, or (with nothing recorded) just keys. A late success
// over a live left-typed warning keeps the warning ahead of it.
func TestTeardownSentLateNote(t *testing.T) {
	for _, c := range []struct{ sent, want string }{
		{exitCommandText, "/exit was already sent; claude may exit"},
		{"/done ship it", "wrap-up was already sent"},
		{"", "the keys were already sent"},
	} {
		if got := teardownSentLateNote(c.sent); got != c.want {
			t.Errorf("teardownSentLateNote(%q) = %q, want %q", c.sent, got, c.want)
		}
	}

	t.Setenv(warnLogDirEnv, t.TempDir())
	const left = "/exit may be left typed in prompt"
	m := teardownTestModel()
	m.teardown = teardownIdle
	m = m.setLeftTypedNote(left, time.Now())
	next, _ := m.Update(teardownSentMsg{pane: "%1", sent: "/done ship it", gen: m.teardownGen})
	if got, want := next.(model).teardownNote, left+"; wrap-up was already sent"; got != want {
		t.Errorf("chip note = %q, want %q (the left-typed warning first)", got, want)
	}
}

// Update writes one verdict per step: when a step queued several, only the
// one for the newest request stamp reaches tmux (one option holds one
// verdict, and concurrent writes would land in no fixed order), whatever
// order they were queued in; each one dropped goes to the warning log.
func TestUpdateWritesNewestEndResult(t *testing.T) {
	now := time.Now()
	older := endResultValue(now.Add(-2*time.Second), endVerdictRefused, "not ready")
	newer := endResultValue(now.Add(-time.Second), endVerdictFailed, "session rotated")
	for _, c := range []struct {
		name   string
		queued []string
	}{
		{"newest queued last", []string{older, newer}},
		{"newest queued first", []string{newer, older}},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := fakeEndTmux(t, "")
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			m := teardownTestModel()
			m.endResults = c.queued
			next, cmd := m.Update(recordRetryMsg{}) // a step with no cmd of its own
			if got := next.(model); len(got.endResults) != 0 {
				t.Errorf("endResults = %q after Update, want flushed", got.endResults)
			}
			runEndResultWrites(cmd, false)
			want := []string{"set-option -t %1 " + endResultOption + " " + newer}
			if got := tmuxCalls(t, log); !reflect.DeepEqual(got, want) {
				t.Errorf("tmux calls = %q, want only the newest verdict %q", got, want)
			}
			w, err := os.ReadFile(filepath.Join(warnDir, warnLogName))
			lines := strings.Split(strings.TrimSpace(string(w)), "\n")
			if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "verdict "+strconvQuote(older)+" replaced by "+strconvQuote(newer)) {
				t.Errorf("warning log = %q (err %v), want one line naming the dropped verdict", w, err)
			}
		})
	}
}

// newestEndResult prefers a readable stamp over an unreadable one, the later
// on a tie, and the last queued when none is readable.
func TestNewestEndResult(t *testing.T) {
	at := time.Unix(1754700000, 0)
	a := endResultValue(at, endVerdictRefused, "a")
	b := endResultValue(at, endVerdictRefused, "b")
	for _, c := range []struct {
		name    string
		results []string
		want    int
	}{
		{"one", []string{a}, 0},
		{"tie goes to the later", []string{a, b}, 1},
		{"unreadable never preferred", []string{a, "garbage"}, 0},
		{"none readable: the last", []string{"x", "y"}, 1},
		// parseEndResult rejects a stamp that is not a positive integer, so
		// newestEndResult never sees a non-numeric one as readable: such a
		// value is passed over like any unreadable one.
		{"non-numeric stamp is unreadable", []string{a, "soon refused late"}, 0},
	} {
		if got := newestEndResult(c.results); got != c.want {
			t.Errorf("%s: newestEndResult = %d, want %d", c.name, got, c.want)
		}
	}
}

// A failed unset of the request and a failed write of a verdict both reach
// the always-on warning log: neither is retried, and the phone is left to
// its own backstop.
func TestEndRequestClearAndResultFailuresWarn(t *testing.T) {
	log := fakeEndTmux(t, "")
	t.Setenv("FAKE_FAIL_OPTIONS", "1")
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	raw := endRequestValue(endVerbEnd, time.Now())
	if msg := endRequestClearCmd("%1", raw)(); msg != nil {
		t.Errorf("clear cmd returned %#v, want nil", msg)
	}
	value := endResultValue(time.Now(), endVerdictRefused, "not ready")
	if msg := endResultCmd("%1", value)(); msg != nil {
		t.Errorf("result cmd returned %#v, want nil", msg)
	}
	calls := tmuxCalls(t, log)
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "if-shell ") || !strings.HasPrefix(calls[1], "set-option ") {
		t.Errorf("tmux calls = %q, want the conditional unset, then the verdict's set-option", calls)
	}
	b, err := os.ReadFile(filepath.Join(warnDir, warnLogName))
	if err != nil {
		t.Fatalf("warning log not written: %v", err)
	}
	for _, want := range []string{"unsetting the request failed", "publishing result " + strconvQuote(value) + " failed", "option refused"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("warning log lacks %q:\n%s", want, b)
		}
	}
}

// strconvQuote is %q, as warnLogf formats the verdict.
func strconvQuote(s string) string { return fmt.Sprintf("%q", s) }

// A remote commit records its stamp in the same step (no set-after-clear).
func TestCommitRemoteExitRecordsStamp(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownReady
	at := time.Now().Add(-2 * time.Second)
	got, _ := m.commitRemoteExit(time.Now(), at)
	if !got.endRemoteAt.Equal(at) || got.endExitCancel == nil || got.teardown != teardownExiting {
		t.Errorf("endRemoteAt=%v cancel=%v phase=%v, want %v, a signal, exiting", got.endRemoteAt, got.endExitCancel, got.teardown, at)
	}
}

// The lobby's listing carries the end result as its 22nd field, after the
// account, the session path and the priority mark; a 21-field listing (an
// older poll) leaves it empty, and a 23-field one is malformed.
func TestBuildSwSnapshotReadsEndResult(t *testing.T) {
	row := func(extra ...string) string {
		f := []string{"api", "Idle", "1754700000", "37", "sum", "prompt", "m", "c", "", "", "", "", "desc", "ready",
			"1754600000", "", "", "", "work", "/tmp/api", "1"}
		return strings.Join(append(f, extra...), "\t") + "\n"
	}
	panes := "api\t%1\tclaudemux-head\tt\n"
	s := buildSwSnapshot(row("1754700000123456789 refused claude is busy"), panes, "", "%9")
	if len(s.Sessions) != 1 || s.Sessions[0].EndResult != "1754700000123456789 refused claude is busy" ||
		s.Sessions[0].Account != "work" || s.Sessions[0].Closing != "ready" || !s.Sessions[0].Priority ||
		s.Sessions[0].Project != projectOfPath("/tmp/api") {
		t.Fatalf("22 fields: %+v", s.Sessions)
	}
	s = buildSwSnapshot(row(), panes, "", "%9")
	if len(s.Sessions) != 1 || s.Sessions[0].EndResult != "" || s.Sessions[0].Account != "work" || !s.Sessions[0].Priority {
		t.Fatalf("21 fields: %+v", s.Sessions)
	}
	if s = buildSwSnapshot(row("x", "y"), panes, "", "%9"); len(s.Sessions) != 0 {
		t.Fatalf("23 fields parsed: %+v", s.Sessions)
	}
}

// runCmds runs cmd and, when it is a batch, each cmd in it.
func runCmds(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			runCmds(c)
		}
	}
}

// runEndResultWrites runs the verdict writes Update's flush returned, and
// nothing else. Update builds tea.Batch(stepCmd, write...); tea.Batch drops
// nils and unwraps a lone cmd, so with stepCmd set the writes are the batch's
// tail, and without it a single write is the cmd itself.
func runEndResultWrites(cmd tea.Cmd, stepCmd bool) {
	if cmd == nil {
		return
	}
	msg := cmd() // runs the write itself when it is the lone cmd
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return
	}
	if stepCmd {
		batch = batch[1:]
	}
	for _, c := range batch {
		c()
	}
}

// Update writes what a step queued: the refusal of a remote request, and the
// abort of a remote-committed exit, both reach tmux as the session's
// @claudemux_end_result, once.
func TestUpdateWritesEndResults(t *testing.T) {
	log := fakeEndTmux(t, "")
	now := time.Now()
	reqAt := now.Add(-3 * time.Second)
	m := teardownTestModel()
	m.teardown = teardownExiting
	m.teardownAt = now.Add(-time.Second)
	m.endRemoteAt = reqAt
	next, cmd := m.Update(teardownSentMsg{note: "a dialog is still open", keepNote: true})
	if got := next.(model); len(got.endResults) != 0 {
		t.Errorf("endResults = %q after Update, want flushed", got.endResults)
	}
	runCmds(cmd)
	want := []string{"set-option -t %1 " + endResultOption + " " + endResultValue(reqAt, endVerdictFailed, "a dialog is still open")}
	if got := tmuxCalls(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("tmux calls = %q, want %q", got, want)
	}

	// A refusal on the poll that carries the request is queued by the step
	// (TestHandleEndRequest) and flushed by Update, not left on the model
	// for a later Update to write again. The poll's other cmds (state
	// publish and the like) are not run here.
	r := teardownTestModel()
	r.startedAt = now.Add(-time.Minute)
	next, cmd = r.Update(dataMsg{time: now, endRequest: endRequestValue(endVerbEnd, reqAt), rateLimitErr: os.ErrNotExist})
	got := next.(model)
	if got.teardownNote != "remote end refused: not ready" || len(got.endResults) != 0 || cmd == nil {
		t.Errorf("note=%q results=%q cmd=%v, want refused, flushed, cmds issued", got.teardownNote, got.endResults, cmd != nil)
	}
	// Only the writes run: the poll's own cmds would publish state and the like.
	before := len(tmuxCalls(t, log))
	runEndResultWrites(cmd, true)
	refused := "set-option -t %1 " + endResultOption + " " + endResultValue(reqAt, endVerdictRefused, "not ready")
	if calls := tmuxCalls(t, log)[before:]; !reflect.DeepEqual(calls, []string{refused}) {
		t.Errorf("tmux calls = %q, want only the refusal %q", calls, refused)
	}
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// An aborted remote commit is not committed again when the next poll reads
// the same raw value (the unset landing late): endRequestSeen holds it.
func TestAbortedRemoteCommitNotRecommitted(t *testing.T) {
	now := time.Now()
	m := endReqTestModel(teardownReady, StateIdle)
	m.startedAt = now.Add(-time.Minute)
	raw := endRequestValue(endVerbEnd, now.Add(-time.Second))
	m, _ = m.handleEndRequest(raw, now)
	if m.teardown != teardownExiting {
		t.Fatalf("phase = %v, want committed", m.teardown)
	}
	m = m.abortTeardown("a dialog is still open", now)
	m.teardown = teardownReady // the gate re-earned, as a fresh wrap-up would
	m.endResults = nil
	got, cmd := m.handleEndRequest(raw, now.Add(time.Second))
	if got.teardown != teardownReady || cmd != nil || len(got.endResults) != 0 {
		t.Errorf("phase=%v cmd=%v results=%q, want the same value ignored", got.teardown, cmd != nil, got.endResults)
	}
}

// A rotation (a poll whose transcript moved, through switchSession) that
// aborts a remote-committed exit writes the failed verdict to tmux through
// Update's flush, and cancels the in-flight send.
func TestRotationAbortOfRemoteExitWritesVerdict(t *testing.T) {
	log := fakeEndTmux(t, "")
	dir := t.TempDir()
	newp := filepath.Join(dir, "sess-2.jsonl")
	if err := os.WriteFile(newp, []byte(`{"type":"assistant","timestamp":"2026-08-13T14:50:00Z","message":{"model":"claude-new","content":[{"type":"text","text":"hi"}]}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	reqAt := now.Add(-2 * time.Second)
	m := teardownTestModel()
	m.jsonlPath = filepath.Join(dir, "sess-1.jsonl")
	m.sessionID = "sess-1"
	m.reader = newEventReader(m.jsonlPath)
	m.teardown = teardownReady
	m, _ = m.commitRemoteExit(now, reqAt)
	sig := m.endExitCancel

	next, cmd := m.Update(dataMsg{time: now, claudePollOut: claudePollOut{activeJSONL: newp}, rateLimitErr: os.ErrNotExist})
	got := next.(model)
	if got.teardown != teardownIdle || got.teardownNote != "session rotated" || !sig.Load() {
		t.Fatalf("phase=%v note=%q cancelled=%v, want a rotation abort with the send cancelled",
			got.teardown, got.teardownNote, sig.Load())
	}
	if len(got.endResults) != 0 {
		t.Errorf("results = %q after Update, want flushed", got.endResults)
	}
	// The rotation step itself returns no cmd, so Update's cmd is the write.
	before := len(tmuxCalls(t, log))
	runEndResultWrites(cmd, false)
	want := "set-option -t %1 " + endResultOption + " " + endResultValue(reqAt, endVerdictFailed, "session rotated")
	if calls := tmuxCalls(t, log)[before:]; !reflect.DeepEqual(calls, []string{want}) {
		t.Errorf("tmux calls = %q, want %q", calls, want)
	}
}

// Once claudeGoneMsg starts the kill, the exit wait stands down: a tick
// neither re-probes (each probe would start another kill) nor aborts on
// teardownExitTimeout (a false "claude didn't exit" while the kill runs).
func TestTeardownKillInFlightTickWaits(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, "")
	m := teardownTestModel()
	m.selfPane = "%0"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExit(time.Now())
	m.teardownExitPane = "%1"
	next, cmd := m.update(claudeGoneMsg{gone: true, gen: m.teardownGen})
	m = next.(model)
	if !m.killing() || cmd == nil {
		t.Fatalf("killing=%v cmd=%v, want the kill started and marked", m.killing(), cmd != nil)
	}
	// Well past the exit timeout.
	m.teardownAt = time.Now().Add(-2 * teardownExitTimeout)
	next, _ = m.update(tickMsg(time.Now()))
	got := next.(model)
	if got.teardown != teardownExiting || !got.killing() {
		t.Errorf("phase=%v killing=%v note=%q, want still exiting with the kill in flight", got.teardown, got.killing(), got.teardownNote)
	}
	if got.teardownProbing {
		t.Error("tick re-probed claude while the kill is in flight")
	}
	if len(got.endResults) != 0 {
		t.Errorf("published %q during the kill, want nothing", got.endResults)
	}
	// A second gone answer (none should be in flight) starts no second kill.
	if _, cmd := got.update(claudeGoneMsg{gone: true, gen: got.teardownGen}); cmd != nil {
		t.Error("a second claudeGoneMsg started another kill")
	}
}

// A kill that fails long after the exit timeout still aborts with its own
// reason, publishes that reason to the phone for a remote commit, and clears
// the kill flag.
func TestTeardownLongKillFailureStillAborts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, "")
	t.Setenv("FAKE_FAIL_KILL", "1")
	m := teardownTestModel()
	m.selfPane = "%0"
	m.teardown = teardownReady
	remoteAt := time.Now().Add(-time.Minute)
	m, _ = m.commitTeardownExitWith(time.Now(), remoteAt, nil, nil)
	m.teardownExitPane = "%1"
	next, cmd := m.update(claudeGoneMsg{gone: true, gen: m.teardownGen})
	m = next.(model)
	kf, ok := cmd().(killFailedMsg)
	if !ok {
		t.Fatal("kill did not report a failure")
	}
	m.teardownAt = time.Now().Add(-2 * teardownExitTimeout)
	next, _ = m.update(tickMsg(time.Now()))
	m = next.(model)
	next, _ = m.update(kf)
	got := next.(model)
	const reason = "couldn't close the tmux session"
	if got.teardown != teardownIdle || got.teardownNote != reason || got.killing() {
		t.Errorf("phase=%v note=%q killing=%v, want idle with %q and the flag cleared", got.teardown, got.teardownNote, got.killing(), reason)
	}
	want := []string{endResultValue(remoteAt, endVerdictFailed, reason)}
	if !reflect.DeepEqual(got.endResults, want) {
		t.Errorf("published %q, want %q", got.endResults, want)
	}
}

// abortTeardown clears the kill flag, and a new commit starts without it.
func TestTeardownKillingClearedByAbortAndCommit(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownExiting
	m.teardownKillAt = time.Now()
	if got := m.abortTeardown("x", time.Now()); got.killing() {
		t.Error("abortTeardown left the kill in flight")
	}
	m.teardown = teardownReady
	if got, _ := m.commitTeardownExit(time.Now()); got.killing() {
		t.Error("a new commit inherited the kill in flight")
	}
}

// The kill's session lookup failing (display-message exits 1) or answering
// nothing is a failed kill: killSessionCmd reports killFailedMsg with the
// error and never reaches kill-session, and an exiting model with the kill in
// flight aborts to idle saying the session could not be closed.
func TestKillSessionLookupFailure(t *testing.T) {
	for _, env := range []string{"FAKE_FAIL_LOOKUP", "FAKE_EMPTY_LOOKUP"} {
		t.Run(env, func(t *testing.T) {
			log := fakeEndTmux(t, "")
			t.Setenv(env, "1")
			msg := killSessionCmd("%0")()
			kf, ok := msg.(killFailedMsg)
			if !ok || kf.err == nil {
				t.Fatalf("msg = %#v, want killFailedMsg with an error", msg)
			}
			b, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), "kill-session") {
				t.Errorf("kill-session was called after a failed lookup:\n%s", b)
			}
			m := teardownTestModel()
			m.teardown = teardownExiting
			m.teardownKillAt = time.Now()
			kf.gen = m.teardownGen
			next, _ := m.update(kf)
			got := next.(model)
			if got.teardown != teardownIdle || got.teardownNote != killFailedNote || got.killing() {
				t.Errorf("phase=%v note=%q killing=%v, want idle with %q", got.teardown, got.teardownNote, got.killing(), killFailedNote)
			}
		})
	}
}

// A kill-session that exits 0 but leaves the session answering has-session
// is a failed kill; one whose session is gone afterwards returns nothing.
func TestKillSessionRecheck(t *testing.T) {
	log := fakeEndTmux(t, "")
	if msg := killSessionCmd("%0")(); msg != nil {
		t.Fatalf("kill with the session gone returned %#v, want nil", msg)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "kill-session -t 0\nhas-session -t 0") {
		t.Errorf("want kill-session then the has-session re-check, log:\n%s", b)
	}
	// A re-check tmux could not answer decides nothing: not a failure (the
	// kill-session exited 0), but warned of, and left to the kill deadline.
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	t.Setenv("FAKE_HAS_SESSION_ERR", "1")
	if msg := killSessionCmd("%0")(); msg != nil {
		t.Errorf("kill with a failed re-check returned %#v, want nil (the deadline decides)", msg)
	}
	if w, err := os.ReadFile(filepath.Join(warnDir, warnLogName)); err != nil || !strings.Contains(string(w), "leaving it to the kill deadline") {
		t.Errorf("warning log = %q (err %v), want the failed re-check", w, err)
	}
	t.Setenv("FAKE_HAS_SESSION_ERR", "")
	t.Setenv("FAKE_KILL_SURVIVES", "1")
	msg := killSessionCmd("%0")()
	if kf, ok := msg.(killFailedMsg); !ok || kf.err == nil {
		t.Errorf("msg = %#v, want killFailedMsg for a session that outlived its kill", msg)
	}
}

// killSessionStillThere tells "gone" from "could not ask" by tmux's message:
// has-session exits 1 for both.
func TestKillSessionStillThere(t *testing.T) {
	fakeEndTmux(t, "")
	if standing, err := killSessionStillThere("0"); standing || err != nil {
		t.Errorf("can't find session: standing=%v err=%v, want gone", standing, err)
	}
	t.Setenv("FAKE_HAS_SESSION_ERR", "1")
	if standing, err := killSessionStillThere("0"); standing || err == nil {
		t.Errorf("other failure: standing=%v err=%v, want an error", standing, err)
	}
	t.Setenv("FAKE_HAS_SESSION_ERR", "")
	t.Setenv("FAKE_KILL_SURVIVES", "1")
	if standing, err := killSessionStillThere("0"); !standing || err != nil {
		t.Errorf("has-session succeeds: standing=%v err=%v, want standing", standing, err)
	}
}

// hasSessionGone reads tmux's has-session failures: a missing session, no
// server, or a socket nobody answers on (missing, or refusing connections)
// are gone; anything else decides nothing. The "error connecting to" text is
// what tmux 3.x prints for a socket name with no server
// (`tmux -L cmxnotthere has-session -t x`).
func TestHasSessionGone(t *testing.T) {
	for _, c := range []struct {
		errText string
		want    bool
	}{
		{"tmux has-session: exit status 1: can't find session: $0", true},
		{"tmux has-session: exit status 1: no server running on /tmp/tmux-501/default", true},
		{"tmux has-session: exit status 1: error connecting to /private/tmp/tmux-501/x (No such file or directory)", true},
		{"tmux has-session: exit status 1: ERROR CONNECTING TO /private/tmp/tmux-501/x (NO SUCH FILE OR DIRECTORY)", true},
		// tmux reports a refused connection as "no server running" (above);
		// any other connect error says nothing about the server.
		{"tmux has-session: exit status 1: error connecting to /private/tmp/tmux-501/x (Connection refused)", false},
		{"tmux has-session: exit status 1: error connecting to /private/tmp/tmux-501/x (Permission denied)", false},
		{"tmux has-session: exit status 1: error connecting to /private/tmp/tmux-501/x (Too many open files)", false},
		{"tmux has-session: signal: killed", false},
		{"tmux has-session: context deadline exceeded", false},
		{"tmux has-session: exit status 1: lost server", false},
	} {
		if got := hasSessionGone(c.errText); got != c.want {
			t.Errorf("hasSessionGone(%q) = %v, want %v", c.errText, got, c.want)
		}
	}
}

// killExitingModel is an exit whose kill started at killAt: a remote commit
// stamped remoteAt, with a pane and a session id so a failed kill writes the
// record back.
func killExitingModel(t *testing.T, killAt, remoteAt time.Time) model {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, "")
	m := teardownTestModel()
	m.selfPane = "%0"
	m.sessionID = "sess-1"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(killAt, remoteAt, nil, nil)
	m.teardownExitPane = "%1"
	m.teardownKillAt = killAt
	return m
}

// A kill that has neither landed nor failed by teardownKillTimeout (a
// kill-session that exited 0 and left the head standing) aborts the way a
// killFailedMsg does: idle with killFailedNote and a failed verdict for the
// remote commit. The kill may still land, though, so the record is written
// back only once has-session confirms the session stands, and no retry is
// owed (a surviving head's heartbeat rewrites it anyway).
func TestTeardownKillDeadlineAborts(t *testing.T) {
	for _, survives := range []bool{false, true} {
		name := "session gone"
		if survives {
			name = "session stands"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			remoteAt := now.Add(-time.Minute)
			m := killExitingModel(t, now.Add(-teardownKillTimeout-time.Second), remoteAt)
			log := fakeEndTmux(t, "") // a fresh log, ahead of killExitingModel's on PATH
			if survives {
				t.Setenv("FAKE_KILL_SURVIVES", "1")
			}
			next, cmd := m.update(tickMsg(now))
			got := next.(model)
			if got.teardown != teardownIdle || got.teardownNote != killFailedNote || got.killing() {
				t.Fatalf("phase=%v note=%q killing=%v, want idle with %q", got.teardown, got.teardownNote, got.killing(), killFailedNote)
			}
			want := []string{endResultValue(remoteAt, endVerdictFailed, killFailedNote)}
			if !reflect.DeepEqual(got.endResults, want) {
				t.Errorf("published %q, want %q", got.endResults, want)
			}
			if got.recordRetry || cmd == nil {
				t.Fatalf("recordRetry=%v cmd=%v, want the checked rewrite issued and no retry owed", got.recordRetry, cmd != nil)
			}
			// The tick's batch also holds the poll; run the deadline's own
			// record cmd, as abortKillFailed builds it for this model.
			_, rec := m.abortKillFailed(now, true)
			if rec == nil {
				t.Fatal("abortKillFailed(deadline) issued no record cmd")
			}
			if msg := rec(); msg != nil && !survives {
				t.Errorf("record cmd answered %#v for a gone session, want nothing", msg)
			}
			b, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			calls := string(b)
			if !strings.Contains(calls, "has-session -t 0") {
				t.Fatalf("no has-session check before the rewrite, log:\n%s", calls)
			}
			// writeRecordCmd's own lookup asks for the session name.
			wrote := strings.Contains(calls, "#{session_name}")
			if wrote != survives {
				t.Errorf("record write attempted=%v, want %v; log:\n%s", wrote, survives, calls)
			}
		})
	}
}

// A session rotation while the kill is in flight does not abort the exit:
// the kill usually still lands, and an abort would publish "failed" to the
// phone and rewrite the record. Before the kill starts, a rotation still
// aborts.
func TestRotationDuringKillDoesNotAbort(t *testing.T) {
	now := time.Now()
	m := killExitingModel(t, now, now.Add(-time.Minute))
	next := filepath.Join(t.TempDir(), "11111111-2222-3333-4444-555555555555.jsonl")
	if err := os.WriteFile(next, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got := m
	got.switchSession(next, now)
	if got.teardown != teardownExiting || !got.killing() || len(got.endResults) != 0 || got.teardownNote != "" {
		t.Errorf("phase=%v killing=%v results=%q note=%q, want the kill left running", got.teardown, got.killing(), got.endResults, got.teardownNote)
	}
	m.teardownKillAt = time.Time{}
	m.switchSession(next, now)
	if m.teardown != teardownIdle || m.teardownNote != "session rotated" || len(m.endResults) != 1 {
		t.Errorf("phase=%v note=%q results=%q, want a rotation before the kill to abort", m.teardown, m.teardownNote, m.endResults)
	}
}

// A kill still inside teardownKillTimeout keeps waiting, even well past the
// exit timeout.
func TestTeardownKillWithinDeadlineWaits(t *testing.T) {
	now := time.Now()
	m := killExitingModel(t, now.Add(-teardownKillTimeout+time.Second), now.Add(-time.Minute))
	m.teardownAt = now.Add(-2 * teardownExitTimeout)
	next, _ := m.update(tickMsg(now))
	got := next.(model)
	if got.teardown != teardownExiting || !got.killing() || len(got.endResults) != 0 {
		t.Errorf("phase=%v killing=%v results=%q, want still exiting with the kill in flight", got.teardown, got.killing(), got.endResults)
	}
}

// esc while the kill is in flight is ignored: claude is gone and the kill
// cannot be called back, so nothing aborts, nothing is published, and the
// head does not quit. Before the kill starts, esc still aborts the exit.
func TestEscIgnoredDuringKill(t *testing.T) {
	now := time.Now()
	m := killExitingModel(t, now, now.Add(-time.Minute))
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	got := next.(model)
	if got.teardown != teardownExiting || !got.killing() || len(got.endResults) != 0 || cmd != nil {
		t.Errorf("phase=%v killing=%v results=%q cmd=%v, want the kill left running", got.teardown, got.killing(), got.endResults, cmd != nil)
	}
	m.teardownKillAt = time.Time{}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if got := next.(model); got.teardown != teardownIdle {
		t.Errorf("phase=%v, want esc before the kill to abort the exit", got.teardown)
	}
}

// The read-back after a clear waits for claude's redraw before its first
// read, and reads again before calling the text left: a box still showing
// /exit on the first read and clean on the second is not left typed. Only a
// box that holds it (or cannot be read) on every read is reported.
func TestTextLeftAfterClearRetries(t *testing.T) {
	clean := readFixture(t, "prompt_empty.txt")
	stuck := readFixture(t, "prompt_exit_typed.txt")
	for _, c := range []struct {
		name       string
		reads      []string // "" is a failed capture
		wantLeft   bool
		wantDelays []time.Duration
	}{
		{"clean at once", []string{clean}, false, []time.Duration{teardownKeyDelay}},
		{"redraw lags one read", []string{stuck, clean}, false, []time.Duration{teardownKeyDelay, exitClearRetryDelay}},
		{"failed read, then clean", []string{"", clean}, false, []time.Duration{teardownKeyDelay, exitClearRetryDelay}},
		{"still there every read", []string{stuck, stuck, stuck}, true,
			[]time.Duration{teardownKeyDelay, exitClearRetryDelay, exitClearRetryDelay}},
		{"no box every read", []string{"out\n", "out\n", "out\n"}, true,
			[]time.Duration{teardownKeyDelay, exitClearRetryDelay, exitClearRetryDelay}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var delays []time.Duration
			reads := 0
			capture := func() (string, error) {
				if reads >= len(c.reads) {
					t.Fatalf("read %d, want at most %d", reads+1, len(c.reads))
				}
				r := c.reads[reads]
				reads++
				if r == "" {
					return "", fmt.Errorf("capture refused")
				}
				return r, nil
			}
			why := textLeftAfterClearWith(exitCommandText, clearCheckText, capture, func(d time.Duration) { delays = append(delays, d) })
			if (why != "") != c.wantLeft {
				t.Errorf("why = %q, want left typed: %v", why, c.wantLeft)
			}
			if reads != len(c.reads) {
				t.Errorf("reads = %d, want %d", reads, len(c.reads))
			}
			if !reflect.DeepEqual(delays, c.wantDelays) {
				t.Errorf("delays = %v, want %v (the settle delay before the first read)", delays, c.wantDelays)
			}
		})
	}
}

// A clearCheck textLeftAfterClearWith does not know is never taken as
// cleared, even over a box that reads empty: every read is made, and the
// reason names the check.
func TestTextLeftAfterClearUnknownCheck(t *testing.T) {
	clean := readFixture(t, "prompt_empty.txt")
	reads := 0
	why := textLeftAfterClearWith(exitCommandText, clearCheck(99), func() (string, error) {
		reads++
		return clean, nil
	}, func(time.Duration) {})
	if why != "unknown clear check 99" || reads != exitClearReads {
		t.Errorf("why = %q after %d reads, want %q after %d", why, reads, "unknown clear check 99", exitClearReads)
	}
}

// remoteExitCmd's clear read-back goes through exitClearSleep: the delay
// before the first read is teardownKeyDelay.
func TestRemoteExitCmdClearReadBackWaits(t *testing.T) {
	fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	delays := pinExitClearSleep(t)
	t.Setenv("FAKE_FAIL_FIRST_CAPTURE_AFTER_TEXT", "1")
	msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateIdle, new(atomic.Bool))()
	if want := (teardownSentMsg{note: "couldn't read the prompt", keepNote: true}); msg != want {
		t.Errorf("msg = %#v, want %#v", msg, want)
	}
	if want := []time.Duration{teardownKeyDelay}; !reflect.DeepEqual(*delays, want) {
		t.Errorf("delays = %v, want %v", *delays, want)
	}
}

// A refusal after the Escape (not left typed) is warned of exactly once, by
// remoteExitCmd's summary line.
func TestRemoteExitCmdRefusalAfterEscapeWarnsOnce(t *testing.T) {
	fakeEndTmux(t, readFixture(t, "dialog_permit_bash.txt"))
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	after := filepath.Join(t.TempDir(), "after-esc.txt")
	if err := os.WriteFile(after, []byte(readFixture(t, "prompt_normal.txt")), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_AFTER_ESC", after)
	msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateAsking, new(atomic.Bool))()
	want := teardownSentMsg{note: "dialog closed, then prompt is in vim normal mode (pressed i, but INSERT mode never showed)", keepNote: true, dialogClosed: true}
	if msg != want {
		t.Errorf("msg = %#v, want %#v", msg, want)
	}
	w, err := os.ReadFile(filepath.Join(warnDir, warnLogName))
	lines := strings.Split(strings.TrimSpace(string(w)), "\n")
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "exit not sent (self=%0 jsonl=/tmp/s.jsonl): "+want.note) {
		t.Errorf("warning log = %q (err %v), want exactly one summary line naming the refusal", w, err)
	}
}

// The home dir error reaches the assumed-vim warning only when there is one.
func TestRemoteExitCmdAssumedVimNamesHomeErr(t *testing.T) {
	for _, c := range []struct {
		name    string
		homeErr error
		want    string
		notWant string
	}{
		{"no home", fmt.Errorf("no home"), "no claude config file parsed (home dir unresolved: no home)", ""},
		{"home resolved", nil, "no claude config file parsed, so vim mode was assumed", "home dir"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeEndTmux(t, readFixture(t, "prompt_normal.txt"))
			prev := remoteExitVimMode
			remoteExitVimMode = func() (bool, bool, error) { return true, true, c.homeErr }
			t.Cleanup(func() { remoteExitVimMode = prev })
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateIdle, new(atomic.Bool))()
			if want := (teardownSentMsg{note: remoteExitVimUnknownNote, keepNote: true}); msg != want {
				t.Errorf("msg = %#v, want %#v", msg, want)
			}
			w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
			if !strings.Contains(string(w), c.want) || (c.notWant != "" && strings.Contains(string(w), c.notWant)) {
				t.Errorf("warning log = %q, want %q and not %q", w, c.want, c.notWant)
			}
		})
	}
}

// The current arm's wrap-up answer landing after the gate opened (ready,
// same gen) is not a send after a cancel: no "already sent" note, and its
// success clears a left-typed warning (its C-u ran). One from another gen is
// still reported as late.
func TestWrapUpAnswerInReady(t *testing.T) {
	t.Setenv(warnLogDirEnv, t.TempDir())
	const left = "/exit may be left typed in prompt"
	for _, c := range []struct {
		name     string
		gen      int
		wantNote string
		wantLeft bool
	}{
		{"current gen", 3, "", false},
		{"earlier gen", 2, left + "; wrap-up was already sent", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := teardownTestModel()
			m.teardown = teardownReady
			m.teardownGen = 3
			m = m.setLeftTypedNote(left, time.Now())
			next, _ := m.Update(teardownSentMsg{pane: "%1", sent: "/done", gen: c.gen})
			got := next.(model)
			if got.teardown != teardownReady {
				t.Errorf("phase = %v, want still ready", got.teardown)
			}
			if got.teardownNote != c.wantNote || got.teardownNoteLeftTyped != c.wantLeft {
				t.Errorf("note=%q leftTyped=%v, want %q and %v", got.teardownNote, got.teardownNoteLeftTyped, c.wantNote, c.wantLeft)
			}
		})
	}
}

// awaitMsg runs cmd, and the cmds of every tea.BatchMsg it yields, each on
// its own goroutine (a tick's cmd sleeps until the next tick), and returns
// the first message of type T, or false after timeout.
func awaitMsg[T any](cmd tea.Cmd, timeout time.Duration) (T, bool) {
	ch := make(chan tea.Msg, 256)
	var run func(tea.Cmd)
	run = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			msg := c()
			if b, ok := msg.(tea.BatchMsg); ok {
				for _, cc := range b {
					run(cc)
				}
				return
			}
			select {
			case ch <- msg:
			default:
			}
		}()
	}
	run(cmd)
	deadline := time.After(timeout)
	for {
		select {
		case msg := <-ch:
			if v, ok := msg.(T); ok {
				return v, true
			}
		case <-deadline:
			var zero T
			return zero, false
		}
	}
}

// probingTickModel is a submitted wrap-up in teardownSent at gen whose
// worktree is gone, so the tick's ready-gate probe comes back clean.
func probingTickModel(t *testing.T, gen int) model {
	t.Helper()
	m := teardownTestModel()
	m.polling = true // no poll of the real transcript
	m.teardown = teardownSent
	m.teardownGen = gen
	m.teardownSubmitted = true
	m.teardownAt = time.Now()
	m.teardownWorkDir = filepath.Join(t.TempDir(), "gone")
	m.publishedClosing = closingPublishValue(m.teardown, false)
	return m
}

// The tick stamps its ready-gate probe with the current teardownGen, and a
// probe carrying it opens the gate.
func TestTickStampsReadyProbeWithGen(t *testing.T) {
	fakeEndTmux(t, "") // nothing the tick runs may reach the real tmux
	m := probingTickModel(t, 3)
	next, cmd := m.Update(tickMsg(time.Now()))
	m = next.(model)
	if !m.teardownProbing {
		t.Fatal("teardownProbing = false after the tick, want a probe in flight")
	}
	probe, ok := awaitMsg[teardownProbeMsg](cmd, 5*time.Second)
	if !ok {
		t.Fatal("no teardownProbeMsg from the tick's cmds")
	}
	if probe.gen != 3 || !probe.worktreeGone || probe.checkedClean {
		t.Fatalf("probe = %#v, want gen 3 and worktreeGone", probe)
	}
	next, _ = m.Update(probe)
	got := next.(model)
	if got.teardown != teardownReady || got.teardownProbing {
		t.Errorf("phase=%v probing=%v, want ready and no probe in flight", got.teardown, got.teardownProbing)
	}
}

// A probe the tick issued before an abort and a re-arm carries the old gen:
// it moves nothing, and the new arm's own probe stays in flight.
func TestTickProbeFromBeforeReArmIgnored(t *testing.T) {
	fakeEndTmux(t, "")
	m := probingTickModel(t, 2)
	next, cmd := m.Update(tickMsg(time.Now()))
	m = next.(model)
	probe, ok := awaitMsg[teardownProbeMsg](cmd, 5*time.Second)
	if !ok || probe.gen != 2 {
		t.Fatalf("probe = %#v ok=%v, want one stamped gen 2", probe, ok)
	}
	m = m.abortTeardown("", time.Now())
	m, _ = m.teardownKey() // re-arm: gen 3, the wrap-up's send not run
	if m.teardown != teardownSent || m.teardownGen != 3 {
		t.Fatalf("phase=%v gen=%d after the re-arm, want sent at gen 3", m.teardown, m.teardownGen)
	}
	m.teardownSubmitted = true // the gate would open on an accepted probe
	m.teardownProbing = true   // the new arm's own probe, in flight
	next, _ = m.Update(probe)
	got := next.(model)
	if got.teardown != teardownSent || !got.teardownProbing {
		t.Errorf("phase=%v probing=%v, want still sent with the new probe in flight", got.teardown, got.teardownProbing)
	}
}

// exitSubmittedDespiteEnterErrorWith settles and re-reads as
// textLeftAfterClear does. The first empty box, or a pane claude has left,
// confirms the Enter. Reads that never find a box holding anything, with at
// least one non-blank read finding no box at all, are unverified (claude may
// be mid-shutdown, or something covers the box: the exit wait decides). A
// box seen holding anything on any read, or no screen read at all (every
// capture failed or blank), is not submitted.
func TestExitSubmittedDespiteEnterErrorWith(t *testing.T) {
	empty := readFixture(t, "prompt_empty.txt")
	typed := readFixture(t, "prompt_exit_typed.txt")
	const (
		fail  = "FAIL"  // a failed capture
		blank = "\n \n" // a capture that succeeded but shows nothing
	)
	three := []time.Duration{teardownKeyDelay, exitClearRetryDelay, exitClearRetryDelay}
	for _, c := range []struct {
		name       string
		reads      []string
		gone       bool
		want       exitSubmitOutcome
		wantWhy    string
		wantDelays []time.Duration
	}{
		{"empty at once", []string{empty}, false, exitSubmitConfirmed, "the prompt box read empty", []time.Duration{teardownKeyDelay}},
		{"redraw lags one read", []string{typed, empty}, false, exitSubmitConfirmed, "the prompt box read empty", []time.Duration{teardownKeyDelay, exitClearRetryDelay}},
		{"still /exit every read", []string{typed, typed, typed}, false, exitNotSubmitted, "the prompt box still held text", three},
		// A box still on screen is read as such, even if the pane probe
		// (wrongly) said gone: gone is asked only when no box is read.
		{"still /exit, gone not asked", []string{typed, typed, typed}, true, exitNotSubmitted, "the prompt box still held text", three},
		{"capture fails, pane still there", []string{fail, fail, fail}, false, exitNotSubmitted, "the prompt couldn't be read", three},
		{"capture fails, claude gone", []string{fail}, true, exitSubmitConfirmed, "claude has left the pane", []time.Duration{teardownKeyDelay}},
		{"no box, claude gone", []string{"out\n"}, true, exitSubmitConfirmed, "claude has left the pane", []time.Duration{teardownKeyDelay}},
		{"no box every read, pane still there", []string{"out\n", "out\n", "out\n"}, false, exitSubmitUnverified,
			"no prompt box on screen, and none seen holding anything", three},
		{"capture fails, then no box", []string{fail, "out\n", "out\n"}, false, exitSubmitUnverified,
			"no prompt box on screen, and none seen holding anything", three},
		{"/exit, then no box", []string{typed, "out\n", "out\n"}, false, exitNotSubmitted, "the prompt box still held text", three},
		{"no box, then /exit", []string{"out\n", typed, typed}, false, exitNotSubmitted, "the prompt box still held text", three},
		// A blank capture is no reading at all, not a screen without a box.
		{"blank every read", []string{blank, blank, blank}, false, exitNotSubmitted, "the prompt couldn't be read", three},
		{"blank, then no box", []string{blank, "out\n", blank}, false, exitSubmitUnverified,
			"no prompt box on screen, and none seen holding anything", three},
		{"blank, claude gone", []string{blank}, true, exitSubmitConfirmed, "claude has left the pane", []time.Duration{teardownKeyDelay}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var delays []time.Duration
			reads := 0
			capture := func() (string, error) {
				if reads >= len(c.reads) {
					t.Fatalf("read %d, want at most %d", reads+1, len(c.reads))
				}
				r := c.reads[reads]
				reads++
				if r == fail {
					return "", fmt.Errorf("capture refused")
				}
				return r, nil
			}
			gone := func() bool { return c.gone }
			got, why := exitSubmittedDespiteEnterErrorWith("%1", capture, gone, func(d time.Duration) { delays = append(delays, d) })
			if got != c.want || why != c.wantWhy {
				t.Errorf("outcome = %v (%q), want %v (%q)", got, why, c.want, c.wantWhy)
			}
			if reads != len(c.reads) {
				t.Errorf("reads = %d, want %d", reads, len(c.reads))
			}
			if !reflect.DeepEqual(delays, c.wantDelays) {
				t.Errorf("delays = %v, want %v", delays, c.wantDelays)
			}
		})
	}
}

// A failed dismiss Escape writes its tmux error to the warning log, then the
// answer's summary line, whether or not the screen read again shows the
// dialog gone; a screen read again that is blank adds its own line between
// them (the Escape's effect unknown). FAKE_FAIL_ESC leaves the dialog up
// (FAKE_AFTER_ESC is not applied); FAKE_FAIL_ESC_LANDS applies it.
func TestRemoteExitCmdEscapeErrorWarns(t *testing.T) {
	dialog := readFixture(t, "dialog_permit_bash.txt")
	prompt := readFixture(t, "prompt_empty.txt")
	const summary = "remote end: exit not sent (self=%0 jsonl=/tmp/s.jsonl): "
	for _, c := range []struct {
		name, env, afterEsc, note string
		want                      []string // each warning line's text, after its stamp
	}{
		{"dialog still up", "FAKE_FAIL_ESC", "", "dialog didn't close", []string{
			"remote end: dismissing the dialog on %1 failed: tmux send-keys: exit status 1: fake: escape refused",
			summary + "dialog didn't close",
		}},
		{"dialog closed", "FAKE_FAIL_ESC_LANDS", prompt, remoteExitEscapeErrNote, []string{
			"remote end: dismissing the dialog on %1 failed: tmux send-keys: exit status 1: fake: escape timed out",
			summary + remoteExitEscapeErrNote,
		}},
		{"blank screen after it", "FAKE_FAIL_ESC_LANDS", "\n", remoteExitEscapeUnknownNote, []string{
			"remote end: dismissing the dialog on %1 failed: tmux send-keys: exit status 1: fake: escape timed out",
			"remote end: reading %1 after the failed Escape gave a blank screen",
			summary + remoteExitEscapeUnknownNote,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeEndTmux(t, dialog)
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			t.Setenv(c.env, "1")
			if c.afterEsc != "" {
				f := filepath.Join(t.TempDir(), "after-esc.txt")
				if err := os.WriteFile(f, []byte(c.afterEsc), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_ESC", f)
			}
			msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateAwaiting, new(atomic.Bool))()
			if got, ok := msg.(teardownSentMsg); !ok || got.note != c.note {
				t.Errorf("msg = %#v, want the note %q", msg, c.note)
			}
			if got := warnLogTexts(t, warnDir); !reflect.DeepEqual(got, c.want) {
				t.Errorf("warning lines = %q, want %q", got, c.want)
			}
		})
	}
}

// remoteEscapeLandedWith's three readings after a failed Escape: a screen
// with no dialog is closed, one with a dialog is still up, and a failed or
// blank capture is unknown, each of those with its own warning line. The
// settle comes first.
func TestRemoteEscapeLandedWith(t *testing.T) {
	dialog := readFixture(t, "dialog_permit_bash.txt")
	prompt := readFixture(t, "prompt_empty.txt")
	for _, c := range []struct {
		name     string
		screen   string
		err      error
		want     escapeCheck
		wantWarn string // "" for no warning
	}{
		{"dialog gone", prompt, nil, escapeDialogClosed, ""},
		{"dialog still up", dialog, nil, escapeDialogUp, ""},
		{"capture fails", "", fmt.Errorf("capture refused"), escapeUnknown, "reading %1 after the failed Escape failed: capture refused"},
		{"blank screen", "\n  \n", nil, escapeUnknown, "reading %1 after the failed Escape gave a blank screen"},
	} {
		t.Run(c.name, func(t *testing.T) {
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			var delays []time.Duration
			got := remoteEscapeLandedWith("%1", func() (string, error) {
				if len(delays) == 0 {
					t.Error("captured before the settle")
				}
				return c.screen, c.err
			}, func(d time.Duration) { delays = append(delays, d) })
			if got != c.want {
				t.Errorf("escapeCheck = %v, want %v", got, c.want)
			}
			if want := []time.Duration{remoteEscapeSettle}; !reflect.DeepEqual(delays, want) {
				t.Errorf("delays = %v, want %v", delays, want)
			}
			w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
			lines := strings.Split(strings.TrimSpace(string(w)), "\n")
			switch {
			case c.wantWarn == "" && len(w) != 0:
				t.Errorf("warning log = %q, want none", w)
			case c.wantWarn != "" && (len(lines) != 1 || !strings.Contains(lines[0], c.wantWarn)):
				t.Errorf("warning log = %q, want one line containing %q", w, c.wantWarn)
			}
		})
	}
}

// One failed send writes one summary line, plus at most one with tmux's own
// error: a failed Enter that did not land, and a failed literal send. The
// abort on that answer then writes no "exit aborted" line of its own.
func TestRemoteExitCmdFailureWarnsOnce(t *testing.T) {
	for _, c := range []struct {
		env, tmuxLine, note string
	}{
		{"FAKE_FAIL_ENTER", "submitting /exit on %1 failed (the prompt box still held text)", "couldn't submit /exit"},
		{"FAKE_FAIL_SEND", "typing /exit into %1 failed", "couldn't type /exit"},
	} {
		t.Run(c.env, func(t *testing.T) {
			fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			t.Setenv(c.env, "1")
			msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateIdle, new(atomic.Bool))()
			if want := (teardownSentMsg{note: c.note, keepNote: true}); msg != want {
				t.Fatalf("msg = %#v, want %#v", msg, want)
			}
			m := teardownTestModel()
			m.teardown = teardownExiting
			m.teardownAt = time.Now()
			m.endRemoteAt = time.Now().Add(-time.Second)
			next, _ := m.update(msg)
			if got := next.(model); got.teardown != teardownIdle || len(got.endResults) != 1 {
				t.Fatalf("phase=%v results=%q, want aborted with a verdict", got.teardown, got.endResults)
			}
			w, err := os.ReadFile(filepath.Join(warnDir, warnLogName))
			lines := strings.Split(strings.TrimSpace(string(w)), "\n")
			if err != nil || len(lines) != 2 || !strings.Contains(lines[0], c.tmuxLine) ||
				!strings.Contains(lines[1], "exit not sent (self=%0 jsonl=/tmp/s.jsonl): "+c.note) {
				t.Errorf("warning log = %q (err %v), want the tmux error, then one summary line", w, err)
			}
		})
	}
}

// The "exit aborted" warning: an abort of a remote exit that no send answer
// already warned of (the exit wait's timeout, an esc) writes one line naming
// self and jsonl; an abort on a send answer that wrote its own summary
// writes none; and a keys-committed abort writes none.
func TestExitAbortedWarning(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name   string
		remote bool
		msg    tea.Msg
		want   string // "" for no line
	}{
		{"exit wait timed out", true, tickMsg(now.Add(teardownExitTimeout)), `exit aborted reason="claude didn't exit" self=%1 jsonl=/tmp/s.jsonl`},
		{"esc at the pane", true, tea.KeyMsg{Type: tea.KeyEsc}, `exit aborted reason="cancelled at the status pane" self=%1 jsonl=/tmp/s.jsonl`},
		{"send answer already warned", true, teardownSentMsg{note: "a dialog is still open", keepNote: true}, ""},
		{"keys-committed exit", false, tickMsg(now.Add(teardownExitTimeout)), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			m := teardownTestModel()
			m.jsonlPath = "/tmp/s.jsonl"
			m.teardown = teardownExiting
			m.teardownAt = now.Add(-time.Second)
			if c.remote {
				m.endRemoteAt = now.Add(-3 * time.Second)
			}
			next, _ := m.update(c.msg)
			if got := next.(model); got.teardown != teardownIdle {
				t.Fatalf("phase = %v, want aborted", got.teardown)
			}
			w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
			lines := strings.Split(strings.TrimSpace(string(w)), "\n")
			switch {
			case c.want == "" && len(w) != 0:
				t.Errorf("warning log = %q, want none", w)
			case c.want != "" && (len(lines) != 1 || !strings.Contains(lines[0], c.want)):
				t.Errorf("warning log = %q, want one line containing %q", w, c.want)
			}
		})
	}
}

// An unverified send (its Enter failed, nothing confirmed it landed) keeps
// any left-typed warning, since nothing shows its C-u ran. When the exit wait
// then times out, the verdict and the chip both say /exit may be left typed,
// and the timeout issues the check-and-clear: the screen is read first, the
// box holds /exit, so the C-u goes in and its clean read-back takes the
// warning off the chip (the verdict stays as published).
func TestUnverifiedSendExitTimeoutClearsAndWarns(t *testing.T) {
	log := fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	t.Setenv("FAKE_PRETYPED", "/exit")
	now := time.Now()
	reqAt := now.Add(-3 * time.Second)
	m := teardownTestModel()
	m.selfPane = "%0"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now.Add(-time.Second), reqAt, new(atomic.Bool), nil)
	const earlier = "/exit may be left typed in prompt"
	m = m.setLeftTypedNote(earlier, now.Add(-time.Second))
	next, _ := m.update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, gen: m.teardownGen})
	m = next.(model)
	if !m.teardownSentUnverified || m.teardownExitPane != "%1" || !m.teardownNoteLeftTyped || m.teardownNote != earlier {
		t.Fatalf("unverified=%v pane=%q leftTyped=%v note=%q, want an unverified wait on %%1 with the warning kept",
			m.teardownSentUnverified, m.teardownExitPane, m.teardownNoteLeftTyped, m.teardownNote)
	}
	next, cmd := m.update(tickMsg(now.Add(teardownExitTimeout)))
	m = next.(model)
	if m.teardown != teardownIdle || m.teardownSentUnverified {
		t.Fatalf("phase=%v unverified=%v, want aborted and reset", m.teardown, m.teardownSentUnverified)
	}
	wantVerdict := endResultValue(reqAt, endVerdictFailed, "claude didn't exit; "+remoteExitLeftTypedNote)
	if !reflect.DeepEqual(m.endResults, []string{wantVerdict}) {
		t.Errorf("results = %q, want %q", m.endResults, wantVerdict)
	}
	if !m.teardownNoteLeftTyped || !strings.Contains(m.teardownNote, remoteExitLeftTypedNote) || !strings.Contains(m.teardownNote, "claude didn't exit") {
		t.Errorf("chip note = %q (leftTyped=%v), want the left-typed warning and the reason", m.teardownNote, m.teardownNoteLeftTyped)
	}
	out := cmd()
	batch, ok := out.(tea.BatchMsg)
	if !ok || len(batch) == 0 {
		t.Fatalf("tick cmd answered %T, want a batch holding the clear", out)
	}
	var cleared *unverifiedExitClearedMsg
	if c, ok := unverifiedExitClearIn(batch); ok {
		cleared = &c
	}
	if cleared == nil || cleared.outcome != unverifiedClearDone || cleared.why != "" || cleared.gen != m.teardownGen ||
		cleared.pane != "%1" || cleared.abortNote != m.teardownNote {
		t.Fatalf("clear answer = %#v, want a clean clear of %%1 for gen %d, carrying the abort's note", cleared, m.teardownGen)
	}
	const capture, clear = "capture-pane -p -J -t %1 -e", "send-keys -t %1 C-u"
	if calls := tmuxCalls(t, log); !reflect.DeepEqual(calls, []string{capture, clear, capture}) {
		t.Errorf("tmux calls = %q, want the screen read, the clear, then its read-back", calls)
	}
	w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
	lines := strings.Split(strings.TrimSpace(string(w)), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, "cleared the unverified /exit from claude's prompt on %1 after the exit wait; read back clean") {
		t.Errorf("warning log = %q, want it to end on the clean clear", w)
	}
	next, _ = m.update(*cleared)
	m = next.(model)
	if m.teardownNoteLeftTyped || m.teardownNote != unverifiedExitClearedNote {
		t.Errorf("chip note = %q (leftTyped=%v), want %q", m.teardownNote, m.teardownNoteLeftTyped, unverifiedExitClearedNote)
	}
	if !reflect.DeepEqual(m.endResults, []string{wantVerdict}) {
		t.Errorf("results = %q, want the verdict unchanged", m.endResults)
	}
}

// An older left-typed warning (a wrap-up's text left in the prompt) still
// live on the chip does not hide an unverified exit's own warning: when the
// exit wait times out, the chip's warning holds both as "; "-separated
// parts, the older first, and the phone's verdict is the same as with no
// older warning.
func TestUnverifiedExitTimeoutJoinsOlderLeftTypedWarning(t *testing.T) {
	fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	t.Setenv(warnLogDirEnv, t.TempDir())
	now := time.Now()
	reqAt := now.Add(-3 * time.Second)
	m := teardownTestModel()
	m.selfPane = "%0"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now.Add(-time.Second), reqAt, new(atomic.Bool), nil)
	const wrapUp = "/wrap-up may be left typed in prompt"
	m = m.setLeftTypedNote(wrapUp, now.Add(-time.Second))
	next, _ := m.update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, gen: m.teardownGen})
	m = next.(model)
	if !m.teardownSentUnverified || m.teardownNoteWarning != wrapUp {
		t.Fatalf("unverified=%v warning=%q, want an unverified wait with the wrap-up warning kept",
			m.teardownSentUnverified, m.teardownNoteWarning)
	}
	// The warning lives teardownNoteTTL, shorter than the exit wait: it is
	// refreshed just before the timeout so it is still live when the wait
	// aborts.
	timeout := now.Add(teardownExitTimeout)
	m = m.setLeftTypedNote(wrapUp, timeout.Add(-time.Second))
	next, _ = m.update(tickMsg(timeout))
	m = next.(model)
	if m.teardown != teardownIdle {
		t.Fatalf("phase = %v, want aborted", m.teardown)
	}
	wantWarn := wrapUp + "; " + remoteExitLeftTypedNote
	if !m.teardownNoteLeftTyped || m.teardownNoteWarning != wantWarn {
		t.Errorf("chip warning = %q (leftTyped=%v), want %q", m.teardownNoteWarning, m.teardownNoteLeftTyped, wantWarn)
	}
	if want := wantWarn + "; claude didn't exit"; m.teardownNote != want {
		t.Errorf("chip note = %q, want %q", m.teardownNote, want)
	}
	wantVerdict := endResultValue(reqAt, endVerdictFailed, "claude didn't exit; "+remoteExitLeftTypedNote)
	if !reflect.DeepEqual(m.endResults, []string{wantVerdict}) {
		t.Errorf("results = %q, want %q", m.endResults, wantVerdict)
	}
}

// The timeout's clear over a real (fake) tmux whose C-u fails: the box held
// /exit, so the C-u was tried; its failure is the why, tmux's error
// included, and goes to the warning log.
func TestUnverifiedExitClearLeftTyped(t *testing.T) {
	log := fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	t.Setenv("FAKE_PRETYPED", "/exit")
	t.Setenv("FAKE_FAIL_FIRST_CLEAR", "1")
	msg, ok := clearUnverifiedExitCmd("%1", 3, "the abort's note", false)().(unverifiedExitClearedMsg)
	if !ok || msg.outcome != unverifiedClearLeft || msg.gen != 3 || msg.pane != "%1" || msg.abortNote != "the abort's note" ||
		!strings.HasPrefix(msg.why, clearFailedWhy+": tmux send-keys: ") {
		t.Fatalf("msg = %#v, want left typed with the C-u's tmux error", msg)
	}
	if calls := tmuxCalls(t, log); !reflect.DeepEqual(calls, []string{"capture-pane -p -J -t %1 -e", "send-keys -t %1 C-u"}) {
		t.Errorf("tmux calls = %q, want the screen read, then the clear", calls)
	}
	if w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName)); !strings.Contains(string(w), "may be left typed") || !strings.Contains(string(w), msg.why) {
		t.Errorf("warning log = %q, want the left-typed warning with why", w)
	}
}

// clearUnverifiedExitWith reads the screen before anything is sent, and
// sends the C-u only to a box holding exactly /exit with no dialog up: no
// box, a dialog, or an unreadable screen keeps the warning (left), and a box
// holding anything else is not the head's to clear (not ours). Every
// outcome writes one warning line, recording dialogClosed.
func TestClearUnverifiedExitWith(t *testing.T) {
	prompt := readFixture(t, "prompt_empty.txt")
	typed := func(text string) string {
		lines := strings.Split(prompt, "\n")
		last := -1
		for i, l := range lines {
			if strings.Contains(l, "❯") {
				last = i
			}
		}
		if last < 0 {
			t.Fatal("prompt_empty.txt has no ❯ row")
		}
		lines[last] = "❯ " + text
		return strings.Join(lines, "\n")
	}
	exitBox := typed("/exit")
	draft := readFixture(t, "prompt_draft.txt")
	const draftLine = "❯ please look at the half typed draft"
	twoRows := strings.Replace(draft, draftLine, draftLine+"\n  /exit", 1)
	dialog := readFixture(t, "dialog_permit_bash.txt")
	for _, c := range []struct {
		name       string
		screen     string
		captureErr error
		clearErr   error
		readBack   string
		want       unverifiedClear
		wantWhy    string // a prefix
		wantClear  bool
		wantWarn   string
	}{
		{name: "capture fails", captureErr: fmt.Errorf("capture refused"), want: unverifiedClearLeft,
			wantWhy: "couldn't read the prompt: capture refused", wantWarn: "may be left typed"},
		{name: "blank screen", screen: "\n \n", want: unverifiedClearLeft, wantWhy: unverifiedExitNoBoxWhy, wantWarn: "may be left typed"},
		{name: "no box", screen: "some output\nand no input box\n", want: unverifiedClearLeft, wantWhy: unverifiedExitNoBoxWhy, wantWarn: "may be left typed"},
		{name: "box spanning rows", screen: twoRows, want: unverifiedClearLeft, wantWhy: "the prompt box spans several rows; not cleared", wantWarn: "may be left typed"},
		{name: "dialog up", screen: dialog, want: unverifiedClearLeft, wantWhy: "a dialog is up; not cleared", wantWarn: "may be left typed"},
		{name: "empty box", screen: prompt, want: unverifiedClearNotOurs, wantWhy: "the prompt is empty", wantWarn: "not ours to clear, left alone"},
		{name: "/exit plus more typed", screen: typed("/exit now please"), want: unverifiedClearLeft,
			wantWhy: "the prompt holds /exit plus other text; not cleared", wantWarn: "may be left typed"},
		{name: "a draft typed meanwhile", screen: draft, want: unverifiedClearNotOurs, wantWhy: "the prompt holds other text", wantWarn: "not ours to clear, left alone"},
		{name: "/exit, C-u fails", screen: exitBox, clearErr: fmt.Errorf("tmux send-keys: timed out"), want: unverifiedClearLeft,
			wantWhy: clearFailedWhy + ": tmux send-keys: timed out", wantClear: true, wantWarn: "may be left typed"},
		{name: "/exit, read back still holding it", screen: exitBox, readBack: "/exit still in the prompt after the clear", want: unverifiedClearLeft,
			wantWhy: "/exit still in the prompt after the clear", wantClear: true, wantWarn: "may be left typed"},
		{name: "/exit, cleared", screen: exitBox, want: unverifiedClearDone, wantClear: true, wantWarn: "read back clean"},
	} {
		t.Run(c.name, func(t *testing.T) {
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			var events []string
			got, why := clearUnverifiedExitWith("%1", true, func() (string, error) {
				events = append(events, "capture")
				return c.screen, c.captureErr
			}, func() error {
				events = append(events, "clear")
				return c.clearErr
			}, func() string {
				events = append(events, "readBack")
				return c.readBack
			})
			if got != c.want || !strings.HasPrefix(why, c.wantWhy) || (c.wantWhy == "" && why != "") {
				t.Errorf("outcome = %v (%q), want %v (%q)", got, why, c.want, c.wantWhy)
			}
			want := []string{"capture"}
			if c.wantClear {
				want = append(want, "clear")
				if c.clearErr == nil {
					want = append(want, "readBack")
				}
			}
			if !reflect.DeepEqual(events, want) {
				t.Errorf("events = %q, want %q", events, want)
			}
			w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
			lines := strings.Split(strings.TrimSpace(string(w)), "\n")
			if len(lines) != 1 || !strings.Contains(lines[0], c.wantWarn) || !strings.Contains(lines[0], "%1") || !strings.Contains(lines[0], " (dialogClosed=true)") {
				t.Errorf("warning log = %q, want one line containing %q and (dialogClosed=true)", w, c.wantWarn)
			}
		})
	}
	// An exit wait that followed no Escape records dialogClosed=false.
	t.Run("not escaped", func(t *testing.T) {
		warnDir := t.TempDir()
		t.Setenv(warnLogDirEnv, warnDir)
		got, why := clearUnverifiedExitWith("%1", false, func() (string, error) { return exitBox, nil },
			func() error { return nil }, func() string { return "" })
		if got != unverifiedClearDone || why != "" {
			t.Errorf("outcome = %v (%q), want %v", got, why, unverifiedClearDone)
		}
		w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
		lines := strings.Split(strings.TrimSpace(string(w)), "\n")
		if len(lines) != 1 || !strings.Contains(lines[0], "read back clean") || !strings.Contains(lines[0], " (dialogClosed=false)") {
			t.Errorf("warning log = %q, want one read-back-clean line with (dialogClosed=false)", w)
		}
	})
}

// unverifiedExitClearIn is the answer of the clear cmd (clearUnverifiedExitCmd)
// in a tick's batch, found by its message type. It scans from the end, where
// the timeout appends the clear, so the tick's own cmds (a one-second
// tea.Tick, a poll) run only when no later cmd is the clear.
func unverifiedExitClearIn(batch tea.BatchMsg) (unverifiedExitClearedMsg, bool) {
	for i := len(batch) - 1; i >= 0; i-- {
		if batch[i] == nil {
			continue
		}
		if c, ok := batch[i]().(unverifiedExitClearedMsg); ok {
			return c, true
		}
	}
	return unverifiedExitClearedMsg{}, false
}

// applyUnverifiedExitCleared changes the chip only for the current gen
// while idle; a clean (or not-ours) answer replaces the abort's own note,
// or drops only the warning from a note something has joined since; a left
// answer keeps the warning, joining a live note rather than replacing it.
// teardownNoteAt moves only when the note changes.
func TestApplyUnverifiedExitCleared(t *testing.T) {
	now := time.Now()
	abortAt := now.Add(-time.Second)
	const reason = "claude didn't exit"
	abortNote := remoteExitLeftTypedNote + "; " + reason
	// aborted is the model right after the timeout's abort, gen 4.
	aborted := func() model {
		m := teardownTestModel()
		m.teardownGen = 4
		m = m.withLeftTypedWarning(remoteExitLeftTypedNote, reason)
		m.teardownNoteAt = abortAt
		return m
	}
	const refusal = "not ready"
	for _, c := range []struct {
		name         string
		model        func() model
		msg          unverifiedExitClearedMsg
		wantNote     string
		wantLeft     bool
		wantNoteAtAt bool // teardownNoteAt moved to now
	}{
		{name: "clean, current gen", model: aborted,
			msg:      unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearDone, abortNote: abortNote},
			wantNote: unverifiedExitClearedNote, wantNoteAtAt: true},
		{name: "not ours, current gen", model: aborted,
			msg:      unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearNotOurs, why: "the prompt holds other text", abortNote: abortNote},
			wantNote: unverifiedExitNotOursNote, wantNoteAtAt: true},
		{name: "left, current gen, warning still up", model: aborted,
			msg:      unverifiedExitClearedMsg{gen: 4, why: unverifiedExitNoBoxWhy, abortNote: abortNote},
			wantNote: abortNote, wantLeft: true},
		{name: "left, current gen, warning gone, a refusal on the chip", model: func() model {
			m := aborted()
			m.teardownNoteAt = now.Add(-2 * teardownNoteTTL)
			return m.setTeardownNote(refusal, now.Add(-time.Second))
		},
			msg:      unverifiedExitClearedMsg{gen: 4, why: unverifiedExitNoBoxWhy, abortNote: abortNote},
			wantNote: remoteExitLeftTypedNote + "; " + refusal, wantLeft: true, wantNoteAtAt: true},
		{name: "clean, a refusal joined the warning since", model: func() model {
			return aborted().setTeardownNote(refusal, now.Add(-time.Second/2))
		},
			msg:      unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearDone, abortNote: abortNote},
			wantNote: refusal, wantNoteAtAt: true},
		{name: "left, a refusal joined the warning since", model: func() model {
			return aborted().setTeardownNote(refusal, now.Add(-time.Second/2))
		},
			msg:      unverifiedExitClearedMsg{gen: 4, why: unverifiedExitNoBoxWhy, abortNote: abortNote},
			wantNote: remoteExitLeftTypedNote + "; " + refusal, wantLeft: true},
		// The joined-since branch with something left after the warning
		// (rest != ""): an escaped clean answer leaves that refusal alone,
		// unprefixed, since the prefix belonged to the abort's note.
		{name: "clean, escaped, a refusal joined the warning since", model: func() model {
			return aborted().setTeardownNote(refusal, now.Add(-time.Second/2))
		},
			msg: unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearDone,
				abortNote: remoteExitLeftTypedNote + "; dialog closed, then " + reason, escaped: true},
			wantNote: refusal, wantNoteAtAt: true},
		{name: "clean, an unrelated refusal on the chip keeps its expiry", model: func() model {
			m := aborted()
			m.teardownNoteAt = now.Add(-2 * teardownNoteTTL)
			return m.setTeardownNote(refusal, now.Add(-time.Second))
		},
			msg:      unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearDone, abortNote: abortNote},
			wantNote: refusal},
		// A different left-typed warning (not this abort's) is not ours to
		// drop: the chip stays as it is.
		{name: "clean, a different left-typed warning stays", model: func() model {
			m := aborted().withLeftTypedWarning(teardownSentUnverifiedLateNote, refusal)
			m.teardownNoteAt = abortAt
			return m
		},
			msg:      unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearDone, abortNote: abortNote},
			wantNote: teardownSentUnverifiedLateNote + "; " + refusal, wantLeft: true},
		// The chip shows only this abort's warning (not the abort's note):
		// dropping it leaves nothing, so the cleared note takes its place.
		{name: "not ours, the warning alone on the chip", model: func() model {
			m := aborted().withLeftTypedWarning(remoteExitLeftTypedNote, "")
			m.teardownNoteAt = abortAt
			return m
		},
			msg:      unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearNotOurs, why: "the prompt is empty", abortNote: abortNote},
			wantNote: unverifiedExitNotOursNote, wantNoteAtAt: true},
		// After an Escape the abort's note carried "dialog closed, then ";
		// a not-ours answer replacing it keeps the prefix, once.
		{name: "not ours, escaped", model: func() model {
			m := aborted().withLeftTypedWarning(remoteExitLeftTypedNote, "dialog closed, then "+reason)
			m.teardownNoteAt = abortAt
			return m
		},
			msg: unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearNotOurs, why: "the prompt holds other text",
				abortNote: remoteExitLeftTypedNote + "; dialog closed, then " + reason, escaped: true},
			wantNote: "dialog closed, then " + unverifiedExitNotOursNote, wantNoteAtAt: true},
		// The joined-since branch with nothing left after the warning
		// (rest == ""): the escaped clean note takes its place, prefixed.
		{name: "clean, escaped, the warning alone on the chip", model: func() model {
			m := aborted().withLeftTypedWarning(remoteExitLeftTypedNote, "")
			m.teardownNoteAt = abortAt
			return m
		},
			msg: unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearDone,
				abortNote: remoteExitLeftTypedNote + "; dialog closed, then " + reason, escaped: true},
			wantNote: "dialog closed, then " + unverifiedExitClearedNote, wantNoteAtAt: true},
		{name: "stale gen", model: func() model {
			m := aborted()
			m.teardownGen = 5
			return m
		},
			msg:      unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearDone, abortNote: abortNote},
			wantNote: abortNote, wantLeft: true},
		{name: "stale gen, left", model: func() model {
			m := aborted()
			m.teardownGen = 5
			m.teardownNote = ""
			m.clearLeftTyped()
			return m
		},
			msg:      unverifiedExitClearedMsg{gen: 4, why: unverifiedExitNoBoxWhy, abortNote: abortNote},
			wantNote: ""},
		{name: "a new attempt in progress", model: func() model {
			m := aborted()
			m.teardown = teardownExiting
			return m
		},
			msg:      unverifiedExitClearedMsg{gen: 4, outcome: unverifiedClearDone, abortNote: abortNote},
			wantNote: abortNote, wantLeft: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := c.model()
			before := m.teardownNoteAt
			got := m.applyUnverifiedExitCleared(c.msg, now)
			if got.teardownNote != c.wantNote || got.teardownNoteLeftTyped != c.wantLeft {
				t.Errorf("chip note = %q (leftTyped=%v), want %q (leftTyped=%v)", got.teardownNote, got.teardownNoteLeftTyped, c.wantNote, c.wantLeft)
			}
			if c.wantNoteAtAt && !got.teardownNoteAt.Equal(now) {
				t.Errorf("teardownNoteAt = %v, want now", got.teardownNoteAt)
			}
			if !c.wantNoteAtAt && !got.teardownNoteAt.Equal(before) {
				t.Errorf("teardownNoteAt moved to %v though the note did not change", got.teardownNoteAt)
			}
		})
	}
}

// An unverified send whose claude then leaves the pane did land: a kill
// that fails after that says only that the session couldn't be closed, not
// that /exit may be left typed.
func TestUnverifiedSendThenClaudeGoneFailedKill(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, "")
	t.Setenv("FAKE_FAIL_KILL", "1")
	now := time.Now()
	reqAt := now.Add(-3 * time.Second)
	m := teardownTestModel()
	m.selfPane = "%0"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now, reqAt, new(atomic.Bool), nil)
	next, _ := m.update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, gen: m.teardownGen})
	next, cmd := next.(model).update(claudeGoneMsg{gone: true, gen: m.teardownGen})
	m = next.(model)
	if m.teardownSentUnverified {
		t.Fatal("still unverified after claude left the pane")
	}
	next, _ = m.update(cmd())
	m = next.(model)
	if want := []string{endResultValue(reqAt, endVerdictFailed, killFailedNote)}; !reflect.DeepEqual(m.endResults, want) {
		t.Errorf("results = %q, want %q", m.endResults, want)
	}
}

// A send after an Escape whose claude then leaves the pane did land: a kill
// that fails after that says only that the session couldn't be closed, with
// no "dialog closed, then " ahead of it, since claude gone resets the flag.
func TestEscapedSendThenClaudeGoneFailedKill(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, "")
	t.Setenv("FAKE_FAIL_KILL", "1")
	now := time.Now()
	reqAt := now.Add(-3 * time.Second)
	m := teardownTestModel()
	m.selfPane = "%0"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now, reqAt, new(atomic.Bool), nil)
	next, _ := m.update(teardownSentMsg{pane: "%1", sent: "/exit", dialogClosed: true, gen: m.teardownGen})
	if !next.(model).teardownEscaped {
		t.Fatal("teardownEscaped not set by the success after an Escape")
	}
	next, cmd := next.(model).update(claudeGoneMsg{gone: true, gen: m.teardownGen})
	m = next.(model)
	if m.teardownEscaped {
		t.Fatal("still escaped after claude left the pane")
	}
	next, _ = m.update(cmd())
	m = next.(model)
	if want := []string{endResultValue(reqAt, endVerdictFailed, killFailedNote)}; !reflect.DeepEqual(m.endResults, want) {
		t.Errorf("results = %q, want %q", m.endResults, want)
	}
}

// A confirmed send (no unverified flag) still proves its C-u ran: the
// left-typed warning leaves the chip, as before.
func TestConfirmedSendClearsLeftTyped(t *testing.T) {
	now := time.Now()
	m := teardownTestModel()
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now, now, new(atomic.Bool), nil)
	m = m.setLeftTypedNote(remoteExitLeftTypedNote, now)
	next, _ := m.update(teardownSentMsg{pane: "%1", sent: "/exit", gen: m.teardownGen})
	got := next.(model)
	if got.teardownNoteLeftTyped || got.teardownNote != "" || got.teardownSentUnverified || got.teardownExitPane != "%1" {
		t.Errorf("note=%q leftTyped=%v unverified=%v pane=%q, want the warning cleared and the wait on %%1",
			got.teardownNote, got.teardownNoteLeftTyped, got.teardownSentUnverified, got.teardownExitPane)
	}
}

// An unverified send answer dropped after its attempt was cancelled puts a
// warning on the chip that /exit may be submitted or left typed, kept like a
// left-typed one; nothing is typed.
func TestDroppedUnverifiedSendWarns(t *testing.T) {
	t.Setenv(warnLogDirEnv, t.TempDir())
	m := teardownTestModel()
	m.teardown = teardownIdle
	next, cmd := m.update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, gen: m.teardownGen})
	got := next.(model)
	if cmd != nil || !got.teardownNoteLeftTyped || got.teardownNote != teardownSentUnverifiedLateNote {
		t.Errorf("note=%q leftTyped=%v cmd=%v, want the unverified late warning and no cmd", got.teardownNote, got.teardownNoteLeftTyped, cmd != nil)
	}
}

// A failed Enter that landed anyway answers as a success and writes its
// warning: nothing else records that the send-keys failed.
func TestRemoteExitCmdEnterLandsWarns(t *testing.T) {
	for _, env := range []string{"FAKE_ENTER_LANDS", "FAKE_ENTER_LANDS_LATE", "FAKE_CLAUDE_EXITS_ON_ENTER"} {
		t.Run(env, func(t *testing.T) {
			fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			t.Setenv("FAKE_FAIL_ENTER", "1")
			t.Setenv(env, "1")
			msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateIdle, new(atomic.Bool))()
			if want := (teardownSentMsg{pane: "%1", sent: "/exit"}); msg != want {
				t.Errorf("msg = %#v, want %#v", msg, want)
			}
			w, err := os.ReadFile(filepath.Join(warnDir, warnLogName))
			lines := strings.Split(strings.TrimSpace(string(w)), "\n")
			if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "/exit may have been submitted (Enter timed out) on %1") {
				t.Errorf("warning log = %q (err %v), want one line saying the Enter may have landed", w, err)
			}
		})
	}
}

// newModel starts teardownGen at 1, so an untagged (gen 0) send answer or
// ready-gate probe is never read as the current attempt's.
func TestTeardownGenStartsAtOne(t *testing.T) {
	fresh := func() model {
		m := newModel(defaultConfig(), filepath.Join(t.TempDir(), "x.jsonl"), "", false)
		m.teardown = teardownSent
		m.teardownAt = time.Now()
		m.teardownSubmitted = true
		m.teardownProbing = true
		m.teardownInWorktree = true
		m.teardownAuto = false
		return m
	}
	if m := fresh(); m.teardownGen != 1 {
		t.Fatalf("teardownGen = %d on a new model, want 1", m.teardownGen)
	}
	t.Setenv(warnLogDirEnv, t.TempDir())
	next, _ := fresh().Update(teardownSentMsg{note: "couldn't type wrap-up"})
	if got := next.(model); got.teardown != teardownSent || got.teardownNote != "" {
		t.Errorf("gen-0 send answer: phase=%v note=%q, want it ignored", got.teardown, got.teardownNote)
	}
	next, _ = fresh().Update(teardownProbeMsg{worktreeGone: true})
	if got := next.(model); got.teardown != teardownSent || !got.teardownProbing {
		t.Errorf("gen-0 probe: phase=%v probing=%v, want it ignored", got.teardown, got.teardownProbing)
	}
	// The same probe tagged with the current gen is acted on.
	next, _ = fresh().Update(teardownProbeMsg{worktreeGone: true, gen: 1})
	if got := next.(model); got.teardown != teardownReady {
		t.Errorf("gen-1 probe: phase=%v, want ready", got.teardown)
	}
}

// A current-gen wrap-up answer that lands in ready reporting a failure goes
// to the warning log, unless it is a left-typed one (teardownSendCmd already
// warned of that).
func TestLateWrapUpFailureInReadyWarns(t *testing.T) {
	for _, c := range []struct {
		name     string
		msg      teardownSentMsg
		wantWarn bool
	}{
		{"failure, not left typed", teardownSentMsg{note: "wrap-up didn't submit", gen: 3}, true},
		{"failure, left typed", teardownSentMsg{note: "wrap-up may be left typed in prompt", keepNote: true, leftTyped: true, gen: 3}, false},
		{"success", teardownSentMsg{pane: "%1", sent: "/done", gen: 3}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			m := teardownTestModel()
			m.teardown = teardownReady
			m.teardownGen = 3
			next, _ := m.Update(c.msg)
			if got := next.(model); got.teardown != teardownReady {
				t.Errorf("phase = %v, want still ready", got.teardown)
			}
			w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
			if warned := strings.Contains(string(w), "late wrap-up send failed"); warned != c.wantWarn {
				t.Errorf("warning log = %q, want a late-failure warning: %v", w, c.wantWarn)
			}
		})
	}
}

// A kill failure from an earlier commit, landing after a re-arm, is dropped
// but goes to the warning log: the session it was to end still stands.
func TestStaleKillFailureAfterReArmWarns(t *testing.T) {
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	m := teardownTestModel()
	m.teardown = teardownSent
	m.teardownGen = 4
	next, _ := m.Update(killFailedMsg{err: fmt.Errorf("kill refused"), gen: 3})
	if got := next.(model); got.teardown != teardownSent {
		t.Errorf("phase = %v, want the re-arm untouched", got.teardown)
	}
	w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
	if !strings.Contains(string(w), "dropped kill failure outside exiting") {
		t.Errorf("warning log = %q, want the dropped kill failure", w)
	}
}

// warnLogTexts is the warning log in dir, one entry per line, each without
// its stamp and pid (warnLogf's "<time> pid=<n> " prefix).
func warnLogTexts(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, warnLogName))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if _, rest, ok := strings.Cut(line, " pid="); ok {
			if _, text, ok := strings.Cut(rest, " "); ok {
				line = text
			}
		}
		out = append(out, line)
	}
	return out
}

// escapeCheck's zero value reads as nothing known, never as a closed dialog.
func TestEscapeCheckZeroIsUnknown(t *testing.T) {
	var e escapeCheck
	if e != escapeUnknown {
		t.Errorf("zero escapeCheck = %v, want escapeUnknown", e)
	}
}

// A left-typed answer's summary line carries why the box was not verified
// clear: the C-u's own tmux error, or what the read-back saw. The abort on
// that answer then writes no "exit aborted" line of its own.
func TestRemoteExitCmdLeftTypedSummaryWhy(t *testing.T) {
	const prefix = "remote end: /exit may be left typed in claude's prompt (self=%0 jsonl=/tmp/s.jsonl): "
	for _, c := range []struct {
		name       string
		env        []string
		afterClear string
		want       []string
	}{
		{name: "the clear fails", env: []string{"FAKE_FAIL_ENTER", "FAKE_FAIL_RECLEAR"}, want: []string{
			"remote end: submitting /exit on %1 failed (the prompt box still held text): enter: tmux send-keys: exit status 1",
			prefix + "/exit typed but not submitted: " + clearFailedWhy + ": tmux send-keys: exit status 1",
		}},
		{name: "the read-back still finds /exit", env: []string{"FAKE_FAIL_ENTER"}, afterClear: readFixture(t, "prompt_exit_typed.txt"), want: []string{
			"remote end: submitting /exit on %1 failed (the prompt box still held text): enter: tmux send-keys: exit status 1",
			prefix + remoteExitLeftTypedNote + ": /exit still in the prompt after the clear",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			for _, env := range c.env {
				t.Setenv(env, "1")
			}
			if c.afterClear != "" {
				f := filepath.Join(t.TempDir(), "after-clear.txt")
				if err := os.WriteFile(f, []byte(c.afterClear), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_CLEAR", f)
			}
			msg, ok := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", StateIdle, new(atomic.Bool))().(teardownSentMsg)
			if !ok || !msg.leftTyped {
				t.Fatalf("msg = %#v, want left typed", msg)
			}
			m := teardownTestModel()
			m.jsonlPath = "/tmp/s.jsonl"
			m.teardown = teardownExiting
			m.teardownAt = time.Now()
			m.endRemoteAt = time.Now().Add(-time.Second)
			msg.gen = m.teardownGen
			next, _ := m.update(msg)
			if got := next.(model); got.teardown != teardownIdle || len(got.endResults) != 1 {
				t.Fatalf("phase=%v results=%q, want aborted with a verdict", got.teardown, got.endResults)
			}
			if got := warnLogTexts(t, warnDir); !reflect.DeepEqual(got, c.want) {
				t.Errorf("warning lines = %q, want %q (no exit aborted line)", got, c.want)
			}
		})
	}
}

// The settles are asked for at their places: teardownKeyDelay right before
// the capture that checks the box ahead of the Enter, and
// remoteEscapeSettle right after the Escape, before the screen is read
// again. Each sleep records how many tmux calls had gone out by then.
func TestRemoteExitCmdSettleSleeps(t *testing.T) {
	type sleep struct {
		d     time.Duration
		calls int
	}
	for _, c := range []struct {
		name     string
		kind     StateKind
		screen   string
		afterEsc string
		want     []sleep
	}{
		// capture, C-u, /exit, then the settle, then the box check and Enter.
		{name: "at rest", kind: StateIdle, screen: readFixture(t, "prompt_empty.txt"),
			want: []sleep{{teardownKeyDelay, 3}}},
		// capture, Escape, the settle, capture, C-u, /exit, the settle, ...
		{name: "after an Escape", kind: StateAsking, screen: readFixture(t, "dialog_permit_bash.txt"), afterEsc: readFixture(t, "prompt_empty.txt"),
			want: []sleep{{remoteEscapeSettle, 2}, {teardownKeyDelay, 5}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := fakeEndTmux(t, c.screen)
			if c.afterEsc != "" {
				f := filepath.Join(t.TempDir(), "after-esc.txt")
				if err := os.WriteFile(f, []byte(c.afterEsc), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_AFTER_ESC", f)
			}
			var got []sleep
			pinSettleSleeps(t, func(d time.Duration) { got = append(got, sleep{d, len(tmuxCalls(t, log))}) })
			msg := remoteExitCmd("%0", t.TempDir(), "/tmp/s.jsonl", c.kind, new(atomic.Bool))()
			if want := (teardownSentMsg{pane: "%1", sent: "/exit", dialogClosed: c.afterEsc != ""}); msg != want {
				t.Fatalf("msg = %#v, want %#v", msg, want)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("sleeps = %v, want %v", got, c.want)
			}
		})
	}
}

// unverifiedWait is a remote exit (gen 1, requested at reqAt) whose send
// answered unverified on %1: the exit wait is on.
func unverifiedWait(t *testing.T, now, reqAt time.Time) model {
	t.Helper()
	m := teardownTestModel()
	m.jsonlPath = "/tmp/s.jsonl"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now, reqAt, new(atomic.Bool), nil)
	next, _ := m.update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, gen: m.teardownGen})
	m = next.(model)
	if !m.teardownSentUnverified || m.teardown != teardownExiting {
		t.Fatalf("unverified=%v phase=%v, want an unverified exit wait", m.teardownSentUnverified, m.teardown)
	}
	return m
}

// An esc at the status pane during an unverified exit wait says /exit may
// be left typed, on the verdict and on the chip, but issues no clear: only
// the timeout checks the prompt.
func TestUnverifiedWaitEscAbortWarnsWithoutClear(t *testing.T) {
	t.Setenv(warnLogDirEnv, t.TempDir())
	t.Setenv("HOME", t.TempDir())
	log := fakeEndTmux(t, "")
	now := time.Now()
	reqAt := now.Add(-3 * time.Second)
	m := unverifiedWait(t, now, reqAt)
	next, cmd := m.update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(model)
	if m.teardown != teardownIdle || m.teardownSentUnverified {
		t.Fatalf("phase=%v unverified=%v, want aborted and reset", m.teardown, m.teardownSentUnverified)
	}
	want := endResultValue(reqAt, endVerdictFailed, "cancelled at the status pane; "+remoteExitLeftTypedNote)
	if !reflect.DeepEqual(m.endResults, []string{want}) {
		t.Errorf("results = %q, want %q", m.endResults, want)
	}
	if !m.teardownNoteLeftTyped || m.teardownNote != remoteExitLeftTypedNote {
		t.Errorf("chip note = %q (leftTyped=%v), want %q", m.teardownNote, m.teardownNoteLeftTyped, remoteExitLeftTypedNote)
	}
	for _, msg := range runCmdTree(cmd) {
		if _, ok := msg.(unverifiedExitClearedMsg); ok {
			t.Error("esc issued the clear; only the timeout should")
		}
	}
	for _, call := range tmuxCalls(t, log) {
		if strings.HasPrefix(call, "capture-pane") || strings.Contains(call, "C-u") {
			t.Errorf("tmux call %q after an esc; only the timeout checks or clears the prompt", call)
		}
	}
}

// claude leaving its pane after the exit wait was aborted, as seen by a
// probe of that wait (same gen), is warned of: the session was left
// standing after the phone was told it failed. Nothing is killed. A probe
// from another gen, or one finding claude still there, says nothing.
func TestClaudeGoneAfterAbortWarns(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name     string
		genDelta int
		notGone  bool
		want     []string
	}{
		{"same gen", 0, false, []string{"claude exited after the end was aborted; session left standing gen=1 self=%1 jsonl=/tmp/s.jsonl"}},
		{"other gen", 1, false, nil},
		{"same gen, claude still there", 0, true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			m := unverifiedWait(t, now, now.Add(-time.Second))
			gen := m.teardownGen
			m = m.abortTeardown("claude didn't exit", now)
			logged := len(warnLogTexts(t, warnDir))
			next, cmd := m.update(claudeGoneMsg{gone: !c.notGone, gen: gen + c.genDelta})
			m = next.(model)
			if cmd != nil || m.teardown != teardownIdle {
				t.Errorf("cmd=%v phase=%v, want nothing done", cmd != nil, m.teardown)
			}
			if got := warnLogTexts(t, warnDir)[logged:]; !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
				t.Errorf("new warning lines = %q, want %q", got, c.want)
			}
		})
	}
	if got := claudeGoneCmd("", "%1", 7)(); got != (claudeGoneMsg{gen: 7}) {
		t.Errorf("claudeGoneCmd answered %#v, want its gen tagged", got)
	}
}

// A gone answer from an earlier exit wait's probe, landing while a newer
// attempt waits in teardownExiting, does nothing: no kill, and the new
// wait's own probe stays flagged in flight.
func TestStaleClaudeGoneDuringNewExitWait(t *testing.T) {
	t.Setenv(warnLogDirEnv, t.TempDir())
	t.Setenv("HOME", t.TempDir())
	now := time.Now()
	m := teardownTestModel()
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now, time.Time{}, nil, nil)
	old := m.teardownGen
	m = m.abortTeardown("", now)
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now, time.Time{}, nil, nil)
	m.teardownExitPane = "%1"
	m.teardownProbing = true // the new wait's own probe, in flight
	next, cmd := m.update(claudeGoneMsg{gone: true, gen: old})
	got := next.(model)
	if cmd != nil || got.killing() {
		t.Errorf("cmd=%v killing=%v, want no kill from a stale probe", cmd != nil, got.killing())
	}
	if got.teardown != teardownExiting || !got.teardownProbing {
		t.Errorf("phase=%v probing=%v, want the new wait untouched", got.teardown, got.teardownProbing)
	}
	// A stale "still there" answer must not clear the new wait's probe flag
	// (which would let a second probe start) nor schedule anything.
	next, cmd = got.update(claudeGoneMsg{gone: false, gen: old})
	got = next.(model)
	if cmd != nil {
		t.Errorf("stale gone=false: cmd=%v, want nil", cmd != nil)
	}
	if got.teardown != teardownExiting || !got.teardownProbing {
		t.Errorf("stale gone=false: phase=%v probing=%v, want the new wait untouched", got.teardown, got.teardownProbing)
	}
}

// An unverified answer from an earlier attempt that lands while a newer one
// waits in teardownExiting is dropped as stale: the new attempt's wait is
// untouched (not unverified, no pane taken from the old answer), and the
// chip warns that the old /exit may be submitted or left typed.
func TestLateUnverifiedAnswerDuringNewAttempt(t *testing.T) {
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	now := time.Now()
	m := teardownTestModel()
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now, now.Add(-time.Second), new(atomic.Bool), nil)
	old := m.teardownGen
	m = m.abortTeardown("", now)
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now, now.Add(-time.Second), new(atomic.Bool), nil)
	next, _ := m.update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, gen: old})
	m = next.(model)
	if m.teardown != teardownExiting || m.teardownGen != old+1 || m.teardownSentUnverified || m.teardownExitPane != "" {
		t.Errorf("phase=%v gen=%d unverified=%v pane=%q, want the new wait untouched", m.teardown, m.teardownGen, m.teardownSentUnverified, m.teardownExitPane)
	}
	if !m.teardownNoteLeftTyped || m.teardownNote != teardownSentUnverifiedLateNote {
		t.Errorf("chip note = %q (leftTyped=%v), want %q", m.teardownNote, m.teardownNoteLeftTyped, teardownSentUnverifiedLateNote)
	}
	if got := warnLogTexts(t, warnDir); len(got) == 0 || !strings.Contains(got[len(got)-1], "unverified send landed after a cancel") {
		t.Errorf("warning lines = %q, want the late unverified send", got)
	}
}

// A recommit starts its exit wait verified and with no Escape:
// teardownSentUnverified and teardownEscaped from an earlier attempt do not
// carry over.
func TestRecommitResetsUnverifiedAndEscaped(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownReady
	m.teardownSentUnverified = true
	m.teardownEscaped = true
	m, _ = m.commitTeardownExitWith(time.Now(), time.Time{}, nil, nil)
	if m.teardownSentUnverified {
		t.Error("teardownSentUnverified survived the commit")
	}
	if m.teardownEscaped {
		t.Error("teardownEscaped survived the commit")
	}
}

// A remote /exit sent after a successful Escape answers success flagged
// dialogClosed and writes no warning line. When its exit wait then aborts
// (a timeout, an esc), the verdict, the chip and the abort's single warning
// line all say the dialog was closed; the flag is reset with the abort.
// The rotation row moves the transcript (a poll through switchSession), as
// TestRotationAbortOfRemoteExitWritesVerdict does.
func TestEscapedExitWaitAbortSaysDialogClosed(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name   string
		msg    tea.Msg // nil: a rotation, built in the subtest
		reason string
	}{
		{"exit wait timed out", tickMsg(now.Add(teardownExitTimeout)), "dialog closed, then claude didn't exit"},
		{"esc at the pane", tea.KeyMsg{Type: tea.KeyEsc}, "dialog closed, then cancelled at the status pane"},
		{"session rotated", nil, "dialog closed, then session rotated"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			fakeEndTmux(t, readFixture(t, "dialog_permit_bash.txt"))
			afterEsc := filepath.Join(t.TempDir(), "after-esc.txt")
			if err := os.WriteFile(afterEsc, []byte(readFixture(t, "prompt_empty.txt")), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("FAKE_AFTER_ESC", afterEsc)
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			reqAt := now.Add(-3 * time.Second)
			m := teardownTestModel()
			m.jsonlPath = "/tmp/s.jsonl"
			abort := c.msg
			if abort == nil {
				dir := t.TempDir()
				newp := filepath.Join(dir, "sess-2.jsonl")
				if err := os.WriteFile(newp, []byte(`{"type":"assistant","timestamp":"2026-08-13T14:50:00Z","message":{"model":"claude-new","content":[{"type":"text","text":"hi"}]}}`+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				m.jsonlPath = filepath.Join(dir, "sess-1.jsonl")
				m.sessionID = "sess-1"
				m.reader = newEventReader(m.jsonlPath)
				abort = dataMsg{time: now, claudePollOut: claudePollOut{activeJSONL: newp}, rateLimitErr: os.ErrNotExist}
			}
			m.teardown = teardownReady
			m, _ = m.commitTeardownExitWith(now.Add(-time.Second), reqAt, new(atomic.Bool), nil)
			sent := remoteExitCmd("%0", t.TempDir(), m.jsonlPath, StateAsking, new(atomic.Bool))().(teardownSentMsg)
			if want := (teardownSentMsg{pane: "%1", sent: "/exit", dialogClosed: true}); sent != want {
				t.Fatalf("send answered %#v, want %#v", sent, want)
			}
			if got := warnLogTexts(t, warnDir); len(got) != 0 {
				t.Fatalf("warning lines after the send = %q, want none", got)
			}
			sent.gen = m.teardownGen
			next, _ := m.update(sent)
			m = next.(model)
			if m.teardown != teardownExiting || !m.teardownEscaped || m.teardownExitPane != "%1" {
				t.Fatalf("phase=%v escaped=%v pane=%q, want an exit wait on %%1 after an Escape", m.teardown, m.teardownEscaped, m.teardownExitPane)
			}
			next, _ = m.update(abort)
			m = next.(model)
			if m.teardown != teardownIdle || m.teardownEscaped {
				t.Fatalf("phase=%v escaped=%v, want aborted and reset", m.teardown, m.teardownEscaped)
			}
			if want := endResultValue(reqAt, endVerdictFailed, c.reason); !reflect.DeepEqual(m.endResults, []string{want}) {
				t.Errorf("results = %q, want %q", m.endResults, want)
			}
			if m.teardownNote != c.reason || m.teardownNoteLeftTyped {
				t.Errorf("chip note = %q (leftTyped=%v), want %q", m.teardownNote, m.teardownNoteLeftTyped, c.reason)
			}
			want := `remote end: exit aborted reason="` + c.reason + `" self=`
			if got := warnLogTexts(t, warnDir); len(got) != 1 || !strings.Contains(got[0], want) {
				t.Errorf("warning lines = %q, want one containing %q", got, want)
			}
		})
	}
}

// A success after an Escape that is also unverified: the timeout's abort
// says "dialog closed, then claude didn't exit" with the left-typed warning,
// and the clean clear that follows replaces the chip note without losing
// "dialog closed, then " (unverifiedExitClearedMsg.escaped, read before the
// abort reset teardownEscaped). The prefix goes on once.
func TestEscapedUnverifiedExitClearKeepsDialogClosed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	t.Setenv(warnLogDirEnv, t.TempDir())
	t.Setenv("FAKE_PRETYPED", "/exit")
	now := time.Now()
	reqAt := now.Add(-3 * time.Second)
	m := teardownTestModel()
	m.selfPane = "%0"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now.Add(-time.Second), reqAt, new(atomic.Bool), nil)
	next, _ := m.update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, dialogClosed: true, gen: m.teardownGen})
	m = next.(model)
	if !m.teardownSentUnverified || !m.teardownEscaped {
		t.Fatalf("unverified=%v escaped=%v, want both set", m.teardownSentUnverified, m.teardownEscaped)
	}
	next, cmd := m.update(tickMsg(now.Add(teardownExitTimeout)))
	m = next.(model)
	wantVerdict := endResultValue(reqAt, endVerdictFailed, "dialog closed, then claude didn't exit; "+remoteExitLeftTypedNote)
	if !reflect.DeepEqual(m.endResults, []string{wantVerdict}) {
		t.Errorf("results = %q, want %q", m.endResults, wantVerdict)
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) == 0 {
		t.Fatal("tick cmd answered no batch, want one holding the clear")
	}
	cleared, ok := unverifiedExitClearIn(batch)
	if !ok || cleared.outcome != unverifiedClearDone || !cleared.escaped || cleared.abortNote != m.teardownNote {
		t.Fatalf("clear answer = %#v, want a clean clear flagged escaped, carrying the abort's note", cleared)
	}
	next, _ = m.update(cleared)
	m = next.(model)
	if want := "dialog closed, then " + unverifiedExitClearedNote; m.teardownNote != want || m.teardownNoteLeftTyped {
		t.Errorf("chip note = %q (leftTyped=%v), want %q", m.teardownNote, m.teardownNoteLeftTyped, want)
	}
	if !reflect.DeepEqual(m.endResults, []string{wantVerdict}) {
		t.Errorf("results = %q, want the verdict unchanged", m.endResults)
	}
}

// A success flagged dialogClosed that lands after its attempt was cancelled
// says on the chip that the dialog closed before the keys went in, and its
// warning line records dialogClosed.
func TestDroppedEscapedSuccessSaysDialogClosed(t *testing.T) {
	for _, c := range []struct {
		name       string
		unverified bool
		note, line string
	}{
		{"confirmed", false, "dialog closed, then /exit was already sent; claude may exit", "send landed after a cancel"},
		{"unverified", true, teardownSentUnverifiedLateNote + "; dialog closed before /exit", "unverified send landed after a cancel"},
	} {
		t.Run(c.name, func(t *testing.T) {
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			m := teardownTestModel()
			m.teardown = teardownIdle
			next, _ := m.Update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: c.unverified, dialogClosed: true, gen: m.teardownGen})
			got := next.(model)
			if got.teardownNote != c.note || got.teardownNoteLeftTyped != c.unverified {
				t.Errorf("note = %q (leftTyped=%v), want %q (leftTyped=%v)", got.teardownNote, got.teardownNoteLeftTyped, c.note, c.unverified)
			}
			if lines := warnLogTexts(t, warnDir); len(lines) != 1 || !strings.Contains(lines[0], c.line) || !strings.Contains(lines[0], "dialogClosed=true") {
				t.Errorf("warning lines = %q, want one %q line with dialogClosed=true", lines, c.line)
			}
			// The stored warning stays unprefixed: a later note rebuilt from
			// it must not repeat "dialog closed".
			if c.unverified && got.teardownNoteWarning != teardownSentUnverifiedLateNote {
				t.Errorf("warning = %q, want %q", got.teardownNoteWarning, teardownSentUnverifiedLateNote)
			}
		})
	}
}

// A live wrap-up left-typed warning, then a dropped unverified late success
// after an Escape: both warnings stay on the chip, the earlier one first,
// with the dialog-closed part after them.
func TestDroppedUnverifiedSuccessKeepsLiveWarning(t *testing.T) {
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	const wrapUp = "wrap-up may be left typed in prompt"
	m := teardownTestModel()
	m.teardown = teardownIdle
	wrapUpAt := time.Now().Add(-time.Second)
	m = m.setLeftTypedNote(wrapUp, wrapUpAt)
	next, _ := m.Update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, dialogClosed: true, gen: m.teardownGen})
	got := next.(model)
	wantWarn := wrapUp + "; " + teardownSentUnverifiedLateNote
	if want := wantWarn + "; dialog closed before /exit"; got.teardownNote != want || !got.teardownNoteLeftTyped {
		t.Errorf("note = %q (leftTyped=%v), want %q (leftTyped=true)", got.teardownNote, got.teardownNoteLeftTyped, want)
	}
	if got.teardownNoteWarning != wantWarn {
		t.Errorf("warning = %q, want %q", got.teardownNoteWarning, wantWarn)
	}
	if !got.teardownNoteAt.After(wrapUpAt) {
		t.Errorf("teardownNoteAt = %v, want it moved past the wrap-up warning's %v", got.teardownNoteAt, wrapUpAt)
	}
	var late []string
	for _, l := range warnLogTexts(t, warnDir) {
		if strings.Contains(l, "unverified send landed after a cancel") {
			late = append(late, l)
		}
	}
	if len(late) != 1 || !strings.Contains(late[0], "dialogClosed=true") {
		t.Errorf("late warning lines = %q, want one with dialogClosed=true", late)
	}
}

// A compound live warning that already holds the late note (a wrap-up
// warning, then one dropped unverified success) does not get it again from
// a second dropped unverified success.
func TestDroppedUnverifiedSuccessTwiceKeepsOneLateNote(t *testing.T) {
	t.Setenv(warnLogDirEnv, t.TempDir())
	const wrapUp = "wrap-up may be left typed in prompt"
	m := teardownTestModel()
	m.teardown = teardownIdle
	m = m.setLeftTypedNote(wrapUp, time.Now())
	for range 2 {
		next, _ := m.Update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, gen: m.teardownGen})
		m = next.(model)
	}
	want := wrapUp + "; " + teardownSentUnverifiedLateNote
	if m.teardownNoteWarning != want || m.teardownNote != want || !m.teardownNoteLeftTyped {
		t.Errorf("warning = %q, note = %q (leftTyped=%v), want both %q", m.teardownNoteWarning, m.teardownNote, m.teardownNoteLeftTyped, want)
	}
	if n := strings.Count(m.teardownNote, teardownSentUnverifiedLateNote); n != 1 {
		t.Errorf("note %q holds the late note %d times, want once", m.teardownNote, n)
	}
}

// A live warning that is exactly the late note is not repeated by another
// dropped unverified success.
func TestDroppedUnverifiedSuccessLateNoteAlreadyLive(t *testing.T) {
	t.Setenv(warnLogDirEnv, t.TempDir())
	m := teardownTestModel()
	m.teardown = teardownIdle
	m = m.setLeftTypedNote(teardownSentUnverifiedLateNote, time.Now())
	next, _ := m.Update(teardownSentMsg{pane: "%1", sent: "/exit", unverified: true, gen: m.teardownGen})
	got := next.(model)
	if got.teardownNoteWarning != teardownSentUnverifiedLateNote || got.teardownNote != teardownSentUnverifiedLateNote || !got.teardownNoteLeftTyped {
		t.Errorf("warning = %q, note = %q (leftTyped=%v), want both %q", got.teardownNoteWarning, got.teardownNote, got.teardownNoteLeftTyped, teardownSentUnverifiedLateNote)
	}
}

// The timeout's escaped flag is read only for a remote end
// (endRemoteAt set): a desk exit wait that somehow has teardownEscaped set
// issues its clear unflagged, so no "dialog closed, then " reaches the chip.
func TestDeskExitClearIgnoresEscaped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, readFixture(t, "prompt_empty.txt"))
	t.Setenv(warnLogDirEnv, t.TempDir())
	t.Setenv("FAKE_PRETYPED", "/exit")
	now := time.Now()
	m := teardownTestModel()
	m.selfPane = "%0"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExitWith(now.Add(-time.Second), time.Time{}, nil, nil)
	m.teardownExitPane = "%1"
	m.teardownSentUnverified = true
	m.teardownEscaped = true
	next, cmd := m.update(tickMsg(now.Add(teardownExitTimeout)))
	m = next.(model)
	if m.teardown != teardownIdle {
		t.Fatalf("phase = %v, want aborted", m.teardown)
	}
	if strings.Contains(m.teardownNote, "dialog closed") {
		t.Errorf("chip note = %q, want no dialog-closed prefix on a desk abort", m.teardownNote)
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) == 0 {
		t.Fatal("tick cmd answered no batch, want one holding the clear")
	}
	cleared, ok := unverifiedExitClearIn(batch)
	if !ok {
		t.Fatal("no clear in the tick's batch")
	}
	if cleared.escaped {
		t.Errorf("clear answer = %#v, want escaped false for a desk exit wait", cleared)
	}
}

// A failed kill leaves the session standing, so the closed/ entry made by the
// close must go (else undo would offer a live session).
func TestKillFailedDropsClosedRecord(t *testing.T) {
	for _, late := range []bool{false, true} {
		hb, closed := t.TempDir(), t.TempDir()
		oldHB, oldClosed := heartbeatDirFn, closedDirFn
		t.Cleanup(func() { heartbeatDirFn, closedDirFn = oldHB, oldClosed })
		heartbeatDirFn = func() string { return hb }
		closedDirFn = func() string { return closed }
		m := teardownTestModel()
		m.selfPane = "%0"
		m.sessionID = "sess-1"
		m.recordName = "sess"
		m.teardown = teardownExiting
		m.teardownAt = time.Now()
		if err := writeSessionRecord(hb, sessionRecord{SessionName: "sess", SessionID: "sess-1", LaunchDir: "/x"}); err != nil {
			t.Fatal(err)
		}
		next, _ := m.update(claudeGoneMsg{gone: true, gen: m.teardownGen})
		m = next.(model)
		if len(readSessionRecords(closed)) != 1 {
			t.Fatalf("late=%v: close did not archive", late)
		}
		if late {
			m.teardownKillAt = time.Now().Add(-2 * teardownKillTimeout)
			m, _ = m.abortKillFailed(time.Now(), true)
			m.update(killFailedMsg{err: os.ErrClosed, gen: m.teardownGen})
		} else {
			m.update(killFailedMsg{err: os.ErrClosed, gen: m.teardownGen})
		}
		if got := readSessionRecords(closed); len(got) != 0 {
			t.Errorf("late=%v: closed records after failed kill = %+v", late, got)
		}
	}
}
