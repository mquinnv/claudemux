package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func keyRune(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }

func TestHeadSOpensSleepPrompt(t *testing.T) {
	m := model{ready: true, selfPane: "%1"}
	next, _ := m.Update(keyRune('s'))
	got := next.(model)
	if !got.deferPrompting || !got.deferSleeping || got.deferClearing || got.deferInput != "" {
		t.Fatalf("prompting/sleeping/clearing/input = %v/%v/%v/%q", got.deferPrompting, got.deferSleeping, got.deferClearing, got.deferInput)
	}
	if text := ansi.Strip(got.deferChipText()); !strings.Contains(text, "◆ sleep: ") {
		t.Errorf("chip = %q, want the sleep label", text)
	}
	// Outside tmux there is no session to sleep.
	if _, cmd := (model{ready: true}).Update(keyRune('s')); cmd != nil {
		t.Error("s must be a no-op outside tmux")
	}
}

func TestHeadSleepRefusedWhenBusy(t *testing.T) {
	m := model{ready: true, selfPane: "%1", state: State{Kind: StateThinking}}
	next, _ := m.Update(keyRune('s'))
	next, _ = next.(model).Update(keyRune('x'))
	next, cmd := next.(model).Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := next.(model)
	if cmd != nil {
		t.Error("a refused sleep must not run anything")
	}
	if !got.deferPrompting || !got.deferSleeping || got.deferInput != "x" {
		t.Errorf("prompt must stay open with its text: %v/%v/%q", got.deferPrompting, got.deferSleeping, got.deferInput)
	}
	want := sleepRefusal("Thinking")
	if want == "" || !strings.Contains(ansi.Strip(got.deferChipText()), want) {
		t.Errorf("chip = %q, want the refusal %q", ansi.Strip(got.deferChipText()), want)
	}
}

func TestHeadSleepIdleRunsAndCloses(t *testing.T) {
	m := model{ready: true, selfPane: "%1", state: State{Kind: StateIdle}}
	next, _ := m.Update(keyRune('s'))
	next, cmd := next.(model).Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("an idle sleep must return the sleep command")
	}
	if got := next.(model); got.deferPrompting || got.deferSleeping {
		t.Error("the prompt must close once the sleep is issued")
	}
}

func TestHeadCapitalSPrefillsBlocker(t *testing.T) {
	m := model{ready: true, selfPane: "%1", deferMark: deferMark{Raw: "1", Reason: "waiting on CI"}}
	next, _ := m.Update(keyRune('S'))
	got := next.(model)
	if !got.deferPrompting || !got.deferSleeping || got.deferInput != "waiting on CI" {
		t.Errorf("prompting/sleeping/input = %v/%v/%q", got.deferPrompting, got.deferSleeping, got.deferInput)
	}
	m.deferMark.Raw = deferWaitValue
	next, _ = m.Update(keyRune('S'))
	if !next.(model).sleepWait {
		t.Error("S on a wait mark must keep wait")
	}
	m.deferMark = deferMark{}
	next, _ = m.Update(keyRune('S'))
	if got := next.(model); got.deferInput != "" || got.sleepWait {
		t.Errorf("S with no defer: input %q wait %v, want empty/false", got.deferInput, got.sleepWait)
	}
}

func TestHeadCapitalSKeepsLinkOnReword(t *testing.T) {
	cur := deferLink{On: "ci", Created: "77"}
	m := model{ready: true, selfPane: "%1", state: State{Kind: StateIdle},
		deferMark: deferMark{Raw: "1", Reason: "waiting on ci", Link: cur}}
	next, _ := m.Update(keyRune('S'))
	got := next.(model)
	if got.deferEditValue != "1" {
		t.Fatalf("deferEditValue = %q", got.deferEditValue)
	}
	if l := sleepLinkFor(got.deferEditValue, deferLink{}, cur); l != cur {
		t.Errorf("reworded link = %+v, want kept %+v", l, cur)
	}
	if l := sleepLinkFor("", deferLink{}, cur); l.set() {
		t.Errorf("s (new defer) must not inherit a link: %+v", l)
	}
	newer := deferLink{On: "other", Created: "5"}
	if l := sleepLinkFor("1", newer, cur); l != newer {
		t.Errorf("a newly named link must win, got %+v", l)
	}
	rec := sleepRecordFor(sessionRecord{}, swSession{Name: "n"}, "", "reworded", sleepLinkFor("1", deferLink{}, cur), deferEvent{}, false, time.Unix(1, 0))
	if rec.DeferOn != "ci" || rec.DeferOnCreated != "77" {
		t.Errorf("record link = %q/%q", rec.DeferOn, rec.DeferOnCreated)
	}
}

func TestHeadSleepFailedShowsNote(t *testing.T) {
	m := model{ready: true, selfPane: "%1"}
	next, _ := m.Update(sleepFailedMsg{name: "n", err: errors.New("boom")})
	if text := ansi.Strip(next.(model).deferChipText()); !strings.Contains(text, "boom") {
		t.Errorf("chip = %q, want the error", text)
	}
}

// The head's sleep prompt gives events the help the blocker prompt does:
// the Tab hint while empty, the links marker on an @event, and the new-event
// hint once enter is pressed.
func TestHeadSleepPromptEventHelp(t *testing.T) {
	captureDeferWrites(t)
	hm := headCompleteModel(deferMark{})
	hm.state = State{Kind: StateIdle}
	hm.events = newEventLogReader(t.TempDir() + "/events.jsonl")
	var m tea.Model = hm
	m, _ = m.Update(keyRune('s'))
	if text := ansi.Strip(m.(model).deferChipText()); !strings.Contains(text, "Tab: sessions, @events") {
		t.Errorf("empty sleep prompt = %q, want the Tab hint", text)
	}
	m, _ = m.Update(keyRunes("@beejax-roll"))
	if text := ansi.Strip(m.(model).deferChipText()); !strings.Contains(text, "◆ sleep: @beejax-roll▌ ↳ links") {
		t.Errorf("sleep prompt = %q, want the links marker", text)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if text := ansi.Strip(m.(model).deferChipText()); text != newEventHint("beejax-roll") {
		t.Errorf("after enter chip = %q, want the new-event hint", text)
	}
}

// The head's `S` on an unchanged event defer keeps its set-time.
func TestHeadSleepKeepsEventSince(t *testing.T) {
	var recs []sleepRecord
	old := headSleepCmd
	headSleepCmd = func(rec sleepRecord, pane, workDir string) tea.Cmd {
		recs = append(recs, rec)
		return func() tea.Msg { return nil }
	}
	defer func() { headSleepCmd = old }()
	for _, c := range []struct{ input, since string }{{"", "1000"}, {"@other-roll", ""}} {
		hm := headCompleteModel(beejaxRollMark)
		hm.state = State{Kind: StateIdle}
		var m tea.Model = hm
		m, _ = m.Update(keyRune('S'))
		if c.input != "" {
			sm := m.(model)
			sm.deferInput = c.input
			m = sm
		}
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	}
	if len(recs) != 2 || recs[0].DeferEvent != "beejax-roll" || recs[0].DeferEventSince != "1000" {
		t.Fatalf("records %+v, want the unchanged event's since 1000 kept", recs)
	}
	if recs[1].DeferEvent != "other-roll" || recs[1].DeferEventSince == "1000" {
		t.Errorf("new event record since %q, want fresh", recs[1].DeferEventSince)
	}
}
