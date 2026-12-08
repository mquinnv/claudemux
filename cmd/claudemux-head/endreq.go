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

// End requests: the phone remote (a different process from every head) asks a
// session to wind itself down by writing one session-scoped tmux option, which
// the head reads through the shared snapshot poll like its defer mark. The
// remote cannot do the teardown itself: only the head knows whether claude is
// resting, whether unpushed work is being asked about, and how to /exit
// cleanly, so the request carries intent and the head decides.
//
// Session-scoped (set with -t, never -g), unlike the fleet-wide conduct
// request: the target is one session, and a global option would be read by
// every head at once.
const endRequestOption = "@claudemux_end_request"

// endVerb is what a request asks for. end is the polite path and only acts
// once the head's own teardown has reached ready; force skips the wrap-up and
// commits to /exit from a resting session, which is how a blocked wrap-up
// asking about unpushed work gets overridden from the phone. Both go through
// remoteExitCmd: an Esc first when a dialog is up (only force can commit over
// one), then a check of the screen, then /exit.
type endVerb string

const (
	endVerbEnd   endVerb = "end"
	endVerbForce endVerb = "force"
)

// endRequestMaxAge bounds how long a written request stays live. The head
// polls about once a second, so anything older is a request nobody is waiting
// on — most importantly a leftover from before a head restart, which must never
// end a session the user has since resumed. It stays under the page's 25s
// "did not end" follow-up (END_FOLLOWUP_MS), so no commit can start after
// the page has already said the session stayed up.
const endRequestMaxAge = 20 * time.Second

// endRequestValue is "<verb> <unix-nanos>". Nanoseconds because the value is
// also the head's already-handled marker: two taps inside one second must not
// collapse into one token and swallow the second.
func endRequestValue(verb endVerb, now time.Time) string {
	return fmt.Sprintf("%s %d", verb, now.UnixNano())
}

// parseEndRequest decodes a published value. ok=false for absent, malformed or
// an unknown verb: a request this head cannot name must not be guessed at, and
// this one ends sessions, so an unknown verb is dropped rather than acted on.
func parseEndRequest(v string) (verb endVerb, at time.Time, ok bool) {
	fields := strings.Fields(v)
	if len(fields) != 2 {
		return "", time.Time{}, false
	}
	verb = endVerb(fields[0])
	if verb != endVerbEnd && verb != endVerbForce {
		return "", time.Time{}, false
	}
	ns, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	return verb, time.Unix(0, ns), true
}

// endRequestArgs is the tmux argv writing a request to the session that owns
// pane (the web remote passes the target's head pane, or its claude pane when
// it has no head). The same invocation first unsets any earlier verdict
// (endResultOption), so a result an older request left is never read as this
// one's. ok=false without a pane: a target-less set-option would land on
// whatever session tmux guesses, and this one ends sessions.
func endRequestArgs(pane string, verb endVerb, now time.Time) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	return []string{
		"set-option", "-t", pane, "-u", endResultOption, ";",
		"set-option", "-t", pane, endRequestOption, endRequestValue(verb, now),
	}, true
}

// endRequestClearArgs is the tmux argv consuming a request, so a handled (or
// refused) one is not re-read on the next poll or after a head restart.
func endRequestClearArgs(pane string) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	return []string{"set-option", "-t", pane, "-u", endRequestOption}, true
}

// endRequestClearCmd consumes the request in tmux: fire-and-forget under the
// usual tmux deadline. A failed unset is logged and otherwise safe: endRequestSeen
// already stops this head re-judging the value, and a later head refuses it
// as older than its own start. nil outside tmux.
func endRequestClearCmd(pane string) tea.Cmd {
	args, ok := endRequestClearArgs(pane)
	if !ok {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		defer cancel()
		if err := exec.CommandContext(ctx, "tmux", args...).Run(); err != nil {
			teardownLogf("remote end: unsetting the request failed (endRequestSeen still holds it): %v", err)
		}
		return nil
	}
}

// endResultOption is the head's verdict on a remote end request it did not
// carry through, published back for the phone: "<request-unix-nanos>
// <refused|failed> <reason words>". The nanos are the request's own stamp,
// which handleEnd also returned to the page, so the page can tell its
// request's verdict from an older one. refused: the head declined the request
// as it stood. failed: it committed, and the exit then aborted (the screen
// check refused, /exit could not be typed, or claude did not exit in time).
// Nothing is written on success, since the session is then gone, nor for a
// request the head cannot read or one outside endRequestMaxAge, which nobody
// is waiting on. Session-scoped like the request; handleEnd's next write
// unsets it.
const endResultOption = "@claudemux_end_result"

// endVerdict is the second word of an endResultOption value.
type endVerdict string

const (
	endVerdictRefused endVerdict = "refused"
	endVerdictFailed  endVerdict = "failed"
)

// endResultValue builds an endResultOption value. The reason is folded to
// single-spaced words (no tabs or newlines: the lobby's session listing is
// tab-separated) and is never empty.
func endResultValue(at time.Time, verdict endVerdict, reason string) string {
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" {
		reason = "no reason given"
	}
	return fmt.Sprintf("%d %s %s", at.UnixNano(), verdict, reason)
}

// parseEndResult decodes an endResultOption value; ok=false for absent or
// malformed. at is the request's nanos as written, kept a string so the page
// compares it with what handleEnd returned without a float64 round trip.
func parseEndResult(v string) (at string, verdict endVerdict, reason string, ok bool) {
	fields := strings.Fields(v)
	if len(fields) < 3 {
		return "", "", "", false
	}
	if _, err := strconv.ParseInt(fields[0], 10, 64); err != nil {
		return "", "", "", false
	}
	verdict = endVerdict(fields[1])
	if verdict != endVerdictRefused && verdict != endVerdictFailed {
		return "", "", "", false
	}
	return fields[0], verdict, strings.Join(fields[2:], " "), true
}

// endResultArgs is the tmux argv publishing value on pane's session.
func endResultArgs(pane, value string) ([]string, bool) {
	if pane == "" || value == "" {
		return nil, false
	}
	return []string{"set-option", "-t", pane, endResultOption, value}, true
}

// endResultCmd publishes one verdict, fire-and-forget under the usual tmux
// deadline. A failed write leaves the phone with its own backstop ("did not
// end; check its status pane"), so it is logged, not retried. nil outside
// tmux.
func endResultCmd(pane, value string) tea.Cmd {
	args, ok := endResultArgs(pane, value)
	if !ok {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		defer cancel()
		if err := exec.CommandContext(ctx, "tmux", args...).Run(); err != nil {
			teardownLogf("remote end: publishing result %q failed: %v", value, err)
		}
		return nil
	}
}

// publishEndResult queues a verdict for Update to write (see its endResults
// flush), so the paths that reach one (handleEndRequest's refusals, and
// abortTeardown, which returns no cmd) need not thread a cmd through.
func (m model) publishEndResult(at time.Time, verdict endVerdict, reason string) model {
	m.endResults = append(append([]string(nil), m.endResults...), endResultValue(at, verdict, reason))
	return m
}

// remoteEndAllowed is the `end` state gate the head (handleEndRequest), the
// server (handleEnd, over publishedStateKind) and the page (endMode's
// waiting && !dialog, pinned by TestRemotePageEndButton) all apply: only a
// claude at rest at its prompt. Unlike force, end never dismisses a dialog,
// and Error, Background and Unsure are not rest: the polite verb carries no
// authority to override anything.
func remoteEndAllowed(kind StateKind) bool {
	return kind == StateIdle
}

// remoteForceAllowed is the one force gate the head (handleEndRequest), the
// server (handleEnd, over publishedStateKind) and the page (FORCE_RESTING,
// pinned by TestRemotePageEndButton) all apply. Mid-turn is refused because
// /exit would be typed into a running turn. Starting (StateWaiting: no
// transcript yet) is refused too: claude's startup dialogs (folder trust,
// .mcp.json server approval) sit on that screen, and /exit's Enter would
// confirm the highlighted consent.
func remoteForceAllowed(kind StateKind) bool {
	return teardownTurnEnded(kind) && kind != StateWaiting
}

// remoteExitDismissArgs is what must reach pane before a remote force types
// /exit: one Escape when claude is stopped on a dialog (a permission prompt
// or a question), nothing otherwise. teardownSendCmd's C-u, "/exit", Enter
// typed into an open dialog would have the Enter confirm whatever option is
// highlighted (approving a tool call, picking "discard"), unseen by the
// person on the phone. With no dialog open an Escape is not harmless: a
// second one at an empty prompt opens claude's rewind menu, so it is sent
// only when the state says a dialog is up.
func remoteExitDismissArgs(pane string, kind StateKind) [][]string {
	if pane == "" || !teardownAwaitingAnswer(kind) {
		return nil
	}
	return [][]string{{"send-keys", "-t", pane, "Escape"}}
}

// remoteExitScreenNote judges a plain capture of the claude pane (and the
// capture's error) taken right before a remote /exit: "" when the screen
// shows no dialog and /exit may be typed, otherwise why nothing is typed.
// The state the commit was judged on is a poll old and the Esc may not have
// closed what it was sent to, so the screen itself is the last check: /exit's
// Enter into any dialog (a permission prompt, a question, a startup consent)
// would confirm whatever option is highlighted, unseen from the phone. Every
// doubt refuses: an unreadable or blank pane, and any dialog parsePaneDialog
// or permissionDialogUp sees, recognised or not.
func remoteExitScreenNote(capture string, err error) string {
	if err != nil || strings.TrimSpace(capture) == "" {
		return "couldn't read the screen"
	}
	if parsePaneDialog(capture).Kind != dialogNone || permissionDialogUp(capture) {
		return "a dialog is still open"
	}
	return ""
}

// remoteExitCmd is the remote paths' (end and force) /exit send. When the
// state says a dialog is open it is closed first and given
// remoteEscapeSettle (the web remote's own pause after closing a dialog
// before typing into the prompt it reveals) to go away. Then the pane is
// captured the way the remote reads dialogs and judged by
// remoteExitScreenNote; only a dialog-free screen gets sendPromptKeys' C-u,
// "/exit", Enter. kind is the state the commit was judged on. All of it runs
// inside the cmd, off the Update loop. Every failure's note is kept on the
// chip (keepNote) rather than read as "claude didn't exit", and reaches the
// phone as the abort's reason (see abortTeardown). The desk keys keep
// teardownSendCmd: someone at the pane can see the screen.
func remoteExitCmd(selfPane, paneDir string, kind StateKind) tea.Cmd {
	return func() tea.Msg {
		_, _, pane, ok := mappedTranscript(selfPane, paneDir)
		if !ok || pane == "" {
			teardownLogf("remote end: no claude pane to type /exit into (self=%s)", selfPane)
			return teardownSentMsg{note: "no claude pane", keepNote: true}
		}
		if dismiss := remoteExitDismissArgs(pane, kind); len(dismiss) > 0 {
			for _, args := range dismiss {
				ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
				err := exec.CommandContext(ctx, "tmux", args...).Run()
				cancel()
				if err != nil {
					// Typing /exit into a dialog that may still be open is the
					// hazard this exists to avoid, so a failed dismiss sends
					// nothing; the Exiting handler aborts the teardown on the note.
					teardownLogf("remote end: dismissing the dialog on %s failed: %v", pane, err)
					return teardownSentMsg{note: "dialog didn't close", keepNote: true}
				}
			}
			time.Sleep(remoteEscapeSettle)
		}
		capture, err := execRemoteTmux{}.capture(pane, false, 0)
		if note := remoteExitScreenNote(capture, err); note != "" {
			teardownLogf("remote end: screen check on %s refused: %s (capture err=%v)", pane, note, err)
			return teardownSentMsg{note: note, keepNote: true}
		}
		if err := sendPromptKeys(pane, "/exit"); err != nil {
			teardownLogf("remote end: typing /exit into %s failed: %v", pane, err)
			return teardownSentMsg{note: "couldn't type /exit", keepNote: true}
		}
		return teardownSentMsg{pane: pane}
	}
}

// handleEndRequest judges one poll's end request (raw, "" when none) and
// returns the cmds it needs: the unset that consumes it and, when it is acted
// on, the /exit. It commits through the same commitTeardownExitWith the keys
// reach, but with its own screen-checked send (remoteExitCmd) in place of the
// keys' teardownSendCmd; everything after that (the claudeGone probe, the
// kill, the closing publish of "exiting") is the existing teardown machinery.
// A commit records the request's stamp (endRemoteAt) so a later abort can be
// published back as a failed verdict; a refusal of a readable, in-window
// request publishes a refused one (see endResultOption).
//
// Every new non-empty value is consumed whether or not it is acted on,
// garbage included: this path ends sessions, so a mark the head cannot read,
// or one too old to be what anyone is waiting on, is dropped rather than left
// for a later phase or a later head to act on.
func (m model) handleEndRequest(raw string, now time.Time) (model, tea.Cmd) {
	if raw == "" || raw == m.endRequestSeen {
		return m, nil
	}
	m.endRequestSeen = raw
	consume := endRequestClearCmd(m.selfPane)
	verb, at, ok := parseEndRequest(raw)
	if !ok {
		teardownLogf("remote end: dropped unreadable request %q", raw)
		return m, consume
	}
	// Both directions: the remote and the head share a clock, so a request
	// stamped well in the future is as suspect as one well in the past.
	if age := now.Sub(at); age > endRequestMaxAge || age < -endRequestMaxAge {
		teardownLogf("remote end: dropped stale request %q age=%v", raw, age)
		return m, consume
	}
	if at.Before(m.startedAt) {
		// In window, so the phone may still be waiting: say why.
		teardownLogf("remote end: dropped request %q from before this head started at %v", raw, m.startedAt)
		return m.publishEndResult(at, endVerdictRefused, "its status pane restarted"), consume
	}
	if m.selfPane == "" || m.teardown == teardownExiting {
		// No verdict: without a pane there is nowhere to write one, and an
		// exiting session's own commit reports its outcome.
		teardownLogf("remote end: ignored %q phase=%v pane=%q", raw, m.teardown, m.selfPane)
		return m, consume
	}
	switch verb {
	case endVerbEnd:
		// The polite verb carries no authority of its own: it is the remote
		// pressing the final `x`, so it needs the same evidence the key does.
		if m.teardown != teardownReady {
			return m.refuseEndRequest("not ready", raw, at, now), consume
		}
		if reason := m.remoteStartingReason(); reason != "" {
			return m.refuseEndRequest(reason, raw, at, now), consume
		}
		// Stricter than the key: someone at the pane can see a dialog that
		// opened after the gate did; the phone cannot, and /exit's Enter
		// would answer it. Only a session genuinely at rest takes `end`.
		if !remoteEndAllowed(m.state.Kind) {
			return m.refuseEndRequest("claude is busy", raw, at, now), consume
		}
		teardownLogf("remote end: commit from ready jsonl=%s", m.jsonlPath)
		// The `c` ladder never crosses a teardown (claudeRestartKey); a commit
		// that did not come through the keys must disarm it, or a later `c`
		// would respawn claude mid-exit.
		m.claudeRestartArmed = false
		// remoteExitCmd, not the keys' send: it reads the screen before
		// typing, since a dialog may have opened since the last poll.
		var exit tea.Cmd
		m, exit = m.commitTeardownExitWith(now, remoteExitCmd(m.selfPane, m.paneDir, m.state.Kind))
		m.endRemoteAt = at
		return m, tea.Batch(consume, exit)
	case endVerbForce:
		// Mid-turn, /exit would be typed into a running turn; still starting,
		// it would answer a startup dialog (see remoteForceAllowed). A resting
		// session (idle, or stopped on a question such as a blocked wrap-up
		// asking about unpushed work) is exactly what force exists for.
		if reason := m.remoteStartingReason(); reason != "" {
			return m.refuseEndRequest(reason, raw, at, now), consume
		}
		if !remoteForceAllowed(m.state.Kind) {
			return m.refuseEndRequest("claude is busy", raw, at, now), consume
		}
		teardownLogf("direct-commit (remote) phase=%v jsonl=%s", m.teardown, m.jsonlPath)
		// The same clearing teardownDirectKey's arm does, for the same reason:
		// whatever the gate last read (blocked, its reason, auto) is stale the
		// moment the gate is skipped, and must not reach the chip.
		m.teardownBlocked = false
		m.teardownBlockReason = ""
		m.teardownAuto = false
		m.teardownNote = ""
		m.claudeRestartArmed = false // see the end case
		// A dialog open on the pane (the blocked wrap-up's question is the
		// common case) is closed before /exit is typed, and the screen is
		// checked before typing; see remoteExitCmd.
		var exit tea.Cmd
		m, exit = m.commitTeardownExitWith(now, remoteExitCmd(m.selfPane, m.paneDir, m.state.Kind))
		m.endRemoteAt = at
		return m, tea.Batch(consume, exit)
	}
	return m, consume
}

// remoteStartingReason is why the session counts as still starting for a
// remote end, "" when it does not. trustOverride publishes the folder-trust
// dialog as Awaiting, which the server lets force through; the head knows it
// is a startup consent that /exit's Enter would accept, and says so.
func (m model) remoteStartingReason() string {
	switch {
	case m.state.Kind == StateAwaiting && m.state.ToolName == trustToolName:
		return "the folder trust prompt is open"
	case m.state.Kind == StateWaiting:
		return "claude is still starting"
	}
	return ""
}

// refuseEndRequest leaves the teardown where it was, says why on the chip
// (for teardownNoteTTL, like an abort's reason) and publishes the same reason
// back to the phone as a refused verdict for the request stamped at.
func (m model) refuseEndRequest(reason, raw string, at, now time.Time) model {
	note := "remote end refused: " + reason
	teardownLogf("remote end: %s request=%q phase=%v state=%v jsonl=%s",
		note, raw, m.teardown, m.state.Kind, m.jsonlPath)
	m.teardownNote = note
	m.teardownNoteAt = now
	return m.publishEndResult(at, endVerdictRefused, reason)
}
