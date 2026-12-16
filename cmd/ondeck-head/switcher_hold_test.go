package main

import (
	"errors"
	"testing"
	"time"
)

// While the switcher popup is open the user is choosing where to go: the
// conductor must not move their client out from under it.
func TestLobbyConductorSitsOutSwitcherHold(t *testing.T) {
	snap := swSnapshot{
		Sessions: []swSession{{Name: "api", State: "Idle", Since: time.Unix(100, 0)}},
		Lobby:    "switchboard",
		Clients:  map[string]string{"/dev/ttys001": "switchboard"},
	}
	parkedIdle := func(m swModel) bool {
		return m.cond.phase == swParked && m.cond.escortee == ""
	}
	now := time.Now()

	// Fresh hold: the conductor stays parked, even across two polls.
	m := swTestModel()
	next, _ := m.Update(swSnapshotMsg{snap: snap, switcherHold: switcherHoldValue("/dev/ttys001", now)})
	m = next.(swModel)
	next, _ = m.Update(swSnapshotMsg{snap: snap, switcherHold: switcherHoldValue("/dev/ttys001", now)})
	if got := next.(swModel); !parkedIdle(got) {
		t.Errorf("conductor dispatched during a fresh hold: phase=%v escortee=%q", got.cond.phase, got.cond.escortee)
	}

	// A hold 4s old (past switcherHoldTTL) no longer holds.
	m = swTestModel()
	stale := switcherHoldValue("/dev/ttys001", now.Add(-4*time.Second))
	next, _ = m.Update(swSnapshotMsg{snap: snap, switcherHold: stale})
	if got := next.(swModel); parkedIdle(got) {
		t.Error("a stale hold must not keep the conductor parked")
	}

	// The hold rides a failed listing too, so the next good poll still honors it.
	m = swTestModel()
	next, _ = m.Update(swSnapshotMsg{err: errors.New("tmux is wedged"), switcherHold: switcherHoldValue("c", now)})
	if got := next.(swModel); !got.switcherHeld(now) {
		t.Error("the hold must be recorded on an error snapshot")
	}
}
