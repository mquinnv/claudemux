package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func prioWaiting(name string, since int64) swSession {
	s := waiting(name, since)
	s.Priority = true
	return s
}

// A prioritized waiter goes ahead of every other waiter, older ones and
// closing ones included.
func TestWaitingQueuePriorityFirst(t *testing.T) {
	now := time.Unix(1_754_700_000, 0)
	s := snapAt("switchboard",
		waiting("old", 50),
		closingWaiting("closing", "ready", "Idle", 60),
		prioWaiting("young-prio", 300),
		prioWaiting("old-prio", 200),
	)
	q := s.waitingQueue(nil, now)
	var got []string
	for _, x := range q {
		got = append(got, x.Name)
	}
	want := []string{"old-prio", "young-prio", "closing", "old"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("queue = %v, want %v", got, want)
	}
}

// Priority only orders: a busy, deferred or snoozed session is still out.
func TestWaitingQueuePriorityDoesNotBypassFilters(t *testing.T) {
	now := time.Unix(1_754_700_000, 0)
	b := busy("busy")
	b.Priority = true
	d := prioWaiting("deferred", 10)
	d.Deferred = true
	sn := prioWaiting("snoozed", 20)
	s := snapAt("switchboard", b, d, sn, waiting("plain", 100))
	q := s.waitingQueue(map[string]swSnooze{"snoozed": {since: time.Unix(20, 0), at: now}}, now)
	if len(q) != 1 || q[0].Name != "plain" {
		t.Errorf("queue = %v, want only plain", q)
	}
}

func TestBuildSwSnapshotParsesPriority(t *testing.T) {
	base := []string{"s", "Idle", "100", "10", "sum", "prm", "m", "", "", "", "", "", "d", "", "777", "", "", "", "work", "/p/x"}
	with := strings.Join(append(append([]string{}, base...), "1"), "\t")
	old := append([]string{}, base...)
	old[0] = "t"
	paneOut := "s\t%1\tclaudemux-head\ttopic\nt\t%2\tclaudemux-head\ttopic"
	snap := buildSwSnapshot(with+"\n"+strings.Join(old, "\t"), paneOut, "", "")
	if len(snap.Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(snap.Sessions))
	}
	for _, s := range snap.Sessions {
		want := s.Name == "s"
		if s.Priority != want {
			t.Errorf("%s: priority %v, want %v", s.Name, s.Priority, want)
		}
		if s.Project != "x" {
			t.Errorf("%s: project %q, want x", s.Name, s.Project)
		}
	}
}

func TestPriorityArgs(t *testing.T) {
	on := priorityArgs("%3", true)
	if want := []string{"set-option", "-t", "%3", priorityOption, "1"}; !reflect.DeepEqual(on, want) {
		t.Errorf("on = %v, want %v", on, want)
	}
	off := priorityArgs("%3", false)
	if want := []string{"set-option", "-t", "%3", "-u", priorityOption}; !reflect.DeepEqual(off, want) {
		t.Errorf("off = %v, want %v", off, want)
	}
}

// `p` flips the selected row's mark at once (no waiting out the poll) and
// `v` now owns the preview toggle.
func TestLobbyPTogglesPriorityAndVTogglesPreview(t *testing.T) {
	m := swModel{snap: swSnapshot{Sessions: []swSession{{Name: "a", HeadPane: "%1"}, {Name: "b", HeadPane: "%2"}}}, sel: 1}
	key := func(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }

	next, cmd := m.Update(key('p'))
	m = next.(swModel)
	if !m.snap.Sessions[1].Priority || m.snap.Sessions[0].Priority {
		t.Fatalf("after p: priorities = %v/%v, want false/true", m.snap.Sessions[0].Priority, m.snap.Sessions[1].Priority)
	}
	if cmd == nil {
		t.Error("p must return the tmux write")
	}
	if m.previewHidden {
		t.Error("p must no longer touch the preview")
	}
	next, _ = m.Update(key('p'))
	m = next.(swModel)
	if m.snap.Sessions[1].Priority {
		t.Error("second p must clear the mark")
	}

	wasOff := m.previewOff()
	next, _ = m.Update(key('v'))
	m = next.(swModel)
	if m.previewOff() == wasOff {
		t.Error("v must toggle the preview")
	}
}
