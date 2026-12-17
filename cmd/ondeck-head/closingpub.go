package main

import (
	"context"
	"os/exec"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Closing publication: the head's teardown phase as a session-scoped tmux
// user option, so the lobby can list sessions that are on their way out apart
// from the ones still doing work. Unset means no teardown is in flight; any
// other value is a phase (closingPublishValue).
//
// Unlike the defer mark next door, this one HAS a process behind it: it
// mirrors state the head deliberately does not persist (an armed kill must not
// survive a head restart), so the head clears it at start and republishes
// whenever its phase moves. A killed session takes the option with it.
//
// The mark changes where a session is listed and, for the conductor, where it
// stands in the queue. The conductor never excludes a closing session: one
// that is waiting is waiting on the human (the wrap-up's
// confirmation, the final x, a blocked gate), which is exactly what the
// conductor exists to bring them to. It does visit the ones closest to done
// first (swCloseTier), since each of those is a row off the list.
const closingOption = "@claudemux_closing"

// closingPublishValue is the machine form of a teardown phase, "" when none
// is in flight. Like statePublishValue this is an interface, not display
// text: the lobby keys on it (closingText) and the web page carries it as-is.
// blocked only qualifies the wrap-up watch; it is stale in every other phase.
func closingPublishValue(p teardownPhase, blocked bool) string {
	switch p {
	case teardownSent:
		if blocked {
			return "blocked"
		}
		return "wrapup"
	case teardownReady:
		return "ready"
	case teardownExiting:
		return "exiting"
	case teardownDirect:
		return "direct"
	}
	return ""
}

// closingUnknown is model.publishedClosing at start: nothing this head
// published, and not "" either, so the first maybePublishClosing writes
// whatever the phase is (unsetting a mark an earlier head left).
const closingUnknown = "\x00unknown"

// closingArgs builds the tmux argv publishing value, or unsetting the option
// when value is "". ok=false outside tmux.
func closingArgs(selfPane, value string) ([]string, bool) {
	if selfPane == "" {
		return nil, false
	}
	if value == "" {
		return []string{"set-option", "-t", selfPane, "-u", closingOption}, true
	}
	return []string{"set-option", "-t", selfPane, closingOption, value}, true
}

// publishClosingCmd fires the publish, fire-and-forget with the usual hard
// deadline. nil outside tmux.
func publishClosingCmd(selfPane, value string) tea.Cmd {
	args, ok := closingArgs(selfPane, value)
	if !ok {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
		defer cancel()
		_ = exec.CommandContext(ctx, "tmux", args...).Run()
		return nil
	}
}

// maybePublishClosing returns a cmd publishing the teardown phase when it
// changed since the last publish. Called from the tick rather than from each
// transition: the phase moves on keys, probe results, transcript edges and
// aborts, and one comparison a second catches all of them — including any
// added later — at a lag the lobby's own poll already imposes.
func (m *model) maybePublishClosing() tea.Cmd {
	if m.selfPane == "" {
		return nil
	}
	v := closingPublishValue(m.teardown, m.teardownBlocked)
	if v == m.publishedClosing {
		return nil
	}
	m.publishedClosing = v
	return publishClosingCmd(m.selfPane, v)
}

// closingText is a published phase as the lobby prints it, in the head's own
// chip wording so the two surfaces read alike. "" for a session that is not
// closing; an unrecognized value (a newer head's) still reads as closing.
//
// The lobby cannot tell a wrap-up the head typed from one the user did, so
// both read "wrapping up…"; and it names no block reason, which only the head
// probed — the row is one keystroke from the pane that says why.
func closingText(v string) string {
	switch v {
	case "":
		return ""
	case "wrapup":
		return "⏻ wrapping up…"
	case "blocked":
		return "⏻ wrap-up blocked"
	case "ready":
		return "⏻ press x to tear down"
	case "exiting":
		return "⏻ exiting claude…"
	case "direct":
		return "⏻ kill session? press X"
	}
	return "⏻ closing"
}

// swCloseAsking reports a closing row that is resting on a question. The head
// publishes "blocked" as soon as a wrap-up turn rests with the worktree still
// there, and a pending question counts as resting, so a wrap-up asking its
// confirmation arrives as "blocked" — only the row's state says it is really
// waiting on an answer. Only the two phases a wrap-up turn can be in qualify:
// a question under any other phase (or none) is not about the teardown.
func swCloseAsking(closing, state string) bool {
	if closing != "wrapup" && closing != "blocked" {
		return false
	}
	return state == "Asking" || state == "Awaiting" || state == "Tool:AskUserQuestion"
}

// swCloseTier ranks a closing row for the conductor: 0 is one key from done
// (the gate is open, or X armed the kill), 1 is a wrap-up that needs an
// answer, 2 is everything else, including a phase from a newer head.
func swCloseTier(closing, state string) int {
	switch {
	case closing == "ready" || closing == "direct":
		return 0
	case swCloseAsking(closing, state):
		return 1
	}
	return 2
}

// swClosingText is closingText with the row's state folded in, so a wrap-up
// that is asking its question does not read as blocked, and one stuck on a
// Blocked dialog (a "Blocked:<reason>" state — the account dialog) does not
// read as still wrapping up: it matches the BLOCKED badge swCloseBadgeLabel
// gives that row.
func swClosingText(closing, state string) string {
	if swCloseAsking(closing, state) {
		return "⏻ wrap-up needs an answer"
	}
	if _, blocked := publishedBlocked(state); blocked && closing == "wrapup" {
		return closingText("blocked")
	}
	return closingText(closing)
}

// swCloseStyle is the closing hue — ANSI 256 "204", a rose that is none of
// the lobby's other signals: waiting orange (214), busy blue (39), deferred
// cyan (45), conducting green (35).
var swCloseStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Dark: "204", Light: "#be123c"})

// The closing badge comes in three looks, one per thing the row is telling
// the human about the teardown:
//
//   - running: the wrap-up is still working (or claude is exiting). Rose
//     text on a dark chip — on its way, nothing to do.
//   - waiting: the wrap-up stopped to ask (its single confirmation), in
//     either phase, or ended with the gate still shut. The waiting orange,
//     filled, because the session is waiting on the human exactly as an
//     Idle row is. CONFIRM is the question; BLOCKED means the wrap-up
//     stopped with the gate shut and nothing pending to answer, or is
//     stuck on a dialog that is not its question (a "Blocked:<reason>"
//     state — the account dialog).
//   - ready: the gate is open (or `X` armed the direct kill); one more key
//     in the head ends the session. Filled rose.
var (
	swBadgeCloseRunStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("204")).Background(lipgloss.Color("236"))
	swBadgeCloseWaitStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("232")).Background(lipgloss.Color("214"))
	swBadgeCloseReadyStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("232")).Background(lipgloss.Color("204"))
)

// swCloseBadgeLabelW is the widest badge label ("CONFIRM"); every label is
// padded to it so the badge is one width whatever the phase, and swTopicW's
// reserve (swCloseBadgeW) holds for all of them.
const swCloseBadgeLabelW = 7

// swCloseBadgeLabel picks a closing row's badge from its published phase and
// its published state. The phase alone cannot say whether a wrap-up is still
// running or has stopped to ask for its confirmation — the head publishes
// "wrapup" for both — but the row's state can: a wrap-up turn that is
// waiting is waiting on the human. The head publishes "blocked" for a wrap-up
// that rests with the worktree still there, a pending question included, so a
// question in either phase is CONFIRM and BLOCKED is left for a wrap-up that
// stopped without one — and for a "wrapup" row whose state is
// "Blocked:<reason>" (the account dialog), which is waiting on the human but
// not on the wrap-up's confirmation.
func swCloseBadgeLabel(closing, state string) (string, lipgloss.Style) {
	if swCloseAsking(closing, state) {
		return "CONFIRM", swBadgeCloseWaitStyle
	}
	switch closing {
	case "wrapup":
		// A wrap-up that landed on a Blocked dialog (the account dialog) is
		// waiting on the human, but not on /done's confirmation: CONFIRM
		// would name a question that is not there.
		if _, blocked := publishedBlocked(state); blocked {
			return "BLOCKED", swBadgeCloseWaitStyle
		}
		if isWaiting(state) {
			return "CONFIRM", swBadgeCloseWaitStyle
		}
		return "/DONE", swBadgeCloseRunStyle
	case "blocked":
		return "BLOCKED", swBadgeCloseWaitStyle
	case "ready":
		return "READY", swBadgeCloseReadyStyle
	case "direct":
		return "KILL?", swBadgeCloseReadyStyle
	case "exiting":
		return "EXITING", swBadgeCloseRunStyle
	}
	return "CLOSE", swBadgeCloseReadyStyle
}

// swCloseBadgeText is the lobby row's closing badge, leading separator space
// included, for a session with the given phase and state.
func swCloseBadgeText(closing, state string) string {
	label, style := swCloseBadgeLabel(closing, state)
	return " " + style.Render(" "+swPad(label, swCloseBadgeLabelW)+" ")
}

// swCloseBadgeW is every closing badge's display width (see
// swCloseBadgeLabelW), for swTopicW's reserve.
var swCloseBadgeW = lipgloss.Width(swCloseBadgeText("", ""))
