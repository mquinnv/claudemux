package main

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// The switcher's blocker line: what the highlighted session is blocked on,
// drawn under the list. Under it rather than inside it, because a line that
// opened below the highlighted row would push the rows around as the cursor
// moves, and a popup cannot grow to make up for it. Its room is reserved
// whenever any session has a blocker to show, so the list keeps its size
// whichever row is highlighted.

// switcherBlockerMax is the most lines one blocker may take; the rest is cut
// with an ellipsis.
const switcherBlockerMax = 3

// switcherBlockerLines is a recorded blocker wrapped to w, worded as the
// lobby's sleeper preview words it; nil for an empty one.
func switcherBlockerLines(reason string, w int) []string {
	text := blockerText(reason)
	if text == "" || w <= 0 {
		return nil
	}
	lines := strings.Split(ansi.Wrap("blocked on: "+text, w, ""), "\n")
	if len(lines) > switcherBlockerMax {
		lines = lines[:switcherBlockerMax]
		last := strings.TrimRight(lines[switcherBlockerMax-1], " ")
		lines[switcherBlockerMax-1] = ansi.Truncate(last, w-1, "") + "…"
	}
	return lines
}

// sessionBlocker is the named session's blocker: a live session's while it is
// deferred, or a sleeper's from its record. "" for none.
func (m switcherModel) sessionBlocker(name string) string {
	if s, ok := m.session(name); ok {
		if s.Deferred {
			return s.DeferReason
		}
		return ""
	}
	return m.sleeperBlockers[name]
}

// selectedBlocker is the blocker to show for the highlighted row: the
// session's own, or, on an action about one session (its → panel, "Undefer
// this session…", "Wake name…"), that session's.
func (m switcherModel) selectedBlocker() string {
	if m.panel != "" {
		return m.sessionBlocker(m.panel)
	}
	items := m.items()
	if m.sel < 0 || m.sel >= len(items) {
		return ""
	}
	it := items[m.sel]
	switch {
	case !it.isAction:
		return m.sessionBlocker(it.sess.Name)
	case it.act.kind >= swActPriority || it.act.kind == swActStay:
		return m.sessionBlocker(it.act.arg) // these kinds' arg is a session
	}
	return ""
}

// blockerRoom is the lines the blocker area takes at width w: a blank one and
// the longest blocker any session or sleeper has, 0 when none has one.
func (m switcherModel) blockerRoom(w int) int {
	n := 0
	for _, s := range m.all {
		n = max(n, len(switcherBlockerLines(m.sessionBlocker(s.Name), w)))
	}
	for _, name := range m.sleepers {
		n = max(n, len(switcherBlockerLines(m.sessionBlocker(name), w)))
	}
	if n == 0 {
		return 0
	}
	return n + 1
}

// blockerArea is the blocker area as drawn: always blockerRoom lines, blank
// where the highlighted row has nothing to say.
func (m switcherModel) blockerArea(w int) []string {
	room := m.blockerRoom(w)
	if room == 0 {
		return nil
	}
	out := make([]string, room)
	for i, l := range switcherBlockerLines(m.selectedBlocker(), w) {
		out[i+1] = swDeferStyle.Render(l)
	}
	return out
}

// switcherSleeperBlockers maps each sleeper to its recorded blocker.
func switcherSleeperBlockers(records []sleepRecord) map[string]string {
	out := map[string]string{}
	for _, r := range records {
		if r.DeferReason != "" {
			out[r.SessionName] = r.DeferReason
		}
	}
	return out
}
