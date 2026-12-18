package main

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSessionRecordCarriesDeferLink: the link options die with tmux too, so
// the record keeps the blocker's name for restore. Not the seen flag: after a
// reboot the blocker must be seen working again (deferRelinkArgs).
func TestSessionRecordCarriesDeferLink(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := model{sessionID: "abc", workDir: "/p/x", deferMark: deferMark{
		Raw: "1", Reason: "phenix-2", Link: deferLink{On: "phenix-2", Created: "1762999000"}, Seen: true}}
	r := m.sessionRecordFor(now)
	if r.DeferOn != "phenix-2" {
		t.Errorf("linked record = %q, want phenix-2", r.DeferOn)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "defer_on_seen") {
		t.Errorf("record json carries the seen flag: %s", b)
	}
	var back sessionRecord
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.DeferOn != "phenix-2" {
		t.Errorf("round trip = %q, want phenix-2", back.DeferOn)
	}
	m.deferMark = deferMark{Raw: "1", Reason: "Jean"}
	r = m.sessionRecordFor(now)
	if r.DeferOn != "" {
		t.Errorf("unlinked record = %q, want empty", r.DeferOn)
	}
	if b, _ := json.Marshal(r); strings.Contains(string(b), "defer_on") {
		t.Errorf("unlinked record json has link fields: %s", b)
	}
}

// TestRecordDueOnLinkChange: linking writes the record at once even when mark
// and reason are unchanged. The blocker being seen does not: the record no
// longer carries that flag.
func TestRecordDueOnLinkChange(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := model{selfPane: "%1", sessionID: "abc", lastRecordAt: now,
		deferMark: deferMark{Raw: "1", Reason: "CI"}}
	m.lastRecordState = statePublishValue(m.state)
	m.lastRecordDefer = m.recordDeferKey()
	if m.recordDue(now.Add(time.Second)) {
		t.Fatal("due with nothing changed")
	}
	m.deferMark.Link = deferLink{On: "phenix-2", Created: "1762999000"}
	if !m.recordDue(now.Add(time.Second)) {
		t.Fatal("not due after link set")
	}
	m.lastRecordDefer = m.recordDeferKey()
	m.deferMark.Seen = true
	if m.recordDue(now.Add(time.Second)) {
		t.Fatal("due after blocker seen; the record does not carry the seen flag")
	}
}

func TestRecordDue(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	base := model{selfPane: "%1", sessionID: "abc", state: State{Kind: StateIdle}}

	if !base.recordDue(now) {
		t.Error("never written: want due")
	}
	m := base
	m.lastRecordAt, m.lastRecordState = now.Add(-10*time.Second), "Idle"
	if m.recordDue(now) {
		t.Error("10s since write, same state: want not due")
	}
	m.lastRecordAt = now.Add(-30 * time.Second)
	if !m.recordDue(now) {
		t.Error("30s since write: want due")
	}
	m.lastRecordAt = now.Add(-5 * time.Second)
	m.state = State{Kind: StateThinking}
	if !m.recordDue(now) {
		t.Error("state changed: want due")
	}

	for name, mm := range map[string]model{
		"no pane":    {sessionID: "abc"},
		"no session": {selfPane: "%1"},
		"teardown":   {selfPane: "%1", sessionID: "abc", teardown: teardownExiting},
	} {
		if mm.recordDue(now) {
			t.Errorf("%s: want not due", name)
		}
	}
}

func TestSessionRecordFor(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	// jsonlPath's directory is the already-encoded project dir for
	// "/p/x/.claude/worktrees/w" (dots and slashes both become '-').
	m := model{
		sessionID: "abc", sessionCwd: "/p/x/.claude/worktrees/w", workDir: "/p/x",
		jsonlPath: "/home/u/.claude/projects/-p-x--claude-worktrees-w/abc.jsonl",
		state:     State{Kind: StateTool, ToolName: "Bash"}, summary: Summary{Topic: "Fix it"},
	}
	r := m.sessionRecordFor(now)
	want := sessionRecord{SessionID: "abc", ClaudeCwd: "/p/x/.claude/worktrees/w",
		State: "Tool:Bash", Topic: "Fix it", LastSeen: now.Unix()}
	if r != want {
		t.Errorf("got %+v, want %+v", r, want)
	}
	m.sessionCwd = ""
	if r := m.sessionRecordFor(now); r.ClaudeCwd != "/p/x" {
		t.Errorf("no sessionCwd: cwd = %q, want workDir", r.ClaudeCwd)
	}
}

// TestClaudeCwdFor covers the three cases sessionRecordFor's ClaudeCwd
// choice can land on: a tool `cd` left sessionCwd inside a subdirectory of
// where claude actually resumes, sessionCwd is already that directory, and
// no candidate matches at all.
func TestClaudeCwdFor(t *testing.T) {
	worktreeJSONL := "/home/u/.claude/projects/-p-x--claude-worktrees-w/abc.jsonl"

	t.Run("subdir cwd resolves to the ancestor that matches", func(t *testing.T) {
		got := claudeCwdFor("/p/x/.claude/worktrees/w/cmd/sub", "/p/x", worktreeJSONL)
		if want := "/p/x/.claude/worktrees/w"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("worktree cwd matching its own project dir stays", func(t *testing.T) {
		got := claudeCwdFor("/p/x/.claude/worktrees/w", "/p/x", worktreeJSONL)
		if want := "/p/x/.claude/worktrees/w"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("no match falls back to workDir", func(t *testing.T) {
		got := claudeCwdFor("/elsewhere/entirely", "/p/x", worktreeJSONL)
		if want := "/p/x"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("empty jsonlPath falls back to workDir", func(t *testing.T) {
		got := claudeCwdFor("/p/x/.claude/worktrees/w", "/p/x", "")
		if want := "/p/x"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("empty sessionCwd falls back to workDir", func(t *testing.T) {
		got := claudeCwdFor("", "/p/x", worktreeJSONL)
		if want := "/p/x"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

func TestClaudeProjectDirName(t *testing.T) {
	got := claudeProjectDirName("/p/x/.claude/worktrees/w")
	if want := "-p-x--claude-worktrees-w"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestRecordWrittenMsgDeletesRenamedRecord covers finding 2(b): a tmux
// session renamed within lostClusterWindow of a reboot leaves a record
// under its old name too (the head hasn't heartbeat since the rename), and
// both would point at the same session_id — selectLost's dedupe (2a) covers
// that, but deleting the stale file here means it never gets that far.
func TestRecordWrittenMsgDeletesRenamedRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := sessionRecordDir()
	if err := writeSessionRecord(dir, sessionRecord{SessionName: "old", SessionID: "x", LastSeen: 1}); err != nil {
		t.Fatal(err)
	}
	oldPath := sessionRecordFile(dir, "old")

	m := model{recordName: "old"}
	next, _ := m.Update(recordWrittenMsg{name: "new"})
	m = next.(model)

	if m.recordName != "new" {
		t.Errorf("recordName = %q, want \"new\"", m.recordName)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Errorf("old record still present: err = %v, want NotExist", err)
	}
}

// The very first heartbeat (recordName "") has nothing to delete, and a
// repeat heartbeat under the same name must not delete the file it just
// wrote.
func TestRecordWrittenMsgNoDeleteWhenNameUnchanged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := sessionRecordDir()
	if err := writeSessionRecord(dir, sessionRecord{SessionName: "same", SessionID: "x", LastSeen: 1}); err != nil {
		t.Fatal(err)
	}
	path := sessionRecordFile(dir, "same")

	m := model{recordName: "same"}
	next, _ := m.Update(recordWrittenMsg{name: "same"})
	m = next.(model)

	if m.recordName != "same" {
		t.Errorf("recordName = %q, want \"same\"", m.recordName)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("record deleted on unchanged name: %v", err)
	}
}

func TestParseSessionNamePath(t *testing.T) {
	name, path, parent, _, ok := parseSessionNamePath("remix-2\t/Users/m/Projects/remix\n")
	if !ok || name != "remix-2" || path != "/Users/m/Projects/remix" || parent != "" {
		t.Errorf("got %q %q %q %v", name, path, parent, ok)
	}
	for _, bad := range []string{"", "\t/p", "name-only"} {
		if _, _, _, _, ok := parseSessionNamePath(bad); ok {
			t.Errorf("parseSessionNamePath(%q) ok, want failure", bad)
		}
	}
}

// TestSessionRecordCarriesDefer: the defer mark lives only on the tmux
// session, so the record must carry it for restore to put it back.
func TestSessionRecordCarriesDefer(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := model{sessionID: "abc", workDir: "/p/x", deferMark: deferMark{Raw: "1", Reason: " waiting on\tJean "}}
	r := m.sessionRecordFor(now)
	if !r.Deferred || r.DeferReason != "waiting on Jean" {
		t.Errorf("deferred record = %v %q, want true %q", r.Deferred, r.DeferReason, "waiting on Jean")
	}
	if r.DeferWait {
		t.Error("a user defer recorded as a handoff wait")
	}
	m.deferMark.Raw = deferWaitValue
	if r := m.sessionRecordFor(now); !r.Deferred || !r.DeferWait {
		t.Errorf("handoff wait record = %v %v, want deferred and wait", r.Deferred, r.DeferWait)
	}
	m.deferMark.Raw = ""
	if r := m.sessionRecordFor(now); r.Deferred || r.DeferReason != "" {
		t.Errorf("undeferred record = %v %q, want false \"\"", r.Deferred, r.DeferReason)
	}
}

// TestRecordDueOnDeferChange: toggling defer (or retyping the blocker)
// writes the record at once rather than waiting out the interval.
func TestRecordDueOnDeferChange(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := model{selfPane: "%1", sessionID: "abc", lastRecordAt: now}
	m.lastRecordState = statePublishValue(m.state)
	if m.recordDue(now.Add(time.Second)) {
		t.Fatal("due with nothing changed")
	}
	m.deferMark.Raw, m.deferMark.Reason = "1", "CI"
	if !m.recordDue(now.Add(time.Second)) {
		t.Fatal("not due after defer set")
	}
	m.lastRecordDefer = m.recordDeferKey()
	m.deferMark.Reason = "review"
	if !m.recordDue(now.Add(time.Second)) {
		t.Fatal("not due after blocker changed")
	}
}

func TestParseSessionNamePathParent(t *testing.T) {
	name, path, parent, _, ok := parseSessionNamePath("beejax\t/Users/x/beejax\tiai-admin\n")
	if !ok || name != "beejax" || path != "/Users/x/beejax" || parent != "iai-admin" {
		t.Errorf("got %q %q %q %v", name, path, parent, ok)
	}
	// An unset option expands to an empty third field.
	_, _, parent, _, ok = parseSessionNamePath("beejax\t/Users/x/beejax\t\n")
	if !ok || parent != "" {
		t.Errorf("empty parent: got %q %v", parent, ok)
	}
}

func TestWriteRecordReadsAccountOption(t *testing.T) {
	_, _, parent, account, ok := parseSessionNamePath("s\t/p\tpar\tbespoke\n")
	if !ok || parent != "par" || account != "bespoke" {
		t.Errorf("got parent=%q account=%q ok=%v", parent, account, ok)
	}
	_, _, parent, account, ok = parseSessionNamePath("s\t/p\t\t\n")
	if !ok || parent != "" || account != "" {
		t.Errorf("unset options: got parent=%q account=%q ok=%v", parent, account, ok)
	}
	_, _, _, account, ok = parseSessionNamePath("s\t/p\tpar\n")
	if !ok || account != "" {
		t.Errorf("old output: got account=%q ok=%v", account, ok)
	}
}

func TestSessionRecordAccountRoundTrip(t *testing.T) {
	b, err := json.Marshal(sessionRecord{SessionName: "a", Account: "bespoke"})
	if err != nil {
		t.Fatal(err)
	}
	var got sessionRecord
	if err := json.Unmarshal(b, &got); err != nil || got.Account != "bespoke" {
		t.Errorf("round trip: %+v %v", got, err)
	}
	var old sessionRecord
	if err := json.Unmarshal([]byte(`{"session_name":"a"}`), &old); err != nil || old.Account != "" {
		t.Errorf("old json: %+v %v", old, err)
	}
}

// writeRecordIfSessionStandsCmd against a private tmux server (as in
// TestEndRequestArgsAgainstRealTmux): while the pane's session stands the
// record is written; once the session is killed nothing is written and the
// cmd answers nil, so a kill deadline never resurrects a record for a session
// that is gone. A second session keeps the server up, so the miss is the
// killed session's and not a dead server's.
func TestWriteRecordIfSessionStandsAgainstRealTmux(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	// Not t.TempDir(): this test's long name would push the socket path past
	// the unix socket length limit.
	sockDir, err := os.MkdirTemp("", "cmx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s")
	must := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(tmuxBin, append([]string{"-S", sock}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	must("-f", "/dev/null", "new-session", "-d", "-s", "alpha", "-x", "80", "-y", "24", "sleep 600")
	t.Cleanup(func() { exec.Command(tmuxBin, "-S", sock, "kill-server").Run() })
	must("new-session", "-d", "-s", "keeper", "-x", "80", "-y", "24", "sleep 600")
	pane := strings.TrimSpace(must("display-message", "-p", "-t", "alpha:0.0", "#{pane_id}"))

	// The cmd runs plain `tmux`: a shim first on PATH pins it to the private
	// server, so the user's own server is never touched.
	bin := t.TempDir()
	shim := "#!/bin/sh\nexec '" + tmuxBin + "' -S '" + sock + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX", "")
	// The killed session's warnings must not reach the real home's log.
	t.Setenv(warnLogDirEnv, t.TempDir())

	now := time.Unix(1_800_000_000, 0)
	r := sessionRecord{SessionID: "abc", State: "exiting", LastSeen: now.Unix()}

	t.Run("session stands", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "records")
		msg := writeRecordIfSessionStandsCmd(pane, dir, r, now)()
		got, ok := msg.(recordWrittenMsg)
		if !ok || got.name != "alpha" || !got.at.Equal(now) {
			t.Fatalf("msg = %#v, want recordWrittenMsg for alpha", msg)
		}
		data, err := os.ReadFile(sessionRecordFile(dir, "alpha"))
		if err != nil {
			t.Fatalf("record not written: %v", err)
		}
		var back sessionRecord
		if err := json.Unmarshal(data, &back); err != nil || back.SessionName != "alpha" || back.SessionID != "abc" {
			t.Errorf("record = %s (err %v), want alpha/abc", data, err)
		}
	})

	t.Run("session killed", func(t *testing.T) {
		warnDir := t.TempDir()
		t.Setenv(warnLogDirEnv, warnDir)
		must("kill-session", "-t", "alpha")
		dir := filepath.Join(t.TempDir(), "records")
		// The killed session's pane no longer resolves, so the lookup fails
		// and decides nothing: a retry is asked for (a head the kill took
		// never reads it) and nothing is written now.
		if msg := writeRecordIfSessionStandsCmd(pane, dir, r, now)(); msg != (recordRetryMsg{}) {
			t.Errorf("msg = %#v, want recordRetryMsg for a killed session's failed lookup", msg)
		}
		if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
			t.Errorf("record dir holds %d entries, want nothing written", len(entries))
		} else if err != nil && !os.IsNotExist(err) {
			t.Errorf("reading record dir: %v", err)
		}
		w, err := os.ReadFile(filepath.Join(warnDir, warnLogName))
		if lines := strings.Split(strings.TrimSpace(string(w)), "\n"); err != nil || len(lines) != 1 ||
			!strings.Contains(lines[0], "session lookup for "+pane+" failed") {
			t.Errorf("warning log = %q (err %v), want one line saying the lookup failed", w, err)
		}
	})
}

// The kill deadline's record check, against the fake tmux: a lookup that
// answers and a has-session that reports the session gone write no record,
// ask for no retry, and say so in the warning log, once.
func TestWriteRecordIfSessionStandsNotStandingWarns(t *testing.T) {
	fakeEndTmux(t, "") // has-session reports "can't find session"
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	dir := filepath.Join(t.TempDir(), "records")
	now := time.Unix(1_800_000_000, 0)
	r := sessionRecord{SessionID: "abc", State: "exiting", LastSeen: now.Unix()}
	if msg := writeRecordIfSessionStandsCmd("%0", dir, r, now)(); msg != nil {
		t.Errorf("msg = %#v, want nil", msg)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("record dir stat err = %v, want nothing written", err)
	}
	w, err := os.ReadFile(filepath.Join(warnDir, warnLogName))
	if lines := strings.Split(strings.TrimSpace(string(w)), "\n"); err != nil || len(lines) != 1 ||
		!strings.Contains(lines[0], "session 0 of %0 not standing; record not rewritten") {
		t.Errorf("warning log = %q (err %v), want one line saying the session is not standing", w, err)
	}
}

// hasSessionGone against what a real tmux prints, on private sockets only
// (never the user's server): a socket that does not exist, and a socket
// file nothing listens on, both read as gone.
func TestHasSessionGoneAgainstRealTmux(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	// Not t.TempDir(): its long path could pass the unix socket length limit.
	dir, err := os.MkdirTemp("", "cmx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	dead := filepath.Join(dir, "dead")
	l, err := net.Listen("unix", dead)
	if err != nil {
		t.Fatal(err)
	}
	// Closing a unix listener unlinks its socket file by default: keep it,
	// so the file stays with nothing listening on it (ECONNREFUSED).
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	for _, c := range []struct{ name, sock string }{
		{"missing socket", filepath.Join(dir, "missing")},
		{"socket nothing listens on", dead},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command(tmuxBin, "-S", c.sock, "has-session", "-t", "x")
			cmd.Env = append(os.Environ(), "TMUX=")
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("has-session on %s succeeded", c.sock)
			}
			if !hasSessionGone(string(out)) {
				t.Errorf("hasSessionGone(%q) = false, want gone", out)
			}
		})
	}
}

// A record write failing every heartbeat reaches the warning log once when
// it starts, again when the condition changes, and once when writes
// recover; the repeats go to the debug log only.
func TestRecordWriteWarnsOncePerCondition(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(warnLogDirEnv, dir)
	resetRecordWriteHealth(t)

	recordWriteFailed("tmux lookup", "lookup failed %d", 1)
	recordWriteFailed("tmux lookup", "lookup failed %d", 2)
	recordWriteFailed("tmux lookup", "lookup failed %d", 3)
	recordWriteFailed("write", "write failed")
	recordWriteSucceeded("alpha")
	recordWriteSucceeded("alpha")

	data, err := os.ReadFile(filepath.Join(dir, warnLogName))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("warning log has %d lines, want 3:\n%s", len(lines), data)
	}
	for i, want := range []string{"lookup failed 1", "write failed", "record write recovered session=alpha (was failing: write)"} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %q, want it to hold %q", i, lines[i], want)
		}
	}
}

// A lookup failure from the kill deadline's record check is answered by
// recordRetryMsg, which makes the next poll write the record.
func TestRecordRetryMsgSetsRetry(t *testing.T) {
	m := teardownTestModel()
	next, _ := m.update(recordRetryMsg{})
	if !next.(model).recordRetry {
		t.Error("recordRetry not set by recordRetryMsg")
	}
}

// resetRecordWriteHealth clears recordWriteHealth, the package-wide record
// of a failing write, now and again when the test ends, so no test inherits
// another's failure (which would turn its first warning into a repeat).
func resetRecordWriteHealth(t *testing.T) {
	t.Helper()
	reset := func() {
		recordWriteHealth.mu.Lock()
		recordWriteHealth.failing = ""
		recordWriteHealth.mu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

// The kill deadline's record check, against the fake tmux: a has-session
// that fails some other way than "can't find session" decides nothing, so
// nothing is written, the warning log says so, and the cmd asks for a retry.
func TestWriteRecordIfSessionStandsHasSessionError(t *testing.T) {
	fakeEndTmux(t, "")
	t.Setenv("FAKE_HAS_SESSION_ERR", "1")
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	dir := filepath.Join(t.TempDir(), "records")
	now := time.Unix(1_800_000_000, 0)
	r := sessionRecord{SessionID: "abc", State: "exiting", LastSeen: now.Unix()}
	if msg := writeRecordIfSessionStandsCmd("%0", dir, r, now)(); msg != (recordRetryMsg{}) {
		t.Errorf("msg = %#v, want recordRetryMsg", msg)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("record dir stat err = %v, want nothing written", err)
	}
	if w, err := os.ReadFile(filepath.Join(warnDir, warnLogName)); err != nil || !strings.Contains(string(w), "has-session for 0") {
		t.Errorf("warning log = %q (err %v), want the failed has-session", w, err)
	}
}

// The kill deadline's record check, against the fake tmux: a session lookup
// that fails or answers nothing decides nothing, so nothing is written, the
// warning log says so, and the cmd asks for a retry (recordRetryMsg).
func TestWriteRecordIfSessionStandsLookupFailure(t *testing.T) {
	for _, env := range []string{"FAKE_FAIL_LOOKUP", "FAKE_EMPTY_LOOKUP"} {
		t.Run(env, func(t *testing.T) {
			log := fakeEndTmux(t, "")
			t.Setenv(env, "1")
			warnDir := t.TempDir()
			t.Setenv(warnLogDirEnv, warnDir)
			dir := filepath.Join(t.TempDir(), "records")
			now := time.Unix(1_800_000_000, 0)
			r := sessionRecord{SessionID: "abc", State: "exiting", LastSeen: now.Unix()}
			if msg := writeRecordIfSessionStandsCmd("%0", dir, r, now)(); msg != (recordRetryMsg{}) {
				t.Errorf("msg = %#v, want recordRetryMsg", msg)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("record dir stat err = %v, want nothing written", err)
			}
			if b, _ := os.ReadFile(log); strings.Contains(string(b), "has-session") {
				t.Errorf("tmux log = %q, want no session check after a failed lookup", b)
			}
			w, err := os.ReadFile(filepath.Join(warnDir, warnLogName))
			if err != nil || !strings.Contains(string(w), "session lookup for %0 failed") {
				t.Errorf("warning log = %q (err %v), want the failed lookup", w, err)
			}
		})
	}
}

func TestSessionRecordCarriesEvent(t *testing.T) {
	m := model{sessionID: "abc", workDir: "/p/x", deferMark: deferMark{
		Raw: "1", Reason: "@beejax-roll", Event: deferEvent{Name: "beejax-roll", Since: "1700000000000"}}}
	r := m.sessionRecordFor(time.Unix(1_800_000_000, 0))
	b, _ := json.Marshal(r)
	for _, want := range []string{`"defer_event":"beejax-roll"`, `"defer_event_since":"1700000000000"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("record json %s lacks %s", b, want)
		}
	}
	m.deferMark.Event = deferEvent{}
	if b, _ := json.Marshal(m.sessionRecordFor(time.Now())); strings.Contains(string(b), "defer_event") {
		t.Errorf("record without an event has event fields: %s", b)
	}
	// A changed event name is a changed defer, so the record is due at once.
	a := model{deferMark: deferMark{Raw: "1", Reason: "@a", Event: deferEvent{Name: "a", Since: "1"}}}
	b2 := a
	b2.deferMark.Event.Name = "b"
	if a.recordDeferKey() == b2.recordDeferKey() {
		t.Error("recordDeferKey ignores the event name")
	}
}
