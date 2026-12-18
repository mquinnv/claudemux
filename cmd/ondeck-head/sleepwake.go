package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Waking a sleeper: relaunch it on the same conversation, still deferred.
// See docs/superpowers/specs/2026-12-09-sleep-deferred-sessions-design.md,
// "Waking" and "Sessions waiting on a sleeper".

// wakeThen is what the lobby does once a wake has landed.
type wakeThen int

const (
	// wakeSwitch: enter on the row. Switch the client to it.
	wakeSwitch wakeThen = iota
	// wakeUndefer: `s` on the row. Type the note (if any) and clear the
	// defer once the session can take it (pendingWake).
	wakeUndefer
	// wakeNudge: the sleeper's linked blocker finished. The note is the
	// nudge text, typed the same way as wakeUndefer's.
	wakeNudge
	// wakeStay: the phone's Wake. The session comes back still deferred
	// and nothing else happens: the desk's client is not moved.
	wakeStay
)

// swWokeMsg reports a wake. err set means it did not wake unless live is
// also set: then the session is up and only a follow-up (the defer mark, a
// waiter's relink) failed, so the lobby still does what then says.
type swWokeMsg struct {
	name string
	then wakeThen
	note string
	err  error
	live bool
}

// pendingWake is a woken session's note (an undefer note, or a nudge's
// text: both are typed the same way), held until its prompt can take it.
type pendingWake struct {
	note  string
	since time.Time
}

// pendingWakeMaxAge is how long a held note waits for its session before the
// lobby gives up and says so. The session is still deferred then, so nothing
// is lost silently.
const pendingWakeMaxAge = 2 * time.Minute

// wakeListFormat is one listing of the fleet plus each session's defer mark:
// enough to find the woken session's new stamp, check its blocker is live,
// and find the sessions linked to it. The parent stamp last finds its handoff
// children (wakeChildRelinkArgs).
var wakeListFormat = fleetFormat + "\t" + deferMarkFormat() + "\t#{" + parentCreatedOption + "}"

// The execs and lookups are variables so tests can swap them. swWakeCmd,
// swUndeferCmd, swSetDeferCmd and swSleepSessionCmd are what the lobby calls.
var (
	swWakeCmd         = wakeCmd
	swUndeferCmd      = undeferCmd
	swSetDeferCmd     = setDeferCmd
	swSleepSessionCmd = sleepSessionCmd
	wakeDirExists     = dirExists
	// wakeLaunch runs the launcher with swRestoreOneCmd's 30 s timeout, the
	// error being its last stderr line.
	wakeLaunch = func(args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, launcherCommand(), args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			if detail := swLastLine(stderr.String()); detail != "" {
				return errors.New(detail)
			}
			return err
		}
		return nil
	}
	wakeTmuxOut = func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "tmux", args...).Output()
		return string(out), err
	}
	wakeTmuxRun = func(args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
		defer cancel()
		err := exec.CommandContext(ctx, "tmux", args...).Run()
		noteTmuxWrite()
		return err
	}
	// swReadDeferMark reads a live session's current defer mark, for a
	// lobby `D`/`S` (or the phone's Sleep) that keeps what the text does not
	// change: a reworded linked blocker's link, a resubmitted event's
	// set-time. The lobby's rows carry neither.
	swReadDeferMark = func(target string) deferMark {
		out, err := wakeTmuxOut("display-message", "-p", "-t", target, deferMarkFormat())
		if err != nil {
			return deferMark{}
		}
		return parseDeferMark(out)
	}
)

// wakeFleetFields is how many fields of a wakeListFormat row fleetFormat takes.
const wakeFleetFields = 5

// parseWakeListing splits a wakeListFormat listing into the fleet rows and
// the live links (by session name, only for deferred sessions with a link).
func parseWakeListing(out string) ([]fleetRow, map[string]deferLink) {
	var rows []fleetRow
	links := map[string]deferLink{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != wakeFleetFields+deferMarkFields+1 {
			continue
		}
		r := parseFleet(strings.Join(f[:wakeFleetFields], "\t"))
		if len(r) != 1 {
			continue
		}
		r[0].ParentCreated = f[wakeFleetFields+deferMarkFields]
		rows = append(rows, r[0])
		if mark := parseDeferMark(strings.Join(f[wakeFleetFields:wakeFleetFields+deferMarkFields], "\t")); isDeferValue(mark.Raw) && mark.Link.On != "" {
			links[r[0].Name] = mark.Link
		}
	}
	return rows, links
}

// wakeChildRelinkArgs moves the woken session's live handoff children onto
// its new stamp, the way relinkArgs rebuilds them after a reboot: a child is
// drawn under its parent only while its parent stamp matches, so without
// this a wake would orphan them. A child stamped with an older session of
// the name is not this sleep's and is left alone.
func wakeChildRelinkArgs(name, oldCreated, newCreated string, rows []fleetRow) [][]string {
	if newCreated == "" || newCreated == "0" || newCreated == oldCreated {
		return nil
	}
	var out [][]string
	for _, r := range rows {
		if r.Name == name || r.Parent != name || r.ParentCreated != oldCreated {
			continue
		}
		out = append(out, []string{"set-option", "-t", r.Name + ":", parentCreatedOption, newCreated})
	}
	return out
}

// wakeRelinkArgs moves every live waiter linked to the sleeper's old stamp
// onto the woken session's new one, and unsets its seen flag: the blocker
// must be seen working again before it can read as finished.
func wakeRelinkArgs(name, oldCreated, newCreated string, rows []fleetRow, links map[string]deferLink) [][]string {
	if newCreated == "" || newCreated == "0" {
		return nil
	}
	old := deferLink{On: name, Created: oldCreated}
	var out [][]string
	for _, r := range rows {
		if r.Name == name || links[r.Name] != old {
			continue
		}
		t := r.Name + ":"
		out = append(out, []string{
			"set-option", "-t", t, deferOnCreatedOption, newCreated, ";",
			"set-option", "-t", t, "-u", deferOnSeenOption})
	}
	return out
}

// relinkSleepRecords is wakeRelinkArgs for the sleepers waiting on the woken
// one. It returns how many records failed to write: those keep the old stamp
// and their blocker reads as gone later.
func relinkSleepRecords(dir, name, oldCreated, newCreated string) (failed int) {
	if newCreated == "" || newCreated == "0" {
		return 0
	}
	for _, r := range readSleepRecords(dir) {
		if r.SessionName == name || r.DeferOn != name || r.DeferOnCreated != oldCreated {
			continue
		}
		r.DeferOnCreated = newCreated
		r.DeferOnSeen = false
		if writeSleepRecord(dir, r) != nil {
			failed++
		}
	}
	return failed
}

// wakeMarkArgs is the woken session's defer mark. deferLinkedArgs starts a
// link unseen; a link kept with the blocker's same stamp, whose blocker was
// already seen working, gets the seen flag back in the same invocation. The
// blocker never restarted, so that evidence still holds (unlike reboot
// restore, where every blocker restarted). A dropped link never carries it.
func wakeMarkArgs(target, value, reason string, link deferLink, seen bool) []string {
	args := deferLinkedArgs(target, value, reason, link)
	if seen && link.set() {
		args = append(append(args, ";"), deferSeenArgs(target)...)
	}
	return args
}

// recordMarkArgs is the defer mark a sleep record puts back on its live
// session (name:). The link is kept only while rows show the blocker with
// the recorded stamp; otherwise (gone, or an unreadable listing) it is
// dropped and the defer comes back plain. wakeMarkArgs adds the seen flag
// only to a kept link.
func recordMarkArgs(r sleepRecord, rows []fleetRow) []string {
	link := deferLink{}
	for _, row := range rows {
		if row.Name == r.DeferOn && row.Created == r.DeferOnCreated {
			link = deferLink{On: r.DeferOn, Created: r.DeferOnCreated}
		}
	}
	value := deferOnValue
	if r.DeferWait {
		value = deferWaitValue
	}
	if r.DeferEvent != "" {
		// The original since is kept, so an emit while the session slept
		// still releases it.
		return deferEventArgs(r.SessionName+":", value, r.DeferReason, deferEvent{Name: r.DeferEvent, Since: r.DeferEventSince})
	}
	return wakeMarkArgs(r.SessionName+":", value, r.DeferReason, link, r.DeferOnSeen)
}

// wakeListing reads wakeListFormat and the woken session's new stamp,
// retrying once when the listing fails or does not show the session yet.
func wakeListing(name string) (rows []fleetRow, links map[string]deferLink, newCreated string, err error) {
	for try := 0; try < 2; try++ {
		var out string
		out, err = wakeTmuxOut("list-sessions", "-F", wakeListFormat)
		rows, links = parseWakeListing(out)
		for _, row := range rows {
			if row.Name == name && row.Created != "" && row.Created != "0" {
				newCreated = row.Created
			}
		}
		if err == nil && newCreated != "" {
			return rows, links, newCreated, nil
		}
	}
	if err == nil {
		err = errors.New("not in the session list")
	}
	return rows, links, "", err
}

// wakeCmd relaunches a sleeper and puts its defer back. A launch failure
// leaves the record alone. After the launch the session is live: the mark
// and the relinks are each attempted whatever else failed, and any failure
// comes back as a live error.
func wakeCmd(r sleepRecord, cfg ClaudeConfig, then wakeThen, note string) tea.Cmd {
	return func() tea.Msg {
		name := r.SessionName
		woke := swWokeMsg{name: name, then: then, note: note}
		args, err := restoreArgs(lostSession{loadedRecord: loadedRecord{Rec: r.sessionRecord}}, cfg, wakeDirExists)
		if err == nil {
			err = wakeLaunch(args)
		}
		if err != nil {
			woke.err = err
			return woke
		}
		var problems []string
		rows, links, newCreated, listErr := wakeListing(name)
		// Marked only once the listing shows the session by its exact name:
		// tmux resolves "name:" by prefix when no session has it exactly, so
		// a session it can't see would mark another one (nap-2 for nap).
		shown := false
		for _, row := range rows {
			if row.Name == name {
				shown = true
			}
		}
		if !shown {
			problems = append(problems, "defer not reapplied: "+name+" not in the session list")
		} else if err := wakeTmuxRun(recordMarkArgs(r, rows)); err != nil {
			problems = append(problems, "defer not reapplied: "+err.Error())
		}
		if listErr != nil {
			// The new stamp is unknown, so nothing can be relinked. The
			// record is KEPT: while it exists its waiters hold (judgeBlocker
			// matches the sleeper's old stamp), where deleting it now would
			// read as "blocker gone" and release them all while it runs.
			// The session is up with the record's id, so the lobby's
			// stale-record reconcile (staleReconcileCmd) retires it on a
			// later poll: it puts the defer mark back if this wake could
			// not, relinks the waiters, and deletes the record.
			problems = append(problems, "waiters not relinked: "+listErr.Error())
			woke.err, woke.live = errors.New("woke, but "+strings.Join(problems, "; ")), true
			return woke
		}
		oldCreated := strconv.FormatInt(r.Created, 10)
		failed := 0
		for _, a := range wakeRelinkArgs(name, oldCreated, newCreated, rows, links) {
			if wakeTmuxRun(a) != nil {
				failed++
			}
		}
		failed += relinkSleepRecords(sleepDirFn(), name, oldCreated, newCreated)
		if failed > 0 {
			noun := "waiters"
			if failed == 1 {
				noun = "waiter"
			}
			problems = append(problems, fmt.Sprintf("%d %s not relinked", failed, noun))
		}
		if p := relinkWakeChildren(name, oldCreated, newCreated, rows); p != "" {
			problems = append(problems, p)
		}
		removeSleepRecord(sleepDirFn(), name)
		if len(problems) > 0 {
			woke.err, woke.live = errors.New("woke, but "+strings.Join(problems, "; ")), true
		}
		return woke
	}
}

// relinkWakeChildren runs wakeChildRelinkArgs, returning "" or what failed.
// A child left unrelinked only shows as a root.
func relinkWakeChildren(name, oldCreated, newCreated string, rows []fleetRow) string {
	failed := 0
	for _, a := range wakeChildRelinkArgs(name, oldCreated, newCreated, rows) {
		if wakeTmuxRun(a) != nil {
			failed++
		}
	}
	switch {
	case failed == 1:
		return "1 child not relinked"
	case failed > 1:
		return fmt.Sprintf("%d children not relinked", failed)
	}
	return ""
}
