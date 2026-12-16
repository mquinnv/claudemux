package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// forgetModel is swSleeperModel with nap's record on disk.
func forgetModel(t *testing.T) swModel {
	t.Helper()
	dir := useSleepDir(t)
	m := swSleeperModel()
	if err := writeSleepRecord(dir, m.sleepers["nap"]); err != nil {
		t.Fatal(err)
	}
	return m
}

func pressX(t *testing.T, m swModel) swModel {
	t.Helper()
	next, _ := m.Update(keyRune('X'))
	return next.(swModel)
}

func TestLobbyForgetSleeperTakesTwoX(t *testing.T) {
	m := pressX(t, forgetModel(t))
	if !strings.Contains(m.undeferNote, "X again to forget nap") {
		t.Fatalf("note after one X = %q", m.undeferNote)
	}
	if len(readSleepRecords(sleepDirFn())) != 1 {
		t.Fatal("one X must not forget")
	}
	m = pressX(t, m)
	if len(readSleepRecords(sleepDirFn())) != 0 {
		t.Fatal("the second X must delete the record")
	}
	if _, ok := m.sleepers["nap"]; ok {
		t.Error("the forgotten sleeper must leave m.sleepers")
	}
	if _, ok := m.snap.session("nap"); ok {
		t.Error("the forgotten sleeper's row must go")
	}
}

func TestLobbyForgetDisarmedByOtherKey(t *testing.T) {
	m := pressX(t, forgetModel(t))
	next, _ := m.Update(keyRune('v'))
	m = pressX(t, next.(swModel))
	if len(readSleepRecords(sleepDirFn())) != 1 {
		t.Fatal("X, another key, X must only arm again")
	}
	if !strings.Contains(m.undeferNote, "X again to forget nap") {
		t.Errorf("note = %q, want armed again", m.undeferNote)
	}
}

func TestLobbyForgetArmExpires(t *testing.T) {
	m := pressX(t, forgetModel(t))
	m.forgetArmAt = time.Now().Add(-2 * sleepForgetWindow)
	pressX(t, m)
	if len(readSleepRecords(sleepDirFn())) != 1 {
		t.Fatal("an X past the window must only arm again")
	}
}

func TestLobbyForgetOnlyOnSleepers(t *testing.T) {
	m := forgetModel(t)
	m.sel = 0 // api, awake
	m = pressX(t, pressX(t, m))
	if len(readSleepRecords(sleepDirFn())) != 1 || m.forgetArm != "" {
		t.Error("X on an awake row must do nothing")
	}
}

func TestSwitchboardHelpListsForget(t *testing.T) {
	if !slices.Contains(switchboardShortcuts, "X Forget a sleeper (twice)") {
		t.Error("the lobby help must list X")
	}
}

// A failed auto-wake is not retried every grace: the watch stops waking
// that name until a manual wake or a changed record.
func TestLobbyAutoWakeBacksOffAfterFailure(t *testing.T) {
	useSleepDir(t)
	calls := recordWakes(t)
	rec := linkedSleeper("nap")
	m, msg := sleepWatchModel(t, rec, "Idle")
	m.snap.Sessions = m.snap.Sessions[:len(m.snap.Sessions)-1] // ci gone
	msg.snap = m.snap
	t0 := time.Now()
	poll := func(m swModel, d time.Duration) swModel {
		msg.at = t0.Add(d)
		next, _ := m.Update(msg)
		return next.(swModel)
	}
	m = poll(m, 0)
	m = poll(m, deferGrace+time.Second)
	if len(*calls) != 1 {
		t.Fatalf("wakes = %d, want the first auto-wake", len(*calls))
	}
	next, _ := m.Update(swWokeMsg{name: "nap", then: (*calls)[0].then, note: (*calls)[0].note, err: errors.New("launcher: boom")})
	m = next.(swModel)
	for _, d := range []time.Duration{2 * deferGrace, 3*deferGrace + time.Second, 5 * deferGrace, 7 * deferGrace} {
		m = poll(m, d)
	}
	if len(*calls) != 1 {
		t.Fatalf("wakes = %d after a failed auto-wake, want no retry", len(*calls))
	}
	// A manual wake still works, and clears the backoff.
	for i, s := range m.snap.Sessions {
		if s.Name == "nap" {
			m.sel = i
		}
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(swModel)
	if len(*calls) != 2 {
		t.Fatalf("wakes = %d, want the manual wake", len(*calls))
	}
	if _, ok := m.autoWakeFailed["nap"]; ok {
		t.Error("a manual wake must clear the backoff")
	}
}

func TestLobbyAutoWakeBackoffEndsWhenRecordChanges(t *testing.T) {
	useSleepDir(t)
	calls := recordWakes(t)
	rec := linkedSleeper("nap")
	m, msg := sleepWatchModel(t, rec, "Idle")
	m.snap.Sessions = m.snap.Sessions[:len(m.snap.Sessions)-1]
	msg.snap = m.snap
	m.autoWakeFailed = map[string]int64{"nap": rec.SleptAt - 100} // an older sleep's failure
	t0 := time.Now()
	msg.at = t0
	next, _ := m.Update(msg)
	msg.at = t0.Add(deferGrace + time.Second)
	next.(swModel).Update(msg)
	if len(*calls) != 1 {
		t.Fatalf("wakes = %d, want the watch to resume for a changed record", len(*calls))
	}
}

func TestWakeLaunchDirGoneSaysForget(t *testing.T) {
	m := swSleeperModel()
	done := make(chan error, 1)
	m.wakeWaiters = map[string][]chan error{"nap": {done}}
	next, _ := m.Update(swWokeMsg{name: "nap", then: wakeSwitch, err: errLaunchDirGone})
	if note := next.(swModel).undeferNote; !strings.HasSuffix(note, "launch dir gone · X X to forget") {
		t.Errorf("note = %q", note)
	}
	if err := <-done; err == nil || !strings.HasSuffix(err.Error(), "launch dir gone · X X to forget") {
		t.Errorf("phone error = %v", err)
	}
}
