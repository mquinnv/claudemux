package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// runTabColor runs bin/claudemux-tab-color the way the client-session-changed
// hook does, returning its exit code, stdout and stderr.
func runTabColor(t *testing.T, tty, dir string) (int, string, string) {
	t.Helper()
	helper, err := filepath.Abs(filepath.Join("..", "..", "bin", "claudemux-tab-color"))
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	cmd := exec.Command(helper, tty, dir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run: %v", err)
	}
	return code, stdout.String(), stderr.String()
}

func projectDirWithColor(t *testing.T, color string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".project.yml"), []byte("color: "+color+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A project color paints the red/green/blue brightness escapes to the tty.
func TestTabColorPaintsProjectColor(t *testing.T) {
	tty := filepath.Join(t.TempDir(), "tty")
	if err := os.WriteFile(tty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTabColor(t, tty, projectDirWithColor(t, "purple"))
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want 0 and silence", code, out, errOut)
	}
	got, _ := os.ReadFile(tty)
	want := "\033]6;1;bg;red;brightness;179\a\033]6;1;bg;green;brightness;77\a\033]6;1;bg;blue;brightness;255\a"
	if string(got) != want {
		t.Errorf("tty got %q, want %q", got, want)
	}
}

// No project color resets the tab to the terminal default.
func TestTabColorResetsWithoutColor(t *testing.T) {
	tty := filepath.Join(t.TempDir(), "tty")
	if err := os.WriteFile(tty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runTabColor(t, tty, t.TempDir())
	if code != 0 || errOut != "" {
		t.Fatalf("exit=%d stderr=%q, want 0 and silence", code, errOut)
	}
	got, _ := os.ReadFile(tty)
	if string(got) != "\033]6;1;bg;*;default\a" {
		t.Errorf("tty got %q, want default reset", got)
	}
}

// The 2026-12-11 bug: the tty passed the -w check but the write failed, and
// strict mode surfaced "returned 1" over the user's pane. A writable
// directory reproduces a failing redirect; the helper must stay silent and
// exit 0, for both the paint and the reset paths.
func TestTabColorFailedWriteIsSilent(t *testing.T) {
	for name, dir := range map[string]string{
		"paint": projectDirWithColor(t, "purple"),
		"reset": t.TempDir(),
	} {
		code, out, errOut := runTabColor(t, t.TempDir(), dir)
		if code != 0 || out != "" || errOut != "" {
			t.Errorf("%s: exit=%d stdout=%q stderr=%q, want 0 and silence", name, code, out, errOut)
		}
	}
}

// A vanished tty (the hook fired for /dev/ttys038 after it closed) is a no-op.
func TestTabColorMissingTTYIsSilent(t *testing.T) {
	code, out, errOut := runTabColor(t, filepath.Join(t.TempDir(), "gone"), projectDirWithColor(t, "purple"))
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("exit=%d stdout=%q stderr=%q, want 0 and silence", code, out, errOut)
	}
}
