package main

import (
	"encoding/json"
	"errors"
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

// handleSession's suggestWaiting gate and ensureSig's guard both stop the
// billed call; the direct calls below exercise the second. Viewing a Blocked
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
	// Past handleSession's gate, straight at ensureSig's guard (the view
	// itself calls only ensureScreen): a call would start in a goroutine, so
	// give one the chance to land before counting.
	r.suggest.ensureScreen(s, r.replies, "screen", "")
	r.suggest.ensureSig(s, r.replies, func() string { return "screen" }, "", "")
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

// Being Blocked stops this session's drafting, not the walk down the queue:
// the next stop's replies are still drafted while this one is read.
func TestRemoteBlockedSessionViewPrefetchesNext(t *testing.T) {
	a := blockedSession()
	b := idleSession()
	b.Name, b.ClaudePane = "b", "%2"
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "x", Text: "do x"}}}
	r, ft, h := newTestRemote(t, testFleet(a, b), gen)
	ft.screens["%1"] = readFixture(t, "dialog_account.txt")
	ft.screens["%2"] = idleScreen("")
	remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil)
	waitFor(t, "b's prefetched draft", func() bool { return r.suggest.get(b).Status == suggestStatusReady })
	if n := gen.count(); n != 1 {
		t.Errorf("the suggester was called %d times, want once (for b)", n)
	}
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
	ft.sgrCaptures = true // the checks must read the pane without escapes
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
	// With no pane to read, the published state alone refuses it: "blocked",
	// not target's "nopane", and no capture is attempted.
	noPane := blockedSession()
	noPane.ClaudePane = ""
	_, nft, nh := newTestRemote(t, testFleet(noPane), &fakeSuggester{})
	for _, episode := range []string{webRemoteEpisode(noPane), ""} {
		rec := remoteDo(t, nh, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: episode, Key: "Escape"})
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
			t.Errorf("Escape, no pane (episode %q): got %d %s, want 409 blocked", episode, rec.Code, rec.Body)
		}
	}
	if got, read := nft.log(), nft.captured(); len(got) != 0 || len(read) != 0 {
		t.Errorf("Escape, no pane: wrote %q, captured %q, want neither", got, read)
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

// The Escape refusal is confirmed on the pane, like the send refusal: a
// session published as Blocked whose pane shows no such dialog (a detection
// false positive) keeps its Interrupt, and one whose pane cannot be read
// stays refused.
func TestRemoteBlockedEscapeConfirmsOnPane(t *testing.T) {
	s := blockedSession()
	_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = idleScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Key: "Escape"})
	if rec.Code != http.StatusOK {
		t.Fatalf("false positive: got %d %s, want the Escape sent", rec.Code, rec.Body)
	}
	if got, want := ft.eventLog(), []string{"capture %1", "keys %1 Escape"}; !slices.Equal(got, want) {
		t.Errorf("false positive: events = %q, want %q", got, want)
	}

	_, ft, h = newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.failCapture = true
	rec = remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Key: "Escape"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Errorf("failed capture: got %d %s, want 409 blocked", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("failed capture: wrote %q", got)
	}
}

// Before the head notices the dialog the session still publishes whatever it
// last saw: Thinking, Idle, a tool call, or a question the account dialog has
// since replaced (Asking, Awaiting). An Esc then would exit Claude Code, so
// the pane is read first, whatever the state says.
func TestRemoteEscapeRefusedBeforeDetection(t *testing.T) {
	for _, state := range []string{"Thinking", "Idle", "Asking", "Awaiting", "Tool:Bash"} {
		for _, name := range []string{"dialog_account.txt", "dialog_account_org.txt", "dialog_account_using.txt"} {
			s := idleSession()
			s.State = state
			_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
			ft.sgrCaptures = true // the check must read the pane without escapes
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

// The Answer card of a session still published as Asking or Awaiting offers
// Enter, and on the account dialog that has replaced its question Enter
// confirms the selected row, by default "Exit Claude Code". The pane is read
// before the key.
func TestRemoteEnterBeforeDetection(t *testing.T) {
	enter := func(s swSession, ft *fakeRemoteTmux, h http.Handler) (int, string) {
		rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "Enter"})
		code := ""
		if rec.Code != http.StatusOK {
			code = remoteCode(t, rec)
		}
		return rec.Code, code
	}
	for _, state := range []string{"Asking", "Awaiting"} {
		s := idleSession()
		s.State = state
		for _, name := range []string{"dialog_account.txt", "dialog_account_org.txt", "dialog_account_using.txt"} {
			_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
			ft.sgrCaptures = true // the check must read the pane without escapes
			ft.screens["%1"] = readFixture(t, name)
			if status, code := enter(s, ft, h); status != http.StatusConflict || code != "blocked" {
				t.Errorf("%s over %s: got %d %s, want 409 blocked", state, name, status, code)
			}
			if got := ft.log(); len(got) != 0 {
				t.Errorf("%s over %s: Enter was sent: %q", state, name, got)
			}
		}

		// A read that fails presses nothing: Enter interrupts nothing.
		_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
		ft.failCapture = true
		if status, code := enter(s, ft, h); status != http.StatusBadGateway || code != "tmux" {
			t.Errorf("%s, failed read: got %d %s, want 502 tmux", state, status, code)
		}
		if got := ft.log(); len(got) != 0 {
			t.Errorf("%s, failed read: wrote %q, want nothing", state, got)
		}
	}

	// Control: Enter on an ordinary permission dialog still lands, after the
	// read.
	s := idleSession()
	s.State = "Awaiting"
	_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = readFixture(t, "dialog_permit_bash.txt")
	if status, code := enter(s, ft, h); status != http.StatusOK {
		t.Errorf("permission dialog: got %d %s, want 200", status, code)
	}
	if got, want := ft.eventLog(), []string{"capture %1", "keys %1 Enter"}; !slices.Equal(got, want) {
		t.Errorf("permission dialog: events = %q, want %q", got, want)
	}

	// Control: published as Blocked with the dialog on the pane, Enter
	// answers the dialog, after the read.
	b := blockedSession()
	_, ft, h = newTestRemote(t, testFleet(b), &fakeSuggester{})
	ft.sgrCaptures = true // the check must read the pane without escapes
	ft.screens["%1"] = readFixture(t, "dialog_account.txt")
	if status, code := enter(b, ft, h); status != http.StatusOK {
		t.Errorf("Blocked:account: got %d %s, want 200", status, code)
	}
	if got, want := ft.eventLog(), []string{"capture %1", "keys %1 Enter"}; !slices.Equal(got, want) {
		t.Errorf("Blocked:account: events = %q, want %q", got, want)
	}
}

// Enter from the blocked card exists to answer the account dialog, so it is
// confirmed on the pane: with the dialog answered at the desk (or never
// there), the Enter would submit whatever is in the prompt. It answers
// "moved", which the page takes as a stale view and re-reads. A pane that
// cannot be read, or reads blank, gets no Enter either.
func TestRemoteBlockedEnterConfirmsOnPane(t *testing.T) {
	s := blockedSession()
	enter := func(h http.Handler) (int, string) {
		rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "Enter"})
		return rec.Code, remoteCode(t, rec)
	}

	_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = idleScreen("a draft typed at the desk")
	if status, code := enter(h); status != http.StatusConflict || code != "moved" {
		t.Errorf("draft in the prompt: got %d %s, want 409 moved", status, code)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("draft in the prompt: wrote %q, want nothing pressed", got)
	}
	if got, want := ft.captured(), []string{"%1"}; !slices.Equal(got, want) {
		t.Errorf("draft in the prompt: captured %q, want %q", got, want)
	}

	_, ft, h = newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.failCapture = true
	if status, code := enter(h); status != http.StatusBadGateway || code != "tmux" {
		t.Errorf("failed capture: got %d %s, want 502 tmux", status, code)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("failed capture: wrote %q, want nothing pressed", got)
	}

	_, ft, h = newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = "\n  \n\n"
	if status, code := enter(h); status != http.StatusBadGateway || code != "tmux" {
		t.Errorf("blank capture: got %d %s, want 502 tmux", status, code)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("blank capture: wrote %q, want nothing pressed", got)
	}

	// The page re-reads on "moved".
	if !strings.Contains(string(webRemoteHTML), "if (e.code === 'moved') { pollQueue(); pollDetail(); }") {
		t.Error("webremote.html's doKey does not re-read on moved")
	}
}

// The pane is asked about the account dialog only, so it overrules only
// Blocked:account. Any other published reason stands: over an ordinary prompt
// a send, Escape and Enter are all refused, unread, and nothing is pressed.
// Like Blocked:account, it leaves the arrows alone.
func TestRemoteBlockedOtherReasonStands(t *testing.T) {
	s := blockedSession()
	s.State = "Blocked:other"
	ep := webRemoteEpisode(s)
	_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.screens["%1"] = idleScreen("")

	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken, remoteSendReq{Name: "a", Episode: ep, Text: "continue"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Errorf("send: got %d %s, want 409 blocked", rec.Code, rec.Body)
	}
	for _, req := range []remoteKeyReq{
		{Name: "a", Key: "Escape"},
		{Name: "a", Episode: ep, Key: "Escape"},
		{Name: "a", Episode: ep, Key: "Enter"},
	} {
		rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, req)
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
			t.Errorf("%s (episode %q): got %d %s, want 409 blocked", req.Key, req.Episode, rec.Code, rec.Body)
		}
		var e remoteErrorBody
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		if !strings.Contains(e.Message, blockedWhy("other")) || strings.Contains(e.Message, "Claude Code") {
			t.Errorf("%s: message %q, want %q and no claim about the account dialog", req.Key, e.Message, blockedWhy("other"))
		}
	}
	if got, read := ft.log(), ft.captured(); len(got) != 0 || len(read) != 0 {
		t.Errorf("wrote %q, captured %q, want neither", got, read)
	}

	rec = remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: ep, Key: "Down"})
	if rec.Code != http.StatusOK {
		t.Errorf("Down: got %d %s, want 200", rec.Code, rec.Body)
	}
	if got, want := ft.log(), []string{"keys %1 Down"}; !slices.Equal(got, want) {
		t.Errorf("Down: writes = %q, want %q", got, want)
	}
}

// A blank capture is not proof the account dialog is gone (or absent): each
// check handles it as it handles a capture that failed.
func TestRemoteBlankCaptureIsUnread(t *testing.T) {
	const blank = "\n   \n\n"
	b := blockedSession()

	// Published Blocked: the send and the Escape stay refused.
	_, ft, h := newTestRemote(t, testFleet(b), &fakeSuggester{})
	ft.screens["%1"] = blank
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken, remoteSendReq{Name: "a", Episode: webRemoteEpisode(b), Text: "continue"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Errorf("send, Blocked: got %d %s, want 409 blocked", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "can't be read now") {
		t.Errorf("send, Blocked: body %s, want the unread-screen refusal", rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Key: "Escape"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Errorf("Escape, Blocked: got %d %s, want 409 blocked", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("Blocked: wrote %q, want nothing", got)
	}

	// An -e capture that is blank but for its escapes is blank too.
	_, ft, h = newTestRemote(t, testFleet(b), &fakeSuggester{})
	ft.sgrCaptures = true
	ft.screens["%1"] = blank
	rec = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken, remoteSendReq{Name: "a", Episode: webRemoteEpisode(b), Text: "continue"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Errorf("send, Blocked, coloured blank: got %d %s, want 409 blocked", rec.Code, rec.Body)
	}

	// "Dismiss and send" on a question: no Escape into a pane that reads blank.
	q := idleSession()
	q.State = "Asking"
	_, ft, h = newTestRemote(t, testFleet(q), &fakeSuggester{})
	ft.screens["%1"] = blank
	rec = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(q), Text: "use postgres", Escape: true})
	if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "tmux" {
		t.Errorf("dismiss and send: got %d %s, want 502 tmux", rec.Code, rec.Body)
	}
	// Enter on a question: refused as an unread pane.
	rec = remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: webRemoteEpisode(q), Key: "Enter"})
	if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "tmux" {
		t.Errorf("Enter, Asking: got %d %s, want 502 tmux", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("Asking: wrote %q, want nothing", got)
	}

	// Escape on a session not published Blocked is still sent: the Interrupt
	// survives a check that could not be made.
	th := idleSession()
	th.State = "Thinking"
	_, ft, h = newTestRemote(t, testFleet(th), &fakeSuggester{})
	ft.screens["%1"] = blank
	rec = remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Key: "Escape"})
	if rec.Code != http.StatusOK {
		t.Errorf("Escape, Thinking: got %d %s, want it sent", rec.Code, rec.Body)
	}
	if got, want := ft.log(), []string{"keys %1 Escape"}; !slices.Equal(got, want) {
		t.Errorf("Escape, Thinking: writes = %q, want %q", got, want)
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

	// Only Escape and Enter pay for the extra read.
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
	ft.screens["%1"] = sgrRows(readFixture(t, "dialog_account.txt"))
	rec = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken, remoteSendReq{Name: "a", Episode: ep, Text: "continue"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Errorf("coloured dialog: got %d %s, want 409 blocked", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("coloured dialog: wrote %q", got)
	}

	// A failed read keeps the refusal, but does not send the user to answer a
	// dialog that may be gone with its pane.
	_, ft, h = newTestRemote(t, testFleet(s), &fakeSuggester{})
	ft.failCapture = true
	rec = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken, remoteSendReq{Name: "a", Episode: ep, Text: "continue"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Errorf("failed capture: got %d %s, want 409 blocked", rec.Code, rec.Body)
	}
	var e remoteErrorBody
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if !strings.Contains(e.Message, "can't be read now; nothing was typed: tmux down") || strings.Contains(e.Message, "answer it") {
		t.Errorf("failed capture: message %q, want it to say the screen can't be read and why, and not to answer the dialog", e.Message)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("failed capture: wrote %q", got)
	}
}

// "Dismiss and send" presses Escape on the published state's word, and that
// word lags the pane: a question replaced by the account dialog still reads
// Asking or Awaiting, and the Escape would exit Claude Code. The pane is read
// before the key.
func TestRemoteSendEscapeRefusedOverAccountDialog(t *testing.T) {
	for _, state := range []string{"Asking", "Awaiting"} {
		for _, name := range []string{"dialog_account.txt", "dialog_account_org.txt", "dialog_account_using.txt"} {
			s := idleSession()
			s.State = state
			_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
			ft.sgrCaptures = true // the check must read the pane without escapes
			ft.screens["%1"] = readFixture(t, name)
			rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
				remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "use postgres", Escape: true})
			if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
				t.Errorf("%s over %s: got %d %s, want 409 blocked", state, name, rec.Code, rec.Body)
			}
			if got := ft.log(); len(got) != 0 {
				t.Errorf("%s over %s: wrote %q, want nothing pressed or typed", state, name, got)
			}
		}

		// Control: an ordinary permission dialog still gets its Escape, after
		// the read.
		s := idleSession()
		s.State = state
		_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
		ft.screens["%1"] = readFixture(t, "dialog_permit_bash.txt")
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "use postgres", Escape: true})
		if rec.Code != http.StatusOK {
			t.Errorf("%s over a permission dialog: got %d %s, want 200", state, rec.Code, rec.Body)
		}
		if got, want := ft.log(), []string{"keys %1 Escape", "type %1 use postgres", "keys %1 Enter"}; !slices.Equal(got, want) {
			t.Errorf("%s over a permission dialog: writes = %q, want %q", state, got, want)
		}
		if got := ft.eventLog(); len(got) < 2 || got[0] != "capture %1" || got[1] != "keys %1 Escape" {
			t.Errorf("%s over a permission dialog: events = %q, want the pane read before the Escape", state, got)
		}

		// A read that fails presses nothing: a send can be retried, an exit
		// cannot be undone.
		_, ft, h = newTestRemote(t, testFleet(s), &fakeSuggester{})
		ft.failCapture = true
		rec = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "use postgres", Escape: true})
		if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "tmux" {
			t.Errorf("%s, failed read: got %d %s, want 502 tmux", state, rec.Code, rec.Body)
		}
		if got := ft.log(); len(got) != 0 {
			t.Errorf("%s, failed read: wrote %q, want nothing", state, got)
		}
	}
}

// failingAfter is the fake tmux with every capture after the first ok ones
// failing: the read before the Escape works, the one after it does not.
type failingAfter struct {
	*fakeRemoteTmux
	ok int
}

func (f *failingAfter) capture(pane string, escapes bool, scrollback int) (string, error) {
	raw, err := f.fakeRemoteTmux.capture(pane, escapes, scrollback)
	if f.ok <= 0 {
		return "", errors.New("tmux down")
	}
	f.ok--
	return raw, err
}

// The read before the Escape does not hide what the Escape did: a capture
// that fails once the dialog is dismissed still answers "partial".
func TestRemoteSendCaptureFailsAfterDismiss(t *testing.T) {
	s := idleSession()
	s.State = "Asking"
	r, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = dialogScreen()
	r.tmux = &failingAfter{fakeRemoteTmux: ft, ok: 1}
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go", Escape: true})
	if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "partial" {
		t.Errorf("got %d %s, want 502 partial", rec.Code, rec.Body)
	}
	if got, want := ft.log(), []string{"keys %1 Escape"}; !slices.Equal(got, want) {
		t.Errorf("writes = %q, want %q (never typed after a failure)", got, want)
	}
}
