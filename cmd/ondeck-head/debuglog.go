package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ONDECK_TEARDOWN_LOG (or CLAUDEMUX_TEARDOWN_LOG) names a file that receives a
// line per teardown-relevant event. Unset (the default) makes every call here a
// no-op, so this costs a single env lookup per process and nothing per event.
//
// This exists because the only user-visible trace of a teardown abort is the
// status chip, which clears after teardownNoteTTL (5s). A wrap-up that runs for
// minutes can abort while nobody is looking at the pane, leaving "it gave up at
// some point" as the entire bug report. The log turns that into a timestamped
// reason.
const teardownLogEnv = "ONDECK_TEARDOWN_LOG"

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
		path := envCompat("TEARDOWN_LOG")
		if path == "" {
			return
		}
		f, err := openTeardownLog(path)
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

// openTeardownLog opens the teardown log for appending, private to the user:
// it records session names and paths.
func openTeardownLog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	// A log made 0644 by an older version is tightened too, but only a
	// regular file: the path is the user's to choose, and may be a tty.
	if st, err := f.Stat(); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o077 != 0 {
		f.Chmod(0o600)
	}
	return f, nil
}

// warnLogName is the always-on warning log, kept in the state dir
// (~/.claude/claudemux, the parent of the session records). warnLogDirEnv, or
// CLAUDEMUX_WARN_LOG_DIR, overrides that dir; tests point it at a temp dir so
// they never touch the real home.
const (
	warnLogName   = "warnings.log"
	warnLogDirEnv = "ONDECK_WARN_LOG_DIR"
	// warnLogMaxBytes caps the log: once the file is over it, it is renamed
	// to warnings.log.1 (replacing the previous one) and a fresh file starts,
	// so the two together stay near 2 MiB however long heads run.
	warnLogMaxBytes = 1 << 20
)

var (
	warnLogMu sync.Mutex
	// warnLogFallbackNoted is set once warnLogf has written the reason it is
	// using warnLogFallbackName (guarded by warnLogMu), so the reason heads
	// the fallback log once per process rather than on every warning.
	warnLogFallbackNoted bool
)

// warnLogNoteFallback writes to w, the fallback log at path, the line
// saying why warnings go there (reason: why the state dir did not resolve),
// unless this process already has. Only a write that succeeds counts as
// noted: after a failed one the next warning tries the note again. Call it
// holding warnLogMu.
func warnLogNoteFallback(w io.Writer, path, stamp string, reason error) {
	if warnLogFallbackNoted {
		return
	}
	note := warnLogFlatten.Replace(fmt.Sprintf("ondeck state dir unresolved (%v); warnings go to %s", reason, path))
	if _, err := fmt.Fprintf(w, "%s pid=%d %s\n", stamp, os.Getpid(), note); err != nil {
		teardownLogf("warnLogf: writing to %s failed: %v", path, err)
		return
	}
	warnLogFallbackNoted = true
}

// warnLogFallbackName is the warning log's name in os.TempDir() when the
// state dir cannot be resolved (no home dir) and warnLogDirEnv is unset:
// claudemux-warnings-<uid>.log, so users sharing a temp dir each get their
// own file rather than failing to open another's.
func warnLogFallbackName() string {
	return fmt.Sprintf("claudemux-warnings-%d.log", os.Getuid())
}

// warnLogPath is the warning log's path. When neither the override nor the
// state dir resolves it is the fallback in os.TempDir() (warnLogFallbackName)
// and fallbackReason is why the state dir did not resolve; it is nil
// otherwise.
func warnLogPath() (path string, fallbackReason error) {
	if dir := envCompat("WARN_LOG_DIR"); dir != "" {
		return filepath.Join(dir, warnLogName), nil
	}
	dir, err := claudemuxStateDir()
	if err != nil {
		return filepath.Join(os.TempDir(), warnLogFallbackName()), err
	}
	return filepath.Join(dir, warnLogName), nil
}

// warnLogFlatten folds every line break (\r\n, \n or a lone \r) into " | ".
var warnLogFlatten = strings.NewReplacer("\r\n", " | ", "\n", " | ", "\r", " | ")

// warnLogf records a failure with lasting or user-visible consequences — a
// reboot record left behind, a verdict the remote page never sees, a session
// that would not die — which teardownLogf alone would drop whenever
// ONDECK_TEARDOWN_LOG is unset. It appends one dated line to
// ~/.claude/claudemux/warnings.log and mirrors it to teardownLogf. Routine
// debug lines stay on teardownLogf alone.
//
// Like teardownLogf it is safe from any goroutine and fails silently: it
// never writes to stdout or stderr (that would corrupt the TUI's frame).
// Embedded line breaks in the message (\n, \r\n or \r) are flattened to
// " | ", so every warning stays one line. With no home dir to find the state
// dir in (and no warnLogDirEnv), the log goes to os.TempDir() instead
// (warnLogFallbackName), and a line saying why is written once per process,
// ahead of its first warning (and any rotation line) in the fallback file (a
// note whose write fails is retried with the next warning; see
// warnLogNoteFallback). What it does when the file misbehaves:
//
//   - A log over the cap that it cannot rotate (the rename fails) is
//     truncated instead, and the first line after any fallback note in the
//     truncated file says why.
//   - If the truncate fails too, the log is left over the cap (the warning is
//     still appended) and the failure goes to teardownLogf.
//   - A log whose directory cannot be created, or that cannot be opened, is
//     skipped and the failure goes to teardownLogf.
//   - A failed write or close goes to teardownLogf.
//
// teardownLogf is off unless ONDECK_TEARDOWN_LOG is set, so with it unset
// those failures leave no trace. The file is opened per call because
// warnings are rare; that also means a rotation done by another head takes
// effect at once.
func warnLogf(format string, args ...any) {
	msg := warnLogFlatten.Replace(fmt.Sprintf(format, args...))
	teardownLogf("WARN %s", msg)
	path, fallbackReason := warnLogPath()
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
	// it still stays near the cap, and the first line after any fallback
	// note in the truncated file says why. If the truncate fails too, the
	// log is left as it is and both failures go to teardownLogf (off unless
	// ONDECK_TEARDOWN_LOG is set).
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
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		teardownLogf("warnLogf: creating %s failed: %v", filepath.Dir(path), err)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		teardownLogf("warnLogf: opening %s failed: %v", path, err)
		return
	}
	stamp := time.Now().Format(time.RFC3339)
	if fallbackReason != nil {
		warnLogNoteFallback(f, path, stamp, fallbackReason)
	}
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
