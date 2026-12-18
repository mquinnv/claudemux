package main

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

func TestWeekPacePct(t *testing.T) {
	loc := time.FixedZone("test", -5*3600)
	at := func(day, hour int) time.Time { return time.Date(2026, 11, day, hour, 0, 0, 0, loc) }
	// Nov 23 2026 is a Monday. A week resetting Monday Nov 30 at noon runs
	// from Monday Nov 23 noon: weighted days Mon ½, Tue–Fri 4, Sat ½, Sun ½,
	// Mon ½ = 6.
	reset := at(30, 12)
	cases := []struct {
		name string
		now  time.Time
		want float64
	}{
		{"first afternoon: today is half a day", at(23, 15), 100 * 0.5 / 6},
		{"friday morning counts all friday", at(27, 9), 100 * 4.5 / 6},
		{"saturday is half weight", at(28, 10), 100 * 5.0 / 6},
		{"sunday", at(29, 23), 100 * 5.5 / 6},
		{"last morning reaches the end", at(30, 8), 100},
	}
	for _, c := range cases {
		got, ok := weekPacePct(reset, c.now)
		if !ok || math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: weekPacePct = %v ok %v, want %v", c.name, got, ok, c.want)
		}
	}
	for _, now := range []time.Time{at(23, 11), at(30, 12), at(30, 13)} {
		if _, ok := weekPacePct(reset, now); ok {
			t.Errorf("now %v outside the week must have no marker", now)
		}
	}
	if _, ok := weekPacePct(time.Time{}, at(25, 12)); ok {
		t.Error("an unknown reset must have no marker")
	}
}

func TestRenderBarMarked(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(orig)
	cases := []struct {
		pct, mark float64
		want      string
	}{
		{30, 75, "███░░░░│░░"},
		{90, 50, "█████│███░"},
		{0, 0, "│░░░░░░░░░"},
		{100, 100, "█████████│"},
	}
	for _, c := range cases {
		got := renderBarMarked(10, c.pct, "#04B575", c.mark)
		if s := ansi.Strip(got); s != c.want {
			t.Errorf("pct %v mark %v: %q, want %q", c.pct, c.mark, s, c.want)
		}
		if w := lipgloss.Width(got); w != 10 {
			t.Errorf("pct %v mark %v: width %d, want 10", c.pct, c.mark, w)
		}
	}
	// Inside the fill the tick sits on the fill colour, so the bar reads whole.
	in := renderBarMarked(10, 90, "#04B575", 50)
	if !strings.Contains(in, lipgloss.NewStyle().Foreground(paceMarkFG).Background(lipgloss.Color("#04B575")).Render(paceMarkGlyph)) {
		t.Errorf("tick inside the fill has no fill background: %q", in)
	}
	if got := renderBarMarked(2, 50, "#04B575", 50); got != renderBar(2, 50, "#04B575") {
		t.Error("a bar under 3 cells must be drawn without the tick")
	}
}
