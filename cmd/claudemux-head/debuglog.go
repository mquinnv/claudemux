package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// CLAUDEMUX_TEARDOWN_LOG names a file that receives a line per teardown-relevant
// event. Unset (the default) makes every call here a no-op, so this costs a
// single env lookup per process and nothing per event.
//
// This exists because the only user-visible trace of a teardown abort is the
// status chip, which clears after teardownNoteTTL (5s). A wrap-up that runs for
// minutes can abort while nobody is looking at the pane, leaving "it gave up at
// some point" as the entire bug report. The log turns that into a timestamped
// reason.
const teardownLogEnv = "CLAUDEMUX_TEARDOWN_LOG"

var (
	teardownLogOnce sync.Once
	teardownLogFile *os.File
	teardownLogMu   sync.Mutex
)

// teardownLogf appends one timestamped line. It is safe from any goroutine:
// tea.Cmds run off the Update loop, and the poll command logs from there.
//
// Every failure is silent. A diagnostic that can crash the head, or write to
// stdout and corrupt the TUI's frame, is worse than no diagnostic at all.
func teardownLogf(format string, args ...any) {
	teardownLogOnce.Do(func() {
		path := os.Getenv(teardownLogEnv)
		if path == "" {
			return
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		teardownLogFile = f
	})
	if teardownLogFile == nil {
		return
	}
	teardownLogMu.Lock()
	defer teardownLogMu.Unlock()
	fmt.Fprintf(teardownLogFile, "%s %s\n",
		time.Now().Format("15:04:05.000"), fmt.Sprintf(format, args...))
}

// warnLogName is the always-on warning log, kept in claudemux's state dir
// (~/.claude/claudemux, the parent of the session records). warnLogDirEnv
// overrides that dir; tests point it at a temp dir so they never touch the
// real home.
const (
	warnLogName   = "warnings.log"
	warnLogDirEnv = "CLAUDEMUX_WARN_LOG_DIR"
	// warnLogMaxBytes caps the log: once the file is over it, it is renamed
	// to warnings.log.1 (replacing the previous one) and a fresh file starts,
	// so the two together stay near 2 MiB however long heads run.
	warnLogMaxBytes = 1 << 20
)

var warnLogMu sync.Mutex

// warnLogPath is the warning log's path, "" when neither the override nor
// the home dir resolves (warnLogf then writes nowhere).
func warnLogPath() string {
	if dir := os.Getenv(warnLogDirEnv); dir != "" {
		return filepath.Join(dir, warnLogName)
	}
	dir, err := claudemuxStateDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, warnLogName)
}

// warnLogf records a failure with lasting or user-visible consequences — a
// reboot record left behind, a verdict the remote page never sees, a session
// that would not die — which teardownLogf alone would drop whenever
// CLAUDEMUX_TEARDOWN_LOG is unset. It appends one dated line to
// ~/.claude/claudemux/warnings.log and mirrors it to teardownLogf. Routine
// debug lines stay on teardownLogf alone.
//
// Like teardownLogf it is safe from any goroutine and fails silently: it
// never writes to stdout or stderr (that would corrupt the TUI's frame).
// Embedded newlines in the message are flattened to " | ", so every warning
// stays one line. What it does when the file misbehaves:
//
//   - A log over the cap that it cannot rotate (the rename fails) is
//     truncated instead, and the truncated file's first line says why.
//   - If the truncate fails too, the log is left as it is (over the cap) and
//     the failure goes to teardownLogf.
//   - A log whose directory cannot be created, or that cannot be opened, is
//     skipped and the failure goes to teardownLogf.
//   - A failed write or close goes to teardownLogf.
//
// teardownLogf is off unless CLAUDEMUX_TEARDOWN_LOG is set, so with it unset
// those failures leave no trace. The file is opened per call because
// warnings are rare; that also means a rotation done by another head takes
// effect at once.
func warnLogf(format string, args ...any) {
	msg := strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", " | ")
	teardownLogf("WARN %s", msg)
	path := warnLogPath()
	if path == "" {
		return
	}
	warnLogMu.Lock()
	defer warnLogMu.Unlock()
	// warnLogMu serialises this process only; heads are separate processes.
	// Two heads that both see the file over the cap both try to rename it.
	// If the first has already started the fresh file, the second moves that
	// (a line or two) over the first's warnings.log.1, losing the rotated
	// megabyte. If not, the second's rename finds no file (ENOENT), which is
	// another head's rotation and is left alone. Warnings are rare and the
	// window is one stat-to-rename, so the race is accepted rather than locked
	// across processes. A rename that fails for any other reason (a
	// warnings.log.1 that is a directory, say) truncates the log instead, so
	// it still stays near the cap, and the truncated file's first line says
	// why. If the truncate fails too, the log is left as it is and both
	// failures go to teardownLogf (off unless CLAUDEMUX_TEARDOWN_LOG is set).
	rotation := ""
	if info, err := os.Stat(path); err == nil && info.Size() > warnLogMaxBytes {
		if err := os.Rename(path, path+".1"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			if terr := os.Truncate(path, 0); terr != nil {
				teardownLogf("warnLogf: rotating %s failed (rename: %v), and so did truncating it: %v", path, err, terr)
			} else {
				rotation = fmt.Sprintf("rotation failed (rename: %v); log truncated", err)
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		teardownLogf("warnLogf: creating %s failed: %v", filepath.Dir(path), err)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		teardownLogf("warnLogf: opening %s failed: %v", path, err)
		return
	}
	stamp := time.Now().Format(time.RFC3339)
	if rotation != "" {
		if _, err := fmt.Fprintf(f, "%s pid=%d %s\n", stamp, os.Getpid(), rotation); err != nil {
			teardownLogf("warnLogf: writing to %s failed: %v", path, err)
		}
	}
	if _, err := fmt.Fprintf(f, "%s pid=%d %s\n", stamp, os.Getpid(), msg); err != nil {
		teardownLogf("warnLogf: writing to %s failed: %v", path, err)
	}
	if err := f.Close(); err != nil {
		teardownLogf("warnLogf: closing %s failed: %v", path, err)
	}
}
