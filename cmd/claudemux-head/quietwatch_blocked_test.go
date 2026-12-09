package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// quietUp returns a watch that has just seen dialog on a quiet transcript,
// with the anchor and the instant of that sighting.
func quietUp(t *testing.T, dialog quietDialog) (w quietWatch, last, now time.Time) {
	t.Helper()
	last = time.Date(2026, 12, 2, 19, 59, 8, 0, time.UTC)
	now = last.Add(quietAfter)
	if !w.probeDue(true, last, "%1", now) {
		t.Fatal("first probe not due")
	}
	w.probing = true
	w.observe(last, dialog, true, now)
	if !w.up || w.dialog != dialog {
		t.Fatalf("up/dialog = %v/%v after a hit, want true/%v", w.up, w.dialog, dialog)
	}
	return w, last, now
}

// The permission dialog can be replaced by the account dialog without the
// transcript moving. That is a new dialog: Since restarts and the state is
// Blocked, not the Awaiting the first sighting gave.
func TestQuietWatchDialogKindChanges(t *testing.T) {
	w, last, now := quietUp(t, quietPermissionDialog)
	if got := quietOverride(State{Kind: StateThinking}, w); got.Kind != StateAwaiting {
		t.Fatalf("override = %v, want Awaiting", got.Kind)
	}

	later := now.Add(quietProbeWhileUp)
	w.probing = true
	w.observe(last, quietAccountDialog, true, later)
	if !w.upSince.Equal(later) {
		t.Errorf("upSince = %v, want %v: a different dialog is a new sighting", w.upSince, later)
	}
	got := quietOverride(State{Kind: StateThinking}, w)
	if got.Kind != StateBlocked || got.ToolName != blockedAccount || !got.Since.Equal(later) {
		t.Errorf("override = %+v, want Blocked: account since %v", got, later)
	}
	if w.interval != quietProbeWhileUp {
		t.Errorf("interval = %v, want %v", w.interval, quietProbeWhileUp)
	}
}

// Both upgrades are verdicts from the pane, not from a transcript timestamp,
// so both are Anchored.
func TestQuietOverrideAnchored(t *testing.T) {
	since := time.Unix(100, 0)
	for _, k := range []StateKind{StateIdle, StateThinking, StateTool} {
		w := quietWatch{up: true, dialog: quietAccountDialog, upSince: since}
		got := quietOverride(State{Kind: k}, w)
		if got.Kind != StateBlocked || !got.Anchored {
			t.Errorf("%v under the account dialog: %+v, want Blocked and Anchored", k, got)
		}
	}
	w := quietWatch{up: true, dialog: quietPermissionDialog, upSince: since}
	if got := quietOverride(State{Kind: StateThinking}, w); got.Kind != StateAwaiting || !got.Anchored {
		t.Errorf("Thinking under a permission dialog: %+v, want Awaiting and Anchored", got)
	}
	// A state the watch leaves alone comes back as it went in.
	if got := quietOverride(State{Kind: StateAsking}, w); got.Anchored {
		t.Errorf("Asking came back Anchored: %+v", got)
	}
}

// The account dialog on an Idle session, answered: the next capture finds no
// dialog and the session reads Idle again, with the watch on quietProbeFirst.
func TestQuietWatchIdleDialogLeaves(t *testing.T) {
	w, last, now := quietUp(t, quietAccountDialog)
	idle := State{Kind: StateIdle, Since: last}
	if got := quietOverride(idle, w); got.Kind != StateBlocked {
		t.Fatalf("override = %v, want Blocked", got.Kind)
	}

	gone := now.Add(quietProbeWhileUp)
	if !w.probeDue(true, last, "%1", gone) {
		t.Fatal("not probed again while the dialog was up")
	}
	w.probing = true
	w.observe(last, quietNoDialog, true, gone)
	if w.up || w.dialog != quietNoDialog {
		t.Errorf("up/dialog = %v/%v after the dialog left", w.up, w.dialog)
	}
	if got := quietOverride(idle, w); got.Kind != StateIdle || !got.Since.Equal(last) {
		t.Errorf("override after the dialog left = %+v, want the Idle state untouched", got)
	}
	if w.interval != quietProbeFirst {
		t.Errorf("interval = %v, want %v", w.interval, quietProbeFirst)
	}
	if w.probeDue(true, last, "%1", gone.Add(quietProbeWhileUp)) {
		t.Error("still probing at the while-up interval after the dialog left")
	}
}

// The suspicion that armed an Idle session goes away with the transcript
// unmoved (rebind(false, …)): the watch forgets the dialog, stops probing,
// and a capture still in flight for the old anchor does not bring it back.
func TestQuietWatchDisarmClears(t *testing.T) {
	w, last, now := quietUp(t, quietAccountDialog)
	idle := State{Kind: StateIdle}

	w.probing = true // a capture is in flight when the session is disarmed
	later := now.Add(quietProbeWhileUp)
	if w.probeDue(false, last, "%1", later) {
		t.Error("probed a disarmed session")
	}
	if w.up || w.dialog != quietNoDialog || !w.anchor.IsZero() {
		t.Errorf("watch after a disarm = %+v, want it cleared", w)
	}
	if !w.probing {
		t.Error("disarm forgot the capture in flight")
	}
	if got := quietOverride(idle, w); got.Kind != StateIdle {
		t.Errorf("override after a disarm = %v, want Idle", got.Kind)
	}

	w.observe(last, quietAccountDialog, true, later)
	if w.up || w.probing {
		t.Errorf("late capture after a disarm: up=%v probing=%v, want both false", w.up, w.probing)
	}
	if got := quietOverride(idle, w); got.Kind != StateIdle {
		t.Errorf("override after a late capture = %v, want Idle", got.Kind)
	}
}

// One failed capture says nothing: the dialog stays, Since stays, and the
// watch looks again at the while-up interval. A success in between starts the
// count over.
func TestQuietWatchFailedCaptureKeepsDialog(t *testing.T) {
	w, last, now := quietUp(t, quietAccountDialog)
	idle := State{Kind: StateIdle}

	for i := 1; i < quietProbeMaxFails; i++ {
		now = now.Add(quietProbeWhileUp)
		w.probing = true
		w.observe(last, quietNoDialog, false, now)
		if w.probing {
			t.Fatalf("failure %d: still marked probing", i)
		}
		if got := quietOverride(idle, w); got.Kind != StateBlocked {
			t.Fatalf("failure %d: override = %v, want Blocked", i, got.Kind)
		}
		if w.interval != quietProbeWhileUp || !w.nextAt.Equal(now.Add(quietProbeWhileUp)) {
			t.Fatalf("failure %d: interval/nextAt = %v/%v", i, w.interval, w.nextAt)
		}
	}
	first := w.upSince

	// A capture that works resets the count, so the same number of failures
	// again still does not drop the dialog.
	now = now.Add(quietProbeWhileUp)
	w.observe(last, quietAccountDialog, true, now)
	if !w.upSince.Equal(first) {
		t.Errorf("upSince moved to %v on a repeat sighting", w.upSince)
	}
	for i := 1; i < quietProbeMaxFails; i++ {
		now = now.Add(quietProbeWhileUp)
		w.observe(last, quietNoDialog, false, now)
	}
	if got := quietOverride(idle, w); got.Kind != StateBlocked || !got.Since.Equal(first) {
		t.Errorf("override = %+v, want Blocked since %v", got, first)
	}
}

// A pane that stays unreadable is not showing a dialog to anyone: after
// quietProbeMaxFails failures in a row the watch stops saying Blocked and
// goes back to quietProbeFirst. If the pane comes back with the dialog, it is
// found again as a new sighting.
func TestQuietWatchFailedCapturesDropDialog(t *testing.T) {
	w, last, now := quietUp(t, quietAccountDialog)
	idle := State{Kind: StateIdle}

	for i := 0; i < quietProbeMaxFails; i++ {
		now = now.Add(quietProbeWhileUp)
		w.observe(last, quietNoDialog, false, now)
	}
	if w.up || w.dialog != quietNoDialog || !w.upSince.IsZero() {
		t.Errorf("watch after %d failures = %+v, want the dialog dropped", quietProbeMaxFails, w)
	}
	if got := quietOverride(idle, w); got.Kind != StateIdle {
		t.Errorf("override = %v, want Idle", got.Kind)
	}
	if w.interval != quietProbeFirst || !w.nextAt.Equal(now.Add(quietProbeFirst)) {
		t.Errorf("interval/nextAt = %v/%v, want quietProbeFirst from now", w.interval, w.nextAt)
	}

	// Further failures keep that interval and assert nothing.
	now = now.Add(quietProbeFirst)
	w.observe(last, quietNoDialog, false, now)
	if w.up || w.interval != quietProbeFirst {
		t.Errorf("up/interval after another failure = %v/%v", w.up, w.interval)
	}

	// The pane is readable again and the dialog is still there.
	now = now.Add(quietProbeFirst)
	w.observe(last, quietAccountDialog, true, now)
	if got := quietOverride(idle, w); got.Kind != StateBlocked || !got.Since.Equal(now) {
		t.Errorf("override = %+v, want Blocked since %v", got, now)
	}
}

// A failed capture with no dialog up leaves the watch where it was: nothing
// asserted, the backoff interval unchanged (the first interval when there was
// none yet).
func TestQuietWatchFailedCaptureNoDialog(t *testing.T) {
	last := time.Date(2026, 12, 2, 19, 59, 8, 0, time.UTC)
	now := last.Add(quietAfter)
	var w quietWatch
	w.probeDue(true, last, "%1", now)
	w.probing = true
	w.observe(last, quietNoDialog, false, now)
	if w.up || w.probing || w.fails != 0 {
		t.Errorf("watch after a failed first capture = %+v", w)
	}
	if w.interval != quietProbeFirst || !w.nextAt.Equal(now.Add(quietProbeFirst)) {
		t.Errorf("interval/nextAt = %v/%v", w.interval, w.nextAt)
	}

	// Two misses, then failures: the interval the misses backed off to (doubled
	// twice by then) is kept, however many.
	w.observe(last, quietNoDialog, true, now)
	w.observe(last, quietNoDialog, true, now)
	want := w.interval
	for i := 0; i < 2*quietProbeMaxFails; i++ {
		w.observe(last, quietNoDialog, false, now)
	}
	if w.interval != want || w.up {
		t.Errorf("interval/up after failures = %v/%v, want %v/false", w.interval, w.up, want)
	}
}

// The capture-failure log: the first failure of a run is logged, the rest are
// counted until quietProbeLogEvery has passed, and a success starts over.
func TestQuietProbeLogRateLimit(t *testing.T) {
	now := time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)
	var l quietProbeLog
	if log, skipped := l.failed(now); !log || skipped != 0 {
		t.Fatalf("first failure: log=%v skipped=%d, want true/0", log, skipped)
	}
	for i := 1; i <= 5; i++ {
		if log, _ := l.failed(now.Add(time.Duration(i) * quietProbeWhileUp)); log {
			t.Fatalf("failure %d logged inside the window", i)
		}
	}
	if log, skipped := l.failed(now.Add(quietProbeLogEvery)); !log || skipped != 5 {
		t.Errorf("after the window: log=%v skipped=%d, want true/5", log, skipped)
	}
	if log, _ := l.failed(now.Add(quietProbeLogEvery + time.Second)); log {
		t.Error("logged twice inside the second window")
	}

	l.succeeded()
	if log, skipped := l.failed(now.Add(quietProbeLogEvery + 2*time.Second)); !log || skipped != 0 {
		t.Errorf("first failure after a success: log=%v skipped=%d, want true/0", log, skipped)
	}
}

// With the account dialog up, a transcript that moves keeps the dialog and its
// first sighting, adopts the new anchor and makes a capture due at once. That
// capture decides: the dialog still there keeps upSince, no dialog clears it.
// A capture still in flight for the old anchor counts only if it found no
// dialog.
func TestQuietWatchAccountDialogSurvivesTranscriptMove(t *testing.T) {
	w, last, now := quietUp(t, quietAccountDialog)
	since := w.upSince

	moved := now.Add(time.Second)
	w.probing = true // a capture for the old anchor is in flight
	w.rebind(true, moved)
	if !w.up || w.dialog != quietAccountDialog || !w.upSince.Equal(since) {
		t.Fatalf("watch after the transcript moved = %+v, want the dialog kept since %v", w, since)
	}
	if !w.anchor.Equal(moved) {
		t.Errorf("anchor = %v, want the new one %v", w.anchor, moved)
	}
	if got := quietOverride(State{Kind: StateIdle}, w); got.Kind != StateBlocked || !got.Since.Equal(since) {
		t.Errorf("override = %+v, want Blocked since %v", got, since)
	}

	// The capture in flight was taken for the old anchor. One that found no
	// dialog clears it, and the watch backs off on the new anchor.
	stale := w
	stale.observe(last, quietNoDialog, true, moved)
	if stale.up || stale.dialog != quietNoDialog || stale.probing {
		t.Errorf("stale capture with no dialog: watch = %+v, want the dialog cleared", stale)
	}
	if !stale.anchor.Equal(moved) || stale.interval != quietProbeFirst || !stale.nextAt.Equal(moved.Add(quietProbeFirst)) {
		t.Errorf("stale capture with no dialog: anchor/interval/nextAt = %v/%v/%v, want the slow interval on the new anchor",
			stale.anchor, stale.interval, stale.nextAt)
	}

	// One that still shows the dialog, or failed, changes nothing but probing.
	for i := 0; i < quietProbeMaxFails; i++ {
		w.probing = true
		w.observe(last, quietNoDialog, false, moved)
	}
	if !w.up || w.fails != 0 || w.probing {
		t.Fatalf("stale failed captures: up=%v fails=%d probing=%v, want true/0/false", w.up, w.fails, w.probing)
	}
	w.probing = true
	w.observe(last, quietAccountDialog, true, moved)
	if !w.up || !w.upSince.Equal(since) || !w.nextAt.IsZero() || w.probing {
		t.Fatalf("stale capture showing the dialog: watch = %+v, want it unchanged with a capture still due", w)
	}
	if !w.probeDue(true, moved, "%1", moved) {
		t.Fatal("no capture due at once after the transcript moved")
	}

	// Still there: same sighting, back on the while-up interval.
	still := w
	still.probing = true
	still.observe(moved, quietAccountDialog, true, moved)
	if !still.up || !still.upSince.Equal(since) || !still.nextAt.Equal(moved.Add(quietProbeWhileUp)) {
		t.Errorf("watch after a confirming capture = %+v, want up since %v", still, since)
	}

	// Gone: the watch lets go and backs off.
	w.probing = true
	w.observe(moved, quietNoDialog, true, moved)
	if w.up || w.dialog != quietNoDialog {
		t.Errorf("up/dialog = %v/%v after a capture with no dialog", w.up, w.dialog)
	}
	if w.interval != quietProbeFirst || !w.nextAt.Equal(moved.Add(quietProbeFirst)) {
		t.Errorf("interval/nextAt = %v/%v, want the slow interval", w.interval, w.nextAt)
	}

	// A permission dialog still starts over when the transcript moves.
	p, _, pnow := quietUp(t, quietPermissionDialog)
	p.rebind(true, pnow.Add(time.Second))
	if p.up {
		t.Error("a permission dialog survived the transcript moving")
	}
}

// tmuxOnPath puts a tmux on PATH that prints the named fixture (a testdata
// name, or an absolute path) for capture-pane and fails any other command, or
// fails every command when fixture is "". PATH holds nothing else.
func tmuxOnPath(t *testing.T, fixture string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho 'no server running' >&2\nexit 1\n"
	if fixture != "" {
		abs := fixture
		if !filepath.IsAbs(abs) {
			var err error
			if abs, err = filepath.Abs(filepath.Join("testdata", fixture)); err != nil {
				t.Fatal(err)
			}
		}
		script = "#!/bin/sh\n[ \"$1\" = capture-pane ] || exit 1\nexec /bin/cat '" + abs + "'\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Cleanup(quietCaptureLog.succeeded) // a failed capture must not leave its run open for other tests
}

// quietProbeCmd classifies what it captured with quietDialogOn, so the account
// dialog and a permission dialog come back as themselves, and a capture that
// fails, or succeeds blank, comes back as ok=false with the reason.
func TestQuietProbeCmdClassifies(t *testing.T) {
	anchor := time.Date(2026, 12, 2, 19, 59, 8, 0, time.UTC)
	for fixture, want := range map[string]quietDialog{
		"dialog_account.txt":         quietAccountDialog,
		"dialog_permit_bash.txt":     quietPermissionDialog,
		"dialog_permit_subagent.txt": quietPermissionDialog,
		"prompt_empty.txt":           quietNoDialog,
	} {
		t.Run(fixture, func(t *testing.T) {
			tmuxOnPath(t, fixture)
			msg, isProbe := quietProbeCmd("%9", anchor)().(quietProbeMsg)
			if !isProbe {
				t.Fatal("quietProbeCmd did not return a quietProbeMsg")
			}
			if !msg.ok || msg.err != nil || msg.dialog != want || !msg.anchor.Equal(anchor) {
				t.Errorf("msg = %+v, want dialog %v, ok, for anchor %v", msg, want, anchor)
			}
		})
	}

	t.Run("capture fails", func(t *testing.T) {
		tmuxOnPath(t, "")
		msg := quietProbeCmd("%9", anchor)().(quietProbeMsg)
		if msg.ok || msg.err == nil || msg.dialog != quietNoDialog || !msg.anchor.Equal(anchor) {
			t.Errorf("msg = %+v, want ok=false with an error for anchor %v", msg, anchor)
		}
	})

	t.Run("capture is blank", func(t *testing.T) {
		blank := filepath.Join(t.TempDir(), "blank.txt")
		if err := os.WriteFile(blank, []byte("\n   \n\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		tmuxOnPath(t, blank)
		msg := quietProbeCmd("%9", anchor)().(quietProbeMsg)
		if msg.ok || !errors.Is(msg.err, errPaneBlank) || msg.dialog != quietNoDialog || !msg.anchor.Equal(anchor) {
			t.Errorf("msg = %+v, want ok=false with errPaneBlank for anchor %v", msg, anchor)
		}
		// So it counts toward quietProbeMaxFails and does not clear the dialog.
		w, last, now := quietUp(t, quietAccountDialog)
		w.observe(last, msg.dialog, msg.ok, now.Add(quietProbeWhileUp))
		if !w.up || w.dialog != quietAccountDialog || w.fails != 1 {
			t.Errorf("watch after one blank capture = %+v, want the dialog kept with one failure counted", w)
		}
	})
}
