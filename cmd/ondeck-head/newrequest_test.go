package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

func TestParseNewRequest(t *testing.T) {
	now := time.Unix(1_754_700_000, 0)
	cases := []struct {
		name     string
		value    string
		wantOK   bool
		wantKind newRequestKind
	}{
		{"projects", newRequestValue(newRequestProjects, now), true, newRequestProjects},
		{"accounts", newRequestValue(newRequestAccounts, now), true, newRequestAccounts},
		{"reopen", newRequestValue(newRequestReopen, now), true, newRequestReopen},
		{"empty", "", false, 0},
		{"unknown verb", "open 1754700000000000000", false, 0},
		{"bad time", "new soon", false, 0},
		{"stale", newRequestValue(newRequestProjects, now.Add(-conductStaleAfter)), false, 0},
		{"next", newRequestValueFor(newRequestNext, "/dev/ttys003", now), true, newRequestNext},
		{"next without client", newRequestValue(newRequestNext, now), false, 0},
		{"arg where none belongs", "new x 1754700000000000000", false, 0},
	}
	for _, c := range cases {
		tok, req, ok := parseNewRequest(c.value, now)
		kind := req.kind
		if ok != c.wantOK || (ok && kind != c.wantKind) {
			t.Errorf("%s: parseNewRequest(%q) = ok %v kind %v, want %v %v", c.name, c.value, ok, kind, c.wantOK, c.wantKind)
		}
		if ok && tok != c.value {
			t.Errorf("%s: token %q, want the raw value", c.name, tok)
		}
	}
	if v := newRequestValue(newRequestReopen, now); !strings.HasPrefix(v, "reopen ") {
		t.Errorf("reopen request %q, want the reopen verb", v)
	}
	if newRequestValue(newRequestProjects, now) == newRequestValue(newRequestProjects, now.Add(time.Nanosecond)) {
		t.Error("two presses must make two tokens")
	}
}

func TestParseLobbyPollNewRequest(t *testing.T) {
	p := parseLobbyPoll("R\t\nH\t\nN\tnew 5\nN\tnew 5\nZ\n")
	if p.newReq != "new 5" {
		t.Errorf("newReq = %q, want %q", p.newReq, "new 5")
	}
	args := strings.Join(lobbyPollArgs("", "beat"), " ")
	if !strings.Contains(args, lobbyTagNew+"#{"+newRequestOption+"}") {
		t.Errorf("poll does not read the new-session request: %s", args)
	}
}

// The popup's `n` lands as a request on the poll and opens the lobby's own
// picker, once per press, even on a poll whose listing failed.
func TestSwModelAppliesNewRequest(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	req := newRequestValue(newRequestProjects, now)
	next, _ := m.Update(swSnapshotMsg{at: now, newReq: req, err: errors.New("tmux is wedged")})
	m = next.(swModel)
	if !m.creating {
		t.Fatal("a fresh request must open the new-session picker")
	}
	// Re-read of the same press after the user closed the picker: no reopen.
	m.closeNewPicker()
	next, _ = m.Update(swSnapshotMsg{at: now, newReq: req})
	m = next.(swModel)
	if m.creating {
		t.Error("an already-applied request must not reopen the picker")
	}
	// A launch in flight wins over a new press.
	m.createBusy = true
	next, _ = m.Update(swSnapshotMsg{at: now, newReq: newRequestValue(newRequestProjects, now.Add(time.Millisecond))})
	if next.(swModel).creating {
		t.Error("a request during a launch must be dropped")
	}
}

func TestSwModelNewRequestClosesFind(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	m.finding, m.helpVisible = true, true
	next, _ := m.Update(swSnapshotMsg{at: now, newReq: newRequestValue(newRequestProjects, now)})
	m = next.(swModel)
	if !m.creating || m.finding || m.helpVisible {
		t.Errorf("creating %v finding %v help %v, want the picker alone", m.creating, m.finding, m.helpVisible)
	}
}

func TestSwModelIgnoresStaleNewRequest(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	next, _ := m.Update(swSnapshotMsg{at: now, newReq: newRequestValue(newRequestProjects, now.Add(-time.Minute))})
	if next.(swModel).creating {
		t.Error("a stale request must not open the picker")
	}
}

// `n` is query text now; the New session actions it finds ask the lobby.
func TestSwitcherNewActionAsksLobby(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	var gotClient string
	var gotAF []bool
	m.newFn = func(client string, accountsFirst bool) error {
		gotClient = client
		gotAF = append(gotAF, accountsFirst)
		return nil
	}
	m = switcherType(m, "n")
	if m.query != "n" {
		t.Fatalf("n must type, query %q", m.query)
	}
	_, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !isQuit(cmd) {
		t.Error("New session must close the popup")
	}
	m, _ = swKey(m, tea.KeyMsg{Type: tea.KeyDown}) // New session — choose account
	_, _ = swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if gotClient != "c1" || len(gotAF) != 2 || gotAF[0] || !gotAF[1] {
		t.Errorf("newFn calls: client %q accountsFirst %v", gotClient, gotAF)
	}

	// A failure keeps the popup open and says why.
	m = newTestSwitcher(swRows("c", "a"), "c", nil)
	m.newFn = func(string, bool) error { return errors.New("no lobby") }
	m = switcherType(m, "n")
	m, cmd = swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if isQuit(cmd) || !strings.Contains(m.View(), "no lobby") {
		t.Errorf("failed New session: quit %v, view %q", isQuit(cmd), ansi.Strip(m.View()))
	}
}

func TestSwitcherDeferColored(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(orig)
	rows := swRows("c", "a")
	rows[1].Deferred = true
	plain := switcherStateCell(rows[1], swTestNow, false)
	colored := switcherStateCell(rows[1], swTestNow, true)
	if !strings.Contains(plain, " DEFER") || ansi.Strip(colored) != plain {
		t.Errorf("plain %q, colored %q", plain, colored)
	}
	if colored == plain || !strings.Contains(colored, swDeferStyle.Render("DEFER")) {
		t.Errorf("DEFER not in the defer colour: %q", colored)
	}
	// The current row stays plain: it is dimmed whole.
	m := newTestSwitcher(rows, "a", nil)
	for _, line := range strings.Split(m.View(), "\n") {
		if strings.Contains(line, "(here)") && strings.Contains(line, swDeferStyle.Render("DEFER")) {
			t.Errorf("current row coloured: %q", line)
		}
	}
}

// The palette's "Reopen a closed session" lands as a request and opens the
// lobby's own `u` picker, once per press.
func TestSwModelAppliesReopenRequest(t *testing.T) {
	now := time.Now()
	m := reopenModel(t, recentClosed("old", "i1", time.Hour))
	m.finding, m.helpVisible = true, true
	req := newRequestValue(newRequestReopen, now)
	next, _ := m.Update(swSnapshotMsg{at: now, newReq: req})
	m = next.(swModel)
	if m.reopen == nil || len(m.reopen.recs) != 1 {
		t.Fatalf("a fresh reopen request must open the reopen picker, got %+v", m.reopen)
	}
	if m.finding || m.helpVisible || m.creating {
		t.Errorf("finding %v help %v creating %v, want the reopen picker alone", m.finding, m.helpVisible, m.creating)
	}
	// The same press re-read after the user closed it: no reopen.
	m.reopen = nil
	next, _ = m.Update(swSnapshotMsg{at: now, newReq: req})
	if next.(swModel).reopen != nil {
		t.Error("an already-applied request must not reopen the picker")
	}
}

// The same guards as `u`: a launch in flight, or a picker already open, wins.
func TestSwModelReopenRequestGuards(t *testing.T) {
	now := time.Now()
	m := reopenModel(t, recentClosed("old", "i1", time.Hour))
	m.createBusy = true
	next, _ := m.Update(swSnapshotMsg{at: now, newReq: newRequestValue(newRequestReopen, now)})
	if next.(swModel).reopen != nil {
		t.Error("a reopen request during a launch must be dropped")
	}
	m = reopenModel(t, recentClosed("old", "i1", time.Hour))
	m.openNewPicker(false, now)
	next, _ = m.Update(swSnapshotMsg{at: now, newReq: newRequestValue(newRequestReopen, now)})
	if m2 := next.(swModel); m2.reopen != nil || !m2.creating {
		t.Error("a reopen request must not replace an open new-session picker")
	}
}
