package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// The popup is sized to its rows: two short sessions in a big terminal get a
// small box, not 80% of the screen.
func TestSwitcherPopupSizeFitsContent(t *testing.T) {
	m := newTestSwitcher(swRows("alpha", "beta"), "alpha", nil)
	w, h := switcherPopupSize(m, 200, 50)
	if want := switcherContentWidth(m) + 4; w != want {
		t.Errorf("width = %d, want content %d + 2 border + 2 slack", w, want-4)
	}
	if w >= 120 {
		t.Errorf("width = %d: two short rows should not fill a 200-column client", w)
	}
	// The tallest list typing can make: the other session and every action
	// under their two group labels, which beats the 2 session rows. Then
	// the header, a line of slack for the query and the border.
	if want := 1 + (1 + len(m.actions()) + 2) + 1 + 2; h != want {
		t.Errorf("height = %d, want %d", h, want)
	}
}

// The widest row decides the width: a long topic widens the box.
func TestSwitcherContentWidthFollowsWidestRow(t *testing.T) {
	short := newTestSwitcher(swRows("a", "b"), "a", nil)
	rows := swRows("a", "b")
	rows[1].Topic = strings.Repeat("x", 90)
	long := newTestSwitcher(rows, "a", nil)
	sw, lw := switcherContentWidth(short), switcherContentWidth(long)
	if sw != lipgloss.Width(short.header()) {
		t.Errorf("short rows: content width %d, want the header's %d", sw, lipgloss.Width(short.header()))
	}
	if lw <= 90 {
		t.Errorf("content width %d does not hold a 90-column topic", lw)
	}
}

// A fleet bigger than the client is capped to the client, leaving a margin;
// the view scrolls inside it.
func TestSwitcherPopupSizeCapsToClient(t *testing.T) {
	names := make([]string, 100)
	for i := range names {
		names[i] = fmt.Sprintf("session-%03d", i)
	}
	rows := swRows(names...)
	rows[3].Topic = strings.Repeat("y", 300)
	m := newTestSwitcher(rows, "session-000", nil)
	w, h := switcherPopupSize(m, 120, 30)
	if w != 116 {
		t.Errorf("width = %d, want 116 (client 120 minus margin)", w)
	}
	if h != 28 {
		t.Errorf("height = %d, want 28 (client 30 minus margin)", h)
	}
}

// The box is wide enough for the action rows, which only show once the user
// types: a long back target makes "Back to …" the widest row.
func TestSwitcherPopupSizeHoldsActions(t *testing.T) {
	long := strings.Repeat("z", 70)
	m := newTestSwitcher(swRows("a", long), "a", nil)
	w, _ := switcherPopupSize(m, 300, 60)
	if want := lipgloss.Width("Back to "+long) + 4; w < want {
		t.Errorf("width %d does not hold the back action (%d)", w, want)
	}
	// A long fleet is sized to its list alone: typing narrows it, and the
	// view scrolls, so the actions need no extra rows under it.
	names := make([]string, 20)
	for i := range names {
		names[i] = fmt.Sprintf("s%02d", i)
	}
	m = newTestSwitcher(swRows(names...), "s00", nil)
	if _, h := switcherPopupSize(m, 300, 60); h != 1+20+1+2 {
		t.Errorf("height %d, want %d for 20 sessions", h, 1+20+1+2)
	}
	// A short fleet still opens tall enough for every action under its
	// label, below a Sessions label and one match.
	m = newTestSwitcher(swRows("a", "b"), "a", nil)
	if _, h := switcherPopupSize(m, 300, 60); h != 1+(len(m.actions())+3)+1+2 {
		t.Errorf("height %d, want %d for 2 sessions", h, 1+(len(m.actions())+3)+1+2)
	}
}

// Before the first snapshot (or with no client size) the size is still sane.
func TestSwitcherPopupSizeFloors(t *testing.T) {
	m := newTestSwitcher(nil, "", nil)
	w, h := switcherPopupSize(m, 0, 0)
	if w < 40 || h < 5 {
		t.Errorf("size %dx%d, want at least 40x5", w, h)
	}
}

// The popup uses the terminal's own colors rather than tmux's theme grey, and
// hands the theme and client to the switcher inside it.
func TestSwitcherPopupArgs(t *testing.T) {
	args := switcherPopupArgs("/opt/claude mux/ondeck-head", "/dev/ttys003", "light", []string{"ctrl+a", "ctrl+b"}, 64, 12)
	for _, pair := range [][2]string{
		{"-c", "/dev/ttys003"},
		{"-s", "bg=terminal,fg=terminal"},
		{"-S", "bg=terminal"},
		{"-w", "64"},
		{"-h", "12"},
	} {
		i := slices.Index(args, pair[0])
		if i < 0 || i+1 >= len(args) || args[i+1] != pair[1] {
			t.Errorf("args %q: want %s %s", args, pair[0], pair[1])
		}
	}
	if args[0] != "display-popup" {
		t.Errorf("args[0] = %q, want display-popup", args[0])
	}
	cmd := args[len(args)-1]
	want := "'/opt/claude mux/ondeck-head' switcher --client '/dev/ttys003' --theme 'light' --prefix 'ctrl+a ctrl+b'"
	if cmd != want {
		t.Errorf("popup command = %q, want %q", cmd, want)
	}
	if args[len(args)-2] != "-E" {
		t.Errorf("command must follow -E, got %q", args)
	}
}

// tmux's client_theme decides lipgloss's background guess: inside a popup the
// terminal's own answer is unreliable, so an AdaptiveColor would pick the
// dark variant on a light terminal.
func TestSwitcherApplyTheme(t *testing.T) {
	was := lipgloss.HasDarkBackground()
	defer lipgloss.SetHasDarkBackground(was)

	switcherApplyTheme("light")
	if lipgloss.HasDarkBackground() {
		t.Error("theme light left a dark background")
	}
	switcherApplyTheme("dark")
	if !lipgloss.HasDarkBackground() {
		t.Error("theme dark left a light background")
	}
	lipgloss.SetHasDarkBackground(false)
	switcherApplyTheme("")
	if lipgloss.HasDarkBackground() {
		t.Error("an unknown theme must leave lipgloss's own guess alone")
	}
}

func TestParseClientSize(t *testing.T) {
	if w, h := parseClientSize("212\t53\n"); w != 212 || h != 53 {
		t.Errorf("got %dx%d, want 212x53", w, h)
	}
	if w, h := parseClientSize("garbage"); w != 0 || h != 0 {
		t.Errorf("garbage gave %dx%d, want 0x0", w, h)
	}
}
