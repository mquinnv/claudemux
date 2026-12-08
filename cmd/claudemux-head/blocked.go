package main

import (
	"errors"
	"fmt"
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
// No hook fires for it and no transcript record announces the dialog itself,
// so the transcript alone still reads as the turn that was about to start:
// Thinking (for hours) when a user record is the newest turn, Idle when a
// queued prompt or task notification is still waiting in the queue. Either way
// the session is blocked on the human, and the dialog refuses typed text — and
// its Esc exits Claude Code — so nothing may type into it on the human's
// behalf.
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

// String names the dialog for logs and test failures.
func (d quietDialog) String() string {
	switch d {
	case quietNoDialog:
		return "none"
	case quietPermissionDialog:
		return "permission"
	case quietAccountDialog:
		return "account"
	}
	return fmt.Sprintf("quietDialog(%d)", int(d))
}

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

// accountFooterSlackLines is how many non-blank lines may sit under the
// dialog's footer. The dialog takes the place of the prompt box, so on the
// panes really captured — testdata/dialog_account.txt and live sessions; the
// organization and "Using" fixtures are reconstructions — the footer is the
// last line; the slack is for one border and a statusline of up to four
// rows, should a build draw them.
const accountFooterSlackLines = 5

// accountDialogBodyLines is how many non-blank lines above the footer are
// searched for the dialog's title. Unwrapped, the dialog is seven lines there
// (the title, two account rows, four choices), which leaves five for rows
// that wrap on a narrow pane; Claude Code normally cuts a long row short with
// "…" rather than wrapping it. The count starts at the footer, so the lines
// under it take nothing from this window.
const accountDialogBodyLines = 12

// accountDialogUp reports whether a capture of the claude pane ends in the
// account-mismatch dialog. Its footer reads "Esc to exit" (not the "Esc to
// cancel" that Bash, Edit and MCP permission dialogs close with), the title
// starts "This session belongs to another" (followed by "account" or
// "organization"), and a "Started as" row or the "Change login" choice sits
// between them — the title alone could be someone quoting it in the
// conversation.
//
// The dialog replaces the prompt box, so a footer with a prompt row ("❯ …")
// or a pair of box borders under it is the dialog quoted in the conversation
// above a live prompt, not the dialog itself.
func accountDialogUp(capture string) bool {
	lines := strings.Split(capture, "\n")
	footer := -1
	under, rules := 0, 0
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "❯") {
			return false // a prompt row: the prompt box is up, so no dialog is up
		}
		if strings.Contains(strings.ToLower(line), "esc to exit") {
			footer = i
			break
		}
		under++
		if strings.HasPrefix(line, "───") {
			rules++
		}
		if under > accountFooterSlackLines || rules > 1 {
			return false
		}
	}
	if footer < 0 {
		return false
	}
	detail := false
	for i, seen := footer-1, 0; i >= 0 && seen < accountDialogBodyLines; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		seen++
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

// paneBlank reports whether a capture of a pane has no non-blank line. Such a
// capture shows neither the account dialog nor anything in its place (a pane
// not drawn yet, or one that is being redrawn), so the account-dialog checks
// treat it as a capture that failed, with errPaneBlank as the reason, and not
// as a pane with no dialog on it. The capture must be plain text: escape
// sequences count as non-blank.
func paneBlank(capture string) bool {
	return strings.TrimSpace(capture) == ""
}

// errPaneBlank is the capture error those checks report for a blank capture.
var errPaneBlank = errors.New("the pane is blank")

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
//
// Known gap: a prompt enqueued while a turn was still running sits before
// that turn's final assistant record, so it is not counted, and a session the
// dialog stops on such a prompt stays Idle unless the notice is there too.
// Replaying the queue over the whole tail would catch it, but real
// transcripts do not balance: of 313 sampled in December 2026, 5 carried
// enqueues (task notifications, agent messages) that were never dequeued or
// removed while the session ran on for dozens of turns. Counting those would
// leave such a session suspect, and probed, for the rest of its life.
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
	return strings.CutPrefix(state, blockedPublishPrefix)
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
