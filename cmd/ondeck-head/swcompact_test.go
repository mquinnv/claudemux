package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// swCompactFleetModel is swBigFleetModel with a summary on every session, so
// each takes two rows in the full list and one in the compact one.
func swCompactFleetModel(n int) swModel {
	m := swBigFleetModel(n)
	for i := range m.snap.Sessions {
		m.snap.Sessions[i].Summary = fmt.Sprintf("summary of %02d", i)
	}
	return m
}

// c drops every row's detail line and c again brings them back; the rows
// themselves stay.
func TestSwModelCompactTogglesDetailLines(t *testing.T) {
	m := swTestModel()
	full := ansi.Strip(m.View())
	if !strings.Contains(full, "fixing the build") {
		t.Fatalf("the full list must show api's detail line:\n%s", full)
	}
	next, _ := swPress(m, 'c')
	m = next.(swModel)
	if !m.compact {
		t.Fatal("c must turn compact mode on")
	}
	view := ansi.Strip(m.View())
	if strings.Contains(view, "fixing the build") || strings.Contains(view, "run the tests") {
		t.Errorf("compact mode must not draw detail lines:\n%s", view)
	}
	for _, name := range []string{"api", "web", "scratch"} {
		if !strings.Contains(view, name) {
			t.Errorf("compact mode lost %s's row:\n%s", name, view)
		}
	}
	next, _ = swPress(m, 'c')
	if m = next.(swModel); m.compact || !strings.Contains(ansi.Strip(m.View()), "fixing the build") {
		t.Errorf("c again must restore the full list:\n%s", ansi.Strip(m.View()))
	}
}

// Every kind of detail line goes in compact mode: waiting, closing, deferred,
// asleep, selected or not.
func TestSwModelCompactDropsEveryDetailLine(t *testing.T) {
	m := swTestModel()
	m.compact = true
	m.snap.Sessions = []swSession{
		{Name: "sel", State: "Idle", Context: -1, Summary: "sel-detail"},
		{Name: "wait", State: "Waiting", Context: -1, Prompt: "wait-detail"},
		{Name: "closing", State: "Idle", Context: -1, Closing: "wrapup", Summary: "closing-detail"},
		{Name: "deferred", State: "Idle", Context: -1, Deferred: true, DeferReason: "a long reason that cannot fit inline " + strings.Repeat("x", 120)},
		{Name: "asleep", Sleeping: true, Context: -1, Summary: "asleep-detail"},
	}
	_, want := m.listRows()
	dividers := 0
	for i := range m.snap.Sessions {
		if swDividerAt(m.snap.Sessions, i) != "" {
			dividers++
		}
	}
	if want != len(m.snap.Sessions)+dividers {
		t.Errorf("compact list wants %d rows, want one a session plus %d dividers", want, dividers)
	}
	view := ansi.Strip(m.View())
	if strings.Contains(view, "-detail") || strings.Contains(view, "xxxxxxxx") {
		t.Errorf("compact mode drew a detail line:\n%s", view)
	}
}

// The rows freed by compact mode reach more sessions, and the selection stays
// on the same session and on screen across both toggles.
func TestSwModelCompactKeepsSelectionInView(t *testing.T) {
	var model tea.Model = swCompactFleetModel(30)
	for i := 0; i < 20; i++ {
		model, _ = swPress(model, 'j')
	}
	fullCount := strings.Count(ansi.Strip(model.(swModel).View()), "sess-")
	for _, step := range []string{"compact", "full"} {
		model, _ = swPress(model, 'c')
		m := model.(swModel)
		raw := m.View()
		view := ansi.Strip(raw)
		if m.sel != 20 {
			t.Fatalf("%s: the toggle moved the selection to %d", step, m.sel)
		}
		if !strings.Contains(view, "sess-20") {
			t.Errorf("%s: the selected session went off screen:\n%s", step, view)
		}
		swAssertFits(t, m, raw)
		if step == "compact" {
			if got := strings.Count(view, "sess-"); got <= fullCount {
				t.Errorf("compact must show more sessions (%d full, %d compact)", fullCount, got)
			}
		}
	}
}

// Walking a fleet longer than the pane in compact mode scrolls exactly as the
// full list does, with and without the box.
func TestSwModelCompactScrollsLongFleet(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		m := swCompactFleetModel(40)
		m.compact = true
		m.previewHidden = hidden
		m.followSelection()
		var model tea.Model = m
		for i := 0; i < 39; i++ {
			model, _ = swPress(model, 'j')
			raw := model.(swModel).View()
			if want := fmt.Sprintf("sess-%02d", i+1); !strings.Contains(ansi.Strip(raw), want) {
				t.Fatalf("hidden=%v: after %d presses %s is off screen:\n%s", hidden, i+1, want, ansi.Strip(raw))
			}
			swAssertFits(t, model.(swModel), raw)
		}
	}
}

// The smallest and narrowest panes still fit, in both modes.
func TestSwModelCompactFitsSmallPanes(t *testing.T) {
	for _, compact := range []bool{false, true} {
		for _, size := range [][2]int{{swDeferNarrowestW(), 17}, {swDeferNarrowestW(), 10}, {40, 17}, {100, 8}} {
			m := swCompactFleetModel(12)
			m.compact = compact
			m.width, m.height = size[0], size[1]
			m.previewPinned = false
			m.followSelection()
			raw := m.View()
			swAssertFits(t, m, raw)
			for _, l := range strings.Split(raw, "\n") {
				if w := ansi.StringWidth(l); w > m.width {
					t.Errorf("compact=%v %dx%d: line is %d cells: %q", compact, size[0], size[1], w, ansi.Strip(l))
				}
			}
			if !strings.Contains(ansi.Strip(raw), "sess-00") {
				t.Errorf("compact=%v %dx%d: the selected row is missing:\n%s", compact, size[0], size[1], ansi.Strip(raw))
			}
		}
	}
}

// A handoff tree keeps its bars on the rows themselves in compact mode.
func TestSwModelCompactKeepsTreeBars(t *testing.T) {
	m := swTestModel()
	m.compact = true
	m.snap.Sessions = swArrangeFamilies([]swSession{
		{Name: "parent", Created: 10, Context: -1, Summary: "p-detail"},
		{Name: "kid-a", Created: 11, Parent: "parent", ParentCreated: 10, Context: -1, Summary: "a-detail"},
		{Name: "kid-b", Created: 12, Parent: "parent", ParentCreated: 10, Context: -1, Summary: "b-detail"},
	})
	view := ansi.Strip(m.View())
	for _, want := range []string{"├ ", "└ "} {
		if !strings.Contains(view, want) {
			t.Errorf("compact tree lost %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "-detail") {
		t.Errorf("compact tree drew a detail line:\n%s", view)
	}
}

// c typed into the find prompt is a letter of the query.
func TestSwModelCompactKeyGoesToInputs(t *testing.T) {
	m := swTestModel()
	m.startFind()
	next, _ := swPress(m, 'c')
	if m = next.(swModel); m.compact || m.findInput != "c" {
		t.Errorf("c in find must type c (compact=%v, input=%q)", m.compact, m.findInput)
	}
}

// The footer names the mode c switches to, and ? lists the key.
func TestSwModelCompactFooterAndHelp(t *testing.T) {
	m := swTestModel()
	m.width = 300
	if view := ansi.Strip(m.View()); !strings.Contains(view, "/ find · c compact · R restart") {
		t.Errorf("full list footer must offer c compact after / find:\n%s", view)
	}
	m.compact = true
	if view := ansi.Strip(m.View()); !strings.Contains(view, "/ find · c full · R restart") {
		t.Errorf("compact footer must offer c full:\n%s", view)
	}
	found := false
	for _, s := range switchboardShortcuts {
		if strings.HasPrefix(s, "c ") {
			found = true
		}
	}
	if !found {
		t.Error("the ? keys list must name c")
	}
}

// The mode survives a restart: c writes a private file, the next lobby reads
// it, and anything but a readable "compact" is the full list.
func TestSwCompactSettingPersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", lobbyCompactName)
	if readLobbyCompact(path) {
		t.Fatal("a missing file must read as the full list")
	}
	m := swTestModel()
	m.compactPath = path
	next, cmd := swPress(m, 'c')
	if cmd == nil {
		t.Fatal("c must return a command that saves the setting")
	}
	cmd()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("c did not save the setting: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("setting file mode = %v, want 0600", st.Mode().Perm())
	}
	if dst, _ := os.Stat(filepath.Dir(path)); dst == nil || dst.Mode().Perm() != 0o700 {
		t.Errorf("state dir must be created 0700")
	}
	if !readLobbyCompact(path) {
		t.Error("the saved compact setting must read back as compact")
	}
	_, cmd = swPress(next, 'c')
	cmd()
	if readLobbyCompact(path) {
		t.Error("c again must save the full list")
	}
	if err := os.WriteFile(path, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if readLobbyCompact(path) {
		t.Error("an unrecognised file must read as the full list")
	}
	if err := os.WriteFile(path, []byte("compact\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if readLobbyCompact(path) {
		t.Error("an unreadable file must read as the full list")
	}
}
