package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// fakeEndTmux is a `tmux` on PATH that logs each call's argv, one line per
// call, and answers just enough for remoteExitCmd: a pane listing with a
// head (%0) and a claude pane (%1) in one window, the screen fixture for
// capture-pane, and success for every send. Env vars make single steps fail:
// FAKE_NO_PANES (empty listing), FAKE_FAIL_ESC (the Escape send),
// FAKE_FAIL_SEND (the literal /exit send). It returns the log's path.
func fakeEndTmux(t *testing.T, screen string) string {
	t.Helper()
	bin, dir := t.TempDir(), t.TempDir()
	log := filepath.Join(dir, "tmux.log")
	screenFile := filepath.Join(dir, "screen.txt")
	if err := os.WriteFile(screenFile, []byte(screen), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$1" in
list-panes)
	[ -n "$FAKE_NO_PANES" ] || printf '%%0 @1 claudemux-head /tmp\n%%1 @1 claude /tmp\n'
	exit 0 ;;
display-message)
	echo 0
	exit 0 ;;
capture-pane)
	cat "` + screenFile + `"
	exit 0 ;;
send-keys)
	case "$*" in *Escape*) [ -n "$FAKE_FAIL_ESC" ] && exit 1 ;; esac
	case "$*" in *" -l "*) [ -n "$FAKE_FAIL_SEND" ] && exit 1 ;; esac
	exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_NO_PANES", "")
	t.Setenv("FAKE_FAIL_ESC", "")
	t.Setenv("FAKE_FAIL_SEND", "")
	return log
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

// The remote /exit sequence, step by step: Escape only when a dialog is up,
// then the screen capture, and only on a dialog-free screen C-u, /exit, Enter.
// Every failure keeps its own note (keepNote) and types nothing further.
func TestRemoteExitCmdSequence(t *testing.T) {
	prompt := readFixture(t, "prompt_empty.txt")
	dialog := readFixture(t, "dialog_permit_bash.txt")
	const (
		esc     = "send-keys -t %1 Escape"
		capture = "capture-pane -p -J -t %1"
		clear   = "send-keys -t %1 C-u"
		exit    = "send-keys -t %1 -l -- /exit"
		enter   = "send-keys -t %1 Enter"
	)
	cases := []struct {
		name      string
		kind      StateKind
		screen    string
		env       string // the FAKE_* failure to switch on, "" for none
		wantCalls []string
		wantMsg   teardownSentMsg
	}{
		{name: "dialog closed then exit", kind: StateAsking, screen: prompt,
			wantCalls: []string{esc, capture, clear, exit, enter}, wantMsg: teardownSentMsg{pane: "%1"}},
		{name: "at rest: no Escape", kind: StateIdle, screen: prompt,
			wantCalls: []string{capture, clear, exit, enter}, wantMsg: teardownSentMsg{pane: "%1"}},
		{name: "failed Escape sends nothing more", kind: StateAwaiting, screen: prompt, env: "FAKE_FAIL_ESC",
			wantCalls: []string{esc}, wantMsg: teardownSentMsg{note: "dialog didn't close", keepNote: true}},
		{name: "dialog still on screen sends no keys", kind: StateAsking, screen: dialog,
			wantCalls: []string{esc, capture}, wantMsg: teardownSentMsg{note: "a dialog is still open", keepNote: true}},
		{name: "dialog opened since the poll sends no keys", kind: StateIdle, screen: dialog,
			wantCalls: []string{capture}, wantMsg: teardownSentMsg{note: "a dialog is still open", keepNote: true}},
		{name: "send failure", kind: StateIdle, screen: prompt, env: "FAKE_FAIL_SEND",
			wantCalls: []string{capture, clear, exit}, wantMsg: teardownSentMsg{note: "couldn't type /exit", keepNote: true}},
		{name: "no claude pane", kind: StateIdle, screen: prompt, env: "FAKE_NO_PANES",
			wantCalls: nil, wantMsg: teardownSentMsg{note: "no claude pane", keepNote: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log := fakeEndTmux(t, c.screen)
			if c.env != "" {
				t.Setenv(c.env, "1")
			}
			msg := remoteExitCmd("%0", t.TempDir(), c.kind)()
			if got, ok := msg.(teardownSentMsg); !ok || got != c.wantMsg {
				t.Errorf("msg = %#v, want %#v", msg, c.wantMsg)
			}
			if got := tmuxCalls(t, log); !reflect.DeepEqual(got, c.wantCalls) {
				t.Errorf("tmux calls = %q, want %q", got, c.wantCalls)
			}
		})
	}
}

// remoteEndAllowed is the end gate the head, the server and the page share:
// only a claude at rest at its prompt. Every StateKind is listed, so a new
// one has to be decided here.
func TestRemoteEndAllowed(t *testing.T) {
	for _, c := range []struct {
		kind StateKind
		want bool
	}{
		{StateIdle, true},
		{StateThinking, false},
		{StateTool, false},
		{StateAwaiting, false},
		{StateError, false},
		{StateCompacting, false},
		{StateBackground, false},
		{StateAsking, false},
		{StateWaiting, false},
		{StateUnsure, false},
	} {
		if got := remoteEndAllowed(c.kind); got != c.want {
			t.Errorf("remoteEndAllowed(%v) = %v, want %v", c.kind, got, c.want)
		}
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
	for _, bad := range []string{"", "123 refused", "abc refused busy", "123 maybe busy"} {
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

// A keys commit after a remote one must not inherit the remote's stamp.
func TestCommitTeardownExitClearsRemoteStamp(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownReady
	m.endRemoteAt = time.Now()
	got, _ := m.commitTeardownExit(time.Now())
	if !got.endRemoteAt.IsZero() {
		t.Errorf("endRemoteAt = %v after a keys commit, want zero", got.endRemoteAt)
	}
}

// The lobby's listing carries the end result as its 20th field, after the
// account; a 19-field listing (an older poll) leaves it empty.
func TestBuildSwSnapshotReadsEndResult(t *testing.T) {
	row := func(extra ...string) string {
		f := []string{"api", "Idle", "1754700000", "37", "sum", "prompt", "m", "c", "", "", "", "", "desc", "ready",
			"1754600000", "", "", "", "work"}
		return strings.Join(append(f, extra...), "\t") + "\n"
	}
	panes := "api\t%1\tclaudemux-head\tt\n"
	s := buildSwSnapshot(row("1754700000123456789 refused claude is busy"), panes, "", "%9")
	if len(s.Sessions) != 1 || s.Sessions[0].EndResult != "1754700000123456789 refused claude is busy" ||
		s.Sessions[0].Account != "work" || s.Sessions[0].Closing != "ready" {
		t.Fatalf("20 fields: %+v", s.Sessions)
	}
	s = buildSwSnapshot(row(), panes, "", "%9")
	if len(s.Sessions) != 1 || s.Sessions[0].EndResult != "" || s.Sessions[0].Account != "work" {
		t.Fatalf("19 fields: %+v", s.Sessions)
	}
	if s = buildSwSnapshot(row("x", "y"), panes, "", "%9"); len(s.Sessions) != 0 {
		t.Fatalf("21 fields parsed: %+v", s.Sessions)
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
}
