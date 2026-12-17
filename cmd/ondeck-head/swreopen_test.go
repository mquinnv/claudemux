package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const reopenTestID = "11111111-2222-3333-4444-555555555555"

func reopenAllExist(string) bool { return true }

func TestReopenArgsFreeName(t *testing.T) {
	rec := sessionRecord{SessionName: "api", SessionID: reopenTestID, LaunchDir: "/p"}
	got, err := reopenArgs(rec, ClaudeConfig{}, nil, reopenAllExist)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-d", "-W", "-N", "api", "-r", reopenTestID, "--", "/p"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestReopenArgsNameTaken(t *testing.T) {
	rec := sessionRecord{SessionName: "api", SessionID: reopenTestID, LaunchDir: "/p"}
	got, err := reopenArgs(rec, ClaudeConfig{}, map[string]bool{"api": true}, reopenAllExist)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-d", "-W", "-n", "-r", reopenTestID, "--", "/p"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func reopenTestConfig(dir string) ClaudeConfig {
	return ClaudeConfig{DefaultAccount: "a", Accounts: map[string]ClaudeAccount{"a": {ConfigDir: dir}}}
}

func TestEnsureResumableCopiesWhenWorktreeGone(t *testing.T) {
	cfgDir := t.TempDir()
	cfg := reopenTestConfig(cfgDir)
	wt := "/p/.claude/worktrees/w"
	src := filepath.Join(cfgDir, "projects", claudeProjectDirName(wt), reopenTestID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("transcript"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := sessionRecord{SessionID: reopenTestID, LaunchDir: "/p", ClaudeCwd: wt, Account: "a"}
	if err := ensureResumable(rec, cfg, func(string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(cfgDir, "projects", claudeProjectDirName("/p"), reopenTestID+".jsonl")
	b, err := os.ReadFile(dst)
	if err != nil || string(b) != "transcript" {
		t.Fatalf("dst = %q, %v", b, err)
	}
}

func TestEnsureResumableMissingTranscript(t *testing.T) {
	cfg := reopenTestConfig(t.TempDir())
	rec := sessionRecord{SessionID: reopenTestID, LaunchDir: "/p", ClaudeCwd: "/p/.claude/worktrees/w", Account: "a"}
	err := ensureResumable(rec, cfg, func(string) bool { return false })
	if err == nil || !strings.Contains(err.Error(), "transcript not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestEnsureResumableNoopWhenCwdLives(t *testing.T) {
	rec := sessionRecord{SessionID: reopenTestID, LaunchDir: "/p", ClaudeCwd: "/p/w"}
	if err := ensureResumable(rec, reopenTestConfig(t.TempDir()), reopenAllExist); err != nil {
		t.Fatal(err)
	}
}

func stubReopenLaunch(t *testing.T, name string, err error) {
	t.Helper()
	old := swReopenLaunch
	swReopenLaunch = func(context.Context, []string) (string, error) { return name, err }
	t.Cleanup(func() { swReopenLaunch = old })
}

func reopenTestRecord(t *testing.T) loadedRecord {
	t.Helper()
	dir := t.TempDir()
	rec := sessionRecord{SessionName: "api", SessionID: reopenTestID, LaunchDir: dir, ClosedAt: 1}
	if err := writeSessionRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	return loadedRecord{Rec: rec, Path: sessionRecordFile(dir, "api")}
}

func TestSwReopenCmdRemovesRecordOnSuccess(t *testing.T) {
	stubReopenLaunch(t, "api", nil)
	l := reopenTestRecord(t)
	msg := swReopenCmd(l, ClaudeConfig{}, nil)().(swReopenMsg)
	if msg.err != nil || msg.name != "api" {
		t.Fatalf("msg = %+v", msg)
	}
	if _, err := os.Stat(l.Path); !os.IsNotExist(err) {
		t.Fatalf("record should be gone: %v", err)
	}
}

func TestSwReopenCmdKeepsRecordOnFailure(t *testing.T) {
	stubReopenLaunch(t, "", errors.New("boom"))
	l := reopenTestRecord(t)
	msg := swReopenCmd(l, ClaudeConfig{}, nil)().(swReopenMsg)
	if msg.err == nil {
		t.Fatal("want error")
	}
	if _, err := os.Stat(l.Path); err != nil {
		t.Fatalf("record should stay: %v", err)
	}
}

// A launch dir that is gone fails the reopen before any transcript is copied.
func TestSwReopenCmdNoCopyWhenLaunchDirGone(t *testing.T) {
	stubReopenLaunch(t, "api", nil)
	cfgDir := t.TempDir()
	cfg := reopenTestConfig(cfgDir)
	gone := filepath.Join(t.TempDir(), "nope")
	wt := filepath.Join(gone, ".claude", "worktrees", "w")
	src := filepath.Join(cfgDir, "projects", claudeProjectDirName(wt), reopenTestID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("transcript"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := sessionRecord{SessionName: "api", SessionID: reopenTestID, LaunchDir: gone, ClaudeCwd: wt, Account: "a"}
	msg := swReopenCmd(loadedRecord{Rec: rec, Path: filepath.Join(t.TempDir(), "x.json")}, cfg, nil)().(swReopenMsg)
	if msg.err == nil {
		t.Fatal("want an error for a missing launch dir")
	}
	dst := filepath.Join(cfgDir, "projects", claudeProjectDirName(gone), reopenTestID+".jsonl")
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("transcript was copied despite the failed reopen: %v", err)
	}
}

// A copied transcript holds the conversation: private like the state dir,
// 0600 in a 0700 directory, whatever the umask.
func TestEnsureResumableCopyIsPrivate(t *testing.T) {
	cfgDir := t.TempDir()
	cfg := reopenTestConfig(cfgDir)
	wt := "/p/.claude/worktrees/w"
	src := filepath.Join(cfgDir, "projects", claudeProjectDirName(wt), reopenTestID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(src), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("transcript"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := sessionRecord{SessionID: reopenTestID, LaunchDir: "/p", ClaudeCwd: wt, Account: "a"}
	if err := ensureResumable(rec, cfg, func(string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(cfgDir, "projects", claudeProjectDirName("/p"), reopenTestID+".jsonl")
	for path, want := range map[string]os.FileMode{dst: 0o600, filepath.Dir(dst): 0o700} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode().Perm(); got != want {
			t.Errorf("%s mode = %v, want %v", path, got, want)
		}
	}
}
