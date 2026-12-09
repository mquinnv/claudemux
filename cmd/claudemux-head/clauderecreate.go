package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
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

// claudeGoneQuiet is how long after a restart started claude a "gone" report
// is ignored: long enough for a poll launched before the restart (1 Hz, on a
// shared snapshot) to land, short enough that a claude that died at once is
// reported promptly.
const claudeGoneQuiet = 2 * time.Second

// claudeGoneFrom reports whether the poll's tmux read shows a claude that ran
// in this session and is no longer running: the read succeeded, the session
// has no live claude pane, and a claude was here before. "Was here" is the
// head's last claude pane (lastPane) having left the live listing — closed,
// or dead under remain-on-exit, since the listing drops dead panes — or, with
// no lastPane (a head re-executed after the pane went), the head pane's
// launch record naming a session.
//
// A lastPane still in the live listing is never gone, whatever it runs: right
// after a respawn or a recreate it runs a shell or the op_env `boot` holder
// for a moment, and reading that as gone would let `c` kill the claude about
// to start. The record condition keeps a fresh launch out the same way: until
// claude starts its pane is a shell or the holder, which is not a claude that
// went away, and `c` there would split a second claude next to it. A failed
// read says nothing either way.
func claudeGoneFrom(hp headPoll, selfPane, lastPane string, rec launchRecord) bool {
	if selfPane == "" || !hp.ok {
		return false
	}
	if len(claudePaneCandidates(hp.listing, selfPane)) > 0 {
		return false
	}
	if lastPane != "" {
		return !paneListed(hp.listing, lastPane)
	}
	return rec.session != ""
}

// paneListed reports whether pane is one of listing's panes (listPanes'
// format: the pane id first on each line).
func paneListed(listing, pane string) bool {
	for _, line := range strings.Split(listing, "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == pane {
			return true
		}
	}
	return false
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
// there is none or tmux cannot be asked; the failure is logged. The restart
// merges what it returns with the model's own record (mergeLaunchRecord), so
// a zero read matters when the model holds no command either: then `c`
// reports "no claude pane, and no launch command kept".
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
// get the command, say, must not erase the one already kept. The cwd is the
// exception when next names a different session than prev: prev's cwd
// belonged to a different claude, and an unknown cwd (the launch dir, at
// recreate time) beats a wrong one. Every merge goes through here — the
// poll's mirror, the model's dataMsg merge, the restart's read of the head
// pane — so none of them can bring an old session's cwd back.
func mergeLaunchRecord(prev, next launchRecord) launchRecord {
	if next.cmd == "" {
		next.cmd = prev.cmd
	}
	if next.cwd == "" && (next.session == "" || next.session == prev.session) {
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

// launchRecordLog dedups mirrorLaunchRecord's failure lines. The mirror runs
// on every poll that finds the record stale, and a write that keeps failing
// keeps it stale: one line per distinct failure, not one a second. Each kind
// of failure (the command read, the write) has its own slot, so two that
// alternate do not defeat the dedup by evicting each other.
var launchRecordLog struct {
	sync.Mutex
	last map[string]string
}

// The launchRecordLog slots.
const (
	launchLogCmdRead = "cmd-read"
	launchLogWrite   = "write"
)

// launchRecordLogf logs a mirror failure of kind unless it is the line that
// kind logged last. It reports whether the line was logged.
func launchRecordLogf(kind, format string, args ...any) bool {
	line := fmt.Sprintf(format, args...)
	launchRecordLog.Lock()
	defer launchRecordLog.Unlock()
	if launchRecordLog.last[kind] == line {
		return false
	}
	if launchRecordLog.last == nil {
		launchRecordLog.last = map[string]string{}
	}
	launchRecordLog.last[kind] = line
	teardownLogf("%s", line)
	return true
}

// launchRecordLogReset forgets kind's last failure once that step worked, so
// the same failure coming back is logged again.
func launchRecordLogReset(kind string) {
	launchRecordLog.Lock()
	delete(launchRecordLog.last, kind)
	launchRecordLog.Unlock()
}

// mirrorLaunchRecord copies the live claude pane's command, cwd and session
// onto the head's pane when they differ from what it already holds (have) or
// the command is not yet captured, and returns the record the head pane holds
// afterwards. It runs inside the
// poll's goroutine and costs tmux calls only when something moved.
//
// cmdMissPane is the claude pane whose command a previous call could not
// recover (see launchRecordStale); the returned one replaces it: claudePane
// again when tmux answered this read and there was still nothing, "" otherwise
// (a read tmux did not answer is asked again next poll).
func mirrorLaunchRecord(selfPane, claudePane, cwd, session string, have launchRecord, cmdMissPane string) (launchRecord, string) {
	if selfPane == "" || claudePane == "" {
		return have, cmdMissPane
	}
	cmdMissed := have.cmd == "" && cmdMissPane == claudePane
	if !launchRecordStale(have, cwd, session, cmdMissed) {
		return have, cmdMissPane
	}
	// The command is re-read whenever anything moved: a respawn or a
	// different pane may carry a different one.
	cmd, err := readClaudeCommand(claudePane)
	nextMiss := ""
	if err != nil {
		launchRecordLogf(launchLogCmdRead, "launch-record cmd-read pane=%s err=%v stderr=%q", claudePane, err, tmuxStderr(err))
	} else {
		launchRecordLogReset(launchLogCmdRead)
		if cmd == "" {
			nextMiss = claudePane
		}
	}
	// A new session replaces the cwd outright rather than inheriting the old
	// session's (mergeLaunchRecord).
	want := mergeLaunchRecord(have, launchRecord{cmd: cmd, cwd: cwd, session: session})
	if want == have {
		return have, nextMiss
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
		return have, nextMiss
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	// Output, not Run: only Output fills ExitError.Stderr for tmuxStderr.
	if _, err := exec.CommandContext(ctx, "tmux", args...).Output(); err != nil {
		launchRecordLogf(launchLogWrite, "launch-record write pane=%s err=%v stderr=%q", selfPane, err, tmuxStderr(err))
		return have, nextMiss
	}
	launchRecordLogReset(launchLogWrite)
	return want, nextMiss
}

// tmuxStderr is the stderr tmux printed before exiting non-zero, "" for any
// other failure (a timeout kills it before it says anything). Only
// exec.Cmd.Output fills ExitError.Stderr; after Run it is always "".
func tmuxStderr(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return strings.TrimSpace(string(ee.Stderr))
	}
	return ""
}

// paneState is what tmux says about a pane id: nothing reliable, still there
// (dead or alive), or gone. Unknown is the zero value, so a paneState nobody
// set never reads as "gone" — the answer that adds a claude.
type paneState int

const (
	paneUnknown paneState = iota
	panePresent
	paneAbsent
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

// paneStateOf asks tmux whether pane still exists (dead or alive). An unknown
// answer is logged with what tmux said, since it is what turns `c` into
// "tmux not answering". No pane id is nothing to ask about: unknown, never
// absent, which is the answer that adds a claude.
func paneStateOf(pane string) paneState {
	if pane == "" {
		return paneUnknown
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "list-panes", "-t", pane, "-F", "#{pane_id}").Output()
	st := classifyPaneRead(pane, string(out), err)
	if st == paneUnknown {
		teardownLogf("claude-restart pane-state pane=%s err=%v stderr=%q out=%q", pane, err, tmuxStderr(err), strings.TrimSpace(string(out)))
	}
	return st
}

// deadClaudePanesFormat lists the head's session for pickDeadClaudePane: each
// pane's id, window, whether it is dead, and whether it carries the claude
// command option bin/claudemux (or a recreate) set on claude's pane.
const deadClaudePanesFormat = "#{pane_id} #{window_id} #{pane_dead} #{?" + claudeCmdOption + ",1,0}"

// pickDeadClaudePane picks, from a listing in deadClaudePanesFormat, a dead
// pane that ran claude: one remain-on-exit kept after claude failed. The
// head's own window first, as claudePaneCandidates prefers; the head itself
// (which carries the option too) never. "" when there is none.
func pickDeadClaudePane(listing, self string) string {
	selfWindow := ""
	type pane struct{ id, window string }
	var dead []pane
	for _, line := range strings.Split(listing, "\n") {
		f := strings.Fields(line)
		if len(f) != 4 {
			continue
		}
		if f[0] == self {
			selfWindow = f[1]
			continue
		}
		if f[2] == "1" && f[3] == "1" {
			dead = append(dead, pane{f[0], f[1]})
		}
	}
	for _, p := range dead {
		if p.window == selfWindow {
			return p.id
		}
	}
	if len(dead) > 0 {
		return dead[0].id
	}
	return ""
}

// findDeadClaudePane is pickDeadClaudePane over a fresh read of self's
// session. ok is false when tmux did not answer, which says nothing about
// whether such a pane exists.
func findDeadClaudePane(self string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "list-panes", "-s", "-t", self, "-F", deadClaudePanesFormat).Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		// The listing always includes the head itself: empty is a failure.
		teardownLogf("claude-restart dead-pane list self=%s err=%v stderr=%q", self, err, tmuxStderr(err))
		return "", false
	}
	return pickDeadClaudePane(string(out), self), true
}

// resumeDirFor picks the cwd a resumed claude has to start in. `claude
// --resume <id>` only finds ids under the project dir of its own cwd, and the
// pane's cwd is not always that dir: claude may not chdir on EnterWorktree
// while its transcript moves to the worktree's project dir, and a tool `cd`
// can leave the pane in a subdirectory. So, when the transcript being resumed
// is known (jsonlPath, not a waiting placeholder), the first of sessionCwd's
// ancestors, then cwd's, then workDir whose Claude project-dir encoding
// matches the transcript's directory wins — claudeCwdFor's rule, which reboot
// restore uses for the same reason. Otherwise cwd as it was, and recreateDir
// falls back to workDir when that is empty or gone.
func resumeDirFor(sessionCwd, cwd, workDir, jsonlPath string) string {
	if jsonlPath == "" || isWaitingTranscript(jsonlPath) {
		return cwd
	}
	want := filepath.Base(filepath.Dir(jsonlPath))
	dirs := append(ancestors(sessionCwd), ancestors(cwd)...)
	for _, dir := range append(dirs, workDir) {
		if dir != "" && claudeProjectDirName(dir) == want {
			return dir
		}
	}
	return cwd
}

// recreateDir picks where a recreated claude starts: cwd while it still
// exists, else the head's own launch dir. cwd is what fireClaudeRestart chose
// — the launch record's cwd (the claude pane's last pane_current_path), else
// the followed session's cwd (m.sessionCwd), and, when resuming, the
// transcript's project dir (resumeDirFor) — or, when it chose nothing, the
// cwd of the launch record merged with the head pane's.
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
// configured height, the launcher's layout (launchLayoutOf), and the shell
// size (shell_size with the project's override; "" for the layout's default).
type headShape struct {
	rows      int
	layout    launchLayout
	shellSize string
}

// launchLayout is config.yml's launch.layout: one of the pane arrangements
// bin/claudemux builds. legalLayouts (config.go) is built from these.
type launchLayout string

const (
	layoutShellRight  launchLayout = "shell-right"
	layoutNoShell     launchLayout = "no-shell"
	layoutShellBottom launchLayout = "shell-bottom"
	layoutHeadBottom  launchLayout = "head-bottom"
)

// launchLayoutOf normalises config.yml's launch.layout the way bin/claudemux
// does: anything it does not know how to build (unset included) is
// shell-right, which is what it then builds.
func launchLayoutOf(layout string) launchLayout {
	if slices.Contains(legalLayouts, layout) {
		return launchLayout(layout)
	}
	return layoutShellRight
}

// declaredShellSize is the shell size the project (.claudemux.yml's
// shell_size) or config.yml (launch.shell_size) sets, the project first, with
// bin/claudemux's shell_size_for precedence: "" when neither sets a legal
// size, so the caller applies its own default (bin/claudemux gives
// shell-bottom 20%, the rest 30%; `t` uses defaultShellSplitSize). Only the
// shell size has a project override.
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
// default's complement. In no-shell the shell is one `t` opened, and
// shape.shellSize is the size `t` used (shellSplitSize, whose default is the
// same 30% as shell-right's), so claude gets that size's complement too.
func claudeShare(shape headShape, dim int) string {
	def := 30
	if shape.layout == layoutShellBottom {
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
//     head-bottom (claude first in the [claude | shell] row), in
//     shell-bottom ([head, claude, shell], claude not last), and in no-shell
//     once `t` has split a shell off claude ([head, [claude | shell]]: the
//     shell takes the whole row). Splitting the head there would halve a
//     head a few rows tall and leave claude a row or two, so split the
//     largest other pane instead, with the new pane before it: stacked (-v)
//     for shell-bottom, side by side (-h) for the rest — the row layouts'
//     shell and `t`'s both sat right of claude — at claudeShare so the shell
//     keeps its size.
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
	beside := recreateSplit{target: largest.id, horizontal: true, before: true, size: claudeShare(shape, largest.width)}
	switch shape.layout {
	case layoutShellBottom:
		// [head, claude, shell]: the shell below grew up into claude's rows.
		return recreateSplit{target: largest.id, before: true, size: claudeShare(shape, largest.height)}
	case layoutShellRight, layoutHeadBottom, layoutNoShell:
		// claude sat left of a shell in one row: the launcher's (shell-right;
		// head-bottom is the same row with the head below it) or the one `t`
		// split off it (no-shell).
		return beside
	default:
		// Not a layout launchLayoutOf returns; the launcher builds
		// shell-right for anything else.
		return beside
	}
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
// bin/claudemux). shQuote is POSIX quoting and tmux runs the line with the
// user's default-shell, so a dir containing a backslash under a fish
// default-shell is not supported — the same limit as the launcher's %q.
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
// rec's command in it, resuming resumeID when non-empty. It starts in cwd
// (rec's cwd when cwd is ""), or in launchDir when that is unknown or no
// longer exists. shape.rows is the head's configured height:
// planRecreateSplit uses it to tell whether the head grew into claude's old
// space, and the head is sized back to it when it did.
func recreateClaudePane(selfPane, launchDir, cwd string, rec launchRecord, resumeID string, shape headShape) claudeRestartMsg {
	if rec.cmd == "" {
		return claudeRestartMsg{note: "no claude pane, and no launch command kept"}
	}
	if !resumeIDOK(resumeID) {
		return claudeRestartMsg{note: "restart refused"}
	}
	if cwd == "" {
		cwd = rec.cwd
	}
	dir := recreateDir(cwd, launchDir, dirExists)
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
		// Without the geometry the plan would split the head blind, which in
		// shell-right leaves claude a row or two.
		teardownLogf("claude-recreate list err=%v stderr=%q", err, tmuxStderr(err))
		return claudeRestartMsg{note: "tmux not answering"}
	}
	plan := planRecreateSplit(selfPane, parsePaneGeoms(listing), shape)
	pane, err := run(recreateSplitArgs(plan, dir)...)
	if err != nil {
		teardownLogf("claude-recreate split target=%s err=%v stderr=%q", plan.target, err, tmuxStderr(err))
		if tmuxStderr(err) == "" {
			// Killed at the deadline, or failed without saying why: the split
			// may have happened all the same, leaving a shell pane whose id
			// nobody was told.
			return claudeRestartMsg{note: "restart failed (check for a stray pane)"}
		}
		return claudeRestartMsg{note: "restart failed"}
	}
	if pane == "" {
		// tmux split but did not say what it made: there may be a shell
		// pane it can no longer be told to remove.
		teardownLogf("claude-recreate split target=%s printed no pane id", plan.target)
		return claudeRestartMsg{note: "restart failed (check for a stray pane)"}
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
	// Cosmetic from here: claude is running, so a failure is logged and the
	// restart still reports success.
	if plan.resizeHead {
		if _, err := run("resize-pane", "-t", selfPane, "-y", strconv.Itoa(shape.rows)); err != nil {
			teardownLogf("claude-recreate resize head=%s err=%v stderr=%q", selfPane, err, tmuxStderr(err))
		}
	}
	if _, err := run("select-pane", "-t", pane); err != nil {
		teardownLogf("claude-recreate select pane=%s err=%v stderr=%q", pane, err, tmuxStderr(err))
	}
	return restartedMsg(pane, resumeID)
}
