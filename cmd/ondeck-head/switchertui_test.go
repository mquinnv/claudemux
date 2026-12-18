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
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyUp})
	if m.sel != 2 {
		t.Fatalf("after up sel = %d, want 2", m.sel)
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

// A bare digit is query text now (a PR number starts with one); Alt+digit
// is the jump (TestSwitcherAltDigitJumps).
func TestSwitcherBareDigitTypes(t *testing.T) {
	called := false
	m := newTestSwitcher(swRows("c", "a", "b"), "c", func(c, t string) error { called = true; return nil })
	m, cmd := swRune(m, "2")
	if called || isQuit(cmd) || m.query != "2" {
		t.Fatalf("digit 2: switched %v quit %v query %q, want it typed", called, isQuit(cmd), m.query)
	}
}

func TestSwitcherFilterKeepsCursorValid(t *testing.T) {
	called := false
	m := newTestSwitcher(swRows("c", "a", "b"), "c", func(c, t string) error { called = true; return nil })
	m = switcherType(m, "zzz")
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if called || isQuit(cmd) {
		t.Fatal("enter with no matches switched")
	}
	_ = m.View()
	// Esc clears the query; does not quit.
	m, cmd = swKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if isQuit(cmd) || m.query != "" {
		t.Fatalf("esc with a query: quit=%v query=%q", isQuit(cmd), m.query)
	}
	_, cmd = swKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if !isQuit(cmd) {
		t.Fatal("esc with an empty query did not quit")
	}
}

func TestSwitcherSelectionSurvivesRefresh(t *testing.T) {
	m := newTestSwitcher(swRows("c", "x", "y"), "c", nil)
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyDown}) // x -> y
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
	for _, want := range []string{"here-sess", "(here)", "other", "busy", "DEFER", "1:30", "fix the thing", "Switch —"} {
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
		m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyDown})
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
	if !strings.Contains(lines[0], "Switch —") {
		t.Fatalf("header not first:\n%s", v)
	}
	if !strings.Contains(v, sel) {
		t.Fatalf("selected %q not in view:\n%s", sel, v)
	}
	// With a query (its line and the group labels) and an error line the
	// budget still holds, and the selection stays in view.
	m = switcherType(m, "s3")
	m.errLine = "boom"
	for i := 0; i < 5; i++ {
		m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	if n := len(strings.Split(m.View(), "\n")); n > m.height {
		t.Fatalf("query+error view is %d lines, height %d:\n%s", n, m.height, m.View())
	}
	if !strings.Contains(m.View(), selectedTitle(m)) {
		t.Fatalf("selection %q lost with the query line:\n%s", selectedTitle(m), m.View())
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

// Editing the query puts the cursor on the best match; clearing it puts the
// cursor back where the popup opened. A refresh keeps the highlighted row.
func TestSwitcherQueryEditPicksBest(t *testing.T) {
	// Ordered c, then a, b, bravo (never attached: by name).
	m := newTestSwitcher(swRows("c", "a", "bravo", "b"), "c", nil)
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyDown}) // a -> b
	m = switcherType(m, "br")
	if got := selectedTitle(m); got != "bravo" {
		t.Fatalf("after typing br, selected %q, want bravo", got)
	}
	m, _ = m.applySnapshot(swRows("c", "a", "bravo", "b"), map[string]int64{"b": 9}, "c")
	if got := selectedTitle(m); got != "bravo" {
		t.Fatalf("after refresh, selected %q, want bravo kept", got)
	}
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if got := selectedTitle(m); got != "b" {
		t.Fatalf("query b: selected %q, want b (an exact name, equal best, listed first)", got)
	}
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if got := selectedTitle(m); got != "b" {
		t.Fatalf("query cleared: selected %q, want b (now the previous session)", got)
	}
	// Only the current session matches: the cursor sits on it, and Enter
	// does nothing.
	m = newTestSwitcher(swRows("zq-cat", "x"), "zq-cat", nil)
	m = switcherType(m, "zq")
	if got := selectedTitle(m); got != "zq-cat" {
		t.Fatalf("selected %q, want zq-cat", got)
	}
	if _, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter}); isQuit(cmd) {
		t.Error("enter on the current session closed the popup")
	}
}

func TestSwitcherErrLineClears(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", func(c, t string) error { return errors.New("boom") })
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.View(), "boom") {
		t.Fatal("setup: no error shown")
	}
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyDown})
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
	m = switcherType(m, "zzz")
	for _, k := range []tea.KeyMsg{
		{Type: tea.KeyDown}, {Type: tea.KeyUp}, {Type: tea.KeyTab}, {Type: tea.KeyEnter},
		{Type: tea.KeyRunes, Runes: []rune("1"), Alt: true},
		{Type: tea.KeyRunes, Runes: []rune("9"), Alt: true},
	} {
		var cmd tea.Cmd
		m, cmd = swKey(m, k)
		if isQuit(cmd) {
			t.Fatalf("%v quit on an empty list", k)
		}
		_ = m.View()
	}
	if called {
		t.Fatal("switched on an empty list")
	}
}

// ⌫ (and forward-delete) on a fresh popup go straight back to the previous
// session — the first row after the current one in last-attached order —
// whatever the cursor says, naming the session being left.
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
}

func TestSwitcherBackKeyWhileFilteringEdits(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	m.backFn = func(string, string, string) error { t.Error("⌫ with a query must edit, not go back"); return nil }
	m = switcherType(m, "ab")
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if m.query != "a" || isQuit(cmd) {
		t.Errorf("query = %q quit %v, want a and open", m.query, isQuit(cmd))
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
