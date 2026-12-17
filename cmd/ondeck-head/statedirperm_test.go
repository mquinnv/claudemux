package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// modesUnder maps every directory and regular file under root (root
// included) to its permission bits.
func modesUnder(t *testing.T, root string) map[string]os.FileMode {
	t.Helper()
	out := map[string]os.FileMode{}
	filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && (info.IsDir() || info.Mode().IsRegular()) {
			out[p] = info.Mode().Perm()
		}
		return nil
	})
	return out
}

// Everything ondeck keeps in ~/.claude/claudemux is the user's alone: files
// 0600, directories 0700.
func TestStateWritersArePrivate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := filepath.Join(home, ".claude", "claudemux")

	runMapHook(t, home, `{"session_id":"s1","transcript_path":"/t","cwd":"/c"}`, "TMUX_PANE=%3")
	runAskHook(t, home, `{"hook_event_name":"PreToolUse","tool_name":"AskUserQuestion","session_id":"s1"}`)
	runHookWithEnv(t, "worktree", `{"session_id":"s1","cwd":"/repo"}`, []string{"HOME=" + home, "CLAUDEMUX_WORKTREE_PENDING=1"})
	sessions := filepath.Join(state, "sessions")
	if err := writeSessionRecordAt(sessions, sessionRecordFile(sessions, "x"), sessionRecord{SessionName: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := archiveSessionRecords(sessions, 1, []string{sessionRecordFile(sessions, "x")}); err != nil {
		t.Fatal(err)
	}
	if err := writeSleepRecord(filepath.Join(state, "sleeping"), sleepRecord{sessionRecord: sessionRecord{SessionName: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := writeConductHandoff(filepath.Join(state, "conductor-handoff.json"), conductor{}, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	usage := filepath.Join(state, "usage.json")
	markUsageFailure(usage, time.Now())
	if err := writeJSONAtomic(filepath.Join(state, "rate-limits.json"), map[string]int{}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(warnLogDirEnv, "")
	t.Setenv("CLAUDEMUX_WARN_LOG_DIR", "")
	warnLogf("test warning")

	for p, mode := range modesUnder(t, state) {
		want := os.FileMode(0o600)
		if st, _ := os.Stat(p); st.IsDir() {
			want = 0o700
		}
		if mode != want {
			t.Errorf("%s: mode %v, want %v", strings.TrimPrefix(p, home), mode, want)
		}
	}
}

// Directories and files left 0755/0644 by an older version are tightened by
// the next `hook ensure`. A symlink is not followed.
func TestHookEnsureTightensTheStateDir(t *testing.T) {
	writeSettings(t, "")
	home := os.Getenv("HOME")
	state := filepath.Join(home, ".claude", "claudemux")
	mkdirs(t, filepath.Join(state, "panes"), filepath.Join(state, "sessions", "restored-1"))
	for _, d := range []string{state, filepath.Join(state, "panes"), filepath.Join(state, "sessions"), filepath.Join(state, "sessions", "restored-1")} {
		os.Chmod(d, 0o755)
	}
	os.WriteFile(filepath.Join(state, "panes", "1.json"), []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(state, "sessions", "restored-1", "x.json"), []byte("{}"), 0o644)
	outside := filepath.Join(t.TempDir(), "outside")
	os.WriteFile(outside, nil, 0o644)
	os.Symlink(outside, filepath.Join(state, "link"))

	var out bytes.Buffer
	if rc := runHookEnsure(nil, &out, &out); rc != 0 {
		t.Fatalf("hook ensure: %d: %s", rc, out.String())
	}
	for p, mode := range modesUnder(t, state) {
		want := os.FileMode(0o600)
		if st, _ := os.Stat(p); st.IsDir() {
			want = 0o700
		}
		if mode != want {
			t.Errorf("%s: mode %v, want %v", strings.TrimPrefix(p, home), mode, want)
		}
	}
	if st, _ := os.Stat(outside); st.Mode().Perm() != 0o644 {
		t.Errorf("followed a symlink out of the state dir: %v", st.Mode().Perm())
	}
}

// The opt-in teardown log holds session details; it is created 0600.
func TestTeardownLogIsPrivate(t *testing.T) {
	for _, existing := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "teardown.log")
		if existing {
			os.WriteFile(path, nil, 0o644)
		}
		f, err := openTeardownLog(path)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Errorf("existing=%v: teardown log mode %v, want 0600", existing, st.Mode().Perm())
		}
	}
}
