package main

import (
	"testing"
	"time"
)

// The switcher's wrap request is the first `x`, decided by the head: it arms
// the teardown from idle and is refused, with a verdict, wherever the key
// would do nothing useful or a blind sender could do harm.
func TestHandleEndRequestWrap(t *testing.T) {
	start := time.Unix(1754700000, 0)
	now := start.Add(10 * time.Minute)
	raw := endRequestValue(endVerbWrap, now.Add(-time.Second))
	for _, c := range []struct {
		name      string
		phase     teardownPhase
		state     State
		wantPhase teardownPhase
		refused   bool
	}{
		{"idle arms", teardownIdle, State{Kind: StateIdle}, teardownSent, false},
		{"busy arms, as x does", teardownIdle, State{Kind: StateThinking}, teardownSent, false},
		{"already wrapping", teardownSent, State{Kind: StateThinking}, teardownSent, true},
		{"ready is not re-armed", teardownReady, State{Kind: StateIdle}, teardownReady, true},
		{"starting refused", teardownIdle, State{Kind: StateWaiting}, teardownIdle, true},
		{"blocked refused", teardownIdle, State{Kind: StateBlocked, ToolName: "account"}, teardownIdle, true},
	} {
		m := teardownTestModel()
		m.startedAt = start
		m.teardown, m.state = c.phase, c.state
		// The returned cmds type into a pane on the suite's tmux server; they
		// are not run.
		got, cmd := m.handleEndRequest(raw, now)
		if got.teardown != c.wantPhase {
			t.Errorf("%s: phase %v, want %v", c.name, got.teardown, c.wantPhase)
		}
		if cmd == nil {
			t.Errorf("%s: the request must be consumed", c.name)
		}
		if refused := len(got.endResults) > 0; refused != c.refused {
			t.Errorf("%s: refused %v, want %v", c.name, refused, c.refused)
		}
		if got.endRequestSeen != raw {
			t.Errorf("%s: not marked seen", c.name)
		}
	}
}
