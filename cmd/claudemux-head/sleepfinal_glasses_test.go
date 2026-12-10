package main

import (
	"strings"
	"testing"
)

// The glasses' defer on a sleeper has no tmux session to write to: it is
// refused with 409 asleep, and the lobby's defer is never called.
func TestGlassesDeferRefusesSleeper(t *testing.T) {
	f := newFakeRemote()
	nap := sleeperSession(testSleepRecord("nap", "sid-1"))
	_, h := remoteTestHub(t, []swSession{nap}, f)
	rec := serve(h, remoteReq("POST", "/remote/defer", `{"session":"nap"}`, remoteTestToken))
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), `"asleep"`) {
		t.Fatalf("defer a sleeper: %d %s, want 409 asleep", rec.Code, rec.Body)
	}
	if len(f.defers) != 0 {
		t.Errorf("defers = %v, want none", f.defers)
	}
}
