package main

import (
	"strings"
	"testing"
	"time"
)

// A reboot kills every blocker. While the restore offer is up (shown,
// picking, or relaunching), a sleeper whose blocker is missing from the rows
// must hold rather than read it as gone and wake with a "blocker gone" nudge.
func TestLobbySleepWatchHoldsWhileRestorePending(t *testing.T) {
	for _, o := range []*swRestoreOffer{{}, {picking: true}, {busy: true}} {
		useSleepDir(t)
		calls := recordWakes(t)
		rec := linkedSleeper("nap")
		m, msg := sleepWatchModel(t, rec, "Idle")
		m.deferAutoNudge = true
		m.restoreScanned = true
		m.snap.Sessions = m.snap.Sessions[:len(m.snap.Sessions)-1] // ci died in the reboot
		msg.snap = m.snap
		m.restore = o
		t0 := time.Now()
		cur := m
		for _, d := range []time.Duration{0, deferGrace + time.Second, 3 * deferGrace} {
			msg.at = t0.Add(d)
			mm, _ := cur.Update(msg)
			cur = mm.(swModel)
		}
		if len(*calls) != 0 {
			t.Fatalf("offer %+v: woke while the restore was pending: %+v", o, *calls)
		}
		// Once the offer is gone a fresh grace starts: no wake at once.
		cur.restore = nil
		msg.at = t0.Add(4 * deferGrace)
		cur.Update(msg)
		if len(*calls) != 0 {
			t.Fatalf("offer %+v: woke on the first poll after the offer: %+v", o, *calls)
		}
	}
}

// A restored blocker gets a new stamp; a sleeper linked to it by name is
// moved onto that stamp, unseen.
func TestRelinkRestoredSleepRecords(t *testing.T) {
	dir := t.TempDir()
	linked := testSleepRecord("nap", "sid-n")
	linked.DeferOn, linked.DeferOnCreated, linked.DeferOnSeen = "ci", "77", true
	other := testSleepRecord("other", "sid-o")
	other.DeferOn, other.DeferOnCreated, other.DeferOnSeen = "gone", "55", true
	for _, r := range []sleepRecord{linked, other} {
		if err := writeSleepRecord(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	restored := []lostSession{lostRec("ci", "1", "/p", "", 1, false), lostRec("gone", "2", "/p", "", 1, false)}
	if failed := relinkRestoredSleepRecords(dir, restored, map[string]int64{"ci": 900}); failed != 0 {
		t.Fatalf("failed = %d", failed)
	}
	for _, r := range readSleepRecords(dir) {
		switch r.SessionName {
		case "nap":
			if r.DeferOnCreated != "900" || r.DeferOnSeen {
				t.Errorf("nap = %q/%v, want 900/unseen", r.DeferOnCreated, r.DeferOnSeen)
			}
		case "other":
			// Restored, but with no new stamp in the listing: untouched.
			if r.DeferOnCreated != "55" || !r.DeferOnSeen {
				t.Errorf("other = %q/%v, want untouched", r.DeferOnCreated, r.DeferOnSeen)
			}
		}
	}
}

// A restored waiter linked to a sleeper keeps its link: the sleeper is not
// gone, and its record still has its stamp.
func TestDeferRelinkArgsKeepsLinkToSleeper(t *testing.T) {
	restored := []lostSession{deferredRec("waiter", "nap", true)}
	got := deferRelinkArgs(restored, map[string]int64{"waiter": 400}, sleepingSet{"nap": "1700000000"})
	want := "set-option -t waiter: " + deferOnOption + " nap ; set-option -t waiter: " + deferOnCreatedOption + " 1700000000"
	if len(got) != 1 || strings.Join(got[0], " ") != want {
		t.Fatalf("deferRelinkArgs = %v, want [%s]", got, want)
	}
}
