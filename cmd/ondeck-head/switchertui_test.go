package main

import (
	"errors"
	"fmt"
	"os/exec"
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

// Popup jobs have no TMUX_PANE, so the lobby cannot be found by pane; it must
// still be dropped by name or it leads the list (Cmd+S visits it constantly).
func TestSwitcherSnapshotHidesLobby(t *testing.T) {
	sessOut := swLobbySession + "\tIdle\t1754700000\t37\t\t\t\t\t\t\t\t\t\t\n" +
		"api\tIdle\t1754700000\t37\t\t\t\t\t\t\t\t\t\t\n"
	paneOut := swLobbySession + "\t%1\tondeck-head\tt\n" +
		"api\t%2\tondeck-head\tt\n"
	clientOut := "c1\tapi\t" + swLobbySession + "\n"
	msg := switcherSnapshotFrom(sessOut, paneOut, clientOut, "c1", swTestNow)
	if msg.err != nil {
		t.Fatal(msg.err)
	}
	for _, s := range msg.sessions {
		if s.Name == swLobbySession {
			t.Fatalf("lobby listed: %+v", swNames(msg.sessions))
		}
	}
	if got := swNames(msg.sessions); len(got) != 1 || got[0] != "api" {
		t.Fatalf("sessions = %v, want [api]", got)
	}
	if msg.current != "api" {
		t.Fatalf("current = %q, want api", msg.current)
	}
}

// bubbletea keeps only the last height lines of a taller View, which would cut
// the header; the rows must window around the selection instead.
func TestSwitcherViewScrollsToSelection(t *testing.T) {
	names := []string{"c"}
	for i := 0; i < 40; i++ {
		names = append(names, fmt.Sprintf("s%02d", i))
	}
	m := newTestSwitcher(swRows(names...), "c", nil)
	m.height = 10
	for i := 0; i < 30; i++ {
		m, _ = swRune(m, "j")
	}
	sel := m.rows()[m.sel].Name
	v := m.View()
	lines := strings.Split(v, "\n")
	if len(lines) > m.height {
		t.Fatalf("view is %d lines, height %d:\n%s", len(lines), m.height, v)
	}
	if strings.HasSuffix(v, "\n") {
		t.Fatal("view ends with a newline")
	}
	if !strings.Contains(lines[0], "Switch session") {
		t.Fatalf("header not first:\n%s", v)
	}
	if !strings.Contains(v, sel) {
		t.Fatalf("selected %q not in view:\n%s", sel, v)
	}
	// With a filter and an error line the budget still holds.
	m.errLine = "boom"
	m, _ = swRune(m, "/")
	if n := len(strings.Split(m.View(), "\n")); n > m.height {
		t.Fatalf("filter+error view is %d lines, height %d", n, m.height)
	}
	if !strings.Contains(m.View(), m.rows()[m.sel].Name) {
		t.Fatalf("selection lost with filter line:\n%s", m.View())
	}
}

func TestSwitcherExecErrText(t *testing.T) {
	err := switcherExecErr(&exec.ExitError{Stderr: []byte("can't find session:\n  nope\n")})
	if got := err.Error(); !strings.Contains(got, "can't find session: nope") {
		t.Fatalf("error = %q", got)
	}
	plain := errors.New("context deadline exceeded")
	if got := switcherExecErr(plain); got != plain {
		t.Fatalf("non-exit error rewritten: %v", got)
	}
	if switcherExecErr(nil) != nil {
		t.Fatal("nil error became non-nil")
	}
	if got := switcherExecErr(&exec.ExitError{}).Error(); got == "" {
		t.Fatal("empty stderr gave empty error")
	}
}

func TestSwitcherFilterKeepsSelectionByName(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	m, _ = swRune(m, "j") // a -> b
	m, _ = swRune(m, "/")
	m, _ = swRune(m, "b")
	if got := m.rows()[m.sel].Name; got != "b" {
		t.Fatalf("after typing, selected %q, want b", got)
	}
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if got := m.rows()[m.sel].Name; got != "b" {
		t.Fatalf("after backspace, selected %q, want b", got)
	}
	m, _ = swRune(m, "b")
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if got := m.rows()[m.sel].Name; got != "b" {
		t.Fatalf("after esc, selected %q, want b", got)
	}
	// The selected row filtered away: fall back to the first non-current row.
	m = newTestSwitcher(swRows("cat", "can", "x"), "cat", nil)
	m, _ = swRune(m, "j") // can -> x
	m, _ = swRune(m, "/")
	m, _ = swRune(m, "ca")
	if got := m.rows()[m.sel].Name; got != "can" {
		t.Fatalf("fallback selected %q, want can", got)
	}
}

func TestSwitcherErrLineClears(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", func(c, t string) error { return errors.New("boom") })
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.View(), "boom") {
		t.Fatal("setup: no error shown")
	}
	m, _ = swRune(m, "j")
	if strings.Contains(m.View(), "boom") {
		t.Fatalf("error survived a key:\n%s", m.View())
	}
	nm, _ := m.Update(switcherSnapMsg{err: errors.New("list failed")})
	m = nm.(switcherModel)
	if !strings.Contains(m.View(), "list failed") {
		t.Fatalf("poll error not shown:\n%s", m.View())
	}
	nm, _ = m.Update(switcherSnapMsg{sessions: swRows("c", "a"), last: map[string]int64{}, current: "c"})
	m = nm.(switcherModel)
	if strings.Contains(m.View(), "list failed") {
		t.Fatalf("poll error survived a good snapshot:\n%s", m.View())
	}
}

func TestSwitcherLoadingUntilFirstSnapshot(t *testing.T) {
	m := newSwitcherModel("c1", nil)
	m.now = func() time.Time { return swTestNow }
	v := m.View()
	if !strings.Contains(v, "loading") || strings.Contains(v, "no other sessions") {
		t.Fatalf("pre-snapshot view:\n%s", v)
	}
	nm, _ := m.Update(switcherSnapMsg{err: errors.New("no server running")})
	v = nm.(switcherModel).View()
	if !strings.Contains(v, "no server running") || strings.Contains(v, "no other sessions") {
		t.Fatalf("failed-first-poll view:\n%s", v)
	}
}

func TestSwitcherKeysOnEmptyFilteredList(t *testing.T) {
	called := false
	m := newTestSwitcher(swRows("c", "a", "b"), "c", func(c, t string) error { called = true; return nil })
	m, _ = swRune(m, "/")
	m, _ = swRune(m, "zzz")
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyUp})
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	m.filtering = false // leave filter mode, keeping the empty result
	for _, k := range []string{"j", "k", "1", "9"} {
		var cmd tea.Cmd
		m, cmd = swRune(m, k)
		if isQuit(cmd) {
			t.Fatalf("%q quit on an empty list", k)
		}
		_ = m.View()
	}
	if called {
		t.Fatal("switched on an empty list")
	}
}

// ⌫ (and forward-delete) go straight back to the previous session — the
// first row after the current one in last-attached order — whatever the
// cursor or a typed filter says, naming the session being left.
func TestSwitcherBackKey(t *testing.T) {
	type call struct{ client, left, target string }
	for _, key := range []tea.KeyMsg{{Type: tea.KeyBackspace}, {Type: tea.KeyDelete}} {
		m := newTestSwitcher(swRows("c", "a", "b"), "c", nil)
		var calls []call
		m.backFn = func(client, left, target string) error {
			calls = append(calls, call{client, left, target})
			return nil
		}
		m = m.move(1) // cursor on b: the target is still a
		_, cmd := swKey(m, key)
		if !isQuit(cmd) {
			t.Errorf("%v: back must close the popup", key)
		}
		if len(calls) != 1 || calls[0] != (call{"c1", "c", "a"}) {
			t.Errorf("%v: backFn calls = %+v, want one (c1, c, a)", key, calls)
		}
	}

	// A filter typed and committed (not editing) does not narrow the target.
	var target string
	m := newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	m.backFn = func(_, _, tgt string) error { target = tgt; return nil }
	m.filter = "b"
	m = m.reselect("")
	if _, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyBackspace}); !isQuit(cmd) || target != "a" {
		t.Errorf("with filter %q: target %q quit %v, want a", m.filter, target, isQuit(cmd))
	}
}

func TestSwitcherBackKeyWhileFilteringEdits(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	m.backFn = func(string, string, string) error { t.Error("⌫ while filtering must edit, not go back"); return nil }
	m, _ = swRune(m, "/")
	m, _ = swRune(m, "a")
	m, _ = swRune(m, "b")
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if m.filter != "a" || isQuit(cmd) {
		t.Errorf("filter = %q quit %v, want a and open", m.filter, isQuit(cmd))
	}
}

func TestSwitcherBackKeyNoOtherSession(t *testing.T) {
	m := newTestSwitcher(swRows("c"), "c", nil)
	m.backFn = func(string, string, string) error { t.Error("no other session: back must be a no-op"); return nil }
	if _, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyBackspace}); isQuit(cmd) {
		t.Error("no other session: the popup must stay open")
	}
	if strings.Contains(m.View(), "back to") {
		t.Errorf("no target, but the header offers one: %q", m.View())
	}
}

func TestSwitcherBackKeyError(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	m.backFn = func(string, string, string) error { return errors.New("no such session") }
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if isQuit(cmd) || !strings.Contains(m.View(), "no such session") {
		t.Errorf("failed back: quit %v, view %q", isQuit(cmd), m.View())
	}
}

func TestSwitcherHeaderNamesBackTarget(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	head := strings.SplitN(m.View(), "\n", 2)[0]
	if !strings.Contains(head, "⌫ back to a") {
		t.Errorf("header %q, want it to name the back target", head)
	}
}
