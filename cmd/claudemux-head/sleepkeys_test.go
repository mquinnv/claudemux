package main

import (
	"errors"
	"strings"
	"testing"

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

func TestHeadSleepFailedShowsNote(t *testing.T) {
	m := model{ready: true, selfPane: "%1"}
	next, _ := m.Update(sleepFailedMsg{name: "n", err: errors.New("boom")})
	if text := ansi.Strip(next.(model).deferChipText()); !strings.Contains(text, "boom") {
		t.Errorf("chip = %q, want the error", text)
	}
}
