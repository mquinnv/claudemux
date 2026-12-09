package main

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
)

// A claude pane tmux removed entirely.
//
// remain-on-exit=failed keeps a pane only when claude exits non-zero. A clean
// exit closes the pane, and with it the @claudemux_claude_cmd option the
// respawn in claudereboot.go reads: the head is left alone in its session with
// nothing to respawn into and no command to run. So the head keeps its own
// copy of what a relaunch needs (the command, the claude pane's last cwd and
// the session it ran) as pane options on the HEAD's pane, which outlives
// claude, and `c` splits a fresh claude pane from them.

// Head-pane options holding the launch record. The command reuses the claude
// pane's option name: on the head pane it means the same thing, the command
// that runs this session's claude. bin/claudemux sets it on both panes at
// launch; the head keeps all three current while it watches a live claude.
const (
	claudeCwdOption     = "@claudemux_claude_cwd"
	claudeSessionOption = "@claudemux_claude_session"
)

// claudeGoneChip is the status chip while the session has no live claude
// pane. It outranks everything but a teardown and the restart ladder itself,
// because nothing else on the head is current while it shows.
const claudeGoneChip = "no claude pane — c to restart"

// claudeGoneFrom reports whether the poll's tmux read shows a claude that ran
// in this session and is no longer running: the read succeeded, the session
// has no live claude pane, and a claude was here before (the head saw its
// pane, or the head pane's launch record names its session). The last
// condition keeps a fresh launch out: until claude starts, its pane is a
// shell or the op_env `boot` holder, which is not a claude that went away,
// and `c` there would split a second claude next to the one about to start.
// A failed read says nothing either way.
func claudeGoneFrom(hp headPoll, selfPane, lastPane string, rec launchRecord) bool {
	if selfPane == "" || !hp.ok {
		return false
	}
	if len(claudePaneCandidates(hp.listing, selfPane)) > 0 {
		return false
	}
	return lastPane != "" || rec.session != ""
}

// launchRecord is what the head needs to relaunch claude after its pane is
// gone. Any field may be empty.
type launchRecord struct {
	cmd     string
	cwd     string
	session string
}

// launchRecordFormat reads all three head-pane options in one display-message.
const launchRecordFormat = "#{" + claudeCmdOption + "}\t#{" + claudeCwdOption + "}\t#{" + claudeSessionOption + "}"

// parseLaunchRecord parses launchRecordFormat's output.
func parseLaunchRecord(out string) launchRecord {
	f := strings.SplitN(strings.TrimRight(out, "\r\n"), "\t", 3)
	for len(f) < 3 {
		f = append(f, "")
	}
	return launchRecord{
		cmd:     strings.TrimSpace(f[0]),
		cwd:     strings.TrimSpace(f[1]),
		session: strings.TrimSpace(f[2]),
	}
}

// readLaunchRecord reads the record kept on the head's own pane. Zero when
// there is none or tmux cannot be asked.
func readLaunchRecord(selfPane string) launchRecord {
	if selfPane == "" {
		return launchRecord{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", selfPane, launchRecordFormat).Output()
	if err != nil {
		return launchRecord{}
	}
	return parseLaunchRecord(string(out))
}

// mergeLaunchRecord fills next's empty fields from prev: a read that could not
// get the command, say, must not erase the one already kept.
func mergeLaunchRecord(prev, next launchRecord) launchRecord {
	if next.cmd == "" {
		next.cmd = prev.cmd
	}
	if next.cwd == "" {
		next.cwd = prev.cwd
	}
	if next.session == "" {
		next.session = prev.session
	}
	return next
}

// launchRecordSetArgs is the single tmux call that writes rec onto selfPane.
// Empty fields are skipped rather than written as "": they mean "not known
// this time", never "forget".
func launchRecordSetArgs(selfPane string, rec launchRecord) []string {
	var args []string
	add := func(opt, v string) {
		if v == "" {
			return
		}
		if len(args) > 0 {
			args = append(args, ";")
		}
		args = append(args, "set-option", "-p", "-t", selfPane, opt, v)
	}
	add(claudeCmdOption, rec.cmd)
	add(claudeCwdOption, rec.cwd)
	add(claudeSessionOption, rec.session)
	return args
}

// launchRecordStale reports whether the live claude's cwd or session differ
// from what the head pane holds, or the command was never captured.
func launchRecordStale(have launchRecord, cwd, session string) bool {
	return have.cmd == "" ||
		(cwd != "" && cwd != have.cwd) ||
		(session != "" && session != have.session)
}

// mirrorLaunchRecord copies the live claude pane's command, cwd and session
// onto the head's pane when they differ from what it already holds (have),
// and returns the record the head pane holds afterwards. It runs inside the
// poll's goroutine and costs tmux calls only when something moved.
func mirrorLaunchRecord(selfPane, claudePane, cwd, session string, have launchRecord) launchRecord {
	if selfPane == "" || claudePane == "" || !launchRecordStale(have, cwd, session) {
		return have
	}
	// The command is re-read whenever anything moved: a respawn or a
	// different pane may carry a different one.
	want := mergeLaunchRecord(have, launchRecord{cmd: readClaudeCommand(claudePane), cwd: cwd, session: session})
	if want == have {
		return have
	}
	args := launchRecordSetArgs(selfPane, want)
	if len(args) == 0 {
		return have
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	if err := exec.CommandContext(ctx, "tmux", args...).Run(); err != nil {
		return have
	}
	return want
}

// paneExists reports whether tmux still has pane (dead or alive).
func paneExists(pane string) bool {
	if pane == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", pane, "#{pane_id}").Output()
	return err == nil && strings.TrimSpace(string(out)) == pane
}

// recreateDir picks where a recreated claude starts: the claude pane's last
// cwd (a worktree it entered included) while it still exists, else the head's
// own launch dir.
func recreateDir(cwd, fallback string, exists func(string) bool) string {
	if cwd != "" && exists(cwd) {
		return cwd
	}
	return fallback
}

// recreateSplitArgs splits a new pane off the head for claude: below it when
// the head is at the top of the window (every layout but head-bottom), above
// it otherwise. -d leaves focus alone until the pane runs claude. No command:
// the pane has to exist before remain-on-exit is set on it, or a command that
// fails instantly takes the pane down first (see run_in_pane in
// bin/claudemux); the respawn that follows clears the shell's screen.
func recreateSplitArgs(selfPane, dir string, headAtTop bool) []string {
	args := []string{"split-window", "-d", "-v"}
	if !headAtTop {
		args = append(args, "-b")
	}
	args = append(args, "-t", selfPane)
	if dir != "" {
		args = append(args, "-c", dir)
	}
	return append(args, "-P", "-F", "#{pane_id}")
}

// recreateRespawnArgs is respawnArgs for the new pane plus an explicit cd: a
// tmux server whose own cwd was deleted ignores -c (see pane_cd in
// bin/claudemux).
func recreateRespawnArgs(pane, cmd, resumeID, dir string) ([]string, bool) {
	args, ok := respawnArgs(pane, cmd, resumeID)
	if !ok {
		return nil, false
	}
	if dir == "" {
		return args, true
	}
	line := "cd " + shQuote(dir) + " && " + args[len(args)-1]
	return []string{"respawn-pane", "-k", "-t", pane, "-c", dir, line}, true
}

// recreateClaudePane splits a new claude pane next to the head and runs rec's
// command in it, resuming resumeID when non-empty. rows is the head's own
// height, restored afterwards: with claude gone the head grew into its space,
// and the split only halves that.
func recreateClaudePane(selfPane, paneDir string, rec launchRecord, resumeID string, rows int) claudeRestartMsg {
	if rec.cmd == "" {
		return claudeRestartMsg{note: "no claude pane, and no launch command kept"}
	}
	if !resumeIDOK(resumeID) {
		return claudeRestartMsg{note: "restart refused"}
	}
	dir := recreateDir(rec.cwd, paneDir, dirExists)
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "tmux", args...).Output()
		return strings.TrimSpace(string(out)), err
	}
	top, _ := run("display-message", "-p", "-t", selfPane, "#{pane_at_top}")
	pane, err := run(recreateSplitArgs(selfPane, dir, top != "0")...)
	if err != nil || pane == "" {
		teardownLogf("claude-recreate split err=%v", err)
		return claudeRestartMsg{note: "restart failed"}
	}
	_, _ = run("set-option", "-p", "-t", pane, "remain-on-exit", "failed")
	_, _ = run("set-option", "-p", "-t", pane, claudeCmdOption, rec.cmd)
	args, _ := recreateRespawnArgs(pane, rec.cmd, resumeID, dir)
	teardownLogf("claude-recreate pane=%s dir=%s resume=%q cmd=%q", pane, dir, resumeID, rec.cmd)
	if _, err := run(args...); err != nil {
		_, _ = run("kill-pane", "-t", pane)
		return claudeRestartMsg{note: "restart failed"}
	}
	if rows > 0 {
		_, _ = run("resize-pane", "-t", selfPane, "-y", strconv.Itoa(rows))
	}
	_, _ = run("select-pane", "-t", pane)
	if resumeID != "" {
		return claudeRestartMsg{note: "resuming claude…"}
	}
	return claudeRestartMsg{note: "restarting claude…"}
}
