package main

import (
	"net/http"
	"regexp"
	"slices"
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
			c.ensureScreen(s, nil, "half-drawn 10:01", "")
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
			c.ensureScreen(s, nil, "the whole dialog", "")
			noCall("before suggestScreenRetry")
			clock.advance(2 * time.Second)
			c.ensureScreen(s, nil, "half-drawn 10:02", "")
			noCall("a screen that changed only in digits")
			c.ensureScreen(s, nil, "the whole dialog", "")
			waitFor(t, "the retry", func() bool { return gen.count() == 2 && c.get(s).Status == suggestStatusError })

			// The retry is spent: another changed screen waits out the full
			// back-off, so a drifting screen can't buy a call every 10s.
			clock.advance(suggestScreenRetry + time.Second)
			c.ensureScreen(s, nil, "yet another screen", "")
			noCall("a second changed screen in the same episode")
			clock.advance(suggestBackoff(reason))
			c.ensureScreen(s, nil, "yet another screen", "")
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
	c.ensureScreen(s, nil, "[ ] Cheese drawing", "")
	waitFor(t, "the first call", func() bool { return c.get(s).Status == suggestStatusError })
	clock.advance(suggestScreenRetry + time.Second)
	c.ensureScreen(s, nil, "[ ] Cheese drawn", "")
	waitFor(t, "the screen retry", func() bool { return gen.count() == 2 && c.get(s).Status == suggestStatusError })

	c.keyPressed(s.Name)
	clock.advance(suggestKeyHold + time.Second)
	c.ensureScreen(s, nil, "[x] Cheese", "")
	waitFor(t, "the call after the key", func() bool { return gen.count() == 3 && c.get(s).Status == suggestStatusError })
	clock.advance(suggestScreenRetry + time.Second)
	c.ensureScreen(s, nil, "[x] Cheese [x] Olives", "")
	if st := c.get(s); st.Status != suggestStatusError {
		t.Fatalf("status %q: the episode's screen retry was renewed by a key press", st.Status)
	}
}

// Ready chips record the question they were drafted for, and a different
// question in the same episode (answered at the desk, say: no keyPressed)
// redrafts at once; the same question, or a caller with none, does not.
func TestRemoteSuggestionsRedraftOnNewQuestion(t *testing.T) {
	s := idleSession()
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "Large", Key: "2"}}}
	c := newRemoteSuggestions(gen)
	c.ensureScreen(s, nil, "screen one", "Which size?")
	waitFor(t, "the first draft", func() bool { return c.get(s).Status == suggestStatusReady })
	if q := c.get(s).Question; q != "Which size?" {
		t.Fatalf("question = %q, want the one drafted for", q)
	}
	c.ensureScreen(s, nil, "screen one again", "Which size?")
	c.ensureScreen(s, nil, "screen one again", "")
	if n := gen.count(); n != 1 {
		t.Fatalf("%d calls: the same (or no) question must not redraft", n)
	}
	c.ensureScreen(s, nil, "screen two", "Which shape?")
	waitFor(t, "the redraft", func() bool {
		st := c.get(s)
		return gen.count() == 2 && st.Status == suggestStatusReady && st.Question == "Which shape?"
	})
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
	c.ensureScreen(s, nil, "one", "")
	waitFor(t, "the failed call", func() bool { return c.get(s).Status == suggestStatusError })
	clock.advance(suggestScreenRetry + time.Second)
	c.ensureScreen(s, nil, "two", "")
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

// A complex ask's rows are kept only for the recorded layout (options, then
// "Type something", then "Chat about this"); a dialog that still reads as a
// complex ask but breaks that layout keeps its prompt and drops the rows.
func TestComplexAskRowsNeedRecordedLayout(t *testing.T) {
	two := readFixture(t, "dialog_ask_two_questions.txt")
	broken := strings.Replace(two, "3. Type something.", "3. Medium", 1)
	d := parsePaneDialog(broken)
	if d.Kind != dialogAskComplex || d.Prompt != "Which size do you want?" {
		t.Fatalf("kind %v prompt %q: the broken layout must still read as a complex ask", d.Kind, d.Prompt)
	}
	if len(d.Rows) != 0 {
		t.Errorf("rows %+v, want none without the Type something row", d.Rows)
	}
	if d := parsePaneDialog(two); len(d.Rows) != 4 {
		t.Errorf("recorded layout: rows %+v, want 4", d.Rows)
	}
}

// A labelled key is pressed only while the dialog still offers that label at
// that digit; once the dialog has moved on (same episode), it is refused as
// "moved" and nothing reaches the pane.
func TestRemoteKeyLabelGuard(t *testing.T) {
	s := idleSession()
	s.State = "Asking"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	q1 := readFixture(t, "dialog_ask_two_questions.txt")
	ft.screens["%1"] = q1

	calls := func() []string {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		return append([]string(nil), ft.calls...)
	}
	const q1Text = "Which size do you want?"
	ok := remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2", Label: "Large", Question: new(q1Text)}
	rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, ok)
	if rec.Code != http.StatusOK {
		t.Fatalf("matching label: got %d %s, want 200", rec.Code, rec.Body)
	}
	if got := calls(); !slices.Contains(got, "keys %1 2") {
		t.Errorf("an accepted key never reached the pane: %v", got)
	}

	// A bare key (a chip over unread rows) still carries its question.
	bare := remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2", Question: new(q1Text)}
	next := strings.Replace(q1, q1Text, "Which size for the second one?", 1)
	for name, tc := range map[string]struct {
		screen string
		req    remoteKeyReq
	}{
		"changed label":                 {strings.Replace(q1, "2. Large", "2. Square", 1), ok},
		"same labels, changed question": {next, ok},
		"bare key, changed question":    {next, bare},
	} {
		ft.set(func(f *fakeRemoteTmux) {
			f.screens["%1"] = tc.screen
			f.calls = nil
		})
		rec = remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, tc.req)
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "moved" {
			t.Fatalf("%s: got %d %s, want 409 moved", name, rec.Code, rec.Body)
		}
		if c := calls(); len(c) != 0 {
			t.Errorf("%s: a refused key reached the pane: %v", name, c)
		}
	}
}

// unknownDialogScreen is a dialog parsePaneDialog doesn't recognise, its
// cursor on row cursor (0-2): the focus text is the whole block, so it moves
// with the cursor.
func unknownDialogScreen(cursor int) string {
	rows := []string{"  1. Opus", "  2. Sonnet", "  3. Haiku"}
	rows[cursor] = "❯" + rows[cursor][1:]
	return "scrollback\n" + strings.Repeat("─", 40) + "\n Pick a model\n\n" + strings.Join(rows, "\n") + "\n\nEnter to select · Esc to cancel\n"
}

// A digit tapped from an unrecognised dialog carries question "" (not none):
// it is pressed only while an unrecognised dialog is still on the screen,
// cursor moves included. It is refused as "moved" once a recognised question
// has replaced it (that question was never on the page) or the dialog has
// gone (a bare prompt would take the digit as typed text), and as "blocked"
// when the account-mismatch dialog is up. Every digit for a session not
// published Blocked reads the pane once first: one with no question and no
// label (an un-offered digit, or an old page) is still pressed on a normal
// screen, but refused as "blocked" over the account dialog, as is a
// labelled digit with no question.
func TestRemoteKeyFromUnknownDialog(t *testing.T) {
	s := idleSession()
	s.State = "Awaiting"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	calls := func() []string {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		return append([]string(nil), ft.calls...)
	}
	account := readFixture(t, "dialog_account.txt")
	fromUnknown := remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2", Question: new("")}
	noQuestion := remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2"}
	labelOnly := remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2", Label: "Large"}
	for _, tc := range []struct {
		name   string
		screen string
		req    remoteKeyReq
		sgr    bool // capture with real escapes, as the account dialog really is
		want   int
		code   string
		msg    string // a substring the refusal's message must carry
	}{
		{"unrecognised, cursor moved", unknownDialogScreen(2), fromUnknown, false, http.StatusOK, "", ""},
		{"unrecognised, now a question", readFixture(t, "dialog_ask_two_questions.txt"), fromUnknown, false, http.StatusConflict, "moved", "changed"},
		{"unrecognised, now the bare prompt", idleScreen(""), fromUnknown, false, http.StatusConflict, "moved", "no longer shows"},
		{"unrecognised, now the account dialog", account, fromUnknown, true, http.StatusConflict, "blocked", ""},
		{"no question sent", readFixture(t, "dialog_ask_two_questions.txt"), noQuestion, false, http.StatusOK, "", ""},
		{"no offer, the account dialog", account, noQuestion, true, http.StatusConflict, "blocked", ""},
		{"label only, the account dialog", account, labelOnly, true, http.StatusConflict, "blocked", ""},
	} {
		ft.set(func(f *fakeRemoteTmux) {
			f.screens["%1"] = tc.screen
			f.sgrCaptures = tc.sgr
			f.calls = nil
			f.captures = nil
		})
		rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, tc.req)
		if rec.Code != tc.want {
			t.Fatalf("%s: got %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
		pressed := slices.Contains(calls(), "keys %1 2")
		if tc.want == http.StatusOK && !pressed {
			t.Errorf("%s: an accepted key never reached the pane: %v", tc.name, calls())
		}
		if tc.want == http.StatusConflict {
			if got := remoteCode(t, rec); got != tc.code {
				t.Errorf("%s: code %q, want %s", tc.name, got, tc.code)
			}
			if c := calls(); len(c) != 0 {
				t.Errorf("%s: a refused key reached the pane: %v", tc.name, c)
			}
		}
		if tc.msg != "" && !strings.Contains(rec.Body.String(), tc.msg) {
			t.Errorf("%s: message %s, want it to say %q", tc.name, rec.Body, tc.msg)
		}
		// Every digit is checked against the pane, and read just once.
		if got := ft.captured(); len(got) != 1 {
			t.Errorf("%s: captures %v, want exactly one", tc.name, got)
		}
	}
}

// The account-mismatch dialog quoted in the scrollback, above a live prompt
// box or a recognised dialog, is not the dialog being up: accountDialogUp
// rejects it (see TestAccountDialogUpUnderFooter), so a digit with no offer
// is pressed rather than refused as "blocked".
func TestRemoteKeyAccountDialogQuotedAbove(t *testing.T) {
	s := idleSession()
	s.State = "Awaiting"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	account := readFixture(t, "dialog_account.txt")
	quoted := account + "\n⏺ That is the account dialog.\n" + strings.Repeat("filler line\n", 12)
	noOffer := remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2"}
	for _, tc := range []struct {
		name   string
		screen string
	}{
		{"above the idle prompt", quoted + idleScreen("")},
		{"above a recognised dialog", quoted + readFixture(t, "dialog_ask_two_questions.txt")},
	} {
		if accountDialogUp(tc.screen) {
			t.Fatalf("%s: accountDialogUp accepts the capture: the test proves nothing", tc.name)
		}
		for _, sgr := range []bool{false, true} {
			ft.set(func(f *fakeRemoteTmux) {
				f.screens["%1"] = tc.screen
				f.sgrCaptures = sgr
				f.calls = nil
				f.captures = nil
			})
			rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, noOffer)
			if rec.Code != http.StatusOK {
				t.Errorf("%s (sgr %v): got %d %s, want 200", tc.name, sgr, rec.Code, rec.Body)
				continue
			}
			ft.mu.Lock()
			pressed := slices.Contains(ft.calls, "keys %1 2")
			ft.mu.Unlock()
			if !pressed {
				t.Errorf("%s (sgr %v): the key never reached the pane", tc.name, sgr)
			}
		}
	}
}

// A digit's screen read can fail or come back blank (also when the capture
// is blank apart from its escapes); either way the digit is refused as 502
// "tmux" and nothing is pressed, since the pane could not be checked.
func TestRemoteKeyDigitUnreadPane(t *testing.T) {
	s := idleSession()
	s.State = "Awaiting"
	const blank = "\n  \n\n"
	fromUnknown := remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2", Question: new("")}
	noOffer := remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2"}
	for _, tc := range []struct {
		name string
		sgr  bool
		fail bool
	}{
		{"blank screen", false, false},
		{"blank but for escapes", true, false},
		{"failed capture", false, true},
	} {
		for reqName, req := range map[string]remoteKeyReq{"unrecognised": fromUnknown, "no offer": noOffer} {
			_, ft, h := newTestRemote(t, testFleet(s), nil)
			ft.set(func(f *fakeRemoteTmux) {
				f.screens["%1"] = blank
				f.sgrCaptures = tc.sgr
				f.failCapture = tc.fail
			})
			rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, req)
			if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "tmux" {
				t.Errorf("%s, %s: got %d %s, want 502 tmux", tc.name, reqName, rec.Code, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), "nothing was pressed") {
				t.Errorf("%s, %s: body %s, want it to say nothing was pressed", tc.name, reqName, rec.Body)
			}
			if got := ft.log(); len(got) != 0 {
				t.Errorf("%s, %s: wrote %q, want nothing", tc.name, reqName, got)
			}
		}
	}
}

// A digit for a session published as Blocked (any reason) is refused from
// the state alone, offered or not: nothing is pressed and the pane is not
// read.
func TestRemoteKeyDigitRefusedWhenBlocked(t *testing.T) {
	for _, state := range []string{"Blocked:account", "Blocked:something-new"} {
		s := blockedSession()
		s.State = state
		_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
		ft.sgrCaptures = true
		ft.screens["%1"] = readFixture(t, "dialog_account.txt")
		for name, req := range map[string]remoteKeyReq{
			"no offer":     {Name: "a", Episode: webRemoteEpisode(s), Key: "1"},
			"labelled":     {Name: "a", Episode: webRemoteEpisode(s), Key: "1", Label: "Large", Question: new("Which size do you want?")},
			"unrecognised": {Name: "a", Episode: webRemoteEpisode(s), Key: "1", Question: new("")},
		} {
			rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, req)
			if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
				t.Errorf("%s, %s: got %d %s, want 409 blocked", state, name, rec.Code, rec.Body)
			}
		}
		if got, read := ft.log(), ft.captured(); len(got) != 0 || len(read) != 0 {
			t.Errorf("%s: wrote %q, captured %q, want neither", state, got, read)
		}
	}
}

// The page's half of the question contract: doKey passes the offer's
// question through as given, so the "" offeredQuestion gives for an
// unrecognised dialog reaches the lobby instead of being dropped; an offer
// with no question sends none. Digit offers carry the question the page
// parsed from the dialog (dialogFocusQuestion), not the focus block's
// raw text, which moves with the cursor. The reply chips are marked stale
// when the question differs from the one asked, unless the page sees a
// dialog it can't read (then only the key chips go), and a question-less
// draft holding key chips is stale once no dialog is in focus.
func TestRemotePageSendsKeyQuestion(t *testing.T) {
	page := string(webRemoteHTML)
	for _, want := range []string{
		"question: offer ? offer.question : undefined",
		// A key chip always carries an offer, so its digit is checked too.
		"offer = { label, question: question || offeredQuestion(fc) };",
		// A key chip whose question no longer matches the dialog is dropped.
		"if ((question || '') !== dialogFocusQuestion(fc)) return null;",
		// Labelled and bare digit buttons both carry the parsed question.
		"{ label: o.label, question: offeredQuestion(fc) }",
		"undefined, { question: offeredQuestion(fc) }",
		// An unrecognised dialog offers "", a recognised one its parsed
		// question, and an unreadable one none at all.
		"function offeredQuestion(fc)",
		"fc && fc.kind === 'dialog' ? '' : dialogFocusQuestion(fc) || undefined",
		"Can’t read the question right now; key picks hidden.",
		"if (d && !rows.length)",
		"const unread = asked !== '' && now === '' && !!fc && fc.kind === 'dialog';",
		"const noDialog = !fc || fc.kind === 'message';",
		// A question-less draft with key chips was written for an
		// (unrecognised) dialog, so it is stale once no dialog is in focus.
		"const draftedForDialog = asked === '' && sg.items.some(it => it.key);",
		"const stale = (asked !== now && !unread) || (draftedForDialog && noDialog);",
		// With the question closed the note promises no redraft.
		"noDialog ? 'The question these were for has closed.' : 'These suggestions were for an earlier question.'",
		// A key chip drafted with no question is dropped once no dialog is in focus.
		"if (!question && (!fc || fc.kind === 'message')) return null;",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("webremote.html has no %s", want)
		}
	}
	for _, gone := range []string{
		"question: fc.text",            // the focus block's raw text as a key's question
		"if (label || question) offer", // a chip with neither sending no offer
	} {
		if strings.Contains(page, gone) {
			t.Errorf("webremote.html still has %s", gone)
		}
	}
}

// keyOfferMismatch is what stops a labelled button for question 1 from
// pressing its digit into question 2 of the same dialog (same episode),
// including when both questions offer the same labels.
func TestKeyOfferMismatch(t *testing.T) {
	const q1Text = "Which size do you want?"
	q1 := readFixture(t, "dialog_ask_two_questions.txt")
	q2 := strings.NewReplacer(q1Text, "Which shape do you want?",
		"1. Small", "1. Round", "Small size", "Round shape",
		"2. Large", "2. Square", "Large size", "Square shape").Replace(q1)
	// The next question offers the very same labels.
	q2same := strings.Replace(q1, q1Text, "Which size for the second one?", 1)
	for _, tc := range []struct {
		name     string
		screen   string
		n        int
		label    string
		question *string
		want     bool
	}{
		{"same question and row", q1, 2, "Large", new(q1Text), true},
		{"label only", q1, 2, "Large", nil, true},
		{"moved on", q2, 2, "Large", new(q1Text), false},
		{"moved on, label only", q2, 2, "Large", nil, false},
		{"same labels, next question", q2same, 2, "Large", new(q1Text), false},
		{"no such row", q1, 7, "Large", new(q1Text), false},
		{"question only (bare key)", q1, 2, "", new(q1Text), true},
		{"question only, next question", q2same, 2, "", new(q1Text), false},
		{"free-text row", q1, 3, "Type something.", new(q1Text), false},
		{"no dialog", "no dialog here\n", 1, "Large", nil, false},
		{"no dialog, unrecognised question", "no dialog here\n", 1, "", new(""), false},
		// "" is what the page sends from an unrecognised dialog: it still
		// passes over one (the cursor moved, or nothing changed), but not
		// once the screen asks a recognised question it never showed.
		{"unrecognised, still unrecognised", unknownDialogScreen(1), 2, "", new(""), true},
		{"unrecognised, now a question", q1, 2, "", new(""), false},
	} {
		why := keyOfferMismatch(tc.screen, tc.n, tc.label, tc.question)
		if got := why == ""; got != tc.want {
			t.Errorf("%s: mismatch %q, want match %v", tc.name, why, tc.want)
		}
	}
}

// What the page shows and what the lobby re-reads must agree, or every
// labelled key is refused: for each recorded dialog (and an ask whose
// question runs past remoteFocusRunes), every button the page would draw,
// sent back with the focus text as its question, passes keyOfferMismatch, and
// the question recorded with suggestions (dialogQuestion) is that same text.
func TestKeyOfferRoundTrip(t *testing.T) {
	screens := map[string]string{}
	for _, name := range []string{"dialog_ask_single_ansi.txt", "dialog_ask_multi_ansi.txt", "dialog_ask_two_questions_ansi.txt",
		"dialog_permit_bash_ansi.txt", "dialog_permit_edit_ansi.txt", "dialog_plan_ansi.txt"} {
		screens[name] = readFixture(t, name)
	}
	screens["long question"] = strings.Replace(readFixture(t, "dialog_ask_single.txt"),
		"Which colour do you choose?", strings.Repeat("Which colour, really, ", 50)+"do you choose?", 1)
	for name, raw := range screens {
		for _, vim := range []bool{false, true} {
			full, _, _ := remoteScreenFrom(raw, vim)
			f := buildRemoteFocus(full, "")
			if f == nil || f.Kind == "message" || f.Text == "" {
				t.Fatalf("%s: focus = %+v, want a dialog with a question", name, f)
			}
			if q := dialogQuestion(full); q != f.Text {
				t.Errorf("%s: dialogQuestion %q differs from the focus text %q", name, q, f.Text)
			}
			plain := remoteScreenText(raw, remoteScreenLines)
			for _, o := range f.Options {
				if o.Free {
					continue
				}
				if why := keyOfferMismatch(plain, o.N, o.Label, &f.Text); why != "" {
					t.Errorf("%s (vim %v): option %d %q refused: %s", name, vim, o.N, o.Label, why)
				}
			}
		}
	}
	// The long question really was cut, so the round trip above covered it.
	if n := len([]rune(dialogQuestion(screens["long question"]))); n > remoteFocusRunes || n < remoteFocusRunes-10 {
		t.Errorf("long question: %d runes, want it cut at remoteFocusRunes (%d)", n, remoteFocusRunes)
	}
}

// An unrecognised dialog has no question: its block moves with the cursor,
// which must neither redraft suggestions nor refuse a bare digit.
func TestUnknownDialogHasNoQuestion(t *testing.T) {
	at := unknownDialogScreen
	for i := range 3 {
		screen := at(i)
		if f := buildRemoteFocus(screen, ""); f == nil || f.Kind != "dialog" {
			t.Fatalf("cursor %d: focus = %+v, want an unrecognised dialog", i, f)
		}
		if q := dialogQuestion(screen); q != "" {
			t.Errorf("cursor %d: dialogQuestion = %q, want none", i, q)
		}
		if why := keyOfferMismatch(screen, 2, "", new(dialogQuestion(at(0)))); why != "" {
			t.Errorf("cursor %d: bare key refused: %s", i, why)
		}
	}
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "Sonnet", Key: "2"}}}
	c := newRemoteSuggestions(gen)
	s := idleSession()
	c.ensureScreen(s, nil, at(0), dialogQuestion(at(0)))
	waitFor(t, "the draft", func() bool { return c.get(s).Status == suggestStatusReady })
	c.ensureScreen(s, nil, at(1), dialogQuestion(at(1)))
	if st := c.get(s).Status; st != suggestStatusReady || gen.count() != 1 {
		t.Fatalf("a cursor move redrafted: status %q, %d calls", st, gen.count())
	}
}

// The session view and the prefetch both record the question their screen
// asks, so the page shows the chips (question == focus text) and opening a
// prefetched session doesn't redraft it.
func TestSessionAndPrefetchRecordQuestion(t *testing.T) {
	s := idleSession()
	s.State = "Asking"
	next := swSession{Name: "b", State: "Asking", Since: rt0.Add(time.Minute), ClaudePane: "%2", Context: -1}
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "Large", Key: "2"}}}
	r, ft, h := newTestRemote(t, testFleet(s, next), gen)
	screen := readFixture(t, "dialog_ask_two_questions_ansi.txt")
	ft.screens["%1"] = screen
	ft.screens["%2"] = screen

	v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if v.Focus == nil || v.Focus.Text == "" {
		t.Fatalf("focus = %+v", v.Focus)
	}
	waitFor(t, "drafts for a and the prefetch of b", func() bool {
		return r.suggest.get(s).Status == suggestStatusReady && r.suggest.get(next).Status == suggestStatusReady
	})
	if q := r.suggest.get(s).Question; q != v.Focus.Text {
		t.Errorf("session question %q, want the focus text %q", q, v.Focus.Text)
	}
	if q := r.suggest.get(next).Question; q != v.Focus.Text {
		t.Errorf("prefetch question %q, want %q", q, v.Focus.Text)
	}
	vb := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=b", testRemoteToken, nil))
	if vb.Suggestions.Status != suggestStatusReady || vb.Suggestions.Question != vb.Focus.Text {
		t.Fatalf("opening the prefetched session: %+v (focus %q)", vb.Suggestions, vb.Focus.Text)
	}
	if n := gen.count(); n != 2 {
		t.Errorf("%d calls, want 2: opening a prefetched session must not redraft it", n)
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
