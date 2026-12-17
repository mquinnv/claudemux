package main

import (
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// The lobby's compact list (c): one line a session, its detail line left
// out. The choice is kept in a small file in the state directory so it
// outlives restarts, reboots and upgrades; there is no config key for it.
const lobbyCompactName = "lobby-compact"

// lobbyCompactPath is where the setting lives, "" when there is no state
// directory (the lobby then just does not remember).
func lobbyCompactPath() string {
	dir, err := claudemuxStateDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, lobbyCompactName)
}

// readLobbyCompact reports whether the saved setting is the compact list.
// A missing, unreadable or unrecognised file is the full list.
func readLobbyCompact(path string) bool {
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(data)) == "compact"
}

// saveLobbyCompactCmd writes the setting off the update loop, atomically and
// 0600 in the 0700 state directory. A failed write only means the lobby
// forgets, so it is not reported.
func saveLobbyCompactCmd(path string, compact bool) tea.Cmd {
	if path == "" {
		return nil
	}
	return func() tea.Msg {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil
		}
		val := "full\n"
		if compact {
			val = "compact\n"
		}
		_ = atomicWrite(path, []byte(val), 0o600)
		return nil
	}
}
