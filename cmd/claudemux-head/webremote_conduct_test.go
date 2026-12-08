package main

import (
	"regexp"
	"strconv"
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

			// ensureScreen swaps in a pending entry synchronously when it
			// starts a call, so "still error" proves no call was started
			// (gen.count() alone would race the call's goroutine).
			noCall := func(why string) {
				t.Helper()
				if st := c.get(s); st.Status != suggestStatusError {
					t.Fatalf("%s: status %q, want error (no new call)", why, st.Status)
				}
			}
			clock.advance(suggestScreenRetry - time.Second)
			c.ensureScreen(s, nil, "the whole dialog")
			noCall("before suggestScreenRetry")
			clock.advance(2 * time.Second)
			c.ensureScreen(s, nil, "half-drawn 10:02")
			noCall("a screen that changed only in digits")
			c.ensureScreen(s, nil, "the whole dialog")
			waitFor(t, "the retry", func() bool { return gen.count() == 2 && c.get(s).Status == suggestStatusError })

			// The retry is spent: another changed screen waits out the full
			// back-off, so a drifting screen can't buy a call every 10s.
			clock.advance(suggestScreenRetry + time.Second)
			c.ensureScreen(s, nil, "yet another screen")
			noCall("a second changed screen in the same episode")
			clock.advance(suggestBackoff(reason))
			c.ensureScreen(s, nil, "yet another screen")
			waitFor(t, "the back-off retry", func() bool { return gen.count() == 3 })
		})
	}
}

// The changed-screen retry is per episode, key presses included: a
// multi-select toggle is an advancing key that also changes the screen, and
// must not buy another early retry.
func TestRemoteSuggestionsKeyPressKeepsScreenRetrySpent(t *testing.T) {
	clock := &fakeClock{t: rt0}
	s := idleSession()
	gen := &fakeSuggester{err: &suggestError{suggestErrNoReplies, "nope"}}
	c := newRemoteSuggestions(gen)
	c.now = clock.now
	c.ensureScreen(s, nil, "[ ] Cheese drawing")
	waitFor(t, "the first call", func() bool { return c.get(s).Status == suggestStatusError })
	clock.advance(suggestScreenRetry + time.Second)
	c.ensureScreen(s, nil, "[ ] Cheese drawn")
	waitFor(t, "the screen retry", func() bool { return gen.count() == 2 && c.get(s).Status == suggestStatusError })

	c.keyPressed(s.Name)
	clock.advance(suggestKeyHold + time.Second)
	c.ensureScreen(s, nil, "[x] Cheese")
	waitFor(t, "the call after the key", func() bool { return gen.count() == 3 && c.get(s).Status == suggestStatusError })
	clock.advance(suggestScreenRetry + time.Second)
	c.ensureScreen(s, nil, "[x] Cheese [x] Olives")
	if st := c.get(s); st.Status != suggestStatusError {
		t.Fatalf("status %q: the episode's screen retry was renewed by a key press", st.Status)
	}
}

// The page and the lobby must hold an answered episode equally long: a
// shorter lobby hold lets the page hide a session the lobby would accept, a
// longer one lets the page send into a refusal.
func TestAnsweredHoldMatchesPage(t *testing.T) {
	m := regexp.MustCompile(`const ANSWERED_HOLD_MS = (\d+);`).FindStringSubmatch(string(webRemoteHTML))
	if m == nil {
		t.Fatal("ANSWERED_HOLD_MS not found in the page")
	}
	if want := strconv.FormatInt(remoteAnsweredHold.Milliseconds(), 10); m[1] != want {
		t.Errorf("ANSWERED_HOLD_MS = %s, want %s (remoteAnsweredHold)", m[1], want)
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
	if st := c.get(s); st.Status != suggestStatusError {
		t.Fatalf("status %q, want error: an auth failure waits out its back-off", st.Status)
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

// A complex ask's rows are kept only for the recorded layout (ending in the
// "Chat about this" row); anything else keeps the prompt and drops the rows.
func TestComplexAskRowsNeedRecordedLayout(t *testing.T) {
	two := readFixture(t, "dialog_ask_two_questions.txt")
	broken := strings.Replace(two, "4. Chat about this", "4. Something else", 1)
	// Without the trailing Chat row the dialog doesn't even open as an ask
	// (dialogUnknown); either way it must carry no rows.
	if d := parsePaneDialog(broken); len(d.Rows) != 0 {
		t.Errorf("without the Chat row: kind %v rows %+v, want no rows", d.Kind, d.Rows)
	}
}

// Free-text rows reach the page marked, so it draws no button for them.
func TestFocusMarksFreeTextRows(t *testing.T) {
	f := buildRemoteFocus(readFixture(t, "dialog_ask_two_questions.txt"), "")
	if f == nil || len(f.Options) != 4 {
		t.Fatalf("focus = %+v", f)
	}
	for _, o := range f.Options {
		if want := o.N >= 3; o.Free != want {
			t.Errorf("option %d (%q) free = %v, want %v", o.N, o.Label, o.Free, want)
		}
	}
}

// An unrecognised dialog longer than the focus cap keeps its top: the title
// and question, not the footer.
func TestUnknownDialogKeepsItsTitle(t *testing.T) {
	var b strings.Builder
	b.WriteString(strings.Repeat("─", 40) + "\n TITLE LINE\n Question?\n")
	for i := 0; i < 20; i++ {
		b.WriteString("  " + strings.Repeat("option text ", 5) + "\n")
	}
	b.WriteString("\nEnter to select · Esc to cancel\n")
	f := buildRemoteFocus(b.String(), "")
	if f == nil || f.Kind != "dialog" || !strings.HasPrefix(f.Text, "TITLE LINE") {
		t.Fatalf("focus = %+v", f)
	}
}
