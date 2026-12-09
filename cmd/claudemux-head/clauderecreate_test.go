package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseLaunchRecord(t *testing.T) {
	got := parseLaunchRecord("env A=b /opt/claude --resume x\t/w/t\tsess-1\n")
	want := launchRecord{cmd: "env A=b /opt/claude --resume x", cwd: "/w/t", session: "sess-1"}
	if got != want {
		t.Errorf("parseLaunchRecord = %+v, want %+v", got, want)
	}
	if got := parseLaunchRecord("\t\t\n"); got != (launchRecord{}) {
		t.Errorf("empty options parsed as %+v, want zero", got)
	}
	if got := parseLaunchRecord("only-cmd"); got != (launchRecord{cmd: "only-cmd"}) {
		t.Errorf("short output parsed as %+v", got)
	}
}

func TestMergeLaunchRecordKeepsKnownFields(t *testing.T) {
	prev := launchRecord{cmd: "claude", cwd: "/a", session: "s1"}
	if got := mergeLaunchRecord(prev, launchRecord{cwd: "/b"}); got != (launchRecord{cmd: "claude", cwd: "/b", session: "s1"}) {
		t.Errorf("merge = %+v", got)
	}
	if got := mergeLaunchRecord(prev, launchRecord{}); got != prev {
		t.Errorf("an empty read erased the record: %+v", got)
	}
}

func TestLaunchRecordSetArgsSkipsEmptyFields(t *testing.T) {
	got := launchRecordSetArgs("%1", launchRecord{cmd: "claude -n x", session: "s1"})
	want := []string{
		"set-option", "-p", "-t", "%1", claudeCmdOption, "claude -n x", ";",
		"set-option", "-p", "-t", "%1", claudeSessionOption, "s1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("args = %q\nwant  %q", got, want)
	}
	if got := launchRecordSetArgs("%1", launchRecord{}); len(got) != 0 {
		t.Errorf("empty record wrote %q", got)
	}
}

func TestLaunchRecordStale(t *testing.T) {
	have := launchRecord{cmd: "claude", cwd: "/a", session: "s1"}
	if launchRecordStale(have, "/a", "s1") {
		t.Error("unchanged record reported stale")
	}
	if launchRecordStale(have, "", "") {
		t.Error("unknown cwd/session reported stale")
	}
	if !launchRecordStale(have, "/b", "s1") || !launchRecordStale(have, "/a", "s2") {
		t.Error("a moved cwd or new session not reported stale")
	}
	if !launchRecordStale(launchRecord{cwd: "/a", session: "s1"}, "/a", "s1") {
		t.Error("a record without a command not reported stale")
	}
}

// The orphan check: only a successful read with no claude pane, and only once
// a claude has been here.
func TestClaudeGoneFrom(t *testing.T) {
	headOnly := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n%3 @1 zsh /w\n"}
	withClaude := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n%2 @1 claude /w\n"}
	rec := launchRecord{session: "s1"}
	cases := []struct {
		name     string
		hp       headPoll
		lastPane string
		rec      launchRecord
		want     bool
	}{
		{"pane closed after the head saw it", headOnly, "%2", launchRecord{}, true},
		{"re-exec'd head, record names a session", headOnly, "", rec, true},
		{"fresh launch: holder or shell, nothing ran yet", headOnly, "", launchRecord{cmd: "claude"}, false},
		{"claude running", withClaude, "%2", rec, false},
		{"tmux read failed", headPoll{}, "%2", rec, false},
	}
	for _, c := range cases {
		if got := claudeGoneFrom(c.hp, "%1", c.lastPane, c.rec); got != c.want {
			t.Errorf("%s: claudeGoneFrom = %v, want %v", c.name, got, c.want)
		}
	}
	if claudeGoneFrom(headOnly, "", "%2", rec) {
		t.Error("outside tmux reported gone")
	}
}

// The regression: a head whose claude pane closed must not adopt whichever
// sibling session wrote last in the shared project dir.
func TestFollowTargetClaudeGoneSkipsMRUFallback(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "mine.jsonl")
	sibling := filepath.Join(dir, "sibling.jsonl")
	for _, p := range []string{mine, sibling} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(mine, past, past); err != nil {
		t.Fatal(err)
	}
	// Bound to its own (now quiet) transcript: no hop to the sibling.
	if next, via := followTarget("", false, true, mine, time.Time{}, nil, t.TempDir()); next != "" {
		t.Fatalf("claude gone, bound: adopted %q via %s, want none", next, via)
	}
	// Re-executed after the pane closed, so waiting in the launch dir: the
	// sibling written after the wait began is still not adopted.
	since := time.Now().Add(-time.Minute)
	if next, via := followTarget("", false, true, waitingTranscript(dir), since, nil, t.TempDir()); next != "" {
		t.Fatalf("claude gone, waiting: adopted %q via %s, want none", next, via)
	}
	// A failed tmux read (not gone) keeps the old fallback.
	if next, via := followTarget("", false, false, mine, time.Time{}, nil, t.TempDir()); next != sibling || via != "mru-fallback" {
		t.Fatalf("failed read: (%q, %q), want (%q, mru-fallback)", next, via, sibling)
	}
}

func TestRecreateDir(t *testing.T) {
	exists := func(p string) bool { return p == "/wt" }
	if got := recreateDir("/wt", "/launch", exists); got != "/wt" {
		t.Errorf("existing cwd: %q", got)
	}
	if got := recreateDir("/gone", "/launch", exists); got != "/launch" {
		t.Errorf("removed worktree: %q, want the launch dir", got)
	}
	if got := recreateDir("", "/launch", exists); got != "/launch" {
		t.Errorf("unknown cwd: %q", got)
	}
}

func TestRecreateSplitArgs(t *testing.T) {
	below := recreateSplitArgs("%1", "/w", true)
	if want := []string{"split-window", "-d", "-v", "-t", "%1", "-c", "/w", "-P", "-F", "#{pane_id}"}; !reflect.DeepEqual(below, want) {
		t.Errorf("head on top: %q", below)
	}
	above := recreateSplitArgs("%1", "/w", false)
	if !reflect.DeepEqual(above[:4], []string{"split-window", "-d", "-v", "-b"}) {
		t.Errorf("head-bottom layout should split above: %q", above)
	}
}

func TestRecreateRespawnArgs(t *testing.T) {
	args, ok := recreateRespawnArgs("%9", "env X=1 claude -n s", "abc-123", "/w/it's")
	if !ok {
		t.Fatal("refused")
	}
	want := []string{"respawn-pane", "-k", "-t", "%9", "-c", "/w/it's",
		`cd '/w/it'\''s' && exec env X=1 claude -n s --resume abc-123`}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %q\nwant  %q", args, want)
	}
	if _, ok := recreateRespawnArgs("%9", "claude", "bad id;rm", "/w"); ok {
		t.Error("unsafe resume id accepted")
	}
}

// fakeTmuxLog puts a scripted tmux on PATH: the claude pane %5 is gone, the
// head %1 is at the top, a split returns %42, and every call is logged.
func fakeTmuxLog(t *testing.T, record string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + log + `'
case "$*" in
  "list-panes "*) printf '%%1 @1 claudemux-head /w\n'; exit 0 ;;
  *"-t %5 #{pane_id}") exit 1 ;;
  *"#{pane_at_top}") echo 1 ;;
  *"#{@claudemux_claude_cmd}"*) printf '` + record + `\n' ;;
  "split-window "*) echo %42 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	return log
}

// The whole path: no claude pane left, so `c` splits one off the head, sets
// it up the way the launcher does, resumes the session in its last cwd, and
// gives the head back its height.
func TestRestartClaudeCmdRecreatesRemovedPane(t *testing.T) {
	wt := t.TempDir()
	log := fakeTmuxLog(t, `env C=1 /opt/claude -n remix\t`+wt+`\tsess-1`)
	msg := restartClaudeCmd("%1", "/launch", "%5", "sess-1", launchRecord{}, 5)()
	got, ok := msg.(claudeRestartMsg)
	if !ok || got.note != "resuming claude…" {
		t.Fatalf("msg = %#v, want resuming", msg)
	}
	blob, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(blob)
	for _, want := range []string{
		"split-window -d -v -t %1 -c " + wt + " -P -F #{pane_id}",
		"set-option -p -t %42 remain-on-exit failed",
		"set-option -p -t %42 @claudemux_claude_cmd env C=1 /opt/claude -n remix",
		"respawn-pane -k -t %42 -c " + wt + " cd '" + wt + "' && exec env C=1 /opt/claude -n remix --resume sess-1",
		"resize-pane -t %1 -y 5",
		"select-pane -t %42",
	} {
		if !strings.Contains(calls, want+"\n") {
			t.Errorf("missing call %q in:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "respawn-pane -k -t %5") {
		t.Error("respawned into the vanished pane")
	}
}

func TestRestartClaudeCmdNoRecordNoCommand(t *testing.T) {
	fakeTmuxLog(t, `\t\t`)
	msg := restartClaudeCmd("%1", "/launch", "%5", "", launchRecord{}, 5)()
	if got, _ := msg.(claudeRestartMsg); got.note != "no claude pane, and no launch command kept" {
		t.Errorf("note = %q", got.note)
	}
}

// A head re-executed after the pane closed is waiting (no session bound), but
// the record lets `c` resume, and the chip offers it.
func TestResumableSessionFallsBackToRecord(t *testing.T) {
	m := newModel(Config{}, waitingTranscript(t.TempDir()), "", true)
	if m.resumableSession() != "" {
		t.Fatal("nothing to resume yet")
	}
	m.launchRec = launchRecord{session: "sess-1"}
	if got := m.resumableSession(); got != "sess-1" {
		t.Errorf("resumableSession = %q", got)
	}
	m.claudeRestartArmed = true
	if chip := m.statusChip(time.Now()); chip != "↻ restart claude? c resume · n new" {
		t.Errorf("chip = %q", chip)
	}
}

func TestClaudeGoneChip(t *testing.T) {
	m := newModel(Config{}, waitingTranscript(t.TempDir()), "", true)
	m.claudeGone = true
	if chip := m.statusChip(time.Now()); chip != claudeGoneChip {
		t.Errorf("chip = %q, want %q", chip, claudeGoneChip)
	}
	next, _ := m.Update(dataMsg{time: time.Now()})
	if next.(model).claudeGone {
		t.Error("a poll that found claude did not clear the chip")
	}
}
