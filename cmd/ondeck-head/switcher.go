package main

import (
	"context"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// switcherOption is the session option the switcher popup stamps while it is
// open. The lobby's conductor reads it and sits out (stops repainting and
// stealing focus) so the popup is not fought over.
const switcherOption = "@claudemux_switcher"

// swLobbySession is the lobby's tmux session name. bin/ondeck hardcodes it
// when it opens the switchboard, so it is fixed rather than configurable.
const swLobbySession = "switchboard"

// switcherHoldTTL bounds how long a hold counts. The popup refreshes the stamp
// while alive, so a short TTL means a popup that crashed without clearing its
// hold releases the conductor within seconds instead of wedging it.
const switcherHoldTTL = 3 * time.Second

// switcherHoldValue encodes a hold as "client<TAB>unix-seconds".
func switcherHoldValue(client string, now time.Time) string {
	return client + "\t" + strconv.FormatInt(now.Unix(), 10)
}

// switcherHoldFresh reports whether v is a hold stamped within the TTL. Empty
// or malformed values are not fresh; a timestamp slightly in the future (clock
// skew between processes) counts as fresh rather than being discarded.
func switcherHoldFresh(v string, now time.Time) bool {
	_, ts, ok := strings.Cut(v, "\t")
	if !ok {
		return false
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	return now.Sub(time.Unix(sec, 0)) < switcherHoldTTL
}

// parseLastAttached parses `name<TAB>unix` lines (tmux's #{session_last_attached}
// listing). Sessions never attached print an empty or zero value; those are
// omitted so callers treat absence as "never attached".
func parseLastAttached(out string) map[string]int64 {
	m := map[string]int64{}
	for _, line := range strings.Split(out, "\n") {
		name, v, ok := strings.Cut(line, "\t")
		if !ok || name == "" {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n <= 0 {
			continue
		}
		m[name] = n
	}
	return m
}

// switcherOrder lists the current session first, then the rest most recently
// attached first, never-attached sessions last, ties broken by name. The input
// is not mutated.
func switcherOrder(sessions []swSession, last map[string]int64, current string) []swSession {
	out := make([]swSession, len(sessions))
	copy(out, sessions)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Name == current) != (b.Name == current) {
			return a.Name == current
		}
		if la, lb := last[a.Name], last[b.Name]; la != lb {
			return la > lb
		}
		return a.Name < b.Name
	})
	return out
}

// switcherStartIndex picks the initial cursor row. The current session leads
// the list, so opening the popup on it would make Enter a no-op; start on the
// previous session instead (alt-tab style) when there is one.
func switcherStartIndex(rows []swSession, current string) int {
	if len(rows) > 1 && rows[0].Name == current {
		return 1
	}
	return 0
}

// switcherFilter keeps rows whose name, topic or last prompt contains query,
// case-insensitively, or whose PR number the query names the way the
// lobby's find does (swFindPRRank: "311", "#311", or a prefix of it). An
// empty query returns rows unchanged.
func switcherFilter(rows []swSession, query string) []swSession {
	if query == "" {
		return rows
	}
	q := strings.ToLower(query)
	out := []swSession{}
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r.Name), q) ||
			strings.Contains(strings.ToLower(r.Topic), q) ||
			strings.Contains(strings.ToLower(r.Prompt), q) ||
			swFindPRRank(r.PRNumber, query) >= 0 {
			out = append(out, r)
		}
	}
	return out
}

// switcherHeld reports whether the switcher popup's heartbeat is fresh: while
// it is, the conductor sits out.
func (m swModel) switcherHeld(now time.Time) bool { return switcherHoldFresh(m.switcherHold, now) }

// readSwitcherOption fetches the raw popup heartbeat for the lobby's poll.
// -q keeps an unset option from being an error; any failure reads as no hold.
func readSwitcherOption(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "tmux", "show-option", "-gqv", switcherOption).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
