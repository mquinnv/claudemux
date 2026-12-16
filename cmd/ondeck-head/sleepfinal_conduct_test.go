package main

import (
	"testing"
	"time"
)

// While an enter-wake is in flight its switch is about to move the client:
// the conductor must not move it somewhere else first.
func TestWakeSwitchHoldsConductor(t *testing.T) {
	recordWakes(t)
	snap := swSnapshot{
		Sessions: []swSession{{Name: "api", State: "Idle", Since: time.Unix(100, 0)}},
		Lobby:    "switchboard",
		Clients:  map[string]string{"/dev/ttys001": "switchboard"},
	}
	m := swSleeperModel()
	if m.wakeStart("nap", wakeSwitch, "") == nil {
		t.Fatal("no wake")
	}
	next, _ := m.Update(swSnapshotMsg{snap: snap})
	if got := next.(swModel); got.cond.phase != swParked || got.cond.escortee != "" {
		t.Errorf("conductor dispatched during a wake switch: phase=%v escortee=%q", got.cond.phase, got.cond.escortee)
	}
	// A stay or undefer wake moves nothing, so it does not hold.
	m = swSleeperModel()
	m.wakeStart("nap", wakeStay, "")
	next, _ = m.Update(swSnapshotMsg{snap: snap})
	if got := next.(swModel); got.cond.phase == swParked && got.cond.escortee == "" {
		t.Error("a stay wake must not hold the conductor")
	}
	// Once the wake lands, the conductor runs again.
	m = swSleeperModel()
	m.wakeStart("nap", wakeSwitch, "")
	after, _ := m.Update(swWokeMsg{name: "nap", then: wakeSwitch})
	next, _ = after.(swModel).Update(swSnapshotMsg{snap: snap})
	if got := next.(swModel); got.cond.phase == swParked && got.cond.escortee == "" {
		t.Error("conductor did not dispatch after the wake landed")
	}
}
