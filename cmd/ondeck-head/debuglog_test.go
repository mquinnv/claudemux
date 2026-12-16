package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// warnLogf is the always-on log: it must write with CLAUDEMUX_TEARDOWN_LOG
// unset, land in the override dir, and append rather than overwrite.
func TestWarnLogfAppendsToOverrideDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	t.Setenv(warnLogDirEnv, dir)

	warnLogf("first %s", "warning")
	warnLogf("second %d", 2)

	data, err := os.ReadFile(filepath.Join(dir, warnLogName))
	if err != nil {
		t.Fatalf("warning log not written: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("log has %d lines, want 2:\n%s", len(lines), data)
	}
	if !strings.HasSuffix(lines[0], " first warning") || !strings.HasSuffix(lines[1], " second 2") {
		t.Errorf("log lines = %q, want the two messages in order", lines)
	}
	if !strings.Contains(lines[0], "pid=") {
		t.Errorf("line %q lacks the pid", lines[0])
	}
}

// Over the cap, the log is rotated to .1 and a fresh file started, so it
// cannot grow without bound.
func TestWarnLogfRotatesOverCap(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(warnLogDirEnv, dir)
	path := filepath.Join(dir, warnLogName)
	big := make([]byte, warnLogMaxBytes+1)
	if err := os.WriteFile(path, big, 0o644); err != nil {
		t.Fatal(err)
	}

	warnLogf("after rotation")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 200 || !strings.Contains(string(data), "after rotation") {
		t.Errorf("fresh log = %q, want only the new line", data)
	}
	info, err := os.Stat(path + ".1")
	if err != nil || info.Size() != int64(len(big)) {
		t.Errorf("rotated log: info=%v err=%v, want the old %d bytes", info, err, len(big))
	}
}

// A rotation whose rename fails (here .1 is a non-empty directory) truncates
// the log instead, so it stays near the cap, and the fresh log's first line
// says the rotation failed.
func TestWarnLogfTruncatesWhenRotationFails(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(warnLogDirEnv, dir)
	path := filepath.Join(dir, warnLogName)
	if err := os.WriteFile(path, make([]byte, warnLogMaxBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path+".1", "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}

	warnLogf("after a failed rotation")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(data) > 2000 || len(lines) != 2 {
		t.Fatalf("log = %d bytes, %d lines, want truncated to the rotation note and the new line", len(data), len(lines))
	}
	if !strings.Contains(lines[0], "rotation failed (rename: ") || !strings.HasSuffix(lines[0], "); log truncated") {
		t.Errorf("first line = %q, want the rotation failure", lines[0])
	}
	if !strings.HasSuffix(lines[1], "after a failed rotation") {
		t.Errorf("second line = %q, want the warning", lines[1])
	}
}

// A message with embedded newlines stays one line in the warning log.
func TestWarnLogfFlattensNewlines(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(warnLogDirEnv, dir)
	warnLogf("first\nsecond\nthird")
	data, err := os.ReadFile(filepath.Join(dir, warnLogName))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 1 || !strings.HasSuffix(lines[0], " first | second | third") {
		t.Errorf("log = %q, want one line with the newlines flattened", data)
	}
}

// A log that cannot be created is skipped silently, never a panic.
func TestWarnLogfUnwritableDirIsSilent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(warnLogDirEnv, filepath.Join(file, "sub"))
	warnLogf("goes nowhere")
}

// Carriage returns are line breaks too: a lone \r and \r\n both fold.
func TestWarnLogfFlattensCarriageReturns(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(warnLogDirEnv, dir)
	warnLogf("first\r\nsecond\rthird")
	data, err := os.ReadFile(filepath.Join(dir, warnLogName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "\r") || !strings.HasSuffix(string(data), " first | second | third\n") {
		t.Errorf("log = %q, want one line with the carriage returns flattened", data)
	}
}

// With no home dir (so no state dir) and no override, warnings go to
// os.TempDir(), and the first one this process writes there is preceded by
// one line saying why.
func TestWarnLogfFallsBackToTempDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("HOME", "")
	t.Setenv(warnLogDirEnv, "")
	t.Setenv("CLAUDEMUX_WARN_LOG_DIR", "")
	if _, err := os.UserHomeDir(); err == nil {
		t.Skip("os.UserHomeDir resolves without HOME on this platform")
	}
	warnLogMu.Lock()
	prev := warnLogFallbackNoted
	warnLogFallbackNoted = false
	warnLogMu.Unlock()
	t.Cleanup(func() {
		warnLogMu.Lock()
		warnLogFallbackNoted = prev
		warnLogMu.Unlock()
	})
	warnLogf("one")
	warnLogf("two")
	data, err := os.ReadFile(filepath.Join(tmp, warnLogFallbackName()))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "state dir unresolved") ||
		!strings.HasSuffix(lines[1], " one") || !strings.HasSuffix(lines[2], " two") {
		t.Errorf("log = %q, want the reason once, then both warnings", data)
	}
}

// failingWriter fails every write, as a full disk would.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// A fallback note whose write fails is not counted as written: the next
// warning tries it again, and once one succeeds it is not written again.
func TestWarnLogNoteFallbackRetriesFailedNote(t *testing.T) {
	warnLogMu.Lock()
	defer warnLogMu.Unlock()
	prev := warnLogFallbackNoted
	warnLogFallbackNoted = false
	defer func() { warnLogFallbackNoted = prev }()
	reason := errors.New("no home")
	warnLogNoteFallback(failingWriter{}, "/tmp/x.log", "stamp", reason)
	if warnLogFallbackNoted {
		t.Fatal("noted after a failed write, want it retried with the next warning")
	}
	var b strings.Builder
	warnLogNoteFallback(&b, "/tmp/x.log", "stamp", reason)
	if !warnLogFallbackNoted || !strings.Contains(b.String(), "state dir unresolved (no home); warnings go to /tmp/x.log") {
		t.Fatalf("noted=%v log=%q, want the retried note written", warnLogFallbackNoted, b.String())
	}
	b.Reset()
	warnLogNoteFallback(&b, "/tmp/x.log", "stamp", reason)
	if b.Len() != 0 {
		t.Errorf("log = %q, want nothing once the note is written", b.String())
	}
}
