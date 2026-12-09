package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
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
	if got := mergeLaunchRecord(prev, launchRecord{cwd: "/b", session: "s1"}); got != (launchRecord{cmd: "claude", cwd: "/b", session: "s1"}) {
		t.Errorf("merge = %+v", got)
	}
	// A cwd with no session says nothing about whose it is: prev keeps its
	// own rather than pairing its session with a stranger's dir.
	if got := mergeLaunchRecord(prev, launchRecord{cwd: "/b"}); got != prev {
		t.Errorf("sessionless cwd merged over a session's: %+v", got)
	}
	// With no session on either side the cwd is all there is.
	if got := mergeLaunchRecord(launchRecord{cmd: "claude"}, launchRecord{cwd: "/b"}); got != (launchRecord{cmd: "claude", cwd: "/b"}) {
		t.Errorf("sessionless merge = %+v", got)
	}
	if got := mergeLaunchRecord(prev, launchRecord{}); got != prev {
		t.Errorf("an empty read erased the record: %+v", got)
	}
}

func TestLaunchRecordSetArgsSkipsEmptyFields(t *testing.T) {
	got := launchRecordSetArgs("%1", launchRecord{}, launchRecord{cmd: "claude -n x", session: "s1"})
	want := []string{
		"set-option", "-p", "-t", "%1", claudeCmdOption, "claude -n x", ";",
		"set-option", "-p", "-t", "%1", claudeSessionOption, "s1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("args = %q\nwant  %q", got, want)
	}
	if got := launchRecordSetArgs("%1", launchRecord{}, launchRecord{}); len(got) != 0 {
		t.Errorf("empty record wrote %q", got)
	}
	if got := launchRecordSetArgs("%1", launchRecord{cmd: "claude"}, launchRecord{}); len(got) != 0 {
		t.Errorf("an unknown command was written as a forget: %q", got)
	}
}

// A cwd the new record dropped (another session's) is unset on the pane,
// whoever writes: a later readLaunchRecord must not merge it back.
func TestLaunchRecordSetArgsUnsetsDroppedCwd(t *testing.T) {
	prev := launchRecord{cmd: "claude", cwd: "/old", session: "s1"}
	got := launchRecordSetArgs("%1", prev, launchRecord{cmd: "claude", session: "s2"})
	want := []string{
		"set-option", "-p", "-t", "%1", claudeCmdOption, "claude", ";",
		"set-option", "-p", "-u", "-t", "%1", claudeCwdOption, ";",
		"set-option", "-p", "-t", "%1", claudeSessionOption, "s2",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("args = %q\nwant  %q", got, want)
	}
	if got := launchRecordSetArgs("%1", launchRecord{}, launchRecord{session: "s2"}); len(got) != 6 {
		t.Errorf("unset a cwd the pane never held: %q", got)
	}
}

// tmux reads an argument ending in ";" as a command separator (3.8 stores
// "a" for `set @x 'a;'`); a trailing "\;" is the literal.
func TestTmuxLiteral(t *testing.T) {
	for in, want := range map[string]string{
		"claude":      "claude",
		"claude x;":   `claude x\;`,
		"a;b":         "a;b",
		`ends in \;`:  `ends in \\;`,
		"":            "",
		"/w/odd dir;": `/w/odd dir\;`,
	} {
		if got := tmuxLiteral(in); got != want {
			t.Errorf("tmuxLiteral(%q) = %q, want %q", in, got, want)
		}
	}
	got := launchRecordSetArgs("%1", launchRecord{}, launchRecord{cmd: "claude x;"})
	if got[len(got)-1] != `claude x\;` {
		t.Errorf("record value not escaped: %q", got)
	}
	args, _ := respawnArgs("%5", "claude x;", "")
	if args[len(args)-1] != `exec claude x\;` {
		t.Errorf("respawn line not escaped: %q", args)
	}
	split := recreateSplitArgs(recreateSplit{target: "%1"}, "/w/d;")
	if !slices.Contains(split, `/w/d\;`) {
		t.Errorf("split dir not escaped: %q", split)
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
	got := parsePaneGeoms("%1 40 120 1 0 0\n%3 35 36 0 0 1\nbad line\n%4 x 1 0 0 1\n%5 1 1 0 0\n")
	want := []paneGeom{
		{id: "%1", height: 40, width: 120, atTop: true},
		{id: "%3", height: 35, width: 36, atBottom: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parsePaneGeoms = %+v, want %+v", got, want)
	}
}

// Where tmux put claude's space decides what to split: the head when it grew
// (no-shell; head-bottom with its shell closed, leaving the head alone;
// shell-bottom on an older tmux), the pane that took it otherwise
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
			[]paneGeom{{id: "%1", height: 5, width: 120, atTop: true}, {id: "%3", height: 34, width: 120, atBottom: true}},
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
			// What tmux really reports: the head fills the window, so it is at
			// the top. Splitting below it flipped the layout to head-top.
			"head-bottom, the head alone fills the window: claude still goes above",
			[]paneGeom{{id: "%1", height: 40, width: 120, atTop: true, atBottom: true}},
			headShape{rows: 5, layout: "head-bottom"},
			recreateSplit{target: "%1", before: true, resizeHead: true},
		},
		{
			"shell-right, head alone: below",
			[]paneGeom{{id: "%1", height: 40, width: 120, atTop: true, atBottom: true}},
			shellRight,
			recreateSplit{target: "%1", resizeHead: true},
		},
		{
			"no layout known: the geometry, head at the bottom",
			[]paneGeom{{id: "%1", height: 40, width: 120, atBottom: true}},
			headShape{rows: 5, layout: "bogus"},
			recreateSplit{target: "%1", before: true, resizeHead: true},
		},
		{
			// [head, [claude | t], shell]: the `t` shell took claude's row,
			// and is not the bottom pane, so claude goes back left of it at
			// `t`'s complement rather than stacked above it.
			"shell-bottom with a `t` shell: beside the `t` shell",
			[]paneGeom{
				{id: "%1", height: 5, width: 120, atTop: true},
				{id: "%7", height: 26, width: 120},
				{id: "%3", height: 7, width: 120, atBottom: true},
			},
			headShape{rows: 5, layout: "shell-bottom"},
			recreateSplit{target: "%7", horizontal: true, before: true, size: "70%"},
		},
		{
			"shell-bottom with a `t` shell at a declared size",
			[]paneGeom{
				{id: "%1", height: 5, width: 120, atTop: true},
				{id: "%7", height: 26, width: 120},
				{id: "%3", height: 7, width: 120, atBottom: true},
			},
			headShape{rows: 5, layout: "shell-bottom", shellSize: "40"},
			recreateSplit{target: "%7", horizontal: true, before: true, size: "79"},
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
//
// A call the script has no case for exits 99 and is logged to a second file;
// the test fails at cleanup if there was one, unless allowUnmatched is set (a
// test that only needs tmux to say nothing useful), so a new tmux call the
// restart path starts making cannot pass on the script's default.
type restartTmux struct {
	listing       string // list-panes -s (listPanes); "" fails the read
	lastPane      string // %5: "absent", "present" or "error"
	geometry      string // list-panes -t %1 (recreatePanesFormat)
	record        string // the head pane's launch record (launchRecordFormat)
	paneCmd       string // show-option @claudemux_claude_cmd on a claude pane
	startCmd      string // #{pane_start_command} of a claude pane
	deadPanes     string // list-panes -s -F claudeCmdPanesFormat beyond the head; "" is the head alone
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
	failCmdOnce   bool // the first set-option @claudemux_claude_cmd on the new pane fails, the retry works
	failRecord    bool // the head pane's launch-record read fails
	// paneKind answers display-message #{pane_dead} #{pane_current_command}
	// (paneIsClaudes); "" is a dead pane, "-" no output (a missing pane).
	paneKind       string
	allowUnmatched bool
}

func (f restartTmux) install(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	unmatched := filepath.Join(dir, "unmatched")
	if !f.allowUnmatched {
		t.Cleanup(func() {
			if blob, err := os.ReadFile(unmatched); err == nil && len(blob) > 0 {
				t.Errorf("tmux calls the fake has no case for:\n%s", blob)
			}
		})
	}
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
	if f.failCmdOnce {
		once := filepath.Join(dir, "cmd-once")
		cmdOption = `if [ -e '` + once + `' ]; then exit 0; fi; : > '` + once + `'; echo 'tmux says no' >&2; exit 1`
	}
	setHead := fail(f.failSetHead, "exit 0")
	paneKind := lit(`1 claude\n`)
	switch f.paneKind {
	case "":
	case "-":
		paneKind = "exit 0"
	default:
		paneKind = lit(f.paneKind + `\n`)
	}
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
  *"#{pane_dead} #{pane_current_command}") ` + paneKind + ` ;;
  *"#{@claudemux_claude_cmd}"*) ` + fail(f.failRecord, lit(f.record+`\n`)) + ` ;;
  "split-window "*) ` + split + ` ;;
  "set-option -p -t %42 remain-on-exit "*) ` + remain + ` ;;
  "set-option -p -t %42 @claudemux_claude_cmd "*) ` + cmdOption + ` ;;
  "set-option -p -t %1 "*) ` + setHead + ` ;;
  "set-option -p -u -t %1 "*) ` + setHead + ` ;;
  "respawn-pane "*) ` + respawn + ` ;;
  "kill-pane "*) ` + kill + ` ;;
  "resize-pane "*) ` + fail(f.failResize, "exit 0") + ` ;;
  "select-pane "*) ` + fail(f.failSelect, "exit 0") + ` ;;
  "display-message -p #{start_time}") exit 0 ;; # tmuxServerStart: no answer, every pane map accepted
  *) printf '%s\n' "$*" >> '` + unmatched + `'; exit 99 ;;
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
		geometry: `%1 40 120 1 0 1\n`,
		record:   `env C=1 /opt/claude -n remix\t` + wt + `\tsess-1`,
	}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", resumeID: "sess-1", shape: headShape{rows: 5}})()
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
		geometry: `%1 5 120 1 0 0\n%3 34 120 0 0 1\n`,
		record:   `claude\t` + wt + `\tsess-1`,
	}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", shape: headShape{rows: 5}})()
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
		geometry: `%1 40 120 1 0 1\n`,
		record:   `claude\t/gone/worktree\tsess-1`,
	}.install(t)
	restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: launch, lastPane: "%5", shape: headShape{rows: 5}})()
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
		geometry:    `%1 40 120 1 0 1\n`,
		record:      `claude\t\tsess-1`,
		failRespawn: true,
	}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", shape: headShape{rows: 5}})()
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
		geometry:    `%1 40 120 1 0 1\n`,
		record:      `claude\t\tsess-1`,
		failRespawn: true,
		failKill:    true,
	}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restart failed (stray pane %42)" {
		t.Errorf("note = %q", got.note)
	}
}

func TestRestartClaudeCmdNoRecordNoCommand(t *testing.T) {
	restartTmux{listing: headOnlyListing, record: `\t\t`}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", shape: headShape{rows: 5}})()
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
		// `c` needs the record to name the session that ran here.
		{"resume with no session recorded", restartTmux{listing: headOnlyListing, record: `claude\t\t`}, "", "no session recorded — n to start fresh"},
		// A last pane that is still listed live, running neither claude nor
		// node: claude about to start there after a respawn.
		{"last pane still starting", restartTmux{listing: `%1 @1 claudemux-head /w\n%5 @1 zsh /w\n`, lastPane: "absent", record: `claude\t\tsess-1`}, "%5", "no claude pane yet"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log := c.fake.install(t)
			msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: c.lastPane, resumeID: "sess-x", shape: headShape{rows: 5}})()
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
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", resumeID: "sess-1", shape: headShape{rows: 5}})()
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
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", rec: launchRecord{cmd: "env X=1 claude"}, shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restarting claude…" {
		t.Fatalf("note = %q", got.note)
	}
	if calls := readCalls(t, log); !strings.Contains(calls, "respawn-pane -k -t %5 exec env X=1 claude\n") {
		t.Errorf("record's command not used:\n%s", calls)
	}

	restartTmux{listing: headOnlyListing, lastPane: "present"}.install(t)
	msg = restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "no launch command for the claude pane" {
		t.Errorf("note = %q", got.note)
	}
}

// A pane whose command cannot be recovered is asked once, not every poll.
func TestMirrorLaunchRecordRemembersMissedCommand(t *testing.T) {
	log := restartTmux{}.install(t)
	have := launchRecord{cwd: "/a", session: "s1"}
	count := func() int { return strings.Count(readCalls(t, log), "\n") }

	got, _, miss := mirrorLaunchRecord("%1", "%2", "/a", "s1", have, have, "")
	if got != have || miss != "%2" {
		t.Fatalf("first read: (%+v, %q), want (%+v, %%2)", got, miss, have)
	}
	first := count()
	if first == 0 {
		t.Fatal("first read made no tmux calls")
	}
	got, _, miss = mirrorLaunchRecord("%1", "%2", "/a", "s1", got, got, miss)
	if count() != first || miss != "%2" {
		t.Errorf("re-read a pane already known to have no command (%d calls after %d)", count(), first)
	}
	_, _, miss = mirrorLaunchRecord("%1", "%3", "/a", "s1", got, got, miss)
	if count() == first || miss != "%3" {
		t.Error("a different pane was not read")
	}
}

// A new session replaces the cwd rather than keeping the old session's.
func TestMirrorLaunchRecordNewSessionReplacesCwd(t *testing.T) {
	log := restartTmux{paneCmd: "claude"}.install(t)
	have := launchRecord{cmd: "claude", cwd: "/old", session: "s1"}
	got, held, _ := mirrorLaunchRecord("%1", "%2", "", "s2", have, have, "")
	if want := (launchRecord{cmd: "claude", session: "s2"}); got != want || held != want {
		t.Errorf("record = %+v (held %+v), want %+v", got, held, want)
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
	next, _ = m.Update(dataMsg{time: time.Now(), claudePollOut: claudePollOut{claudeGoneOK: true}})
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
	next, _ := m.Update(dataMsg{time: time.Now(), claudePollOut: claudePollOut{launchRec: launchRecord{cmd: "claude", session: "s2"}}})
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
	panes := []paneGeom{{id: "%1", height: 5, width: 120, atTop: true}, {id: "%3", height: 34, width: 120, atBottom: true}}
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
	got, held, miss := mirrorLaunchRecord("%1", "%2", "/a", "s1", launchRecord{}, launchRecord{}, "")
	if want := (launchRecord{cmd: "claude -n x", cwd: "/a", session: "s1"}); got != want || held != want || miss != "" {
		t.Errorf("first capture = (%+v, %+v, %q), want (%+v, same, \"\")", got, held, miss, want)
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

	// A write tmux refuses: the observation is kept, the pane is known to
	// hold the old record, and the next call retries the write alone.
	log = restartTmux{paneCmd: "claude -n x", failSetHead: true}.install(t)
	have := launchRecord{cmd: "claude -n x", cwd: "/a", session: "s1"}
	moved := launchRecord{cmd: "claude -n x", cwd: "/b", session: "s1"}
	got, held, _ = mirrorLaunchRecord("%1", "%2", "/b", "s1", have, have, "")
	if got != moved || held != have {
		t.Errorf("failed write = (%+v, %+v), want observed %+v, held %+v", got, held, moved, have)
	}
	reads := strings.Count(readCalls(t, log), "show-option")
	got, held, _ = mirrorLaunchRecord("%1", "%2", "/b", "s1", got, held, "")
	calls = readCalls(t, log)
	if strings.Count(calls, "show-option") != reads {
		t.Errorf("the retry re-read the command:\n%s", calls)
	}
	if strings.Count(calls, "set-option -p -t %1 "+claudeCwdOption+" /b") != 2 {
		t.Errorf("the write was not retried:\n%s", calls)
	}
	if got != moved || held != have {
		t.Errorf("still failing: (%+v, %+v)", got, held)
	}
	// The retry with no claude to observe (claudePane ""), once tmux takes it.
	restartTmux{}.install(t)
	got, held, _ = mirrorLaunchRecord("%1", "", "", "", got, held, "")
	if got != moved || held != moved {
		t.Errorf("retry without claude = (%+v, %+v), want both %+v", got, held, moved)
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
	rec := launchRecord{cwd: "/a", session: "s1"}
	if _, _, miss := mirrorLaunchRecord("%1", "%2", "/a", "s1", rec, rec, ""); miss != "" {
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
				geometry: `%1 40 120 1 0 1\n`,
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
			m.followActive = true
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
	log := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `\t\t`}.install(t)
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
		geometry: `%1 40 120 1 0 1\n`,
		record:   `old-claude\t` + old + `\told-sess`,
	}.install(t)
	rec := launchRecord{cmd: "new-claude", session: "s2"}
	restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: launch, lastPane: "%5", resumeID: "s2", rec: rec, shape: headShape{rows: 5}})()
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
	log := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `\t\t`}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", resumeID: "s1", rec: launchRecord{cmd: "claude", session: "s1"}, shape: headShape{rows: 5}})()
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
	base := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `claude\t\tsess-1`}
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
			msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", resumeID: c.resumeID, shape: headShape{rows: 5}})()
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
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", resumeID: "sess-1", shape: headShape{rows: 5}})()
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
	msg = restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "tmux not answering" {
		t.Errorf("failed dead-pane read: note = %q", got.note)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "split-window") {
		t.Errorf("split without knowing about dead panes:\n%s", calls)
	}
}

func TestPickClaudePane(t *testing.T) {
	cases := []struct {
		name, listing, want string
		wantDead            bool
	}{
		{"none", "%1 @1 0 1\n%3 @1 0 0\n", "", false},
		{"dead, but not claude's (no option)", "%1 @1 0 1\n%3 @1 1 0\n", "", false},
		{"live claude pane running something else", "%1 @1 0 1\n%3 @1 0 1\n", "%3", false},
		{"dead claude pane", "%1 @1 0 1\n%3 @1 1 1\n", "%3", true},
		{"head's window first", "%1 @2 0 1\n%3 @1 1 1\n%4 @2 1 1\n", "%4", true},
		{"another window when the head's has none", "%1 @2 0 1\n%3 @1 1 1\n", "%3", true},
		{"the head itself never", "%1 @1 1 1\n", "", false},
	}
	for _, c := range cases {
		if got, dead := pickClaudePane(c.listing, "%1"); got != c.want || dead != c.wantDead {
			t.Errorf("%s: (%q, %v), want (%q, %v)", c.name, got, dead, c.want, c.wantDead)
		}
	}
}

// A head re-executed while claude's pane runs something else for the moment
// (a shell just after a respawn, $EDITOR): the live listing does not count it
// as claude, but it carries the claude command, so `c c` respawns it in place
// rather than splitting a second claude.
func TestRestartClaudeCmdRespawnsLiveClaudePaneAfterReexec(t *testing.T) {
	log := restartTmux{
		listing:   `%1 @1 claudemux-head /w\n%5 @1 vim /w\n`,
		deadPanes: `%5 @1 0 1\n`,
		paneCmd:   "claude -n x",
		record:    `claude -n x\t\tsess-1`,
	}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: t.TempDir(), launchDir: "/launch", resumeID: "sess-1", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "resuming claude…" || got.pane != "%5" {
		t.Fatalf("msg = %#v", msg)
	}
	calls := readCalls(t, log)
	if !strings.Contains(calls, "respawn-pane -k -t %5 exec claude -n x --resume sess-1\n") {
		t.Errorf("no in-place respawn of the live pane:\n%s", calls)
	}
	if strings.Contains(calls, "split-window") {
		t.Errorf("split a second claude beside a live one:\n%s", calls)
	}
}

// A starting head seeds its claude pane from the pane carrying claude's
// command, so the poll's lastPane rule covers a claude it never saw: a live
// one running something else is not gone, a dead one is.
func TestStartupLaunchState(t *testing.T) {
	restartTmux{
		listing:   headOnlyListing,
		deadPanes: `%5 @1 0 1\n`,
		record:    `claude -n x\t/w\tsess-1`,
	}.install(t)
	m := teardownTestModel()
	m.selfPane = "%1"
	m.followActive = true
	m.claudePane = ""
	m = startupLaunchState(m)
	if want := (launchRecord{cmd: "claude -n x", cwd: "/w", session: "sess-1"}); m.launchRec != want || m.launchRecPane != want {
		t.Errorf("record = %+v / %+v, want %+v", m.launchRec, m.launchRecPane, want)
	}
	if m.launchRecUnread || m.claudePane != "%5" {
		t.Errorf("unread=%v claudePane=%q, want false and %%5", m.launchRecUnread, m.claudePane)
	}
	editing := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n%5 @1 vim /w\n"}
	if claudeGoneFrom(editing, m.selfPane, m.claudePane, m.launchRec) {
		t.Error("a seeded live claude pane running vim reads as gone")
	}
	// Without the seed, the record alone would have called it gone.
	if !claudeGoneFrom(editing, m.selfPane, "", m.launchRec) {
		t.Error("the unseeded case no longer shows why seeding matters")
	}

	// The record read fails: nothing is seeded from it, and the poll is told
	// to retry. A pinned head is never given a claude pane.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\necho \"server exited unexpectedly\" >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	m = teardownTestModel()
	m.selfPane = "%1"
	m.claudePane = ""
	m = startupLaunchState(m)
	if m.launchRec != (launchRecord{}) || !m.launchRecUnread || m.claudePane != "" {
		t.Errorf("failed read: rec=%+v unread=%v pane=%q", m.launchRec, m.launchRecUnread, m.claudePane)
	}
	pinned := teardownTestModel()
	pinned.followActive = false
	pinned.claudePane = ""
	if got := seedLaunchState(pinned, launchRecord{}, nil, "%5", true); got.claudePane != "" {
		t.Errorf("pinned head seeded claudePane %q", got.claudePane)
	}
}

// Once claude runs in the new pane, a resize, select or option write that
// fails is cosmetic: the outcome is still a success naming the new pane, and
// the running claude is never killed.
func TestRestartClaudeCmdRecreateCosmeticFailures(t *testing.T) {
	base := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `claude\t\tsess-1`}
	for _, c := range []struct {
		name     string
		mod      func(*restartTmux)
		resumeID string
		want     string
	}{
		{"resize fails", func(f *restartTmux) { f.failResize = true }, "", "restarting claude…"},
		{"select fails", func(f *restartTmux) { f.failSelect = true }, "sess-1", "resuming claude…"},
		{"cmd option on the new pane fails", func(f *restartTmux) { f.failCmdOption = true }, "", "restarting claude… (pane not tagged)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := base
			c.mod(&f)
			log := f.install(t)
			msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", resumeID: c.resumeID, shape: headShape{rows: 5}})()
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
	restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `claude\t\tsess-1`, splitSilent: true}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restart failed (check for a stray pane)" || got.pane != "" {
		t.Errorf("msg = %#v", msg)
	}
}

// A head that never saw a claude pane, in a session whose head pane holds no
// record at all, says so rather than "no claude pane yet".
func TestRestartClaudeCmdNoLaunchRecord(t *testing.T) {
	log := restartTmux{listing: headOnlyListing, record: `\t\t`}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", shape: headShape{rows: 5}})()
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
			msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", resumeID: c.resumeID, rec: c.rec, shape: headShape{rows: 5}})()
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
	log := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `\t\t`}.install(t)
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

// After a restart started claude, a poll that started before it (and so read
// tmux before claude was there) still says gone; it is ignored by generation,
// not by a wall-clock window. A poll that started after it counts at once:
// the new claude died.
func TestClaudeGoneIgnoredFromPollBeforeRestart(t *testing.T) {
	m := teardownTestModel()
	m.claudeGone = true
	m.claudePane = "%5"
	gen := m.restartGen
	next, _ := m.Update(claudeRestartMsg{note: "restarting claude…", pane: "%42"})
	m = next.(model)
	if m.claudeGone || m.restartGen != gen+1 {
		t.Fatalf("after the restart: gone=%v gen=%d, want false and %d", m.claudeGone, m.restartGen, gen+1)
	}
	stale := dataMsg{time: time.Now(), claudePollOut: claudePollOut{claudeGone: true, claudeGoneOK: true, restartGen: gen}}
	next, _ = m.Update(stale)
	if next.(model).claudeGone {
		t.Error("a poll from before the restart flashed the chip")
	}
	fresh := dataMsg{time: time.Now(), claudePollOut: claudePollOut{claudeGone: true, claudeGoneOK: true, restartGen: m.restartGen}}
	next, _ = m.Update(fresh)
	if !next.(model).claudeGone {
		t.Error("a poll from after the restart was ignored")
	}
	// A restart that failed started nothing: no new generation, and the
	// poll in flight still counts.
	m = next.(model)
	next, _ = m.Update(claudeRestartMsg{note: "restart failed"})
	if next.(model).restartGen != m.restartGen {
		t.Error("a failed restart bumped the generation")
	}
}

// The poll echoes the generation it started with.
func TestPollClaudeEchoesRestartGen(t *testing.T) {
	out := pollClaude(headPoll{}, claudePollIn{selfPane: "%1", restartGen: 7}, nil)
	if out.restartGen != 7 {
		t.Errorf("restartGen = %d, want 7", out.restartGen)
	}
}

// A successful split or respawn marks a local tmux write, so the next poll
// does not answer from a shared snapshot taken before it.
func TestRestartNotesTmuxWrite(t *testing.T) {
	for _, c := range []struct {
		name string
		fake restartTmux
		req  restartRequest
	}{
		{"recreate", restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `claude\t\tsess-1`},
			restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", shape: headShape{rows: 5}}},
		{"respawn", restartTmux{listing: headOnlyListing, lastPane: "present", paneCmd: "claude"},
			restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", shape: headShape{rows: 5}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.fake.install(t)
			lastLocalTmuxWrite.Store(0)
			t.Cleanup(func() { lastLocalTmuxWrite.Store(0) })
			before := time.Now().UnixNano()
			if got, _ := restartClaudeCmd(c.req)().(claudeRestartMsg); got.pane == "" {
				t.Fatalf("restart failed: %#v", got)
			}
			if lastLocalTmuxWrite.Load() < before {
				t.Error("no tmux write noted")
			}
		})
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
	mirror := func(_, _, _, _ string, have, onPane launchRecord, miss string) (launchRecord, launchRecord, string) {
		mirrored++
		return have, onPane, miss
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

// noMirror fails the test if pollClaude mirrors.
func noMirror(t *testing.T) mirrorFunc {
	return func(_, _, _, _ string, have, onPane launchRecord, miss string) (launchRecord, launchRecord, string) {
		t.Helper()
		t.Error("mirrored")
		return have, onPane, miss
	}
}

// pollClaude hands claudeGone to followTarget: a head whose claude pane
// closed (lastPane no longer listed) must not adopt the newer sibling
// transcript in its project dir. A failed read says nothing about claude, so
// the MRU fallback still runs and adopts the sibling, as it always has.
func TestPollClaudePassesClaudeGoneToFollowTarget(t *testing.T) {
	restartTmux{}.install(t)
	projects := t.TempDir()
	dir := filepath.Join(projects, "-w")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "old.jsonl")
	sibling := filepath.Join(dir, "sibling.jsonl")
	for _, p := range []string{old, sibling} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	in := claudePollIn{follow: true, selfPane: "%1", paneDir: t.TempDir(), lastPane: "%2", jsonlPath: old, projectsDir: projects}

	out := pollClaude(headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n"}, in, noMirror(t))
	if !out.claudeGone || out.activeJSONL != "" {
		t.Errorf("claude gone: claudeGone=%v activeJSONL=%q, want true and none", out.claudeGone, out.activeJSONL)
	}

	out = pollClaude(headPoll{}, in, noMirror(t))
	if out.claudeGone || out.claudeGoneOK || out.activeJSONL != sibling {
		t.Errorf("failed read: claudeGone=%v ok=%v activeJSONL=%q, want false, false, %q", out.claudeGone, out.claudeGoneOK, out.activeJSONL, sibling)
	}
}

// A write tmux refused earlier is retried by the poll even with no claude to
// observe; with nothing pending there is no tmux call at all.
func TestPollClaudeRetriesPendingWrite(t *testing.T) {
	restartTmux{}.install(t)
	var calls []string
	mirror := func(_, claudePane, _, _ string, have, _ launchRecord, miss string) (launchRecord, launchRecord, string) {
		calls = append(calls, claudePane)
		return have, have, miss
	}
	headOnly := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n"}
	in := claudePollIn{follow: true, selfPane: "%1", paneDir: t.TempDir(),
		launchRec: launchRecord{cmd: "claude", session: "s2"}, launchRecPane: launchRecord{cmd: "claude", cwd: "/old", session: "s1"}}
	out := pollClaude(headOnly, in, mirror)
	if len(calls) != 1 || calls[0] != "" || out.launchRecPane != in.launchRec {
		t.Errorf("retry: calls=%q held=%+v", calls, out.launchRecPane)
	}
	calls = nil
	in.launchRecPane = in.launchRec
	pollClaude(headOnly, in, mirror)
	if len(calls) != 0 {
		t.Errorf("nothing pending, but mirrored: %q", calls)
	}
}

// A failed startup read is made good by the poll, only while the record is
// empty and no live claude is listed, and the record it finds feeds the gone
// check of that same poll.
func TestPollClaudeRereadsRecordAfterFailedStartupRead(t *testing.T) {
	restartTmux{}.install(t)
	reads := 0
	read := func(string) (launchRecord, error) {
		reads++
		return launchRecord{cmd: "claude", session: "s1"}, nil
	}
	headOnly := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n"}
	in := claudePollIn{follow: true, selfPane: "%1", paneDir: t.TempDir(), readRecord: read}
	out := pollClaude(headOnly, in, noMirror(t))
	if reads != 1 || !out.launchRecRead || out.launchRec.session != "s1" || out.launchRecPane != out.launchRec {
		t.Fatalf("re-read: reads=%d out=%+v", reads, out)
	}
	if !out.claudeGone {
		t.Error("the re-read record did not reach the gone check")
	}
	live := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n%2 @1 claude /w\n"}
	pollClaude(live, in, func(_, _, _, _ string, have, onPane launchRecord, miss string) (launchRecord, launchRecord, string) {
		return have, onPane, miss
	})
	in.launchRec = launchRecord{cmd: "claude"}
	in.launchRecPane = in.launchRec
	pollClaude(headOnly, in, noMirror(t))
	pollClaude(headPoll{}, claudePollIn{selfPane: "%1", readRecord: read}, noMirror(t))
	if reads != 1 {
		t.Errorf("re-read outside its state (%d reads)", reads)
	}
	// Failing again: still unread, nothing claimed.
	in = claudePollIn{follow: true, selfPane: "%1", paneDir: t.TempDir(), readRecord: func(string) (launchRecord, error) {
		return launchRecord{}, errors.New("no server")
	}}
	if out := pollClaude(headOnly, in, noMirror(t)); out.launchRecRead {
		t.Error("a failed re-read reported success")
	}

	m := teardownTestModel()
	m.launchRecUnread = true
	next, _ := m.Update(dataMsg{time: time.Now(), claudePollOut: claudePollOut{launchRecRead: true, launchRec: launchRecord{cmd: "claude", session: "s1"}}})
	if got := next.(model); got.launchRecUnread || got.launchRec.session != "s1" {
		t.Errorf("after a re-read: unread=%v rec=%+v", got.launchRecUnread, got.launchRec)
	}
}

// When tmux will not say what the head pane holds and the decision needs it,
// the restart says so rather than splitting on the model's half-record.
func TestRestartClaudeCmdRecordReadFails(t *testing.T) {
	base := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, failRecord: true}
	cases := []struct {
		name     string
		lastPane string
		rec      launchRecord
		want     string
	}{
		{"no lastPane, model knows no session", "", launchRecord{cmd: "claude"}, "tmux not answering"},
		{"model knows no command", "%5", launchRecord{session: "s1"}, "tmux not answering"},
		{"model has all it needs", "", launchRecord{cmd: "claude", session: "s1"}, "restarting claude…"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log := base.install(t)
			msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: c.lastPane, rec: c.rec, shape: headShape{rows: 5}})()
			if got, _ := msg.(claudeRestartMsg); got.note != c.want {
				t.Errorf("note = %q, want %q", got.note, c.want)
			}
			if split := strings.Contains(readCalls(t, log), "split-window"); split != (c.want == "restarting claude…") {
				t.Errorf("split = %v", split)
			}
		})
	}
}

func TestLaunchRecordCwdFor(t *testing.T) {
	r := launchRecord{cwd: "/a", session: "s1"}
	if r.cwdFor("s1") != "/a" || r.cwdFor("s2") != "" || r.cwdFor("") != "" {
		t.Errorf("cwdFor: s1=%q s2=%q none=%q", r.cwdFor("s1"), r.cwdFor("s2"), r.cwdFor(""))
	}
	if got := (launchRecord{cwd: "/a"}).cwdFor("s2"); got != "/a" {
		t.Errorf("a record naming no session: %q", got)
	}
}

// Resuming the followed session while the launch record still names the
// previous one: the recreate does not start in the previous session's cwd,
// where `claude --resume` would not find this one.
func TestFireClaudeRestartIgnoresOtherSessionsCwd(t *testing.T) {
	stale := t.TempDir()
	launch := t.TempDir()
	log := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `\t\t`}.install(t)
	t.Setenv("HOME", t.TempDir())
	m := teardownTestModel()
	m.workDir = launch
	m.sessionID = "s-new"
	m.jsonlPath = filepath.Join("/h/.claude/projects", "-elsewhere", "s-new.jsonl")
	m.sessionCwd = ""
	m.claudePane = "%5"
	m.launchRec = launchRecord{cmd: "claude", cwd: stale, session: "s-old"}
	m, _ = pressKey(m, "c")
	_, cmd := pressKey(m, "c")
	if cmd == nil {
		t.Fatal("c c did not fire")
	}
	cmd()
	calls := readCalls(t, log)
	if strings.Contains(calls, stale) || !strings.Contains(calls, "split-window -d -v -t %1 -c "+launch+" ") {
		t.Errorf("used another session's cwd, or not the launch dir:\n%s", calls)
	}
}

// The head's own additions to a start command (a recreate's cd, a resume's
// --resume) are not the command.
func TestClaudeCommandFromStartStripsHeadWrapper(t *testing.T) {
	cases := map[string]string{
		`"cd '/w' && exec claude -n x --resume s1"`:             "claude -n x",
		`"cd '/w/it'\\''s' && exec claude -n x"`:                "claude -n x",
		`"exec claude -n x --resume 0b1c-2d"`:                   "claude -n x",
		`"exec claudemux-head boot -- claude -n x --resume s1"`: "claude -n x",
		`"exec claude /color\\ purple"`:                         `claude /color\ purple`,
		`"cd /unquoted && exec claude"`:                         "cd /unquoted && exec claude",
		`"exec claude --resume"`:                                "claude --resume",
		`"exec claude --resume bad;id"`:                         "claude --resume bad;id",
	}
	for in, want := range cases {
		if got := claudeCommandFromStart(in); got != want {
			t.Errorf("claudeCommandFromStart(%s) = %q, want %q", in, got, want)
		}
	}
}

// The fallback chain on a pane a recreate made and that lost its option: the
// start command carries the recreate's cd and --resume, and the respawn runs
// the bare command with only the new --resume.
func TestRespawnFromRecreatedStartCommand(t *testing.T) {
	log := restartTmux{
		listing:  headOnlyListing,
		lastPane: "present",
		startCmd: `"cd '\''/w'\'' && exec claude -n x --resume s1"`,
	}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", resumeID: "s2", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "resuming claude…" || got.pane != "%5" {
		t.Fatalf("msg = %#v", msg)
	}
	if calls := readCalls(t, log); !strings.Contains(calls, "respawn-pane -k -t %5 exec claude -n x --resume s2\n") {
		t.Errorf("respawn line not the bare command:\n%s", calls)
	}
}

// The new pane's claude-command option is retried once before it is written
// off as cosmetic.
func TestRecreateRetriesCmdOption(t *testing.T) {
	log := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `claude\t\tsess-1`, failCmdOnce: true}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.pane != "%42" {
		t.Fatalf("msg = %#v", msg)
	}
	if n := strings.Count(readCalls(t, log), "set-option -p -t %42 "+claudeCmdOption+" claude\n"); n != 2 {
		t.Errorf("cmd option set %d times, want a failure and one retry", n)
	}
}

func TestNamesClaude(t *testing.T) {
	for cmd, want := range map[string]bool{
		"claude": true,
		"/opt/homebrew/bin/claude --permission-mode x": true,
		"env X=1 claude -n proj":                       true,
		"op run --env-file x -- /usr/local/bin/claude": true,
		"claudemux-head boot -- op run -- claude -n x": true,
		"claude-beta":                       true,
		"claudemux-head":                    false,
		"/usr/local/bin/claudemux new proj": false,
		"zsh -n claudemux":                  false,
		"/bin/zsh":                          false,
		"vim my-claude-notes.md":            false,
		"":                                  false,
	} {
		if got := namesClaude(cmd); got != want {
			t.Errorf("namesClaude(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// A head pinned with --session tracks no claude pane and never mirrors; it
// reports gone only from a launch record naming a session.
func TestPollClaudePinnedHead(t *testing.T) {
	restartTmux{}.install(t)
	live := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n%2 @1 claude /w\n"}
	in := claudePollIn{selfPane: "%1", paneDir: t.TempDir()}
	if out := pollClaude(live, in, noMirror(t)); out.claudePane != "" || out.claudeGone {
		t.Errorf("pinned, live claude: %+v", out)
	}
	headOnly := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n"}
	if out := pollClaude(headOnly, in, noMirror(t)); out.claudeGone {
		t.Error("pinned head with no record reported gone")
	}
	in.launchRec = launchRecord{cmd: "claude", session: "s1"}
	in.launchRecPane = launchRecord{cmd: "claude"} // a pending write is not retried for it either
	if out := pollClaude(headOnly, in, noMirror(t)); !out.claudeGone {
		t.Error("pinned head with a record naming a session did not report gone")
	}
}

func TestRecreateRespawnArgsNoDir(t *testing.T) {
	got, ok := recreateRespawnArgs("%9", "claude -n s", "abc", "")
	want, _ := respawnArgs("%9", "claude -n s", "abc")
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("no dir: %q, want respawnArgs' %q", got, want)
	}
}

// The poll's "this pane has no command" verdict survives the model, so the
// next poll does not ask again.
func TestCmdMissPaneThroughUpdate(t *testing.T) {
	m := teardownTestModel()
	next, _ := m.Update(dataMsg{time: time.Now(), claudePollOut: claudePollOut{cmdMissPane: "%2"}})
	if got := next.(model).cmdMissPane; got != "%2" {
		t.Errorf("cmdMissPane = %q, want %%2", got)
	}
}

// The live candidate rule counts a `node` pane as claude, and a node dev
// server in the shell pane is one. With no claude command of its own and tmux
// saying it is a live `node`, the head record's command must not be respawned
// over it: that would kill the dev server. Nor does it end the restart: with
// claude's own pane removed (shell-right: the shell took its column), `c` and
// `n` recreate claude beside it, whether the head's last claude pane is the
// removed one, the node pane itself (the poll bound to it before), or none.
func TestRestartClaudeCmdNeverRespawnsUsersNodePane(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, lastPane := range []string{"", "%3", "%5"} {
		for _, resumeID := range []string{"", "sess-1"} {
			wt := t.TempDir()
			log := restartTmux{
				listing:  `%1 @1 claudemux-head /w\n%3 @1 node /w\n`,
				geometry: `%1 5 120 1 0 0\n%3 34 120 0 0 1\n`,
				paneKind: "0 node",
				record:   `claude\t` + wt + `\tsess-1`,
			}.install(t)
			msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: t.TempDir(), launchDir: "/launch", lastPane: lastPane, resumeID: resumeID, rec: launchRecord{cmd: "claude"}, shape: headShape{rows: 5}})()
			if got, _ := msg.(claudeRestartMsg); got.pane != "%42" {
				t.Errorf("lastPane=%q resume=%q: msg = %#v, want a recreate on %%42", lastPane, resumeID, msg)
			}
			calls := readCalls(t, log)
			if strings.Contains(calls, "respawn-pane -k -t %3") {
				t.Errorf("lastPane=%q resume=%q: respawned a user's node pane:\n%s", lastPane, resumeID, calls)
			}
			if want := "split-window -d -h -b -l 70% -t %3 -c " + wt + " -P -F #{pane_id}\n"; !strings.Contains(calls, want) {
				t.Errorf("lastPane=%q resume=%q: missing %q in:\n%s", lastPane, resumeID, want, calls)
			}
		}
	}
}

// The dev server stopped: the shell pane the poll had bound to (lastPane) is
// still there, running zsh. It is not claude's, so `c` recreates claude
// rather than refusing until the head is re-executed.
func TestRestartClaudeCmdRecreatesWhenLastPaneIsShell(t *testing.T) {
	wt := t.TempDir()
	log := restartTmux{
		listing:  `%1 @1 claudemux-head /w\n%5 @1 zsh /w\n`,
		lastPane: "present",
		geometry: `%1 5 120 1 0 0\n%5 34 120 0 0 1\n`,
		paneKind: "0 zsh",
		record:   `claude\t` + wt + `\tsess-1`,
	}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: t.TempDir(), launchDir: "/launch", lastPane: "%5", resumeID: "sess-1", rec: launchRecord{cmd: "claude"}, shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "resuming claude…" || got.pane != "%42" {
		t.Fatalf("msg = %#v, want resuming on %%42", msg)
	}
	calls := readCalls(t, log)
	if strings.Contains(calls, "respawn-pane -k -t %5") {
		t.Errorf("respawned the shell pane:\n%s", calls)
	}
	if want := "split-window -d -h -b -l 70% -t %5 -c " + wt + " -P -F #{pane_id}\n"; !strings.Contains(calls, want) {
		t.Errorf("missing %q in:\n%s", want, calls)
	}
}

// A `node` pane claude's hook has mapped is claude's (a node-shimmed claude),
// option or not: respawned in place, never split beside.
func TestRestartClaudeCmdRespawnsMappedNodePane(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	transcript := filepath.Join(home, ".claude", "projects", "-w", "sess-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paneDir := t.TempDir()
	mapJSON := `{"session_id":"sess-1","transcript_path":"` + transcript + `","cwd":"/w"}`
	if err := os.WriteFile(filepath.Join(paneDir, "2.json"), []byte(mapJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	log := restartTmux{
		listing:  `%1 @1 claudemux-head /w\n%2 @1 node /w\n`,
		paneKind: "0 node",
	}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: paneDir, launchDir: "/launch", lastPane: "%2", resumeID: "sess-1", rec: launchRecord{cmd: "claude -n x"}, shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "resuming claude…" || got.pane != "%2" {
		t.Fatalf("msg = %#v", msg)
	}
	calls := readCalls(t, log)
	if !strings.Contains(calls, "respawn-pane -k -t %2 exec claude -n x --resume sess-1\n") {
		t.Errorf("no in-place respawn of %%2:\n%s", calls)
	}
	if strings.Contains(calls, "split-window") {
		t.Errorf("split beside claude's node pane:\n%s", calls)
	}
}

// A node pane that is not claude's, with a live claude elsewhere in the
// session: no split beside that claude, and the note says why nothing ran.
func TestRestartClaudeCmdNodePaneWithClaudeElsewhere(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	log := restartTmux{
		listing:  `%1 @1 claudemux-head /w\n%3 @1 node /w\n%7 @2 claude /w\n`,
		paneKind: "0 node",
		record:   `claude\t/w\tsess-1`,
	}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: t.TempDir(), launchDir: "/launch", lastPane: "%5", resumeID: "sess-1", rec: launchRecord{cmd: "claude"}, shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "pane %3 is not claude's — not restarted" || got.pane != "" {
		t.Errorf("msg = %#v", msg)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "respawn-pane") || strings.Contains(calls, "split-window") {
		t.Errorf("acted beside a live claude:\n%s", calls)
	}
}

// The poll does not let an unmapped `node` candidate replace a claude pane
// the head already has, so the gone check sees claude's pane go even with a
// dev server in the shell. A head with no claude pane yet still adopts it (a
// node-shimmed claude in the trust dialog), and a mapped one is adopted.
func TestPollClaudeUnmappedNodePane(t *testing.T) {
	restartTmux{}.install(t)
	t.Setenv("HOME", t.TempDir())
	devServer := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n%3 @1 node /w\n"}
	in := claudePollIn{follow: true, selfPane: "%1", paneDir: t.TempDir(), lastPane: "%5", launchRec: launchRecord{cmd: "claude", session: "s1"}, launchRecPane: launchRecord{cmd: "claude", session: "s1"}}
	out := pollClaude(devServer, in, noMirror(t))
	if out.claudePane != "" || out.unmapped || !out.claudeGone {
		t.Errorf("claude pane gone, dev server running: %+v", out)
	}
	m := teardownTestModel()
	m.claudePane = "%5"
	next, _ := m.Update(dataMsg{time: time.Now(), claudePollOut: out})
	if got := next.(model); got.claudePane != "%5" || !got.claudeGone {
		t.Errorf("model: claudePane=%q claudeGone=%v, want %%5 and gone", got.claudePane, got.claudeGone)
	}

	// Claude's pane still there (running vim): not gone, still not adopted.
	editing := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n%3 @1 node /w\n%5 @1 vim /w\n"}
	if out := pollClaude(editing, in, noMirror(t)); out.claudePane != "" || out.claudeGone {
		t.Errorf("claude pane in vim: %+v", out)
	}

	// No claude pane yet: adopted, as before.
	fresh := in
	fresh.lastPane = ""
	fresh.launchRec, fresh.launchRecPane = launchRecord{}, launchRecord{}
	fresh.findPane = func(string) (string, bool, bool) { return "", false, true }
	if out := pollClaude(devServer, fresh, noMirror(t)); out.claudePane != "%3" || !out.unmapped || out.claudeGone {
		t.Errorf("no claude pane yet: %+v", out)
	}

	// Mapped (a node-shimmed claude the hook recorded): adopted, not gone.
	paneDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(paneDir, "3.json"), []byte(`{"session_id":"s2","transcript_path":"/p/-w/s2.jsonl","cwd":"/w"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mapped := in
	mapped.paneDir = paneDir
	if out := pollClaude(devServer, mapped, noMirror(t)); out.claudePane != "%3" || out.claudeGone {
		t.Errorf("mapped node pane: %+v", out)
	}
}

// Which panes the head record's command may respawn: a dead pane, and one
// running `claude`, are claude's. A live shell is not: it is left alone and
// claude is started fresh beside it (the record has a command but no
// session). A pane tmux says nothing about is neither.
func TestRestartClaudeCmdRecordFallbackNeedsClaudesPane(t *testing.T) {
	cases := []struct {
		name, kind string
		want       string
		wantPane   string
	}{
		{"dead last pane", "1 bash", "restarting claude…", "%5"},
		{"last pane running claude", "0 claude", "restarting claude…", "%5"},
		{"last pane running a shell", "0 zsh", "restarting claude…", "%42"},
		{"tmux says nothing", "-", "tmux not answering", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log := restartTmux{listing: headOnlyListing, lastPane: "present", paneKind: c.kind, geometry: `%1 40 120 1 0 1\n`}.install(t)
			msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", lastPane: "%5", rec: launchRecord{cmd: "env X=1 claude"}, shape: headShape{rows: 5}})()
			if got, _ := msg.(claudeRestartMsg); got.note != c.want || got.pane != c.wantPane {
				t.Errorf("msg = %#v, want %q on %q", msg, c.want, c.wantPane)
			}
			calls := readCalls(t, log)
			respawned := strings.Contains(calls, "respawn-pane -k -t %5 ")
			if respawned != (c.wantPane == "%5") {
				t.Errorf("respawned %%5 = %v:\n%s", respawned, calls)
			}
			if split := strings.Contains(calls, "split-window"); split != (c.wantPane == "%42") {
				t.Errorf("split = %v:\n%s", split, calls)
			}
		})
	}

	// A live pane listed as `claude` is vouched for by the listing: no need
	// to ask tmux what it is.
	t.Setenv("HOME", t.TempDir())
	log := restartTmux{listing: `%1 @1 claudemux-head /w\n%2 @1 claude /w\n`, paneKind: "0 zsh"}.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: t.TempDir(), launchDir: "/launch", rec: launchRecord{cmd: "claude -r"}, shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restarting claude…" || got.pane != "%2" {
		t.Errorf("listed claude: msg = %#v", msg)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "#{pane_dead} #{pane_current_command}") {
		t.Errorf("asked tmux about a pane the listing vouched for:\n%s", calls)
	}
}

// A record with a command but no session, no last pane and no pane tagged as
// claude's (a pinned head; a claude that exited before the head mirrored its
// session): `n` starts claude fresh rather than saying "no claude pane yet"
// for ever, and `c` says what to do instead of resuming blind.
func TestRestartClaudeCmdFreshStartWithoutSession(t *testing.T) {
	base := restartTmux{listing: headOnlyListing, geometry: `%1 40 120 1 0 1\n`, record: `claude -n x\t\t`}
	log := base.install(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restarting claude…" || got.pane != "%42" {
		t.Fatalf("n: msg = %#v, want restarting on %%42", msg)
	}
	if calls := readCalls(t, log); !strings.Contains(calls, "respawn-pane -k -t %42 -c /launch cd '/launch' && exec claude -n x\n") {
		t.Errorf("n: no fresh claude:\n%s", calls)
	}

	log = base.install(t)
	msg = restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", resumeID: "sess-1", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "no session recorded — n to start fresh" {
		t.Errorf("c: note = %q", got.note)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "split-window") || strings.Contains(calls, "respawn-pane") {
		t.Errorf("c: acted without a recorded session:\n%s", calls)
	}

	// The passive chip still needs the session: a record with only a
	// command is a launch whose claude may not have started.
	if claudeGoneFrom(headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n"}, "%1", "", launchRecord{cmd: "claude"}) {
		t.Error("a command-only record called claude gone")
	}

	// A pane tagged as claude's (a launch whose claude has not started yet)
	// is respawned in place, never split beside.
	tagged := base
	tagged.deadPanes = `%2 @1 0 1\n`
	tagged.paneCmd = "claude -n x"
	log = tagged.install(t)
	msg = restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: "/panes", launchDir: "/launch", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.pane != "%2" {
		t.Errorf("tagged: msg = %#v, want a respawn of %%2", msg)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "split-window") {
		t.Errorf("tagged: split beside claude's pane:\n%s", calls)
	}
}

// A startup claude-pane search tmux did not answer is retried by the poll
// while the head has no claude pane and none is listed live; what it finds
// feeds that poll's gone check and becomes the model's claude pane.
func TestPollClaudeRetriesFailedClaudePaneSearch(t *testing.T) {
	restartTmux{}.install(t)
	finds := 0
	find := func(string) (string, bool, bool) {
		finds++
		return "%5", true, true
	}
	headOnly := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n"}
	in := claudePollIn{follow: true, selfPane: "%1", paneDir: t.TempDir(), findPane: find}
	out := pollClaude(headOnly, in, noMirror(t))
	if finds != 1 || !out.foundPaneRead || out.foundPane != "%5" {
		t.Fatalf("search: finds=%d out=%+v", finds, out)
	}
	if !out.claudeGone {
		t.Error("the found (dead, unlisted) pane did not reach the gone check")
	}

	// Moot with a known or live claude pane; skipped on a failed read and on
	// a pinned head.
	in.lastPane = "%5"
	if out := pollClaude(headOnly, in, noMirror(t)); !out.foundPaneRead || out.foundPane != "" {
		t.Errorf("known pane: out=%+v", out)
	}
	in.lastPane = ""
	live := headPoll{ok: true, listing: "%1 @1 claudemux-head /w\n%2 @1 claude /w\n"}
	if out := pollClaude(live, in, func(_, _, _, _ string, have, onPane launchRecord, miss string) (launchRecord, launchRecord, string) {
		return have, onPane, miss
	}); !out.foundPaneRead {
		t.Error("live claude: search not marked moot")
	}
	if out := pollClaude(headPoll{}, in, noMirror(t)); out.foundPaneRead {
		t.Error("failed read: search claimed")
	}
	pinned := in
	pinned.follow = false
	if out := pollClaude(headOnly, pinned, noMirror(t)); out.foundPaneRead {
		t.Error("pinned head searched")
	}
	if finds != 1 {
		t.Errorf("searched outside its state (%d)", finds)
	}
	// tmux still not answering: still unfound.
	in.findPane = func(string) (string, bool, bool) { return "", false, false }
	if out := pollClaude(headOnly, in, noMirror(t)); out.foundPaneRead {
		t.Error("a failed search reported success")
	}

	m := teardownTestModel()
	m.followActive = true
	m.claudePane = ""
	m = seedLaunchState(m, launchRecord{}, nil, "", false)
	if !m.claudePaneUnfound {
		t.Fatal("a failed startup search was not marked for retry")
	}
	if m.claudePollIn().findPane == nil {
		t.Error("the poll was not handed the search")
	}
	next, _ := m.Update(dataMsg{time: time.Now(), claudePollOut: claudePollOut{foundPaneRead: true, foundPane: "%5"}})
	if got := next.(model); got.claudePaneUnfound || got.claudePane != "%5" {
		t.Errorf("after the search: unfound=%v claudePane=%q", got.claudePaneUnfound, got.claudePane)
	}
	if got := seedLaunchState(teardownTestModel(), launchRecord{}, nil, "", false); got.claudePaneUnfound {
		t.Error("a pinned head was marked to search")
	}
}

// The poll's re-read of the record logs through its own dedup slot: a tmux
// that keeps failing is one line, not one a poll.
func TestPollReadLaunchRecordDedupsLog(t *testing.T) {
	t.Cleanup(func() { launchRecordLogReset(launchLogRecordRead) })
	launchRecordLogReset(launchLogRecordRead)
	restartTmux{listing: headOnlyListing, failRecord: true}.install(t)
	if _, err := pollReadLaunchRecord("%1"); err == nil {
		t.Fatal("failed read returned no error")
	}
	launchRecordLog.Lock()
	line := launchRecordLog.last[launchLogRecordRead]
	launchRecordLog.Unlock()
	if line == "" {
		t.Fatal("failure not logged through its slot")
	}
	if launchRecordLogf(launchLogRecordRead, "%s", line) {
		t.Error("the same failure would be logged again")
	}
	restartTmux{listing: headOnlyListing, record: `claude\t\t`}.install(t)
	if rec, err := pollReadLaunchRecord("%1"); err != nil || rec.cmd != "claude" {
		t.Fatalf("read = %+v, %v", rec, err)
	}
	launchRecordLog.Lock()
	_, kept := launchRecordLog.last[launchLogRecordRead]
	launchRecordLog.Unlock()
	if kept {
		t.Error("a good read did not reset the slot")
	}
}

// model.claudePollIn copies every field pollClaude reads from the model.
func TestModelClaudePollIn(t *testing.T) {
	t.Setenv("HOME", "/home/x")
	m := teardownTestModel()
	m.followActive = true
	m.selfPane = "%1"
	m.paneDir = "/panes"
	m.claudePane = "%5"
	m.jsonlPath = "/p/s.jsonl"
	m.waitingSince = time.Unix(100, 0)
	m.superseded = map[string]string{"a": "b"}
	m.launchRec = launchRecord{cmd: "claude", cwd: "/w", session: "s1"}
	m.launchRecPane = launchRecord{cmd: "claude"}
	m.cmdMissPane = "%7"
	m.restartGen = 3
	m.launchRecUnread = true
	m.claudePaneUnfound = true
	in := m.claudePollIn()
	got := in
	got.readRecord, got.findPane = nil, nil
	want := claudePollIn{
		follow:        true,
		selfPane:      "%1",
		paneDir:       "/panes",
		lastPane:      "%5",
		jsonlPath:     "/p/s.jsonl",
		projectsDir:   claudeProjectsPath(),
		waitingSince:  time.Unix(100, 0),
		superseded:    map[string]string{"a": "b"},
		launchRec:     m.launchRec,
		launchRecPane: m.launchRecPane,
		cmdMissPane:   "%7",
		restartGen:    3,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("claudePollIn = %+v\nwant %+v", got, want)
	}
	if reflect.ValueOf(in.readRecord).Pointer() != reflect.ValueOf(pollReadLaunchRecord).Pointer() {
		t.Error("readRecord is not pollReadLaunchRecord")
	}
	if reflect.ValueOf(in.findPane).Pointer() != reflect.ValueOf(findClaudePane).Pointer() {
		t.Error("findPane is not findClaudePane")
	}
	in.superseded["a"] = "changed"
	if m.superseded["a"] != "b" {
		t.Error("superseded is shared with the model")
	}
	m.launchRecUnread, m.claudePaneUnfound = false, false
	if in := m.claudePollIn(); in.readRecord != nil || in.findPane != nil {
		t.Error("retries handed to the poll with nothing to retry")
	}
	// Every field is covered above: a new one must be added here too.
	if n := reflect.TypeOf(claudePollIn{}).NumField(); n != 14 {
		t.Errorf("claudePollIn has %d fields; check model.claudePollIn copies the new one and update this test", n)
	}
}

// stripCdPrefix strips only a well-formed shQuote'd `cd '<dir>' && `; a
// malformed prefix leaves the line as it was.
func TestStripCdPrefixMalformed(t *testing.T) {
	for in, want := range map[string]string{
		`cd '/a' && exec claude`:      `exec claude`,
		`cd '/a'\''b' && exec claude`: `exec claude`,
		`cd '' && exec claude`:        `exec claude`,
		`cd '/a && exec claude`:       `cd '/a && exec claude`, // unterminated quote
		`cd '/a'\''b && exec claude`:  `cd '/a'\''b && exec claude`,
		`cd '/a' exec claude`:         `cd '/a' exec claude`, // closing quote, no " && "
		`cd '/a'`:                     `cd '/a'`,
		`cd '/a'\''`:                  `cd '/a'\''`,
		`cd /a && exec claude`:        `cd /a && exec claude`, // not shQuote's
		`exec claude`:                 `exec claude`,
	} {
		if got := stripCdPrefix(in); got != want {
			t.Errorf("stripCdPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}
