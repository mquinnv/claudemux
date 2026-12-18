package main

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// next skips the session the client is on: snoozed as a walk-away, never
// the destination, and the lobby when no one else waits.
func TestConductorNext(t *testing.T) {
	now := time.Unix(1754700100, 0)
	c := newConductor()
	s := snapAt("a", waiting("a", 1754700000), waiting("b", 1754700010), busy("c"))
	act, ok := c.next(s, "/dev/ttys001", now)
	if !ok || act.Target != "b" || c.phase != swEscorting || c.escortee != "b" {
		t.Fatalf("act %+v ok %v phase %v escortee %q", act, ok, c.phase, c.escortee)
	}
	if !c.isSnoozed(s.Sessions[0], now) {
		t.Error("the session left must be snoozed")
	}
	// Alone in line: the lobby, and the session left stays snoozed.
	c = newConductor()
	s = snapAt("a", waiting("a", 1754700000), busy("c"))
	act, ok = c.next(s, "/dev/ttys001", now)
	if !ok || act.Target != "switchboard" || c.phase != swParked {
		t.Fatalf("alone: act %+v phase %v", act, c.phase)
	}
	if !c.isSnoozed(s.Sessions[0], now) {
		t.Error("alone: a release must not drop the new snooze")
	}
	// Only snoozed others: released, as the lobby's step would.
	c = newConductor()
	s = snapAt("a", waiting("a", 1754700000), waiting("b", 1754700010))
	c.snoozed["b"] = swSnooze{since: s.Sessions[1].Since, at: now}
	act, _ = c.next(s, "/dev/ttys001", now)
	if act.Target != "b" {
		t.Errorf("snoozed other: target %q, want b released", act.Target)
	}
	// An unknown client is no action.
	c = newConductor()
	if _, ok := c.next(s, "/dev/ttys999", now); ok {
		t.Error("unknown client acted")
	}
}

// The lobby carries the request out on the poll that reads it, even while
// the popup's hold is still up, and only once per press.
func TestSwModelAppliesNextRequest(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	snap := swSnapshot{
		Sessions: []swSession{{Name: "api", State: "Idle", Since: now.Add(-time.Minute), Context: -1},
			{Name: "web", State: "Idle", Since: now.Add(-2 * time.Minute), Context: -1}},
		Lobby:   "switchboard",
		Clients: map[string]string{"/dev/ttys001": "web"},
	}
	m.snap = snap
	m.switcherHold = switcherHoldValue("/dev/ttys001", now)
	req := newRequestValueFor(newRequestNext, "/dev/ttys001", now)
	// The returned cmds switch clients on whatever tmux server the suite
	// runs under; they are not run.
	next, _ := m.Update(swSnapshotMsg{at: now, newReq: req, snap: snap, switcherHold: m.switcherHold})
	m = next.(swModel)
	if m.cond.escortee != "api" || m.cond.phase != swEscorting || m.nextReq != "" {
		t.Fatalf("escortee %q phase %v pending %q", m.cond.escortee, m.cond.phase, m.nextReq)
	}
	// The same press re-read is not a new one.
	m.cond = newConductor()
	next, _ = m.Update(swSnapshotMsg{at: now, newReq: req, snap: snap})
	if next.(swModel).cond.escortee != "" {
		t.Error("an applied request must not run again")
	}
	// In standby the client goes to the lobby instead.
	m = swTestModel()
	m.snap, m.standby = snap, true
	m.applyLobbyRequest(lobbyRequest{kind: newRequestNext, arg: "/dev/ttys001"}, now)
	if act, ok := m.applyNextRequest(now); !ok || act.Target != "switchboard" {
		t.Errorf("standby: %+v %v", act, ok)
	}
}

func TestSwitcherNextAction(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	var got []string
	m.nextFn = func(client string) error { got = append(got, client); return nil }
	if has := switcherType(m, "next"); selectedTitle(has) == "Next waiting session" {
		t.Error("offered without a live lobby")
	}
	m.conduct = conductPublishValue("conducting", swTestNow)
	m = switcherType(m, "next")
	if selectedTitle(m) != "Next waiting session" {
		t.Fatalf("selected %q (%v)", selectedTitle(m), itemTitles(m))
	}
	_, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !isQuit(cmd) || len(got) != 1 || got[0] != "c1" {
		t.Errorf("calls %v quit %v", got, isQuit(cmd))
	}
}

// A restart request runs the fleet sweep once, on the poll that reads it,
// and not while one is already in flight.
func TestSwModelAppliesRestartRequest(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	req := newRequestValue(newRequestRestart, now)
	if _, r, ok := parseNewRequest(req, now); !ok || r.kind != newRequestRestart {
		t.Fatalf("parse %q: %+v %v", req, r, ok)
	}
	// The sweep's cmd sends keys on the suite's tmux server; it is not run.
	next, _ := m.Update(swSnapshotMsg{at: now, newReq: req, snap: m.snap})
	m = next.(swModel)
	if !m.fleetRestarting || m.restartReq {
		t.Fatalf("fleetRestarting %v pending %v", m.fleetRestarting, m.restartReq)
	}
	if m.restartFleet() != nil {
		t.Error("a second sweep while one is in flight must be a no-op")
	}
}

func TestSwitcherRestartAction(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	calls := 0
	m.restartFn = func() error { calls++; return nil }
	for _, a := range m.actions() {
		if a.kind == swActRestart {
			t.Error("offered without a live lobby")
		}
	}
	m.conduct = conductPublishValue("standby", swTestNow)
	m = switcherType(m, "restart")
	if selectedTitle(m) != "Restart all heads" {
		t.Fatalf("selected %q", selectedTitle(m))
	}
	if _, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter}); !isQuit(cmd) || calls != 1 {
		t.Errorf("calls %d", calls)
	}
}
