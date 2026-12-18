package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// swPRRows is a fleet with a PR in each state the lobby colours, one session
// with no PR, and one whose PR status is not cached yet.
func swPRRows() []swSession {
	rows := []swSession{
		{Name: "billing-service", State: "busy", Since: swTestNow.Add(-90 * time.Second), Topic: "retry failed invoices", Context: -1,
			PRRepo: "o/r", PRNumber: 311, PRStatus: PRStatus{State: "OPEN", Checks: prChecksPass}, PRStatusKnown: true},
		{Name: "api", State: "idle", Context: -1,
			PRRepo: "o/r", PRNumber: 1204, PRStatus: PRStatus{State: "OPEN", Checks: prChecksFail}, PRStatusKnown: true},
		{Name: "docs", State: "idle", Context: -1,
			PRRepo: "o/r", PRNumber: 482, PRStatus: PRStatus{State: "OPEN", Draft: true, Checks: prChecksPending}, PRStatusKnown: true},
		{Name: "web", State: "idle", Context: -1,
			PRRepo: "o/r", PRNumber: 96, PRStatus: PRStatus{State: "MERGED", Checks: prChecksPass}, PRStatusKnown: true},
		{Name: "scratch", State: "idle", Context: -1},
		{Name: "fresh", State: "idle", Context: -1, PRRepo: "o/r", PRNumber: 77},
	}
	return rows
}

// switcherRowLines is the view's row lines, ANSI stripped, header and
// filter lines dropped.
func switcherRowLines(m switcherModel) []string {
	var out []string
	for i, l := range strings.Split(ansi.Strip(m.View()), "\n") {
		if i == 0 || strings.HasPrefix(l, "/") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// col is the display column where sub starts in line, -1 when absent.
func col(line, sub string) int {
	i := strings.Index(line, sub)
	if i < 0 {
		return -1
	}
	return lipgloss.Width(line[:i])
}

// Each session's PR shows next to its name, in the lobby's glyphs: the checks
// glyph for an open or draft PR, none once merged, none while the status is
// not cached yet.
func TestSwitcherShowsPRs(t *testing.T) {
	m := newTestSwitcher(swPRRows(), "billing-service", nil)
	m.width = 120
	lines := switcherRowLines(m)
	want := map[string]string{
		"billing-service": "#311 ✓",
		"api":             "#1204 ✗",
		"docs":            "#482 ●",
		"web":             "#96 ",
		"fresh":           "#77 ",
	}
	for _, l := range lines {
		for name, pr := range want {
			if strings.Contains(l, " "+name+" ") && !strings.Contains(l, pr) {
				t.Errorf("row %q lacks %q", l, pr)
			}
		}
		if strings.Contains(l, "scratch") && strings.Contains(l, "#") {
			t.Errorf("a session with no PR shows one: %q", l)
		}
	}
	if strings.Contains(ansi.Strip(m.View()), "#96 ✓") {
		t.Error("a merged PR shows its checks")
	}
}

// The PR column lines up, and so does the state after it, whatever the
// name's width — wide characters included — and whether a row has a PR.
func TestSwitcherPRColumnAligned(t *testing.T) {
	rows := swPRRows()
	rows = append(rows, swSession{Name: "日本-api", State: "idle", Context: -1, PRRepo: "o/r", PRNumber: 5})
	m := newTestSwitcher(rows, "billing-service", nil)
	m.width = 120
	prCol, stateCol := -1, -1
	for _, l := range switcherRowLines(m) {
		if c := col(l, "#"); c >= 0 {
			if prCol < 0 {
				prCol = c
			} else if c != prCol {
				t.Errorf("PR at column %d, want %d: %q", c, prCol, l)
			}
		}
		if c := col(l, "idle"); c >= 0 {
			if stateCol < 0 {
				stateCol = c
			} else if c != stateCol {
				t.Errorf("state at column %d, want %d: %q", c, stateCol, l)
			}
		}
	}
	if prCol < 0 || stateCol < 0 {
		t.Fatalf("no PR or state found")
	}
}

// A fleet with no PRs lays out exactly as before the column existed: the
// state follows the name, not a padded column.
func TestSwitcherNoPRsNoColumn(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a-much-longer-name", "b"), "c", nil)
	for _, l := range switcherRowLines(m) {
		if strings.Contains(l, " b ") && !strings.Contains(l, " b  "+swStateText("idle")) {
			t.Errorf("row padded with no PR in the fleet: %q", l)
		}
	}
}

// The popup's width: the PR column is shown wherever the names and states
// still fit beside it, and dropped (fleet-wide, so alignment holds) before
// any name or state is cut.
func TestSwitcherPRColumnYieldsWhenNarrow(t *testing.T) {
	for _, w := range []int{200, 120, 80, 60, 45, 40} {
		m := newTestSwitcher(swPRRows(), "billing-service", nil)
		m.width = w
		lines := switcherRowLines(m)
		anyPR := false
		for _, l := range lines {
			if lipgloss.Width(l) > w {
				t.Errorf("w=%d: row %d wide: %q", w, lipgloss.Width(l), l)
			}
			if strings.Contains(l, "#") {
				anyPR = true
			}
		}
		for _, s := range swPRRows() {
			found := false
			for _, l := range lines {
				if strings.Contains(l, " "+s.Name) && strings.Contains(l, swStateText(s.State)) {
					found = true
				}
			}
			if w >= 45 && !found {
				t.Errorf("w=%d: %s's name or state cut:\n%s", w, s.Name, strings.Join(lines, "\n"))
			}
		}
		if w >= 60 && !anyPR {
			t.Errorf("w=%d: PR column dropped though it fits:\n%s", w, strings.Join(lines, "\n"))
		}
		if w == 45 && anyPR {
			t.Errorf("w=%d: PR column kept at the cost of the state:\n%s", w, strings.Join(lines, "\n"))
		}
	}
}

// The popup is sized to hold the PR column.
func TestSwitcherContentWidthHoldsPRs(t *testing.T) {
	// A topic long enough that the rows, not the header (which names the
	// back target), decide the width either way.
	long := func(rows []swSession) []swSession {
		rows[0].Topic = strings.Repeat("x", 80)
		return rows
	}
	with := newTestSwitcher(long(swPRRows()), "billing-service", nil)
	rows := long(swPRRows())
	for i := range rows {
		rows[i].PRNumber = 0
	}
	without := newTestSwitcher(rows, "billing-service", nil)
	if switcherContentWidth(with) <= switcherContentWidth(without) {
		t.Errorf("content width %d with PRs, %d without", switcherContentWidth(with), switcherContentWidth(without))
	}
}

// Typing a PR number, with or without "#", filters to that session.
func TestSwitcherFilterByPR(t *testing.T) {
	rows := swPRRows()
	for _, q := range []string{"311", "#311", "#31"} {
		got := swNames(switcherFilter(rows, q))
		if len(got) != 1 || got[0] != "billing-service" {
			t.Errorf("filter %q = %v, want [billing-service]", q, got)
		}
	}
	if got := switcherFilter(rows, "#999"); len(got) != 0 {
		t.Errorf("filter #999 = %v", swNames(got))
	}
}

// The colours are the lobby's, on the selected row too and in both themes.
func TestSwitcherPRColours(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(orig)
	was := lipgloss.HasDarkBackground()
	defer lipgloss.SetHasDarkBackground(was)
	for _, dark := range []bool{true, false} {
		lipgloss.SetHasDarkBackground(dark)
		m := newTestSwitcher(swPRRows(), "billing-service", nil)
		m.width = 120
		// The cursor starts on api (#1204 ✗), the selected row.
		if got := m.rows()[m.sel].Name; got != "api" {
			t.Fatalf("selected %q, want api", got)
		}
		v := m.View()
		// The selected row's background is reopened after each reset
		// (swHighlightRow), so its cell is matched piece by piece.
		for _, want := range []string{
			prOpenStyle.Render("#1204"), prFailStyle.Render("✗"),
			prDraftStyle.Render("#482") + " " + prPendingStyle.Render("●"),
			prMergedStyle.Render("#96"),
			prOpenStyle.Render("#311") + " " + prPassStyle.Render("✓"),
		} {
			if !strings.Contains(v, want) {
				t.Errorf("dark=%v: view lacks %q:\n%q", dark, want, v)
			}
		}
	}
}

// The popup reads the shared PR status cache the heads write; it never runs
// gh itself.
func TestSwitcherSnapshotAttachesPRStatus(t *testing.T) {
	withPRCacheDir(t)
	now := time.Now()
	writePRCacheEntry(t, "o/r", 311, PRStatus{At: now, State: "OPEN", Checks: prChecksPass})
	pr := strings.Repeat("\t", 14)
	sessOut := "api\tIdle\t1754700000\t37" + pr + "o/r#311\n" +
		"web\tIdle\t1754700000\t37" + pr + "o/r#96\n"
	paneOut := "api\t%2\tondeck-head\tt\nweb\t%3\tondeck-head\tt\n"
	msg := switcherSnapshotFrom(sessOut, paneOut, "c1\tapi\t\n", "c1", now)
	byName := map[string]swSession{}
	for _, s := range msg.sessions {
		byName[s.Name] = s
	}
	if s := byName["api"]; s.PRNumber != 311 || !s.PRStatusKnown || s.PRStatus.Checks != prChecksPass {
		t.Errorf("api = %+v", s)
	}
	if s := byName["web"]; s.PRNumber != 96 || s.PRStatusKnown {
		t.Errorf("web (no cache entry) = %+v", s)
	}
}
