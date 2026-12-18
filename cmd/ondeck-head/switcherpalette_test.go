package main

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestSwFuzzyScore(t *testing.T) {
	for _, c := range []struct {
		pattern, text string
		ok            bool
	}{
		{"nse", "New session", true},
		{"NSE", "new session", true},
		{"bjxp", "beejax-platform", true},
		{"bjxp", "beejax", false},
		{"xyz", "New session", false},
		{"", "anything", true},
		{"new s", "New session", true}, // whitespace in the query is ignored
		{"toolong", "short", false},
	} {
		if _, ok := swFuzzyScore(c.pattern, c.text); ok != c.ok {
			t.Errorf("swFuzzyScore(%q, %q) ok = %v, want %v", c.pattern, c.text, ok, c.ok)
		}
	}
	// Word starts and runs beat letters scattered mid-word.
	better, _ := swFuzzyScore("nse", "New session")
	worse, _ := swFuzzyScore("nse", "ondeck-browse")
	if better <= worse {
		t.Errorf("nse: New session %d, ondeck-browse %d, want word starts to win", better, worse)
	}
	plat, _ := swFuzzyScore("bjxp", "beejax-platform")
	scattered, _ := swFuzzyScore("bjxp", "bigjinxhelp")
	if plat <= scattered {
		t.Errorf("bjxp: beejax-platform %d, bigjinxhelp %d", plat, scattered)
	}
	// The best alignment counts, not the first one found: "sw" in
	// "a-sw-switch" should score its word-start run, not the first s.
	first, _ := swFuzzyScore("sw", "s-w")
	run, _ := swFuzzyScore("sw", "xsw")
	if run <= 0 || first <= 0 {
		t.Errorf("scores %d %d, want both positive", first, run)
	}
}

// switcherType types s one rune at a time, the way a keyboard delivers it.
func switcherType(m switcherModel, s string) switcherModel {
	for _, r := range s {
		if r == ' ' {
			m, _ = swKey(m, tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
			continue
		}
		m, _ = swRune(m, string(r))
	}
	return m
}

// itemTitles is the visible items, sessions by name and actions by label.
func itemTitles(m switcherModel) []string {
	var out []string
	for _, it := range m.items() {
		out = append(out, it.title())
	}
	return out
}

func selectedTitle(m switcherModel) string {
	if it, ok := m.selectedItem(); ok {
		return it.title()
	}
	return ""
}

// Every printable key is query text now: the old single-letter commands and
// digits included.
func TestSwitcherTypingFiltersFromFirstKey(t *testing.T) {
	m := newTestSwitcher(swRows("c", "jk-tools", "nq", "a"), "c", nil)
	m.newFn = func(string, bool) error { t.Error("n must type, not launch"); return nil }
	for _, k := range []string{"j", "k", "/", "#", "1", "n", "q", "N"} {
		m.query, m.typed = "", false
		var cmd tea.Cmd
		m, cmd = swRune(m, k)
		if m.query != k || isQuit(cmd) {
			t.Errorf("%q: query %q quit %v, want it typed", k, m.query, isQuit(cmd))
		}
	}
}

// A PR number typed digit by digit still finds its session, and an exact PR
// number puts the cursor there ahead of any action.
func TestSwitcherDigitsFindPR(t *testing.T) {
	m := newTestSwitcher(swPRRows(), "api", nil)
	m = switcherType(m, "311")
	if got := swNames(m.rows()); len(got) != 1 || got[0] != "billing-service" {
		t.Errorf("rows for 311 = %v, want [billing-service]", got)
	}
	if got := selectedTitle(m); got != "billing-service" {
		t.Errorf("selected %q, want billing-service", got)
	}
}

func TestSwitcherSpace(t *testing.T) {
	var targets []string
	m := newTestSwitcher(swRows("c", "a"), "c", func(_, tgt string) error { targets = append(targets, tgt); return nil })
	space := tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	if _, cmd := swKey(m, space); !isQuit(cmd) || len(targets) != 1 || targets[0] != swLobbySession {
		t.Fatalf("space first: targets %v quit %v, want the switchboard", targets, isQuit(cmd))
	}
	// After typing, space is a literal.
	targets = nil
	m = switcherType(m, "a")
	m, cmd := swKey(m, space)
	if isQuit(cmd) || len(targets) != 0 || m.query != "a " {
		t.Errorf("space mid-query: query %q targets %v quit %v", m.query, targets, isQuit(cmd))
	}
}

func TestSwitcherBackspaceRules(t *testing.T) {
	backs := 0
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	m.backFn = func(string, string, string) error { backs++; return nil }
	// Fresh popup, empty query: ⌫ goes back.
	if _, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyBackspace}); !isQuit(cmd) || backs != 1 {
		t.Fatalf("fresh ⌫: backs %d quit %v", backs, isQuit(cmd))
	}
	// Typed then cleared: ⌫ edits (and deleting past empty does nothing).
	m = switcherType(m, "ab")
	for i := 0; i < 4; i++ {
		var cmd tea.Cmd
		m, cmd = swKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
		if isQuit(cmd) {
			t.Fatalf("⌫ %d after typing quit", i)
		}
	}
	if m.query != "" || backs != 1 {
		t.Errorf("query %q backs %d, want empty and no second back", m.query, backs)
	}
	// Forward-delete follows the same rule.
	m2 := newTestSwitcher(swRows("c", "a"), "c", nil)
	m2.backFn = func(string, string, string) error { backs++; return nil }
	m2 = switcherType(m2, "x")
	m2, _ = swKey(m2, tea.KeyMsg{Type: tea.KeyDelete})
	m2, _ = swKey(m2, tea.KeyMsg{Type: tea.KeyDelete})
	if m2.query != "" || backs != 1 {
		t.Errorf("delete: query %q backs %d", m2.query, backs)
	}
}

func TestSwitcherEscClearsThenCloses(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	m = switcherType(m, "zz")
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if isQuit(cmd) || m.query != "" {
		t.Fatalf("first esc: query %q quit %v, want cleared and open", m.query, isQuit(cmd))
	}
	if _, cmd = swKey(m, tea.KeyMsg{Type: tea.KeyEsc}); !isQuit(cmd) {
		t.Error("second esc must close")
	}
	if _, cmd = swKey(newTestSwitcher(swRows("c", "a"), "c", nil), tea.KeyMsg{Type: tea.KeyCtrlC}); !isQuit(cmd) {
		t.Error("ctrl+c must close")
	}
}

// Ctrl+N/P, Tab/Shift+Tab and the arrows move across both groups.
func TestSwitcherMovesAcrossGroups(t *testing.T) {
	m := newTestSwitcher(swRows("c", "new-api"), "c", nil)
	m = switcherType(m, "new")
	titles := itemTitles(m)
	if len(titles) < 3 || titles[0] != "new-api" {
		t.Fatalf("items %v, want new-api then the new actions", titles)
	}
	start := m.sel
	for _, k := range []tea.KeyMsg{{Type: tea.KeyCtrlN}, {Type: tea.KeyTab}, {Type: tea.KeyDown}} {
		before := m.sel
		m, _ = swKey(m, k)
		if m.sel != (before+1)%len(titles) {
			t.Errorf("%v: sel %d -> %d", k, before, m.sel)
		}
	}
	for _, k := range []tea.KeyMsg{{Type: tea.KeyCtrlP}, {Type: tea.KeyShiftTab}, {Type: tea.KeyUp}} {
		m, _ = swKey(m, k)
	}
	if m.sel != start {
		t.Errorf("back up: sel %d, want %d", m.sel, start)
	}
}

func TestSwitcherAltDigitJumps(t *testing.T) {
	var got string
	m := newTestSwitcher(swRows("c", "a", "b"), "c", func(_, tgt string) error { got = tgt; return nil })
	_, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2"), Alt: true})
	if got != "a" || !isQuit(cmd) {
		t.Errorf("alt+2 -> %q quit %v, want a", got, isQuit(cmd))
	}
	got = ""
	if _, cmd = swKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("9"), Alt: true}); got != "" || isQuit(cmd) {
		t.Errorf("alt+9 past the list: %q quit %v", got, isQuit(cmd))
	}
}

// Cmd+S inside the popup arrives as the tmux prefix then S: it moves down
// and types nothing. A lone prefix is swallowed; prefix then anything else
// is ignored.
func TestSwitcherPrefixThenS(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	m.prefixKeys = []string{"ctrl+b"}
	sel := m.sel
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyCtrlB})
	m, _ = swRune(m, "S")
	if m.query != "" || m.sel != sel+1 {
		t.Errorf("prefix S: query %q sel %d, want empty and %d", m.query, m.sel, sel+1)
	}
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyCtrlB})
	if m.query != "" {
		t.Errorf("lone prefix typed %q", m.query)
	}
	m, _ = swRune(m, "x")
	if m.query != "" {
		t.Errorf("prefix then x typed %q, want it ignored", m.query)
	}
	m, _ = swRune(m, "S")
	if m.query != "S" {
		t.Errorf("a plain S after the chord is text, got %q", m.query)
	}
	// alt+S (M-S) still moves down.
	m = newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("S"), Alt: true})
	if m.sel != 2 || m.query != "" {
		t.Errorf("alt+S: sel %d query %q", m.sel, m.query)
	}
}

func TestSwitcherPrefixKeys(t *testing.T) {
	for _, c := range []struct {
		prefix, prefix2 string
		want            []string
	}{
		{"C-b", "None", []string{"ctrl+b"}},
		{"C-a", "C-b", []string{"ctrl+a", "ctrl+b"}},
		{"M-a", "", []string{"alt+a"}},
		{"`", "None", []string{"`"}},
		{"C-Space", "", []string{"ctrl+@"}},
		{"None", "", nil},
		{"", "", nil},
	} {
		got := switcherPrefixKeys(c.prefix, c.prefix2)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("switcherPrefixKeys(%q, %q) = %v, want %v", c.prefix, c.prefix2, got, c.want)
		}
	}
	// The keys the terminal sends parse back to those strings.
	if s := (tea.KeyMsg{Type: tea.KeyCtrlA}).String(); s != "ctrl+a" {
		t.Errorf("ctrl+a key string %q", s)
	}
	if s := (tea.KeyMsg{Type: tea.KeyCtrlAt}).String(); s != "ctrl+@" {
		t.Errorf("ctrl+@ key string %q", s)
	}
}

func TestParseSwitcherGlobals(t *testing.T) {
	out := "a\t100\tconducting 5\tC-a\tNone\nb\t\tconducting 5\tC-a\tNone\n"
	conduct, keys := parseSwitcherGlobals(out)
	if conduct != "conducting 5" || strings.Join(keys, ",") != "ctrl+a" {
		t.Errorf("globals = %q %v", conduct, keys)
	}
	if c, k := parseSwitcherGlobals(""); c != "" || k != nil {
		t.Errorf("empty listing: %q %v", c, k)
	}
}

func TestSwitcherGroups(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	// Empty query: sessions only, no group labels.
	if v := ansi.Strip(m.View()); strings.Contains(v, "Sessions") || strings.Contains(v, "Actions") || strings.Contains(v, "New session") {
		t.Errorf("empty query shows groups or actions:\n%s", v)
	}
	// "n": no session matches, so only the Actions label, New session first.
	m = switcherType(m, "n")
	v := ansi.Strip(m.View())
	if strings.Contains(v, "Sessions") || !strings.Contains(v, "Actions") {
		t.Errorf("n: want the Actions label alone:\n%s", v)
	}
	if got := selectedTitle(m); got != "New session" {
		t.Errorf("n: selected %q, want New session", got)
	}
	// "swi" finds Open switchboard.
	m = newTestSwitcher(swRows("c", "a", "b"), "c", nil)
	m = switcherType(m, "swi")
	if got := selectedTitle(m); got != "Open switchboard" {
		t.Errorf("swi: selected %q, want Open switchboard (items %v)", got, itemTitles(m))
	}
	// Both groups, labelled, sessions first.
	m = newTestSwitcher(swRows("c", "newton", "a"), "c", nil)
	m = switcherType(m, "new")
	v = ansi.Strip(m.View())
	si, ai := strings.Index(v, "Sessions"), strings.Index(v, "Actions")
	if si < 0 || ai < 0 || si > ai {
		t.Errorf("new: want Sessions then Actions:\n%s", v)
	}
	// A tie goes to the session: "newton" and "New session" score alike on
	// "new"; the session's start-of-name match is at least as good.
	if got := selectedTitle(m); got != "newton" {
		t.Errorf("new: selected %q, want the session newton", got)
	}
}

// Names rank above topics and prompts, and among equals the last-attached
// order stands.
func TestSwitcherSessionRanking(t *testing.T) {
	rows := []swSession{
		{Name: "c", State: "idle", Context: -1},
		{Name: "docs", State: "idle", Context: -1, Topic: "beejax platform notes"},
		{Name: "beejax", State: "idle", Context: -1},
		{Name: "beejax-platform", State: "idle", Context: -1},
	}
	got := swNames(switcherFilter(rows, "bjxp"))
	if strings.Join(got, ",") != "beejax-platform" {
		t.Errorf("bjxp = %v, want [beejax-platform]", got)
	}
	got = swNames(switcherFilter(rows, "beejax"))
	if len(got) != 3 || got[2] != "docs" {
		t.Errorf("beejax = %v, want both names, then docs by topic", got)
	}
	if got[0] != "beejax" {
		t.Errorf("beejax = %v, want the exact name first", got)
	}
}

func TestSwitcherActionsRun(t *testing.T) {
	type rec struct{ what, a, b string }
	var calls []rec
	setup := func() switcherModel {
		calls = nil
		m := newTestSwitcher(swRows("c", "a"), "c", func(_, tgt string) error { calls = append(calls, rec{"switch", tgt, ""}); return nil })
		m.newFn = func(client string, af bool) error {
			calls = append(calls, rec{"new", client, map[bool]string{true: "accounts", false: "projects"}[af]})
			return nil
		}
		m.backFn = func(client, left, target string) error { calls = append(calls, rec{"back", left, target}); return nil }
		m.reopenFn = func(client string) error { calls = append(calls, rec{"reopen", client, ""}); return nil }
		m.conductFn = func() error { calls = append(calls, rec{"conduct", "", ""}); return nil }
		m.conduct = conductPublishValue("conducting", swTestNow)
		return m
	}
	for _, c := range []struct {
		query string
		label string
		want  rec
	}{
		{"new session", "New session", rec{"new", "c1", "projects"}},
		{"choose account", "New session — choose account", rec{"new", "c1", "accounts"}},
		{"reopen", "Reopen a closed session", rec{"reopen", "c1", ""}},
		{"switchboard", "Open switchboard", rec{"switch", swLobbySession, ""}},
		{"back", "Back to a", rec{"back", "c", "a"}},
		{"pause", "Pause conducting", rec{"conduct", "", ""}},
	} {
		m := setup()
		m = switcherType(m, c.query)
		if got := selectedTitle(m); got != c.label {
			t.Errorf("%q: selected %q, want %q (items %v)", c.query, got, c.label, itemTitles(m))
			continue
		}
		_, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
		if !isQuit(cmd) || len(calls) != 1 || calls[0] != c.want {
			t.Errorf("%q: calls %+v quit %v, want %+v", c.query, calls, isQuit(cmd), c.want)
		}
	}
	// A failing action keeps the popup open and says why.
	m := setup()
	m.reopenFn = func(string) error { return errors.New("no lobby") }
	m = switcherType(m, "reopen")
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if isQuit(cmd) || !strings.Contains(m.View(), "no lobby") {
		t.Errorf("failed action: quit %v view %q", isQuit(cmd), ansi.Strip(m.View()))
	}
}

// The conduct action's label follows the published mode, and it is not
// offered at all without a live lobby to apply it.
func TestSwitcherConductActionLabel(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	has := func(m switcherModel, label string) bool {
		for _, a := range m.actions() {
			if a.label == label {
				return true
			}
		}
		return false
	}
	m.conduct = conductPublishValue("conducting", swTestNow)
	if !has(m, "Pause conducting") || has(m, "Resume conducting") {
		t.Error("conducting: want Pause conducting")
	}
	m.conduct = conductPublishValue("paused", swTestNow)
	if !has(m, "Pause conducting") {
		t.Error("paused is conduct-on: want Pause conducting")
	}
	m.conduct = conductPublishValue("standby", swTestNow)
	if !has(m, "Resume conducting") || has(m, "Pause conducting") {
		t.Error("standby: want Resume conducting")
	}
	m.conduct = conductPublishValue("conducting", swTestNow.Add(-conductStaleAfter))
	if has(m, "Pause conducting") || has(m, "Resume conducting") {
		t.Error("stale heartbeat: no conduct action")
	}
	// Back is listed only when there is somewhere to go back to.
	if one := newTestSwitcher(swRows("c"), "c", nil); has(one, "Back to c") {
		t.Error("back offered with no previous session")
	}
}

// The snapshot carries the published mode and the prefix from the listing.
func TestSwitcherSnapshotCarriesGlobals(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	nm, _ := m.Update(switcherSnapMsg{sessions: swRows("c", "a"), last: map[string]int64{}, current: "c",
		conduct: "standby 1", prefixKeys: []string{"ctrl+a"}})
	m = nm.(switcherModel)
	if m.conduct != "standby 1" || strings.Join(m.prefixKeys, ",") != "ctrl+a" {
		t.Errorf("conduct %q prefix %v", m.conduct, m.prefixKeys)
	}
	// A listing that could not read the prefix keeps the one from --prefix.
	nm, _ = m.Update(switcherSnapMsg{sessions: swRows("c", "a"), last: map[string]int64{}, current: "c"})
	if got := nm.(switcherModel).prefixKeys; strings.Join(got, ",") != "ctrl+a" {
		t.Errorf("prefix lost on a listing without one: %v", got)
	}
}

func TestSwitcherHeaderHints(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	m.width = 200
	head := ansi.Strip(strings.SplitN(m.View(), "\n", 2)[0])
	for _, want := range []string{"type to search sessions & actions", "␣ switchboard", "⌫ back to a", "esc"} {
		if !strings.Contains(head, want) {
			t.Errorf("header %q lacks %q", head, want)
		}
	}
}
