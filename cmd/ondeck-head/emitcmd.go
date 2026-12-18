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
	waiters := map[string][]string{}
	out, err := tmux("list-sessions", "-F", "#{session_name}\t#{"+deferOption+"}\t#{"+deferEventOption+"}")
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			parts := strings.Split(strings.TrimRight(line, "\r"), "\t")
			if len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != "" {
				waiters[parts[2]] = append(waiters[parts[2]], parts[0])
			}
		}
	}
	for _, r := range readSleepRecords(sleepDir) {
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
	return waiters, err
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
	if err := appendEvent(logPath, name, *note, now()); err != nil {
		fmt.Fprintf(stderr, "ondeck emit: %v\n", err)
		return 1
	}
	line := "emitted @" + name
	waiters, terr := eventWaiters(tmux, sleepDir)
	if terr != nil {
		fmt.Fprintf(stderr, "ondeck emit: cannot list tmux sessions, waiters may be missing: %v\n", terr)
	}
	if w := waiters[name]; len(w) > 0 {
		line += "; releasing: " + strings.Join(w, ", ")
	}
	fmt.Fprintln(stdout, line)
	return 0
}
