package main

import (
	"strings"
)

// When the account a session was started under is no longer the one logged in
// on the machine, Claude Code stops the session's next turn behind a dialog:
//
//	This session belongs to another account
//	Started as    someone@example.co.uk (…)
//	Logged in as  someone@example.com
//	❯ Exit Claude Code
//	  Change login
//	  Copy to someone@example.com and continue
//	  Continue, and don't ask again for … → …
//	Enter to confirm · Esc to exit
//
// No hook fires for it and nothing is written to the transcript, so the head
// went on reading the turn that was about to start: Thinking (for hours) when
// a user record was the newest turn, Idle when a queued prompt or task
// notification was still waiting in the queue. Either way the session is
// blocked on the human, and the dialog refuses typed text — and its Esc exits
// Claude Code — so nothing may type into it on the human's behalf.
//
// The pane is the only place the dialog shows, so the quiet watch reads it
// (permit.go). A busy session is already probed once its transcript goes
// quiet; an Idle one is probed only when accountSuspect finds the trail the
// dialog leaves behind.

// blockedAccount is the reason StateBlocked carries for the account dialog,
// published as "Blocked:account".
const blockedAccount = "account"

// quietDialog is what a quiet-watch capture found at the bottom of the pane.
type quietDialog int

const (
	quietNoDialog quietDialog = iota
	quietPermissionDialog
	quietAccountDialog
)

// quietDialogOn classifies a capture of the claude pane for the quiet watch.
func quietDialogOn(capture string) quietDialog {
	switch {
	case accountDialogUp(capture):
		return quietAccountDialog
	case permissionDialogUp(capture):
		return quietPermissionDialog
	}
	return quietNoDialog
}

// accountDialogTailLines is how many non-blank lines at the bottom of the pane
// may hold the account dialog: its title, two account rows, four choices and
// the footer, with slack for a choice that wraps on a narrow pane and for a
// statusline or tmux border below it.
const accountDialogTailLines = 12

// accountDialogUp reports whether a capture of the claude pane ends in the
// account-mismatch dialog. Its footer reads "Esc to exit" (not the "Esc to
// cancel" every permission dialog closes with), the title starts "This session
// belongs to another" (followed by "account" or "organization"), and an
// account row or the "Change login" choice sits between them — the title
// alone could be someone quoting it in the conversation.
func accountDialogUp(capture string) bool {
	lines := strings.Split(capture, "\n")
	seen := 0
	footer, detail := false, false
	for i := len(lines) - 1; i >= 0 && seen < accountDialogTailLines; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		seen++
		if !footer {
			// The footer is the dialog's last line; only a statusline or a
			// border may sit under it.
			if seen <= permitDialogTailLines && strings.Contains(strings.ToLower(line), "esc to exit") {
				footer = true
			}
			continue
		}
		row := strings.TrimSpace(strings.TrimPrefix(line, "❯"))
		if strings.HasPrefix(row, "Started as") || row == "Change login" {
			detail = true
		}
		if strings.HasPrefix(line, "This session belongs to another") {
			return detail
		}
	}
	return false
}

// accountChangedNotice is the informational record Claude Code writes when
// Remote Control drops because the machine's login changed — written only with
// Remote Control on, but when it is, the earliest trace of the mismatch.
const accountChangedNotice = "account or organization changed"

// accountSuspect reports whether the transcript's tail looks like a turn the
// account dialog stopped: after the newest conversation event, either the
// queue holds something that was never dequeued — a prompt or a task
// notification Claude Code accepted and never started — or the "account or
// organization changed" notice was written. Either alone is cheap to read and
// rare on an Idle session; the pane decides whether the dialog is really up,
// and the quiet watch waits for quietAfter of stillness before looking, so a
// queue that is drained a moment later costs nothing.
func accountSuspect(events []Event) bool {
	start := 0
	for i := len(events) - 1; i >= 0; i-- {
		t := events[i].Type
		if (t == "user" || t == "assistant") && !events[i].IsCompactSummary {
			start = i + 1
			break
		}
	}
	queued := 0
	for _, e := range events[start:] {
		switch e.Type {
		case "queue-operation":
			switch e.QueueOp {
			case "enqueue":
				queued++
			case "dequeue", "remove":
				queued = max(queued-1, 0)
			case "popAll":
				queued = 0
			}
		case "system":
			if strings.Contains(e.RawLine, accountChangedNotice) {
				return true
			}
		}
	}
	return queued > 0
}

// publishedBlocked reports whether a published state (statePublishValue) is
// StateBlocked, and why.
func publishedBlocked(state string) (reason string, ok bool) {
	return strings.CutPrefix(state, "Blocked:")
}

// suggestWaiting reports whether the web remote should draft replies for a
// session in state: a waiting one, except a blocked one — no reply can be
// typed into its dialog, so a drafted chip would only cost a model call.
func suggestWaiting(state string) bool {
	if _, blocked := publishedBlocked(state); blocked {
		return false
	}
	return isWaiting(state)
}

// blockedWhy is the human wording for a blocked reason, for the messages that
// refuse to type into such a session.
func blockedWhy(reason string) string {
	if reason == blockedAccount {
		return "on Claude Code's account dialog"
	}
	return "blocked on a dialog"
}
