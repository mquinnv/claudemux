package main

import (
	"reflect"
	"strings"
	"testing"
)

// A stale record whose live session has no defer mark (a lobby that
// restarted mid-wake, after the launch and before the mark) gets the
// record's mark back before the record is deleted, keeping a live link.
func TestStaleReconcileReappliesMissingMark(t *testing.T) {
	s := &wakeStub{}
	stubWake(t, s)
	stale := testSleepRecord("nap", "sid-nap")
	stale.Created = 100
	stale.DeferOn, stale.DeferOnCreated, stale.DeferOnSeen = "ci", "77", true
	if err := writeSleepRecord(sleepDirFn(), stale); err != nil {
		t.Fatal(err)
	}
	s.listing = strings.Join([]string{
		wakeListingLine("nap", "900", "", "", ""),
		wakeListingLine("ci", "77", "", "", ""),
	}, "\n") + "\n"
	msg := staleReconcileCmd(stale)().(swStaleReconciledMsg)
	if msg.err != nil {
		t.Fatalf("msg = %+v", msg)
	}
	want := wakeMarkArgs("nap:", deferOnValue, stale.DeferReason, deferLink{On: "ci", Created: "77"}, true)
	if len(s.ran) == 0 || !reflect.DeepEqual(s.ran[0], want) {
		t.Errorf("tmux writes = %q, want the mark %q first", s.ran, want)
	}
	if len(readSleepRecords(sleepDirFn())) != 0 {
		t.Error("the stale record must be deleted after the mark")
	}
}

// A live session already deferred keeps its own mark.
func TestStaleReconcileLeavesExistingMark(t *testing.T) {
	s := &wakeStub{}
	stubWake(t, s)
	stale := testSleepRecord("nap", "sid-nap")
	stale.Created = 100
	if err := writeSleepRecord(sleepDirFn(), stale); err != nil {
		t.Fatal(err)
	}
	s.listing = wakeListingLine("nap", "100", "1", "", "") + "\n"
	staleReconcileCmd(stale)()
	if len(s.ran) != 0 {
		t.Errorf("tmux writes = %q, want none", s.ran)
	}
}

// The record is deleted only while it is still the one reconciled: a new
// sleep of the same name written meanwhile is left alone.
func TestStaleReconcileKeepsANewerRecord(t *testing.T) {
	s := &wakeStub{}
	stubWake(t, s)
	stale := testSleepRecord("nap", "sid-nap")
	stale.Created = 100
	newer := stale
	newer.SleptAt = stale.SleptAt + 60
	if err := writeSleepRecord(sleepDirFn(), newer); err != nil {
		t.Fatal(err)
	}
	s.listing = wakeListingLine("nap", "100", "1", "", "") + "\n"
	staleReconcileCmd(stale)()
	recs := readSleepRecords(sleepDirFn())
	if len(recs) != 1 || recs[0].SleptAt != newer.SleptAt {
		t.Errorf("records = %+v, want the newer record kept", recs)
	}
}
