package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// Sleeping sessions in the lobby: each sleep record becomes a deferred row
// badged SLEEP. The row has no tmux session behind it, so it has no panes and
// no published state; everything it shows comes from the record.
// See docs/superpowers/specs/2026-12-09-sleep-deferred-sessions-design.md,
// "The lobby row".

// swSleepStaleGrace is how old a record must be before the lobby will call it
// stale and delete it. sleepCmd writes the record and only then kills the
// session, so a poll that lands between the two sees a live session with the
// record's own id: deleting the record there would lose the session the
// moment the kill lands. Inside the grace such a record is simply hidden.
const swSleepStaleGrace = 15 * time.Second

// sleeperSession is the lobby row for a sleep record. State and both panes
// stay empty: there is no tmux session to read them from.
func sleeperSession(r sleepRecord) swSession {
	return swSession{
		Name:          r.SessionName,
		Deferred:      true,
		DeferWait:     r.DeferWait,
		DeferReason:   r.DeferReason,
		Topic:         r.Topic,
		Summary:       r.Summary,
		Model:         r.Model,
		Color:         r.Color,
		Emoji:         r.Emoji,
		Context:       r.Context,
		Account:       r.Account,
		Created:       r.Created,
		Parent:        r.Parent,
		ParentCreated: r.ParentCreated,
		Project:       projectOfPath(r.LaunchDir),
		Sleeping:      true,
		SleptAt:       r.SleptAt,
	}
}

// mergeSleepers adds the sleep records to a live snapshot. liveIDs maps a
// live session's name to its claude session id (from the pane map; absent
// when unknown). A record whose name is live is never shown: when the live
// claude has the record's id the record is stale (a sleep whose kill failed,
// or a wake whose delete failed) and goes into stale for the caller to
// delete; otherwise the name has been reused and it goes into collisions.
// The rest are appended and the families arranged again, so a sleeper is
// drawn under its live parent. now is for swSleepStaleGrace. snap is not
// modified.
func mergeSleepers(snap swSnapshot, recs []sleepRecord, liveIDs map[string]string) (out swSnapshot, stale []string, collisions []string) {
	return mergeSleepersAt(snap, recs, liveIDs, time.Now())
}

func mergeSleepersAt(snap swSnapshot, recs []sleepRecord, liveIDs map[string]string, now time.Time) (out swSnapshot, stale []string, collisions []string) {
	out = snap
	if len(recs) == 0 {
		return out, nil, nil
	}
	created := map[string]int64{}
	live := map[string]bool{}
	for _, s := range snap.Sessions {
		live[s.Name] = true
		created[s.Name] = s.Created
	}
	if snap.Lobby != "" {
		live[snap.Lobby] = true
	}
	var add []swSession
	for _, r := range recs {
		if live[r.SessionName] {
			id := liveIDs[r.SessionName]
			switch {
			case id != "" && id == r.SessionID && now.Sub(time.Unix(r.SleptAt, 0)) < swSleepStaleGrace:
				// Mid-sleep: the kill has not landed yet. Hidden, not deleted.
			case id != "" && id == r.SessionID:
				stale = append(stale, r.SessionName)
			default:
				collisions = append(collisions, r.SessionName)
			}
			continue
		}
		s := sleeperSession(r)
		add = append(add, s)
		created[s.Name] = s.Created
	}
	if len(add) == 0 {
		return out, stale, collisions
	}
	// swArrangeFamilies links only on a matching parent stamp, which the
	// record carries (ParentCreated). A record written before that field
	// has none: for those, trust the name — the parent is whatever session
	// now has it, the same call reboot restore makes when it relinks by name
	// (swRelinkCmd).
	for i := range add {
		if add[i].ParentCreated != 0 {
			continue
		}
		if c, ok := created[add[i].Parent]; ok && add[i].Parent != add[i].Name {
			add[i].ParentCreated = c
		}
	}
	all := make([]swSession, 0, len(snap.Sessions)+len(add))
	all = append(all, snap.Sessions...)
	all = append(all, add...)
	out.Sessions = swArrangeFamilies(all)
	return out, stale, collisions
}

// swLiveSessionIDs maps each live session to the claude session id the pane
// map records for its claude pane. Sessions with no claude pane or no entry
// are left out (their id is unknown).
func swLiveSessionIDs(sessions []swSession, pmDir string) map[string]string {
	out := map[string]string{}
	for _, s := range sessions {
		if s.ClaudePane == "" {
			continue
		}
		if pm, ok := readPaneRecord(pmDir, s.ClaudePane); ok && pm.SessionID != "" {
			out[s.Name] = pm.SessionID
		}
	}
	return out
}

// swRowState is a row's state cell text and style: the published state, or
// for a sleeper `asleep <age>`. snoozed dims a waiting row (the user said
// "not now").
func swRowState(sess swSession, now time.Time, snoozed bool) (string, lipgloss.Style) {
	if sess.Sleeping {
		text := "asleep"
		if sess.SleptAt > 0 {
			text += " " + swSleepAge(now.Sub(time.Unix(sess.SleptAt, 0)))
		}
		return emojiCell("") + " " + text, swUnknownStyle
	}
	state, style := swStateText(sess.State), swBusyStyle
	switch {
	case sess.State == "":
		style = swUnknownStyle
	case isWaiting(sess.State) && snoozed:
		// Snoozed: still waiting, but the user said "not now", so it
		// drops the orange that says "your turn".
		style = swUnknownStyle
	case isWaiting(sess.State):
		style = swWaitStyle
	}
	return state, style
}

// swSleepAge is a sleeper's age for its state cell: formatDuration up to 99
// hours, whole days past that. formatDuration's hours keep growing
// ("1000h0m"), and `asleep ` plus that would overflow swStateColW, while a
// sleep that long only needs saying in days.
func swSleepAge(d time.Duration) string {
	if d < 100*time.Hour {
		return formatDuration(d)
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

// swSleeperPreviewLines is what the preview box shows for a sleeper in place
// of a capture: its summary, then its blocker.
func swSleeperPreviewLines(sess swSession) []string {
	summary := sess.Summary
	if summary == "" {
		summary = "no summary"
	}
	lines := []string{swStatusStyle.Render("asleep · " + summary)}
	if reason := sanitizeDeferReason(sess.DeferReason); reason != "" {
		lines = append(lines, swDeferStyle.Render("blocked on: "+reason))
	}
	return lines
}

// swSleepCollisionText is the status line's note on records hidden because a
// live session has their name, "" when there are none.
func swSleepCollisionText(names []string) string {
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, n+": asleep under a name now in use")
	}
	return strings.Join(parts, " · ")
}
