package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// swPickRoot makes a launch.project_dirs root holding the named git
// checkouts and returns it.
func swPickRoot(t *testing.T, names ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, n := range names {
		if err := os.MkdirAll(filepath.Join(root, n, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// swPickModel is a lobby with projects under one root and the given
// `claude:` block.
func swPickModel(t *testing.T, cc ClaudeConfig) swModel {
	t.Helper()
	m := newSwModelFor("%9", cc)
	m.width, m.height = 100, 30
	m.cond.client = "/dev/ttys001"
	m.projectDirs = []string{swPickRoot(t, "alpha", "beta", "api-gateway", "zapi")}
	return m
}

// swPickAccounts has "home" (the default) and "work".
func swPickAccounts() ClaudeConfig {
	return ClaudeConfig{DefaultAccount: "home", Accounts: map[string]ClaudeAccount{
		"home": {},
		"work": {ConfigDir: "~/.claude-work"},
	}}
}

func swRunes(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

func swPickPress(t *testing.T, m swModel, keys ...tea.KeyMsg) (swModel, tea.Cmd) {
	t.Helper()
	var cmd tea.Cmd
	for _, k := range keys {
		var next tea.Model
		next, cmd = m.Update(k)
		m = next.(swModel)
	}
	return m, cmd
}

// swCaptureLaunch swaps swLaunch for one that records its arguments, runs
// cmd, and returns what was launched.
func swCaptureLaunch(t *testing.T, cmd tea.Cmd) (query, account string) {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected a launch command, got nil")
	}
	orig := swLaunch
	t.Cleanup(func() { swLaunch = orig })
	swLaunch = func(_ context.Context, q, a string) (string, error) {
		query, account = q, a
		return "new", nil
	}
	if _, ok := cmd().(swCreateMsg); !ok {
		t.Fatal("launch command did not return a swCreateMsg")
	}
	return query, account
}

func TestSwFilterProjects(t *testing.T) {
	ps := []remoteProject{{Name: "alpha"}, {Name: "api-gateway"}, {Name: "beta"}, {Name: "zapi"}, {Name: "API"}}
	names := func(idx []int) []string {
		var out []string
		for _, i := range idx {
			out = append(out, ps[i].Name)
		}
		return out
	}
	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"", []string{"alpha", "api-gateway", "beta", "zapi", "API"}},
		{"  ", []string{"alpha", "api-gateway", "beta", "zapi", "API"}},
		// Prefix matches first, then substrings, each in listing order.
		{"api", []string{"api-gateway", "API", "zapi"}},
		{"A", []string{"alpha", "api-gateway", "API", "beta", "zapi"}},
		{"nope", nil},
	} {
		if got := names(swFilterProjects(ps, tc.q)); !slices.Equal(got, tc.want) {
			t.Errorf("filter %q = %v, want %v", tc.q, got, tc.want)
		}
	}
}

func TestLaunchArgs(t *testing.T) {
	if got, want := launchArgs("api", ""), []string{"-n", "-d", "--", "api"}; !slices.Equal(got, want) {
		t.Errorf("no account: %v, want %v", got, want)
	}
	if got, want := launchArgs("/p/api", "work"), []string{"-n", "-d", "-a", "work", "--", "/p/api"}; !slices.Equal(got, want) {
		t.Errorf("with account: %v, want %v", got, want)
	}
	// A query that looks like a flag stays behind --.
	if got := launchArgs("-a", ""); got[len(got)-2] != "--" {
		t.Errorf("query must follow --: %v", got)
	}
}

func TestSwNewPickerOpensWithProjects(t *testing.T) {
	m, _ := swPickPress(t, swPickModel(t, ClaudeConfig{}), swRunes("n"))
	if !m.creating {
		t.Fatal("n must open the picker")
	}
	if len(m.newPick.projects) != 4 || len(m.newPick.matches) != 4 {
		t.Fatalf("picker must list every project: %+v", m.newPick)
	}
	view := ansi.Strip(m.View())
	for _, want := range []string{"new session:", "alpha", "api-gateway", "zapi", "esc cancel"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	// Single account: no account line, no tab hint.
	if strings.Contains(view, "account:") || strings.Contains(view, "tab account") {
		t.Errorf("a single-account picker must not show the account line:\n%s", view)
	}
}

func TestSwNewPickerFilterAndEnterLaunchesHighlighted(t *testing.T) {
	m := swPickModel(t, ClaudeConfig{})
	m, _ = swPickPress(t, m, swRunes("n"), swRunes("a"), swRunes("p"), swRunes("i"))
	if got := m.newPick.projects[m.newPick.matches[0]].Name; got != "api-gateway" || len(m.newPick.matches) != 2 {
		t.Fatalf("filter api: first %q, %d matches", got, len(m.newPick.matches))
	}
	m, _ = swPickPress(t, m, tea.KeyMsg{Type: tea.KeyDown})
	m, cmd := swPickPress(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.creating || !m.createBusy {
		t.Errorf("enter must close the picker and start a launch: creating=%v busy=%v", m.creating, m.createBusy)
	}
	q, a := swCaptureLaunch(t, cmd)
	if filepath.Base(q) != "zapi" || !filepath.IsAbs(q) || a != "" {
		t.Errorf("launched %q on %q, want zapi's path with no account", q, a)
	}
}

func TestSwNewPickerCursorKeys(t *testing.T) {
	m, _ := swPickPress(t, swPickModel(t, ClaudeConfig{}), swRunes("n"),
		tea.KeyMsg{Type: tea.KeyCtrlN}, tea.KeyMsg{Type: tea.KeyCtrlN}, tea.KeyMsg{Type: tea.KeyUp})
	if m.newPick.cursor != 1 {
		t.Errorf("cursor = %d, want 1", m.newPick.cursor)
	}
	m, _ = swPickPress(t, m, tea.KeyMsg{Type: tea.KeyCtrlP}, tea.KeyMsg{Type: tea.KeyCtrlP})
	if m.newPick.cursor != 0 {
		t.Errorf("cursor must clamp at the top, got %d", m.newPick.cursor)
	}
	// Typing resets the highlight to the best match.
	m, _ = swPickPress(t, m, tea.KeyMsg{Type: tea.KeyDown}, swRunes("b"))
	if m.newPick.cursor != 0 || m.createInput != "b" {
		t.Errorf("typing must reset the cursor: cursor=%d input=%q", m.newPick.cursor, m.createInput)
	}
	m, _ = swPickPress(t, m, tea.KeyMsg{Type: tea.KeyBackspace})
	if m.createInput != "" || len(m.newPick.matches) != 4 {
		t.Errorf("backspace must edit the filter: input=%q matches=%d", m.createInput, len(m.newPick.matches))
	}
}

func TestSwNewPickerNoMatchLaunchesTypedText(t *testing.T) {
	m, _ := swPickPress(t, swPickModel(t, ClaudeConfig{}), swRunes("n"), swRunes("~/elsewhere"))
	if len(m.newPick.matches) != 0 {
		t.Fatalf("expected no matches, got %d", len(m.newPick.matches))
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "as a query") {
		t.Errorf("the view must say enter launches the text as a query:\n%s", view)
	}
	_, cmd := swPickPress(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if q, a := swCaptureLaunch(t, cmd); q != "~/elsewhere" || a != "" {
		t.Errorf("launched %q on %q, want the typed text", q, a)
	}
}

func TestSwNewPickerEscCancels(t *testing.T) {
	m, cmd := swPickPress(t, swPickModel(t, swPickAccounts()), swRunes("n"), swRunes("al"), tea.KeyMsg{Type: tea.KeyEsc})
	if m.creating || m.createInput != "" || m.createBusy || cmd != nil || m.newPick.projects != nil {
		t.Errorf("esc must close and reset without launching: %+v", m.newPick)
	}
}

func TestSwNewPickerTabCyclesAccounts(t *testing.T) {
	m, _ := swPickPress(t, swPickModel(t, swPickAccounts()), swRunes("n"))
	if m.newPick.account != "" {
		t.Fatalf("picker must start on project default, got %q", m.newPick.account)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "account: project default") || !strings.Contains(view, "tab account") {
		t.Errorf("multi-account picker must show the account line:\n%s", view)
	}
	tab, back := tea.KeyMsg{Type: tea.KeyTab}, tea.KeyMsg{Type: tea.KeyShiftTab}
	var seen []string
	for range 3 {
		m, _ = swPickPress(t, m, tab)
		seen = append(seen, m.newPick.account)
	}
	if want := []string{"home", "work", ""}; !slices.Equal(seen, want) {
		t.Errorf("tab cycle = %q, want %q", seen, want)
	}
	m, _ = swPickPress(t, m, back)
	if m.newPick.account != "work" {
		t.Errorf("shift+tab from project default = %q, want work", m.newPick.account)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "account: work") {
		t.Errorf("account line must name the choice:\n%s", view)
	}
	_, cmd := swPickPress(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if q, a := swCaptureLaunch(t, cmd); filepath.Base(q) != "alpha" || a != "work" {
		t.Errorf("launched %q on %q, want alpha on work", q, a)
	}
}

func TestSwNewPickerTabInertSingleAccount(t *testing.T) {
	m, _ := swPickPress(t, swPickModel(t, ClaudeConfig{}), swRunes("n"), tea.KeyMsg{Type: tea.KeyTab})
	if m.newPick.account != "" || m.createInput != "" {
		t.Errorf("tab in a single-account picker must do nothing: account=%q input=%q", m.newPick.account, m.createInput)
	}
}

func TestSwNewPickerNFocusesAccounts(t *testing.T) {
	m, _ := swPickPress(t, swPickModel(t, swPickAccounts()), swRunes("N"))
	if !m.creating || !m.newPick.accountsFocus {
		t.Fatal("N must open the picker on the account list")
	}
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "▸ project default") || !strings.Contains(view, "work") || strings.Contains(view, "api-gateway") {
		t.Errorf("N must list accounts, not projects:\n%s", view)
	}
	// Typed letters do not land in the filter while the accounts have focus.
	m, _ = swPickPress(t, m, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyDown}, swRunes("x"))
	if m.createInput != "" {
		t.Errorf("account focus must not type into the filter: %q", m.createInput)
	}
	m, cmd := swPickPress(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || m.newPick.accountsFocus || m.newPick.account != "work" || !m.creating {
		t.Fatalf("enter must pick work and move to the projects: %+v cmd=%v", m.newPick, cmd != nil)
	}
	_, cmd = swPickPress(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if _, a := swCaptureLaunch(t, cmd); a != "work" {
		t.Errorf("launch account = %q, want work", a)
	}

	// Esc on the account list backs out entirely.
	m, _ = swPickPress(t, swPickModel(t, swPickAccounts()), swRunes("N"), tea.KeyMsg{Type: tea.KeyEsc})
	if m.creating {
		t.Error("esc on the account list must close the picker")
	}
}

func TestSwNewPickerNSingleAccountIsN(t *testing.T) {
	m, _ := swPickPress(t, swPickModel(t, ClaudeConfig{}), swRunes("N"))
	if !m.creating || m.newPick.accountsFocus {
		t.Errorf("N with one account must open the plain project picker: %+v", m.newPick)
	}
}

func TestSwNewPickerPreselectsWhenDefaultMaxed(t *testing.T) {
	now := time.Now()
	maxed := RateLimits{FiveHour: Window{UsedPercent: 100, Used: 100, ResetsAt: now.Add(time.Hour)}}
	ok := RateLimits{FiveHour: Window{UsedPercent: 12, Used: 12, ResetsAt: now.Add(time.Hour)}, SevenDay: Window{UsedPercent: 40, ResetsAt: now.Add(48 * time.Hour)}}

	cc := ClaudeConfig{DefaultAccount: "home", Accounts: map[string]ClaudeAccount{
		"home": {}, "alt": {ConfigDir: "~/.claude-alt"}, "work": {ConfigDir: "~/.claude-work"},
	}}
	m := swPickModel(t, cc)
	m.meters("home").rateOK, m.meters("home").rateLimits = true, maxed
	m.meters("alt").rateOK, m.meters("alt").rateLimits = true, maxed
	m.meters("work").rateOK, m.meters("work").rateLimits = true, ok
	m, _ = swPickPress(t, m, swRunes("n"))
	if m.newPick.account != "work" || m.newPick.why != preselectDefaultMaxed {
		t.Fatalf("maxed default must preselect the first unmaxed account: %+v", m.newPick)
	}
	view := ansi.Strip(m.View())
	for _, want := range []string{"account: work", "5h 12% · wk 40%", "(default maxed)"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}

	// N starts its account cursor on the preselection.
	m2 := swPickModel(t, cc)
	*m2.meters("home") = *m.meters("home")
	*m2.meters("work") = *m.meters("work")
	m2, _ = swPickPress(t, m2, swRunes("N"))
	if got := swNewPickChoices(cc)[m2.newPick.acctCursor]; got != "work" {
		t.Errorf("N cursor on %q, want work", got)
	}

	// Weekly maxed counts too; a reset window does not.
	m = swPickModel(t, swPickAccounts())
	m.meters("home").rateOK = true
	m.meters("home").rateLimits = RateLimits{SevenDay: Window{UsedPercent: 100, ResetsAt: now.Add(time.Hour)}}
	m.meters("work").rateOK, m.meters("work").rateLimits = true, ok
	if m, _ = swPickPress(t, m, swRunes("n")); m.newPick.account != "work" {
		t.Errorf("weekly-maxed default must preselect work, got %q", m.newPick.account)
	}
	m = swPickModel(t, swPickAccounts())
	m.meters("home").rateOK = true
	m.meters("home").rateLimits = RateLimits{FiveHour: Window{UsedPercent: 100, ResetsAt: now.Add(-time.Minute)}}
	if m, _ = swPickPress(t, m, swRunes("n")); m.newPick.account != "" || m.newPick.why != preselectNone {
		t.Errorf("a reset window is not maxed: %+v", m.newPick)
	}

	// Default not maxed, or its meters unknown: project default stays.
	m = swPickModel(t, swPickAccounts())
	if m, _ = swPickPress(t, m, swRunes("n")); m.newPick.account != "" || m.newPick.why != preselectNone {
		t.Errorf("unknown default meters must not preselect: %+v", m.newPick)
	}
}

func TestSwNewPickerWindowFitsHeight(t *testing.T) {
	var names []string
	for _, c := range "abcdefghijklmnopqrstuvwxyz" {
		names = append(names, "p"+string(c))
	}
	m := newSwModelFor("%9", ClaudeConfig{})
	m.width, m.height = 80, 12
	m.projectDirs = []string{swPickRoot(t, names...)}
	m, _ = swPickPress(t, m, swRunes("n"))
	for range 20 {
		m, _ = swPickPress(t, m, tea.KeyMsg{Type: tea.KeyDown})
	}
	view := ansi.Strip(m.View())
	if got := len(strings.Split(view, "\n")); got > m.height {
		t.Errorf("view is %d lines, more than the %d-line pane:\n%s", got, m.height, view)
	}
	if !strings.Contains(view, "▸ pu") || !strings.Contains(view, "more") {
		t.Errorf("the highlighted row and a more line must be on screen:\n%s", view)
	}
}

func TestSwPickWindow(t *testing.T) {
	for _, tc := range []struct{ n, rows, cursor, start, end int }{
		{3, 5, 2, 0, 3},
		{10, 4, 0, 0, 4},
		{10, 4, 5, 3, 7},
		{10, 4, 9, 6, 10},
	} {
		if s, e := swPickWindow(tc.n, tc.rows, tc.cursor); s != tc.start || e != tc.end {
			t.Errorf("swPickWindow(%d,%d,%d) = %d,%d want %d,%d", tc.n, tc.rows, tc.cursor, s, e, tc.start, tc.end)
		}
	}
}

func TestPreselectAccount(t *testing.T) {
	cc := ClaudeConfig{DefaultAccount: "home", Accounts: map[string]ClaudeAccount{
		"home": {}, "alt": {ConfigDir: "~/.claude-alt"}, "work": {ConfigDir: "~/.claude-work"},
	}}
	for _, tc := range []struct {
		name   string
		states map[string]acctMeterState
		want   string
		maxed  bool
	}{
		{"default free", map[string]acctMeterState{"home": acctFree}, "", false},
		{"default unknown", map[string]acctMeterState{}, "", false},
		// Names order is alt, home, work: alt is maxed, so work.
		{"first free other", map[string]acctMeterState{"home": acctMaxed, "alt": acctMaxed, "work": acctFree}, "work", true},
		{"free beats earlier unknown", map[string]acctMeterState{"home": acctMaxed, "work": acctFree}, "work", true},
		{"else first unknown", map[string]acctMeterState{"home": acctMaxed, "work": acctMaxed}, "alt", true},
		{"all maxed", map[string]acctMeterState{"home": acctMaxed, "alt": acctMaxed, "work": acctMaxed}, "", true},
	} {
		got, why := preselectAccount(cc, func(n string) acctMeter { return acctMeter{State: tc.states[n]} })
		if maxed := why == preselectDefaultMaxed; got != tc.want || maxed != tc.maxed {
			t.Errorf("%s: got %q, %v; want %q, %v", tc.name, got, maxed, tc.want, tc.maxed)
		}
	}
	single := ClaudeConfig{DefaultAccount: "home", Accounts: map[string]ClaudeAccount{"home": {}}}
	if got, why := preselectAccount(single, func(string) acctMeter { return acctMeter{State: acctMaxed} }); got != "" || why != preselectNone {
		t.Errorf("single account: got %q, %v; want no preselection", got, why)
	}
}

// The phone's New picker decides from what the lobby publishes
// (webAccounts), the lobby's own picker from its meters; both go through
// preselectAccount and must land on the same account, including for an
// account that has no meter row on screen (published badge-only).
func TestRemoteAccountChoicesAgreeWithLobby(t *testing.T) {
	now := time.Now()
	maxed := RateLimits{FiveHour: Window{UsedPercent: 100, ResetsAt: now.Add(time.Hour)}}
	free := RateLimits{FiveHour: Window{UsedPercent: 12, ResetsAt: now.Add(time.Hour)}, SevenDay: Window{UsedPercent: 40, ResetsAt: now.Add(48 * time.Hour)}}
	cc := ClaudeConfig{DefaultAccount: "home", Accounts: map[string]ClaudeAccount{
		"home": {}, "alt": {ConfigDir: "~/.claude-alt"}, "work": {ConfigDir: "~/.claude-work"},
	}}
	type meter struct {
		ok bool
		rl RateLimits
	}
	for _, tc := range []map[string]meter{
		{"home": {true, maxed}, "alt": {true, maxed}, "work": {true, free}},
		{"home": {true, maxed}, "work": {true, maxed}},
		{"home": {true, free}, "work": {true, free}},
		{"home": {false, RateLimits{}}},
	} {
		m := swPickModel(t, cc)
		for n, mt := range tc {
			m.meters(n).rateOK, m.meters(n).rateLimits = mt.ok, mt.rl
		}
		wantAcct, wantMaxed := m.swPreselectAccount(now)
		accts, got, gotMaxed := remoteAccountChoices(cc, m.webAccounts(), now)
		if got != wantAcct || gotMaxed != wantMaxed {
			t.Errorf("%v: web preselects %q, %v; lobby %q, %v", tc, got, gotMaxed, wantAcct, wantMaxed)
		}
		for _, a := range accts {
			if a.Maxed != swAccountMaxed(m.meters(a.Name), now) {
				t.Errorf("%v: %s maxed = %v, lobby says %v", tc, a.Name, a.Maxed, !a.Maxed)
			}
		}
	}
}

func TestSwNewPickerLeastUsedText(t *testing.T) {
	cc := swPickAccounts()
	m := swPickModel(t, cc)
	if got := m.accountChoiceText("", time.Now()); got != "project default" {
		t.Errorf("project mode text = %q, want project default", got)
	}
	cc.Select = selectLeastUsed
	m = swPickModel(t, cc)
	if got := m.accountChoiceText("", time.Now()); got != "auto (least used)" {
		t.Errorf("least_used text = %q, want auto (least used)", got)
	}
}
