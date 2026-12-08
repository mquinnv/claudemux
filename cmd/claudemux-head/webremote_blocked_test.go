package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func blockedSession() swSession {
	s := idleSession()
	s.State = "Blocked:account"
	return s
}

// A Blocked session is waiting and not a dialog, which is also how an idle
// prompt reads: the wire has to say "blocked" itself, or the page offers a
// composer, quick replies and the wrap-up button that are all refused.
func TestRemoteSessionCarriesBlocked(t *testing.T) {
	rs := toRemoteSession(blockedSession(), 1)
	if !rs.Waiting || rs.Dialog {
		t.Errorf("waiting=%v dialog=%v, want waiting and not a dialog", rs.Waiting, rs.Dialog)
	}
	if rs.Blocked != blockedWhy(blockedAccount) || !strings.Contains(rs.Blocked, "account dialog") {
		t.Errorf("blocked = %q, want %q", rs.Blocked, blockedWhy(blockedAccount))
	}
	raw, err := json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"blocked":`) {
		t.Errorf("no blocked key on the wire: %s", raw)
	}
	// An unknown reason still reads as blocked.
	other := blockedSession()
	other.State = "Blocked:something-new"
	if got := toRemoteSession(other, 0).Blocked; got == "" {
		t.Error("a Blocked state with an unknown reason is not marked blocked")
	}
	for _, state := range []string{"Idle", "Asking", "Awaiting", "Thinking", ""} {
		s := idleSession()
		s.State = state
		rs := toRemoteSession(s, 0)
		if rs.Blocked != "" {
			t.Errorf("%q: blocked = %q, want none", state, rs.Blocked)
		}
		raw, _ := json.Marshal(rs)
		if strings.Contains(string(raw), `"blocked"`) {
			t.Errorf("%q: blocked key on the wire: %s", state, raw)
		}
	}
}

// Both lists the page reads (the queue and the session view) carry it.
func TestRemoteBlockedOnQueueAndSessionView(t *testing.T) {
	s := blockedSession()
	_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = readFixture(t, "dialog_account.txt")
	v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if v.Session.Blocked == "" {
		t.Errorf("session view: not marked blocked: %+v", v.Session)
	}
	rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"blocked":`) {
		t.Errorf("queue: got %d, no blocked session in %s", rec.Code, rec.Body)
	}
}

// The page has to act on the field: this pins that it reads it at all, and
// that it has a branch for the lobby's 409.
func TestRemotePageHandlesBlocked(t *testing.T) {
	page := string(webRemoteHTML)
	for _, want := range []string{"ds.blocked", "s.blocked", "e.code === 'blocked'", `id="inputRow"`} {
		if !strings.Contains(page, want) {
			t.Errorf("webremote.html has no %s", want)
		}
	}
}

// ensureSig's guard is what stops the billed model call: viewing a Blocked
// session, screen and all, must never start one.
func TestRemoteBlockedSessionViewDraftsNothing(t *testing.T) {
	s := blockedSession()
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "x", Text: "do x"}}}
	r, ft, h := newTestRemote(t, testFleet(s), gen)
	ft.screens["%1"] = readFixture(t, "dialog_account.txt")
	if !r.suggest.enabled() {
		t.Fatal("suggestions are off in this harness: the test would prove nothing")
	}
	for range 3 {
		v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
		if v.Screen == "" {
			t.Fatal("the session view has no screen")
		}
		if v.Suggestions.Status != suggestStatusOff {
			t.Errorf("suggestions = %+v, want off", v.Suggestions)
		}
	}
	// The same calls the view makes, directly: a call would start in a
	// goroutine, so give one the chance to land before counting.
	r.suggest.ensureScreen(s, r.replies, "screen", "")
	r.suggest.ensure(s, r.replies, func() string { return "screen" })
	time.Sleep(50 * time.Millisecond)
	if n := gen.count(); n != 0 {
		t.Errorf("the suggester was called %d times for a blocked session", n)
	}

	// Control: the same session at an idle prompt does draft.
	idle := idleSession()
	gen2 := &fakeSuggester{out: []remoteSuggestion{{Label: "x", Text: "do x"}}}
	_, ft2, h2 := newTestRemote(t, testFleet(idle), gen2)
	ft2.screens["%1"] = idleScreen("")
	remoteDo(t, h2, "GET", "/api/remote/session?name=a", testRemoteToken, nil)
	waitFor(t, "the idle control to draft", func() bool { return gen2.count() == 1 })
}

// A Blocked session that cannot be read is still one that is never drafted
// for: "off", not an error about replies that were never coming.
func TestRemoteBlockedUnreadableSuggestionsAreOff(t *testing.T) {
	noPane := blockedSession()
	noPane.ClaudePane = ""
	_, _, h := newTestRemote(t, testFleet(noPane), &fakeSuggester{})
	v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if v.Suggestions.Status != suggestStatusOff {
		t.Errorf("no pane: suggestions = %+v, want off", v.Suggestions)
	}

	_, ft, h := newTestRemote(t, testFleet(blockedSession()), &fakeSuggester{})
	ft.failCapture = true
	v = decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if v.ScreenError == "" {
		t.Fatal("the capture did not fail")
	}
	if v.Suggestions.Status != suggestStatusOff {
		t.Errorf("failed capture: suggestions = %+v, want off", v.Suggestions)
	}

	// An idle session in the same spots still reports the error.
	idle := idleSession()
	idle.ClaudePane = ""
	_, _, h = newTestRemote(t, testFleet(idle), &fakeSuggester{})
	v = decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if v.Suggestions.Status != suggestStatusError || v.Suggestions.Error != suggestErrNoPane {
		t.Errorf("idle, no pane: suggestions = %+v, want the no-pane error", v.Suggestions)
	}
}

// Which keys reach a Blocked session: the arrows and Enter answer the
// dialog, Escape (with or without an episode) would exit Claude Code.
func TestRemoteBlockedKeys(t *testing.T) {
	s := blockedSession()
	_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = readFixture(t, "dialog_account.txt")
	ep := webRemoteEpisode(s)
	for _, episode := range []string{ep, ""} {
		rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: episode, Key: "Escape"})
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
			t.Errorf("Escape (episode %q): got %d %s, want 409 blocked", episode, rec.Code, rec.Body)
		}
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("Escape reached a blocked session: %q", got)
	}
	for _, key := range []string{"Up", "Down", "Enter"} {
		rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: ep, Key: key})
		if rec.Code != http.StatusOK {
			t.Errorf("%s: got %d %s, want 200", key, rec.Code, rec.Body)
		}
	}
	if got, want := ft.log(), []string{"keys %1 Up", "keys %1 Down", "keys %1 Enter"}; !slices.Equal(got, want) {
		t.Errorf("keys sent = %q, want %q", got, want)
	}
}

// Before the head notices the dialog the session still publishes Thinking or
// Idle. An Esc then would exit Claude Code, so the pane is read first.
func TestRemoteEscapeRefusedBeforeDetection(t *testing.T) {
	for _, state := range []string{"Thinking", "Idle"} {
		for _, name := range []string{"dialog_account.txt", "dialog_account_org.txt", "dialog_account_using.txt"} {
			s := idleSession()
			s.State = state
			_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
			ft.screens["%1"] = readFixture(t, name)
			for _, episode := range []string{"", webRemoteEpisode(s)} {
				rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: episode, Key: "Escape"})
				if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
					t.Errorf("%s over %s (episode %q): got %d %s, want 409 blocked", state, name, episode, rec.Code, rec.Body)
				}
			}
			if got := ft.log(); len(got) != 0 {
				t.Errorf("%s over %s: Escape was sent: %q", state, name, got)
			}
		}
	}
}

// The guard reads the pane and nothing else: an ordinary Interrupt still
// lands, and so does one whose check could not be made (Esc is the phone's
// only way to stop a turn; see handleKey).
func TestRemoteEscapeStillInterrupts(t *testing.T) {
	s := idleSession()
	s.State = "Thinking"
	_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = idleScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Key: "Escape"})
	if rec.Code != http.StatusOK {
		t.Fatalf("Escape on a busy session: got %d %s", rec.Code, rec.Body)
	}
	if got, want := ft.log(), []string{"keys %1 Escape"}; !slices.Equal(got, want) {
		t.Fatalf("keys sent = %q, want %q", got, want)
	}
	if got, want := ft.eventLog(), []string{"capture %1", "keys %1 Escape"}; !slices.Equal(got, want) {
		t.Errorf("events = %q, want the pane read before the key: %q", got, want)
	}

	_, ft, h = newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.failCapture = true
	rec = remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Key: "Escape"})
	if rec.Code != http.StatusOK {
		t.Fatalf("Escape with a failed check: got %d %s, want it sent", rec.Code, rec.Body)
	}
	if got, want := ft.log(), []string{"keys %1 Escape"}; !slices.Equal(got, want) {
		t.Errorf("keys sent = %q, want %q", got, want)
	}

	// Only Escape pays for the extra read.
	_, ft, h = newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = idleScreen("")
	rec = remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "Down"})
	if rec.Code != http.StatusOK {
		t.Fatalf("Down: got %d %s", rec.Code, rec.Body)
	}
	if got := ft.captured(); len(got) != 0 {
		t.Errorf("Down read the pane: %q", got)
	}
}

// The send refusal is confirmed on the pane: a session published as Blocked
// whose pane shows an ordinary prompt (a detection false positive) is not
// locked out, and one whose pane cannot be read stays refused.
func TestRemoteBlockedSendConfirmsOnPane(t *testing.T) {
	s := blockedSession()
	ep := webRemoteEpisode(s)

	_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = idleScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken, remoteSendReq{Name: "a", Episode: ep, Text: "continue"})
	if rec.Code != http.StatusOK {
		t.Fatalf("false positive: got %d %s, want the send to land", rec.Code, rec.Body)
	}
	if got, want := ft.log(), []string{"type %1 continue", "keys %1 Enter"}; !slices.Equal(got, want) {
		t.Errorf("writes = %q, want %q", got, want)
	}

	// The dialog in an -e capture (colour around every row) is still seen.
	_, ft, h = newTestRemote(t, testFleet(s), &fakeSuggester{})
	var ansiScreen []string
	for _, line := range strings.Split(readFixture(t, "dialog_account.txt"), "\n") {
		ansiScreen = append(ansiScreen, "\x1b[38;5;246m"+line+"\x1b[0m")
	}
	ft.screens["%1"] = strings.Join(ansiScreen, "\n")
	rec = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken, remoteSendReq{Name: "a", Episode: ep, Text: "continue"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Errorf("coloured dialog: got %d %s, want 409 blocked", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("coloured dialog: wrote %q", got)
	}

	_, ft, h = newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.failCapture = true
	rec = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken, remoteSendReq{Name: "a", Episode: ep, Text: "continue"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Errorf("failed capture: got %d %s, want 409 blocked", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("failed capture: wrote %q", got)
	}
}
