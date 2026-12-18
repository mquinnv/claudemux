package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The head's half of reboot restore: keep this session's record fresh.
// See sessionrecord.go for why the record exists.

// sessionRecordInterval is the heartbeat period. It sets how stale the
// interrupted flag can be, and must stay well under lostClusterWindow.
const sessionRecordInterval = 30 * time.Second

// recordWrittenMsg carries the tmux session name the record was written
// under, so teardown can delete exactly that file, and the time the write
// was issued for. A write issued without advancing lastRecordAt (the
// kill-failure rewrite) advances it here, once the write has landed, and
// the landing clears recordRetry.
type recordWrittenMsg struct {
	name string
	at   time.Time
}

// recordRetryMsg asks for one more record write at the next poll (sets
// recordRetry): a write that could not be decided now (see
// writeRecordIfSessionStandsCmd) is retried rather than left to the
// heartbeat's cadence.
type recordRetryMsg struct{}

// recordWriteHealth tracks writeRecordCmd's failures across heartbeats, so
// a failure that repeats every 30s reaches the warning log once, when it
// starts, and again when the writes recover, rather than on every beat.
var recordWriteHealth struct {
	mu      sync.Mutex
	failing string // the failing condition, "" while writes succeed
}

// recordWriteFailed logs one failed record write: to the warning log when
// cond is new (the first failure, or a different one), to the debug log
// when it repeats.
func recordWriteFailed(cond, format string, args ...any) {
	recordWriteHealth.mu.Lock()
	first := recordWriteHealth.failing != cond
	recordWriteHealth.failing = cond
	recordWriteHealth.mu.Unlock()
	if first {
		warnLogf(format+" (repeats go to the debug log until a write lands)", args...)
		return
	}
	teardownLogf(format, args...)
}

// recordWriteSucceeded notes a landed record write, warning once that writes
// recovered when they had been failing.
func recordWriteSucceeded(session string) {
	recordWriteHealth.mu.Lock()
	was := recordWriteHealth.failing
	recordWriteHealth.failing = ""
	recordWriteHealth.mu.Unlock()
	if was != "" {
		warnLogf("record write recovered session=%s (was failing: %s)", session, was)
	}
}

// recordDue reports whether a heartbeat should be written now: inside tmux,
// bound to a session that can be resumed, not tearing down (a write racing
// the teardown's delete would bring the record back), and either a retry is
// owed (recordRetry, which the poll clears as it writes), the interval has
// passed, or the published state or
// defer mark changed — so a record never says Idle about a session that
// died mid-turn a few seconds later, nor loses a blocker typed just before a
// reboot.
func (m model) recordDue(now time.Time) bool {
	if m.selfPane == "" || m.sessionID == "" || m.teardown != teardownIdle {
		return false
	}
	if m.recordRetry || m.lastRecordAt.IsZero() || now.Sub(m.lastRecordAt) >= sessionRecordInterval {
		return true
	}
	return statePublishValue(m.state) != m.lastRecordState || m.recordDeferKey() != m.lastRecordDefer
}

// recordDeferKey is the defer mark and blocker as one comparable value, for
// recordDue's change check.
func (m model) recordDeferKey() string {
	if !isDeferValue(m.deferMark.Raw) {
		return ""
	}
	return m.deferMark.Raw + "\t" + sanitizeDeferReason(m.deferMark.Reason) +
		"\t" + m.deferMark.Link.On + "\t" + m.deferMark.Event.Name
}

// sessionRecordFor builds the record from what the head knows. The session
// name and launch dir come from tmux, in writeRecordCmd, off the Update loop.
func (m model) sessionRecordFor(now time.Time) sessionRecord {
	r := sessionRecord{
		SessionID: m.sessionID,
		ClaudeCwd: claudeCwdFor(m.sessionCwd, m.workDir, m.jsonlPath),
		State:     statePublishValue(m.state),
		Topic:     m.summary.Topic,
		LastSeen:  now.Unix(),
		// The head's own account (multi mode only; "" in single mode). It
		// stands in when the session's @claudemux_account is empty: a pane
		// launched before accounts existed has no option, but its env (no
		// CLAUDE_CONFIG_DIR) still says it runs on ~/.claude. writeRecordCmd
		// lets a non-empty tmux value win.
		Account: m.account,
	}
	// Until this head lands a summary, keep the topic it inherited: writing
	// "" would erase the only copy, and the next restart would start blank.
	if r.Topic == "" {
		r.Topic = m.carriedTopic
	}
	if isDeferValue(m.deferMark.Raw) {
		r.Deferred = true
		r.DeferWait = m.deferMark.Raw == deferWaitValue
		r.DeferReason = sanitizeDeferReason(m.deferMark.Reason)
		if m.deferMark.Link.set() {
			r.DeferOn = m.deferMark.Link.On
		}
		if m.deferMark.Event.set() {
			r.DeferEvent = m.deferMark.Event.Name
			r.DeferEventSince = m.deferMark.Event.Since
		}
	}
	return r
}

// claudeCwdFor picks the directory restore should pass as `-C`: the one
// whose Claude project-dir encoding matches where the transcript actually
// lives. sessionCwd is the transcript's last main-chain cwd, but a tool `cd`
// during the session can leave it inside a subdirectory of where claude was
// actually launched (e.g. `cd cmd/ondeck-head` from a worktree root) —
// claude looks up --resume ids under the project dir of ITS OWN cwd, so
// recording the deeper subdirectory makes restore fail "no conversation
// found" even though the same transcript is one level up. Walk from
// sessionCwd through its ancestors, then workDir, and use the first whose
// encoding matches jsonlPath's own directory name. workDir — the head's
// launch dir, always correct by construction — is the fallback when nothing
// matches, or there is no transcript yet to compare against.
func claudeCwdFor(sessionCwd, workDir, jsonlPath string) string {
	if sessionCwd == "" || jsonlPath == "" {
		return workDir
	}
	want := filepath.Base(filepath.Dir(jsonlPath))
	for _, dir := range append(ancestors(sessionCwd), workDir) {
		if claudeProjectDirName(dir) == want {
			return dir
		}
	}
	return workDir
}

// ancestors returns dir and each of its parents up to (not including) "/".
func ancestors(dir string) []string {
	var out []string
	for dir != "" && dir != "/" && dir != "." {
		out = append(out, dir)
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return out
}

// claudeProjectDirName reproduces Claude Code's project-dir encoding: every
// byte outside [A-Za-z0-9] becomes '-'. encodeProjectPath (session.go) only
// replaces '/' and so mismatches worktree paths, which also carry '.' from
// ".claude/worktrees/...". This is forward-only, used to test a candidate
// cwd against an already-encoded directory name — see transcriptForSession's
// comment for why the encoding isn't safe to reverse in general.
func claudeProjectDirName(absPath string) string {
	b := make([]byte, len(absPath))
	for i := 0; i < len(absPath); i++ {
		c := absPath[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b[i] = c
		default:
			b[i] = '-'
		}
	}
	return string(b)
}

// accountOption is the tmux session option the launcher sets to the claude
// account the session runs on.
const accountOption = "@claudemux_account"

// parseSessionNamePath splits
// "#{session_name}\t#{session_path}\t#{@claudemux_parent}\t#{@claudemux_account}"
// output. Parent and account are optional: empty when the option is unset, and
// absent from older output.
func parseSessionNamePath(out string) (name, path, parent, account string, ok bool) {
	name, rest, found := strings.Cut(strings.TrimRight(out, "\n"), "\t")
	if !found || name == "" {
		return "", "", "", "", false
	}
	path, rest, _ = strings.Cut(rest, "\t")
	if path == "" {
		return "", "", "", "", false
	}
	parent, account, _ = strings.Cut(rest, "\t")
	return name, path, parent, account, true
}

// writeRecordCmd resolves this pane's session name and launch dir and writes
// the record, as of at. Best-effort: a failure returns no message, and the
// next heartbeat tries again — the display never depends on it. A failure
// reaches the warning log once when it starts and once when writes recover
// (recordWriteFailed, recordWriteSucceeded), not on every beat.
func writeRecordCmd(selfPane, dir string, r sessionRecord, at time.Time) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", selfPane,
			"#{session_name}\t#{session_path}\t#{"+parentOption+"}\t#{"+accountOption+"}").Output()
		if err != nil {
			recordWriteFailed("tmux lookup", "record write: tmux lookup failed pane=%s err=%v", selfPane, err)
			return nil
		}
		r, ok := mergeTmuxRecord(r, string(out))
		if !ok {
			recordWriteFailed("unusable lookup", "record write: unusable tmux lookup pane=%s out=%q", selfPane, out)
			return nil
		}
		if err := writeSessionRecord(dir, r); err != nil {
			recordWriteFailed("write", "record write failed session=%s err=%v", r.SessionName, err)
			return nil
		}
		recordWriteSucceeded(r.SessionName)
		return recordWrittenMsg{name: r.SessionName, at: at}
	}
}

// mergeTmuxRecord fills r's tmux-derived fields from writeRecordCmd's
// display-message output. An empty @claudemux_account keeps r.Account (the
// head's own, see sessionRecordFor) rather than erasing it.
func mergeTmuxRecord(r sessionRecord, out string) (sessionRecord, bool) {
	name, path, parent, account, ok := parseSessionNamePath(out)
	if !ok {
		return r, false
	}
	r.SessionName, r.LaunchDir, r.Parent = name, path, parent
	if account != "" {
		r.Account = account
	}
	return r, true
}

// writeRecordIfSessionStandsCmd is writeRecordCmd for a kill that hit its
// teardownKillTimeout deadline without an answer. Unlike an explicit
// killFailedMsg, the deadline does not say the kill failed: it may still
// land, and a record rewritten for a session that then vanishes is offered
// back after a reboot. So it first resolves this pane's session and asks
// has-session (killSessionStillThere); only a session that still answers gets
// its record written. A session has-session reports gone gets none, and the
// warning log says so (a misread there is what would lose the record).
//
// A failed (or empty) lookup, or a has-session that fails in a way
// hasSessionGone does not read as gone, decides nothing: the pane may be gone
// with its session, or tmux was slow. It goes to the warning log and asks for
// a retry (recordRetryMsg): a head still running to receive it is most likely
// one whose session stands, and the next poll writes the record; a head the
// kill took never reads the message. A kill that lands only after that write
// leaves a stale record behind, as a heartbeat written just before it would.
func writeRecordIfSessionStandsCmd(selfPane, dir string, r sessionRecord, at time.Time) tea.Cmd {
	return writeRecordIfSessionStandsThenCmd(selfPane, dir, r, at, nil)
}

// writeRecordIfSessionStandsThenCmd is writeRecordIfSessionStandsCmd that also
// runs onStands (when non-nil) once the session is known to stand, before the
// record is written. The abort uses it to take the session back out of closed/.
func writeRecordIfSessionStandsThenCmd(selfPane, dir string, r sessionRecord, at time.Time, onStands func()) tea.Cmd {
	write := writeRecordCmd(selfPane, dir, r, at)
	return func() tea.Msg {
		out, err := teardownTmuxOutput("display-message", "-p", "-t", selfPane, "#{session_id}")
		session := strings.TrimSpace(out)
		if err != nil || session == "" {
			warnLogf("kill deadline: session lookup for %s failed (id=%q err=%v); retrying the record write at the next poll", selfPane, session, err)
			return recordRetryMsg{}
		}
		standing, err := killSessionStillThere(session)
		if err != nil {
			// tmux could not say whether the session stands: decided as for
			// a failed lookup, by a retry at the next poll.
			warnLogf("kill deadline: has-session for %s (%s) failed: %v; retrying the record write at the next poll", session, selfPane, err)
			return recordRetryMsg{}
		}
		if !standing {
			warnLogf("kill deadline: session %s of %s not standing; record not rewritten", session, selfPane)
			return nil
		}
		if onStands != nil {
			onStands()
		}
		return write()
	}
}
