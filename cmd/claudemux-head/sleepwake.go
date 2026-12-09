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
)

// swWokeMsg reports a wake. err set means it did not wake unless live is
// also set: then the session is up and only a follow-up (the defer mark)
// failed, so the lobby still does what then says.
type swWokeMsg struct {
	name    string
	then    wakeThen
	note    string
	blocker string // the record's DeferOn, for pendingWake
	err     error
	live    bool
}

// pendingWake is a woken session's note, held until its prompt can take it.
type pendingWake struct {
	note, blocker string
	nudge         bool
	since         time.Time
}

// pendingWakeMaxAge is how long a held note waits for its session before the
// lobby gives up and says so. The session is still deferred then, so nothing
// is lost silently.
const pendingWakeMaxAge = 2 * time.Minute

// wakeListFormat is one listing of the fleet plus each session's defer mark:
// enough to find the woken session's new stamp, check its blocker is live,
// and find the sessions linked to it.
var wakeListFormat = fleetFormat + "\t" + deferMarkFormat()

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
		cmd := exec.CommandContext(ctx, "claudemux", args...)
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
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "tmux", args...).Output()
		return string(out), err
	}
	wakeTmuxRun = func(args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := exec.CommandContext(ctx, "tmux", args...).Run()
		noteTmuxWrite()
		return err
	}
	// swReadDeferLink reads a live session's current defer link, for a
	// lobby `S` that rewords a linked blocker (the lobby's rows don't carry
	// the link).
	swReadDeferLink = func(target string) deferLink {
		out, err := wakeTmuxOut("display-message", "-p", "-t", target, deferMarkFormat())
		if err != nil {
			return deferLink{}
		}
		return parseDeferMark(out).Link
	}
)

// parseWakeListing splits a wakeListFormat listing into the fleet rows and
// the live links (by session name, only for deferred sessions with a link).
func parseWakeListing(out string) ([]fleetRow, map[string]deferLink) {
	var rows []fleetRow
	links := map[string]deferLink{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 10 {
			continue
		}
		r := parseFleet(strings.Join(f[:5], "\t"))
		if len(r) != 1 {
			continue
		}
		rows = append(rows, r[0])
		if mark := parseDeferMark(strings.Join(f[5:], "\t")); isDeferValue(mark.Raw) && mark.Link.On != "" {
			links[r[0].Name] = mark.Link
		}
	}
	return rows, links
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
// one. Best-effort: a record that fails to write keeps the old stamp and its
// blocker reads as gone later.
func relinkSleepRecords(dir, name, oldCreated, newCreated string) {
	if newCreated == "" || newCreated == "0" {
		return
	}
	for _, r := range readSleepRecords(dir) {
		if r.SessionName == name || r.DeferOn != name || r.DeferOnCreated != oldCreated {
			continue
		}
		r.DeferOnCreated = newCreated
		r.DeferOnSeen = false
		_ = writeSleepRecord(dir, r)
	}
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

// wakeCmd relaunches a sleeper and puts its defer back. A launch failure
// leaves the record alone. After the launch the session is live, so the
// record goes whatever else fails.
func wakeCmd(r sleepRecord, cfg ClaudeConfig, then wakeThen, note string) tea.Cmd {
	return func() tea.Msg {
		name := r.SessionName
		woke := swWokeMsg{name: name, then: then, note: note, blocker: r.DeferOn}
		args, err := restoreArgs(lostSession{loadedRecord: loadedRecord{Rec: r.sessionRecord}}, cfg, wakeDirExists)
		if err == nil {
			err = wakeLaunch(args)
		}
		if err != nil {
			woke.err = err
			return woke
		}
		defer removeSleepRecord(sleepDirFn(), name)
		out, listErr := wakeTmuxOut("list-sessions", "-F", wakeListFormat)
		rows, links := parseWakeListing(out)
		newCreated := ""
		link := deferLink{}
		for _, row := range rows {
			if row.Name == name {
				newCreated = row.Created
			}
			if row.Name == r.DeferOn && row.Created == r.DeferOnCreated {
				link = deferLink{On: r.DeferOn, Created: r.DeferOnCreated}
			}
		}
		value := deferOnValue
		if r.DeferWait {
			value = deferWaitValue
		}
		if err := wakeTmuxRun(wakeMarkArgs(name+":", value, r.DeferReason, link, r.DeferOnSeen)); err != nil {
			woke.err, woke.live = fmt.Errorf("woke, but defer not reapplied: %w", err), true
			return woke
		}
		if listErr != nil {
			return woke
		}
		oldCreated := strconv.FormatInt(r.Created, 10)
		for _, a := range wakeRelinkArgs(name, oldCreated, newCreated, rows, links) {
			_ = wakeTmuxRun(a)
		}
		relinkSleepRecords(sleepDirFn(), name, oldCreated, newCreated)
		return woke
	}
}
