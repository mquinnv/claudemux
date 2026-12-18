package main

import (
	"reflect"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

var linkA = deferLink{On: "blocker", Created: "100"}

func TestParseFleet(t *testing.T) {
	listing := "a\t1\tIdle\t1\tp\n" +
		"broken line\n" +
		"b\t2\tThinking\twait\t\n" +
		"c\t3\tIdle\t\tq"
	want := []fleetRow{
		{Name: "a", Created: "1", State: "Idle", Deferred: true, Parent: "p"},
		{Name: "b", Created: "2", State: "Thinking", Deferred: true},
		{Name: "c", Created: "3", State: "Idle", Parent: "q"},
	}
	if got := parseFleet(listing); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestJudgeBlocker(t *testing.T) {
	row := func(state string, deferred bool) []fleetRow {
		return []fleetRow{{Name: "blocker", Created: "100", State: state, Deferred: deferred}}
	}
	cases := []struct {
		name string
		rows []fleetRow
		seen bool
		want blockerVerdict
	}{
		{"working", row("Thinking", false), false, blockerWorking},
		{"idle seen", row("Idle", false), true, blockerStopped},
		{"idle unseen", row("Idle", false), false, blockerHold},
		{"asking seen", row("Asking", false), true, blockerStopped},
		{"awaiting seen", row("Awaiting", false), true, blockerStopped},
		{"tool:ask seen", row("Tool:AskUserQuestion", false), true, blockerStopped},
		// The account dialog stopped the blocker's turn before it ran.
		{"blocked seen", row("Blocked:account", false), true, blockerHold},
		{"blocked unseen", row("Blocked:account", false), false, blockerHold},
		{"blocked seen deferred", row("Blocked:account", true), true, blockerHold},
		{"blocked other reason seen", row("Blocked:other", false), true, blockerHold},
		{"idle seen deferred", row("Idle", true), true, blockerHold},
		{"starting seen", row("Starting", false), true, blockerHold},
		{"absent", nil, true, blockerGone},
	}
	for _, c := range cases {
		if got := judgeBlocker(linkA, c.seen, c.rows, true, nil); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestBlockerVerdictRecycledName(t *testing.T) {
	rows := []fleetRow{{Name: "blocker", Created: "999", State: "Thinking"}}
	if got := judgeBlocker(linkA, true, rows, true, nil); got != blockerGone {
		t.Fatalf("got %v want blockerGone", got)
	}
}

func TestBlockerVerdictUnreadable(t *testing.T) {
	if got := judgeBlocker(linkA, true, nil, false, nil); got != blockerHold {
		t.Fatalf("got %v want blockerHold", got)
	}
}

func stoppedIn(at time.Time) deferWatchInput {
	return deferWatchInput{
		Now:    at,
		Mark:   deferMark{Raw: "1", Link: linkA, Seen: true},
		MarkOK: true, Verdict: blockerStopped, NudgeEnabled: true,
	}
}

func TestDeferWatchGraceThenNudge(t *testing.T) {
	var w deferWatch
	for _, d := range []time.Duration{0, 19 * time.Second} {
		if act, _ := w.step(stoppedIn(t0.Add(d))); act != watchNone {
			t.Fatalf("at +%v got %v", d, act)
		}
	}
	in := stoppedIn(t0.Add(20 * time.Second))
	in.OwnIdle = true
	if act, _ := w.step(in); act != watchClearNudge {
		t.Fatalf("got %v want watchClearNudge", act)
	}
}

func TestDeferWatchNudgeOff(t *testing.T) {
	var w deferWatch
	w.step(stoppedIn(t0))
	in := stoppedIn(t0.Add(20 * time.Second))
	in.OwnIdle, in.NudgeEnabled = true, false
	if act, _ := w.step(in); act != watchClear {
		t.Fatalf("got %v want watchClear", act)
	}
}

func TestDeferWatchNotIdleNoNudge(t *testing.T) {
	var w deferWatch
	w.step(stoppedIn(t0))
	in := stoppedIn(t0.Add(20 * time.Second))
	if act, _ := w.step(in); act != watchClear {
		t.Fatalf("got %v want watchClear", act)
	}
}

// A waiter that was idle when the grace started and then starts a turn has
// moved on: the mark clears at once, without a nudge.
func TestDeferWatchOwnTurnClearsEarly(t *testing.T) {
	var w deferWatch
	if act, _ := w.step(stoppedIn(t0)); act != watchNone {
		t.Fatalf("at t0 got %v want none", act)
	}
	in := stoppedIn(t0.Add(5 * time.Second))
	in.OwnWorking = true
	if act, _ := w.step(in); act != watchClear {
		t.Fatalf("got %v want watchClear", act)
	}
}

// A waiter that is mid-turn when the blocker first reads stopped (a handoff
// still writing its summary, a chain's middle session just released) gets no
// early clear: the blocker may only be between turns. It waits the grace out
// and then clears without a nudge, even if it is idle by then, since it may
// have just handled the reply itself.
func TestDeferWatchMidTurnWaiterWaitsOutGrace(t *testing.T) {
	var w deferWatch
	in := stoppedIn(t0)
	in.OwnWorking = true
	if act, _ := w.step(in); act != watchNone {
		t.Fatalf("at t0 got %v want none", act)
	}
	in = stoppedIn(t0.Add(19 * time.Second))
	in.OwnWorking = true
	if act, _ := w.step(in); act != watchNone {
		t.Fatalf("at +19s got %v want none", act)
	}
	in = stoppedIn(t0.Add(20 * time.Second))
	in.OwnIdle = true
	if act, _ := w.step(in); act != watchClear {
		t.Fatalf("at +20s got %v want watchClear (no nudge)", act)
	}
}

// A mid-turn waiter whose blocker resumes during the grace abandons it, and a
// later stopped verdict starts a fresh one.
func TestDeferWatchMidTurnWaiterBlockerResumes(t *testing.T) {
	var w deferWatch
	in := stoppedIn(t0)
	in.OwnWorking = true
	if act, _ := w.step(in); act != watchNone {
		t.Fatalf("at t0 got %v want none", act)
	}
	in = stoppedIn(t0.Add(5 * time.Second))
	in.OwnWorking, in.Verdict = true, blockerWorking
	if act, _ := w.step(in); act != watchNone {
		t.Fatalf("blocker working: got %v want none", act)
	}
	w.step(stoppedIn(t0.Add(10 * time.Second)))
	if act, _ := w.step(stoppedIn(t0.Add(25 * time.Second))); act != watchNone {
		t.Fatalf("at +25s got %v want none (fresh grace from +10s)", act)
	}
	in = stoppedIn(t0.Add(30 * time.Second))
	in.OwnIdle = true
	if act, _ := w.step(in); act != watchClearNudge {
		t.Fatalf("at +30s got %v want watchClearNudge (fresh grace, idle at start)", act)
	}
}

func TestDeferWatchGoneWithNudge(t *testing.T) {
	var w deferWatch
	in := stoppedIn(t0)
	in.Verdict, in.OwnIdle = blockerGone, true
	w.step(in)
	in.Now = t0.Add(20 * time.Second)
	act, gone := w.step(in)
	if act != watchClearNudge || !gone {
		t.Fatalf("got %v gone=%v want watchClearNudge gone=true", act, gone)
	}
}

func TestDeferWatchBlockerResumes(t *testing.T) {
	var w deferWatch
	w.step(stoppedIn(t0))
	in := stoppedIn(t0.Add(5 * time.Second))
	in.Verdict = blockerWorking
	w.step(in)
	w.step(stoppedIn(t0.Add(10 * time.Second)))
	if act, _ := w.step(stoppedIn(t0.Add(29 * time.Second))); act != watchNone {
		t.Fatalf("at +29s got %v want none", act)
	}
	if act, _ := w.step(stoppedIn(t0.Add(30 * time.Second))); act != watchClear {
		t.Fatalf("at +30s got %v want watchClear", act)
	}
}

func TestDeferWatchMarksSeenOnce(t *testing.T) {
	var w deferWatch
	in := stoppedIn(t0)
	in.Verdict = blockerWorking
	in.Mark.Seen = false
	if act, _ := w.step(in); act != watchMarkSeen {
		t.Fatalf("unseen: got %v", act)
	}
	in.Mark.Seen = true
	if act, _ := w.step(in); act != watchNone {
		t.Fatalf("seen: got %v", act)
	}
}

func TestDeferWatchResetsOnLinkChange(t *testing.T) {
	var w deferWatch
	w.step(stoppedIn(t0))
	hold := stoppedIn(t0.Add(10 * time.Second))
	hold.Mark.Link = deferLink{On: "other", Created: "200"}
	hold.Verdict = blockerHold
	w.step(hold)
	b := stoppedIn(t0.Add(25 * time.Second))
	b.Mark.Link = hold.Mark.Link
	if act, _ := w.step(b); act != watchNone {
		t.Fatalf("got %v want none (fresh grace)", act)
	}
}

// A link swapped while a grace period runs, with the new link also stopped,
// must restart the clock rather than inherit the old one.
func TestDeferWatchLinkChangeWhileStopped(t *testing.T) {
	var w deferWatch
	w.step(stoppedIn(t0))
	b := stoppedIn(t0.Add(25 * time.Second))
	b.Mark.Link = deferLink{On: "other", Created: "200"}
	if act, _ := w.step(b); act != watchNone {
		t.Fatalf("got %v want none (fresh grace)", act)
	}
}

func TestDeferWatchSkipsFailedMarkRead(t *testing.T) {
	var w deferWatch
	w.step(stoppedIn(t0))
	bad := stoppedIn(t0.Add(25 * time.Second))
	bad.MarkOK = false
	if act, _ := w.step(bad); act != watchNone {
		t.Fatalf("failed read: got %v", act)
	}
	if act, _ := w.step(stoppedIn(t0.Add(26 * time.Second))); act != watchClear {
		t.Fatalf("next good poll: got %v want watchClear", act)
	}
}

func TestDeferWatchGoneFlag(t *testing.T) {
	var w deferWatch
	in := stoppedIn(t0)
	in.Verdict = blockerGone
	if _, gone := w.step(in); !gone {
		t.Fatal("gone should be true")
	}
}

func TestDeferWatchUnlinkedNever(t *testing.T) {
	var w deferWatch
	for i, v := range []blockerVerdict{blockerHold, blockerWorking, blockerStopped, blockerGone} {
		in := stoppedIn(t0.Add(time.Duration(i) * time.Minute))
		in.Mark.Link = deferLink{}
		in.Verdict = v
		if act, _ := w.step(in); act != watchNone {
			t.Fatalf("verdict %v: got %v", v, act)
		}
	}
}

func TestJudgeBlockerHoldsForSleeper(t *testing.T) {
	asleep := sleepingSetOf([]sleepRecord{{sessionRecord: sessionRecord{SessionName: "blocker"}, Created: 100}})
	if got := judgeBlocker(linkA, true, nil, true, asleep); got != blockerHold {
		t.Fatalf("got %v want blockerHold", got)
	}
}

func TestJudgeBlockerSleeperStampMismatchIsGone(t *testing.T) {
	asleep := sleepingSetOf([]sleepRecord{{sessionRecord: sessionRecord{SessionName: "blocker"}, Created: 999}})
	if got := judgeBlocker(linkA, true, nil, true, asleep); got != blockerGone {
		t.Fatalf("got %v want blockerGone", got)
	}
}

// A wait mark with no link (`ondeck-head defer --reason`) has no blocker to
// judge: no verdict may release it or type a nudge, however long it stands.
func TestDeferWatchUnlinkedWaitNeverReleases(t *testing.T) {
	var w deferWatch
	start := time.Unix(1763000000, 0)
	for _, v := range []blockerVerdict{blockerGone, blockerStopped, blockerWorking, blockerHold} {
		for _, after := range []time.Duration{0, deferGrace, 24 * time.Hour} {
			act, _ := w.step(deferWatchInput{
				Now: start.Add(after), Mark: deferMark{Raw: deferWaitValue, Reason: "CI"}, MarkOK: true,
				Verdict: v, OwnIdle: true, NudgeEnabled: true,
			})
			if act != watchNone {
				t.Errorf("verdict %v after %v: action %v, want none", v, after, act)
			}
		}
	}
}

func TestJudgeEvent(t *testing.T) {
	ev := deferEvent{Name: "roll", Since: "2000"}
	at := func(n string, ms int64) map[string]eventEntry {
		return map[string]eventEntry{n: {Name: n, At: ms, Note: "rolled"}}
	}
	cases := []struct {
		name   string
		latest map[string]eventEntry
		ok     bool
		want   blockerVerdict
	}{
		{"no entry", map[string]eventEntry{}, true, blockerHold},
		{"older", at("roll", 1999), true, blockerHold},
		{"equal", at("roll", 2000), true, blockerHold},
		{"newer", at("roll", 2001), true, blockerEmitted},
		{"unreadable", at("roll", 2001), false, blockerHold},
		{"other name", at("other", 2001), true, blockerHold},
	}
	for _, c := range cases {
		got, e := judgeEvent(ev, c.latest, c.ok)
		if got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
		if got == blockerEmitted && e.Note != "rolled" {
			t.Errorf("%s: entry note = %q", c.name, e.Note)
		}
	}
	if got, _ := judgeEvent(deferEvent{Name: "roll", Since: "x"}, at("roll", 5), true); got != blockerHold {
		t.Errorf("unparsable since: got %v want hold", got)
	}
}

func eventIn(at time.Time, name string, v blockerVerdict) deferWatchInput {
	return deferWatchInput{
		Now:    at,
		Mark:   deferMark{Raw: "1", Event: deferEvent{Name: name, Since: "1000"}},
		MarkOK: true, Verdict: v, NudgeEnabled: true, OwnIdle: true,
	}
}

func TestStepEventEmittedReleases(t *testing.T) {
	var w deferWatch
	if act, _ := w.step(eventIn(t0, "a", blockerEmitted)); act != watchNone {
		t.Fatalf("at t0 got %v want watchNone", act)
	}
	act, gone := w.step(eventIn(t0.Add(deferGrace), "a", blockerEmitted))
	if act != watchClearNudge || gone {
		t.Fatalf("got %v gone=%v want watchClearNudge, false", act, gone)
	}
}

func TestStepEventChangeAbandonsGrace(t *testing.T) {
	var w deferWatch
	w.step(eventIn(t0, "a", blockerEmitted))
	if act, _ := w.step(eventIn(t0.Add(deferGrace), "b", blockerEmitted)); act != watchNone {
		t.Fatalf("got %v want watchNone: a new event starts a new grace", act)
	}
}

func TestStepNoLinkNoEventResets(t *testing.T) {
	var w deferWatch
	w.step(eventIn(t0, "a", blockerEmitted))
	in := deferWatchInput{Now: t0.Add(time.Second), Mark: deferMark{Raw: "1"}, MarkOK: true, Verdict: blockerEmitted}
	if act, _ := w.step(in); act != watchNone {
		t.Fatalf("got %v want watchNone", act)
	}
	if !w.graceSince.IsZero() {
		t.Fatal("a free-text defer must reset the grace")
	}
}
