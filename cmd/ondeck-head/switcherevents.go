package main

import (
	"sort"
	"strings"
	"time"
)

// The palette's events: typing `emit`, `event` or `@` lists one "Emit @name"
// row per known event, so releasing the sessions deferred on one is a query
// away instead of a trip to a shell for `ondeck emit`. Enter emits through
// the same code path as the command (emitEvent), with no note.
//
// Known events are the ones some session waits on and the ones in the event
// log. The popup reads both on its own poll, never while it opens: the live
// waiters ride on the last-attached listing it already makes
// (switcherDeferFormat) and the sleepers and the log are two small file
// reads, so the list costs no tmux call of its own and no delay to the first
// frame.

// swEvent is one known event and the sessions its emit would release.
type swEvent struct {
	name    string
	waiters []string
}

// switcherDeferFormat is appended to the last-attached listing, after the
// globals: each session's defer mark and the event it is deferred on.
const switcherDeferFormat = "\t#{" + deferOption + "}\t#{" + deferEventOption + "}"

// switcherEventsFrom builds the known events from the last-attached listing
// (name, last-attached, the three globals, defer mark, defer event), the
// sleepers' records and the event log's latest entries. Waited-on events come
// first, then the rest, each by name.
func switcherEventsFrom(lastOut string, records []sleepRecord, logged map[string]eventEntry) []swEvent {
	var live []liveDefer
	for _, line := range strings.Split(lastOut, "\n") {
		f := strings.Split(line, "\t")
		if len(f) >= 7 {
			live = append(live, liveDefer{name: f[0], mark: f[5], event: f[6]})
		}
	}
	waiters := eventWaitersFrom(live, records)
	var out []swEvent
	for n, w := range waiters {
		out = append(out, swEvent{name: n, waiters: w})
	}
	for n := range logged {
		if _, ok := waiters[n]; !ok {
			out = append(out, swEvent{name: n})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if wi, wj := len(out[i].waiters) > 0, len(out[j].waiters) > 0; wi != wj {
			return wi
		}
		return out[i].name < out[j].name
	})
	return out
}

// swEventTriggered is the bonus an event row earns when the query asked for
// events: it puts "Emit @…" ahead of every row that merely contains the
// letters, since the query named what the user wants to do.
const swEventTriggered = 100

// switcherEventQuery reports whether query asks for events, and the part of
// it that names one. A query starting with @ does ("@beejax"); so does one
// whose first word starts "emit" or "event" with at least two letters typed
// ("em", "emit beejax", "events"), and an @ on the rest is dropped.
func switcherEventQuery(query string) (rest string, ok bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if strings.HasPrefix(q, "@") {
		return strings.TrimSpace(q[1:]), true
	}
	word, rest, _ := strings.Cut(q, " ")
	if len(word) < 2 || !(strings.HasPrefix("emit", word) || strings.HasPrefix("events", word)) {
		return "", false
	}
	return strings.TrimPrefix(strings.TrimSpace(rest), "@"), true
}

// switcherEventHint is the faint text after an event row's label: who its
// emit releases.
func switcherEventHint(waiters []string) string {
	if len(waiters) == 0 {
		return "no one waiting"
	}
	return "releases " + strings.Join(waiters, ", ")
}

// eventItems is the event rows query asks for, scored on the name scale: the
// known events whose name matches the rest of the query (all of them when
// there is no rest), in known order among equals, then "Emit @rest (new)"
// when the rest is a valid name no one knows yet.
func switcherEventItems(query string, events []swEvent) []switcherItem {
	rest, ok := switcherEventQuery(query)
	if !ok {
		return nil
	}
	var out []switcherItem
	known := false
	for _, e := range events {
		f, ok := swFuzzyScore(rest, e.name)
		if !ok {
			continue
		}
		known = known || e.name == rest
		a := switcherAction{kind: swActEmit, label: "Emit @" + e.name, arg: e.name, hint: switcherEventHint(e.waiters)}
		out = append(out, switcherItem{act: a, isAction: true, score: swNameBase + swEventTriggered + f})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	if !known && validEventName(rest) {
		a := switcherAction{kind: swActEmit, label: "Emit @" + rest + " (new)", arg: rest, hint: "no one waiting"}
		out = append(out, switcherItem{act: a, isAction: true, score: swNameBase + swEventTriggered})
	}
	return out
}

// switcherEmit is the default emitFn: emitEvent against the real log, the
// live tmux server and the sleep records, as `ondeck emit name` does. The
// waiter listing after a good emit only says who was released, which the
// popup, closing, has nowhere to show, so its failure is not an error here.
func switcherEmit(name string) error {
	_, _, err := emitEvent(eventLogPath(), name, "", time.Now(), execTmux, sleepRecordDir())
	return err
}
