package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

var swTestNow = time.Unix(1_800_000_000, 0)

func newTestSwitcher(rows []swSession, current string, fn func(client, target string) error) switcherModel {
	m := newSwitcherModel("c1", fn)
	m.now = func() time.Time { return swTestNow }
	m.width, m.height = 100, 30
	m, _ = m.applySnapshot(rows, map[string]int64{}, current)
	return m
}

func swRows(names ...string) []swSession {
	out := make([]swSession, len(names))
	for i, n := range names {
		out[i] = swSession{Name: n, State: "idle", Context: -1}
	}
	return out
}

func swKey(m switcherModel, msg tea.KeyMsg) (switcherModel, tea.Cmd) {
	nm, cmd := m.Update(msg)
	return nm.(switcherModel), cmd
}

func swRune(m switcherModel, s string) (switcherModel, tea.Cmd) {
	return swKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func TestSwitcherKeysWrapAndAltS(t *testing.T) {
	// current is "c", ordered first; start index is 1.
	m := newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	if m.sel != 1 {
		t.Fatalf("start = %d, want 1", m.sel)
	}
	altS := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("S"), Alt: true}
	if altS.String() != "alt+S" {
		t.Fatalf("alt+S key string = %q", altS.String())
	}
	m, _ = swKey(m, altS)
	m, _ = swKey(m, altS)
	if m.sel != 0 {
		t.Fatalf("after 2x alt+S sel = %d, want 0 (wrapped)", m.sel)
	}
	m, _ = swRune(m, "k")
	if m.sel != 2 {
		t.Fatalf("after k sel = %d, want 2", m.sel)
	}
}

func TestSwitcherEnterSwitches(t *testing.T) {
	var gotClient, gotTarget string
	m := newTestSwitcher(swRows("c", "a", "b"), "c", func(c, t string) error {
		gotClient, gotTarget = c, t
		return nil
	})
	_, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if gotClient != "c1" || gotTarget != "a" {
		t.Fatalf("switchFn(%q,%q), want (c1,a)", gotClient, gotTarget)
	}
	if !isQuit(cmd) {
		t.Fatal("enter did not quit")
	}
}

func TestSwitcherSwitchErrorStaysOpen(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", func(c, t string) error { return errors.New("boom no such session") })
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if isQuit(cmd) {
		t.Fatal("quit despite error")
	}
	if !strings.Contains(m.View(), "boom no such session") {
		t.Fatalf("view lacks error:\n%s", m.View())
	}
}

func TestSwitcherDigitSwitches(t *testing.T) {
	var got string
	m := newTestSwitcher(swRows("c", "a", "b"), "c", func(c, t string) error { got = t; return nil })
	_, cmd := swRune(m, "2")
	if got != "a" || !isQuit(cmd) {
		t.Fatalf("digit 2 -> %q quit=%v, want a", got, isQuit(cmd))
	}
}

func TestSwitcherFilterKeepsCursorValid(t *testing.T) {
	called := false
	m := newTestSwitcher(swRows("c", "a", "b"), "c", func(c, t string) error { called = true; return nil })
	m, _ = swRune(m, "/")
	m, _ = swRune(m, "zzz")
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if called || isQuit(cmd) {
		t.Fatal("enter with no matches switched")
	}
	_ = m.View()
	// Esc clears the filter and leaves filter mode; does not quit.
	m, cmd = swKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if isQuit(cmd) || m.filtering || m.filter != "" {
		t.Fatalf("esc in filter mode: quit=%v filtering=%v filter=%q", isQuit(cmd), m.filtering, m.filter)
	}
	_, cmd = swKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if !isQuit(cmd) {
		t.Fatal("esc outside filter did not quit")
	}
}

func TestSwitcherSelectionSurvivesRefresh(t *testing.T) {
	m := newTestSwitcher(swRows("c", "x", "y"), "c", nil)
	m, _ = swRune(m, "j") // x -> y
	if m.rows()[m.sel].Name != "y" {
		t.Fatalf("setup: selected %q", m.rows()[m.sel].Name)
	}
	m, _ = m.applySnapshot(swRows("y", "c", "x"), map[string]int64{"y": 5, "c": 3, "x": 1}, "c")
	if got := m.rows()[m.sel].Name; got != "y" {
		t.Fatalf("selection after refresh = %q, want y", got)
	}
}

func TestSwitcherViewRow(t *testing.T) {
	rows := []swSession{
		{Name: "here-sess", State: "idle", Context: -1},
		{Name: "other", State: "busy", Since: swTestNow.Add(-90 * time.Second), Topic: "fix the thing", Context: -1, Deferred: true},
	}
	m := newTestSwitcher(rows, "here-sess", nil)
	v := m.View()
	for _, want := range []string{"here-sess", "(here)", "other", "busy", "DEFER", "1:30", "fix the thing", "Switch session"} {
		if !strings.Contains(v, want) {
			t.Errorf("view missing %q:\n%s", want, v)
		}
	}
	if e := newTestSwitcher(nil, "", nil).View(); !strings.Contains(e, "no other sessions") {
		t.Errorf("empty view:\n%s", e)
	}
}

func TestSwitcherOnlyCurrentSessionIsNoOp(t *testing.T) {
	called := false
	m := newTestSwitcher(swRows("c"), "c", func(c, t string) error { called = true; return nil })
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if called || isQuit(cmd) {
		t.Fatal("enter on the current session switched or quit")
	}
	if !strings.Contains(m.View(), "no other sessions") {
		t.Fatalf("view lacks 'no other sessions':\n%s", m.View())
	}
}
