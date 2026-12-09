package main

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Priority mark: a session-scoped tmux user option, like deferOption, so it
// survives head and lobby restarts by living on the tmux session itself.
// Value "1" means prioritized; unset means normal. The lobby's `p` toggles it.
//
// A prioritized session goes to the front of the conductor's queue whenever
// it is waiting (see waitingQueue), ahead even of closing rows. It is sticky:
// it stays until the user toggles it off, across any number of turns. It only
// orders — a busy, deferred or snoozed session is still not dispatched.
const priorityOption = "@claudemux_priority"

// priorityArgs builds the tmux argv setting (on) or unsetting target's mark.
// target is resolved like swDeferTarget's: a pane id, or "name:".
func priorityArgs(target string, on bool) []string {
	if on {
		return []string{"set-option", "-t", target, priorityOption, "1"}
	}
	return []string{"set-option", "-t", target, "-u", priorityOption}
}

// setPriorityCmd writes the mark off the Update loop, with the defer writes'
// hard deadline.
func setPriorityCmd(target string, on bool) tea.Cmd {
	return deferWriteCmd(priorityArgs(target, on))
}

var swBadgePriorityStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("232")).Background(lipgloss.Color("214"))

// swPriorityBadgeText is the lobby row's badge for a prioritized session.
func swPriorityBadgeText() string {
	return " " + swBadgePriorityStyle.Render(" FIRST ")
}
