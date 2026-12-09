package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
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
//
// A pane the head itself started has the head's line as its start command:
// a recreate's `cd '<dir>' && exec <cmd>`, and a `--resume <id>` after the
// command when it resumed. Both are the head's additions, not the command,
// and are stripped: a respawn from a command that kept them would run
// `exec cd …` (not a program) or pass --resume twice.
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
	s = strings.TrimPrefix(stripCdPrefix(s), "exec ")
	if fields := strings.Fields(s); len(fields) >= 2 &&
		filepath.Base(fields[0]) == "claudemux-head" && fields[1] == "boot" {
		if _, after, ok := strings.Cut(s, " -- "); ok {
			s = after
		}
	}
	return stripResume(strings.TrimSpace(s))
}

// stripCdPrefix drops a leading `cd <dir> && ` that recreateRespawnArgs put
// in front of the command, dir quoted the way shQuote quotes it. Anything
// else is returned as it was.
func stripCdPrefix(s string) string {
	rest, ok := strings.CutPrefix(s, "cd '")
	if !ok {
		return s
	}
	// Past the closing quote; shQuote writes an embedded quote as '\''.
	i := 0
	for {
		j := strings.IndexByte(rest[i:], '\'')
		if j < 0 {
			return s
		}
		i += j + 1
		if !strings.HasPrefix(rest[i:], `\''`) {
			break
		}
		i += 3
	}
	if after, ok := strings.CutPrefix(rest[i:], " && "); ok {
		return after
	}
	return s
}

// stripResume drops a trailing `--resume <id>` that respawnArgs appended.
func stripResume(s string) string {
	i := strings.LastIndex(s, " --resume ")
	if i < 0 {
		return s
	}
	id := s[i+len(" --resume "):]
	if id == "" || strings.ContainsAny(id, " \t") || !resumeIDOK(id) {
		return s
	}
	return strings.TrimSpace(s[:i])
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
	return []string{"respawn-pane", "-k", "-t", pane, tmuxLiteral(line)}, true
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
// ("", nil) means tmux answered both reads with nothing: the pane has no
// claude command to recover, or the pane does not exist — tmux 3.8 answers
// show-option -q and display-message on a missing pane with exit 0 and no
// output, so the two cannot be told apart here. Callers that need to know
// ask paneStateOf (restartClaudeCmd does before it respawns a pane it did not
// just see listed). A non-nil error means the reads failed — tmux gave no
// answer, or said why not — which says nothing about the command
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
// whose base name starts with "claude" (`claude`, `/opt/claude`,
// `claude-beta`, `env X=1 claude`, `op run … -- /path/claude`, and the
// command a `claudemux-head boot -- …` holder wraps). claudemux's own
// binaries (`claudemux`, `claudemux-head`) and a `-n claudemux` project name
// are not claude: a pane they started, or a shell whose start command merely
// mentions them, must not be respawned as claude.
func namesClaude(cmd string) bool {
	for _, f := range strings.Fields(cmd) {
		base := filepath.Base(f)
		if strings.HasPrefix(base, "claude") && !strings.HasPrefix(base, "claudemux") {
			return true
		}
	}
	return false
}

// restartRequest is everything restartClaudeCmd needs, copied out of the
// model when `c c` or `c n` fires (fireClaudeRestart).
type restartRequest struct {
	selfPane  string
	paneDir   string // the pane-map dir (mappedTranscriptFrom)
	launchDir string // the head's own launch dir: where a recreated claude starts when its cwd is gone
	// cwd is where a recreated claude should start, before the resume dir
	// is worked out: the launch record's cwd when it is the restarted
	// session's (cwdFor), else the followed session's; "" for the merged
	// record's (see recreateClaudePane).
	cwd      string
	lastPane string // the claude pane the head last saw (m.claudePane)
	resumeID string // the session to resume, "" for a fresh claude
	rec      launchRecord
	shape    headShape
	// For resumeDirFor, worked out on the recreate path only (a respawn
	// keeps its pane's cwd): the followed session's cwd, the resumed
	// session's transcript when the head has it in hand ("" to look it up by
	// id under projectsDir).
	sessionCwd  string
	transcript  string
	projectsDir string
}

// restartClaudeCmd respawns (or, when tmux removed it, recreates) the
// session's claude pane, resuming req.resumeID when it is non-empty.
//
// The pane is resolved at fire time, the way teardownSendCmd does, so it is
// the pane whose transcript the head follows now. That resolution cannot
// cover a claude that has already exited: listPanes drops dead panes, so a
// crashed claude — kept on screen by remain-on-exit=failed — has no live
// candidate, though its pane is still there to respawn into. lastPane, the
// head's last sighting of it, is the fallback; with no lastPane (a head
// re-executed after claude crashed never saw it) the session is searched for
// a pane carrying the claude command option instead (findClaudePane): a dead
// one, or a live one momentarily running something else (a shell right after
// a respawn, $EDITOR), which the live listing does not count as claude. Both
// are respawned in place, as `c` on a live claude is.
//
// A claude that exited cleanly leaves no pane at all (remain-on-exit=failed
// keeps only failures). Then there is nothing to respawn, and a new claude
// pane is split into the head's window from rec, the launch record the head
// keeps on its own pane (see clauderecreate.go). That is the one path that
// adds a claude rather than replacing one, so it is taken only on positive
// evidence: tmux answered, listed no live claude, said lastPane is gone (or
// there is no lastPane and no pane carrying the claude command in the
// session), and a claude has run here (claudeGoneFrom — with no lastPane, the
// launch record must name a session). One exception: with no lastPane and no
// tagged pane, a fresh start (`n`) needs only the record's command: a record
// without a session (a claude that exited before a following head mirrored
// one; any pinned head, which never mirrors) would otherwise leave `c n`
// refused for good. A tmux that did not answer, or a session whose claude has
// not started yet (a shell or the op_env `boot` holder), gets a note instead
// of a second claude.
//
// A pane found not to be claude's on the way (planRespawn: no claude command
// of its own, live, running something other than `claude` — a user's `node`
// dev server the candidate rule counts as claude, or the shell the poll bound
// to while one ran) is left alone and the search goes on as if it were not
// there: lastPane among them counts as no lastPane, and the recreate needs
// the record's evidence. It never ends the restart by itself, which once left
// `c` refusing until the head was re-executed.
func restartClaudeCmd(req restartRequest) tea.Cmd {
	return func() tea.Msg {
		selfPane, lastPane, resumeID, rec := req.selfPane, req.lastPane, req.resumeID, req.rec
		if selfPane == "" {
			return claudeRestartMsg{note: "no claude pane"}
		}
		// listPanes always lists the head itself, so empty is a failed read.
		listing, err := listPanesErr(selfPane)
		if listing == "" {
			teardownLogf("claude-restart list-panes self=%s err=%v stderr=%q", selfPane, err, tmuxStderr(err))
			return claudeRestartMsg{note: "tmux not answering"}
		}
		// notClaudes is the panes found not to be claude's on the way (a
		// user's `node` dev server the live candidate rule counts as claude,
		// a shell the poll bound to): they are neither respawned nor counted
		// as a live claude below.
		var notClaudes []string
		// try decides about pane before anything is respawned: respawn it or
		// give up with a note (done), or go on with pane counted as not
		// claude's.
		try := func(pane string, vouched bool) (claudeRestartMsg, bool) {
			cmd, src, v := planRespawn(pane, rec, vouched)
			switch v {
			case respawnGo:
				return execRespawn(pane, resumeID, cmd, src), true
			case respawnUnknown:
				return claudeRestartMsg{note: "tmux not answering"}, true
			case respawnNoCommand:
				return claudeRestartMsg{note: "no launch command for the claude pane"}, true
			}
			teardownLogf("claude-restart pane=%s is not claude's; not respawned", pane)
			notClaudes = append(notClaudes, pane)
			return claudeRestartMsg{}, false
		}
		// Any live claude pane, mapped or not: bindCandidates reports the
		// preferred candidate's id even before the hook has mapped it.
		if mapped, _, p, ok := mappedTranscriptFrom(listing, selfPane, req.paneDir); ok && p != "" {
			// A pane running `claude` is claude's, and so is one claude's hook
			// has mapped (a node-shimmed claude). An unmapped one running
			// `node` may be a user's dev server, which the candidate rule
			// cannot tell apart from a node-shimmed claude (planRespawn asks
			// tmux).
			if msg, done := try(p, mapped != "" || paneCommandIn(listing, p) == "claude"); done {
				return msg
			}
		}
		// last is lastPane unless it was just found not to be claude's: the
		// poll's binding can be a `node` candidate that is not.
		last := lastPane
		if slices.Contains(notClaudes, last) {
			last = ""
		}
		if last != "" {
			switch paneStateOf(last) {
			case panePresent:
				// A dead pane remain-on-exit kept (or one still starting):
				// respawn into it. Not vouched for: lastPane follows the
				// poll's candidate, which can be a pane that is not claude's.
				if msg, done := try(last, false); done {
					return msg
				}
				last = ""
			case paneAbsent:
				// Removed: fall through to the recreate.
			default:
				// paneStateOf has logged what tmux said.
				return claudeRestartMsg{note: "tmux not answering"}
			}
		}
		if last == "" {
			// No claude pane known (a re-executed head never saw one, or the
			// one it had is not claude's): a crashed claude's corpse may still
			// be on screen, or claude's live pane may be running something
			// else for the moment, and splitting beside either would leave two.
			p, dead, ok := findClaudePane(selfPane)
			if !ok {
				return claudeRestartMsg{note: "tmux not answering"}
			}
			if p != "" && !slices.Contains(notClaudes, p) {
				teardownLogf("claude-restart found claude pane=%s dead=%v", p, dead)
				// It carries the claude command option: claude's.
				if msg, done := try(p, true); done {
					return msg
				}
			}
		}
		// The panes that are not claude's leave the listing: none of them is
		// a live claude, and a lastPane among them is not one that went away
		// (last is "" for it, so the record has to say a claude ran here).
		listing = listingWithout(listing, notClaudes)
		headRec, readErr := readLaunchRecord(selfPane)
		full := mergeLaunchRecord(headRec, rec)
		if readErr != nil && (full.cmd == "" || (last == "" && full.session == "")) {
			// The head pane's record is what the decision below rests on
			// (that a claude ran here, and how to start one), and tmux did
			// not say what it holds.
			return claudeRestartMsg{note: "tmux not answering"}
		}
		if !claudeGoneFrom(headPoll{ok: true, listing: listing}, selfPane, last, full) {
			// Reaching here with no last pane, findClaudePane answered and
			// found no pane carrying the claude command, and the listing has
			// no live claude candidate.
			noClaude := last == "" && len(claudePaneCandidates(listing, selfPane)) == 0
			switch {
			case last == "" && full.session == "" && full.cmd == "":
				// Nothing says a claude ever ran here, nor how to start one.
				return claudeRestartMsg{note: "no claude pane, and no launch record kept"}
			case noClaude && full.session == "" && resumeID != "":
				// A resume needs the record to name the session that ran here.
				return claudeRestartMsg{note: "no session recorded — n to start fresh"}
			case noClaude && full.session == "" && full.cmd != "":
				// A claude that exited before a following head mirrored its
				// session, or any pinned head (which never mirrors one): the
				// record has a command but no session, so claudeGoneFrom
				// cannot call claude gone. A fresh start (`n`) is safe on what
				// tmux did say — no live claude, no pane tagged as claude's —
				// whereas a launch whose claude has not started yet has its
				// pane tagged before anything runs in it (bin/claudemux tags it
				// right after starting the head), and is respawned in place
				// above. Without this, `c n` said "no claude pane yet" forever.
				teardownLogf("claude-restart fresh start: no claude pane, record has no session")
			case len(notClaudes) > 0:
				return claudeRestartMsg{note: notClaudesNote(notClaudes[0])}
			default:
				return claudeRestartMsg{note: "no claude pane yet"}
			}
		}
		return recreateClaudePane(selfPane, req.launchDir, recreateCwd(req), full, resumeID, req.shape)
	}
}

// recreateCwd is where a recreated claude starts, before recreateDir checks
// it still exists: req.cwd, moved to where `claude --resume` finds the
// transcript when resuming (resumeDirFor). The followed session's transcript
// comes with the request; the launch record's session's (a head re-executed
// after its claude went) is looked up by id here, off the UI goroutine,
// since it globs every project dir.
func recreateCwd(req restartRequest) string {
	if req.resumeID == "" {
		return req.cwd
	}
	transcript := req.transcript
	if transcript == "" {
		path, ok := transcriptForSession(req.projectsDir, req.resumeID)
		if ok {
			transcript = path
		} else {
			teardownLogf("claude-recreate transcript lookup session=%s projects=%s: none found; starting in %q", req.resumeID, req.projectsDir, req.cwd)
		}
	}
	return resumeDirFor(req.sessionCwd, req.cwd, req.launchDir, transcript)
}

// respawnVerdict is planRespawn's decision about a pane.
type respawnVerdict int

const (
	// respawnUnknown: tmux did not say enough to decide. The zero value, so
	// a verdict nobody set never respawns a pane nor lets a split happen.
	respawnUnknown respawnVerdict = iota
	// respawnGo: the pane is claude's and there is a command to run in it.
	respawnGo
	// respawnNoCommand: the pane is claude's, but no command is known.
	respawnNoCommand
	// respawnNotClaudes: the pane is not claude's (no claude command of its
	// own, live, and running something other than `claude`).
	respawnNotClaudes
)

// planRespawn decides, before anything is respawned, whether pane is
// claude's and which command to run in it: the one recorded on the pane (its
// @claudemux_claude_cmd option, else the pane_start_command tmux remembers —
// see readClaudeCommand), else rec's (the head pane's copy, which outlives a
// pane whose option was lost); src names which.
//
// A pane with a claude command of its own is claude's. One without is
// claude's only when vouched (the caller saw it carry the claude command
// option, or run `claude`) or when tmux says it is dead or running `claude`
// now (paneKind). Anything else — a `node` dev server in the shell pane,
// which the live candidate rule counts as claude, or a shell — is a user's,
// and respawn-pane -k would kill what runs there: respawnNotClaudes, which
// restartClaudeCmd takes as a pane to leave alone, not as the end of the
// restart. A read tmux did not answer is respawnUnknown.
func planRespawn(pane string, rec launchRecord, vouched bool) (cmd, src string, v respawnVerdict) {
	cmd, err := readClaudeCommand(pane)
	if err != nil {
		teardownLogf("claude-restart cmd-read pane=%s err=%v stderr=%q", pane, err, tmuxStderr(err))
	}
	if cmd != "" {
		return cmd, "pane", respawnGo
	}
	if err != nil && rec.cmd == "" {
		// The pane may well have a command; tmux did not say.
		return "", "", respawnUnknown
	}
	if !vouched {
		claudes, ok := paneKind(pane)
		switch {
		case !ok:
			return "", "", respawnUnknown
		case !claudes && err != nil:
			// It may carry the claude command option tmux did not show.
			return "", "", respawnUnknown
		case !claudes:
			teardownLogf("claude-restart pane=%s has no claude command and is not claude's", pane)
			return "", "", respawnNotClaudes
		}
	}
	if rec.cmd == "" {
		return "", "", respawnNoCommand
	}
	return rec.cmd, "head-record", respawnGo
}

// notClaudesNote is the note for a restart that found pane not claude's and
// had nothing else to restart.
func notClaudesNote(pane string) string {
	return "pane " + pane + " is not claude's — not restarted"
}

// listingWithout is listing (listPanes' format, the pane id first on each
// line) without panes' lines.
func listingWithout(listing string, panes []string) string {
	if len(panes) == 0 {
		return listing
	}
	var kept []string
	for _, line := range strings.Split(listing, "\n") {
		if f := strings.Fields(line); len(f) > 0 && slices.Contains(panes, f[0]) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// execRespawn replaces pane's program with cmd (planRespawn's), resuming
// resumeID when it is non-empty.
func execRespawn(pane, resumeID, cmd, src string) claudeRestartMsg {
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
	// The pane changed under the shared poll's snapshot (see
	// lastLocalTmuxWrite).
	noteTmuxWrite()
	return restartedMsg(pane, resumeID)
}

// paneKind asks tmux whether pane is dead (a claude remain-on-exit kept) or
// running `claude` (claudes). A live pane running anything else — a shell,
// `node` — is not claude's. ok is false when tmux did not say: a failed read,
// or no output (tmux 3.8 answers display-message on a missing pane with exit 0
// and nothing), which says nothing either way — not even that a split is safe.
func paneKind(pane string) (claudes, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", pane, "#{pane_dead} #{pane_current_command}").Output()
	f := strings.Fields(string(out))
	if err != nil || len(f) == 0 {
		teardownLogf("claude-restart pane-kind pane=%s err=%v stderr=%q out=%q", pane, err, tmuxStderr(err), strings.TrimSpace(string(out)))
		return false, false
	}
	return f[0] == "1" || (len(f) == 2 && f[1] == "claude"), true
}

// paneCommandIn is pane's current command in a listPanes listing ("%pane
// @window command path"), "" when pane is not listed.
func paneCommandIn(listing, pane string) string {
	for _, line := range strings.Split(listing, "\n") {
		if f := strings.Fields(line); len(f) >= 3 && f[0] == pane {
			return f[2]
		}
	}
	return ""
}

// restartedMsg is the success outcome for claude started in pane.
func restartedMsg(pane, resumeID string) claudeRestartMsg {
	if resumeID != "" {
		return claudeRestartMsg{note: "resuming claude…", pane: pane}
	}
	return claudeRestartMsg{note: "restarting claude…", pane: pane}
}
