package main

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The phone remote's sleep, wake, undefer and edit-blocker. The phone never
// sleeps or wakes anything itself: each request is handed to the lobby's
// Update as a message and runs through the same code as the lobby's keys
// (the gate and lobbySleepCmd, wakeStart and woke, the sleeper edit).
// See docs/superpowers/specs/2026-12-09-sleep-deferred-sessions-design.md,
// "The web status page and the phone remote".

// remoteWakeTimeout bounds the phone's wait for a wake: the launcher's own
// budget (swLaunchTimeout, which wakeLaunch shares) plus the listing and
// mark writes after it, so a normal slow wake answers with its real result.
// remoteWakeWriteDeadline is that response's write deadline, which must
// outlast the wait (the server's webWriteTimeout is shorter).
const (
	remoteWakeTimeout       = swLaunchTimeout + 10*time.Second
	remoteWakeWriteDeadline = remoteWakeTimeout + 5*time.Second
)

// remoteLobbyError is the lobby refusing or failing a phone request. code
// is what the page branches on (remoteLobbyStatus maps it to HTTP), msg what
// it shows.
type remoteLobbyError struct{ code, msg string }

func (e *remoteLobbyError) Error() string { return e.msg }

// remoteSleepMsg asks the lobby's Update to sleep name, or with edit set to
// rewrite a sleeper's recorded blocker without waking it. done is buffered
// and answered exactly once.
type remoteSleepMsg struct {
	name, reason string
	edit         bool
	done         chan error
}

// remoteWakeMsg asks the lobby's Update to wake name; with undefer set the
// defer is cleared once it is up, after typing note (when there is one).
// done is answered once the launch has landed (swWokeMsg).
type remoteWakeMsg struct {
	name, note string
	undefer    bool
	done       chan error
}

type remoteSleepReq struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type remoteWakeReq struct {
	Name    string `json:"name"`
	Note    string `json:"note"`
	Undefer bool   `json:"undefer"`
}

// remoteLobbyAwait hands msg to Update through send (tea.Program.Send) and
// waits up to timeout for done. Send blocks until the program reads it and
// returns at once after it has exited, so it runs in its own goroutine and
// the wait stays bounded either way.
func remoteLobbyAwait(send func(tea.Msg), msg tea.Msg, done chan error, timeout time.Duration, late string) error {
	go send(msg)
	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		return &remoteLobbyError{code: "timeout", msg: late}
	}
}

// remoteSleepVia is webRemote's sleepFn in the lobby.
func remoteSleepVia(send func(tea.Msg), timeout time.Duration) func(name, reason string, edit bool) error {
	return func(name, reason string, edit bool) error {
		done := make(chan error, 1)
		return remoteLobbyAwait(send, remoteSleepMsg{name: name, reason: reason, edit: edit, done: done}, done, timeout,
			"the lobby did not answer in time; check the list before retrying")
	}
}

// remoteWakeVia is webRemote's wakeFn in the lobby. A launch slower than
// timeout is reported as a timeout; the wake itself carries on.
func remoteWakeVia(send func(tea.Msg), timeout time.Duration) func(name, note string, undefer bool) error {
	return func(name, note string, undefer bool) error {
		done := make(chan error, 1)
		return remoteLobbyAwait(send, remoteWakeMsg{name: name, note: note, undefer: undefer, done: done}, done, timeout,
			name+" is still waking; check the list in a moment")
	}
}

// setLobbyFns installs the lobby's sleep and wake paths once the
// tea.Program exists. Nil-safe, like remoteHub.setDeferFn.
func (r *webRemote) setLobbyFns(sleep func(name, reason string, edit bool) error, wake func(name, note string, undefer bool) error) {
	if r == nil {
		return
	}
	r.lobbyMu.Lock()
	defer r.lobbyMu.Unlock()
	r.sleepFn, r.wakeFn = sleep, wake
}

func (r *webRemote) lobbyFns() (func(string, string, bool) error, func(string, string, bool) error) {
	r.lobbyMu.Lock()
	defer r.lobbyMu.Unlock()
	return r.sleepFn, r.wakeFn
}

// remoteLobbyStatus is the HTTP status for a lobby refusal's code.
func remoteLobbyStatus(code string) int {
	switch code {
	case "gone":
		return http.StatusNotFound
	case "busy", "asleep", "awake", "waking", "collision":
		return http.StatusConflict
	case "timeout":
		return http.StatusGatewayTimeout
	case "write":
		return http.StatusInternalServerError
	}
	return http.StatusBadGateway
}

// remoteLobbyFailure answers a failed lobby call.
func remoteLobbyFailure(w http.ResponseWriter, what, name string, err error) {
	teardownLogf("remote: %s %s: %v", what, name, err)
	var le *remoteLobbyError
	if errors.As(err, &le) {
		remoteError(w, remoteLobbyStatus(le.code), le.code, le.msg)
		return
	}
	remoteError(w, http.StatusBadGateway, what, err.Error())
}

func remoteAsleep(w http.ResponseWriter, name string) {
	remoteError(w, http.StatusConflict, "asleep", name+" is asleep — wake it first")
}

func remoteNoLobby(w http.ResponseWriter) {
	remoteError(w, http.StatusServiceUnavailable, "nolobby", "only the lobby can sleep and wake sessions")
}

// remoteReasonOK runs handleDefer's checks on a reason or note.
func remoteReasonOK(w http.ResponseWriter, text, what string) bool {
	if hasControlRunes(text) {
		remoteError(w, http.StatusBadRequest, "control", "the "+what+" contains control characters")
		return false
	}
	if len([]rune(text)) > remoteDeferReasonMaxRunes {
		remoteError(w, http.StatusBadRequest, "long", fmt.Sprintf("the %s is over %d characters", what, remoteDeferReasonMaxRunes))
		return false
	}
	return true
}

// handleSleep is POST /api/remote/sleep: the lobby's `s` on an awake row.
func (r *webRemote) handleSleep(w http.ResponseWriter, req *http.Request) {
	var body remoteSleepReq
	if !decodeRemote(w, req, &body) || !remoteReasonOK(w, body.Reason, "reason") {
		return
	}
	// writeMu covers the checks only: the lobby serializes the sleep in its
	// Update, and holding the lock through the wait would block every other
	// phone write behind it.
	s, sleep, ok := func() (swSession, func(string, string, bool) error, bool) {
		r.writeMu.Lock()
		defer r.writeMu.Unlock()
		if err := req.Context().Err(); err != nil {
			teardownLogf("remote: sleep for %s dropped, client gone: %v", body.Name, err)
			return swSession{}, nil, false
		}
		s, ok := r.lookup(body.Name)
		if !ok {
			remoteError(w, http.StatusNotFound, "gone", "no session named "+strconv.Quote(body.Name))
			return s, nil, false
		}
		if s.Sleeping {
			remoteError(w, http.StatusConflict, "asleep", s.Name+" is already asleep")
			return s, nil, false
		}
		sleep, _ := r.lobbyFns()
		if sleep == nil {
			remoteNoLobby(w)
			return s, nil, false
		}
		// Checked here against the published state so a busy session never
		// reaches the lobby; the lobby checks again against its own snapshot.
		if why := sleepRefusal(s.State); why != "" {
			remoteError(w, http.StatusConflict, "busy", why)
			return s, nil, false
		}
		return s, sleep, true
	}()
	if !ok {
		return
	}
	if err := sleep(s.Name, body.Reason, false); err != nil {
		remoteLobbyFailure(w, "sleep", s.Name, err)
		return
	}
	teardownLogf("remote: slept %s", s.Name)
	remoteJSON(w, remoteOK{OK: true})
}

// handleWake is POST /api/remote/wake: Wake (enter on a sleeper, without
// the switch) or, with undefer, Undefer (the lobby's `s` on a sleeper).
func (r *webRemote) handleWake(w http.ResponseWriter, req *http.Request) {
	var body remoteWakeReq
	if !decodeRemote(w, req, &body) || !remoteReasonOK(w, body.Note, "note") {
		return
	}
	// Only Undefer types a note; a plain Wake must not drop one silently.
	if body.Note != "" && !body.Undefer {
		remoteError(w, http.StatusBadRequest, "note", "a note only goes with undefer")
		return
	}
	// writeMu covers the checks only, as in handleSleep.
	s, wake, ok := func() (swSession, func(string, string, bool) error, bool) {
		r.writeMu.Lock()
		defer r.writeMu.Unlock()
		if err := req.Context().Err(); err != nil {
			teardownLogf("remote: wake for %s dropped, client gone: %v", body.Name, err)
			return swSession{}, nil, false
		}
		s, ok := r.lookup(body.Name)
		if !ok {
			remoteError(w, http.StatusNotFound, "gone", "no session named "+strconv.Quote(body.Name))
			return s, nil, false
		}
		if !s.Sleeping {
			remoteError(w, http.StatusConflict, "awake", s.Name+" is awake")
			return s, nil, false
		}
		_, wake := r.lobbyFns()
		if wake == nil {
			remoteNoLobby(w)
			return s, nil, false
		}
		return s, wake, true
	}()
	if !ok {
		return
	}
	// A wake runs the launcher, longer than the server's write timeout;
	// this one response gets the wake's budget (as handleNew does).
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(remoteWakeWriteDeadline)); err != nil {
		teardownLogf("remote: can't extend the write deadline for a wake, so the response may be cut at the server's timeout: %v", err)
	}
	if err := wake(s.Name, body.Note, body.Undefer); err != nil {
		remoteLobbyFailure(w, "wake", s.Name, err)
		return
	}
	teardownLogf("remote: woke %s (undefer=%v)", s.Name, body.Undefer)
	remoteJSON(w, remoteOK{OK: true})
}

// deferSleeper is handleDefer on a sleeping name: on rewrites its recorded
// blocker (Edit blocker); off is refused, since clearing a sleeper's defer
// means waking it (Undefer). The caller holds writeMu; unlock releases it
// before the wait on the lobby, which serializes the edit itself.
func (r *webRemote) deferSleeper(w http.ResponseWriter, s swSession, body remoteDeferReq, unlock func()) {
	if !body.On {
		remoteAsleep(w, s.Name)
		return
	}
	sleep, _ := r.lobbyFns()
	if sleep == nil {
		remoteNoLobby(w)
		return
	}
	unlock()
	if err := sleep(s.Name, body.Reason, true); err != nil {
		remoteLobbyFailure(w, "blocker edit", s.Name, err)
		return
	}
	teardownLogf("remote: blocker of sleeping %s edited", s.Name)
	remoteJSON(w, remoteOK{OK: true})
}

// ---- the lobby's side ----

// remoteSleep is Update's handling of remoteSleepMsg.
func (m *swModel) remoteSleep(msg remoteSleepMsg) tea.Cmd {
	fail := func(code, text string) tea.Cmd {
		msg.done <- &remoteLobbyError{code: code, msg: text}
		return nil
	}
	if msg.edit {
		if err := m.rewriteSleeper(msg.name, msg.reason); err != nil {
			msg.done <- err
			return nil
		}
		msg.done <- nil
		return nil
	}
	sess, ok := m.snap.session(msg.name)
	switch {
	case !ok:
		return fail("gone", "no session named "+strconv.Quote(msg.name))
	case sess.Sleeping:
		return fail("asleep", msg.name+" is already asleep")
	}
	if why := sleepRefusal(sess.State); why != "" {
		return fail("busy", why)
	}
	reason, typed, ev := deferSubmit(msg.reason, msg.name, fleetFromSnapshot(m.snap.Sessions), time.Now())
	// An already-deferred session keeps its link and WAIT mark, as `S` in
	// the lobby keeps them (the phone's Sleep pre-fills its blocker).
	editValue, wait := sleepEditMark(sess)
	cmd, started := m.sleepStart(sess, reason, typed, ev, editValue, wait)
	if !started {
		return fail("busy", sleepInFlightText(msg.name))
	}
	return func() tea.Msg {
		var out tea.Msg
		if cmd != nil {
			out = cmd()
		}
		if f, failed := out.(sleepFailedMsg); failed {
			msg.done <- &remoteLobbyError{code: "sleep", msg: "not slept: " + f.err.Error()}
		} else {
			msg.done <- nil
		}
		// The lobby still sees the result (its note, the next poll).
		return out
	}
}

// remoteWake is Update's handling of remoteWakeMsg. Every request for a
// sleeper already waking joins that wake and is answered with it, except
// an undefer: its note would be lost, so it is refused.
func (m *swModel) remoteWake(msg remoteWakeMsg) tea.Cmd {
	fail := func(code, text string) tea.Cmd {
		msg.done <- &remoteLobbyError{code: code, msg: text}
		return nil
	}
	for _, c := range m.sleepCollisions {
		if c == msg.name {
			return fail("collision", swSleepCollisionText([]string{msg.name}))
		}
	}
	rec, ok := m.sleepers[msg.name]
	if !ok {
		if _, live := m.snap.session(msg.name); live {
			return fail("awake", msg.name+" is awake")
		}
		return fail("gone", "no session named "+strconv.Quote(msg.name))
	}
	if m.waking[msg.name] {
		if msg.undefer {
			return fail("waking", msg.name+" is already waking; undefer it once it is up")
		}
		m.addWakeWaiter(msg.name, msg.done)
		return nil
	}
	then, note := wakeStay, ""
	if msg.undefer {
		then = wakeUndefer
		if strings.TrimSpace(msg.note) != "" {
			note = undeferMessage(rec.DeferReason, msg.note)
		}
	}
	m.addWakeWaiter(msg.name, msg.done)
	return m.wakeStart(msg.name, then, note)
}

func (m *swModel) addWakeWaiter(name string, done chan error) {
	if m.wakeWaiters == nil {
		m.wakeWaiters = map[string][]chan error{}
	}
	m.wakeWaiters[name] = append(m.wakeWaiters[name], done)
}

// answerWakeWaiters reports a finished wake to every phone request waiting
// on it. A failure after the launch (live) still woke it.
func (m *swModel) answerWakeWaiters(msg swWokeMsg) {
	var err error
	if msg.err != nil && !msg.live {
		err = &remoteLobbyError{code: "launch", msg: "not woken: " + wakeFailText(msg.err)}
	}
	for _, done := range m.wakeWaiters[msg.name] {
		done <- err
	}
	delete(m.wakeWaiters, msg.name)
}

// rewriteSleeper is `S` on a sleeper, shared by the lobby's prompt and the
// phone's Edit blocker: rewrite the record's blocker without waking it.
// Like deferSubmitCmd's edit, it relinks only when the text names a
// session, so a reworded linked blocker stays linked.
func (m *swModel) rewriteSleeper(name, input string) error {
	rec, ok := m.sleepers[name]
	if !ok {
		if _, live := m.snap.session(name); live {
			return &remoteLobbyError{code: "awake", msg: name + " is awake now; edit its defer instead"}
		}
		return &remoteLobbyError{code: "gone", msg: "no session named " + strconv.Quote(name)}
	}
	// A wake in flight deletes the record; writing it back would leave a
	// stale one behind.
	if m.waking[name] {
		return &remoteLobbyError{code: "waking", msg: name + " is waking"}
	}
	// The edit is applied to the record as it is on disk now, not to the
	// poll's copy: a seen flag or relink written since must survive. A
	// record gone meanwhile (woken, forgotten) is not written back.
	cur, ok := readSleepRecord(sleepDirFn(), name)
	if !ok || cur.SessionID != rec.SessionID {
		return &remoteLobbyError{code: "gone", msg: name + " is no longer asleep"}
	}
	rec = cur
	reason, link, ev := deferSubmit(input, name, fleetFromSnapshot(m.snap.Sessions), time.Now())
	ev = keepEventSince(ev, deferEvent{Name: rec.DeferEvent, Since: rec.DeferEventSince})
	rec.DeferReason = sanitizeDeferReason(reason)
	// New text with an event sets it (since now, unless it is the event the
	// record already waits on) and drops any link; text without one clears
	// the event, as deferSubmitCmd's reworded edit does.
	rec.DeferEvent, rec.DeferEventSince = ev.Name, ev.Since
	switch {
	case ev.set():
		rec.DeferOn, rec.DeferOnCreated, rec.DeferOnSeen = "", "", false
	case link.set():
		rec.DeferOn, rec.DeferOnCreated, rec.DeferOnSeen = link.On, link.Created, false
	}
	if err := writeSleepRecord(sleepDirFn(), rec); err != nil {
		return &remoteLobbyError{code: "write", msg: name + " blocker not saved: " + err.Error()}
	}
	m.sleepers[name] = rec
	for i := range m.snap.Sessions {
		if m.snap.Sessions[i].Name == name && m.snap.Sessions[i].Sleeping {
			m.snap.Sessions[i].DeferReason = rec.DeferReason
		}
	}
	return nil
}
