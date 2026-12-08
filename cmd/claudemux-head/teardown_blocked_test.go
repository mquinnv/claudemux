package main

import (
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
	if got := wrapUpRefusal("", false); got != "wrap-up didn't submit" {
		t.Errorf("failed capture: note = %q, want %q", got, "wrap-up didn't submit")
	}
}

// The first `x` press must issue the send that checks the screen. With no pane
// to resolve it reports that before any tmux call.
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
