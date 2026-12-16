package main

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// shellProbeTimeout bounds one lsof run. lsof walks every process's open
// files, about a second on a busy machine, so it never runs on the UI path —
// only as a tea.Cmd, and only for a shell already past bgShellMaxAge.
const shellProbeTimeout = 15 * time.Second

// shellProbeMsg is one probe's answer for a background shell: alive when some
// process still holds the shell's output file open; ok false when the probe
// itself failed.
type shellProbeMsg struct {
	id, path  string
	alive, ok bool
}

// shellProbeCmd asks whether a background shell is still running. See the
// expiry constants in bgwork.go for why the output file is the handle.
func shellProbeCmd(id, path string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), shellProbeTimeout)
		defer cancel()
		alive, ok := fileHeldOpen(ctx, path)
		return shellProbeMsg{id: id, path: path, alive: alive, ok: ok}
	}
}

// fileHeldOpen reports whether any process has path open. lsof -t prints one
// pid per holder and exits 0; with no holder (or no such file) it prints
// nothing and exits 1. Anything else — lsof missing, killed by the timeout —
// is a failed probe. A variable so tests can stand in for lsof.
var fileHeldOpen = func(ctx context.Context, path string) (alive, ok bool) {
	out, err := exec.CommandContext(ctx, "lsof", "-t", "--", path).Output()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return strings.TrimSpace(string(out)) != "", true
	case ctx.Err() == nil && errors.As(err, &exitErr) && exitErr.ExitCode() == 1:
		return false, true
	default:
		return false, false
	}
}
