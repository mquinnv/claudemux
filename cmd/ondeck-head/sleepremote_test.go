package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The phone remote's sleep, wake, undefer and edit-blocker paths, and the
// status page's SLEEP pill. See
// docs/superpowers/specs/2026-12-09-sleep-deferred-sessions-design.md,
// "The web status page and the phone remote".

func napSession() swSession {
	s := sleeperSession(testSleepRecord("nap", "sid-1"))
	s.FamilyGroup = swGroupDeferred
	return s
}

func TestWebFleetCarriesSleeping(t *testing.T) {
	nap := napSession()
	nap.SleptAt = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC).Unix()
	v := buildWebFleetView(swSnapshot{Sessions: []swSession{idleSession(), nap}}, RateLimits{}, false, nil, rt0, webHeadline{})
	got := v.Sessions[1]
	if !got.Sleeping || got.SleptAt != "2026-12-09T10:00:00Z" || !got.Deferred || got.Group != "deferred" || got.State != "asleep" {
		t.Errorf("sleeper = %+v", got)
	}
	if v.Sessions[0].Sleeping || v.Sessions[0].SleptAt != "" {
		t.Errorf("awake session marked asleep: %+v", v.Sessions[0])
	}
	if v.Counts.Deferred != 1 {
		t.Errorf("counts = %+v, want the sleeper in deferred", v.Counts)
	}
	// The phone's view carries the same two fields.
	rs := toRemoteSession(nap, 0)
	if !rs.Sleeping || rs.SleptAt != "2026-12-09T10:00:00Z" || rs.State != "asleep" || rs.DeferReason != "Ana's review" {
		t.Errorf("remote sleeper = %+v", rs)
	}
}

type sleepCall struct {
	name, reason string
	edit         bool
}

type wakeFnCall struct {
	name, note string
	undefer    bool
}

// installLobbyFns installs recording lobby functions answering err.
func installLobbyFns(r *webRemote, sleepErr, wakeErr error) (*[]sleepCall, *[]wakeFnCall) {
	var sleeps []sleepCall
	var wakes []wakeFnCall
	r.setLobbyFns(
		func(name, reason string, edit bool) error {
			sleeps = append(sleeps, sleepCall{name, reason, edit})
			return sleepErr
		},
		func(name, note string, undefer bool) error {
			wakes = append(wakes, wakeFnCall{name, note, undefer})
			return wakeErr
		})
	return &sleeps, &wakes
}

func TestRemoteSleepCallsTheLobby(t *testing.T) {
	r, ft, h := newTestRemote(t, testFleet(idleSession()), nil)
	sleeps, _ := installLobbyFns(r, nil, nil)
	rec := remoteDo(t, h, "POST", "/api/remote/sleep", testRemoteToken, remoteSleepReq{Name: "a", Reason: "waiting on CI"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != (sleepCall{"a", "waiting on CI", false}) {
		t.Errorf("sleeps = %+v", *sleeps)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("the phone ran tmux itself: %q", got)
	}
}

func TestRemoteSleepBusy409(t *testing.T) {
	busy := idleSession()
	busy.State = "Thinking"
	r, _, h := newTestRemote(t, testFleet(busy), nil)
	sleeps, _ := installLobbyFns(r, nil, nil)
	rec := remoteDo(t, h, "POST", "/api/remote/sleep", testRemoteToken, remoteSleepReq{Name: "a"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "busy" || !strings.Contains(rec.Body.String(), sleepRefusal("Thinking")) {
		t.Errorf("got %d %s, want 409 busy with the refusal", rec.Code, rec.Body)
	}
	if len(*sleeps) != 0 {
		t.Errorf("a busy session reached the lobby: %+v", *sleeps)
	}
	// The lobby's own refusal (its snapshot moved on) maps the same way.
	idle := idleSession()
	r, _, h = newTestRemote(t, testFleet(idle), nil)
	installLobbyFns(r, &remoteLobbyError{code: "busy", msg: sleepRefusal("Thinking")}, nil)
	rec = remoteDo(t, h, "POST", "/api/remote/sleep", testRemoteToken, remoteSleepReq{Name: "a"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "busy" {
		t.Errorf("lobby refusal: got %d %s, want 409 busy", rec.Code, rec.Body)
	}
}

func TestRemoteSleepNoLobby503(t *testing.T) {
	_, _, h := newTestRemote(t, testFleet(idleSession(), napSession()), nil)
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/api/remote/sleep", remoteSleepReq{Name: "a"}},
		{"/api/remote/wake", remoteWakeReq{Name: "nap"}},
		{"/api/remote/defer", remoteDeferReq{Name: "nap", On: true, Reason: "x"}},
	} {
		rec := remoteDo(t, h, "POST", tc.path, testRemoteToken, tc.body)
		if rec.Code != http.StatusServiceUnavailable || remoteCode(t, rec) != "nolobby" {
			t.Errorf("%s: got %d %s, want 503 nolobby", tc.path, rec.Code, rec.Body)
		}
	}
}

func TestRemoteSleepRefusals(t *testing.T) {
	r, _, h := newTestRemote(t, testFleet(idleSession(), napSession()), nil)
	sleeps, wakes := installLobbyFns(r, nil, nil)
	for _, tc := range []struct {
		what, path string
		body       any
		status     int
		code       string
	}{
		{"sleep a gone session", "/api/remote/sleep", remoteSleepReq{Name: "ghost"}, http.StatusNotFound, "gone"},
		{"sleep a sleeper", "/api/remote/sleep", remoteSleepReq{Name: "nap"}, http.StatusConflict, "asleep"},
		{"wake a gone session", "/api/remote/wake", remoteWakeReq{Name: "ghost"}, http.StatusNotFound, "gone"},
		{"wake an awake session", "/api/remote/wake", remoteWakeReq{Name: "a"}, http.StatusConflict, "awake"},
		{"long wake note", "/api/remote/wake", remoteWakeReq{Name: "nap", Note: strings.Repeat("x", remoteDeferReasonMaxRunes+1), Undefer: true}, http.StatusBadRequest, "long"},
		{"control rune in wake note", "/api/remote/wake", remoteWakeReq{Name: "nap", Note: "a\x1bb", Undefer: true}, http.StatusBadRequest, "control"},
		{"undefer a sleeper through defer", "/api/remote/defer", remoteDeferReq{Name: "nap", On: false}, http.StatusConflict, "asleep"},
	} {
		rec := remoteDo(t, h, "POST", tc.path, testRemoteToken, tc.body)
		if rec.Code != tc.status || remoteCode(t, rec) != tc.code {
			t.Errorf("%s: got %d %s, want %d %s", tc.what, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	if len(*sleeps) != 0 || len(*wakes) != 0 {
		t.Errorf("refusals reached the lobby: %+v %+v", *sleeps, *wakes)
	}
}

func TestRemoteSleepRejectsControlRunes(t *testing.T) {
	r, _, h := newTestRemote(t, testFleet(idleSession()), nil)
	sleeps, _ := installLobbyFns(r, nil, nil)
	rec := remoteDo(t, h, "POST", "/api/remote/sleep", testRemoteToken, remoteSleepReq{Name: "a", Reason: "x\x03y"})
	if rec.Code != http.StatusBadRequest || remoteCode(t, rec) != "control" {
		t.Errorf("got %d %s, want 400 control", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/sleep", testRemoteToken, remoteSleepReq{Name: "a", Reason: strings.Repeat("y", remoteDeferReasonMaxRunes+1)})
	if rec.Code != http.StatusBadRequest || remoteCode(t, rec) != "long" {
		t.Errorf("got %d %s, want 400 long", rec.Code, rec.Body)
	}
	if len(*sleeps) != 0 {
		t.Errorf("a bad reason reached the lobby: %+v", *sleeps)
	}
}

func TestRemoteWakeWithNote(t *testing.T) {
	r, _, h := newTestRemote(t, testFleet(napSession()), nil)
	_, wakes := installLobbyFns(r, nil, nil)
	rec := remoteDo(t, h, "POST", "/api/remote/wake", testRemoteToken, remoteWakeReq{Name: "nap", Note: "Ana approved", Undefer: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/wake", testRemoteToken, remoteWakeReq{Name: "nap"})
	if rec.Code != http.StatusOK {
		t.Fatalf("plain wake: got %d %s", rec.Code, rec.Body)
	}
	want := []wakeFnCall{{"nap", "Ana approved", true}, {"nap", "", false}}
	if len(*wakes) != 2 || (*wakes)[0] != want[0] || (*wakes)[1] != want[1] {
		t.Errorf("wakes = %+v, want %+v", *wakes, want)
	}
}

func TestRemoteWakeLaunchFail502(t *testing.T) {
	r, _, h := newTestRemote(t, testFleet(napSession()), nil)
	installLobbyFns(r, nil, &remoteLobbyError{code: "launch", msg: "claudemux: no such dir"})
	rec := remoteDo(t, h, "POST", "/api/remote/wake", testRemoteToken, remoteWakeReq{Name: "nap"})
	if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "launch" || !strings.Contains(rec.Body.String(), "no such dir") {
		t.Errorf("got %d %s, want 502 launch with the launcher's line", rec.Code, rec.Body)
	}
	// The lobby not answering in time is a 504, not a hang.
	installLobbyFns(r, nil, &remoteLobbyError{code: "timeout", msg: "the lobby did not finish waking nap in time"})
	rec = remoteDo(t, h, "POST", "/api/remote/wake", testRemoteToken, remoteWakeReq{Name: "nap"})
	if rec.Code != http.StatusGatewayTimeout || remoteCode(t, rec) != "timeout" {
		t.Errorf("got %d %s, want 504 timeout", rec.Code, rec.Body)
	}
}

func TestRemoteDeferEditsSleeper(t *testing.T) {
	r, ft, h := newTestRemote(t, testFleet(napSession()), nil)
	sleeps, wakes := installLobbyFns(r, nil, nil)
	rec := remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "nap", On: true, Reason: "now on Bo"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != (sleepCall{"nap", "now on Bo", true}) {
		t.Errorf("sleeps = %+v, want one edit", *sleeps)
	}
	if len(*wakes) != 0 || len(ft.log()) != 0 {
		t.Errorf("an edit woke it or ran tmux: %+v %q", *wakes, ft.log())
	}
}

// Nothing pane-addressed runs against a sleeper: it has no pane.
func TestRemoteSleeperHasNoPanePaths(t *testing.T) {
	nap := napSession()
	ep := webRemoteEpisode(nap)
	_, ft, h := newTestRemote(t, testFleet(nap), &fakeSuggester{})
	for _, tc := range []struct {
		what, path string
		body       any
	}{
		{"send", "/api/remote/send", remoteSendReq{Name: "nap", Episode: ep, Text: "hi"}},
		{"key", "/api/remote/key", remoteKeyReq{Name: "nap", Episode: ep, Key: "1"}},
		{"Escape", "/api/remote/key", remoteKeyReq{Name: "nap", Key: "Escape"}},
	} {
		rec := remoteDo(t, h, "POST", tc.path, testRemoteToken, tc.body)
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "asleep" || !strings.Contains(rec.Body.String(), "nap is asleep") {
			t.Errorf("%s: got %d %s, want 409 asleep", tc.what, rec.Code, rec.Body)
		}
	}
	v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=nap", testRemoteToken, nil))
	if !v.Session.Sleeping || v.Screen != "" || v.ScreenError != "" || v.Session.Summary == "" {
		t.Errorf("sleeper view = %+v", v)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("tmux writes %q", got)
	}
	if got := ft.captured(); len(got) != 0 {
		t.Errorf("tmux captures %q", got)
	}
}

func TestRemoteSleepViaTimesOut(t *testing.T) {
	sleep := remoteSleepVia(func(tea.Msg) {}, 10*time.Millisecond)
	var le *remoteLobbyError
	if err := sleep("a", "", false); !errors.As(err, &le) || le.code != "timeout" {
		t.Errorf("sleep = %v, want a timeout", err)
	}
	wake := remoteWakeVia(func(tea.Msg) {}, 10*time.Millisecond)
	if err := wake("nap", "", false); !errors.As(err, &le) || le.code != "timeout" {
		t.Errorf("wake = %v, want a timeout", err)
	}
	// A message that is answered carries its fields through.
	var got remoteWakeMsg
	wake = remoteWakeVia(func(m tea.Msg) { got = m.(remoteWakeMsg); got.done <- nil }, time.Second)
	if err := wake("nap", "done", true); err != nil || got.name != "nap" || got.note != "done" || !got.undefer {
		t.Errorf("wake = %v, msg %+v", err, got)
	}
}

// ---- the lobby's side ----

func lobbyDone(t *testing.T, ch chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	default:
		t.Fatal("done was not answered")
		return nil
	}
}

func lobbyCode(err error) string {
	var le *remoteLobbyError
	if errors.As(err, &le) {
		return le.code
	}
	return ""
}

func TestLobbyRemoteSleepGoesThroughTheGate(t *testing.T) {
	var slept []swSession
	old := swSleepSessionCmd
	swSleepSessionCmd = func(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
		slept = append(slept, sess)
		return func() tea.Msg { return sleptMsg{name: sess.Name} }
	}
	defer func() { swSleepSessionCmd = old }()

	// web is Thinking: refused with the gate's text, nothing slept.
	done := make(chan error, 1)
	_, cmd := swTestModel().Update(remoteSleepMsg{name: "web", done: done})
	if err := lobbyDone(t, done); lobbyCode(err) != "busy" || err.Error() != sleepRefusal("Thinking") || cmd != nil {
		t.Errorf("busy: err %v, cmd %v", err, cmd != nil)
	}
	done = make(chan error, 1)
	swTestModel().Update(remoteSleepMsg{name: "ghost", done: done})
	if err := lobbyDone(t, done); lobbyCode(err) != "gone" {
		t.Errorf("gone: %v", err)
	}
	done = make(chan error, 1)
	swSleeperModel().Update(remoteSleepMsg{name: "nap", done: done})
	if err := lobbyDone(t, done); lobbyCode(err) != "asleep" {
		t.Errorf("asleep: %v", err)
	}

	// api is Idle: slept, and done answers once the sleep returns.
	done = make(chan error, 1)
	_, cmd = swTestModel().Update(remoteSleepMsg{name: "api", reason: "on CI", done: done})
	if cmd == nil {
		t.Fatal("no sleep command")
	}
	select {
	case err := <-done:
		t.Fatalf("done answered before the sleep ran: %v", err)
	default:
	}
	if msg := cmd(); msg != (sleptMsg{name: "api"}) {
		t.Errorf("the lobby must still see the result: %#v", msg)
	}
	if err := lobbyDone(t, done); err != nil || len(slept) != 1 || slept[0].Name != "api" {
		t.Errorf("err %v slept %+v", err, slept)
	}

	// A failed sleep is reported.
	swSleepSessionCmd = func(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
		return func() tea.Msg { return sleepFailedMsg{name: sess.Name, err: errors.New("no session record yet")} }
	}
	done = make(chan error, 1)
	_, cmd = swTestModel().Update(remoteSleepMsg{name: "api", done: done})
	cmd()
	if err := lobbyDone(t, done); lobbyCode(err) != "sleep" || !strings.Contains(err.Error(), "no session record") {
		t.Errorf("failed sleep: %v", err)
	}
}

func TestLobbyRemoteEditRewritesTheRecord(t *testing.T) {
	calls := recordWakes(t)
	dir := t.TempDir()
	old := sleepDirFn
	sleepDirFn = func() string { return dir }
	defer func() { sleepDirFn = old }()
	m := swSleeperModel()
	if err := writeSleepRecord(dir, m.sleepers["nap"]); err != nil {
		t.Fatal(err)
	}
	m.snap.Sessions[0].Created = 42 // api, so naming it links
	done := make(chan error, 1)
	next, _ := m.Update(remoteSleepMsg{name: "nap", reason: "api", edit: true, done: done})
	if err := lobbyDone(t, done); err != nil {
		t.Fatal(err)
	}
	recs := readSleepRecords(dir)
	if len(recs) != 1 || recs[0].DeferReason != "api" || recs[0].DeferOn != "api" || recs[0].DeferOnCreated != "42" || len(*calls) != 0 {
		t.Errorf("record = %+v, wakes %+v", recs, *calls)
	}
	if s, _ := next.(swModel).snap.session("nap"); s.DeferReason != "api" {
		t.Errorf("row not updated: %q", s.DeferReason)
	}
	// An edit of an awake session is refused, not written.
	done = make(chan error, 1)
	m.Update(remoteSleepMsg{name: "api", reason: "x", edit: true, done: done})
	if err := lobbyDone(t, done); lobbyCode(err) != "awake" {
		t.Errorf("awake edit: %v", err)
	}
}

func TestLobbyRemoteWake(t *testing.T) {
	calls := recordWakes(t)
	done := make(chan error, 1)
	next, cmd := swSleeperModel().Update(remoteWakeMsg{name: "nap", note: "Ana approved", undefer: true, done: done})
	if cmd == nil || len(*calls) != 1 {
		t.Fatalf("no wake: %+v", *calls)
	}
	c := (*calls)[0]
	if c.then != wakeUndefer || c.note != undeferMessage("Ana's review", "Ana approved") {
		t.Errorf("wake = %+v", c)
	}
	select {
	case err := <-done:
		t.Fatalf("answered before the wake landed: %v", err)
	default:
	}
	m := next.(swModel)
	// A second plain wake while the first is in flight joins it.
	done2 := make(chan error, 1)
	next, _ = m.Update(remoteWakeMsg{name: "nap", done: done2})
	m = next.(swModel)
	if len(*calls) != 1 {
		t.Errorf("a second wake launched: %+v", *calls)
	}
	// An undefer can't join one (its note would be lost).
	done3 := make(chan error, 1)
	next, _ = m.Update(remoteWakeMsg{name: "nap", note: "x", undefer: true, done: done3})
	m = next.(swModel)
	if err := lobbyDone(t, done3); lobbyCode(err) != "waking" {
		t.Errorf("undefer during a wake: %v", err)
	}
	m.Update(swWokeMsg{name: "nap", then: wakeUndefer, note: c.note})
	if err := lobbyDone(t, done); err != nil {
		t.Errorf("first: %v", err)
	}
	if err := lobbyDone(t, done2); err != nil {
		t.Errorf("joined: %v", err)
	}

	// A launch failure reaches done; a live failure does not fail it.
	done = make(chan error, 1)
	next, _ = swSleeperModel().Update(remoteWakeMsg{name: "nap", done: done})
	next.(swModel).Update(swWokeMsg{name: "nap", then: wakeStay, err: errors.New("no such dir")})
	if err := lobbyDone(t, done); lobbyCode(err) != "launch" || !strings.Contains(err.Error(), "no such dir") {
		t.Errorf("launch failure: %v", err)
	}
	done = make(chan error, 1)
	next, _ = swSleeperModel().Update(remoteWakeMsg{name: "nap", done: done})
	next.(swModel).Update(swWokeMsg{name: "nap", then: wakeStay, err: errors.New("woke, but x"), live: true})
	if err := lobbyDone(t, done); err != nil {
		t.Errorf("live failure: %v", err)
	}
}

// The phone's plain Wake leaves the session deferred and the desk where it
// is: no switch, no pending undefer.
func TestLobbyRemotePlainWakeStays(t *testing.T) {
	calls := recordWakes(t)
	done := make(chan error, 1)
	next, _ := swSleeperModel().Update(remoteWakeMsg{name: "nap", done: done})
	if len(*calls) != 1 || (*calls)[0].then != wakeStay || (*calls)[0].note != "" {
		t.Fatalf("wake = %+v", *calls)
	}
	after, cmd := next.(swModel).Update(swWokeMsg{name: "nap", then: wakeStay})
	if cmd != nil || len(after.(swModel).pendingWake) != 0 {
		t.Errorf("a plain wake switched or queued an undefer: cmd %v pending %v", cmd != nil, after.(swModel).pendingWake)
	}
}

func TestLobbyRemoteWakeRefusals(t *testing.T) {
	recordWakes(t)
	for _, tc := range []struct {
		name, code string
		setup      func(*swModel)
	}{
		{"ghost", "gone", nil},
		{"api", "awake", nil},
		{"nap", "collision", func(m *swModel) { delete(m.sleepers, "nap"); m.sleepCollisions = []string{"nap"} }},
	} {
		m := swSleeperModel()
		if tc.setup != nil {
			tc.setup(&m)
		}
		done := make(chan error, 1)
		m.Update(remoteWakeMsg{name: tc.name, done: done})
		if err := lobbyDone(t, done); lobbyCode(err) != tc.code {
			t.Errorf("%s: %v, want %s", tc.name, err, tc.code)
		}
	}
}

// ---- the pages ----

func TestWebPageShowsSleepPill(t *testing.T) {
	page := string(webPageHTML)
	for _, want := range []string{".pill.sleep", "s.sleeping", "'SLEEP'", "'asleep '", "s.slept_at"} {
		if !strings.Contains(page, want) {
			t.Errorf("webpage.html lacks %q", want)
		}
	}
}

func TestRemotePageSleepControls(t *testing.T) {
	page := string(webRemoteHTML)
	for _, want := range []string{
		`id="sleepBtn"`, ".pill.sleep", "if (s.sleeping) { renderSleeper(s); return; }",
		"'Sleep ' + ", "goLabel: 'Sleep'",
		"'Wake'", "'Undefer'", "'Edit blocker'",
		"'What unblocked ' + ", "/api/remote/wake", "/api/remote/sleep",
		"function renderSleeper(", "$('composer').classList.add('hidden')",
		"e.code === 'busy'",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("webremote.html lacks %s", want)
		}
	}
	// reasonSheet takes its words from the caller now.
	if strings.Contains(page, "function reasonSheet(name, prefill, onGo)") || !strings.Contains(page, "function reasonSheet({ title, body, goLabel }, prefill, onGo)") {
		t.Error("reasonSheet is not generalised")
	}
}

func TestLobbyRemoteSleepPassesEvent(t *testing.T) {
	var got []deferEvent
	old := swSleepSessionCmd
	swSleepSessionCmd = func(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
		got = append(got, ev)
		return func() tea.Msg { return sleptMsg{name: sess.Name} }
	}
	defer func() { swSleepSessionCmd = old }()
	done := make(chan error, 1)
	_, cmd := swTestModel().Update(remoteSleepMsg{name: "api", reason: "@beejax-roll", done: done})
	if cmd == nil {
		t.Fatal("no sleep command")
	}
	cmd()
	if len(got) != 1 || got[0].Name != "beejax-roll" || got[0].Since == "" {
		t.Errorf("sleep got ev %+v, want beejax-roll with a since", got)
	}
}
