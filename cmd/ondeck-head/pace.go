package main

import (
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// The weekly bars' pace marker: a tick at the share of the week's limit that
// an even daily split allows by the end of today. Usage left of the tick is
// within today's allowance; past it, today is borrowing from later days.
//
// Days run midnight to midnight local time, clipped to the window (the week
// rarely resets at midnight, so its first and last days are partial and get a
// matching part of a day's share). Weekend days count for weekendPaceWeight
// of a weekday, so a week that is quiet on Saturday and Sunday does not read
// as two days behind by Monday.

// weekendPaceWeight is a Saturday's or Sunday's share relative to a weekday's.
const weekendPaceWeight = 0.5

// paceDayWeight is the budget weight of a local day starting at t.
func paceDayWeight(t time.Time) float64 {
	switch t.Weekday() {
	case time.Saturday, time.Sunday:
		return weekendPaceWeight
	}
	return 1
}

// nextLocalMidnight is the first local midnight strictly after t. AddDate
// rather than adding 24h, so a DST change lands on the real midnight.
func nextLocalMidnight(t time.Time) time.Time {
	y, mo, d := t.Date()
	return time.Date(y, mo, d, 0, 0, 0, 0, t.Location()).AddDate(0, 0, 1)
}

// weekPacePct is where the pace marker sits for a week window resetting at
// resetsAt: the percent of the limit allotted to the days up to and including
// today. ok=false when there is no meaningful window: an unknown reset, or
// now outside the week before it.
func weekPacePct(resetsAt, now time.Time) (pct float64, ok bool) {
	if resetsAt.IsZero() {
		return 0, false
	}
	end := resetsAt.In(now.Location())
	start := end.Add(-weekWindow)
	if !now.After(start) || !now.Before(end) {
		return 0, false
	}
	todayEnd := nextLocalMidnight(now)
	var total, allowed float64
	for t := start; t.Before(end); {
		next := nextLocalMidnight(t)
		if next.After(end) {
			next = end
		}
		w := next.Sub(t).Hours() * paceDayWeight(t)
		total += w
		if !next.After(todayEnd) {
			allowed += w
		}
		t = next
	}
	if total <= 0 {
		return 0, false
	}
	return 100 * allowed / total, true
}

// paceMarkFG colours the tick: a contrasting line, over the fill colour when
// the tick lands inside the filled part so it reads as one bar.
var paceMarkFG = lipgloss.AdaptiveColor{Dark: "#E5E5E5", Light: "#1F1F1F"}

// paceMarkGlyph is the tick.
const paceMarkGlyph = "│"

// renderBarMarked is renderBar with a pace tick at markPct (0-100). The tick
// replaces the cell holding that point; the cells on either side are drawn by
// renderBar itself, so the glyphs and colours match an unmarked bar exactly.
// Too narrow a bar (under 3 cells) is drawn without the tick.
func renderBarMarked(width int, pct float64, color string, markPct float64) string {
	if width < 3 {
		return renderBar(width, pct, color)
	}
	pct = math.Max(0, math.Min(100, pct))
	markPct = math.Max(0, math.Min(100, markPct))
	filled := int(math.Round(float64(width) * pct / 100))
	k := min(width-1, int(float64(width)*markPct/100))
	var b strings.Builder
	if k > 0 {
		b.WriteString(renderBar(k, 100*float64(min(filled, k))/float64(k), color))
	}
	st := lipgloss.NewStyle().Foreground(paceMarkFG)
	if k < filled {
		st = st.Background(lipgloss.Color(color))
	}
	b.WriteString(st.Render(paceMarkGlyph))
	if right := width - k - 1; right > 0 {
		b.WriteString(renderBar(right, 100*float64(max(0, filled-k-1))/float64(right), color))
	}
	return b.String()
}

// renderWeekBar is a weekly window's bar: with the pace tick when the window
// has one.
func renderWeekBar(width int, pct float64, color string, resetsAt, now time.Time) string {
	if mark, ok := weekPacePct(resetsAt, now); ok {
		return renderBarMarked(width, pct, color, mark)
	}
	return renderBar(width, pct, color)
}

// webPacePct is weekPacePct for the web pages' JSON: nil for no tick, the
// percent rounded to a tenth otherwise.
func webPacePct(resetsAt, now time.Time) *float64 {
	mark, ok := weekPacePct(resetsAt, now)
	if !ok {
		return nil
	}
	v := math.Round(mark*10) / 10
	return &v
}
