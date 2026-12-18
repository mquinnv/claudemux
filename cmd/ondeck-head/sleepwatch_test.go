package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// linkedSleeper is a sleep record deferred on ci@77.
func linkedSleeper(name string) sleepRecord {
	r := testSleepRecord(name, "sid-"+name)
	r.DeferOn, r.DeferOnCreated, r.DeferReason = "ci", "77", "the CI run"
	return r
}

func ciRow(state string) []fleetRow {
	return []fleetRow{{Name: "ci", Created: "77", State: state}}
}

func TestSleepWatchMarksSeenThenWakes(t *testing.T) {
	r := linkedSleeper("nap")
	var w deferWatch
	t0 := time.Unix(1_800_000_000, 0)
	if act, seen := sleepWatchStep(r, &w, ciRow("Thinking"), nil, t0, true, nil, false); !seen || act == watchClear || act == watchClearNudge {
		t.Fatalf("working blocker: act=%v seen=%v, want markSeen", act, seen)
	}
	r.DeferOnSeen = true // the lobby rewrote the record
	if act, seen := sleepWatchStep(r, &w, ciRow("Idle"), nil, t0.Add(time.Second), true, nil, false); act != watchNone || seen {
		t.Fatalf("stopped blocker, grace start: act=%v seen=%v, want none", act, seen)
	}
	if act, _ := sleepWatchStep(r, &w, ciRow("Idle"), nil, t0.Add(time.Second+deferGrace/2), true, nil, false); act != watchNone {
		t.Fatalf("inside the grace: act=%v, want none", act)
	}
	if act, _ := sleepWatchStep(r, &w, ciRow("Idle"), nil, t0.Add(2*time.Second+deferGrace), true, nil, false); act != watchClearNudge {
		t.Fatalf("past the grace: act=%v, want watchClearNudge", act)
	}
}

func TestSleepWatchNudgeOffClearsOnly(t *testing.T) {
	r := linkedSleeper("nap")
	r.DeferOnSeen = true
	var w deferWatch
	t0 := time.Unix(1_800_000_000, 0)
	sleepWatchStep(r, &w, ciRow("Idle"), nil, t0, false, nil, false)
	if act, _ := sleepWatchStep(r, &w, ciRow("Idle"), nil, t0.Add(deferGrace+time.Second), false, nil, false); act != watchClear {
		t.Fatalf("nudge off: act=%v, want watchClear", act)
	}
}

func TestSleepWatchSeenSurvivesRestart(t *testing.T) {
	r := linkedSleeper("nap")
	r.DeferOnSeen = true
	w := &deferWatch{} // a fresh lobby
	t0 := time.Unix(1_800_000_000, 0)
	if act, _ := sleepWatchStep(r, w, ciRow("Idle"), nil, t0, true, nil, false); act != watchNone {
		t.Fatalf("grace start: act=%v", act)
	}
	if act, _ := sleepWatchStep(r, w, ciRow("Idle"), nil, t0.Add(deferGrace+time.Second), true, nil, false); act != watchClearNudge {
		t.Fatalf("past the grace: act=%v, want watchClearNudge", act)
	}
}

func TestSleepWatchSleepingBlockerHolds(t *testing.T) {
	r := linkedSleeper("nap")
	r.DeferOnSeen = true
	var w deferWatch
	asleep := sleepingSet{"ci": "77"}
	t0 := time.Unix(1_800_000_000, 0)
	for _, d := range []time.Duration{0, deferGrace, 3 * deferGrace} {
		if act, seen := sleepWatchStep(r, &w, nil, asleep, t0.Add(d), true, nil, false); act != watchNone || seen {
			t.Fatalf("sleeping blocker at +%v: act=%v seen=%v, want hold", d, act, seen)
		}
	}
}

func TestSleepWatchNoLinkDoesNothing(t *testing.T) {
	r := testSleepRecord("nap", "sid-nap") // deferred, no link
	var w deferWatch
	t0 := time.Unix(1_800_000_000, 0)
	for _, d := range []time.Duration{0, 3 * deferGrace} {
		if act, seen := sleepWatchStep(r, &w, ciRow("Idle"), nil, t0.Add(d), true, nil, false); act != watchNone || seen {
			t.Fatalf("no link at +%v: act=%v seen=%v", d, act, seen)
		}
	}
}

// sleepWatchModel is swTestModel with the live blocker ci@77 in the given
// state and nap asleep, linked to it.
func sleepWatchModel(t *testing.T, rec sleepRecord, ciState string) (swModel, swSnapshotMsg) {
	t.Helper()
	m := swTestModel()
	m.snap.Sessions = append(m.snap.Sessions, swSession{Name: "ci", Created: 77, State: ciState})
	if err := writeSleepRecord(sleepDirFn(), rec); err != nil {
		t.Fatal(err)
	}
	return m, swSnapshotMsg{snap: m.snap, sleepers: []sleepRecord{rec}}
}

func useSleepDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := sleepDirFn
	sleepDirFn = func() string { return dir }
	t.Cleanup(func() { sleepDirFn = old })
	return dir
}

func TestLobbySleepWatchWritesSeen(t *testing.T) {
	dir := useSleepDir(t)
	recordWakes(t)
	m, msg := sleepWatchModel(t, linkedSleeper("nap"), "Thinking")
	msg.at = time.Now()
	next, _ := m.Update(msg)
	recs := readSleepRecords(dir)
	if len(recs) != 1 || !recs[0].DeferOnSeen {
		t.Fatalf("records = %+v, want nap marked seen", recs)
	}
	if !next.(swModel).sleepers["nap"].DeferOnSeen {
		t.Error("the shown record must carry the seen flag too")
	}
}

func TestLobbySleepWatchWakesWithNudge(t *testing.T) {
	for _, nudge := range []bool{true, false} {
		useSleepDir(t)
		calls := recordWakes(t)
		rec := linkedSleeper("nap")
		rec.DeferOnSeen = true
		m, msg := sleepWatchModel(t, rec, "Idle")
		m.deferAutoNudge = nudge
		t0 := time.Now()
		msg.at = t0
		next, _ := m.Update(msg)
		if len(*calls) != 0 {
			t.Fatalf("nudge=%v: woke at grace start: %+v", nudge, *calls)
		}
		msg.at = t0.Add(deferGrace + time.Second)
		next, _ = next.(swModel).Update(msg)
		if len(*calls) != 1 {
			t.Fatalf("nudge=%v: wakes = %+v, want one", nudge, *calls)
		}
		c := (*calls)[0]
		if nudge && (c.then != wakeNudge || c.note != deferNudgeText("ci", false, "the CI run")) {
			t.Errorf("nudge on: wake = %+v", c)
		}
		if !nudge && (c.then != wakeUndefer || c.note != "") {
			t.Errorf("nudge off: wake = %+v", c)
		}
		// In flight: later polls do not wake it again.
		msg.at = t0.Add(3 * deferGrace)
		next.(swModel).Update(msg)
		msg.at = t0.Add(5 * deferGrace)
		next.(swModel).Update(msg)
		if len(*calls) != 1 {
			t.Errorf("nudge=%v: a wake in flight woke again: %+v", nudge, *calls)
		}
	}
}

func TestLobbySleepWatchGoneBlockerNudgesGone(t *testing.T) {
	useSleepDir(t)
	calls := recordWakes(t)
	rec := linkedSleeper("nap")
	m, msg := sleepWatchModel(t, rec, "Idle")
	m.deferAutoNudge = true
	// ci is gone from the fleet.
	m.snap.Sessions = m.snap.Sessions[:len(m.snap.Sessions)-1]
	msg.snap = m.snap
	t0 := time.Now()
	msg.at = t0
	next, _ := m.Update(msg)
	msg.at = t0.Add(deferGrace + time.Second)
	next.(swModel).Update(msg)
	if len(*calls) != 1 || (*calls)[0].then != wakeNudge || (*calls)[0].note != deferNudgeText("ci", true, "the CI run") {
		t.Fatalf("wakes = %+v, want one gone nudge", *calls)
	}
}

// recordReconciles swaps the stale-record reconcile for a recorder.
func recordReconciles(t *testing.T) *[]sleepRecord {
	t.Helper()
	var got []sleepRecord
	old := swStaleReconcileCmd
	swStaleReconcileCmd = func(r sleepRecord) tea.Cmd {
		got = append(got, r)
		return func() tea.Msg { return nil }
	}
	t.Cleanup(func() { swStaleReconcileCmd = old })
	return &got
}

func TestLobbyStaleRecordGoesThroughReconcile(t *testing.T) {
	dir := useSleepDir(t)
	got := recordReconciles(t)
	stale := testSleepRecord("api", "sid-api")
	if err := writeSleepRecord(dir, stale); err != nil {
		t.Fatal(err)
	}
	m := swTestModel()
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), snap: m.snap,
		sleepers: []sleepRecord{stale}, liveIDs: map[string]string{"api": "sid-api"}})
	if len(*got) != 1 || (*got)[0].SessionName != "api" {
		t.Fatalf("reconciles = %+v, want api", *got)
	}
	if len(readSleepRecords(dir)) != 1 {
		t.Error("the Update loop must not delete the record itself")
	}
	// While it is in flight, the next poll does not start another.
	next.(swModel).Update(swSnapshotMsg{at: time.Now(), snap: m.snap,
		sleepers: []sleepRecord{stale}, liveIDs: map[string]string{"api": "sid-api"}})
	if len(*got) != 1 {
		t.Errorf("a reconcile in flight started again: %d", len(*got))
	}
	after, _ := next.(swModel).Update(swStaleReconciledMsg{name: "api"})
	if after.(swModel).waking["api"] {
		t.Error("a finished reconcile must leave the in-flight set")
	}
}

func TestStaleReconcileRelinksWaitersThenDeletes(t *testing.T) {
	s := &wakeStub{}
	stubWake(t, s)
	dir := sleepDirFn()
	stale := testSleepRecord("nap", "sid-nap")
	stale.Created = 100
	waiter := linkedSleeper("waiter")
	waiter.DeferOn, waiter.DeferOnCreated, waiter.DeferOnSeen = "nap", "100", true
	for _, r := range []sleepRecord{stale, waiter} {
		if err := writeSleepRecord(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	s.listing = strings.Join([]string{
		wakeListingLine("nap", "900", "1", "", ""), // already deferred: no mark write
		wakeListingLine("live", "5", "1", "nap", "100"),
	}, "\n") + "\n"
	msg := staleReconcileCmd(stale)().(swStaleReconciledMsg)
	if msg.name != "nap" || msg.err != nil {
		t.Fatalf("msg = %+v", msg)
	}
	want := wakeRelinkArgs("nap", "100", "900", []fleetRow{{Name: "live"}},
		map[string]deferLink{"live": {On: "nap", Created: "100"}})
	if !reflect.DeepEqual(s.ran, want) {
		t.Errorf("tmux writes = %q, want %q", s.ran, want)
	}
	recs := readSleepRecords(dir)
	if len(recs) != 1 || recs[0].SessionName != "waiter" {
		t.Fatalf("records = %+v, want only the waiter left", recs)
	}
	if recs[0].DeferOnCreated != "900" || recs[0].DeferOnSeen {
		t.Errorf("waiter record = %q/%v, want 900/unseen", recs[0].DeferOnCreated, recs[0].DeferOnSeen)
	}
}

func TestStaleReconcileKeepsRecordWhenListingFails(t *testing.T) {
	s := &wakeStub{listFails: 5}
	stubWake(t, s)
	stale := testSleepRecord("nap", "sid-nap")
	if err := writeSleepRecord(sleepDirFn(), stale); err != nil {
		t.Fatal(err)
	}
	msg := staleReconcileCmd(stale)().(swStaleReconciledMsg)
	if msg.err == nil {
		t.Error("a failed listing must come back as an error")
	}
	if len(readSleepRecords(sleepDirFn())) != 1 || len(s.ran) != 0 {
		t.Error("a failed listing must keep the record and write nothing")
	}
}

func TestStaleReconcileSameStampDoesNotUnsee(t *testing.T) {
	// A sleep whose kill failed: the session never restarted, so its
	// waiters' links are still right and keep their seen flag.
	s := &wakeStub{}
	stubWake(t, s)
	stale := testSleepRecord("nap", "sid-nap")
	stale.Created = 100
	if err := writeSleepRecord(sleepDirFn(), stale); err != nil {
		t.Fatal(err)
	}
	s.listing = strings.Join([]string{
		wakeListingLine("nap", "100", "1", "", ""), // already deferred: no mark write
		wakeListingLine("live", "5", "1", "nap", "100"),
	}, "\n") + "\n"
	staleReconcileCmd(stale)()
	if len(s.ran) != 0 {
		t.Errorf("tmux writes = %q, want none", s.ran)
	}
	if len(readSleepRecords(sleepDirFn())) != 0 {
		t.Error("the stale record must be deleted")
	}
}

func eventSleeper(name string) sleepRecord {
	r := testSleepRecord(name, "sid-"+name)
	r.DeferReason, r.DeferEvent, r.DeferEventSince = "@beejax-roll", "beejax-roll", "1000"
	return r
}

func TestSleepWatchEventEmitted(t *testing.T) {
	r := eventSleeper("nap")
	t0 := time.Unix(1_800_000_000, 0)
	newer := map[string]eventEntry{"beejax-roll": {Name: "beejax-roll", At: 2000}}
	var w deferWatch
	if act, _ := sleepWatchStep(r, &w, nil, nil, t0, true, newer, true); act != watchNone {
		t.Fatalf("grace start: act=%v", act)
	}
	if act, _ := sleepWatchStep(r, &w, nil, nil, t0.Add(deferGrace+time.Second), true, newer, true); act != watchClearNudge {
		t.Fatalf("past the grace: act=%v, want watchClearNudge", act)
	}
	older := map[string]eventEntry{"beejax-roll": {Name: "beejax-roll", At: 500}}
	w = deferWatch{}
	for _, d := range []time.Duration{0, deferGrace + time.Second, 3 * deferGrace} {
		if act, seen := sleepWatchStep(r, &w, nil, nil, t0.Add(d), true, older, true); act != watchNone || seen {
			t.Fatalf("older emit at +%v: act=%v seen=%v, want none", d, act, seen)
		}
	}
	// An unreadable log holds, whatever the last good map said.
	w = deferWatch{}
	for _, d := range []time.Duration{0, deferGrace + time.Second} {
		if act, _ := sleepWatchStep(r, &w, nil, nil, t0.Add(d), true, newer, false); act != watchNone {
			t.Fatalf("log unreadable at +%v: act=%v, want none", d, act)
		}
	}
}

func TestWatchSleepersEventNudgeText(t *testing.T) {
	useSleepDir(t)
	calls := recordWakes(t)
	path := t.TempDir() + "/events.jsonl"
	rec := eventSleeper("nap")
	m, msg := sleepWatchModel(t, rec, "Idle")
	m.deferAutoNudge = true
	m.events = newEventLogReader(path)
	if err := appendEvent(path, "beejax-roll", "image 4b2", time.UnixMilli(5000)); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	msg.at = t0
	next, _ := m.Update(msg)
	msg.at = t0.Add(deferGrace + time.Second)
	next.(swModel).Update(msg)
	if len(*calls) != 1 || (*calls)[0].then != wakeNudge ||
		(*calls)[0].note != deferEventNudgeText("beejax-roll", "image 4b2", "@beejax-roll") {
		t.Fatalf("wakes = %+v, want one event nudge", *calls)
	}
}

func TestWatchSleepersNoEventsReaderHolds(t *testing.T) {
	useSleepDir(t)
	calls := recordWakes(t)
	m, msg := sleepWatchModel(t, eventSleeper("nap"), "Idle")
	m.events = nil
	t0 := time.Now()
	msg.at = t0
	next, _ := m.Update(msg)
	msg.at = t0.Add(3 * deferGrace)
	next.(swModel).Update(msg)
	if len(*calls) != 0 {
		t.Errorf("woke with no event log: %+v", *calls)
	}
}
