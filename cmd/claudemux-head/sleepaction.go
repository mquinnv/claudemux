package main

import (
	"context"
	"fmt"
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
)

// sleepRecordFor builds the record from the session's heartbeat plus what the
// caller knows of it. paneSessionID (from the hook's pane map) is fresher than
// the heartbeat's id, which lags up to a heartbeat behind a /clear.
func sleepRecordFor(hb sessionRecord, sess swSession, paneSessionID string, reason string, link deferLink, wait bool, now time.Time) sleepRecord {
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
	r.SleptAt = now.Unix()
	r.Created = sess.Created
	r.Color, r.Emoji, r.Model, r.Summary = sess.Color, sess.Emoji, sess.Model, sess.Summary
	r.Context = sess.Context
	return r
}

// sleepCmd writes the sleep record, drops the heartbeat record (so restore
// does not offer the session as crashed), then kills the tmux session. A
// failed write kills nothing: the session stays as it was.
func sleepCmd(rec sleepRecord, pane string) tea.Cmd {
	return func() tea.Msg {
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
// session's heartbeat record and pane map entry, then sleeps it. A session
// with no session id yet cannot be resumed later, so it is refused.
func sleepSessionCmd(sess swSession, reason string, link deferLink, wait bool) tea.Cmd {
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
		if hb.SessionID == "" && paneID == "" {
			return sleepFailedMsg{name: sess.Name, err: fmt.Errorf("no session record yet, try again in 30s")}
		}
		rec := sleepRecordFor(hb, sess, paneID, reason, link, wait, sleepNowFn())
		pane := sess.ClaudePane
		if pane == "" {
			pane = sess.HeadPane
		}
		return sleepCmd(rec, pane)()
	}
}

// sleepHeadCmd is the head's own sleep. The head's heartbeat lacks the tmux
// session's name, launch dir and creation time, so they are read here, off the
// Update loop, before handing over to sleepCmd. The project color is resolved
// from workDir the same way publishColorCmd does.
func sleepHeadCmd(rec sleepRecord, pane, workDir string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), sleepTmuxTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", pane,
			"#{session_name}\t#{session_path}\t#{"+parentOption+"}\t#{"+accountOption+"}\t#{session_created}").Output()
		if err != nil {
			return sleepFailedMsg{name: rec.SessionName, err: fmt.Errorf("tmux: %w", err)}
		}
		line := strings.TrimRight(string(out), "\n")
		sr, ok := mergeTmuxRecord(rec.sessionRecord, line)
		if !ok {
			return sleepFailedMsg{name: rec.SessionName, err: fmt.Errorf("cannot read the tmux session")}
		}
		rec.sessionRecord = sr
		if i := strings.LastIndex(line, "\t"); i >= 0 {
			if c, err := strconv.ParseInt(strings.TrimSpace(line[i+1:]), 10, 64); err == nil {
				rec.Created = c
			}
		}
		if workDir != "" {
			rec.Color, _ = projectStyleFor(ctx, workDir)
		}
		return sleepCmd(rec, pane)()
	}
}
