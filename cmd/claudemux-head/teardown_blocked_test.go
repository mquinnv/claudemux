package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The wrap-up's own look at the pane: the account dialog, or a pane that could
// not be read, types nothing; any other screen goes ahead.
func TestWrapUpRefusal(t *testing.T) {
	for _, name := range []string{"dialog_account.txt", "dialog_account_org.txt", "dialog_account_using.txt"} {
		got := wrapUpRefusal(readFixture(t, name), true)
		if got != teardownBlockedNote(blockedAccount) || !strings.Contains(got, "account dialog") {
			t.Errorf("%s: note = %q, want the account-dialog refusal", name, got)
		}
	}
	for _, name := range []string{"prompt_bare.txt", "prompt_draft.txt", "dialog_permit_bash.txt"} {
		if got := wrapUpRefusal(readFixture(t, name), true); got != "" {
			t.Errorf("%s: note = %q, want the send to go ahead", name, got)
		}
	}
	if got := wrapUpRefusal("", false); got != wrapUpUnreadNote || got == "wrap-up didn't submit" {
		t.Errorf("failed capture: note = %q, want %q, distinct from a failed send", got, wrapUpUnreadNote)
	}
}

// With no pane to resolve, the wrap-up send reports "no claude pane" and types
// nothing.
func TestTeardownWrapUpCmdNoPane(t *testing.T) {
	msg := teardownWrapUpCmd("", t.TempDir(), "/done")()
	if sent, ok := msg.(teardownSentMsg); !ok || sent.note != "no claude pane" {
		t.Errorf("msg = %#v, want teardownSentMsg with note %q", msg, "no claude pane")
	}
}

// Blocked rests like a question does, so no gate may offer the kill over it
// unless the worktree-gone evidence says the wrap-up already succeeded.
func TestTeardownGatesWhileBlocked(t *testing.T) {
	if teardownTurnEnded(StateBlocked) != true {
		t.Error("teardownTurnEnded(StateBlocked) = false, want true: claude is resting")
	}
	gates := []struct {
		name                     string
		inWorktree, worktreeGone bool
		cleanReason              string
		manual, auto             bool
	}{
		{"not a worktree, clean", false, false, "", false, false},
		{"not a worktree, dirty", false, false, "dirty tree", false, false},
		{"worktree survives", true, false, "", false, false},
		// Current behaviour, pinned: a gone worktree is the wrap-up's success
		// signal whatever claude is resting on, as it is for Asking.
		{"worktree gone", true, true, "", true, true},
	}
	for _, g := range gates {
		if got := teardownGateOpen(StateBlocked, g.inWorktree, g.worktreeGone); got != g.manual {
			t.Errorf("%s: teardownGateOpen = %v, want %v", g.name, got, g.manual)
		}
		if got := teardownAutoGateOpen(StateBlocked, g.inWorktree, g.worktreeGone, g.cleanReason); got != g.auto {
			t.Errorf("%s: teardownAutoGateOpen = %v, want %v", g.name, got, g.auto)
		}
	}
}

// fakeWrapUpTmux puts a `tmux` first on PATH that resolves %2 as the claude
// pane beside the head's own %1, answers capture-pane with the named fixture
// (or exits 1 when fixture is ""), and appends every argv to a log. It returns
// a reader for that log. No real tmux server is ever reached.
func fakeWrapUpTmux(t *testing.T, fixture string) func() string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv.log")
	capture := "exit 1"
	if fixture != "" {
		abs, err := filepath.Abs(filepath.Join("testdata", fixture))
		if err != nil {
			t.Fatal(err)
		}
		capture = `cat "` + abs + `"`
	}
	script := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$1" in
list-panes)
	echo "%1 @1 claudemux-head /tmp/repo"
	echo "%2 @1 claude /tmp/repo"
	;;
capture-pane) ` + capture + ` ;;
display-message) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatalf("fake tmux was never called: %v", err)
		}
		return string(b)
	}
}

// The wrap-up send reads the pane before it types: on the account dialog it
// returns the blocked note and sends no key.
func TestTeardownWrapUpCmdRefusesAccountDialog(t *testing.T) {
	calls := fakeWrapUpTmux(t, "dialog_account.txt")

	msg := teardownWrapUpCmd("%1", t.TempDir(), "/done")()

	want := teardownBlockedNote(blockedAccount)
	if sent, ok := msg.(teardownSentMsg); !ok || sent.note != want || sent.pane != "" {
		t.Errorf("msg = %#v, want teardownSentMsg with note %q and no pane", msg, want)
	}
	log := calls()
	if !strings.Contains(log, "capture-pane -p -t %2") {
		t.Errorf("no capture of the claude pane; tmux calls:\n%s", log)
	}
	if strings.Contains(log, "send-keys") {
		t.Errorf("keys were sent into the account dialog; tmux calls:\n%s", log)
	}
}

// A pane that could not be captured is not typed into either, and the note
// says so rather than reading like a failed send.
func TestTeardownWrapUpCmdRefusesUnreadablePane(t *testing.T) {
	calls := fakeWrapUpTmux(t, "")

	msg := teardownWrapUpCmd("%1", t.TempDir(), "/done")()

	if sent, ok := msg.(teardownSentMsg); !ok || sent.note != wrapUpUnreadNote || sent.pane != "" {
		t.Errorf("msg = %#v, want teardownSentMsg with note %q and no pane", msg, wrapUpUnreadNote)
	}
	if log := calls(); strings.Contains(log, "send-keys") {
		t.Errorf("keys were sent into a pane that could not be read; tmux calls:\n%s", log)
	}
}

// Control: on an ordinary prompt the same send does type the wrap-up, so the
// two refusals above are the check's doing and not the fake's.
func TestTeardownWrapUpCmdSendsAtBarePrompt(t *testing.T) {
	calls := fakeWrapUpTmux(t, "prompt_bare.txt")

	msg := teardownWrapUpCmd("%1", t.TempDir(), "/done")()

	if sent, ok := msg.(teardownSentMsg); !ok || sent.note != "" || sent.pane != "%2" {
		t.Errorf("msg = %#v, want teardownSentMsg for pane %%2 with no note", msg)
	}
	log := calls()
	if !strings.Contains(log, "send-keys") || !strings.Contains(log, "/done") {
		t.Errorf("the wrap-up was not typed; tmux calls:\n%s", log)
	}
}

// The `x` press from Idle must issue the send that checks the screen: the
// model's state can still read Idle while the account dialog is already up.
func TestTeardownKeyWrapUpChecksScreen(t *testing.T) {
	m := launchedIn(initPlainRepo(t, "home"))
	m.paneDir = t.TempDir()
	calls := fakeWrapUpTmux(t, "dialog_account.txt")

	got, cmd := m.teardownKey()

	if got.teardown != teardownSent || cmd == nil {
		t.Fatalf("phase = %v, cmd nil = %v; want teardownSent with a send", got.teardown, cmd == nil)
	}
	want := teardownBlockedNote(blockedAccount)
	if sent, ok := cmd().(teardownSentMsg); !ok || sent.note != want {
		t.Errorf("send result = %#v, want teardownSentMsg with note %q", sent, want)
	}
	if log := calls(); strings.Contains(log, "send-keys") {
		t.Errorf("`x` typed into the account dialog; tmux calls:\n%s", log)
	}
}
