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
	lost := []lostSession{lostRec("ci", "sid-ci", "/p", "", 1, false)}
	for _, o := range []*swRestoreOffer{{lost: lost}, {lost: lost, picking: true}, {lost: lost, busy: true}} {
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

// The hold covers only a blocker the offer lists as lost: a sleeper whose
// blocker had nothing to do with the reboot is judged normally, so an offer
// left up (ignored, or finished with failures) never parks it for good.
func TestLobbySleepWatchRestoreHoldIgnoresUnrelatedBlocker(t *testing.T) {
	useSleepDir(t)
	calls := recordWakes(t)
	m, msg := sleepWatchModel(t, linkedSleeper("nap"), "Idle")
	m.restoreScanned = true
	m.snap.Sessions = m.snap.Sessions[:len(m.snap.Sessions)-1] // ci gone
	msg.snap = m.snap
	m.restore = &swRestoreOffer{lost: []lostSession{lostRec("other", "sid-o", "/p", "", 1, false)}}
	t0 := time.Now()
	msg.at = t0
	next, _ := m.Update(msg)
	msg.at = t0.Add(deferGrace + time.Second)
	next.(swModel).Update(msg)
	if len(*calls) != 1 {
		t.Fatalf("wakes = %d, want the unrelated sleeper judged normally", len(*calls))
	}
}

// Once a lost blocker is live again (restored), the sleeper is judged
// against it normally, offer still up or not.
func TestLobbySleepWatchRestoredBlockerJudgedNormally(t *testing.T) {
	useSleepDir(t)
	recordWakes(t)
	rec := linkedSleeper("nap")
	m, msg := sleepWatchModel(t, rec, "Thinking") // ci@77 is live and working
	m.restoreScanned = true
	m.restore = &swRestoreOffer{lost: []lostSession{lostRec("ci", "sid-ci", "/p", "", 1, false)}, failed: []string{"x: boom"}, total: 2}
	msg.at = time.Now()
	next, _ := m.Update(msg)
	if !next.(swModel).sleepers["nap"].DeferOnSeen {
		t.Error("a live blocker must be judged (marked seen) despite the offer")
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
