package main

import (
	"context"
	"os"
	"os/exec"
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
	listing     string // list-panes -s (listPanes); "" fails the read
	lastPane    string // %5: "absent", "present" or "error"
	geometry    string // list-panes -t %1 (recreatePanesFormat)
	record      string // the head pane's launch record (launchRecordFormat)
	paneCmd     string // show-option @claudemux_claude_cmd on a claude pane
	startCmd    string // #{pane_start_command} of a claude pane
	failRespawn bool
	failKill    bool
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
	respawn, kill := "exit 0", "exit 0"
	if f.failRespawn {
		respawn = `echo 'create pane failed' >&2; exit 1`
	}
	if f.failKill {
		kill = `exit 1`
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + log + `'
case "$*" in
  "list-panes -s "*) ` + listing + ` ;;
  "list-panes -t %5 "*) ` + lastPane + ` ;;
  "list-panes -t %1 "*) ` + lit(f.geometry) + ` ;;
  "show-option "*) ` + lit(f.paneCmd+`\n`) + ` ;;
  *"#{pane_start_command}") ` + lit(f.startCmd+`\n`) + ` ;;
  *"#{@claudemux_claude_cmd}"*) ` + lit(f.record+`\n`) + ` ;;
  "split-window "*) echo %42 ;;
  "respawn-pane "*) ` + respawn + ` ;;
  "kill-pane "*) ` + kill + ` ;;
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
	msg := restartClaudeCmd("%1", "/panes", "/launch", "%5", "sess-1", launchRecord{}, headShape{rows: 5})()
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
	msg := restartClaudeCmd("%1", "/panes", "/launch", "%5", "", launchRecord{}, headShape{rows: 5})()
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
	restartClaudeCmd("%1", "/panes", launch, "%5", "", launchRecord{}, headShape{rows: 5})()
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
	msg := restartClaudeCmd("%1", "/panes", "/launch", "%5", "", launchRecord{}, headShape{rows: 5})()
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
	msg := restartClaudeCmd("%1", "/panes", "/launch", "%5", "", launchRecord{}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restart failed (stray pane %42)" {
		t.Errorf("note = %q", got.note)
	}
}

func TestRestartClaudeCmdNoRecordNoCommand(t *testing.T) {
	restartTmux{listing: headOnlyListing, record: `\t\t`}.install(t)
	msg := restartClaudeCmd("%1", "/panes", "/launch", "%5", "", launchRecord{}, headShape{rows: 5})()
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
			msg := restartClaudeCmd("%1", "/panes", "/launch", c.lastPane, "", launchRecord{}, headShape{rows: 5})()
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
	msg := restartClaudeCmd("%1", "/panes", "/launch", "%5", "sess-1", launchRecord{}, headShape{rows: 5})()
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
	msg := restartClaudeCmd("%1", "/panes", "/launch", "%5", "", launchRecord{cmd: "env X=1 claude"}, headShape{rows: 5})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restarting claude…" {
		t.Fatalf("note = %q", got.note)
	}
	if calls := readCalls(t, log); !strings.Contains(calls, "respawn-pane -k -t %5 exec env X=1 claude\n") {
		t.Errorf("record's command not used:\n%s", calls)
	}

	restartTmux{listing: headOnlyListing, lastPane: "present"}.install(t)
	msg = restartClaudeCmd("%1", "/panes", "/launch", "%5", "", launchRecord{}, headShape{rows: 5})()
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
