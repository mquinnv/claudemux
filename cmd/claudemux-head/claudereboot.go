package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Restarting claude from the head: `c` arms, then `c` resumes
// resumableSession() (`claude --resume <id>`) — the followed session, or the
// launch record's once its claude is gone — or `n` starts a fresh one. Either
// way the claude pane is respawned with the command bin/claudemux launched it
// with, so the permission mode, project name, color prompt and worktree
// marker all come back exactly as they were.
//
// This is a respawn-pane -k: claude is killed, not asked to exit. The
// transcript is written as the session goes, so a resume after a kill loses
// nothing that had landed — and a kill is the only thing that works on the
// hung claude that is the usual reason to want this.
//
// When there is no pane left to respawn (a clean exit closes it), the same
// keys split a new claude pane instead, from the copy of the command the head
// keeps on its own pane: see clauderecreate.go.

// claudeCmdOption is the tmux pane option bin/claudemux sets on the claude
// pane at launch, holding the command verbatim. The pane option, not the
// session's: a `-n` clone gets its own pane and its own command. The launcher
// sets a copy on the head's pane too, which the head keeps current and which
// outlives a claude pane that closed (clauderecreate.go).
const claudeCmdOption = "@claudemux_claude_cmd"

// claudeRestartMsg reports the outcome of a respawn or recreate. note is
// rendered on the chip either way — a success says what was started, a
// failure says why not. pane is the claude pane a success started claude in,
// "" on failure: a recreate's is a new pane the poll has not seen yet, and if
// that claude dies at once (a bad --resume, an auth failure) remain-on-exit
// keeps it dead, where the poll never lists it. Without the id the head would
// still name the removed pane, and the next `c` would split another claude
// beside the corpse.
type claudeRestartMsg struct {
	note string
	pane string
}

// claudeCommandFromStart recovers the launcher's command from tmux's
// #{pane_start_command}, for panes launched before the launcher recorded it
// as an option.
//
// tmux stores a pane's argv and prints it back re-quoted by its own
// stringifier: the launcher's single `exec <cmd>` argument comes back wrapped
// in double quotes with backslashes and quotes escaped (`/color\ purple`
// becomes `/color\\ purple`), or in single quotes when nothing inside needed
// escaping. The `exec ` prefix is run_in_pane's, not the command's. A pane
// still held by `claudemux-head boot` reports the holder; the command it was
// handed after `--` is what actually runs, so that is what a restart wants.
func claudeCommandFromStart(start string) string {
	s := strings.TrimSpace(start)
	if len(s) >= 2 {
		switch {
		case s[0] == '"' && s[len(s)-1] == '"':
			s = strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(s[1 : len(s)-1])
		case s[0] == '\'' && s[len(s)-1] == '\'':
			s = s[1 : len(s)-1]
		}
	}
	s = strings.TrimPrefix(s, "exec ")
	if fields := strings.Fields(s); len(fields) >= 2 &&
		filepath.Base(fields[0]) == "claudemux-head" && fields[1] == "boot" {
		if _, after, ok := strings.Cut(s, " -- "); ok {
			s = after
		}
	}
	return strings.TrimSpace(s)
}

// resumeIDOK reports whether id is safe to splice into the respawn line
// unquoted. Session ids are UUIDs; anything outside that alphabet is not one.
func resumeIDOK(id string) bool {
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// respawnArgs builds the tmux call that replaces pane's program with cmd,
// resuming resumeID when it is non-empty.
//
// -k kills whatever is running there first; without it tmux refuses to
// respawn a live pane, and a hung claude is exactly the case this exists for.
// No -c: the pane keeps the working directory it was created with — the
// launch dir — the same choice bin/claudemux's run_in_pane makes. `exec`
// for the same reason it is there too: pane_current_command has to name
// claude, not the shell tmux wraps the command in.
//
// --resume goes LAST. The launcher's command may end in a positional prompt
// (`/color X`), and flags after it are still flags; the flag is never inserted
// in front of that prompt, where an optional-value flag could swallow it.
func respawnArgs(pane, cmd, resumeID string) ([]string, bool) {
	if pane == "" || cmd == "" || !resumeIDOK(resumeID) {
		return nil, false
	}
	line := "exec " + cmd
	if resumeID != "" {
		line += " --resume " + resumeID
	}
	return []string{"respawn-pane", "-k", "-t", pane, line}, true
}

// claudeRestartChip renders the restart ladder's chip: the armed prompt,
// naming the keys that commit, or a recent outcome note. The note shares
// teardownNoteTTL so the two ladders' notes linger for the same time. While a
// fired restart is in flight (busy) its note ("restarting…") shows however
// long tmux takes: `c` is ignored meanwhile, and the chip must not invite it.
func claudeRestartChip(armed, busy, canResume bool, note string, noteAt, now time.Time) string {
	if armed {
		if canResume {
			return "↻ restart claude? c resume · n new"
		}
		return "↻ restart claude? n new"
	}
	if busy && note != "" {
		return "↻ " + note
	}
	if note != "" && now.Sub(noteAt) < teardownNoteTTL {
		return "↻ " + note
	}
	return ""
}

// readClaudeCommand returns the command to respawn pane with: the launcher's
// recorded option, or, for a pane launched before the launcher recorded one,
// the command tmux itself remembers starting the pane with.
//
// ("", nil) means tmux answered both reads and the pane has no claude command
// to recover. A non-nil error means the reads failed — tmux gave no answer,
// or an error such as a missing pane — which says nothing about the command
// (mirrorLaunchRecord asks again next poll rather than writing the pane off).
//
// The start command counts only when it names claude: a pane split without
// a command (a recreate's before its respawn, a user's) starts the default
// shell, and respawning that as "claude" would just start a shell.
func readClaudeCommand(pane string) (string, error) {
	optCtx, cancelOpt := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	out, optErr := exec.CommandContext(optCtx, "tmux", "show-option", "-t", pane, "-pqv", claudeCmdOption).Output()
	cancelOpt()
	if optErr == nil {
		if cmd := strings.TrimSpace(string(out)); cmd != "" {
			return cmd, nil
		}
	}
	startCtx, cancelStart := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancelStart()
	out, err := exec.CommandContext(startCtx, "tmux", "display-message", "-p", "-t", pane, "#{pane_start_command}").Output()
	if err != nil {
		return "", err
	}
	cmd := claudeCommandFromStart(string(out))
	if !namesClaude(cmd) {
		cmd = ""
	}
	if cmd == "" && optErr != nil {
		// The option read failed and the fallback found nothing: the option
		// may well hold one.
		return "", optErr
	}
	return cmd, nil
}

// namesClaude reports whether cmd runs claude: some word of it is a path
// whose base name contains "claude" (`claude`, `/opt/claude`, `env X=1
// claude`, a wrapper's `-- claude`).
func namesClaude(cmd string) bool {
	for _, f := range strings.Fields(cmd) {
		if strings.Contains(filepath.Base(f), "claude") {
			return true
		}
	}
	return false
}

// restartClaudeCmd respawns (or, when tmux removed it, recreates) the
// session's claude pane, resuming resumeID when it is non-empty.
//
// The pane is resolved at fire time, the way teardownSendCmd does, so it is
// the pane whose transcript the head follows now. That resolution cannot
// cover a claude that has already exited: listPanes drops dead panes, so a
// crashed claude — kept on screen by remain-on-exit=failed — has no live
// candidate, though its pane is still there to respawn into. lastPane, the
// head's last sighting of it, is the fallback; with no lastPane (a head
// re-executed after claude crashed never saw it) the session is searched for
// a dead pane carrying the claude command option instead.
//
// A claude that exited cleanly leaves no pane at all (remain-on-exit=failed
// keeps only failures). Then there is nothing to respawn, and a new claude
// pane is split into the head's window from rec, the launch record the head
// keeps on its own pane (see clauderecreate.go). That is the one path that
// adds a claude rather than replacing one, so it is taken only on positive
// evidence: tmux answered, listed no live claude, said lastPane is gone (or
// there is no lastPane and no dead claude pane in the session), and a claude
// has run here (claudeGoneFrom — with no lastPane, the launch record must
// name a session). A tmux that did not answer, or a session whose claude has
// not started yet (a shell or the op_env `boot` holder), gets a note instead
// of a second claude.
//
// paneDir is the pane-map dir (mappedTranscriptFrom); launchDir is the head's
// own launch dir, where a recreated claude starts when its cwd is gone. cwd
// is where a recreated claude should start ("" for the launch record's cwd;
// see fireClaudeRestart). shape is the head's configured height and launch
// layout (headShape).
func restartClaudeCmd(selfPane, paneDir, launchDir, cwd, lastPane, resumeID string, rec launchRecord, shape headShape) tea.Cmd {
	return func() tea.Msg {
		if selfPane == "" {
			return claudeRestartMsg{note: "no claude pane"}
		}
		// listPanes always lists the head itself, so empty is a failed read.
		listing, err := listPanesErr(selfPane)
		if listing == "" {
			teardownLogf("claude-restart list-panes self=%s err=%v stderr=%q", selfPane, err, tmuxStderr(err))
			return claudeRestartMsg{note: "tmux not answering"}
		}
		// Any live claude pane, mapped or not: bindCandidates reports the
		// preferred candidate's id even before the hook has mapped it.
		if _, _, p, ok := mappedTranscriptFrom(listing, selfPane, paneDir); ok && p != "" {
			return respawnClaude(p, resumeID, rec)
		}
		if lastPane != "" {
			switch paneStateOf(lastPane) {
			case panePresent:
				// A dead pane remain-on-exit kept (or one still starting):
				// respawn into it.
				return respawnClaude(lastPane, resumeID, rec)
			case paneAbsent:
				// Removed: fall through to the recreate.
			default:
				// paneStateOf has logged what tmux said.
				return claudeRestartMsg{note: "tmux not answering"}
			}
		} else {
			// Never saw a claude pane (a re-executed head): a crashed claude's
			// corpse may still be on screen, and splitting beside it would
			// leave two.
			dead, ok := findDeadClaudePane(selfPane)
			if !ok {
				return claudeRestartMsg{note: "tmux not answering"}
			}
			if dead != "" {
				return respawnClaude(dead, resumeID, rec)
			}
		}
		full := mergeLaunchRecord(readLaunchRecord(selfPane), rec)
		if !claudeGoneFrom(headPoll{ok: true, listing: listing}, selfPane, lastPane, full) {
			if lastPane == "" && full.session == "" && full.cmd == "" {
				// Nothing says a claude ever ran here, nor how to start one.
				return claudeRestartMsg{note: "no claude pane, and no launch record kept"}
			}
			return claudeRestartMsg{note: "no claude pane yet"}
		}
		return recreateClaudePane(selfPane, launchDir, cwd, full, resumeID, shape)
	}
}

// respawnClaude replaces pane's program with its claude command: the one
// recorded on the pane (its @claudemux_claude_cmd option, else the
// pane_start_command tmux remembers — see readClaudeCommand), else rec's (the
// head pane's copy, which outlives a pane whose option was lost).
func respawnClaude(pane, resumeID string, rec launchRecord) claudeRestartMsg {
	cmd, err := readClaudeCommand(pane)
	if err != nil {
		teardownLogf("claude-restart cmd-read pane=%s err=%v stderr=%q", pane, err, tmuxStderr(err))
	}
	src := "pane"
	if cmd == "" {
		cmd, src = rec.cmd, "head-record"
	}
	if cmd == "" {
		if err != nil {
			// The pane may well have a command; tmux did not say.
			return claudeRestartMsg{note: "tmux not answering"}
		}
		return claudeRestartMsg{note: "no launch command for the claude pane"}
	}
	args, ok := respawnArgs(pane, cmd, resumeID)
	if !ok {
		return claudeRestartMsg{note: "restart refused"}
	}
	teardownLogf("claude-restart pane=%s resume=%q src=%s cmd=%q", pane, resumeID, src, cmd)
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	// Output, not Run: only Output fills ExitError.Stderr for tmuxStderr.
	if _, err := exec.CommandContext(ctx, "tmux", args...).Output(); err != nil {
		teardownLogf("claude-restart respawn pane=%s err=%v stderr=%q", pane, err, tmuxStderr(err))
		return claudeRestartMsg{note: "restart failed"}
	}
	return restartedMsg(pane, resumeID)
}

// restartedMsg is the success outcome for claude started in pane.
func restartedMsg(pane, resumeID string) claudeRestartMsg {
	if resumeID != "" {
		return claudeRestartMsg{note: "resuming claude…", pane: pane}
	}
	return claudeRestartMsg{note: "restarting claude…", pane: pane}
}
