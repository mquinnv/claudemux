package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// heldFixture is a shared project dir with this head's transcript (mine,
// older) and a sibling session's (newer), plus the pane-map and record dirs.
type heldFixture struct {
	projects, dir, mine, sibling string
	panes, records               string
}

func newHeldFixture(t *testing.T) heldFixture {
	t.Helper()
	base := t.TempDir()
	f := heldFixture{
		projects: filepath.Join(base, "projects"),
		panes:    filepath.Join(base, "panes"),
		records:  filepath.Join(base, "sessions"),
	}
	f.dir = filepath.Join(f.projects, "-p")
	mkdirs(t, f.dir, f.panes, f.records)
	f.mine = filepath.Join(f.dir, "78e1ad16.jsonl")
	f.sibling = filepath.Join(f.dir, "70ced154.jsonl")
	for _, p := range []string{f.mine, f.sibling} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Second)
	if err := os.Chtimes(f.mine, past, past); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f heldFixture) mapPane(t *testing.T, pane, session string) {
	t.Helper()
	data, _ := json.Marshal(paneMap{SessionID: session, TranscriptPath: filepath.Join(f.dir, session+".jsonl"), Cwd: "/p"})
	if err := os.WriteFile(filepath.Join(f.panes, strings.TrimPrefix(pane, "%")+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f heldFixture) record(t *testing.T, name, session string) {
	t.Helper()
	if err := writeSessionRecord(f.records, sessionRecord{SessionName: name, SessionID: session, LaunchDir: "/p"}); err != nil {
		t.Fatal(err)
	}
}

// The 2026-12-17 incident, as the poll saw it: claude in %1 is on its way
// out, so its pane is still listed but no longer runs claude, and
// claudeGoneFrom (rightly) does not call it gone. followTarget then took the
// MRU fallback, meant for a tmux that did not answer or a claude still
// starting, and adopted the newest transcript in the shared project dir: the
// sibling session's, which its own pane (%5, another tmux session) holds.
func TestPollDoesNotAdoptASiblingsTranscriptWhileClaudeLeaves(t *testing.T) {
	f := newHeldFixture(t)
	f.mapPane(t, "%1", "78e1ad16")
	f.mapPane(t, "%5", "70ced154")
	f.record(t, "acme-portal-2", "70ced154")
	withHeldDirs(t, f)
	hp := headPoll{ok: true, sessionName: "acme-portal",
		listing: "%0 @1 ondeck-head /p\n%1 @1 zsh /p\n"}
	in := claudePollIn{follow: true, selfPane: "%0", paneDir: f.panes, lastPane: "%1",
		jsonlPath: f.mine, projectsDir: f.projects}
	out := pollClaude(hp, in, noMirror(t))
	if out.claudeGone {
		t.Fatal("fixture: claude's pane is still listed, so it is not gone yet")
	}
	if out.activeJSONL != "" {
		t.Errorf("adopted %s, want to stay on %s", out.activeJSONL, f.mine)
	}
}

// The fallback still adopts a transcript nobody else has claimed: a /clear
// in this session's own pane on a hook-less setup, say.
func TestFallbackStillAdoptsAnUnclaimedTranscript(t *testing.T) {
	f := newHeldFixture(t)
	f.mapPane(t, "%1", "70ced154") // this session's own claude pane
	withHeldDirs(t, f)
	held := heldByOthersFn(f.panes, f.records, map[string]bool{"%0": true, "%1": true}, "me")
	if next, via := followTargetWith("", false, false, f.mine, time.Time{}, nil, f.projects, fallbackGuard{held: held}); next != f.sibling || via != "mru-fallback" {
		t.Errorf("followTargetWith = (%q, %q), want (%q, mru-fallback)", next, via, f.sibling)
	}
}

// Held means: named by a pane map of any pane but this session's own, or by
// any session record but this session's own.
func TestHeldByOthers(t *testing.T) {
	f := newHeldFixture(t)
	f.mapPane(t, "%1", "own-pane")
	f.mapPane(t, "%2", "other-pane")
	f.mapPane(t, "%3", "old-pane")
	f.record(t, "me", "own-record")
	f.record(t, "them", "other-record")
	got := heldByOthersFn(f.panes, f.records, map[string]bool{"%0": true, "%1": true}, "me")()
	for id, want := range map[string]bool{
		"own-pane": false, "other-pane": true, "old-pane": true,
		"own-record": false, "other-record": true,
	} {
		if got[id] != want {
			t.Errorf("held[%s] = %v, want %v", id, got[id], want)
		}
	}
}

// While an exit is in flight nothing is adopted: the head's own claude is
// leaving, and whatever else is newest in the dir is not this session's.
func TestNoFallbackWhileExiting(t *testing.T) {
	f := newHeldFixture(t)
	if next, via := followTargetWith("", false, false, f.mine, time.Time{}, nil, f.projects, fallbackGuard{exiting: true}); next != "" {
		t.Errorf("exiting: adopted %q via %s", next, via)
	}
	// The mapped route is the session's own pane speaking, and still counts.
	if next, via := followTargetWith(f.sibling, true, false, f.mine, time.Time{}, nil, f.projects, fallbackGuard{exiting: true}); next != f.sibling || via != "mapped" {
		t.Errorf("exiting, mapped: (%q, %q)", next, via)
	}
}

// liveHolder: which other live session's claude is on a conversation. A pane
// map counts for a live pane running claude; a record counts for a live
// session with a live claude. A session with no claude holds nothing, even if
// its record still names a conversation (the orphaned head of the incident).
func TestHolderIn(t *testing.T) {
	f := newHeldFixture(t)
	f.mapPane(t, "%2", "by-map")
	f.mapPane(t, "%7", "dead-pane")
	f.mapPane(t, "%8", "shell-pane")
	f.record(t, "rec-live", "by-record")
	f.record(t, "rec-orphan", "orphan")
	f.record(t, "rec-gone", "gone-session")
	f.mapPane(t, "%1", "mine")
	listing := strings.Join([]string{
		"%0\tme\t0\tondeck-head",
		"%1\tme\t0\tclaude",
		"%2\tother\t0\tclaude",
		"%7\tother\t1\tclaude",
		"%8\tother\t0\tzsh",
		"%3\trec-live\t0\tondeck-head",
		"%4\trec-live\t0\tnode",
		"%5\trec-orphan\t0\tondeck-head",
	}, "\n") + "\n"
	for id, want := range map[string]string{
		"by-map": "other", "dead-pane": "", "shell-pane": "",
		"by-record": "rec-live", "orphan": "", "gone-session": "",
		"mine": "", "nobody": "",
	} {
		if got := holderIn(listing, f.panes, f.records, id, "%0"); got != want {
			t.Errorf("holder of %s = %q, want %q", id, got, want)
		}
	}
	// Without a self pane (the launcher asking), this session counts too.
	if got := holderIn(listing, f.panes, f.records, "mine", ""); got != "me" {
		t.Errorf("holder of mine for the launcher = %q, want me", got)
	}
}

// `c` does not resume a conversation another live session holds.
func TestRestartRefusesAHeldConversation(t *testing.T) {
	prev := liveHolderFn
	liveHolderFn = func(id, self string) (string, error) {
		if id == "70ced154" && self == "%0" {
			return "acme-portal-2", nil
		}
		return "", nil
	}
	t.Cleanup(func() { liveHolderFn = prev })
	msg := restartClaudeCmd(restartRequest{selfPane: "%0", resumeID: "70ced154"})().(claudeRestartMsg)
	if !strings.Contains(msg.note, "acme-portal-2") {
		t.Errorf("note = %q, want it to name the session holding the conversation", msg.note)
	}
}

// withHeldDirs points the record dir at the fixture for one test.
func withHeldDirs(t *testing.T, f heldFixture) {
	t.Helper()
	prev := heartbeatDirFn
	heartbeatDirFn = func() string { return f.records }
	t.Cleanup(func() { heartbeatDirFn = prev })
}

// liveHolder against a tmux that answers, one that has no server, and one
// that fails; and `session held` on top of it.
func TestLiveHolder(t *testing.T) {
	prev := liveHolderFn
	liveHolderFn = liveHolder
	t.Cleanup(func() { liveHolderFn = prev })
	f := newHeldFixture(t)
	withHeldDirs(t, f)
	home := t.TempDir()
	t.Setenv("HOME", home)
	panes := filepath.Join(home, ".claude", "claudemux", "panes")
	mkdirs(t, panes)
	data, _ := json.Marshal(paneMap{SessionID: "conv", TranscriptPath: f.sibling})
	if err := os.WriteFile(filepath.Join(panes, "2.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	fake := func(body string) {
		if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fake("printf '%%2\\tother\\t0\\tclaude\\n'\n")
	if h, err := liveHolder("conv", ""); h != "other" || err != nil {
		t.Errorf("liveHolder = %q, %v; want other", h, err)
	}
	var out, errb strings.Builder
	if rc := runSessionHeld([]string{"conv"}, &out, &errb); rc != 0 || out.String() != "other\n" {
		t.Errorf("session held = %d %q %q, want 0 other", rc, out.String(), errb.String())
	}
	if rc := runSessionHeld([]string{"else"}, &out, &errb); rc != 1 {
		t.Errorf("session held of an unheld conversation = %d, want 1", rc)
	}
	fake("echo 'no server running on /tmp/tmux-1/default' >&2; exit 1\n")
	if h, err := liveHolder("conv", ""); h != "" || err != nil {
		t.Errorf("no server: liveHolder = %q, %v; want nothing held", h, err)
	}
	fake("echo 'lost server' >&2; exit 1\n")
	if _, err := liveHolder("conv", ""); err == nil {
		t.Error("a failed tmux read was taken as an answer")
	}
	if rc := runSessionHeld([]string{"conv"}, &out, &errb); rc != 3 {
		t.Errorf("session held with tmux failing = %d, want 3", rc)
	}
	if rc := runSessionHeld(nil, &out, &errb); rc != 2 {
		t.Errorf("session held with no id = %d, want 2", rc)
	}
}

// The launcher asks `session held` before a -r launch (reboot restore, wake,
// reopen all come this way) and refuses a conversation another live session
// holds, or one it could not check; an older head that does not know the
// question (usage, exit 2) and a "not held" let the launch go on.
func TestLauncherRefusesToResumeAHeldConversation(t *testing.T) {
	for _, c := range []struct {
		name    string
		rc      int
		refused string
	}{
		{"held", 0, "is open in session other"},
		{"tmux did not answer", 3, "couldn't check"},
		{"not held", 1, ""},
		{"older head", 2, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "head.log")
			head := "#!/bin/sh\necho \"$*\" >> '" + log + "'\n" +
				"case \"$1 $2\" in\n  'session held') echo other; exit " + strconv.Itoa(c.rc) + " ;;\n  'account resolve') exit 1 ;;\nesac\nexit 0\n"
			h := newHermeticLauncher(t, head)
			out, err := h.run("-d", "-r", "70ced154", t.TempDir())
			if err == nil {
				t.Fatalf("launch went through with stub tmux: %s", out)
			}
			calls, _ := os.ReadFile(log)
			if !strings.Contains(string(calls), "session held 70ced154") {
				t.Fatalf("the launcher never asked; head calls:\n%s", calls)
			}
			pastCheck := strings.Contains(string(calls), "account resolve")
			if c.refused != "" {
				if !strings.Contains(string(out), c.refused) || pastCheck {
					t.Errorf("output %q, past the check=%v; want refused with %q", out, pastCheck, c.refused)
				}
			} else if !pastCheck {
				t.Errorf("not refused, but the launch stopped at the check: %s", out)
			}
			if strings.Contains(h.ran(t), "new-session") {
				t.Errorf("a session was created: %s", h.ran(t))
			}
		})
	}
}

// B1: after a reboot, pane ids start again from %0, so a new session's claude
// pane can sit on a map file another conversation's pane left before the
// tmux server started. That file is not this pane's: a restore of the
// conversation it names must not be refused as "held".
func TestHolderInIgnoresPaneMapsFromBeforeTheServer(t *testing.T) {
	f := newHeldFixture(t)
	f.mapPane(t, "%2", "before-reboot")
	f.mapPane(t, "%3", "after-start")
	start := time.Now().Add(-time.Minute)
	old := start.Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(f.panes, "2.json"), old, old); err != nil {
		t.Fatal(err)
	}
	st := strconv.FormatInt(start.Unix(), 10)
	listing := "%2\tother\t0\tclaude\t" + st + "\n%3\tthird\t0\tclaude\t" + st + "\n"
	if got := holderIn(listing, f.panes, f.records, "before-reboot", ""); got != "" {
		t.Errorf("a map file from before the server names %q as the holder", got)
	}
	if got := holderIn(listing, f.panes, f.records, "after-start", ""); got != "third" {
		t.Errorf("holder of a current map = %q, want third", got)
	}
}

// B3: a session's record keeps the id it was written with until the next
// write, so after /clear it can still name the old conversation while the
// session's live claude pane maps the new one. The current pane map wins.
func TestHolderInPrefersACurrentPaneMapToTheRecord(t *testing.T) {
	f := newHeldFixture(t)
	f.record(t, "cleared", "old-conv")
	f.mapPane(t, "%4", "new-conv")
	listing := "%3\tcleared\t0\tondeck-head\n%4\tcleared\t0\tclaude\n"
	if got := holderIn(listing, f.panes, f.records, "old-conv", ""); got != "" {
		t.Errorf("holder of the cleared conversation = %q, want none", got)
	}
	if got := holderIn(listing, f.panes, f.records, "new-conv", ""); got != "cleared" {
		t.Errorf("holder of the new conversation = %q, want cleared", got)
	}
	// With no map for the claude pane, the record still counts.
	if err := os.Remove(filepath.Join(f.panes, "4.json")); err != nil {
		t.Fatal(err)
	}
	if got := holderIn(listing, f.panes, f.records, "old-conv", ""); got != "cleared" {
		t.Errorf("record without a map: holder = %q, want cleared", got)
	}
}

// B1 and B2 on a real tmux server: `session held` runs from the launcher,
// which may be a plain terminal (TMUX unset) under a C locale. There tmux
// printed the format's tabs as "_" and nothing was ever held. And a map file
// from before the server started (a reboot) names nothing.
func TestLiveHolderOnARealServer(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	prev := liveHolderFn
	liveHolderFn = liveHolder
	t.Cleanup(func() { liveHolderFn = prev })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMUX", "")
	os.Unsetenv("TMUX")
	t.Setenv("LANG", "C")
	t.Setenv("LC_ALL", "")
	os.Unsetenv("LC_ALL")
	f := newHeldFixture(t)
	withHeldDirs(t, f)
	panes := filepath.Join(home, ".claude", "claudemux", "panes")
	mkdirs(t, panes)

	// A private server, reached through a tmux on PATH that pins its socket.
	sockDir, err := os.MkdirTemp("/tmp", "ondeck-b2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexec '"+tmuxBin+"' -S '"+sock+"' -f /dev/null \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A process whose name is claude. macOS kills a copied system binary, and
	// a symlink or a script keeps the target's or the shell's name, so build
	// one.
	src := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(10 * time.Minute) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, "claude"), src).CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() { exec.Command(tmuxBin, "-S", sock, "kill-server").Run() })
	tm := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("tmux", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	tm("new-session", "-d", "-s", "other session", filepath.Join(bin, "claude"))
	pane := tm("display-message", "-p", "-t", "other session:", "#{pane_id}")
	if !rigWaitFor(func() bool {
		return tm("display-message", "-p", "-t", pane, "#{pane_current_command}") == "claude"
	}) {
		t.Fatal("the pane never ran claude")
	}
	m, _ := json.Marshal(paneMap{SessionID: "conv", TranscriptPath: f.sibling})
	mapFile := filepath.Join(panes, strings.TrimPrefix(pane, "%")+".json")
	if err := os.WriteFile(mapFile, m, 0o600); err != nil {
		t.Fatal(err)
	}
	if h, err := liveHolder("conv", ""); h != "other session" || err != nil {
		t.Errorf("liveHolder = %q, %v; want other session", h, err)
	}
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(mapFile, old, old); err != nil {
		t.Fatal(err)
	}
	if h, err := liveHolder("conv", ""); h != "" || err != nil {
		t.Errorf("map from before the server: liveHolder = %q, %v; want nothing held", h, err)
	}
}

// The fallback's held set, like holderIn, skips pane maps from before the
// tmux server started: after a reboot such a file names a conversation no
// live pane runs, and with hooks off it kept a restored session from ever
// adopting its own transcript.
func TestHeldByOthersIgnoresPaneMapsFromBeforeTheServer(t *testing.T) {
	f := newHeldFixture(t)
	f.mapPane(t, "%9", "before-reboot")
	f.mapPane(t, "%8", "current")
	start := time.Now().Add(-time.Minute)
	old := start.Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(f.panes, "9.json"), old, old); err != nil {
		t.Fatal(err)
	}
	serverStartMu.Lock()
	prev := serverStart
	serverStart = start
	serverStartMu.Unlock()
	t.Cleanup(func() { serverStartMu.Lock(); serverStart = prev; serverStartMu.Unlock() })
	held := heldByOthersFn(f.panes, f.records, map[string]bool{}, "me")()
	if held["before-reboot"] {
		t.Error("a map file from before the server counts as held")
	}
	if !held["current"] {
		t.Error("a current map does not count as held")
	}
}
