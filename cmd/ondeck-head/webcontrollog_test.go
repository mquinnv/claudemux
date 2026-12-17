package main

import (
	"fmt"
	"testing"
	"time"
)

// A refusal is logged once per address and reason per minute.
func TestRefusalLogOncePerMinute(t *testing.T) {
	now := time.Unix(1000, 0)
	var l refusalLog
	l.now = func() time.Time { return now }
	if !l.allow("you@example.com", "origin") {
		t.Fatal("first refusal not logged")
	}
	if l.allow("you@example.com", "origin") {
		t.Error("second refusal in the same minute logged")
	}
	if !l.allow("you@example.com", "not_allowed") {
		t.Error("another reason for the same address not logged")
	}
	if !l.allow("kate@example.com", "origin") {
		t.Error("another address not logged")
	}
	now = now.Add(time.Minute)
	if !l.allow("you@example.com", "origin") {
		t.Error("refusal a minute later not logged")
	}
}

// The map never grows past refusalLogMax. Old entries are dropped first;
// when every entry is fresh, new keys are not logged until one ages out.
func TestRefusalLogBounded(t *testing.T) {
	now := time.Unix(1000, 0)
	var l refusalLog
	l.now = func() time.Time { return now }
	for i := 0; i < refusalLogMax+50; i++ {
		l.allow(fmt.Sprintf("u%d@example.com", i), "origin")
		if len(l.last) > refusalLogMax {
			t.Fatalf("map holds %d entries, max %d", len(l.last), refusalLogMax)
		}
	}
	if l.allow("late@example.com", "origin") {
		t.Error("a new key was logged while the map was full of fresh entries")
	}
	now = now.Add(time.Minute)
	if !l.allow("late@example.com", "origin") {
		t.Error("a new key was not logged after the entries aged out")
	}
	if len(l.last) != 1 {
		t.Errorf("aged-out entries kept: %d", len(l.last))
	}
}
