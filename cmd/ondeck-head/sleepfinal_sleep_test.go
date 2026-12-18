package main

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// useHeartbeatDir points the heartbeat lookups at a fresh temp dir.
func useHeartbeatDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := heartbeatDirFn
	heartbeatDirFn = func() string { return dir }
	t.Cleanup(func() { heartbeatDirFn = old })
	return dir
}

// stubSleepKill records the panes sleepCmd kills.
func stubSleepKill(t *testing.T) *[]string {
	t.Helper()
	var killed []string
	old := sleepKill
	sleepKill = func(p string) tea.Cmd { killed = append(killed, p); return func() tea.Msg { return nil } }
	t.Cleanup(func() { sleepKill = old })
	return &killed
}

// A record that can never wake (no launch dir, or only the pane map's id
// with no heartbeat behind it) must not be written: the session would be
// killed with nothing able to bring it back.
func TestSleepSessionCmdRefusesUnwakeableRecord(t *testing.T) {
	useSleepDir(t)
	hbDir := useHeartbeatDir(t)
	killed := stubSleepKill(t)
	if err := writeSessionRecord(hbDir, sessionRecord{SessionName: "api", SessionID: "sid-api"}); err != nil {
		t.Fatal(err)
	}
	msg := sleepSessionCmd(swSession{Name: "api"}, "", deferLink{}, deferEvent{}, false)()
	if _, ok := msg.(sleepFailedMsg); !ok {
		t.Fatalf("no launch dir: msg = %#v, want sleepFailedMsg", msg)
	}
	if len(*killed) != 0 || len(readSleepRecords(sleepDirFn())) != 0 {
		t.Errorf("refused sleep killed %v / wrote %d records", *killed, len(readSleepRecords(sleepDirFn())))
	}
	// A heartbeat with a launch dir but no session id is no record yet.
	if err := writeSessionRecord(hbDir, sessionRecord{SessionName: "api", LaunchDir: "/p"}); err != nil {
		t.Fatal(err)
	}
	msg = sleepSessionCmd(swSession{Name: "api"}, "", deferLink{}, deferEvent{}, false)()
	if f, ok := msg.(sleepFailedMsg); !ok || !strings.Contains(f.err.Error(), "no session record yet") {
		t.Fatalf("no session id: msg = %#v, want the no-record failure", msg)
	}
}

// A second sleep of a session already asleep must not overwrite its record.
func TestSleepCmdRefusesWhenAlreadyAsleep(t *testing.T) {
	dir := useSleepDir(t)
	useHeartbeatDir(t)
	killed := stubSleepKill(t)
	good := testSleepRecord("nap", "sid-good")
	if err := writeSleepRecord(dir, good); err != nil {
		t.Fatal(err)
	}
	bad := testSleepRecord("nap", "sid-bad")
	bad.LaunchDir = ""
	msg := sleepCmd(bad, "%3")()
	if f, ok := msg.(sleepFailedMsg); !ok || !strings.Contains(f.err.Error(), "already asleep") {
		t.Fatalf("msg = %#v, want already asleep", msg)
	}
	if recs := readSleepRecords(dir); len(recs) != 1 || recs[0].SessionID != "sid-good" {
		t.Errorf("records = %+v, want the good one kept", recs)
	}
	if len(*killed) != 0 {
		t.Errorf("killed %v", *killed)
	}
}

// The head's own sleep refuses a record it could never wake.
func TestSleepHeadCmdRefusesEmptyIDAndLaunchDir(t *testing.T) {
	useSleepDir(t)
	killed := stubSleepKill(t)
	ran := 0
	old := sleepHeadTmux
	sleepHeadTmux = func(pane string) (string, error) {
		ran++
		// No session_path: the launch dir comes back empty.
		return "api\t\t\t\t100\t\n", nil
	}
	t.Cleanup(func() { sleepHeadTmux = old })

	rec := sleepRecord{sessionRecord: sessionRecord{SessionName: "api"}}
	if msg := sleepHeadCmd(rec, "%1", "")(); !isSleepFailed(msg, "no session id") {
		t.Errorf("empty id: msg = %#v", msg)
	}
	if ran != 0 {
		t.Error("an empty id must be refused before any tmux read")
	}
	rec.SessionID = "sid-api"
	// An empty #{session_path} fails mergeSleepTmux's parse.
	if msg := sleepHeadCmd(rec, "%1", "")(); !isSleepFailed(msg, "cannot read the tmux session") {
		t.Errorf("empty launch dir: msg = %#v", msg)
	}
	if len(*killed) != 0 || len(readSleepRecords(sleepDirFn())) != 0 {
		t.Error("a refused head sleep must write and kill nothing")
	}
}

func isSleepFailed(msg tea.Msg, want string) bool {
	f, ok := msg.(sleepFailedMsg)
	return ok && f.err != nil && strings.Contains(f.err.Error(), want)
}

// A second sleep of a name whose sleep is still in flight is refused, from
// the lobby's keys and from the phone; the guard clears with the result.
func TestLobbySleepInFlightGuard(t *testing.T) {
	var slept []string
	old := swSleepSessionCmd
	swSleepSessionCmd = func(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
		return func() tea.Msg {
			slept = append(slept, sess.Name)
			return sleptMsg{name: sess.Name}
		}
	}
	t.Cleanup(func() { swSleepSessionCmd = old })

	m := swTestModel()
	m.sel = 0 // api, Idle
	next, _ := m.Update(keyRune('s'))
	next, cmd := next.(swModel).Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("the first sleep must run")
	}
	m = next.(swModel)
	if !m.sleeping["api"] {
		t.Fatal("a sleep in flight must be guarded")
	}
	// Again from the keys: refused with a note.
	next, _ = m.Update(keyRune('s'))
	next, cmd2 := next.(swModel).Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd2 != nil {
		cmd2()
	}
	if len(slept) != 0 {
		t.Fatalf("slept = %v before any cmd ran", slept)
	}
	if !strings.Contains(next.(swModel).undeferNote, "already going to sleep") {
		t.Errorf("note = %q", next.(swModel).undeferNote)
	}
	// Again from the phone: refused.
	done := make(chan error, 1)
	_, cmd3 := m.Update(remoteSleepMsg{name: "api", done: done})
	if err := lobbyDone(t, done); err == nil || cmd3 != nil {
		t.Errorf("phone sleep in flight: err %v cmd %v", err, cmd3 != nil)
	}
	// The result clears the guard.
	out := cmd()
	if len(slept) != 1 {
		t.Fatalf("slept = %v", slept)
	}
	after, _ := m.Update(out)
	if after.(swModel).sleeping["api"] {
		t.Error("sleptMsg must clear the guard")
	}
	m.sleeping = map[string]bool{"api": true}
	after, _ = m.Update(sleepFailedMsg{name: "api", err: errors.New("boom")})
	if after.(swModel).sleeping["api"] {
		t.Error("sleepFailedMsg must clear the guard")
	}
}
