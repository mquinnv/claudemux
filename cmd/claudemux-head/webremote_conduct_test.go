package main

import (
	"strings"
	"testing"
	"time"
)

// A "no usable replies" episode whose screen has since changed is retried
// after suggestScreenRetry, not the full back-off: the first call often
// catches a dialog mid-draw. The same screen (or one differing only in
// digits, a clock) keeps the back-off.
func TestRemoteSuggestionsRetryOnChangedScreen(t *testing.T) {
	for _, reason := range []string{suggestErrNoReplies, suggestErrBadResp} {
		t.Run(reason, func(t *testing.T) {
			clock := &fakeClock{t: rt0}
			s := idleSession()
			gen := &fakeSuggester{err: &suggestError{reason, "nope"}}
			c := newRemoteSuggestions(gen)
			c.now = clock.now
			c.ensureScreen(s, nil, "half-drawn 10:01")
			waitFor(t, "the failed call", func() bool { return c.get(s).Status == suggestStatusError })

			clock.advance(suggestScreenRetry - time.Second)
			c.ensureScreen(s, nil, "the whole dialog")
			if n := gen.count(); n != 1 {
				t.Fatalf("calls = %d before suggestScreenRetry, want 1", n)
			}
			clock.advance(2 * time.Second)
			c.ensureScreen(s, nil, "half-drawn 10:02")
			if n := gen.count(); n != 1 {
				t.Fatalf("calls = %d for a screen that changed only in digits, want 1", n)
			}
			c.ensureScreen(s, nil, "the whole dialog")
			waitFor(t, "the retry", func() bool { return gen.count() == 2 })
		})
	}
}

// Other failures keep their back-off even when the screen changes.
func TestRemoteSuggestionsChangedScreenKeepsOtherBackoffs(t *testing.T) {
	clock := &fakeClock{t: rt0}
	s := idleSession()
	gen := &fakeSuggester{err: &suggestError{suggestErrAuth, "401"}}
	c := newRemoteSuggestions(gen)
	c.now = clock.now
	c.ensureScreen(s, nil, "one")
	waitFor(t, "the failed call", func() bool { return c.get(s).Status == suggestStatusError })
	clock.advance(suggestScreenRetry + time.Second)
	c.ensureScreen(s, nil, "two")
	if n := gen.count(); n != 1 {
		t.Fatalf("calls = %d, want 1: an auth failure waits out its back-off", n)
	}
}

// The web focus for a two-question dialog carries the question, its tab
// strip and labelled options with their descriptions.
func TestBuildRemoteFocusTwoQuestions(t *testing.T) {
	f := buildRemoteFocus(readFixture(t, "dialog_ask_two_questions.txt"), "ignored")
	if f == nil || f.Kind != "ask" || f.Text != "Which size do you want?" {
		t.Fatalf("focus = %+v", f)
	}
	if f.Header != "☐ Size  ☐ Shape  ✔ Submit" {
		t.Errorf("header = %q", f.Header)
	}
	if len(f.Options) != 4 || f.Options[0] != (remoteFocusRow{N: 1, Label: "Small", Desc: "Small size"}) {
		t.Errorf("options = %+v", f.Options)
	}
}

// A dialog whose layout isn't recognised still shows its text block rather
// than Claude's last message.
func TestBuildRemoteFocusUnknownDialog(t *testing.T) {
	screen := "scrollback\n" + strings.Repeat("─", 40) + "\n Some new dialog\n\n Pick one?\n  a) this\n  b) that\n\nEnter to select · Esc to cancel\n"
	f := buildRemoteFocus(screen, "LAST MESSAGE")
	if f == nil || f.Kind != "dialog" {
		t.Fatalf("focus = %+v", f)
	}
	if !strings.Contains(f.Text, "Pick one?") || !strings.Contains(f.Text, "b) that") || strings.Contains(f.Text, "scrollback") {
		t.Errorf("text = %q", f.Text)
	}
}

// An answered record lapses after remoteAnsweredHold, so a send that never
// moved the session on doesn't lock out a second one for good.
func TestRemoteAnsweredLapses(t *testing.T) {
	r := &webRemote{}
	r.markAnswered("a", "Idle@1")
	if got := r.answeredEpisode("a"); got != "Idle@1" {
		t.Fatalf("fresh record = %q", got)
	}
	r.answeredMu.Lock()
	a := r.answered["a"]
	a.at = time.Now().Add(-remoteAnsweredHold - time.Second)
	r.answered["a"] = a
	r.answeredMu.Unlock()
	if got := r.answeredEpisode("a"); got != "" {
		t.Errorf("lapsed record = %q, want empty", got)
	}
}
