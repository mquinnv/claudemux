package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The lobby's "undo close session": reopen a deliberately closed session
// from its closed record, resuming its Claude conversation through the
// launcher. See reboot restore (swrestore.go), whose argv it reuses.

// swReopenMsg is the result of one reopen. name is the session the launcher
// started (it differs from the record's when the name was taken).
type swReopenMsg struct {
	name string
	path string
	err  error
}

// swReopenLaunch runs the launcher; a var so tests stub the launch.
var swReopenLaunch = runLauncher

// reopenArgs is the launcher argv for reopening rec. It is the reboot
// restore argv, except that a name already live gets -n (the launcher picks
// a fresh name) instead of -N (take exactly this name).
func reopenArgs(rec sessionRecord, cfg ClaudeConfig, liveNames map[string]bool, exists func(string) bool) ([]string, error) {
	args, err := restoreArgs(lostSession{loadedRecord: loadedRecord{Rec: rec}}, cfg, exists)
	if err != nil {
		return nil, err
	}
	if liveNames[rec.SessionName] {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-N" {
				args = append(args[:i], append([]string{"-n"}, args[i+2:]...)...)
				break
			}
		}
	}
	return args, nil
}

// transcriptPath is where Claude keeps the conversation id for a session
// started in cwd on account: <config dir>/projects/<encoded cwd>/<id>.jsonl.
// An empty account in multi mode is the account on ~/.claude, as restoreArgs
// resolves it.
func transcriptPath(cfg ClaudeConfig, account, cwd, id string) (string, error) {
	if account == "" {
		if cfg.Multi() {
			home, ok := cfg.HomeAccount()
			if !ok {
				return "", errors.New("session ran on ~/.claude but no account uses ~/.claude")
			}
			account = home
		} else {
			account = cfg.Names()[0]
		}
	}
	dir, err := cfg.ConfigDir(account)
	if err != nil {
		return "", err
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".claude")
	}
	return filepath.Join(dir, "projects", claudeProjectDirName(cwd), id+".jsonl"), nil
}

// ensureResumable makes `claude --resume <id>` findable from the launch dir.
// Claude looks the id up under the project folder of its cwd; when the
// session ran in a worktree that is now gone, restoreArgs relaunches in the
// launch dir instead, so the transcript is copied across.
func ensureResumable(rec sessionRecord, cfg ClaudeConfig, exists func(string) bool) error {
	if rec.ClaudeCwd == "" || rec.ClaudeCwd == rec.LaunchDir || exists(rec.ClaudeCwd) {
		return nil
	}
	src, err := transcriptPath(cfg, rec.Account, rec.ClaudeCwd, rec.SessionID)
	if err != nil {
		return err
	}
	dst, err := transcriptPath(cfg, rec.Account, rec.LaunchDir, rec.SessionID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		if os.IsNotExist(err) {
			return errors.New("transcript not found")
		}
		return err
	}
	defer in.Close()
	// The conversation, so private: 0600 in a 0700 directory.
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

// swReopenCmd reopens one closed session. On success the closed record is
// removed, the defer mark is put back, and a parent / blocker link to a
// session that is still live is re-stamped (best-effort, like swRelinkCmd).
// On failure the record stays so the user can try again.
func swReopenCmd(l loadedRecord, cfg ClaudeConfig, liveNames map[string]bool) tea.Cmd {
	return func() tea.Msg {
		rec := l.Rec
		fail := func(err error) tea.Msg { return swReopenMsg{name: rec.SessionName, path: l.Path, err: err} }
		// Args first: a vanished launch dir must fail before any transcript
		// is copied.
		args, err := reopenArgs(rec, cfg, liveNames, dirExists)
		if err != nil {
			return fail(err)
		}
		if err := ensureResumable(rec, cfg, dirExists); err != nil {
			return fail(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), swLaunchTimeout)
		defer cancel()
		name, err := swReopenLaunch(ctx, args)
		if err != nil {
			return fail(err)
		}
		rec.SessionName = name
		reopenRestamp(rec, liveNames)
		removeClosedRecord(l.Path)
		return swReopenMsg{name: name, path: l.Path}
	}
}

// reopenRestamp puts back what the old tmux session's options held: the
// defer mark, and the parent / blocker links to sessions that are still live.
// Best-effort: a failure leaves the session unlinked, not unopened.
func reopenRestamp(rec sessionRecord, liveNames map[string]bool) {
	name := rec.SessionName
	if rec.Deferred {
		ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
		_ = exec.CommandContext(ctx, "tmux", deferRestoreArgs(name, rec)...).Run()
		cancel()
	}
	if !(rec.Parent != "" && liveNames[rec.Parent]) && !(rec.Deferred && rec.DeferOn != "" && liveNames[rec.DeferOn]) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	created, ok := tmuxSessionCreated(ctx)
	if !ok {
		return
	}
	// relinkArgs / deferRelinkArgs link a child to a parent present in the
	// restored set; the live parent stands in as a record-less member.
	set := []lostSession{{loadedRecord: loadedRecord{Rec: rec}}}
	for _, other := range []string{rec.Parent, rec.DeferOn} {
		if other != "" && liveNames[other] {
			set = append(set, lostSession{loadedRecord: loadedRecord{Rec: sessionRecord{SessionName: other}}})
		}
	}
	for _, a := range relinkArgs(set, created) {
		_ = exec.CommandContext(ctx, "tmux", a...).Run()
	}
	for _, a := range deferRelinkArgs(set, created, nil) {
		_ = exec.CommandContext(ctx, "tmux", a...).Run()
	}
}
