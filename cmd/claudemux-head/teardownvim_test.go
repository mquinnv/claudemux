package main

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// The desk's /exit and wrap-up must not type into a vim NORMAL prompt: "/",
// "e", "x" run as motions, "i" enters insert, and the rest of the text plus
// the Enter submits a stray prompt ("t" from "/exit").
func TestTeardownVimStep(t *testing.T) {
	normal := readFixture(t, "prompt_normal.txt") // empty box, dim placeholder, no INSERT footer
	insert := readFixture(t, "prompt_empty.txt")  // empty box, -- INSERT --
	draft := strings.Replace(normal, "\x1b[2mTry \"fix typecheck errors\"\x1b[0m", "half a thought", 1)
	if draft == normal {
		t.Fatal("fixture changed: the placeholder to turn into a draft is gone")
	}
	cases := []struct {
		name         string
		raw          string
		vim, assumed bool
		want         teardownVimAction
	}{
		{"vim off: type as before", normal, false, false, teardownVimNone},
		{"vim, INSERT already: type", insert, true, false, teardownVimNone},
		{"vim known, empty NORMAL box: press i", normal, true, false, teardownVimPressI},
		{"vim known, draft in NORMAL: refuse", draft, true, false, teardownVimRefuse},
		// An unparsed config only assumes vim: refusing would block every
		// desk /exit for a user who is not in vim at all, and pressing i
		// could type it literally. Keep the old behavior.
		{"vim assumed, empty NORMAL-looking box: type as before", normal, true, true, teardownVimNone},
		{"vim assumed, draft: type as before", draft, true, true, teardownVimNone},
	}
	for _, c := range cases {
		if got := teardownVimStep(c.raw, c.vim, c.assumed); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// What the chip says when the desk refuses: the user must learn why x did
// nothing, and what to do about it.
func TestTeardownVimRefuseNote(t *testing.T) {
	if n := teardownVimRefuseNote(""); !strings.Contains(n, "vim normal mode") {
		t.Errorf("note %q does not name vim normal mode", n)
	}
	if n := teardownVimRefuseNote(vimInsertNote(true)); !strings.Contains(n, "Backspace removed it") {
		t.Errorf("note %q drops the cleanup detail", n)
	}
}

// The desk's /exit through the fake tmux: what is typed, in what order, for a
// NORMAL prompt, a NORMAL draft, and vim off.
func TestTeardownSendVimWiring(t *testing.T) {
	const (
		look    = deskSendLook
		vimLook = deskVimLook
		press   = "send-keys -t %1 i"
		clear   = "send-keys -t %1 C-u"
		exit    = "send-keys -t %1 -l -- /exit"
		enter   = "send-keys -t %1 Enter"
	)
	normal := readFixture(t, "prompt_normal.txt")
	insert := readFixture(t, "prompt_empty.txt")
	draft := strings.Replace(normal, "\x1b[2mTry \"fix typecheck errors\"\x1b[0m", "half a thought", 1)

	t.Run("empty NORMAL: i, then /exit", func(t *testing.T) {
		log := fakeEndTmux(t, normal)
		after := t.TempDir() + "/insert.txt"
		if err := os.WriteFile(after, []byte(insert), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_AFTER_I", after)
		got := teardownSendCmd("%0", t.TempDir(), "/exit", nil)()
		if s, ok := got.(teardownSentMsg); !ok || s.note != "" {
			t.Fatalf("msg = %#v, want a clean send", got)
		}
		want := []string{look, vimLook, press, vimLook, clear, exit, enter}
		if calls := tmuxCalls(t, log); !reflect.DeepEqual(calls, want) {
			t.Errorf("tmux calls = %q, want %q", calls, want)
		}
	})

	t.Run("draft in NORMAL: refused, nothing typed", func(t *testing.T) {
		log := fakeEndTmux(t, draft)
		got := teardownSendCmd("%0", t.TempDir(), "/exit", nil)()
		s, ok := got.(teardownSentMsg)
		if !ok || !strings.Contains(s.note, "vim normal mode") || !s.blocked || !s.keepNote {
			t.Fatalf("msg = %#v, want a kept, blocked vim note", got)
		}
		if calls, want := tmuxCalls(t, log), []string{look, vimLook}; !reflect.DeepEqual(calls, want) {
			t.Errorf("tmux calls = %q, want %q", calls, want)
		}
	})

	t.Run("vim off: no extra capture", func(t *testing.T) {
		log := fakeEndTmux(t, insert)
		pinRemoteExitVimMode(t, false, false)
		teardownSendCmd("%0", t.TempDir(), "/exit", nil)()
		if calls, want := tmuxCalls(t, log), []string{look, clear, exit, enter}; !reflect.DeepEqual(calls, want) {
			t.Errorf("tmux calls = %q, want %q", calls, want)
		}
	})
}
