package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// A permission dialog ("Do you want to proceed?") blocks the session on the
// human exactly as an AskUserQuestion does, but the transcript shows it the
// opposite way round: the tool_use is already flushed, so classifyState reads
// "Tool: X" for as long as the dialog sits there — a session that looks busy
// and is in fact waiting for a keypress.
//
// Two signals together say otherwise, and neither is enough alone:
//
//   - the ask hook (hookrun.go) writes a marker at PermissionRequest, the one
//     hook that fires when a dialog is about to open. But no hook fires when
//     it is ANSWERED: an approved tool just starts running, and its
//     PostToolUse arrives only when it finishes. On the marker alone an
//     approved ten-minute build would read as waiting for all ten minutes,
//     and the conductor would escort the human into a session that is working.
//   - the claude pane shows the dialog. But scraping it on every poll of every
//     tool call would cost a tmux spawn a second per session, and a pane can
//     show those words for other reasons.
//
// So the marker says when to look, and the pane says whether it is still true.

// permitMarker is one PermissionRequest as the hook recorded it. At is the
// marker file's mtime and doubles as the dialog's identity: every request
// restamps the file, so two dialogs never share one.
type permitMarker struct {
	At   time.Time
	Tool string
}

// readPermitMarker returns the permission marker for sessionID, zero when
// there is none. A marker whose body does not parse still counts — the instant
// is the signal, the tool name is decoration.
func readPermitMarker(dir, sessionID string) permitMarker {
	// The id comes from a hook payload by way of the pane map: never a
	// path that could leave dir.
	if dir == "" || !safeSessionFilename(sessionID) {
		return permitMarker{}
	}
	path := filepath.Join(dir, sessionID+".permit.json")
	fi, err := os.Stat(path)
	if err != nil {
		return permitMarker{}
	}
	mk := permitMarker{At: fi.ModTime()}
	if data, err := os.ReadFile(path); err == nil {
		var body struct {
			Tool string `json:"tool_name"`
		}
		if json.Unmarshal(data, &body) == nil {
			mk.Tool = body.Tool
		}
	}
	return mk
}

// permitProbeWindow is how long a marker is probed for a dialog that has not
// shown up. The hook runs before the dialog renders — and alongside every
// other PermissionRequest hook the user has, any of which may answer in the
// dialog's place — so the first captures can honestly miss it.
const permitProbeWindow = 30 * time.Second

// While a dialog stays up it is captured every permitProbeWhileUp, and once it
// has been up for permitProbeSlowAfter every permitProbeSlow: a dialog left
// for lunch need not cost a tmux capture a second. A transcript that moves
// brings the next capture forward (see transcriptMoved), so a denial, or an
// approved tool that finishes, is noticed at the next tick.
const (
	permitProbeWhileUp   = 3 * time.Second
	permitProbeSlowAfter = 3 * time.Minute
	permitProbeSlow      = 15 * time.Second
)

// permitDialogTailLines is how many non-blank lines at the bottom of the pane
// are searched for the dialog's footer. The footer is the dialog's last line;
// the slack is for a statusline or a wrapped hint below it.
const permitDialogTailLines = 6

// permitPlanTailLines is the same window for the plan-approval dialog, with
// room for its choices to wrap. Its blank filler rows are not counted.
const permitPlanTailLines = 10

// permitPlanQuestion ends the plan-approval dialog's question line.
const permitPlanQuestion = "Would you like to proceed?"

// permissionDialogUp reports whether a capture of the claude pane ends in a
// permission dialog. Bash, Edit and MCP dialogs close with an "Esc to cancel"
// footer where the prompt box would otherwise be; the plan-approval dialog
// has no such footer and is recognised by its question line with a numbered
// block starting at "1." directly under it. The row labels are not matched:
// row 1 depends on the account and mode. Only the tail counts: the same words
// further up are conversation, not a dialog.
func permissionDialogUp(capture string) bool {
	lines := strings.Split(capture, "\n")
	seen := 0
	below := "" // the nearest non-blank line under the current one
	for i := len(lines) - 1; i >= 0 && seen < permitPlanTailLines; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		seen++
		if seen <= permitDialogTailLines && strings.Contains(strings.ToLower(line), "esc to cancel") {
			return true
		}
		if strings.HasSuffix(line, permitPlanQuestion) {
			row := strings.TrimSpace(strings.TrimPrefix(below, "\u276f"))
			if strings.HasPrefix(row, "1. ") {
				return true
			}
		}
		below = line
	}
	return false
}

// permitWatch remembers what the pane has shown for the current marker.
type permitWatch struct {
	mark    time.Time // the marker being watched, by its mtime
	since   time.Time // when this process first saw mark
	seen    bool      // the dialog has been on screen for mark
	gone    bool      // ...and has since left: answered, one way or the other
	probing bool      // a capture is in flight
	nextAt  time.Time // while seen: when the next capture is due
	last    time.Time // the transcript's newest record at the last transcriptMoved
}

// track rebinds the watch when the marker changed. since is this process's
// clock, not the marker's: a head that starts while a dialog has been up for
// hours must still look for it.
func (w *permitWatch) track(mk permitMarker, now time.Time) {
	if w.mark.Equal(mk.At) {
		return
	}
	*w = permitWatch{mark: mk.At, since: now, probing: w.probing, last: w.last}
}

// transcriptMoved brings the next capture forward when the transcript's newest
// record is not the one seen last time.
func (w *permitWatch) transcriptMoved(last time.Time) {
	if !w.last.Equal(last) {
		w.last, w.nextAt = last, time.Time{}
	}
}

// probeDue reports whether the pane should be captured for mk now. A dialog
// that is up is probed for as long as it stays — that is how its answer is
// noticed — at the intervals above. One that never appeared is dropped after
// permitProbeWindow, and one that was answered is not probed again. A true
// answer schedules the next capture, so ask only when one will be sent.
func (w *permitWatch) probeDue(mk permitMarker, pane string, now time.Time) bool {
	if mk.At.IsZero() || pane == "" {
		return false
	}
	w.track(mk, now)
	if w.probing || w.gone {
		return false
	}
	if !w.seen {
		return now.Sub(w.since) < permitProbeWindow
	}
	if now.Before(w.nextAt) {
		return false
	}
	every := permitProbeWhileUp
	if now.Sub(w.since) >= permitProbeSlowAfter {
		every = permitProbeSlow
	}
	w.nextAt = now.Add(every)
	return true
}

// observe records one capture's verdict for the marker stamped at. ok=false is
// a capture that failed and says nothing. A miss retires the marker only once
// the dialog has been seen — before that it may simply not have rendered yet.
func (w *permitWatch) observe(at time.Time, up, ok bool) {
	w.probing = false
	if !ok || !w.mark.Equal(at) {
		return
	}
	if up {
		w.seen = true
		return
	}
	if w.seen {
		w.gone = true
	}
}

// confirmed reports whether mk's dialog is on screen as of the last capture.
func (w *permitWatch) confirmed(mk permitMarker) bool {
	return !mk.At.IsZero() && w.mark.Equal(mk.At) && w.seen && !w.gone
}

// permitOverride upgrades s to Awaiting when mk's dialog is confirmed on
// screen. Tool is the usual verdict underneath it; Idle, Thinking and the
// background kinds cover a dialog raised before the tool_use flushed or by a
// background agent between turns. Asking, Error, Compacting and Starting are
// more specific truths and stay.
func permitOverride(s State, mk permitMarker, confirmed bool) State {
	if mk.At.IsZero() || !confirmed {
		return s
	}
	switch s.Kind {
	case StateTool, StateIdle, StateThinking, StateBackground, StateUnsure:
	default:
		return s
	}
	return State{Kind: StateAwaiting, ToolName: mk.Tool, Since: mk.At, Anchored: true}
}

// permitProbeMsg is one capture's verdict, tagged with the marker it was taken
// for so a late answer cannot be applied to the next dialog.
type permitProbeMsg struct {
	at time.Time
	up bool
	ok bool
}

// permitProbeCmd captures the claude pane and reports whether a permission
// dialog is at the bottom of it. Hard deadline, like every other tmux call the
// head makes: a wedged tmux must never block the TUI.
func permitProbeCmd(pane string, at time.Time) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
		defer cancel()
		out, err := swTmux(ctx, "capture-pane", "-p", "-t", pane)
		if err != nil {
			return permitProbeMsg{at: at}
		}
		return permitProbeMsg{at: at, up: permissionDialogUp(out), ok: true}
	}
}

// The permit marker is not always there to say when to look. The hook may
// never fire for a dialog (Claude Code does not document PermissionRequest for
// a background subagent's dialog, or for its sensitive-file safety check), and
// a marker can be lost. A dialog from a subagent then sits under a row that
// reads Thinking, Tool or Background for as long as nobody looks at the pane:
// CRM-888 sat for fifteen hours like that.
//
// What every such session has in common is a transcript that has stopped
// moving while the state says work is happening. quietWatch probes the pane
// only then (and an Idle session that accountSuspect flags — see quietArmed),
// backing off while nothing is found, so a session that is busy and writing
// costs nothing, and a quiet one costs one capture every few minutes.

// quietAfter is how long the transcript must be still before the pane is
// looked at. Long enough that a session streaming a reply is never probed.
const quietAfter = 30 * time.Second

// quietProbeFirst is the interval after the first miss; it doubles on each
// miss up to quietProbeMax.
const (
	quietProbeFirst = 15 * time.Second
	quietProbeMax   = 2 * time.Minute
)

// quietProbeWhileUp is the interval while a dialog is on screen, so its answer
// is noticed quickly.
const quietProbeWhileUp = 3 * time.Second

// quietProbeMaxFails is the number of consecutive failed captures, while a
// dialog is up, at which the watch stops asserting it. A blank capture counts
// as a failed one (see quietProbeCmd). A capture that fails
// says nothing, and one blip must not flicker the state; but a pane that stays
// unreadable (the human picked "Exit Claude Code" and it died) is not showing
// a dialog to anyone.
const quietProbeMaxFails = 3

// quietWatch remembers what the pane has shown since the transcript last
// moved. anchor is the newest transcript timestamp; when it changes the watch
// starts over, since a moving transcript means the session is not blocked.
// The account dialog is the exception (see rebind): bookkeeping records land
// under it, so there a moved anchor only brings the next capture forward.
type quietWatch struct {
	anchor   time.Time
	nextAt   time.Time // when the next capture is due; zero with an anchor set means at once
	interval time.Duration
	up       bool        // a dialog was on screen at the last capture
	dialog   quietDialog // which one, while up
	upSince  time.Time   // when this process first saw the current dialog
	fails    int         // captures that failed in a row while up
	probing  bool
}

// quietBusy reports whether s is a state that a hidden dialog would masquerade
// as: one the switchboard shows as working. Idle, Asking and Awaiting already
// point the human at the session.
func quietBusy(s State) bool {
	switch s.Kind {
	case StateTool, StateThinking, StateBackground, StateUnsure:
		return true
	}
	return false
}

// quietArmed reports whether the quiet watch should look at the pane at all:
// for every busy state, and for an Idle one only when accountSuspect finds the
// account dialog's trail in the transcript: a queued prompt that never
// started, or the account-changed notice. Idle is otherwise left alone, so the
// switchboard's waiting sessions cost no captures.
func quietArmed(s State, events []Event) bool {
	return quietBusy(s) || (s.Kind == StateIdle && accountSuspect(events))
}

// rebind restarts the watch when the session stopped being armed or the
// transcript moved.
//
// With the account dialog up, a moved transcript does not restart it. Nothing
// in the conversation moves under that dialog, but bookkeeping records still
// land (a task notification's enqueue, say), and starting over on each would
// drop Blocked for quietAfter and then flag it again as a new sighting. The
// watch keeps the dialog and when it was first seen, adopts the new anchor and
// makes the next capture due at once: if the record was a turn resuming, that
// capture finds no dialog and clears it. A capture already in flight carries
// the old anchor: observe takes from it only that the dialog has gone, and
// otherwise the next tick sends another.
func (w *quietWatch) rebind(armed bool, last time.Time) {
	if !armed || last.IsZero() {
		*w = quietWatch{probing: w.probing}
		return
	}
	if w.anchor.Equal(last) {
		return
	}
	if w.up && w.dialog == quietAccountDialog {
		w.anchor, w.nextAt = last, time.Time{}
		return
	}
	*w = quietWatch{anchor: last, nextAt: last.Add(quietAfter), probing: w.probing}
}

// probeDue reports whether the pane should be captured now.
func (w *quietWatch) probeDue(armed bool, last time.Time, pane string, now time.Time) bool {
	w.rebind(armed, last)
	if pane == "" || w.anchor.IsZero() || w.probing {
		return false
	}
	return !now.Before(w.nextAt)
}

// observe records one capture taken for anchor. A capture for an anchor the
// watch has since moved past is discarded, with one exception: while the
// account dialog is up, one that found no dialog clears it. It was taken after
// the dialog was last seen, and a resumed turn moves the anchor on every
// record, so a capture for the current anchor might not arrive until the turn
// ends. A failed capture keeps the current interval (quietProbeFirst when
// there is none yet) and a dialog that was up, until quietProbeMaxFails in a
// row drop the dialog and put the watch back on quietProbeFirst, to be found
// again if the pane comes back with it.
func (w *quietWatch) observe(anchor time.Time, dialog quietDialog, ok bool, now time.Time) {
	w.probing = false
	if !w.anchor.Equal(anchor) {
		gone := ok && dialog == quietNoDialog
		if !gone || !w.up || w.dialog != quietAccountDialog {
			return
		}
	}
	switch {
	case !ok:
		if !w.up {
			break
		}
		if w.fails++; w.fails >= quietProbeMaxFails {
			teardownLogf("quiet watch: dropping dialog=%s seen since %s: %d captures failed in a row",
				w.dialog, w.upSince.Format(time.RFC3339), w.fails)
			w.up, w.dialog, w.upSince, w.fails = false, quietNoDialog, time.Time{}, 0
			w.interval = quietProbeFirst
		}
	case dialog != quietNoDialog:
		if !w.up || w.dialog != dialog {
			w.upSince = now
		}
		w.up, w.dialog, w.fails = true, dialog, 0
		w.interval = quietProbeWhileUp
	default:
		w.up, w.dialog, w.fails = false, quietNoDialog, 0
		switch {
		case w.interval < quietProbeFirst:
			w.interval = quietProbeFirst
		case w.interval < quietProbeMax:
			w.interval = min(2*w.interval, quietProbeMax)
		}
	}
	if w.interval == 0 {
		w.interval = quietProbeFirst
	}
	w.nextAt = now.Add(w.interval)
}

// quietOverride upgrades a busy state to Awaiting while the quiet watch has a
// permission dialog on screen, and to Blocked while it has the account
// dialog. The account dialog upgrades Idle too: the watch only probes an Idle
// session that accountSuspect armed, and Idle would invite typing at a prompt
// the dialog has replaced.
func quietOverride(s State, w quietWatch) State {
	if !w.up {
		return s
	}
	if w.dialog == quietAccountDialog && (quietBusy(s) || s.Kind == StateIdle) {
		return State{Kind: StateBlocked, ToolName: blockedAccount, Since: w.upSince, Anchored: true}
	}
	if w.dialog != quietPermissionDialog || !quietBusy(s) {
		return s
	}
	name := ""
	if s.Kind == StateTool {
		name = s.ToolName
	}
	return State{Kind: StateAwaiting, ToolName: name, Since: w.upSince, Anchored: true}
}

// lastEventTime is the newest parseable timestamp in events, bookkeeping
// records included: any write means the session is not stuck.
func lastEventTime(events []Event) time.Time {
	var last time.Time
	for i := len(events) - 1; i >= 0 && i >= len(events)-50; i-- {
		if t := parseTimestamp(events[i].Timestamp); t.After(last) {
			last = t
		}
	}
	return last
}

// quietProbeMsg is one quiet-watch capture, tagged with the anchor it was
// taken for. err is why the capture failed, when ok is false; it is carried
// for tests and diagnostics only. Update reads ok and never err.
type quietProbeMsg struct {
	anchor time.Time
	dialog quietDialog
	ok     bool
	err    error
}

// quietProbeLogEvery is the least time between two logged capture failures
// in one run of failures. A dead pane fails every capture (one per
// quietProbeWhileUp while a dialog is up, one per quietProbeFirst once the
// watch has dropped it) and would otherwise write a line for each.
const quietProbeLogEvery = time.Minute

// quietProbeLog rate-limits the quiet watch's capture-failure log: the first
// failure of a run is logged, then one per quietProbeLogEvery carrying the
// count that went unlogged, and a success starts a new run. It is locked
// because the captures run off the Update loop.
type quietProbeLog struct {
	mu      sync.Mutex
	last    time.Time // when a failure was last logged; zero when the run is over
	skipped int       // failures since then that were not logged
}

// failed records one failed capture and reports whether to log it, and how
// many earlier ones went unlogged.
func (l *quietProbeLog) failed(now time.Time) (log bool, skipped int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.last.IsZero() && now.Sub(l.last) < quietProbeLogEvery {
		l.skipped++
		return false, 0
	}
	skipped = l.skipped
	l.last, l.skipped = now, 0
	return true, skipped
}

// succeeded ends the run, so the next failure is logged at once.
func (l *quietProbeLog) succeeded() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last, l.skipped = time.Time{}, 0
}

// quietCaptureLog is the head's one quiet watch's log limiter.
var quietCaptureLog quietProbeLog

// quietProbeCmd captures the claude pane for the quiet watch. A blank capture
// (paneBlank) is reported as a failed one, with errPaneBlank: it does not show
// that a dialog has gone.
func quietProbeCmd(pane string, anchor time.Time) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
		defer cancel()
		out, err := swTmux(ctx, "capture-pane", "-p", "-t", pane)
		if err == nil && paneBlank(out) {
			err = errPaneBlank
		}
		if err != nil {
			if log, skipped := quietCaptureLog.failed(time.Now()); log {
				teardownLogf("quiet watch: capture pane=%s failed (%d more since the last line): %v", pane, skipped, err)
			}
			return quietProbeMsg{anchor: anchor, err: err}
		}
		quietCaptureLog.succeeded()
		return quietProbeMsg{anchor: anchor, dialog: quietDialogOn(out), ok: true}
	}
}
