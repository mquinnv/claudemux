package main

import (
	"flag"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"
)

// eventWaiters maps each event name to the sessions deferred on it: live
// sessions through their tmux options, sleepers through their records. A tmux
// failure is returned alongside whatever the sleep records gave.
func eventWaiters(tmux tmuxRunner, sleepDir string) (map[string][]string, error) {
	var live []liveDefer
	out, err := tmux("list-sessions", "-F", "#{session_name}\t#{"+deferOption+"}\t#{"+deferEventOption+"}")
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			parts := strings.Split(strings.TrimRight(line, "\r"), "\t")
			if len(parts) == 3 {
				live = append(live, liveDefer{name: parts[0], mark: parts[1], event: parts[2]})
			}
		}
	}
	return eventWaitersFrom(live, readSleepRecords(sleepDir)), err
}

// liveDefer is one live session's defer as tmux lists it: its name, its
// deferOption mark and its deferEventOption event.
type liveDefer struct{ name, mark, event string }

// eventWaitersFrom is eventWaiters over listings already read: a live
// session waits on its event while its defer mark is set; a sleeper waits on
// the event its record kept. The switcher popup builds the live half from
// its own poll (switcherFetch) rather than a tmux call of its own.
func eventWaitersFrom(live []liveDefer, records []sleepRecord) map[string][]string {
	waiters := map[string][]string{}
	for _, l := range live {
		if l.name != "" && l.mark != "" && l.event != "" {
			waiters[l.event] = append(waiters[l.event], l.name)
		}
	}
	for _, r := range records {
		if r.DeferEvent != "" {
			waiters[r.DeferEvent] = append(waiters[r.DeferEvent], r.SessionName)
		}
	}
	// A sleep record hidden behind a live session of the same name (a
	// collision) would list that name twice.
	for ev, names := range waiters {
		sort.Strings(names)
		waiters[ev] = slices.Compact(names)
	}
	return waiters
}

// eventAgo renders how long before now an emit happened: "never" for a zero
// stamp, otherwise the largest whole unit.
func eventAgo(at int64, now time.Time) string {
	if at <= 0 {
		return "never"
	}
	d := now.Sub(time.UnixMilli(at))
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
}

// runEvents is `ondeck events`: one line per known event, sorted by name:
// @name, when it last fired, and the sessions waiting on it.
func runEvents(stdout, stderr io.Writer, logPath string, tmux tmuxRunner, sleepDir string, now time.Time) int {
	logged, err := readEventLog(logPath)
	if err != nil {
		fmt.Fprintf(stderr, "ondeck events: cannot read the event log: %v\n", err)
		return 1
	}
	waiters, terr := eventWaiters(tmux, sleepDir)
	if terr != nil {
		fmt.Fprintf(stderr, "ondeck events: cannot list tmux sessions, showing logged events only: %v\n", terr)
	}
	names := map[string]bool{}
	for n := range logged {
		names[n] = true
	}
	for n := range waiters {
		names[n] = true
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, n := range sorted {
		who := "-"
		if w := waiters[n]; len(w) > 0 {
			who = strings.Join(w, ",")
		}
		fmt.Fprintf(stdout, "@%s\t%s\t%s\n", n, eventAgo(logged[n].At, now), who)
	}
	return 0
}

// runEmit is `ondeck emit <name> [--note <text>]`: it records that the event
// happened. Heads release the sessions deferred on it on their next tick.
func runEmit(args []string, stdout, stderr io.Writer, logPath string, now func() time.Time, tmux tmuxRunner, sleepDir string) int {
	fs := flag.NewFlagSet("emit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	note := fs.String("note", "", "free-text note stored with the emit")
	// The name may lead, so flags after it (`emit roll --note x`) still
	// parse; flag.Parse stops at the first non-flag. It may also follow the
	// flags (`emit --note x roll`).
	var name string
	rest := args
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		name, rest = rest[0], rest[1:]
	}
	if err := fs.Parse(rest); err != nil {
		return 2
	}
	switch {
	case name == "" && fs.NArg() == 1:
		name = fs.Arg(0)
	case fs.NArg() > 0: // stray extra arguments
		name = ""
	}
	if !validEventName(name) {
		fmt.Fprintln(stderr, "usage: ondeck emit <name> [--note <text>]   (name: lowercase letter or digit first, then lowercase letters, digits, . _ -, at most 64 characters)")
		fmt.Fprintln(stderr, "known events:")
		runEvents(stdout, stderr, logPath, tmux, sleepDir, now())
		return 2
	}
	released, terr, err := emitEvent(logPath, name, *note, now(), tmux, sleepDir)
	if err != nil {
		fmt.Fprintf(stderr, "ondeck emit: %v\n", err)
		return 1
	}
	line := "emitted @" + name
	if terr != nil {
		fmt.Fprintf(stderr, "ondeck emit: cannot list tmux sessions, waiters may be missing: %v\n", terr)
	}
	if len(released) > 0 {
		line += "; releasing: " + strings.Join(released, ", ")
	}
	fmt.Fprintln(stdout, line)
	return 0
}

// emitEvent is the one way an event is emitted: `ondeck emit` and the
// switcher popup's "Emit @name" both come here, so the two cannot drift on
// what an emit is. It appends to the log (the heads release their sessions
// from it on their next tick) and then lists who it releases. err is the
// append's failure, and then nothing was emitted; listErr is only the
// waiter listing's, after a good emit.
func emitEvent(logPath, name, note string, now time.Time, tmux tmuxRunner, sleepDir string) (released []string, listErr, err error) {
	if err := appendEvent(logPath, name, note, now); err != nil {
		return nil, nil, err
	}
	waiters, listErr := eventWaiters(tmux, sleepDir)
	return waiters[name], listErr, nil
}
