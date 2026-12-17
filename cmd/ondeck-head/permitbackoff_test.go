package main

import (
	"testing"
	"time"
)

// dueTimes runs the watch's probe schedule tick by tick from `from` for d,
// answering every probe with the dialog still up, and returns the ticks a
// probe went out on, as offsets from the first sighting.
func dueTimes(w *permitWatch, mk permitMarker, start, from time.Time, d time.Duration) []time.Duration {
	var out []time.Duration
	for at := from; at.Before(from.Add(d)); at = at.Add(time.Second) {
		if w.probeDue(mk, "%1", at) {
			out = append(out, at.Sub(start))
			w.observe(mk.At, true, true)
		}
	}
	return out
}

// While a dialog stays up it is probed every permitProbeWhileUp, and after
// permitProbeSlowAfter every permitProbeSlow, not on every tick.
func TestPermitWatchBacksOffWhileTheDialogStaysUp(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	mk := permitMarker{At: start, Tool: "Bash"}
	var w permitWatch
	if !w.probeDue(mk, "%1", start) {
		t.Fatal("no first probe")
	}
	w.observe(mk.At, true, true)

	early := dueTimes(&w, mk, start, start.Add(time.Second), 30*time.Second)
	if len(early) < 8 || len(early) > 11 {
		t.Errorf("%d probes in the first 30s (%v), want one about every %v", len(early), early, permitProbeWhileUp)
	}
	late := dueTimes(&w, mk, start, start.Add(permitProbeSlowAfter+time.Minute), time.Minute)
	if len(late) < 3 || len(late) > 5 {
		t.Errorf("%d probes in a minute after %v (%v), want one about every %v", len(late), permitProbeSlowAfter, late, permitProbeSlow)
	}
	if permitProbeWhileUp > 3*time.Second || permitProbeSlow > 15*time.Second {
		t.Errorf("intervals %v / %v, want about 3s then 15s", permitProbeWhileUp, permitProbeSlow)
	}
}

// An answer that moves the transcript (a denial's error result, the
// approved tool finishing) is checked at the next tick, not at the next
// scheduled probe.
func TestPermitWatchProbesAtOnceWhenTheTranscriptMoves(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	mk := permitMarker{At: start, Tool: "Bash"}
	var w permitWatch
	w.transcriptMoved(start)
	w.probeDue(mk, "%1", start)
	w.observe(mk.At, true, true)
	now := start.Add(permitProbeSlowAfter + time.Minute)
	dueTimes(&w, mk, start, now, 2*time.Second) // a probe just went out
	now = now.Add(2 * time.Second)
	if w.probeDue(mk, "%1", now) {
		t.Fatal("a probe is due with nothing changed, before the interval")
	}
	w.transcriptMoved(start) // same newest record: nothing moved
	if w.probeDue(mk, "%1", now) {
		t.Error("an unchanged transcript made a probe due")
	}
	w.transcriptMoved(now)
	if !w.probeDue(mk, "%1", now) {
		t.Error("a moved transcript did not make a probe due")
	}
	w.observe(mk.At, false, true)
	if w.confirmed(mk) {
		t.Error("the answered dialog is still confirmed")
	}
}
