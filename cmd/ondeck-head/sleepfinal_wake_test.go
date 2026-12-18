package main

import (
	"strings"
	"testing"
)

// childListingLine is a wakeListFormat row for a live, undeferred handoff
// child of parent, stamped with parentCreated.
func childListingLine(name, created, parent, parentCreated string) string {
	return name + "\t" + created + "\tIdle\t\t" + parent + "\t\t\t\t\t\t\t\t" + parentCreated
}

// A wake moves the live handoff children of the sleeper's old stamp onto its
// new one, so they stay drawn under it; a child of an older session of the
// same name is left alone.
func TestWakeRelinksHandoffChildren(t *testing.T) {
	s := &wakeStub{}
	stubWake(t, s)
	rec := testSleepRecord("nap", "sid-1")
	rec.Created = 100
	if err := writeSleepRecord(sleepDirFn(), rec); err != nil {
		t.Fatal(err)
	}
	s.listing = strings.Join([]string{
		wakeListingLine("nap", "900", "", "", ""),
		childListingLine("kid", "5", "nap", "100"),
		childListingLine("old-kid", "6", "nap", "55"),
		childListingLine("other", "7", "boss", "100"),
	}, "\n") + "\n"
	msg := wakeCmd(rec, ClaudeConfig{}, wakeStay, "")().(swWokeMsg)
	if msg.err != nil {
		t.Fatalf("msg = %+v", msg)
	}
	want := []string{"set-option", "-t", "kid:", parentCreatedOption, "900"}
	found := 0
	for _, a := range s.ran {
		if strings.Join(a, " ") == strings.Join(want, " ") {
			found++
		}
		for _, f := range a {
			if f == "old-kid:" || f == "other:" {
				t.Errorf("relinked a session that is not this sleep's child: %q", a)
			}
		}
	}
	if found != 1 {
		t.Errorf("tmux writes = %q, want %q once", s.ran, want)
	}
}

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
