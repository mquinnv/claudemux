package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

type wakeCall struct {
	rec  sleepRecord
	then wakeThen
	note string
}

// recordWakes swaps swWakeCmd for a recorder.
func recordWakes(t *testing.T) *[]wakeCall {
	t.Helper()
	var calls []wakeCall
	old := swWakeCmd
	swWakeCmd = func(r sleepRecord, cfg ClaudeConfig, then wakeThen, note string) tea.Cmd {
		calls = append(calls, wakeCall{r, then, note})
		return func() tea.Msg { return nil }
	}
	t.Cleanup(func() { swWakeCmd = old })
	return &calls
}

// swSleeperModel is swTestModel with the sleeper nap shown and selected.
func swSleeperModel() swModel {
	m := swTestModel()
	rec := testSleepRecord("nap", "sid-1")
	m.snap.Sessions = append(m.snap.Sessions, sleeperSession(rec))
	m.sleepers = map[string]sleepRecord{"nap": rec}
	for i, s := range m.snap.Sessions {
		if s.Name == "nap" {
			m.sel = i
		}
	}
	return m
}

func typeText(m swModel, text string) swModel {
	for _, r := range text {
		next, _ := m.Update(keyRune(r))
		m = next.(swModel)
	}
	return m
}

func TestLobbySOnSleepingRowOpensUnblocked(t *testing.T) {
	calls := recordWakes(t)
	next, _ := swSleeperModel().Update(keyRune('s'))
	m := next.(swModel)
	if !m.deferring || !m.deferClearing || !m.deferWaking || m.deferName != "nap" {
		t.Fatalf("deferring/clearing/waking/name = %v/%v/%v/%q", m.deferring, m.deferClearing, m.deferWaking, m.deferName)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "◆ unblocked: ") || strings.Contains(view, "can't send") {
		t.Errorf("status line wants the unblocked prompt, no can't-send footer:\n%s", view)
	}
	m = typeText(m, "done")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || len(*calls) != 1 {
		t.Fatalf("enter must wake: calls %v", *calls)
	}
	c := (*calls)[0]
	if c.rec.SessionName != "nap" || c.then != wakeUndefer || c.note != undeferMessage("Ana's review", "done") {
		t.Errorf("wake = %+v", c)
	}
	if got := next.(swModel); got.deferring || !got.waking["nap"] {
		t.Errorf("prompt must close and the wake be in flight: %v/%v", got.deferring, got.waking)
	}

	// A blank line wakes and undefers silently.
	*calls = nil
	next, _ = swSleeperModel().Update(keyRune('s'))
	next.(swModel).Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(*calls) != 1 || (*calls)[0].then != wakeUndefer || (*calls)[0].note != "" {
		t.Errorf("blank enter = %+v", *calls)
	}
}

func TestLobbyCapitalSOnSleepingRowEditsRecord(t *testing.T) {
	calls := recordWakes(t)
	dir := t.TempDir()
	old := sleepDirFn
	sleepDirFn = func() string { return dir }
	defer func() { sleepDirFn = old }()
	m := swSleeperModel()
	if err := writeSleepRecord(dir, m.sleepers["nap"]); err != nil {
		t.Fatal(err)
	}
	m.snap.Sessions[0].Created = 42 // api, so naming it links
	next, _ := m.Update(keyRune('S'))
	m = next.(swModel)
	if !m.deferring || m.deferClearing || m.deferInput != "Ana's review" {
		t.Fatalf("deferring/clearing/input = %v/%v/%q", m.deferring, m.deferClearing, m.deferInput)
	}
	m.deferInput = "api"
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(*calls) != 0 {
		t.Errorf("S on a sleeper must not wake it: %+v", *calls)
	}
	if next.(swModel).deferring {
		t.Error("the prompt must close")
	}
	recs := readSleepRecords(dir)
	if len(recs) != 1 || recs[0].DeferReason != "api" || recs[0].DeferOn != "api" || recs[0].DeferOnCreated != "42" {
		t.Errorf("record = %+v", recs)
	}

	// A plain reword keeps the recorded link.
	next, _ = next.(swModel).Update(keyRune('S'))
	m = next.(swModel)
	m.deferInput = "still Ana"
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	recs = readSleepRecords(dir)
	if len(recs) != 1 || recs[0].DeferReason != "still Ana" || recs[0].DeferOn != "api" {
		t.Errorf("reworded record = %+v", recs)
	}
}

func TestLobbyEnterOnSleepingRowWakes(t *testing.T) {
	calls := recordWakes(t)
	next, cmd := swSleeperModel().Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || len(*calls) != 1 || (*calls)[0].then != wakeSwitch || (*calls)[0].note != "" {
		t.Fatalf("enter = %+v", *calls)
	}
	// A second enter while the first is in flight does nothing.
	if _, cmd := next.(swModel).Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil || len(*calls) != 1 {
		t.Errorf("second enter woke again: %+v", *calls)
	}
	// Find-mode enter wakes too.
	*calls = nil
	m := swSleeperModel()
	m.startFind()
	m = typeText(m, "nap")
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd == nil || len(*calls) != 1 || (*calls)[0].then != wakeSwitch {
		t.Errorf("find enter = %+v", *calls)
	}
}

func TestLobbyWokeSwitchesOrHoldsNote(t *testing.T) {
	m := swSleeperModel()
	m.waking = map[string]bool{"nap": true}
	next, cmd := m.Update(swWokeMsg{name: "nap", then: wakeSwitch})
	if cmd == nil || next.(swModel).waking["nap"] {
		t.Error("a switch wake must switch and leave the in-flight set")
	}
	next, _ = m.Update(swWokeMsg{name: "nap", then: wakeUndefer, note: "n"})
	if p, ok := next.(swModel).pendingWake["nap"]; !ok || p.note != "n" {
		t.Errorf("pendingWake = %+v", next.(swModel).pendingWake)
	}
	next, _ = m.Update(swWokeMsg{name: "nap", then: wakeNudge, note: "nudge text"})
	if p, ok := next.(swModel).pendingWake["nap"]; !ok || p.note != "nudge text" {
		t.Error("a nudge wake must hold its text like a note")
	}
	next, cmd = m.Update(swWokeMsg{name: "nap", then: wakeSwitch, err: errors.New("boom")})
	if cmd != nil || !strings.Contains(next.(swModel).undeferNote, "boom") {
		t.Errorf("a failed wake must say why and do nothing: %q", next.(swModel).undeferNote)
	}
}

func TestLobbySleepRefusedWhenBusy(t *testing.T) {
	var slept []string
	old := swSleepSessionCmd
	swSleepSessionCmd = func(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
		slept = append(slept, sess.Name)
		return func() tea.Msg { return nil }
	}
	defer func() { swSleepSessionCmd = old }()
	m := swTestModel()
	m.sel = 1 // web, Thinking
	next, _ := m.Update(keyRune('s'))
	m = typeText(next.(swModel), "x")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := next.(swModel)
	if cmd != nil || len(slept) != 0 {
		t.Error("a refused sleep must run nothing")
	}
	if !got.deferring || !got.deferSleeping || got.deferInput != "x" {
		t.Errorf("prompt must stay open: %v/%v/%q", got.deferring, got.deferSleeping, got.deferInput)
	}
	if view := ansi.Strip(got.View()); !strings.Contains(view, sleepRefusal("Thinking")) {
		t.Errorf("status line missing the refusal:\n%s", view)
	}

	// An idle row sleeps.
	m = swTestModel()
	m.sel = 0
	next, _ = m.Update(keyRune('s'))
	next, cmd = next.(swModel).Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("an idle sleep must run")
	}
	cmd()
	if !reflect.DeepEqual(slept, []string{"api"}) || next.(swModel).deferring {
		t.Errorf("slept = %v, prompt open %v", slept, next.(swModel).deferring)
	}
}

func TestLobbyCapitalSOnAwakeRowPrefills(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions[0].Deferred = true
	m.snap.Sessions[0].DeferWait = true
	m.snap.Sessions[0].DeferReason = "waiting on CI"
	m.sel = 0
	next, _ := m.Update(keyRune('S'))
	got := next.(swModel)
	if !got.deferSleeping || got.deferInput != "waiting on CI" || !got.sleepWait || got.deferEditValue != deferWaitValue {
		t.Errorf("sleeping/input/wait/edit = %v/%q/%v/%q", got.deferSleeping, got.deferInput, got.sleepWait, got.deferEditValue)
	}
}

func TestLobbySleepEditKeepsCurrentLink(t *testing.T) {
	var links []deferLink
	oldSleep, oldRead := swSleepSessionCmd, swReadDeferMark
	swSleepSessionCmd = func(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
		links = append(links, link)
		return func() tea.Msg { return nil }
	}
	swReadDeferMark = func(target string) deferMark { return deferMark{Link: deferLink{On: "ci", Created: "77"}} }
	defer func() { swSleepSessionCmd, swReadDeferMark = oldSleep, oldRead }()
	m := swTestModel()
	m.snap.Sessions[0].Deferred = true
	m.snap.Sessions[0].DeferReason = "waiting on ci"
	m.sel = 0
	next, _ := m.Update(keyRune('S'))
	_, cmd := next.(swModel).Update(tea.KeyMsg{Type: tea.KeyEnter})
	cmd()
	if want := []deferLink{{On: "ci", Created: "77"}}; !reflect.DeepEqual(links, want) {
		t.Errorf("links = %+v, want the current link kept", links)
	}
}

// A record whose name a live session now has is hidden by the poll; enter
// on that name's row is the live session's, so it switches and never wakes.
func TestLobbyEnterOnCollisionSwitchesToLive(t *testing.T) {
	calls := recordWakes(t)
	m := swTestModel()
	snap := m.snap
	snap.Sessions = append(append([]swSession{}, snap.Sessions...),
		swSession{Name: "nap", State: "Idle", ClaudePane: "%5", HeadPane: "%6"})
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), snap: snap,
		sleepers: []sleepRecord{testSleepRecord("nap", "sid-1")},
		liveIDs:  map[string]string{"nap": "someone-else"}})
	m = next.(swModel)
	if !reflect.DeepEqual(m.sleepCollisions, []string{"nap"}) || len(m.sleepers) != 0 {
		t.Fatalf("collisions = %v, sleepers = %v", m.sleepCollisions, m.sleepers)
	}
	m.sel = -1
	for i, s := range m.snap.Sessions {
		if s.Name == "nap" {
			if s.Sleeping {
				t.Fatal("the colliding record must not be shown")
			}
			m.sel = i
		}
	}
	if m.sel < 0 {
		t.Fatal("the live nap row is missing")
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || len(*calls) != 0 {
		t.Errorf("enter must switch to the live session, not wake: cmd %v, wakes %+v", cmd != nil, *calls)
	}
}

// A sleep typed as `@beejax-roll` in the lobby's prompt hands the event to the
// sleep, with a since stamp.
func TestLobbySleepPromptPassesEvent(t *testing.T) {
	var got []deferEvent
	old := swSleepSessionCmd
	swSleepSessionCmd = func(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
		got = append(got, ev)
		return func() tea.Msg { return nil }
	}
	defer func() { swSleepSessionCmd = old }()
	m := swTestModel()
	m.sel = 0 // idle
	next, _ := m.Update(keyRune('s'))
	m = typeText(next.(swModel), "@beejax-roll")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("an idle sleep must run")
	}
	cmd()
	if len(got) != 1 || got[0].Name != "beejax-roll" || got[0].Since == "" {
		t.Errorf("sleep got ev %+v, want beejax-roll with a since", got)
	}
}

// The lobby's sleep prompt gives events the help its blocker prompt does.
func TestLobbySleepPromptEventHelp(t *testing.T) {
	old := swSleepSessionCmd
	swSleepSessionCmd = func(swSession, string, deferLink, deferEvent, bool) tea.Cmd {
		return func() tea.Msg { return nil }
	}
	defer func() { swSleepSessionCmd = old }()
	m := swTestModel()
	m.width = 200
	m.events = newEventLogReader(t.TempDir() + "/events.jsonl")
	m.sel = 0
	next, _ := m.Update(keyRune('s'))
	m = next.(swModel)
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Tab: sessions, @events") {
		t.Errorf("empty sleep prompt lacks the Tab hint:\n%s", view)
	}
	m = typeText(m, "@beejax-roll")
	if view := ansi.Strip(m.View()); !strings.Contains(view, "◆ sleep: @beejax-roll▌ ↳ links") {
		t.Errorf("sleep prompt lacks the links marker:\n%s", view)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if view := ansi.Strip(next.(swModel).View()); !strings.Contains(view, newEventHint("beejax-roll")) {
		t.Errorf("after enter the view lacks the new-event hint:\n%s", view)
	}
}

// `S` and the phone's Sleep on a session already deferred on an event, with
// the prefilled text unchanged, keep the defer's set-time; a different event
// gets a fresh one.
func TestLobbySleepKeepsEventSince(t *testing.T) {
	var got []deferEvent
	oldSleep, oldRead := swSleepSessionCmd, swReadDeferMark
	swSleepSessionCmd = func(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
		got = append(got, ev)
		return func() tea.Msg { return nil }
	}
	swReadDeferMark = func(string) deferMark { return beejaxRollMark }
	defer func() { swSleepSessionCmd, swReadDeferMark = oldSleep, oldRead }()
	base := swTestModel()
	base.snap.Sessions[0].Deferred = true
	base.snap.Sessions[0].DeferReason = "@beejax-roll"
	base.sel = 0

	next, _ := base.Update(keyRune('S'))
	_, cmd := next.(swModel).Update(tea.KeyMsg{Type: tea.KeyEnter})
	cmd()
	done := make(chan error, 2) // one answer per remote sleep
	_, cmd = base.Update(remoteSleepMsg{name: "api", reason: "@beejax-roll", done: done})
	cmd()
	_, cmd = base.Update(remoteSleepMsg{name: "api", reason: "@other-roll", done: done})
	cmd()
	keep := deferEvent{Name: "beejax-roll", Since: "1000"}
	if len(got) != 3 || got[0] != keep || got[1] != keep {
		t.Fatalf("S, phone Sleep: events %+v, want since 1000 kept", got)
	}
	if got[2].Name != "other-roll" || got[2].Since == "1000" {
		t.Errorf("new event %+v, want a fresh since", got[2])
	}
}
