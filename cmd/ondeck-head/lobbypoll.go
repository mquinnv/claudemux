package main

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The lobby's poll as one tmux call.
//
// Each second the lobby read two global options, its client's theme, and the
// session, pane and client listings, and wrote the conduct heartbeat: seven
// tmux execs, plus a preview capture. lobbyPollArgs does all of it in one
// command list, the way snapshotArgs does for the heads. Every line of the
// answer carries a tag, so the parts can be told apart.
//
// tmux stops a command list at the first command that fails, so the order is
// chosen for what a failure may cost:
//   - the heartbeat first, so a poll that reads nothing still writes it;
//   - the globals next, so a head's request, the switcher's hold and its
//     new-session and back requests survive a failed listing (see
//     swSnapshotMsg.conductReq);
//   - the listings, then an end marker: without it the listings are not
//     trusted, and the lobby keeps the fleet it has;
//   - the theme last: it names the lobby's own pane, the one target that can
//     be gone, and losing it costs only the theme.
//
// The globals are read through a session format: #{@option} falls back from
// session to global scope, and both options are only ever set globally.

const (
	lobbyTagRequest  = "R\t"
	lobbyTagSwitcher = "H\t"
	lobbyTagNew      = "N\t"
	lobbyTagBack     = "B\t"
	lobbyTagSession  = "S\t"
	lobbyTagPane     = "P\t"
	lobbyTagClient   = "K\t"
	lobbyTagEnd      = "Z"
	lobbyTagTheme    = "T\t"
)

// swPaneListFormat and swClientListFormat are the lobby's list-panes and
// list-clients formats, as buildSwSnapshot reads them.
const (
	swPaneListFormat   = "#{session_name}\t#{pane_id}\t#{pane_current_command}\t#{window_name}"
	swClientListFormat = "#{client_name}\t#{client_session}\t#{client_last_session}"
)

// lobbyPollArgs is the poll's one tmux argv. heartbeat is the conduct value
// to publish (conductPublishValue); selfPane may be "", and then the theme is
// not read.
func lobbyPollArgs(selfPane, heartbeat string) []string {
	args := []string{
		"set-option", "-g", conductOption, heartbeat, ";",
		"list-sessions", "-F", lobbyTagRequest + "#{" + conductRequestOption + "}", ";",
		"list-sessions", "-F", lobbyTagSwitcher + "#{" + switcherOption + "}", ";",
		"list-sessions", "-F", lobbyTagNew + "#{" + newRequestOption + "}", ";",
		"list-sessions", "-F", lobbyTagBack + "#{" + backRequestOption + "}", ";",
		"list-sessions", "-F", lobbyTagSession + swSessionListFormat, ";",
		"list-panes", "-a", "-F", lobbyTagPane + swPaneListFormat, ";",
		"list-clients", "-F", lobbyTagClient + swClientListFormat, ";",
		"list-sessions", "-F", lobbyTagEnd,
	}
	if selfPane != "" {
		args = append(args, ";", "display-message", "-p", "-t", selfPane, lobbyTagTheme+"#{client_theme}")
	}
	return args
}

// lobbyPoll is one batched answer. beat is whether the heartbeat was written
// (any tagged line means the command before it ran); listed is whether every
// listing ran.
type lobbyPoll struct {
	conductReq, switcherHold, newReq, backReq, theme string
	sessOut, paneOut, clientOut                      string
	beat, listed                                     bool
}

func parseLobbyPoll(out string) lobbyPoll {
	var p lobbyPoll
	var sess, panes, clients strings.Builder
	seenReq, seenHold, seenNew, seenBack := false, false, false, false
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, lobbyTagRequest):
			if !seenReq {
				p.conductReq, seenReq = strings.TrimSpace(strings.TrimPrefix(line, lobbyTagRequest)), true
			}
		case strings.HasPrefix(line, lobbyTagSwitcher):
			if !seenHold {
				p.switcherHold, seenHold = strings.TrimSpace(strings.TrimPrefix(line, lobbyTagSwitcher)), true
			}
		case strings.HasPrefix(line, lobbyTagNew):
			if !seenNew {
				p.newReq, seenNew = strings.TrimSpace(strings.TrimPrefix(line, lobbyTagNew)), true
			}
		case strings.HasPrefix(line, lobbyTagBack):
			if !seenBack {
				p.backReq, seenBack = strings.TrimSpace(strings.TrimPrefix(line, lobbyTagBack)), true
			}
		case strings.HasPrefix(line, lobbyTagSession):
			sess.WriteString(strings.TrimPrefix(line, lobbyTagSession) + "\n")
		case strings.HasPrefix(line, lobbyTagPane):
			panes.WriteString(strings.TrimPrefix(line, lobbyTagPane) + "\n")
		case strings.HasPrefix(line, lobbyTagClient):
			clients.WriteString(strings.TrimPrefix(line, lobbyTagClient) + "\n")
		case line == lobbyTagEnd:
			p.listed = true
		case strings.HasPrefix(line, lobbyTagTheme):
			p.theme = strings.TrimSpace(strings.TrimPrefix(line, lobbyTagTheme))
		default:
			continue
		}
		p.beat = true
	}
	p.sessOut, p.paneOut, p.clientOut = sess.String(), panes.String(), clients.String()
	return p
}

// lobbyHeartbeatCmd publishes the conduct mode after a poll, unless the
// poll's batch already wrote this very mode. A head's request applied by this
// poll changes the mode, which then goes out at once, as it always has; a
// batch that wrote nothing (tmux did not answer) leaves the heartbeat to this
// separate write, as before.
func lobbyHeartbeatCmd(msg swSnapshotMsg, mode string) tea.Cmd {
	if msg.beat && msg.beatMode == mode {
		return nil
	}
	return publishConductCmd(mode, time.Now())
}

// lobbyWatched reports whether a client is on the lobby, the only place the
// preview is seen. A snapshot that did not find the lobby's session counts as
// watched.
func lobbyWatched(snap swSnapshot) bool {
	if snap.Lobby == "" {
		return true
	}
	for _, sess := range snap.Clients {
		if sess == snap.Lobby {
			return true
		}
	}
	return false
}
