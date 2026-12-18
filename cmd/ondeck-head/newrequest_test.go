package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

func TestParseNewRequest(t *testing.T) {
	now := time.Unix(1_754_700_000, 0)
	cases := []struct {
		name           string
		value          string
		wantOK, wantAF bool
	}{
		{"projects", newRequestValue(false, now), true, false},
		{"accounts", newRequestValue(true, now), true, true},
		{"empty", "", false, false},
		{"unknown verb", "open 1754700000000000000", false, false},
		{"bad time", "new soon", false, false},
		{"stale", newRequestValue(false, now.Add(-conductStaleAfter)), false, false},
	}
	for _, c := range cases {
		tok, af, ok := parseNewRequest(c.value, now)
		if ok != c.wantOK || af != c.wantAF {
			t.Errorf("%s: parseNewRequest(%q) = ok %v accounts %v, want %v %v", c.name, c.value, ok, af, c.wantOK, c.wantAF)
		}
		if ok && tok != c.value {
			t.Errorf("%s: token %q, want the raw value", c.name, tok)
		}
	}
	if newRequestValue(false, now) == newRequestValue(false, now.Add(time.Nanosecond)) {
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
	req := newRequestValue(false, now)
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
	next, _ = m.Update(swSnapshotMsg{at: now, newReq: newRequestValue(false, now.Add(time.Millisecond))})
	if next.(swModel).creating {
		t.Error("a request during a launch must be dropped")
	}
}

func TestSwModelNewRequestClosesFind(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	m.finding, m.helpVisible = true, true
	next, _ := m.Update(swSnapshotMsg{at: now, newReq: newRequestValue(false, now)})
	m = next.(swModel)
	if !m.creating || m.finding || m.helpVisible {
		t.Errorf("creating %v finding %v help %v, want the picker alone", m.creating, m.finding, m.helpVisible)
	}
}

func TestSwModelIgnoresStaleNewRequest(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	next, _ := m.Update(swSnapshotMsg{at: now, newReq: newRequestValue(false, now.Add(-time.Minute))})
	if next.(swModel).creating {
		t.Error("a stale request must not open the picker")
	}
}

func TestSwitcherNKeyAsksLobby(t *testing.T) {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	var gotClient string
	var gotAF []bool
	m.newFn = func(client string, accountsFirst bool) error {
		gotClient = client
		gotAF = append(gotAF, accountsFirst)
		return nil
	}
	_, cmd := swRune(m, "n")
	if !isQuit(cmd) {
		t.Error("n must close the popup")
	}
	_, _ = swRune(m, "N")
	if gotClient != "c1" || len(gotAF) != 2 || gotAF[0] || !gotAF[1] {
		t.Errorf("newFn calls: client %q accountsFirst %v", gotClient, gotAF)
	}

	// A failure keeps the popup open and says why.
	m.newFn = func(string, bool) error { return errors.New("no lobby") }
	m, cmd = swRune(m, "n")
	if isQuit(cmd) || !strings.Contains(m.View(), "no lobby") {
		t.Errorf("failed n: quit %v, view %q", isQuit(cmd), ansi.Strip(m.View()))
	}

	// While filtering, n is a letter of the filter.
	m = newTestSwitcher(swRows("c", "a"), "c", nil)
	m.newFn = func(string, bool) error { t.Error("n while filtering must type, not launch"); return nil }
	m, _ = swRune(m, "/")
	m, _ = swRune(m, "n")
	if m.filter != "n" {
		t.Errorf("filter = %q, want n", m.filter)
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
