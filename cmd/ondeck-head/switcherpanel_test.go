package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

type panelCall struct{ what, a, b string }

// panelSwitcher is a popup on "c" with a live lobby, every doer recorded.
func panelSwitcher(rows []swSession) (*switcherModel, *[]panelCall) {
	m := newTestSwitcher(rows, "c", nil)
	m.conduct = conductPublishValue("conducting", swTestNow)
	m.clipboard = true
	calls := &[]panelCall{}
	rec := func(what, a, b string) { *calls = append(*calls, panelCall{what, a, b}) }
	m.priorityFn = func(target string, on bool) error {
		rec("priority", target, map[bool]string{true: "on", false: "off"}[on])
		return nil
	}
	m.promptFn = func(client string, kind newRequestKind, session string) error {
		rec("prompt:"+kind.verb(), client, session)
		return nil
	}
	m.endFn = func(pane string, verb endVerb) error { rec("end:"+string(verb), pane, ""); return nil }
	m.openFn = func(url string) error { rec("open", url, ""); return nil }
	m.copyFn = func(text string) error { rec("copy", text, ""); return nil }
	m.stayFn = func(pane, session string, arm bool) error { rec("stay", pane, session); return nil }
	return &m, calls
}

func panelRows() []swSession {
	rows := swRows("c", "a")
	rows[0].HeadPane = "%1"
	rows[1].HeadPane, rows[1].PRRepo, rows[1].PRNumber = "%2", "o/r", 7
	return rows
}

func labels(acts []switcherAction) []string {
	var out []string
	for _, a := range acts {
		out = append(out, a.label)
	}
	return out
}

func TestSessionActionsLabels(t *testing.T) {
	mp, _ := panelSwitcher(panelRows())
	m := *mp
	a, _ := m.session("a")
	want := []string{"First in line", "Defer…", "Stay for its next prompt", "Sleep…", "Wrap up (/done)", "Open PR in browser", "Copy PR link"}
	if got := labels(m.sessionActions(a)); !reflect.DeepEqual(got, want) {
		t.Errorf("plain:\n got %v\nwant %v", got, want)
	}
	// Labels flip with state; End appears only once the gate is ready and
	// claude rests, and Wrap up goes once a teardown is under way.
	a.Priority, a.Deferred, a.Closing, a.State = true, true, "ready", "Idle"
	m.stayArmed = map[string]bool{"%2": true}
	m.clipboard = false
	want = []string{"Not first in line", "Undefer…", "Edit blocker…", "Cancel stay", "Sleep…", "Sleep, edit blocker…", "End session", "Open PR in browser"}
	if got := labels(m.sessionActions(a)); !reflect.DeepEqual(got, want) {
		t.Errorf("flipped:\n got %v\nwant %v", got, want)
	}
	a.State = "Thinking"
	for _, l := range labels(m.sessionActions(a)) {
		if l == "End session" {
			t.Error("End offered while claude is busy")
		}
	}
	// No lobby: nothing that needs one. No head: nothing a head decides.
	m.conduct = ""
	a = swSession{Name: "n"}
	if got := labels(m.sessionActions(a)); !reflect.DeepEqual(got, []string{"First in line"}) {
		t.Errorf("no lobby, no head: %v", got)
	}
}

func TestSwitcherPanelKeys(t *testing.T) {
	mp, calls := panelSwitcher(panelRows())
	m := switcherType(*mp, "a")
	if selectedTitle(m) != "a" {
		t.Fatalf("selected %q", selectedTitle(m))
	}
	if !strings.Contains(ansi.Strip(m.View()), "→") {
		t.Error("the highlighted row lacks its → hint")
	}
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyRight})
	if m.panel != "a" || m.query != "" || selectedTitle(m) != "First in line" {
		t.Fatalf("panel %q query %q selected %q", m.panel, m.query, selectedTitle(m))
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "a — actions") {
		t.Errorf("panel header missing:\n%s", v)
	}
	// Typing filters the panel; ← returns with the main query restored.
	m = switcherType(m, "pr")
	if got := actionTitles(m); len(got) == 0 || got[0] != "Open PR in browser" {
		t.Errorf("filtered panel %v", got)
	}
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyLeft})
	if m.panel != "" || m.query != "a" || selectedTitle(m) != "a" {
		t.Errorf("after ←: panel %q query %q selected %q", m.panel, m.query, selectedTitle(m))
	}
	// Esc returns too, and ⌫ on an empty panel query.
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyRight})
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.panel != "" || m.query != "a" {
		t.Errorf("after esc: panel %q query %q", m.panel, m.query)
	}
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyRight})
	m, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if m.panel != "" || isQuit(cmd) || len(*calls) != 0 {
		t.Errorf("⌫ on empty panel: panel %q quit %v calls %v", m.panel, isQuit(cmd), *calls)
	}
	// → on an action row does nothing.
	m = switcherType(*mp, "reopen")
	if m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyRight}); m.panel != "" {
		t.Error("→ on an action opened a panel")
	}
}

func TestSwitcherPanelRuns(t *testing.T) {
	for _, c := range []struct {
		query string
		want  panelCall
	}{
		{"first", panelCall{"priority", "%2", "on"}},
		{"defer", panelCall{"prompt:defer", "c1", "a"}},
		{"sleep", panelCall{"prompt:sleep", "c1", "a"}},
		{"stay", panelCall{"stay", "%2", "a"}},
		{"done", panelCall{"end:wrap", "%2", ""}},
		{"open pr", panelCall{"open", "https://github.com/o/r/pull/7", ""}},
		{"copy", panelCall{"copy", "https://github.com/o/r/pull/7", ""}},
	} {
		mp, calls := panelSwitcher(panelRows())
		m := switcherType(*mp, "a")
		m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyRight})
		m = switcherType(m, c.query)
		_, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
		if !isQuit(cmd) || len(*calls) != 1 || (*calls)[0] != c.want {
			t.Errorf("%q (selected %q): calls %v, want %v", c.query, selectedTitle(m), *calls, c.want)
		}
	}
	// Deferred: edit blocker and sleep-edit reach the lobby's D and S.
	rows := panelRows()
	rows[1].Deferred = true
	for _, c := range []struct{ query, verb string }{{"edit blocker", "defer-edit"}, {"sleep, edit", "sleep-edit"}, {"undefer", "defer"}} {
		mp, calls := panelSwitcher(rows)
		m := switcherType(*mp, "a")
		m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyRight})
		m = switcherType(m, c.query)
		swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
		if len(*calls) != 1 || (*calls)[0] != (panelCall{"prompt:" + c.verb, "c1", "a"}) {
			t.Errorf("%q (selected %q): %v", c.query, selectedTitle(m), *calls)
		}
	}
}

// The session the client is on gets the common actions at the top level.
func TestSwitcherCurrentSessionActions(t *testing.T) {
	rows := panelRows()
	rows[0].Closing, rows[0].State = "ready", "Idle"
	for _, c := range []struct {
		query, label string
		want         panelCall
	}{
		{"defer this", "Defer this session…", panelCall{"prompt:defer", "c1", "c"}},
		{"sleep this", "Sleep this session…", panelCall{"prompt:sleep", "c1", "c"}},
		{"end this", "End this session", panelCall{"end:end", "%1", ""}},
	} {
		mp, calls := panelSwitcher(rows)
		m := switcherType(*mp, c.query)
		if selectedTitle(m) != c.label {
			t.Errorf("%q: selected %q (%v)", c.query, selectedTitle(m), itemTitles(m))
			continue
		}
		swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
		if len(*calls) != 1 || (*calls)[0] != c.want {
			t.Errorf("%q: %v", c.query, *calls)
		}
	}
	// Wrap up while no teardown runs; done finds it.
	mp, calls := panelSwitcher(panelRows())
	m := switcherType(*mp, "done")
	if selectedTitle(m) != "Wrap up this session" {
		t.Fatalf("done: selected %q (%v)", selectedTitle(m), itemTitles(m))
	}
	swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if len(*calls) != 1 || (*calls)[0] != (panelCall{"end:wrap", "%1", ""}) {
		t.Errorf("wrap: %v", *calls)
	}
	// No End this session before the gate is ready.
	for _, a := range (*mp).actions() {
		if a.label == "End this session" {
			t.Error("End offered before the wrap-up finished")
		}
	}
}

func TestSwitcherWakeRows(t *testing.T) {
	mp, calls := panelSwitcher(panelRows())
	m := *mp
	m.sleepers = switcherSleepersFrom([]sleepRecord{
		{sessionRecord: sessionRecord{SessionName: "dozy"}},
		{sessionRecord: sessionRecord{SessionName: "a"}}, // hidden behind the live row
	}, m.all)
	if !reflect.DeepEqual(m.sleepers, []string{"dozy"}) {
		t.Fatalf("sleepers %v", m.sleepers)
	}
	m = switcherType(m, "wake")
	if selectedTitle(m) != "Wake dozy…" {
		t.Fatalf("selected %q (%v)", selectedTitle(m), itemTitles(m))
	}
	swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if len(*calls) != 1 || (*calls)[0] != (panelCall{"prompt:sleep", "c1", "dozy"}) {
		t.Errorf("wake: %v", *calls)
	}
}

// The lobby opens the prompt a request names, with that session selected,
// even when the client arrives from another session.
func TestSwModelOpensRequestedPrompt(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		kind              newRequestKind
		deferred, sleeper bool
		check             func(m swModel) bool
	}{
		{newRequestDefer, false, false, func(m swModel) bool { return m.deferring && !m.deferClearing }},
		{newRequestDefer, true, false, func(m swModel) bool { return m.deferring && m.deferClearing }},
		{newRequestDeferEdit, true, false, func(m swModel) bool { return m.deferring && m.deferEditing }},
		{newRequestSleep, false, false, func(m swModel) bool { return m.deferring && m.deferSleeping }},
		{newRequestSleepEdit, true, false, func(m swModel) bool { return m.deferring && m.deferSleeping }},
		{newRequestSleep, true, true, func(m swModel) bool { return m.deferring && m.deferWaking }},
		{newRequestDefer, true, true, func(m swModel) bool { return !m.deferring }}, // no defer on a sleeper
	} {
		m := swTestModel()
		m.snap.Sessions[0].Deferred, m.snap.Sessions[0].Sleeping = c.deferred, c.sleeper
		m.sel = 2
		m.applyLobbyRequest(lobbyRequest{kind: c.kind, arg: "api"}, now)
		if !c.check(m) {
			t.Errorf("%s deferred=%v sleeper=%v: prompt state wrong (deferring %v)", c.kind.verb(), c.deferred, c.sleeper, m.deferring)
			continue
		}
		if m.deferring && (m.sel != 0 || m.deferName != "api") {
			t.Errorf("%s: sel %d name %q", c.kind.verb(), m.sel, m.deferName)
		}
	}
	// A session no longer listed is dropped.
	m := swTestModel()
	m.applyLobbyRequest(lobbyRequest{kind: newRequestDefer, arg: "gone"}, now)
	if m.deferring {
		t.Error("prompt opened for a session not listed")
	}
	// The request parses with its session.
	v := newRequestValueFor(newRequestDeferEdit, "api", now)
	if _, r, ok := parseNewRequest(v, now); !ok || r != (lobbyRequest{newRequestDeferEdit, "api"}) {
		t.Errorf("parse %q: %+v %v", v, r, ok)
	}
}

// A client arriving at the lobby normally puts the cursor on the session it
// left; with a requested prompt open, the cursor stays on that prompt's
// session.
func TestSwModelArrivalKeepsRequestedPromptRow(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	m.snap.Clients = map[string]string{"/dev/ttys001": "web"}
	m.applyLobbyRequest(lobbyRequest{kind: newRequestDefer, arg: "api"}, now)
	arrived := m.snap
	arrived.Clients = map[string]string{"/dev/ttys001": "switchboard"}
	arrived.ClientLast = map[string]string{"/dev/ttys001": "web"}
	// The cmds are not run: they would reach the suite's tmux server.
	next, _ := m.Update(swSnapshotMsg{at: now, snap: arrived})
	m = next.(swModel)
	if got := m.snap.Sessions[m.sel].Name; got != "api" || !m.deferring {
		t.Errorf("selected %q deferring %v, want api with its prompt", got, m.deferring)
	}
}
