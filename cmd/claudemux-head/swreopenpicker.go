package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// The lobby's "undo close session" picker (`u`): the recently closed
// sessions of every project, newest first; enter reopens one through the
// launcher (swReopenCmd). m.reopen != nil means the picker is open and holds
// the conductor, the poll-driven restart and the preview off, like m.creating.

// swReopenPicker is the picker's state; nil on the model means closed.
type swReopenPicker struct {
	recs   []loadedRecord
	cursor int
}

// filterLiveClosed drops closed records whose conversation is live in a pane
// right now (liveIDs): reopening one would run the same conversation twice.
func filterLiveClosed(recs []loadedRecord, liveIDs map[string]bool) []loadedRecord {
	var out []loadedRecord
	for _, r := range recs {
		if r.Rec.SessionID != "" && liveIDs[r.Rec.SessionID] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// openReopenPicker reads the closed records and opens the picker on them.
func (m *swModel) openReopenPicker(now time.Time) {
	var panes []string
	for _, s := range m.snap.Sessions {
		if s.ClaudePane != "" {
			panes = append(panes, s.ClaudePane)
		}
	}
	recs := filterLiveClosed(readClosedRecords(closedDirFn(), now), liveSessionIDs(paneMapDir(), panes, 0))
	m.reopen = &swReopenPicker{recs: recs}
}

// reopenKey handles keys while the picker is open.
func (m swModel) reopenKey(msg tea.KeyMsg) (swModel, tea.Cmd) {
	p := m.reopen
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc", "u", "q":
		m.reopen = nil
	case "j", "down":
		if p.cursor < len(p.recs)-1 {
			p.cursor++
		}
	case "k", "up":
		if p.cursor > 0 {
			p.cursor--
		}
	case "enter":
		return m.reopenAt(p.cursor)
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		// The switcher's digit shortcut: the n-th row, without moving there.
		return m.reopenAt(int(msg.String()[0] - '1'))
	}
	return m, nil
}

// reopenAt closes the picker and reopens its i-th record; out of range is a
// no-op that leaves the picker open.
func (m swModel) reopenAt(i int) (swModel, tea.Cmd) {
	p := m.reopen
	if i < 0 || i >= len(p.recs) {
		return m, nil
	}
	rec := p.recs[i]
	live := map[string]bool{}
	for _, s := range m.snap.Sessions {
		live[s.Name] = true
	}
	m.reopen = nil
	m.createBusy = true
	m.reopenBusy = true
	m.createErr = ""
	m.createErrReopen = false
	return m, swReopenCmd(rec, m.claude, live)
}

// swReopenHeader is the picker box's first line, worded like the switcher's.
const swReopenHeader = "Reopen session — enter reopen · esc cancel"

// The picker draws as a box sized to its rows and centered over the lobby,
// like the switcher's popup (switcherfit.go), rather than taking the screen.
const (
	swReopenBoxMinW   = 40
	swReopenBoxMargin = 4 // columns of lobby left showing, as the switcher's
)

// swReopenRowText is row i's plain text: the switcher's digit shortcut, the
// session, its project dir, its topic and how long ago it closed.
func swReopenRowText(i int, r loadedRecord, now time.Time) string {
	num := "  "
	if i < 9 {
		num = fmt.Sprintf("%d ", i+1)
	}
	l := num + r.Rec.SessionName + "  " + filepath.Base(r.Rec.LaunchDir)
	if r.Rec.Topic != "" {
		l += "  " + r.Rec.Topic
	}
	return l + "  closed " + swSleepAge(now.Sub(time.Unix(r.Rec.ClosedAt, 0))) + " ago"
}

// swReopenBox renders the picker as a bordered box no wider than maxW and
// no taller than maxH (0 = unbounded): the header, then a window of rows
// that holds the cursor, the selected one highlighted.
func swReopenBox(p *swReopenPicker, now time.Time, maxW, maxH int) []string {
	texts := make([]string, len(p.recs))
	inner := ansi.StringWidth(swReopenHeader)
	for i, r := range p.recs {
		texts[i] = swReopenRowText(i, r, now)
		inner = max(inner, ansi.StringWidth(texts[i]))
	}
	const empty = "nothing closed in the last 7 days"
	if len(p.recs) == 0 {
		inner = max(inner, ansi.StringWidth(empty))
	}
	// One column of slack each side, like the switcher's popup.
	inner = max(inner+2, swReopenBoxMinW-2)
	if maxW > 0 {
		inner = max(min(inner, maxW-2), 1)
	}
	body := []string{swFaint.Render(ansi.Truncate(swReopenHeader, inner, "…"))}
	if len(p.recs) == 0 {
		body = append(body, empty)
	}
	first, last := 0, len(p.recs)
	if maxH > 0 {
		budget := max(maxH-2-len(body), 1)
		if last > budget {
			first = max(p.cursor-budget+1, 0)
			last = first + budget
		}
	}
	for i := first; i < last; i++ {
		t := ansi.Truncate(texts[i], inner, "…")
		if i == p.cursor {
			t = swHighlightRow(t, inner)
		}
		body = append(body, t)
	}
	title := " closed sessions "
	top := "┌" + title + strings.Repeat("─", max(inner-ansi.StringWidth(title), 0)) + "┐"
	if ansi.StringWidth(title) > inner {
		top = "┌" + strings.Repeat("─", inner) + "┐"
	}
	out := []string{top}
	for _, l := range body {
		if pad := inner - ansi.StringWidth(l); pad > 0 {
			l += strings.Repeat(" ", pad)
		}
		out = append(out, "│"+l+"\x1b[0m│")
	}
	return append(out, "└"+strings.Repeat("─", inner)+"┘")
}

// swOverlayCenter draws box centered over base (a rendered screen of width
// x height cells), keeping base's cells on either side of each box line.
func swOverlayCenter(base string, box []string, width, height int) string {
	lines := strings.Split(base, "\n")
	for len(lines) < height {
		lines = append(lines, "")
	}
	boxW := 0
	for _, l := range box {
		boxW = max(boxW, ansi.StringWidth(l))
	}
	x := max((width-boxW)/2, 0)
	y := max((len(lines)-len(box))/2, 0)
	if height > 0 {
		y = max((height-len(box))/2, 0)
	}
	for i, bl := range box {
		row := y + i
		if row >= len(lines) {
			lines = append(lines, "")
		}
		under := lines[row]
		left := ansi.Truncate(under, x, "")
		if pad := x - ansi.StringWidth(left); pad > 0 {
			left += strings.Repeat(" ", pad)
		}
		right := ""
		if ansi.StringWidth(under) > x+boxW {
			right = ansi.TruncateLeft(under, x+boxW, "")
		}
		lines[row] = left + "\x1b[0m" + bl + "\x1b[0m" + right
	}
	return strings.Join(lines, "\n")
}
