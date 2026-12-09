package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// tmux's #{pane_start_command} is the pane's argv re-quoted by tmux's own
// stringifier, so the launcher's `exec <cmd>` comes back double-quoted with
// backslashes and quotes escaped. The fallback has to undo exactly that.
func TestClaudeCommandFromStart(t *testing.T) {
	tests := []struct {
		name, start, want string
	}{
		{
			name:  "launcher command, double-quoted by tmux",
			start: `"exec env CLAUDEMUX_WORKTREE_PENDING=1 /opt/homebrew/bin/claude --permission-mode auto /color\\ purple"`,
			want:  `env CLAUDEMUX_WORKTREE_PENDING=1 /opt/homebrew/bin/claude --permission-mode auto /color\ purple`,
		},
		{
			name:  "boot holder still in place: the command after -- is what runs",
			start: `"exec /Users/x/go/bin/claudemux-head boot --project foo --label 'Unlocking 1Password environment' --expected 25s -- /opt/homebrew/bin/claude --permission-mode auto -n foo"`,
			want:  `/opt/homebrew/bin/claude --permission-mode auto -n foo`,
		},
		{
			name:  "escaped double quote inside",
			start: `"exec claude -n \"my project\""`,
			want:  `claude -n "my project"`,
		},
		{
			name:  "bare, unquoted",
			start: `exec claude`,
			want:  `claude`,
		},
		{
			name:  "no exec prefix",
			start: `claude --permission-mode auto`,
			want:  `claude --permission-mode auto`,
		},
		{
			name:  "single-quoted",
			start: `'exec claude -n x'`,
			want:  `claude -n x`,
		},
		{name: "empty", start: "", want: ""},
		{name: "whitespace only", start: "  \n", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := claudeCommandFromStart(tt.start); got != tt.want {
				t.Errorf("claudeCommandFromStart(%q) = %q, want %q", tt.start, got, tt.want)
			}
		})
	}
}

func TestRespawnArgs(t *testing.T) {
	got, ok := respawnArgs("%3", "env A=1 claude --permission-mode auto", "")
	if !ok {
		t.Fatal("respawnArgs refused a valid fresh restart")
	}
	want := []string{"respawn-pane", "-k", "-t", "%3", "exec env A=1 claude --permission-mode auto"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("respawnArgs() = %v, want %v", got, want)
	}

	got, ok = respawnArgs("%3", "claude --permission-mode auto", "0f6c1b1e-4c3a-4c9b-9e1a-1234567890ab")
	if !ok {
		t.Fatal("respawnArgs refused a valid resume")
	}
	want = []string{"respawn-pane", "-k", "-t", "%3",
		"exec claude --permission-mode auto --resume 0f6c1b1e-4c3a-4c9b-9e1a-1234567890ab"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("respawnArgs() = %v, want %v", got, want)
	}
}

// The command is spliced into a shell line, so a session id that is not a
// plain token must be refused rather than quoted around — ids are UUIDs and
// anything else is not an id.
func TestRespawnArgsRefuses(t *testing.T) {
	for _, tt := range []struct{ pane, cmd, id string }{
		{"", "claude", ""},
		{"%3", "", ""},
		{"%3", "claude", "abc; rm -rf /"},
		{"%3", "claude", "a b"},
	} {
		if _, ok := respawnArgs(tt.pane, tt.cmd, tt.id); ok {
			t.Errorf("respawnArgs(%q, %q, %q) accepted; want refusal", tt.pane, tt.cmd, tt.id)
		}
	}
}

func TestClaudeRestartChip(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name      string
		armed     bool
		busy      bool
		canResume bool
		note      string
		noteAt    time.Time
		want      string
	}{
		{name: "idle", want: ""},
		{name: "armed with a session to resume", armed: true, canResume: true, want: "↻ restart claude? c resume · n new"},
		{name: "armed, nothing to resume", armed: true, want: "↻ restart claude? n new"},
		{name: "fresh note", note: "restarting claude…", noteAt: now.Add(-time.Second), want: "↻ restarting claude…"},
		{name: "expired note", note: "restarting claude…", noteAt: now.Add(-2 * teardownNoteTTL), want: ""},
		{name: "armed outranks a note", armed: true, note: "no claude pane", noteAt: now, want: "↻ restart claude? n new"},
		{name: "busy: the in-flight note outlives its TTL", busy: true, note: "restarting…", noteAt: now.Add(-2 * teardownNoteTTL), want: "↻ restarting…"},
		{name: "armed outranks busy", armed: true, busy: true, note: "restarting…", noteAt: now, want: "↻ restart claude? n new"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := claudeRestartChip(tt.armed, tt.busy, tt.canResume, tt.note, tt.noteAt, now); got != tt.want {
				t.Errorf("claudeRestartChip() = %q, want %q", got, tt.want)
			}
		})
	}
}

func pressKey(m model, key string) (model, tea.Cmd) {
	var msg tea.KeyMsg
	switch key {
	case "esc":
		msg = tea.KeyMsg{Type: tea.KeyEsc}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
	next, cmd := m.Update(msg)
	return next.(model), cmd
}

// `c` arms; `esc` disarms without firing.
func TestClaudeRestartKeyArmsAndEscCancels(t *testing.T) {
	m := teardownTestModel()
	m.sessionID = "abc"

	m, cmd := pressKey(m, "c")
	if !m.claudeRestartArmed {
		t.Fatal("first c must arm")
	}
	if cmd != nil {
		t.Error("arming must not run anything")
	}
	if got := m.statusChip(time.Now()); got != "↻ restart claude? c resume · n new" {
		t.Errorf("chip while armed = %q", got)
	}

	m, cmd = pressKey(m, "esc")
	if m.claudeRestartArmed {
		t.Error("esc must disarm")
	}
	if cmd != nil {
		t.Error("esc from an armed restart must not quit")
	}
}

// The second press fires: `c` resumes the followed session, `n` starts a new
// one. Both disarm and return a command.
func TestClaudeRestartKeyFires(t *testing.T) {
	for _, tt := range []struct {
		key      string
		wantFire bool
	}{
		{"c", true},
		{"n", true},
	} {
		m := teardownTestModel()
		m.sessionID = "abc"
		m, _ = pressKey(m, "c")
		m, cmd := pressKey(m, tt.key)
		if m.claudeRestartArmed {
			t.Errorf("%s while armed must disarm", tt.key)
		}
		if (cmd != nil) != tt.wantFire {
			t.Errorf("%s while armed: cmd != nil is %v, want %v", tt.key, cmd != nil, tt.wantFire)
		}
	}
}

// With no session to resume (waiting mode), `c` while armed is a no-op: the
// chip does not offer it, so the key must not silently start a fresh session
// instead.
func TestClaudeRestartResumeNeedsSession(t *testing.T) {
	m := teardownTestModel()
	m.sessionID = ""
	m, _ = pressKey(m, "c")
	if !m.claudeRestartArmed {
		t.Fatal("c must still arm with nothing to resume")
	}
	m, cmd := pressKey(m, "c")
	if !m.claudeRestartArmed || cmd != nil {
		t.Error("second c with no session must neither fire nor disarm")
	}
	m, cmd = pressKey(m, "n")
	if m.claudeRestartArmed || cmd == nil {
		t.Error("n must fire a fresh restart")
	}
}

// The restart and teardown ladders never cross: `c` does nothing while a
// teardown is in flight, and `x`/`X` do nothing while a restart is armed.
func TestClaudeRestartAndTeardownAreDisjoint(t *testing.T) {
	m := teardownTestModel()
	m.teardown = teardownDirect
	m, _ = pressKey(m, "c")
	if m.claudeRestartArmed {
		t.Error("c must not arm while a teardown is armed")
	}

	m = teardownTestModel()
	m, _ = pressKey(m, "c")
	m, cmd := pressKey(m, "x")
	if m.teardown != teardownIdle || cmd != nil {
		t.Error("x must do nothing while a restart is armed")
	}
	m, cmd = pressKey(m, "X")
	if m.teardown != teardownIdle || cmd != nil {
		t.Error("X must do nothing while a restart is armed")
	}
	if !m.claudeRestartArmed {
		t.Error("stray keys must not disarm the restart")
	}
}

// Outside tmux there is no pane to respawn, so `c` never arms.
func TestClaudeRestartKeyOutsideTmux(t *testing.T) {
	m := teardownTestModel()
	m.selfPane = ""
	m, _ = pressKey(m, "c")
	if m.claudeRestartArmed {
		t.Error("c must not arm outside tmux")
	}
}

// The outcome message lands on the chip as a timed note.
func TestClaudeRestartMsgSetsNote(t *testing.T) {
	m := teardownTestModel()
	next, _ := m.Update(claudeRestartMsg{note: "no claude pane"})
	m = next.(model)
	if got := m.statusChip(time.Now()); got != "↻ no claude pane" {
		t.Errorf("chip after failure = %q", got)
	}
}

// A poll that saw the claude pane records it, and a poll that did not (a
// dead pane is filtered out of the listing) leaves the last sighting alone —
// that is precisely the pane a restart of a crashed claude has to respawn.
func TestClaudePaneIsSticky(t *testing.T) {
	m := teardownTestModel()
	next, _ := m.Update(dataMsg{time: time.Now(), claudePollOut: claudePollOut{claudePane: "%7"}})
	m = next.(model)
	if m.claudePane != "%7" {
		t.Fatalf("claudePane = %q, want %%7", m.claudePane)
	}
	next, _ = m.Update(dataMsg{time: time.Now()})
	m = next.(model)
	if m.claudePane != "%7" {
		t.Errorf("claudePane = %q after a poll without a pane, want %%7 kept", m.claudePane)
	}
}

// Outside tmux the command reports the failure rather than shelling out.
func TestRestartClaudeCmdNoPane(t *testing.T) {
	msg := restartClaudeCmd(restartRequest{paneDir: "/nonexistent", launchDir: "/launch", shape: headShape{}})()
	got, ok := msg.(claudeRestartMsg)
	if !ok {
		t.Fatalf("got %T, want claudeRestartMsg", msg)
	}
	if got.note != "no claude pane" {
		t.Errorf("note = %q, want %q", got.note, "no claude pane")
	}
}

// The pane a restart started claude in reaches the model, so a claude that
// dies at once (kept dead by remain-on-exit, never listed by the poll) is
// respawned in place by the next `c` rather than split again. A failure
// carries no pane and leaves the last sighting alone.
func TestClaudeRestartMsgUpdatesClaudePane(t *testing.T) {
	m := teardownTestModel()
	m.followActive = true
	m.claudePane = "%5"
	m.claudeRestartBusy = true
	next, _ := m.Update(claudeRestartMsg{note: "restart failed"})
	m = next.(model)
	if m.claudePane != "%5" || m.claudeRestartBusy {
		t.Errorf("failure: claudePane=%q busy=%v, want %%5 kept and idle", m.claudePane, m.claudeRestartBusy)
	}
	next, _ = m.Update(claudeRestartMsg{note: "resuming claude…", pane: "%42"})
	if got := next.(model).claudePane; got != "%42" {
		t.Errorf("success: claudePane = %q, want %%42", got)
	}

	// A pinned head tracks no claude pane, so its probes stay off; the
	// restart still clears claudeGone and bumps restartGen, and its next `c`
	// finds the restarted pane by its option (findClaudePane).
	pinned := teardownTestModel()
	pinned.followActive = false
	pinned.claudePane = ""
	pinned.claudeGone = true
	pinned.claudeRestartBusy = true
	next, _ = pinned.Update(claudeRestartMsg{note: "restarting claude…", pane: "%42"})
	got := next.(model)
	if got.claudePane != "" || got.claudeGone || got.restartGen != 1 || got.claudeRestartBusy {
		t.Errorf("pinned: claudePane=%q gone=%v gen=%d busy=%v, want \"\", false, 1, false",
			got.claudePane, got.claudeGone, got.restartGen, got.claudeRestartBusy)
	}
}

// While a fired restart is in flight `c` does not arm: a second restart then
// would still see the removed pane and split another claude.
func TestClaudeRestartKeyIgnoredWhileBusy(t *testing.T) {
	m := teardownTestModel()
	m.sessionID = "abc"
	m, _ = pressKey(m, "c")
	m, cmd := pressKey(m, "n")
	if cmd == nil || !m.claudeRestartBusy {
		t.Fatalf("n did not fire (cmd nil=%v, busy=%v)", cmd == nil, m.claudeRestartBusy)
	}
	m, _ = pressKey(m, "c")
	if m.claudeRestartArmed {
		t.Error("c armed while a restart was in flight")
	}
	next, _ := m.Update(claudeRestartMsg{note: "restarting claude…", pane: "%2"})
	m = next.(model)
	m, _ = pressKey(m, "c")
	if !m.claudeRestartArmed {
		t.Error("c did not arm once the restart reported back")
	}
}

// liveClaudeTmux is a session with a live claude in %2 beside the head.
func liveClaudeTmux(t *testing.T) string {
	t.Helper()
	return restartTmux{
		listing: `%1 @1 claudemux-head /w\n%2 @1 claude /w\n`,
		paneCmd: "claude -n x",
	}.install(t)
}

// A live claude the hook has mapped is respawned in place: never a split, and
// the outcome names its pane.
func TestRestartClaudeCmdRespawnsLiveMappedPane(t *testing.T) {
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
	log := liveClaudeTmux(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: paneDir, launchDir: "/launch", lastPane: "%2", resumeID: "sess-1", shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "resuming claude…" || got.pane != "%2" {
		t.Fatalf("msg = %#v", msg)
	}
	calls := readCalls(t, log)
	if !strings.Contains(calls, "respawn-pane -k -t %2 exec claude -n x --resume sess-1\n") {
		t.Errorf("no in-place respawn of %%2:\n%s", calls)
	}
	if strings.Contains(calls, "split-window") {
		t.Errorf("split beside a live claude:\n%s", calls)
	}
}

// A live claude the hook has not mapped yet (and the head never saw: no
// lastPane) is still the session's claude: bindCandidates reports it, so it
// is respawned in place — never a split, and never "no claude pane yet".
func TestRestartClaudeCmdRespawnsLiveUnmappedPane(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	log := liveClaudeTmux(t)
	msg := restartClaudeCmd(restartRequest{selfPane: "%1", paneDir: t.TempDir(), launchDir: "/launch", rec: launchRecord{cmd: "claude", session: "s1"}, shape: headShape{rows: 5}})()
	if got, _ := msg.(claudeRestartMsg); got.note != "restarting claude…" || got.pane != "%2" {
		t.Fatalf("msg = %#v", msg)
	}
	calls := readCalls(t, log)
	if !strings.Contains(calls, "respawn-pane -k -t %2 exec claude -n x\n") {
		t.Errorf("no in-place respawn of %%2:\n%s", calls)
	}
	if strings.Contains(calls, "split-window") {
		t.Errorf("split beside a live claude:\n%s", calls)
	}
}
