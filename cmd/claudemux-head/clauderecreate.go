package main

import (
	"context"
	"errors"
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
// there is none or tmux cannot be asked; the failure is logged, since a zero
// record is what turns `c` into "no launch command kept".
func readLaunchRecord(selfPane string) launchRecord {
	if selfPane == "" {
		return launchRecord{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", selfPane, launchRecordFormat).Output()
	if err != nil {
		teardownLogf("launch-record read pane=%s err=%v stderr=%q", selfPane, err, tmuxStderr(err))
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
// from what the head pane holds, or the command was never captured. cmdMissed
// is true when the command was already looked for on this very pane and could
// not be recovered: asking again would only find nothing again, at two tmux
// execs a poll, for as long as the pane lives.
func launchRecordStale(have launchRecord, cwd, session string, cmdMissed bool) bool {
	return (have.cmd == "" && !cmdMissed) ||
		(cwd != "" && cwd != have.cwd) ||
		(session != "" && session != have.session)
}

// mirrorLaunchRecord copies the live claude pane's command, cwd and session
// onto the head's pane when they differ from what it already holds (have),
// and returns the record the head pane holds afterwards. It runs inside the
// poll's goroutine and costs tmux calls only when something moved.
//
// noCmdPane is the claude pane whose command a previous call could not
// recover (see launchRecordStale); the returned one replaces it: claudePane
// again when this read also came back empty, "" otherwise.
func mirrorLaunchRecord(selfPane, claudePane, cwd, session string, have launchRecord, noCmdPane string) (launchRecord, string) {
	if selfPane == "" || claudePane == "" {
		return have, noCmdPane
	}
	cmdMissed := have.cmd == "" && noCmdPane == claudePane
	if !launchRecordStale(have, cwd, session, cmdMissed) {
		return have, noCmdPane
	}
	// The command is re-read whenever anything moved: a respawn or a
	// different pane may carry a different one.
	cmd := readClaudeCommand(claudePane)
	nextNoCmd := ""
	if cmd == "" {
		nextNoCmd = claudePane
	}
	// A new session replaces the cwd outright rather than inheriting the old
	// session's: that cwd belonged to a different claude.
	prev := have
	newSession := session != "" && session != have.session
	if newSession {
		prev.cwd = ""
	}
	want := mergeLaunchRecord(prev, launchRecord{cmd: cmd, cwd: cwd, session: session})
	if want == have {
		return have, nextNoCmd
	}
	args := launchRecordSetArgs(selfPane, want)
	if want.cwd == "" && have.cwd != "" {
		// Skipped by launchRecordSetArgs as "not known", but here the old
		// value is known to be wrong: unset it so a later readLaunchRecord
		// does not merge it back.
		if len(args) > 0 {
			args = append(args, ";")
		}
		args = append(args, "set-option", "-p", "-u", "-t", selfPane, claudeCwdOption)
	}
	if len(args) == 0 {
		return have, nextNoCmd
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	if err := exec.CommandContext(ctx, "tmux", args...).Run(); err != nil {
		return have, nextNoCmd
	}
	return want, nextNoCmd
}

// tmuxStderr is the stderr tmux printed before exiting non-zero, "" for any
// other failure (a timeout kills it before it says anything).
func tmuxStderr(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return strings.TrimSpace(string(ee.Stderr))
	}
	return ""
}

// paneState is what tmux says about a pane id: still there (dead or alive),
// gone, or nothing reliable.
type paneState int

const (
	paneAbsent paneState = iota
	panePresent
	paneUnknown
)

// classifyPaneRead turns `tmux list-panes -t <pane> -F '#{pane_id}'` into a
// paneState. Only tmux's own "can't find pane" means absent; a timeout, a
// server that does not answer, or any other error is unknown, so a restart
// never splits a second claude next to one it merely could not see.
// list-panes, not display-message: tmux 3.8 answers display-message on a
// missing pane with exit 0 and no output, indistinguishable from a quiet
// failure.
func classifyPaneRead(pane, out string, err error) paneState {
	if err != nil {
		if strings.Contains(tmuxStderr(err), "can't find pane") {
			return paneAbsent
		}
		return paneUnknown
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == pane {
			return panePresent
		}
	}
	return paneUnknown
}

// paneStateOf asks tmux whether pane still exists (dead or alive).
func paneStateOf(pane string) paneState {
	if pane == "" {
		return paneAbsent
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "list-panes", "-t", pane, "-F", "#{pane_id}").Output()
	return classifyPaneRead(pane, string(out), err)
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

// paneGeom is one pane of the head's window, as recreatePanesFormat reads it.
type paneGeom struct {
	id            string
	height, width int
	atTop         bool
	dead          bool
}

// recreatePanesFormat lists the head's window for planRecreateSplit.
const recreatePanesFormat = "#{pane_id} #{pane_height} #{pane_width} #{pane_at_top} #{pane_dead}"

// parsePaneGeoms parses list-panes output in recreatePanesFormat, skipping
// lines it cannot read.
func parsePaneGeoms(out string) []paneGeom {
	var panes []paneGeom
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 5 {
			continue
		}
		h, errH := strconv.Atoi(f[1])
		w, errW := strconv.Atoi(f[2])
		if errH != nil || errW != nil {
			continue
		}
		panes = append(panes, paneGeom{id: f[0], height: h, width: w, atTop: f[3] == "1", dead: f[4] == "1"})
	}
	return panes
}

// recreateSlack is how many rows over its configured height the head may be
// and still count as "did not grow into claude's space". A terminal resize
// can leave it a row or two off; claude's space is far more than that.
const recreateSlack = 2

// recreateSplit is where the new claude pane comes from.
type recreateSplit struct {
	target     string // the pane split
	horizontal bool   // -h (side by side) rather than -v
	before     bool   // -b: the new pane goes left of / above target
	size       string // -l, "" for tmux's default half (the head is resized after)
	resizeHead bool   // give the head back its configured rows afterwards
}

// headShape is what the recreate needs to know about the head's layout: its
// configured height, and the launcher's layout and shell size (config.yml's
// launch.layout, and shell_size with the project's override; "" for either
// means the launcher's default).
type headShape struct {
	rows      int
	layout    string
	shellSize string
}

// declaredShellSize is shellSplitSize without its default: "" when neither
// the project nor config.yml sets a legal size, so the caller applies its
// layout's own default (bin/claudemux's shell_size_for gives shell-bottom
// 20%, the rest 30%).
func declaredShellSize(configPath, launchSize string) string {
	if size := projectDeclaredShellSize(configPath); legalShellSize.MatchString(size) {
		return size
	}
	if legalShellSize.MatchString(launchSize) {
		return launchSize
	}
	return ""
}

// claudeShare is the -l for a claude pane split back off the shell, sized so
// the shell keeps what the launcher gave it: the complement of a percentage,
// or what is left of dim (the target's width or height) after an absolute
// count and the separator. A size it cannot honor falls back to the layout
// default's complement.
func claudeShare(shape headShape, dim int) string {
	def := 30
	if shape.layout == "shell-bottom" {
		def = 20
	}
	size := shape.shellSize
	if pct, ok := strings.CutSuffix(size, "%"); ok {
		if n, err := strconv.Atoi(pct); err == nil && n > 0 && n < 100 {
			return strconv.Itoa(100-n) + "%"
		}
	} else if n, err := strconv.Atoi(size); err == nil && n > 0 && dim-n-1 > 0 {
		return strconv.Itoa(dim - n - 1)
	}
	return strconv.Itoa(100-def) + "%"
}

// planRecreateSplit decides which pane to split for the new claude, from
// where tmux put claude's space when the pane closed. tmux (3.8, checked on a
// live server) hands a closed pane's space to its next sibling in the
// container, or to the previous one when it was last; older tmux preferred
// the previous one. So the head's height says who took it, not the layout:
//
//   - The head is taller than its rows: it took the space (no-shell
//     [head, claude], where claude is last; shell-bottom on an older tmux).
//     Split the head (below it when it is at the top, above it otherwise)
//     and size it back down.
//   - Otherwise another pane took it: the shell, in shell-right and
//     head-bottom (claude first in the [claude | shell] row) and in
//     shell-bottom ([head, claude, shell], claude not last). Splitting the
//     head there would leave claude a row or two, so split the largest other
//     pane instead, with the new pane before it: side by side (-h) for the
//     row layouts, stacked (-v) for shell-bottom, at claudeShare so the shell
//     keeps its launch size.
//
// With no other live pane in the window the head is split whatever its
// height. rows <= 0 (unknown) also splits the head, without the resize.
func planRecreateSplit(self string, panes []paneGeom, shape headShape) recreateSplit {
	var head *paneGeom
	var largest *paneGeom
	for i := range panes {
		p := &panes[i]
		if p.id == self {
			head = p
			continue
		}
		if p.dead {
			continue
		}
		if largest == nil || p.height*p.width > largest.height*largest.width {
			largest = p
		}
	}
	rows := shape.rows
	headAtTop := head == nil || head.atTop
	splitHead := recreateSplit{target: self, before: !headAtTop, resizeHead: rows > 0}
	if head == nil || rows <= 0 || largest == nil || head.height > rows+recreateSlack {
		return splitHead
	}
	if shape.layout == "shell-bottom" {
		return recreateSplit{target: largest.id, before: true, size: claudeShare(shape, largest.height)}
	}
	return recreateSplit{target: largest.id, horizontal: true, before: true, size: claudeShare(shape, largest.width)}
}

// recreateSplitArgs is plan as a split-window. -d leaves focus alone until
// the pane runs claude. No command: the pane has to exist before
// remain-on-exit is set on it, or a command that fails instantly takes the
// pane down first (see run_in_pane in bin/claudemux); the respawn that
// follows clears the shell's screen.
func recreateSplitArgs(plan recreateSplit, dir string) []string {
	args := []string{"split-window", "-d"}
	if plan.horizontal {
		args = append(args, "-h")
	} else {
		args = append(args, "-v")
	}
	if plan.before {
		args = append(args, "-b")
	}
	if plan.size != "" {
		args = append(args, "-l", plan.size)
	}
	args = append(args, "-t", plan.target)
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

// recreateClaudePane splits a new claude pane into the head's window and runs
// rec's command in it, resuming resumeID when non-empty. launchDir is where
// it starts when rec's cwd no longer exists. shape.rows is the head's
// configured height: planRecreateSplit uses it to tell whether the head grew
// into claude's old space, and the head is sized back to it when it did.
func recreateClaudePane(selfPane, launchDir string, rec launchRecord, resumeID string, shape headShape) claudeRestartMsg {
	if rec.cmd == "" {
		return claudeRestartMsg{note: "no claude pane, and no launch command kept"}
	}
	if !resumeIDOK(resumeID) {
		return claudeRestartMsg{note: "restart refused"}
	}
	dir := recreateDir(rec.cwd, launchDir, dirExists)
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "tmux", args...).Output()
		return strings.TrimSpace(string(out)), err
	}
	// kill drops the half-made pane so a failure leaves no stray shell, and
	// says so when it could not.
	kill := func(pane, why string) claudeRestartMsg {
		if _, err := run("kill-pane", "-t", pane); err != nil {
			teardownLogf("claude-recreate kill pane=%s err=%v stderr=%q", pane, err, tmuxStderr(err))
			return claudeRestartMsg{note: why + " (stray pane " + pane + ")"}
		}
		return claudeRestartMsg{note: why}
	}
	listing, err := run("list-panes", "-t", selfPane, "-F", recreatePanesFormat)
	if err != nil {
		teardownLogf("claude-recreate list err=%v stderr=%q", err, tmuxStderr(err))
	}
	plan := planRecreateSplit(selfPane, parsePaneGeoms(listing), shape)
	pane, err := run(recreateSplitArgs(plan, dir)...)
	if err != nil || pane == "" {
		teardownLogf("claude-recreate split target=%s err=%v stderr=%q", plan.target, err, tmuxStderr(err))
		return claudeRestartMsg{note: "restart failed"}
	}
	args, ok := recreateRespawnArgs(pane, rec.cmd, resumeID, dir)
	if !ok {
		return kill(pane, "restart refused")
	}
	// Without remain-on-exit=failed a claude that fails at once closes its
	// pane and takes the error with it; the launcher never runs claude
	// without it, so neither does this.
	if _, err := run("set-option", "-p", "-t", pane, "remain-on-exit", "failed"); err != nil {
		teardownLogf("claude-recreate remain-on-exit pane=%s err=%v stderr=%q", pane, err, tmuxStderr(err))
		return kill(pane, "restart failed")
	}
	if _, err := run("set-option", "-p", "-t", pane, claudeCmdOption, rec.cmd); err != nil {
		// Not fatal: the head pane still holds the command.
		teardownLogf("claude-recreate cmd-option pane=%s err=%v stderr=%q", pane, err, tmuxStderr(err))
	}
	if _, err := run(args...); err != nil {
		teardownLogf("claude-recreate respawn pane=%s err=%v stderr=%q", pane, err, tmuxStderr(err))
		return kill(pane, "restart failed")
	}
	teardownLogf("claude-recreate pane=%s split=%s dir=%s resume=%q cmd=%q", pane, plan.target, dir, resumeID, rec.cmd)
	if plan.resizeHead {
		_, _ = run("resize-pane", "-t", selfPane, "-y", strconv.Itoa(shape.rows))
	}
	_, _ = run("select-pane", "-t", pane)
	if resumeID != "" {
		return claudeRestartMsg{note: "resuming claude…"}
	}
	return claudeRestartMsg{note: "restarting claude…"}
}
