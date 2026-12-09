package main

import (
	"strings"
	"testing"
)

// A woken session the listing does not show is never marked: "nap:" could
// resolve by prefix to another session (nap-2) and defer it instead.
func TestWakeSkipsMarkWhenListingLacksName(t *testing.T) {
	s := &wakeStub{}
	stubWake(t, s)
	rec := testSleepRecord("nap", "sid-1")
	rec.Created = 100
	if err := writeSleepRecord(sleepDirFn(), rec); err != nil {
		t.Fatal(err)
	}
	s.listing = wakeListingLine("nap-2", "5", "", "", "") + "\n"
	msg := wakeCmd(rec, ClaudeConfig{}, wakeSwitch, "")().(swWokeMsg)
	if msg.err == nil || !msg.live || !strings.Contains(msg.err.Error(), "defer not reapplied") {
		t.Errorf("msg = %+v, want a live error saying the defer was not reapplied", msg)
	}
	for _, a := range s.ran {
		for _, f := range a {
			if f == deferOption {
				t.Fatalf("marked a session the listing did not show: %q", a)
			}
		}
	}
}
