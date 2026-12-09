package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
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
	if launchRecordStale(have, "/a", "s1", false) {
		t.Error("unchanged record reported stale")
	}
	if launchRecordStale(have, "", "", false) {
		t.Error("unknown cwd/session reported stale")
	}
	if !launchRecordStale(have, "/b", "s1", false) || !launchRecordStale(have, "/a", "s2", false) {
		t.Error("a moved cwd or new session not reported stale")
	}
	noCmd := launchRecord{cwd: "/a", session: "s1"}
	if !launchRecordStale(noCmd, "/a", "s1", false) {
		t.Error("a record without a command not reported stale")
	}
	if launchRecordStale(noCmd, "/a", "s1", true) {
		t.Error("a command already missed on this pane reported stale again")
	}
	if !launchRecordStale(noCmd, "/b", "s1", true) {
		t.Error("a moved cwd not reported stale after a missed command")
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

func TestParsePaneGeoms(t *testing.T) {
	got := parsePaneGeoms("%1 40 120 1 0\n%3 35 36 0 0\nbad line\n%4 x 1 0 0\n")
	want := []paneGeom{
		{id: "%1", height: 40, width: 120, atTop: true},
		{id: "%3", height: 35, width: 36},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parsePaneGeoms = %+v, want %+v", got, want)
	}
}

// Where tmux put claude's space decides what to split: the head when it grew
// (no-shell; shell-bottom on an older tmux), the pane that took it otherwise
// (the shell, in shell-right, head-bottom and shell-bottom on tmux 3.8). The
// layout picks the orientation; the shell size, claude's share.
func TestPlanRecreateSplit(t *testing.T) {
	shellRight := headShape{rows: 5, layout: "shell-right"}
	cases := []struct {
		name  string
		panes []paneGeom
		shape headShape
		want  recreateSplit
	}{
		{
			"no-shell: head grew to the whole window",
			[]paneGeom{{id: "%1", height: 40, width: 120, atTop: true}},
			headShape{rows: 5, layout: "no-shell"},
			recreateSplit{target: "%1", resizeHead: true},
		},
		{
			"shell-bottom, older tmux: head grew, the shell below kept its size",
			[]paneGeom{{id: "%1", height: 32, width: 120, atTop: true}, {id: "%3", height: 8, width: 120}},
			headShape{rows: 5, layout: "shell-bottom"},
			recreateSplit{target: "%1", resizeHead: true},
		},
		{
			"shell-bottom, tmux 3.8: the shell grew up into claude's rows",
			[]paneGeom{{id: "%1", height: 5, width: 120, atTop: true}, {id: "%3", height: 34, width: 120}},
			headShape{rows: 5, layout: "shell-bottom"},
			recreateSplit{target: "%3", before: true, size: "80%"},
		},
		{
			"shell-right: the shell took claude's column",
			[]paneGeom{{id: "%1", height: 5, width: 120, atTop: true}, {id: "%3", height: 34, width: 120}},
			shellRight,
			recreateSplit{target: "%3", horizontal: true, before: true, size: "70%"},
		},
		{
			"layout never chosen: the launcher's shell-right",
			[]paneGeom{{id: "%1", height: 5, width: 120, atTop: true}, {id: "%3", height: 34, width: 120}},
			headShape{rows: 5},
			recreateSplit{target: "%3", horizontal: true, before: true, size: "70%"},
		},
		{
			"head-bottom: same, head at the bottom",
			[]paneGeom{{id: "%3", height: 34, width: 120, atTop: true}, {id: "%1", height: 5, width: 120}},
			headShape{rows: 5, layout: "head-bottom"},
			recreateSplit{target: "%3", horizontal: true, before: true, size: "70%"},
		},
		{
			"a configured shell percentage keeps the shell's share",
			[]paneGeom{{id: "%1", height: 5, width: 120, atTop: true}, {id: "%3", height: 34, width: 120}},
			headShape{rows: 5, shellSize: "40%"},
			recreateSplit{target: "%3", horizontal: true, before: true, size: "60%"},
		},
		{
			"an absolute shell width leaves the rest, less the separator",
			[]paneGeom{{id: "%1", height: 5, width: 120, atTop: true}, {id: "%3", height: 34, width: 120}},
			headShape{rows: 5, shellSize: "50"},
			recreateSplit{target: "%3", horizontal: true, before: true, size: "69"},
		},
		{
			"a row or two over its rows is not growth",
			[]paneGeom{{id: "%1", height: 7, width: 120, atTop: true}, {id: "%3", height: 32, width: 120}},
			shellRight,
			recreateSplit{target: "%3", horizontal: true, before: true, size: "70%"},
		},
		{
			"largest live pane wins; dead panes are skipped",
			[]paneGeom{
				{id: "%1", height: 5, width: 120, atTop: true},
				{id: "%3", height: 34, width: 40},
				{id: "%4", height: 34, width: 79},
				{id: "%5", height: 34, width: 120, dead: true},
			},
			shellRight,
			recreateSplit{target: "%4", horizontal: true, before: true, size: "70%"},
		},
		{
			"head-bottom with the shell gone: head grew upward",
			[]paneGeom{{id: "%1", height: 40, width: 120}},
			headShape{rows: 5, layout: "head-bottom"},
			recreateSplit{target: "%1", before: true, resizeHead: true},
		},
		{
			"head missing from the listing: split it anyway",
			nil,
			shellRight,
			recreateSplit{target: "%1", resizeHead: true},
		},
		{
			"unknown rows: the head, without a resize",
			[]paneGeom{{id: "%1", height: 5, atTop: true}, {id: "%3", height: 34, width: 120}},
			headShape{},
			recreateSplit{target: "%1"},
		},
	}
	for _, c := range cases {
		if got := planRecreateSplit("%1", c.panes, c.shape); got != c.want {
			t.Errorf("%s: plan = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestRecreateSplitArgs(t *testing.T) {
	below := recreateSplitArgs(recreateSplit{target: "%1"}, "/w")
	if want := []string{"split-window", "-d", "-v", "-t", "%1", "-c", "/w", "-P", "-F", "#{pane_id}"}; !reflect.DeepEqual(below, want) {
		t.Errorf("head on top: %q", below)
	}
	above := recreateSplitArgs(recreateSplit{target: "%1", before: true}, "/w")
	if !reflect.DeepEqual(above[:4], []string{"split-window", "-d", "-v", "-b"}) {
		t.Errorf("head-bottom layout should split above: %q", above)
	}
	beside := recreateSplitArgs(recreateSplit{target: "%3", horizontal: true, before: true, size: "70%"}, "/w")
	if want := []string{"split-window", "-d", "-h", "-b", "-l", "70%", "-t", "%3", "-c", "/w", "-P", "-F", "#{pane_id}"}; !reflect.DeepEqual(beside, want) {
		t.Errorf("beside the shell: %q", beside)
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

func TestClassifyPaneRead(t *testing.T) {
	missing := &exec.ExitError{Stderr: []byte("can't find pane: %5\n")}
	noServer := &exec.ExitError{Stderr: []byte("no server running on /tmp/tmux-501/default\n")}
	cases := []struct {
		name string
		out  string
		err  error
		want paneState
	}{
		{"listed", "%4\n%5\n", nil, panePresent},
		{"tmux says it is gone", "", missing, paneAbsent},
		{"no server", "", noServer, paneUnknown},
		{"timeout (killed, nothing on stderr)", "", context.DeadlineExceeded, paneUnknown},
		{"answered without it", "%4\n", nil, paneUnknown},
	}
	for _, c := range cases {
		if got := classifyPaneRead("%5", c.out, c.err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// restartTmux scripts the tmux the restart path talks to. The head is %1; %5 is
// the claude pane the head last saw; a split returns %42. Every call is
// logged, one per line. Values go through printf %b, so `\t` and `\n` in them
// are tab and newline; they must not contain a single quote.
type restartTmux struct {
	listing       string // list-panes -s (listPanes); "" fails the read
	lastPane      string // %5: "absent", "present" or "error"
	geometry      string // list-panes -t %1 (recreatePanesFormat)
	record        string // the head pane's launch record (launchRecordFormat)
	paneCmd       string // show-option @claudemux_claude_cmd on a claude pane
	startCmd      string // #{pane_start_command} of a claude pane
	deadPanes     string // list-panes -s -F deadClaudePanesFormat; "" is the head alone
	failDeadList  bool   // that read fails
	failOption    bool   // show-option fails
	failStart     bool   // display-message #{pane_start_command} fails
	failRespawn   bool
	failKill      bool
	failList      bool // list-panes -t %1 (the recreate's geometry read) fails
	failSplit     bool
	splitSilent   bool // split-window fails with nothing on stderr (a timeout's kill)
	splitNoID     bool // split-window succeeds but prints no pane id
	failRemain    bool // set-option remain-on-exit on the new pane fails
	failCmdOption bool // set-option @claudemux_claude_cmd on the new pane fails
	failResize    bool // resize-pane fails
	failSelect    bool // select-pane fails
	failSetHead   bool // set-option on the head pane (the launch-record write) fails
}

func (f restartTmux) install(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	lit := func(v string) string { return `printf '%b' '` + v + `'` }
	listing := lit(f.listing)
	if f.listing == "" {
		listing = `echo 'error connecting' >&2; exit 1`
	}
	lastPane := `echo "can't find pane: %5" >&2; exit 1`
	switch f.lastPane {
	case "present":
		lastPane = `echo %5`
	case "error":
		lastPane = `echo 'server exited unexpectedly' >&2; exit 1`
	}
	fail := func(on bool, ok string) string {
		if on {
			return `echo 'tmux says no' >&2; exit 1`
		}
		return ok
	}
	respawn := fail(f.failRespawn, "exit 0")
	kill := fail(f.failKill, "exit 0")
	geometry := fail(f.failList, lit(f.geometry))
	split := fail(f.failSplit, "echo %42")
	if f.splitNoID {
		split = "exit 0"
	}
	if f.splitSilent {
		split = "exit 1"
	}
	remain := fail(f.failRemain, "exit 0")
	cmdOption := fail(f.failCmdOption, "exit 0")
	setHead := fail(f.failSetHead, "exit 0")
	deadPanes := lit(`%1 @1 0 1\n` + f.deadPanes)
	if f.failDeadList {
		deadPanes = `echo 'server exited unexpectedly' >&2; exit 1`
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + log + `'
case "$*" in
  "list-panes -s -t %1 -F "*) ` + deadPanes + ` ;;
  "list-panes -s "*) ` + listing + ` ;;
  "list-panes -t %5 "*) ` + lastPane + ` ;;
  "list-panes -t %1 "*) ` + geometry + ` ;;
  "show-option "*) ` + fail(f.failOption, lit(f.paneCmd+`\n`)) + ` ;;
  *"#{pane_start_command}") ` + fail(f.failStart, lit(f.startCmd+`\n`)) + ` ;;
  *"#{@claudemux_claude_cmd}"*) ` + lit(f.record+`\n`) + ` ;;
  "split-window "*) ` + split + ` ;;
  "set-option -p -t %42 remain-on-exit "*) ` + remain + ` ;;
  "set-option -p -t %42 @claudemux_claude_cmd "*) ` + cmdOption + ` ;;
  "set-option -p -t %1 "*) ` + setHead + ` ;;
  "respawn-pane "*) ` + respawn + ` ;;
  "kill-pane "*) ` + kill + ` ;;
  "resize-pane "*) ` + fail(f.failResize, "exit 0") + ` ;;
  "select-pane "*) ` + fail(f.failSelect, "exit 0") + ` ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	return log
}

func readCalls(t *testing.T, log string) string {
	t.Helper()
	blob, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(blob)
}

const headOnlyListing = `%1 @1 claudemux-head /w\n`

// The whole path: no claude pane left and the head grew into its space
// (no-shell), so `c` splits one off the head, sets it up the way the launcher
// does, resumes the session in its last cwd, and gives the head back its
// height.
func TestRestartClaudeCmdRecreatesRemovedPane(t *testing.T) {
	wt := t.TempDir()
	log := restartTmux{
		listing:  headOnlyListing,
		geometry: `%1 40 120 1 0\n`,
		record:   `env C=1 /opt/claude -n remix\t` + wt + `\tsess-1`,
	}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", "sess-1", launchRecord{}, headShape{rows: 5})()
	got, ok := msg.(claudeRestartMsg)
	if !ok || got.note != "resuming claude…" {
		t.Fatalf("msg = %#v, want resuming", msg)
	}
	calls := readCalls(t, log)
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

// shell-right: the shell took claude's column, so the new claude goes back
// beside it rather than under a head that never grew.
func TestRestartClaudeCmdRecreatesBesideShell(t *testing.T) {
	wt := t.TempDir()
	log := restartTmux{
		listing:  `%1 @1 claudemux-head /w\n%3 @1 zsh /w\n`,
		geometry: `%1 5 120 1 0\n%3 34 120 0 0\n`,
		record:   `claude\t` + wt + `\tsess-1`,
	}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", "", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restarting claude…" {
		t.Fatalf("msg = %#v, want restarting", msg)
	}
	calls := readCalls(t, log)
	if want := "split-window -d -h -b -l 70% -t %3 -c " + wt + " -P -F #{pane_id}\n"; !strings.Contains(calls, want) {
		t.Errorf("missing %q in:\n%s", want, calls)
	}
	if strings.Contains(calls, "resize-pane") {
		t.Errorf("resized a head that never grew:\n%s", calls)
	}
}

// A removed worktree: the new claude starts in the head's launch dir, never
// in the pane-map dir.
func TestRestartClaudeCmdRecreateFallsBackToLaunchDir(t *testing.T) {
	launch := t.TempDir()
	log := restartTmux{
		listing:  headOnlyListing,
		geometry: `%1 40 120 1 0\n`,
		record:   `claude\t/gone/worktree\tsess-1`,
	}.install(t)
	restartClaudeCmd("%1", "/panes", launch, "", "%5", "", launchRecord{}, headShape{rows: 5})()
	calls := readCalls(t, log)
	if !strings.Contains(calls, "split-window -d -v -t %1 -c "+launch+" -P") {
		t.Errorf("did not start in the launch dir %q:\n%s", launch, calls)
	}
	if strings.Contains(calls, "/panes") {
		t.Errorf("used the pane-map dir:\n%s", calls)
	}
}

// A respawn that fails takes its half-made pane with it.
func TestRestartClaudeCmdRecreateRespawnFails(t *testing.T) {
	log := restartTmux{
		listing:     headOnlyListing,
		geometry:    `%1 40 120 1 0\n`,
		record:      `claude\t\tsess-1`,
		failRespawn: true,
	}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", "", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restart failed" {
		t.Errorf("note = %q, want restart failed", got.note)
	}
	calls := readCalls(t, log)
	if !strings.Contains(calls, "kill-pane -t %42\n") {
		t.Errorf("stray pane not killed:\n%s", calls)
	}
	if strings.Contains(calls, "resize-pane") || strings.Contains(calls, "select-pane") {
		t.Errorf("carried on after a failed respawn:\n%s", calls)
	}
}

// And when the kill fails too, the note names the pane left behind.
func TestRestartClaudeCmdRecreateStrayPane(t *testing.T) {
	restartTmux{
		listing:     headOnlyListing,
		geometry:    `%1 40 120 1 0\n`,
		record:      `claude\t\tsess-1`,
		failRespawn: true,
		failKill:    true,
	}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", "", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restart failed (stray pane %42)" {
		t.Errorf("note = %q", got.note)
	}
}

func TestRestartClaudeCmdNoRecordNoCommand(t *testing.T) {
	restartTmux{listing: headOnlyListing, record: `\t\t`}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", "", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "no claude pane, and no launch command kept" {
		t.Errorf("note = %q", got.note)
	}
}

// The paths that must never add a second claude: a tmux that did not answer,
// a last pane tmux could not vouch for either way, and a session whose claude
// has not started yet.
func TestRestartClaudeCmdNoRecreateWithoutEvidence(t *testing.T) {
	cases := []struct {
		name     string
		fake     restartTmux
		lastPane string
		want     string
	}{
		{"listing failed", restartTmux{record: `claude\t\tsess-1`}, "%5", "tmux not answering"},
		{"last pane unknown", restartTmux{listing: headOnlyListing, lastPane: "error", record: `claude\t\tsess-1`}, "%5", "tmux not answering"},
		{"fresh launch: no claude has run", restartTmux{listing: `%1 @1 claudemux-head /w\n%2 @1 claudemux-head /w\n`, record: `claude\t\t`}, "", "no claude pane yet"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log := c.fake.install(t)
			msg := restartClaudeCmd("%1", "/panes", "/launch", "", c.lastPane, "", launchRecord{}, headShape{rows: 5})()
			if got, _ := msg.(claudeRestartMsg); got.note != c.want {
				t.Errorf("note = %q, want %q", got.note, c.want)
			}
			if calls := readCalls(t, log); strings.Contains(calls, "split-window") || strings.Contains(calls, "respawn-pane") {
				t.Errorf("acted without evidence:\n%s", calls)
			}
		})
	}
}

// A crashed claude: no live claude listed, but remain-on-exit kept its dead
// pane, so it is respawned in place and nothing is split.
func TestRestartClaudeCmdRespawnsDeadPane(t *testing.T) {
	log := restartTmux{
		listing:  headOnlyListing,
		lastPane: "present",
		paneCmd:  `env A=1 claude -n x`,
	}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", "sess-1", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "resuming claude…" {
		t.Fatalf("note = %q", got.note)
	}
	calls := readCalls(t, log)
	if !strings.Contains(calls, "respawn-pane -k -t %5 exec env A=1 claude -n x --resume sess-1\n") {
		t.Errorf("no respawn into %%5:\n%s", calls)
	}
	if strings.Contains(calls, "split-window") {
		t.Errorf("split a second claude next to a dead pane:\n%s", calls)
	}
}

// The dead pane lost its option and tmux has no start command for it: the
// head pane's copy (rec) is what runs. Without one, the restart says so.
func TestRestartClaudeCmdDeadPaneFallsBackToRecord(t *testing.T) {
	log := restartTmux{listing: headOnlyListing, lastPane: "present"}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", "", launchRecord{cmd: "env X=1 claude"}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restarting claude…" {
		t.Fatalf("note = %q", got.note)
	}
	if calls := readCalls(t, log); !strings.Contains(calls, "respawn-pane -k -t %5 exec env X=1 claude\n") {
		t.Errorf("record's command not used:\n%s", calls)
	}

	restartTmux{listing: headOnlyListing, lastPane: "present"}.install(t)
	msg = restartClaudeCmd("%1", "/panes", "/launch", "", "%5", "", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "no launch command for the claude pane" {
		t.Errorf("note = %q", got.note)
	}
}

// A pane whose command cannot be recovered is asked once, not every poll.
func TestMirrorLaunchRecordRemembersMissedCommand(t *testing.T) {
	log := restartTmux{}.install(t)
	have := launchRecord{cwd: "/a", session: "s1"}
	count := func() int { return strings.Count(readCalls(t, log), "\n") }

	got, miss := mirrorLaunchRecord("%1", "%2", "/a", "s1", have, "")
	if got != have || miss != "%2" {
		t.Fatalf("first read: (%+v, %q), want (%+v, %%2)", got, miss, have)
	}
	first := count()
	if first == 0 {
		t.Fatal("first read made no tmux calls")
	}
	got, miss = mirrorLaunchRecord("%1", "%2", "/a", "s1", got, miss)
	if count() != first || miss != "%2" {
		t.Errorf("re-read a pane already known to have no command (%d calls after %d)", count(), first)
	}
	_, miss = mirrorLaunchRecord("%1", "%3", "/a", "s1", got, miss)
	if count() == first || miss != "%3" {
		t.Error("a different pane was not read")
	}
}

// A new session replaces the cwd rather than keeping the old session's.
func TestMirrorLaunchRecordNewSessionReplacesCwd(t *testing.T) {
	log := restartTmux{paneCmd: "claude"}.install(t)
	have := launchRecord{cmd: "claude", cwd: "/old", session: "s1"}
	got, _ := mirrorLaunchRecord("%1", "%2", "", "s2", have, "")
	if want := (launchRecord{cmd: "claude", session: "s2"}); got != want {
		t.Errorf("record = %+v, want %+v", got, want)
	}
	if calls := readCalls(t, log); !strings.Contains(calls, "set-option -p -u -t %1 "+claudeCwdOption) {
		t.Errorf("old cwd not unset:\n%s", calls)
	}
}

// A head re-executed after the pane closed is waiting (no session bound), but
// once the poll says claude is gone the record lets `c` resume, and the chip
// offers it.
func TestResumableSessionFallsBackToRecord(t *testing.T) {
	m := newModel(Config{}, waitingTranscript(t.TempDir()), "", true)
	if m.resumableSession() != "" {
		t.Fatal("nothing to resume yet")
	}
	m.launchRec = launchRecord{session: "sess-1"}
	m.claudeGone = true
	if got := m.resumableSession(); got != "sess-1" {
		t.Errorf("resumableSession = %q", got)
	}
	m.claudeRestartArmed = true
	if chip := m.statusChip(time.Now()); chip != "↻ restart claude? c resume · n new" {
		t.Errorf("chip = %q", chip)
	}
}

// After `n` or /clear the head waits with no session bound while a fresh
// claude runs; the record still names the replaced session, and resuming it
// would kill the new claude.
func TestResumableSessionIgnoresRecordWhileClaudeRuns(t *testing.T) {
	m := newModel(Config{}, waitingTranscript(t.TempDir()), "", true)
	m.launchRec = launchRecord{session: "sess-old"}
	if got := m.resumableSession(); got != "" {
		t.Errorf("resumableSession = %q, want none while claude runs", got)
	}
	m.claudeRestartArmed = true
	if chip := m.statusChip(time.Now()); chip != "↻ restart claude? n new" {
		t.Errorf("chip = %q", chip)
	}
}

func TestClaudeGoneChip(t *testing.T) {
	m := newModel(Config{}, waitingTranscript(t.TempDir()), "", true)
	m.claudeGone = true
	if chip := m.statusChip(time.Now()); chip != claudeGoneChip {
		t.Errorf("chip = %q, want %q", chip, claudeGoneChip)
	}
	// A read that failed says nothing: the chip stays.
	next, _ := m.Update(dataMsg{time: time.Now()})
	if !next.(model).claudeGone {
		t.Error("a missed read cleared claudeGone")
	}
	next, _ = m.Update(dataMsg{time: time.Now(), claudeGoneOK: true})
	if next.(model).claudeGone {
		t.Error("a poll that found claude did not clear the chip")
	}
}

// The restart ladder answers a key just pressed, so it outranks the
// standing "no claude pane" chip: both the armed prompt and a fresh note.
func TestRestartChipOutranksClaudeGone(t *testing.T) {
	m := newModel(Config{}, waitingTranscript(t.TempDir()), "", true)
	m.claudeGone = true
	m.claudeRestartArmed = true
	if chip := m.statusChip(time.Now()); chip != "↻ restart claude? n new" {
		t.Errorf("armed: chip = %q", chip)
	}
	m.claudeRestartArmed = false
	m.claudeRestartNote, m.claudeRestartNoteAt = "restart failed", time.Now()
	if chip := m.statusChip(time.Now()); chip != "↻ restart failed" {
		t.Errorf("fresh note: chip = %q", chip)
	}
}

// A session change does not carry the old session's cwd, wherever the merge
// happens: an unknown cwd beats one that belonged to a different claude.
func TestMergeLaunchRecordDropsCwdAcrossSessions(t *testing.T) {
	prev := launchRecord{cmd: "claude", cwd: "/old", session: "s1"}
	if got := mergeLaunchRecord(prev, launchRecord{session: "s2"}); got != (launchRecord{cmd: "claude", session: "s2"}) {
		t.Errorf("new session: %+v", got)
	}
	if got := mergeLaunchRecord(prev, launchRecord{session: "s1"}); got != prev {
		t.Errorf("same session: %+v", got)
	}
	if got := mergeLaunchRecord(prev, launchRecord{cwd: "/new", session: "s2"}); got.cwd != "/new" {
		t.Errorf("new session with its own cwd: %+v", got)
	}
}

// The model's dataMsg merge must not bring back a cwd the mirror cleared on a
// session change, and a poll that carries no record keeps the one held.
func TestDataMsgMergeKeepsClearedCwd(t *testing.T) {
	m := teardownTestModel()
	m.launchRec = launchRecord{cmd: "claude", cwd: "/old", session: "s1"}
	next, _ := m.Update(dataMsg{time: time.Now(), launchRec: launchRecord{cmd: "claude", session: "s2"}})
	if got := next.(model).launchRec; got != (launchRecord{cmd: "claude", session: "s2"}) {
		t.Errorf("launchRec = %+v, want the old cwd gone", got)
	}
	next, _ = m.Update(dataMsg{time: time.Now()})
	if got := next.(model).launchRec; got != m.launchRec {
		t.Errorf("a poll without a record changed it: %+v", got)
	}
}

// `claude --resume` finds an id only under its own cwd's project dir, so a
// resume starts where the transcript lives, not wherever the pane was left.
func TestResumeDirFor(t *testing.T) {
	const repo = "/r/proj"
	wt := repo + "/.claude/worktrees/feat"
	in := func(dir string) string {
		return filepath.Join("/h/.claude/projects", claudeProjectDirName(dir), "sess-1.jsonl")
	}
	cases := []struct {
		name                         string
		sessionCwd, cwd, work, jsonl string
		want                         string
	}{
		{"no transcript known: the pane's cwd", wt, repo, repo, "", repo},
		{"waiting placeholder: the pane's cwd", wt, repo, repo, waitingTranscript("/h/.claude/projects/x"), repo},
		{"claude never chdir'd into the worktree it entered", wt + "/cmd/x", repo, repo, in(wt), wt},
		{"a tool cd left the pane in a subdirectory", "", repo + "/cmd/x", repo, in(repo), repo},
		{"only the launch dir matches", "/elsewhere", "/other", repo, in(repo), repo},
		{"nothing matches: the pane's cwd, then recreateDir's fallback", "/a", "/b", "/c", in(wt), "/b"},
		{"nothing known at all", "", "", "/c", in(wt), ""},
	}
	for _, c := range cases {
		if got := resumeDirFor(c.sessionCwd, c.cwd, c.work, c.jsonl); got != c.want {
			t.Errorf("%s: resumeDirFor = %q, want %q", c.name, got, c.want)
		}
	}
}

// no-shell with a `t` shell ([head, [claude | shell]]): the shell took the
// whole row and the head kept its rows, so claude goes back left of the
// shell at the complement of `t`'s size. Splitting the 4-row head instead
// left claude one row (seen on tmux 3.8). Without the `t` shell the head took
// the space and is split as before.
func TestPlanRecreateSplitNoShell(t *testing.T) {
	cases := []struct {
		name  string
		panes []paneGeom
		shape headShape
		want  recreateSplit
	}{
		{
			"`t` shell took claude's row",
			[]paneGeom{{id: "%1", height: 4, width: 120, atTop: true}, {id: "%7", height: 35, width: 120}},
			headShape{rows: 4, layout: layoutNoShell},
			recreateSplit{target: "%7", horizontal: true, before: true, size: "70%"},
		},
		{
			"`t` shell at a configured size",
			[]paneGeom{{id: "%1", height: 4, width: 120, atTop: true}, {id: "%7", height: 35, width: 120}},
			headShape{rows: 4, layout: layoutNoShell, shellSize: "40"},
			recreateSplit{target: "%7", horizontal: true, before: true, size: "79"},
		},
		{
			"no other pane: the head grew",
			[]paneGeom{{id: "%1", height: 40, width: 120, atTop: true}},
			headShape{rows: 4, layout: layoutNoShell},
			recreateSplit{target: "%1", resizeHead: true},
		},
	}
	for _, c := range cases {
		if got := planRecreateSplit("%1", c.panes, c.shape); got != c.want {
			t.Errorf("%s: plan = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestLaunchLayoutOf(t *testing.T) {
	for in, want := range map[string]launchLayout{
		"":             layoutShellRight,
		"bogus":        layoutShellRight,
		"no-shell":     layoutNoShell,
		"shell-bottom": layoutShellBottom,
		"head-bottom":  layoutHeadBottom,
		"shell-right":  layoutShellRight,
	} {
		if got := launchLayoutOf(in); got != want {
			t.Errorf("launchLayoutOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClaudeShareEdges(t *testing.T) {
	cases := []struct {
		name  string
		shape headShape
		dim   int
		want  string
	}{
		{"0% is not a size", headShape{shellSize: "0%"}, 120, "70%"},
		{"100% leaves claude nothing", headShape{shellSize: "100%"}, 120, "70%"},
		{"not a number", headShape{shellSize: "abc"}, 120, "70%"},
		{"absolute as wide as the pane", headShape{shellSize: "120"}, 120, "70%"},
		{"absolute leaving only the separator", headShape{shellSize: "119"}, 120, "70%"},
		{"shell-bottom default", headShape{layout: layoutShellBottom, shellSize: "abc"}, 34, "80%"},
		{"shell-bottom absolute is rows", headShape{layout: layoutShellBottom, shellSize: "10"}, 34, "23"},
	}
	for _, c := range cases {
		if got := claudeShare(c.shape, c.dim); got != c.want {
			t.Errorf("%s: claudeShare = %q, want %q", c.name, got, c.want)
		}
	}
	// shell-bottom sizes by the target's height, not its width.
	panes := []paneGeom{{id: "%1", height: 5, width: 120, atTop: true}, {id: "%3", height: 34, width: 120}}
	got := planRecreateSplit("%1", panes, headShape{rows: 5, layout: layoutShellBottom, shellSize: "10"})
	if want := (recreateSplit{target: "%3", before: true, size: "23"}); got != want {
		t.Errorf("shell-bottom absolute: plan = %+v, want %+v", got, want)
	}
}

func TestDeclaredShellSize(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, ".claudemux.yml")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if got := declaredShellSize(write("shell_size: \"25%\"\n"), "40%"); got != "25%" {
		t.Errorf("project override: %q, want 25%%", got)
	}
	if got := declaredShellSize(write("shell_size: \"0%\"\n"), "40%"); got != "40%" {
		t.Errorf("illegal project size: %q, want config's 40%%", got)
	}
	if got := declaredShellSize(write("shell_size: \"0%\"\n"), "wide"); got != "" {
		t.Errorf("both illegal: %q, want none", got)
	}
	if got := declaredShellSize("", ""); got != "" {
		t.Errorf("neither set: %q", got)
	}
	if got := shellSplitSize("", ""); got != defaultShellSplitSize {
		t.Errorf("shellSplitSize default: %q", got)
	}
}

// A session whose claude is gone but whose transcript was continued elsewhere
// still follows the continuation: only the MRU guess is skipped.
func TestFollowTargetClaudeGoneStillFollowsContinuation(t *testing.T) {
	projects := t.TempDir()
	dir := filepath.Join(projects, "-p")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "old.jsonl")
	next := filepath.Join(dir, "new.jsonl")
	if err := os.WriteFile(old, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(next, []byte(`{"type":"user"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, via := followTarget("", false, true, old, time.Time{}, map[string]string{"old": "new"}, projects)
	if got != next || via != "continued-in" {
		t.Errorf("followTarget = (%q, %q), want (%q, continued-in)", got, via, next)
	}
}

// The first capture writes the whole record in one tmux call and returns it;
// a write tmux refuses leaves the head holding what it had.
func TestMirrorLaunchRecordWrites(t *testing.T) {
	log := restartTmux{paneCmd: "claude -n x"}.install(t)
	got, miss := mirrorLaunchRecord("%1", "%2", "/a", "s1", launchRecord{}, "")
	if want := (launchRecord{cmd: "claude -n x", cwd: "/a", session: "s1"}); got != want || miss != "" {
		t.Errorf("first capture = (%+v, %q), want (%+v, \"\")", got, miss, want)
	}
	calls := readCalls(t, log)
	sets := 0
	for _, line := range strings.Split(calls, "\n") {
		if strings.HasPrefix(line, "set-option") {
			sets++
		}
	}
	want := "set-option -p -t %1 " + claudeCmdOption + " claude -n x ; set-option -p -t %1 " + claudeCwdOption +
		" /a ; set-option -p -t %1 " + claudeSessionOption + " s1\n"
	if sets != 1 || !strings.Contains(calls, want) {
		t.Errorf("want exactly one call %q, got %d set-option calls:\n%s", want, sets, calls)
	}

	restartTmux{paneCmd: "claude -n x", failSetHead: true}.install(t)
	have := launchRecord{cmd: "claude -n x", cwd: "/a", session: "s1"}
	if got, _ := mirrorLaunchRecord("%1", "%2", "/b", "s1", have, ""); got != have {
		t.Errorf("failed write returned %+v, want %+v", got, have)
	}
}

// A command read tmux did not answer is not "this pane has no command": the
// pane is asked again next poll.
func TestMirrorLaunchRecordTransientReadNotAMiss(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho 'server exited unexpectedly' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	if _, miss := mirrorLaunchRecord("%1", "%2", "/a", "s1", launchRecord{cwd: "/a", session: "s1"}, ""); miss != "" {
		t.Errorf("miss = %q after a failed read, want none", miss)
	}
}

// fireClaudeRestart wired through the model: the record, the launch dir, the
// head's configured rows and the claude pane the model holds all reach the
// recreate, and the outcome comes back into the model.
func TestFireClaudeRestartRecreatesThroughModel(t *testing.T) {
	for _, tt := range []struct {
		name       string
		sessionCwd bool // a known, existing session cwd fills the record's
	}{
		{"launch dir", false},
		{"session cwd", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			log := restartTmux{
				listing:  headOnlyListing,
				geometry: `%1 40 120 1 0\n`,
				record:   `\t\t`,
			}.install(t)
			t.Setenv("HOME", t.TempDir()) // no transcript for s1 anywhere
			m := teardownTestModel()
			m.headRows = HeadConfig{}.Rows()
			m.workDir = t.TempDir()
			m.paneDir = "/panes"
			m.sessionCwd = ""
			wantDir := m.workDir
			if tt.sessionCwd {
				m.sessionCwd = t.TempDir()
				wantDir = m.sessionCwd
			}
			m.claudeGone = true
			m.claudePane = "%5"
			m.launchRec = launchRecord{cmd: "claude -n x", session: "s1"}
			m, _ = pressKey(m, "c")
			m, cmd := pressKey(m, "c")
			if cmd == nil {
				t.Fatal("c c did not fire")
			}
			if !m.claudeRestartBusy {
				t.Error("fired restart not marked busy")
			}
			msg := cmd()
			calls := readCalls(t, log)
			for _, want := range []string{
				"split-window -d -v -t %1 -c " + wantDir + " -P -F #{pane_id}",
				"respawn-pane -k -t %42 -c " + wantDir + " cd '" + wantDir + "' && exec claude -n x --resume s1",
				"resize-pane -t %1 -y " + strconv.Itoa(HeadConfig{}.Rows()),
			} {
				if !strings.Contains(calls, want+"\n") {
					t.Errorf("missing %q in:\n%s", want, calls)
				}
			}
			next, _ := m.Update(msg)
			m = next.(model)
			if m.claudePane != "%42" || m.claudeRestartBusy {
				t.Errorf("after the outcome: claudePane=%q busy=%v, want %%42 and idle", m.claudePane, m.claudeRestartBusy)
			}
		})
	}
}

// Resuming the followed session from a pane that never chdir'd into the
// worktree it entered: the recreate starts in the worktree, where the
// transcript is.
func TestFireClaudeRestartResumesInTranscriptDir(t *testing.T) {
	repo := t.TempDir()
	wt := filepath.Join(repo, "wt")
	if err := os.Mkdir(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	log := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0\n`, record: `\t\t`}.install(t)
	m := teardownTestModel()
	m.workDir = repo
	m.sessionID = "sess-1"
	m.jsonlPath = filepath.Join("/h/.claude/projects", claudeProjectDirName(wt), "sess-1.jsonl")
	m.sessionCwd = wt
	m.claudePane = "%5"
	m.launchRec = launchRecord{cmd: "claude", cwd: repo, session: "sess-1"}
	m, _ = pressKey(m, "c")
	_, cmd := pressKey(m, "c")
	if cmd == nil {
		t.Fatal("c c did not fire")
	}
	cmd()
	if calls := readCalls(t, log); !strings.Contains(calls, "split-window -d -v -t %1 -c "+wt+" -P") {
		t.Errorf("did not start in the transcript's dir %q:\n%s", wt, calls)
	}
}

// The model's record wins over a stale one left on the head pane, and the
// stale record's cwd (another session's) is not used.
func TestRestartClaudeCmdModelRecordBeatsStaleHeadRecord(t *testing.T) {
	launch := t.TempDir()
	old := t.TempDir()
	log := restartTmux{
		listing:  headOnlyListing,
		geometry: `%1 40 120 1 0\n`,
		record:   `old-claude\t` + old + `\told-sess`,
	}.install(t)
	rec := launchRecord{cmd: "new-claude", session: "s2"}
	restartClaudeCmd("%1", "/panes", launch, "", "%5", "s2", rec, headShape{rows: 5})()
	calls := readCalls(t, log)
	if !strings.Contains(calls, "exec new-claude --resume s2\n") {
		t.Errorf("model command not used:\n%s", calls)
	}
	if strings.Contains(calls, old) || !strings.Contains(calls, "-c "+launch+" ") {
		t.Errorf("stale cwd used, or launch dir not:\n%s", calls)
	}
}

// A head re-executed after the pane closed never saw it (lastPane ""), and the
// head pane holds nothing; the model's record alone is enough to recreate.
func TestRestartClaudeCmdRecreatesFromModelRecordAlone(t *testing.T) {
	log := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0\n`, record: `\t\t`}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "", "s1", launchRecord{cmd: "claude", session: "s1"}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "resuming claude…" || got.pane != "%42" {
		t.Fatalf("msg = %#v", msg)
	}
	if calls := readCalls(t, log); !strings.Contains(calls, "split-window ") {
		t.Errorf("no split:\n%s", calls)
	}
}

// Every way a recreate can fail before claude runs: what the chip says, and
// what must not have happened.
func TestRestartClaudeCmdRecreateFailures(t *testing.T) {
	base := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0\n`, record: `claude\t\tsess-1`}
	cases := []struct {
		name     string
		mod      func(*restartTmux)
		resumeID string
		want     string
		must     []string
		mustNot  []string
	}{
		{"geometry read fails: no blind split", func(f *restartTmux) { f.failList = true }, "",
			"tmux not answering", nil, []string{"split-window"}},
		{"split fails", func(f *restartTmux) { f.failSplit = true }, "",
			"restart failed", nil, []string{"respawn-pane", "set-option -p -t %42"}},
		{"split prints no pane id", func(f *restartTmux) { f.splitNoID = true }, "",
			"restart failed (check for a stray pane)", nil, []string{"respawn-pane", "kill-pane"}},
		{"remain-on-exit refused", func(f *restartTmux) { f.failRemain = true }, "",
			"restart failed", []string{"kill-pane -t %42"}, []string{"respawn-pane"}},
		{"bad resume id", func(*restartTmux) {}, "bad;id",
			"restart refused", nil, []string{"split-window", "respawn-pane"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := base
			c.mod(&f)
			log := f.install(t)
			msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", c.resumeID, launchRecord{}, headShape{rows: 5})()
			got, _ := msg.(claudeRestartMsg)
			if got.note != c.want || got.pane != "" {
				t.Errorf("msg = %#v, want note %q and no pane", got, c.want)
			}
			calls := readCalls(t, log)
			for _, s := range c.must {
				if !strings.Contains(calls, s) {
					t.Errorf("missing %q in:\n%s", s, calls)
				}
			}
			for _, s := range c.mustNot {
				if strings.Contains(calls, s) {
					t.Errorf("unexpected %q in:\n%s", s, calls)
				}
			}
		})
	}
}

// A head re-executed after claude crashed never saw its pane (lastPane ""),
// and the poll's listing drops the dead pane. The corpse still carries the
// claude command option, so `c` respawns it in place rather than splitting a
// second claude beside it.
func TestRestartClaudeCmdRespawnsDeadPaneAfterReexec(t *testing.T) {
	log := restartTmux{
		listing:   headOnlyListing,
		deadPanes: `%5 @1 1 1\n`,
		paneCmd:   "claude -n x",
		record:    `claude -n x\t\tsess-1`,
	}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "", "sess-1", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "resuming claude…" || got.pane != "%5" {
		t.Fatalf("msg = %#v", msg)
	}
	calls := readCalls(t, log)
	if !strings.Contains(calls, "respawn-pane -k -t %5 exec claude -n x --resume sess-1\n") {
		t.Errorf("no in-place respawn of the dead pane:\n%s", calls)
	}
	if strings.Contains(calls, "split-window") {
		t.Errorf("split beside a dead claude:\n%s", calls)
	}

	// tmux not answering the dead-pane read: no split on a guess.
	log = restartTmux{listing: headOnlyListing, failDeadList: true, record: `claude\t\tsess-1`}.install(t)
	msg = restartClaudeCmd("%1", "/panes", "/launch", "", "", "", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "tmux not answering" {
		t.Errorf("failed dead-pane read: note = %q", got.note)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "split-window") {
		t.Errorf("split without knowing about dead panes:\n%s", calls)
	}
}

func TestPickDeadClaudePane(t *testing.T) {
	cases := []struct {
		name, listing, want string
	}{
		{"none", "%1 @1 0 1\n%3 @1 0 0\n", ""},
		{"dead, but not claude's (no option)", "%1 @1 0 1\n%3 @1 1 0\n", ""},
		{"live claude pane is not a corpse", "%1 @1 0 1\n%3 @1 0 1\n", ""},
		{"dead claude pane", "%1 @1 0 1\n%3 @1 1 1\n", "%3"},
		{"head's window first", "%1 @2 0 1\n%3 @1 1 1\n%4 @2 1 1\n", "%4"},
		{"another window when the head's has none", "%1 @2 0 1\n%3 @1 1 1\n", "%3"},
		{"the head itself never", "%1 @1 1 1\n", ""},
	}
	for _, c := range cases {
		if got := pickDeadClaudePane(c.listing, "%1"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Once claude runs in the new pane, a resize, select or option write that
// fails is cosmetic: the outcome is still a success naming the new pane, and
// the running claude is never killed.
func TestRestartClaudeCmdRecreateCosmeticFailures(t *testing.T) {
	base := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0\n`, record: `claude\t\tsess-1`}
	for _, c := range []struct {
		name     string
		mod      func(*restartTmux)
		resumeID string
		want     string
	}{
		{"resize fails", func(f *restartTmux) { f.failResize = true }, "", "restarting claude…"},
		{"select fails", func(f *restartTmux) { f.failSelect = true }, "sess-1", "resuming claude…"},
		{"cmd option on the new pane fails", func(f *restartTmux) { f.failCmdOption = true }, "", "restarting claude…"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := base
			c.mod(&f)
			log := f.install(t)
			msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", c.resumeID, launchRecord{}, headShape{rows: 5})()
			if got, _ := msg.(claudeRestartMsg); got.note != c.want || got.pane != "%42" {
				t.Errorf("msg = %#v, want %q on %%42", msg, c.want)
			}
			calls := readCalls(t, log)
			if strings.Contains(calls, "kill-pane") {
				t.Errorf("killed a running claude over a cosmetic failure:\n%s", calls)
			}
			if !strings.Contains(calls, "respawn-pane -k -t %42 ") {
				t.Errorf("claude never started:\n%s", calls)
			}
		})
	}
}

// A split tmux was killed for (the deadline) or that failed without saying
// why may have made a pane all the same.
func TestRestartClaudeCmdSilentSplitFailure(t *testing.T) {
	restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0\n`, record: `claude\t\tsess-1`, splitSilent: true}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", "", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restart failed (check for a stray pane)" || got.pane != "" {
		t.Errorf("msg = %#v", msg)
	}
}

// A head that never saw a claude pane, in a session whose head pane holds no
// record at all, says so rather than "no claude pane yet".
func TestRestartClaudeCmdNoLaunchRecord(t *testing.T) {
	log := restartTmux{listing: headOnlyListing, record: `\t\t`}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "", "", "", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "no claude pane, and no launch record kept" {
		t.Errorf("note = %q", got.note)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "split-window") || strings.Contains(calls, "respawn-pane") {
		t.Errorf("acted without a record:\n%s", calls)
	}
}

// The respawn path's failures: what the chip says, and that a pane that is
// there is never split beside.
func TestRestartClaudeCmdRespawnPaths(t *testing.T) {
	base := restartTmux{listing: headOnlyListing, lastPane: "present"}
	cases := []struct {
		name     string
		mod      func(*restartTmux)
		resumeID string
		rec      launchRecord
		want     string
		wantPane string
		must     string
	}{
		{"respawn fails", func(f *restartTmux) { f.paneCmd = "claude"; f.failRespawn = true }, "", launchRecord{},
			"restart failed", "", ""},
		{"pane_start_command fallback", func(f *restartTmux) { f.startCmd = `"exec env A=1 claude -n x"` }, "", launchRecord{},
			"restarting claude…", "%5", "respawn-pane -k -t %5 exec env A=1 claude -n x\n"},
		{"unsafe resume id refused", func(f *restartTmux) { f.paneCmd = "claude" }, "bad;id", launchRecord{},
			"restart refused", "", ""},
		{"tmux did not answer, no record to fall back on", func(f *restartTmux) { f.failOption = true; f.failStart = true }, "", launchRecord{},
			"tmux not answering", "", ""},
		{"tmux did not answer, the record's command runs", func(f *restartTmux) { f.failOption = true; f.failStart = true }, "", launchRecord{cmd: "claude -r"},
			"restarting claude…", "%5", "respawn-pane -k -t %5 exec claude -r\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := base
			c.mod(&f)
			log := f.install(t)
			msg := restartClaudeCmd("%1", "/panes", "/launch", "", "%5", c.resumeID, c.rec, headShape{rows: 5})()
			if got, _ := msg.(claudeRestartMsg); got.note != c.want || got.pane != c.wantPane {
				t.Errorf("msg = %#v, want %q on %q", msg, c.want, c.wantPane)
			}
			calls := readCalls(t, log)
			if strings.Contains(calls, "split-window") {
				t.Errorf("split beside a pane that is there:\n%s", calls)
			}
			if c.must != "" && !strings.Contains(calls, c.must) {
				t.Errorf("missing %q in:\n%s", c.must, calls)
			}
		})
	}
}

// readClaudeCommand's contract: a command, or ("", nil) only when tmux
// answered both reads and there is no claude command, or an error when the
// reads failed.
func TestReadClaudeCommandContract(t *testing.T) {
	cases := []struct {
		name    string
		fake    restartTmux
		want    string
		wantErr bool
	}{
		{"option set", restartTmux{paneCmd: "claude -n x"}, "claude -n x", false},
		{"option read fails, start command recovers it", restartTmux{failOption: true, startCmd: `"exec claude -n x"`}, "claude -n x", false},
		{"option empty, start command recovers it", restartTmux{startCmd: `"exec claude -n x"`}, "claude -n x", false},
		{"option empty, display-message fails", restartTmux{failStart: true}, "", true},
		{"option read fails, start command is not claude", restartTmux{failOption: true, startCmd: "zsh"}, "", true},
		{"option read fails, no start command", restartTmux{failOption: true}, "", true},
		{"both answer, nothing to recover", restartTmux{}, "", false},
		{"both answer, start command is a shell", restartTmux{startCmd: "/bin/zsh"}, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.fake.install(t)
			got, err := readClaudeCommand("%5")
			if got != c.want || (err != nil) != c.wantErr {
				t.Errorf("readClaudeCommand = (%q, %v), want (%q, err=%v)", got, err, c.want, c.wantErr)
			}
		})
	}
}

// A last claude pane still in the live listing is not gone, whatever it runs
// (a respawn or recreate starting: a shell or the boot holder). A node pane
// is claude, and so is one in another window of the session.
func TestClaudeGoneFromLiveLastPane(t *testing.T) {
	cases := []struct {
		name, listing, lastPane string
		want                    bool
	}{
		{"last pane starting (zsh)", "%1 @1 claudemux-head /w\n%42 @1 zsh /w\n", "%42", false},
		{"last pane held by the boot holder", "%1 @1 claudemux-head /w\n%42 @1 claudemux-head /w\n", "%42", false},
		{"last pane gone (or dead)", "%1 @1 claudemux-head /w\n%7 @1 zsh /w\n", "%42", true},
		{"claude runs as node", "%1 @1 claudemux-head /w\n%2 @1 node /w\n", "%5", false},
		{"claude in another window", "%1 @1 claudemux-head /w\n%2 @2 claude /w\n", "%5", false},
	}
	for _, c := range cases {
		hp := headPoll{ok: true, listing: c.listing}
		if got := claudeGoneFrom(hp, "%1", c.lastPane, launchRecord{session: "s1"}); got != c.want {
			t.Errorf("%s: claudeGoneFrom = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPaneStateOfNoPaneIsUnknown(t *testing.T) {
	if got := paneStateOf(""); got != paneUnknown {
		t.Errorf("paneStateOf(\"\") = %v, want paneUnknown", got)
	}
}

// Resuming the launch record's session (a re-executed head, bound to
// nothing): its transcript is found by id, and the recreate starts in its
// project dir rather than the subdirectory a tool `cd` left the pane in.
func TestFireClaudeRestartResumesRecordSessionInTranscriptDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := t.TempDir()
	wt := filepath.Join(repo, "wt")
	if err := os.Mkdir(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(home, ".claude", "projects", claudeProjectDirName(wt), "sess-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0\n`, record: `\t\t`}.install(t)
	m := teardownTestModel()
	m.workDir = repo
	m.sessionID = ""
	m.sessionCwd = ""
	m.claudeGone = true
	m.claudePane = "%5"
	m.launchRec = launchRecord{cmd: "claude", cwd: filepath.Join(wt, "cmd", "x"), session: "sess-1"}
	m, _ = pressKey(m, "c")
	m, cmd := pressKey(m, "c")
	if cmd == nil {
		t.Fatal("c c did not fire")
	}
	if m.launchRec.cwd != filepath.Join(wt, "cmd", "x") {
		t.Errorf("fire rewrote the record's cwd: %q", m.launchRec.cwd)
	}
	cmd()
	if calls := readCalls(t, log); !strings.Contains(calls, "split-window -d -v -t %1 -c "+wt+" -P") {
		t.Errorf("did not start in the transcript's dir %q:\n%s", wt, calls)
	}
}

// While a restart is in flight the chip says so, past the note TTL and over
// the "no claude pane" chip, so `c` (ignored meanwhile) is not invited.
func TestClaudeRestartBusyChip(t *testing.T) {
	m := teardownTestModel()
	m.claudeGone = true
	m.claudePane = "%5"
	m, _ = pressKey(m, "c")
	m, cmd := pressKey(m, "n")
	if cmd == nil {
		t.Fatal("n did not fire")
	}
	if chip := m.statusChip(time.Now()); chip != "↻ restarting…" {
		t.Errorf("chip in flight = %q", chip)
	}
	if chip := m.statusChip(time.Now().Add(2 * teardownNoteTTL)); chip != "↻ restarting…" {
		t.Errorf("chip in flight past the TTL = %q", chip)
	}
}

// After a restart started claude, a poll that still says gone (launched
// before it, on the old pane) is ignored for claudeGoneQuiet, or until a
// poll lists a live claude.
func TestClaudeGoneQuietAfterRestart(t *testing.T) {
	m := teardownTestModel()
	m.claudeGone = true
	m.claudePane = "%5"
	next, _ := m.Update(claudeRestartMsg{note: "restarting claude…", pane: "%42"})
	m = next.(model)
	if m.claudeGone {
		t.Fatal("a restart that started claude left claudeGone set")
	}
	stale := dataMsg{time: time.Now(), claudeGone: true, claudeGoneOK: true}
	next, _ = m.Update(stale)
	if next.(model).claudeGone {
		t.Error("a stale gone report flashed the chip right after the restart")
	}
	// Past the window, a gone report counts: the new claude died at once.
	m.claudeGoneQuietUntil = time.Now().Add(-time.Second)
	next, _ = m.Update(stale)
	if !next.(model).claudeGone {
		t.Error("gone ignored after the quiet window")
	}
	// A poll that lists the live claude ends the window early.
	next, _ = m.Update(claudeRestartMsg{note: "restarting claude…", pane: "%42"})
	m = next.(model)
	next, _ = m.Update(dataMsg{time: time.Now(), claudePane: "%42", claudeGoneOK: true})
	m = next.(model)
	if !m.claudeGoneQuietUntil.IsZero() {
		t.Error("a poll that saw the claude did not end the quiet window")
	}
	next, _ = m.Update(stale)
	if !next.(model).claudeGone {
		t.Error("gone ignored after a poll had seen the new claude")
	}
}

// A teardown is the only chip the user must answer: it outranks the
// standing "no claude pane".
func TestTeardownChipOutranksClaudeGone(t *testing.T) {
	m := teardownTestModel()
	m.claudeGone = true
	m.teardown = teardownDirect
	want := m.teardownChipText(time.Now())
	if want == "" {
		t.Fatal("teardown shows no chip")
	}
	if chip := m.statusChip(time.Now()); chip != want {
		t.Errorf("chip = %q, want the teardown's %q", chip, want)
	}
}

// Each failure kind keeps its own dedup slot: a command-read failure and a
// write failure that alternate are each logged once, not every poll.
func TestLaunchRecordLogfDedupsPerKind(t *testing.T) {
	t.Cleanup(func() {
		launchRecordLogReset(launchLogCmdRead)
		launchRecordLogReset(launchLogWrite)
	})
	launchRecordLogReset(launchLogCmdRead)
	launchRecordLogReset(launchLogWrite)
	if !launchRecordLogf(launchLogCmdRead, "read failed") {
		t.Fatal("first read failure not logged")
	}
	if !launchRecordLogf(launchLogWrite, "write failed") {
		t.Fatal("first write failure not logged")
	}
	if launchRecordLogf(launchLogCmdRead, "read failed") || launchRecordLogf(launchLogWrite, "write failed") {
		t.Error("an alternating failure was logged again")
	}
	launchRecordLogReset(launchLogWrite)
	if !launchRecordLogf(launchLogWrite, "write failed") {
		t.Error("a failure after a reset was not logged")
	}
}

// pollClaude's wiring: the record is mirrored only from a live claude with a
// real transcript (never a waiting placeholder), and a failed tmux read
// reports claudeGoneOK false so the model keeps what it had.
func TestPollClaudeWiring(t *testing.T) {
	restartTmux{}.install(t) // tmuxServerStart: no answer, every map accepted
	home := t.TempDir()
	t.Setenv("HOME", home)
	projects := filepath.Join(home, ".claude", "projects")
	paneDir := t.TempDir()
	writeMap := func(session string) {
		transcript := filepath.Join(projects, "-w", session+".jsonl")
		body := `{"session_id":"` + session + `","transcript_path":"` + transcript + `","cwd":"/w"}`
		if err := os.WriteFile(filepath.Join(paneDir, "2.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mirrored := 0
	mirror := func(_, _, _, _ string, have launchRecord, miss string) (launchRecord, string) {
		mirrored++
		return have, miss
	}
	live := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n%2 @1 claude /w\n"}
	in := claudePollIn{follow: true, selfPane: "%1", paneDir: paneDir, projectsDir: projects, lastPane: "%2"}

	// Mapped to a session with no transcript yet: the waiting placeholder.
	writeMap("s-new")
	out := pollClaude(live, in, mirror)
	if mirrored != 0 {
		t.Errorf("mirrored from a waiting transcript (%d calls)", mirrored)
	}
	if out.claudePane != "%2" || !out.claudeGoneOK || out.claudeGone {
		t.Errorf("live poll = %+v", out)
	}

	// The transcript exists: mirrored.
	if err := os.MkdirAll(filepath.Join(projects, "-w"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projects, "-w", "s-new.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pollClaude(live, in, mirror)
	if mirrored != 1 {
		t.Errorf("not mirrored from a live transcript (%d calls)", mirrored)
	}

	// A failed read: nothing said about claude, and no mirror.
	out = pollClaude(headPoll{}, in, mirror)
	if out.claudeGoneOK || out.claudeGone || out.claudePane != "" || mirrored != 1 {
		t.Errorf("failed read = %+v (mirror calls %d)", out, mirrored)
	}
}
