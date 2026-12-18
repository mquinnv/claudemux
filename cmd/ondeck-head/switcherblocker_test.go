package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// blockerSwitcher is a popup on "c" with a deferred "a", a plain "b" and a
// sleeper "dozy".
func blockerSwitcher() switcherModel {
	rows := append(panelRows(), swRows("b")...)
	rows[1].Deferred, rows[1].DeferReason = true, "waiting on the vendor"
	mp, _ := panelSwitcher(rows)
	m := *mp
	m.sleepers = []string{"dozy"}
	m.sleeperBlockers = switcherSleeperBlockers([]sleepRecord{
		{sessionRecord: sessionRecord{SessionName: "dozy", DeferReason: "@ci-green then merge"}},
		{sessionRecord: sessionRecord{SessionName: "quiet"}},
	})
	m.width, m.height = 100, 30
	return m
}

func selectTitle(t *testing.T, m switcherModel, title string) switcherModel {
	t.Helper()
	for i, it := range m.items() {
		if it.title() == title {
			m.sel = i
			return m
		}
	}
	t.Fatalf("no row %q in %v", title, itemTitles(m))
	return m
}

// The highlighted session's blocker shows under the list, and moving the
// cursor never moves a row.
func TestSwitcherShowsSelectedBlocker(t *testing.T) {
	m := blockerSwitcher()
	on := ansi.Strip(selectTitle(t, m, "a").View())
	off := ansi.Strip(selectTitle(t, m, "b").View())
	if !strings.Contains(on, "blocked on: waiting on the vendor") {
		t.Errorf("deferred row: no blocker in\n%s", on)
	}
	if strings.Contains(off, "blocked on") {
		t.Errorf("plain row shows a blocker:\n%s", off)
	}
	if a, b := strings.Count(on, "\n"), strings.Count(off, "\n"); a != b {
		t.Errorf("height changes with the cursor: %d and %d lines", a+1, b+1)
	}
	if list, blocker := strings.Index(on, " b "), strings.Index(on, "blocked on"); list > blocker {
		t.Errorf("blocker is not below the list:\n%s", on)
	}
}

// Rows that act on a session show that session's blocker.
func TestSwitcherBlockerOnActions(t *testing.T) {
	m := switcherType(blockerSwitcher(), "wake")
	if got := m.selectedBlocker(); selectedTitle(m) != "Wake dozy…" || got != "@ci-green then merge" {
		t.Errorf("wake: %q on %q", got, selectedTitle(m))
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "blocked on: ⧗ @ci-green then merge") {
		t.Errorf("sleeper's blocker not drawn:\n%s", v)
	}
	m, _ = swKey(selectTitle(t, blockerSwitcher(), "a"), tea.KeyMsg{Type: tea.KeyRight})
	if got := m.selectedBlocker(); m.panel != "a" || got != "waiting on the vendor" {
		t.Errorf("panel %q: %q", m.panel, got)
	}
	// Undeferred: a leftover reason is not a blocker. No session in mind: none.
	m = blockerSwitcher()
	for i := range m.all {
		m.all[i].Deferred = false
	}
	if got := m.sessionBlocker("a"); got != "" {
		t.Errorf("undeferred session shows %q", got)
	}
	if m = switcherType(blockerSwitcher(), "new"); m.selectedBlocker() != "" {
		t.Errorf("New session shows %q", m.selectedBlocker())
	}
}

func TestSwitcherBlockerWraps(t *testing.T) {
	for _, c := range []struct {
		reason string
		lines  int
	}{{"", 0}, {"short", 1}, {strings.Repeat("word ", 9), 2}, {strings.Repeat("word ", 100), 3}, {strings.Repeat("x", 400), 3}} {
		got := switcherBlockerLines(c.reason, 40)
		if len(got) != c.lines {
			t.Errorf("%.12q: %d lines, want %d", c.reason, len(got), c.lines)
		}
		for _, l := range got {
			if ansi.StringWidth(l) > 40 {
				t.Errorf("%.12q: line too wide: %q", c.reason, l)
			}
		}
	}
	if got := switcherBlockerLines(strings.Repeat("word ", 100), 40); !strings.HasSuffix(got[2], "…") {
		t.Errorf("cut without an ellipsis: %q", got[2])
	}
}

// The popup opens with room for the blocker, and takes none without one. A
// short popup keeps its rows instead.
func TestSwitcherBlockerRoom(t *testing.T) {
	m := blockerSwitcher()
	_, with := switcherPopupSize(m, 200, 60)
	bare := m
	bare.sleeperBlockers = nil
	bare.all = append([]swSession(nil), m.all...)
	for i := range bare.all {
		bare.all[i].DeferReason = ""
	}
	if _, h := switcherPopupSize(bare, 200, 60); with != h+2 {
		t.Errorf("height %d with a blocker, %d without: want 2 more", with, h)
	}
	m = selectTitle(t, m, "a")
	for h := 5; h <= 12; h++ {
		m.height = h
		v := ansi.Strip(m.View())
		if n := strings.Count(v, "\n") + 1; n > h {
			t.Errorf("height %d: view is %d lines", h, n)
		}
		if !strings.Contains(v, " a ") {
			t.Errorf("height %d: highlighted row is off screen:\n%s", h, v)
		}
	}
}
