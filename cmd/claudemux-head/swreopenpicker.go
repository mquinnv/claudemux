package main

import (
	"path/filepath"
	"time"

	tea "github.com/charmbracelet/bubbletea"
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
		if p.cursor >= len(p.recs) {
			return m, nil
		}
		rec := p.recs[p.cursor]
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
	return m, nil
}

// swReopenLines renders the picker: a header, then one row per closed
// session (or the empty note), every line clipped to width.
func swReopenLines(p *swReopenPicker, now time.Time, width int) []string {
	lines := []string{"reopen a closed session?  j/k move · enter reopen · esc back", ""}
	if len(p.recs) == 0 {
		lines = append(lines, "nothing closed in the last 7 days")
	}
	for i, r := range p.recs {
		cur := "  "
		if i == p.cursor {
			cur = "▸ "
		}
		l := cur + r.Rec.SessionName + "  " + filepath.Base(r.Rec.LaunchDir)
		if r.Rec.Topic != "" {
			l += "  " + r.Rec.Topic
		}
		l += "  closed " + swSleepAge(now.Sub(time.Unix(r.Rec.ClosedAt, 0))) + " ago"
		lines = append(lines, l)
	}
	if width > 0 {
		for i := range lines {
			lines[i] = clipLine(lines[i], width)
		}
	}
	return lines
}
