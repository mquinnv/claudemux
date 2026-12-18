package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Putting a session to sleep: a defer that also shuts the tmux session down.
// The record written by sleepCmd is all that is left of it, so the head, the
// lobby and the phone remote all funnel through here.
// See docs/superpowers/specs/2026-12-09-sleep-deferred-sessions-design.md.

// sleepFailedMsg reports a sleep that did not happen; nothing was killed.
type sleepFailedMsg struct {
	name string
	err  error
}

// sleptMsg reports a finished sleep. Only a caller that survives the kill
// (the lobby) ever sees it.
type sleptMsg struct{ name string }

// The kill and the lookups are variables so tests can swap them.
var (
	sleepKill        = killSessionCmd
	sleepDirFn       = sleepRecordDir
	heartbeatDirFn   = sessionRecordDir
	sleepNowFn       = time.Now
	sleepTmuxTimeout = 2 * time.Second
	headSleepCmd     = sleepHeadCmd
)

// sleepRecordFor builds the record from the session's heartbeat plus what the
// caller knows of it. paneSessionID (from the hook's pane map) is fresher than
// the heartbeat's id, which lags up to a heartbeat behind a /clear.
func sleepRecordFor(hb sessionRecord, sess swSession, paneSessionID string, reason string, link deferLink, ev deferEvent, wait bool, now time.Time) sleepRecord {
	r := sleepRecord{sessionRecord: hb}
	if paneSessionID != "" {
		r.SessionID = paneSessionID
	}
	r.SessionName = sess.Name
	r.Deferred = true
	r.DeferWait = wait
	r.DeferReason = sanitizeDeferReason(reason)
	r.DeferOn = link.On
	r.DeferOnCreated = link.Created
	// The caller's event wins over the heartbeat's, as the link does: a zero
	// ev clears it. A record never holds an event and a link at once.
	r.DeferEvent, r.DeferEventSince = ev.Name, ev.Since
	if ev.set() {
		r.DeferOn, r.DeferOnCreated = "", ""
	}
	r.SleptAt = now.Unix()
	r.Created = sess.Created
	r.ParentCreated = sess.ParentCreated
	r.Color, r.Emoji, r.Model, r.Summary = sess.Color, sess.Emoji, sess.Model, sess.Summary
	r.Context = sess.Context
	return r
}

// sleepCmd writes the sleep record, drops the heartbeat record (so restore
// does not offer the session as crashed), then kills the tmux session. A
// failed write kills nothing: the session stays as it was.
//
// A record already on disk for the name is never overwritten: that session
// is asleep (this one is a stale view of it, or a second sleep racing the
// first), and its record may be the only one that can wake it.
func sleepCmd(rec sleepRecord, pane string) tea.Cmd {
	return func() tea.Msg {
		if dir := sleepDirFn(); dir != "" {
			if _, err := os.Stat(sessionRecordFile(dir, rec.SessionName)); err == nil {
				return sleepFailedMsg{name: rec.SessionName, err: errors.New("already asleep")}
			}
		}
		if err := writeSleepRecord(sleepDirFn(), rec); err != nil {
			return sleepFailedMsg{name: rec.SessionName, err: err}
		}
		removeSessionRecord(heartbeatDirFn(), rec.SessionName)
		if kill := sleepKill(pane); kill != nil {
			kill()
		}
		return sleptMsg{name: rec.SessionName}
	}
}

// sleepSessionCmd is the lobby's and the phone's entry point: it finds the
// session's heartbeat record and pane map entry, then sleeps it. The wake
// resumes from the heartbeat's launch dir and session id, so a session whose
// heartbeat has not been written yet (or lacks either) is refused: a record
// built without them could never wake.
func sleepSessionCmd(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
	return func() tea.Msg {
		var hb sessionRecord
		for _, lr := range readSessionRecords(heartbeatDirFn()) {
			if lr.Rec.SessionName == sess.Name {
				hb = lr.Rec
				break
			}
		}
		paneID := ""
		if pm, ok := readPaneRecord(paneMapDir(), sess.ClaudePane); ok {
			paneID = pm.SessionID
		}
		if hb.SessionID == "" || hb.LaunchDir == "" {
			return sleepFailedMsg{name: sess.Name, err: fmt.Errorf("no session record yet, try again in 30s")}
		}
		rec := sleepRecordFor(hb, sess, paneID, reason, link, ev, wait, sleepNowFn())
		pane := sess.ClaudePane
		if pane == "" {
			pane = sess.HeadPane
		}
		return sleepCmd(rec, pane)()
	}
}

// mergeSleepTmux folds sleepHeadCmd's display-message output (writeRecordCmd's
// four fields plus a trailing #{session_created} and parent-created stamp)
// into r. The two stamps are split off first: parseSessionNamePath cuts its
// tail only once, so left on it they would corrupt the account. Each stamp is
// 0 when it did not parse (the parent one is empty for a session with no
// handoff link).
func mergeSleepTmux(r sessionRecord, out string) (sessionRecord, int64, int64, bool) {
	line := strings.TrimRight(out, "\n")
	j := strings.LastIndex(line, "\t")
	if j < 0 {
		return r, 0, 0, false
	}
	parentCreated, _ := strconv.ParseInt(strings.TrimSpace(line[j+1:]), 10, 64)
	line = line[:j]
	i := strings.LastIndex(line, "\t")
	if i < 0 {
		return r, 0, 0, false
	}
	created, _ := strconv.ParseInt(strings.TrimSpace(line[i+1:]), 10, 64)
	r, ok := mergeTmuxRecord(r, line[:i])
	return r, created, parentCreated, ok
}

// sleepLinkFor is the link a head sleep records. editValue is the mark `S`
// found ("" for `s`): like deferSubmitCmd, an edit keeps the current link
// unless the text names a new one.
func sleepLinkFor(editValue string, typed, current deferLink) deferLink {
	if editValue != "" && !typed.set() && current.set() {
		return current
	}
	return typed
}

// sleepHeadCmd is the head's own sleep. The head's heartbeat lacks the tmux
// session's name, launch dir and creation time, so they are read here, off the
// Update loop, before handing over to sleepCmd. The project color is resolved
// from workDir the same way publishColorCmd does.
func sleepHeadCmd(rec sleepRecord, pane, workDir string) tea.Cmd {
	return func() tea.Msg {
		// The wake resumes this id in this launch dir; without either the
		// record could never wake, so nothing is written or killed.
		if rec.SessionID == "" {
			return sleepFailedMsg{name: rec.SessionName, err: errors.New("no session id yet, try again in 30s")}
		}
		out, err := sleepHeadTmux(pane)
		if err != nil {
			return sleepFailedMsg{name: rec.SessionName, err: fmt.Errorf("tmux: %w", err)}
		}
		sr, created, parentCreated, ok := mergeSleepTmux(rec.sessionRecord, out)
		// An empty launch dir (#{session_path}) fails the parse too.
		if !ok {
			return sleepFailedMsg{name: rec.SessionName, err: fmt.Errorf("cannot read the tmux session")}
		}
		rec.sessionRecord = sr
		if created != 0 {
			rec.Created = created
		}
		if parentCreated != 0 {
			rec.ParentCreated = parentCreated
		}
		if workDir != "" {
			ctx, cancel := context.WithTimeout(context.Background(), sleepTmuxTimeout)
			defer cancel()
			rec.Color, _ = projectStyleFor(ctx, workDir)
		}
		return sleepCmd(rec, pane)()
	}
}

// sleepHeadTmux reads the head's tmux session fields for sleepHeadCmd: a
// variable so tests can swap the exec.
var sleepHeadTmux = func(pane string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sleepTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", pane,
		"#{session_name}\t#{session_path}\t#{"+parentOption+"}\t#{"+accountOption+"}\t#{session_created}\t#{"+parentCreatedOption+"}").Output()
	return string(out), err
}
