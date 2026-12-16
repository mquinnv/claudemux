package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// reopenModel is a lobby whose closed dir holds recs, with no pane map.
func reopenModel(t *testing.T, recs ...sessionRecord) swModel {
	t.Helper()
	dir := t.TempDir()
	orig := closedDirFn
	closedDirFn = func() string { return dir }
	t.Cleanup(func() { closedDirFn = orig })
	for _, r := range recs {
		if err := writeSessionRecord(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	m := newSwModelFor("%9", ClaudeConfig{})
	m.width, m.height = 100, 30
	return m
}

func recentClosed(name, id string, ago time.Duration) sessionRecord {
	return sessionRecord{SessionName: name, SessionID: id, LaunchDir: "/p/" + name, ClosedAt: time.Now().Add(-ago).Unix()}
}

func TestReopenPickerListsNewestFirst(t *testing.T) {
	m := reopenModel(t, recentClosed("old", "i1", 2*time.Hour), recentClosed("new", "i2", time.Minute))
	m, _ = swPickPress(t, m, swRunes("u"))
	if m.reopen == nil || len(m.reopen.recs) != 2 || m.reopen.recs[0].Rec.SessionName != "new" {
		t.Fatalf("picker = %+v", m.reopen)
	}
	v := m.View()
	if !strings.Contains(v, "1 new") || !strings.Contains(v, "closed sessions") {
		t.Errorf("view:\n%s", v)
	}
}

func TestFilterLiveClosed(t *testing.T) {
	recs := []loadedRecord{{Rec: sessionRecord{SessionName: "a", SessionID: "live"}}, {Rec: sessionRecord{SessionName: "b", SessionID: "gone"}}}
	got := filterLiveClosed(recs, map[string]bool{"live": true})
	if len(got) != 1 || got[0].Rec.SessionName != "b" {
		t.Fatalf("got %+v", got)
	}
}

func TestReopenPickerHidesLiveSession(t *testing.T) {
	// The pane-map read goes through paneMapDir (HOME), so point HOME at a
	// temp dir holding a map for pane %5 whose session is the closed one.
	home := t.TempDir()
	t.Setenv("HOME", home)
	pm := filepath.Join(home, ".claude", "claudemux", "panes")
	if err := os.MkdirAll(pm, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pm, "5.json"), []byte(`{"session_id":"i1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m := reopenModel(t, recentClosed("a", "i1", time.Minute), recentClosed("b", "i2", time.Minute))
	m.snap.Sessions = []swSession{{Name: "x", ClaudePane: "%5"}}
	m, _ = swPickPress(t, m, swRunes("u"))
	if len(m.reopen.recs) != 1 || m.reopen.recs[0].Rec.SessionName != "b" {
		t.Fatalf("recs = %+v", m.reopen.recs)
	}
}

func TestReopenPickerEmpty(t *testing.T) {
	m := reopenModel(t)
	m, _ = swPickPress(t, m, swRunes("u"))
	if m.reopen == nil || !strings.Contains(m.View(), "nothing closed in the last 7 days") {
		t.Fatalf("view:\n%s", m.View())
	}
	m, c := swPickPress(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if c != nil {
		t.Error("enter on empty list returned a cmd")
	}
	m, _ = swPickPress(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.reopen != nil {
		t.Error("esc did not close")
	}
}

func TestReopenPickerBusyIgnored(t *testing.T) {
	m := reopenModel(t, recentClosed("a", "i1", time.Minute))
	m.createBusy = true
	m, _ = swPickPress(t, m, swRunes("u"))
	if m.reopen != nil {
		t.Error("picker opened while busy")
	}
}

func TestReopenPickerEnterLaunches(t *testing.T) {
	r := recentClosed("a", "11111111-2222-3333-4444-555555555555", time.Minute)
	r.LaunchDir = t.TempDir()
	m := reopenModel(t, r)
	orig := swReopenLaunch
	t.Cleanup(func() { swReopenLaunch = orig })
	swReopenLaunch = func(context.Context, []string) (string, error) { return "a2", nil }
	m, _ = swPickPress(t, m, swRunes("u"))
	m, cmd := swPickPress(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.reopen != nil || !m.createBusy || cmd == nil {
		t.Fatalf("reopen=%v busy=%v cmd=%v", m.reopen, m.createBusy, cmd)
	}
	if msg, ok := cmd().(swReopenMsg); !ok || msg.name != "a2" {
		t.Fatalf("msg = %+v err=%v", msg, msg.err)
	}
}

func TestAutoRestartHeldWhileReopenOpen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(p, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	stamp, _ := launchBinStampOf(p)
	if err := os.WriteFile(p, []byte("v2-longer"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	_ = os.Chtimes(p, old, old)
	m := newSwModelFor("%9", ClaudeConfig{})
	m.launchBin, m.launchBinOK = stamp, true
	if !m.shouldAutoRestart(time.Now()) {
		t.Fatal("baseline: replaced binary should restart")
	}
	m.reopen = &swReopenPicker{}
	if m.shouldAutoRestart(time.Now()) {
		t.Error("restart not held while reopen picker open")
	}
}

func TestSwModelReopenStatusWording(t *testing.T) {
	m := swTestModel()
	m.createBusy, m.reopenBusy = true, true
	if view := ansi.Strip(m.View()); !strings.Contains(view, "reopening session") || strings.Contains(view, "creating session") {
		t.Errorf("reopen in flight:\n%s", view)
	}
	next, _ := m.Update(swReopenMsg{name: "api", err: errors.New("boom")})
	got := next.(swModel)
	if got.reopenBusy || got.createBusy {
		t.Error("busy flags must clear")
	}
	view := ansi.Strip(got.View())
	if !strings.Contains(view, "reopen api failed: boom") || strings.Contains(view, "create failed") {
		t.Errorf("reopen failure wording:\n%s", view)
	}
}

func TestReopenPickerDigitLaunches(t *testing.T) {
	r := recentClosed("a", "11111111-2222-3333-4444-555555555555", time.Minute)
	r.LaunchDir = t.TempDir()
	m := reopenModel(t, r)
	orig := swReopenLaunch
	t.Cleanup(func() { swReopenLaunch = orig })
	swReopenLaunch = func(context.Context, []string) (string, error) { return "a2", nil }
	m, _ = swPickPress(t, m, swRunes("u"))
	if m2, cmd := swPickPress(t, m, swRunes("2")); m2.reopen == nil || cmd != nil {
		t.Fatal("2 past the end must leave the picker open")
	}
	m, cmd := swPickPress(t, m, swRunes("1"))
	if m.reopen != nil || !m.reopenBusy || cmd == nil {
		t.Fatalf("reopen=%v busy=%v cmd=%v", m.reopen, m.reopenBusy, cmd)
	}
}

func TestReopenBoxFitsAndCenters(t *testing.T) {
	m := reopenModel(t, recentClosed("api", "i1", time.Minute))
	m.width, m.height = 120, 30
	m, _ = swPickPress(t, m, swRunes("u"))
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	top := -1
	for i, l := range lines {
		if strings.Contains(l, "┌ closed sessions") {
			top = i
			break
		}
	}
	if top < 0 {
		t.Fatalf("no box:\n%s", strings.Join(lines, "\n"))
	}
	l := lines[top]
	x := strings.Index(l, "┌")
	w := ansi.StringWidth(strings.TrimRight(l[x:], " "))
	if w >= 100 || w < swReopenBoxMinW {
		t.Errorf("box width %d, want fitted", w)
	}
	if left := ansi.StringWidth(l[:x]); left < (120-w)/2-1 || left > (120-w)/2+1 {
		t.Errorf("box at column %d, want centered for width %d", left, w)
	}
	if top < 5 || top > 20 {
		t.Errorf("box top at row %d, want mid-screen", top)
	}
}
