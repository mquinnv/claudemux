package main

import (
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Tab completion and linking for the blocker prompt that `d` and `D` open in
// both the head and the lobby. A blocker that is exactly another live
// session's name links the defer to that session, so the head can release it
// when the blocker is out of the way (deferwatch.go); anything else stays the
// free-text note it always was. Completion exists so that typing an exact
// name is easy and a near-miss is visible before enter, not after.

// deferCandidates orders the names Tab offers for self's blocker: self's
// handoff children first, then every other session, each group in rows'
// order. self is never included. Children lead because a session handed work
// to them and is most likely waiting on one of them.
//
// Known events follow as "@name": an event is not a session, so it ranks after
// every session name.
//
// With no self (a head outside a named session) no session can link
// (deferLinkFor), so none is offered; events still are.
func deferCandidates(self string, rows []fleetRow, events []string) []string {
	var kids, rest []string
	if self == "" {
		rows = nil
	}
	for _, r := range rows {
		switch {
		case r.Name == self:
		case r.Parent == self:
			kids = append(kids, r.Name)
		default:
			rest = append(rest, r.Name)
		}
	}
	out := append(kids, rest...)
	for _, e := range events {
		out = append(out, "@"+e)
	}
	return out
}

// eventNamesOf is the known event names of a reader, none for a nil one.
func eventNamesOf(r *eventLogReader) []string {
	if r == nil {
		return nil
	}
	return r.Names()
}

// eventIsNew reports whether name is absent from the log's known events, so a
// typo or a first use of a custom event gets the new-event note.
func eventIsNew(r *eventLogReader, name string) bool {
	if r == nil {
		return false
	}
	return !slices.Contains(r.Names(), name)
}

// newEventNote is the note enter leaves for a prompt's text, and the event it
// is about: the new-event hint when it defers on an event the log has never
// seen, else "".
func newEventNote(r *eventLogReader, input, self string, rows []fleetRow) (note, name string) {
	if _, _, ev := deferSubmit(input, self, rows, time.Now()); ev.set() && eventIsNew(r, ev.Name) {
		return newEventHint(ev.Name), ev.Name
	}
	return "", ""
}

// deferCompleter is the cycling state of one blocker prompt. Zero value is
// ready; any edit other than Tab/Shift+Tab must call reset.
type deferCompleter struct {
	base    string // what was typed when the cycle began
	idx     int
	cycling bool
}

// next is one Tab (dir +1) or Shift+Tab (dir -1). The cycle matches against
// the text typed before the first Tab, not the completion now in the input,
// so repeated Tabs walk every match instead of locking onto the first one.
// No match leaves the input alone and starts no cycle, so the next Tab
// matches against whatever is typed then.
func (c *deferCompleter) next(input string, candidates []string, dir int) string {
	if !c.cycling {
		c.base = input
	}
	var matches []string
	for _, cand := range candidates {
		if strings.HasPrefix(strings.ToLower(cand), strings.ToLower(c.base)) {
			matches = append(matches, cand)
		}
	}
	if len(matches) == 0 {
		c.reset()
		return input
	}
	switch {
	case !c.cycling && dir < 0:
		c.idx = len(matches) - 1
	case !c.cycling:
		c.idx = 0
	default:
		// The candidates come from the last poll and can shrink between two
		// Tabs, so the index wraps against this call's matches.
		c.idx = ((c.idx+dir)%len(matches) + len(matches)) % len(matches)
	}
	c.cycling = true
	return matches[c.idx]
}

// reset ends a cycle, so the next Tab completes from what is typed then.
func (c *deferCompleter) reset() { *c = deferCompleter{} }

// deferLinkFor resolves a finished blocker to a link: set only when input
// is exactly the name of a live session other than self. Exact, case and
// all: a blocker that merely mentions a session ("waiting on phenix-2: …")
// is a note about it, not a promise to wait for it to finish. A row with no
// creation stamp cannot be told from a later session reusing its name, so it
// does not link either.
func deferLinkFor(input, self string, rows []fleetRow) deferLink {
	if self == "" || input == self {
		return deferLink{}
	}
	for _, r := range rows {
		if r.Name == input {
			if l := (deferLink{On: r.Name, Created: r.Created}); l.set() {
				return l
			}
			return deferLink{}
		}
	}
	return deferLink{}
}

// deferSubmit is what enter makes of the prompt's text: the reason, and the
// link or event it names, if any. A text led by "@name" is an event defer: the
// reason is normalized to start with the name, the event is stamped now and
// there is no link. Otherwise the reason is as typed and the link is judged on
// the sanitized text so a trailing space after a completion still links.
func deferSubmit(input, self string, rows []fleetRow, now time.Time) (reason string, link deferLink, ev deferEvent) {
	if name, ok := eventInText(input); ok {
		_, rest, _ := strings.Cut(sanitizeDeferReason(input)[1:], " ")
		return eventReason(name, rest), deferLink{}, deferEvent{Name: name, Since: sinceNow(now)}
	}
	return input, deferLinkFor(sanitizeDeferReason(input), self, rows), deferEvent{}
}

// keepEventSince is ev, keeping cur's set-time when ev names the event cur
// already waits on. S, D and the phone's Sleep all prefill the current
// blocker, so enter on unchanged text must not restamp it: an emit that
// landed but has not been acted on yet (inside the grace, or before a
// sleeper's next look) would be lost. A different event is stamped afresh.
func keepEventSince(ev, cur deferEvent) deferEvent {
	if ev.set() && cur.set() && cur.Name == ev.Name {
		ev.Since = cur.Since
	}
	return ev
}

// deferSubmitCmd is the write enter makes in either prompt. editValue is the
// mark of the defer being edited (`D` on a deferred session), "" for a new
// defer. A new defer is the user's "1", linked or not. An edit keeps the
// mark's value; it relinks only when the text names a session or an event,
// and otherwise rewrites the reason alone, because an edit that merely
// reworded a linked blocker must not silently unlink it. That rewrite does
// drop an event, which the reworded text no longer names. cur is the event
// the mark waits on now: resubmitting it keeps its set-time (keepEventSince).
func deferSubmitCmd(target, editValue, input, self string, rows []fleetRow, now time.Time, cur deferEvent) tea.Cmd {
	reason, link, ev := deferSubmit(input, self, rows, now)
	ev = keepEventSince(ev, cur)
	value := editValue
	if value == "" {
		value = deferOnValue
	}
	switch {
	case ev.set():
		return deferWriteCmd(deferEventArgs(target, value, reason, ev))
	case editValue == "":
		return setDeferLinkedCmd(target, deferOnValue, reason, link)
	case link.set():
		return setDeferLinkedCmd(target, editValue, reason, link)
	default:
		return deferWriteCmd(append(deferReasonArgs(target, reason), unsetEventArgs(target)...))
	}
}

// deferPromptEdit applies one key other than enter/esc to an open blocker
// prompt, for both surfaces: Tab and Shift+Tab cycle through candidates,
// every other key ends the cycle and edits the text as deferInputKey does.
func deferPromptEdit(input string, c *deferCompleter, msg tea.KeyMsg, candidates []string) string {
	switch msg.String() {
	case "tab":
		return c.next(input, candidates, +1)
	case "shift+tab":
		return c.next(input, candidates, -1)
	}
	c.reset()
	return deferInputKey(input, msg)
}

// fleetFromSnapshot adapts the lobby's sessions to the rows the completer and
// linker read, in the lobby's row order. An unknown creation time (0) is kept
// as "0", which deferLink.set rejects: the name is still offered, it just
// cannot link.
func fleetFromSnapshot(sessions []swSession) []fleetRow {
	rows := make([]fleetRow, 0, len(sessions))
	for _, s := range sessions {
		rows = append(rows, fleetRow{
			Name: s.Name, Created: strconv.FormatInt(s.Created, 10), State: s.State,
			Deferred: s.Deferred, Parent: s.Parent,
		})
	}
	return rows
}
