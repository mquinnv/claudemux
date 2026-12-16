package main

import (
	"testing"
	"time"
)

// fakeTmuxTimeout is the per-call tmux limit while tests run. The fake tmux is
// a freshly written shell script, and on a busy machine its first run can take
// longer than the real 2 second limit.
const fakeTmuxTimeout = 20 * time.Second

// realTmuxTimeouts holds the production limits, read before TestMain raises them.
var realTmuxTimeouts [2]time.Duration

// giveFakeTmuxMoreTime raises the tmux limits for the whole test binary.
// TestMain calls it. A test of the timeout itself sets a short limit.
func giveFakeTmuxMoreTime() {
	teardownTmuxTimeout = fakeTmuxTimeout
	tmuxCallTimeout = fakeTmuxTimeout
}

// setTmuxTimeout sets both tmux limits for one test.
func setTmuxTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	prevTeardown, prevCall := teardownTmuxTimeout, tmuxCallTimeout
	teardownTmuxTimeout, tmuxCallTimeout = d, d
	t.Cleanup(func() { teardownTmuxTimeout, tmuxCallTimeout = prevTeardown, prevCall })
}

func TestFakeTmuxHasMoreTimeThanTheRealOne(t *testing.T) {
	if teardownTmuxTimeout != fakeTmuxTimeout || tmuxCallTimeout != fakeTmuxTimeout {
		t.Errorf("tmux limits in tests = %v and %v, want %v", teardownTmuxTimeout, tmuxCallTimeout, fakeTmuxTimeout)
	}
}

// Raising the limits for tests must not change them for users.
func TestRealTmuxLimitsStayTwoSeconds(t *testing.T) {
	if want := [2]time.Duration{2 * time.Second, 2 * time.Second}; realTmuxTimeouts != want {
		t.Errorf("production tmux limits = %v, want %v", realTmuxTimeouts, want)
	}
}
