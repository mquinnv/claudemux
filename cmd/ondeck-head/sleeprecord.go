package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Sleep records: a deferred session whose tmux session was shut down and
// will be relaunched later. The record is the only thing left of it, so it
// carries everything the wake needs plus what the lobby shows meanwhile.
// See docs/superpowers/specs/2026-12-09-sleep-deferred-sessions-design.md.

// sleepRecord is the on-disk form. The embedded sessionRecord keeps its JSON
// keys inline. Add fields, never rename them: an older or newer binary may
// read the file.
type sleepRecord struct {
	sessionRecord
	SleptAt int64 `json:"slept_at"`
	Created int64 `json:"created"`
	// ParentCreated is the parent's #{session_created} as the session's
	// handoff link recorded it (parentCreatedOption), 0 when it had none or
	// the record predates the field. The lobby links the sleeper under its
	// parent only while the live session of that name still has this stamp.
	ParentCreated int64 `json:"parent_created,omitempty"`
	// DeferOnCreated and DeferOnSeen are the defer's link to its blocker as
	// it stood when the session went to sleep.
	DeferOnCreated string `json:"defer_on_created,omitempty"`
	DeferOnSeen    bool   `json:"defer_on_seen,omitempty"`
	Color          string `json:"color,omitempty"`
	Emoji          string `json:"emoji,omitempty"`
	Model          string `json:"model,omitempty"`
	Summary        string `json:"summary,omitempty"`
	Context        int    `json:"context"`
}

// sleepRecordDir is ~/.claude/claudemux/sleeping, "" when the home dir can't
// be resolved.
func sleepRecordDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "claudemux", "sleeping")
}

// writeSleepRecord writes r atomically (temp file + rename).
func writeSleepRecord(dir string, r sleepRecord) error {
	if dir == "" {
		return fmt.Errorf("no sleep record dir")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	path := sessionRecordFile(dir, r.SessionName)
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// readSleepRecords loads every top-level *.json record in dir, skipping
// unparseable files and records with no session name or id.
func readSleepRecords(dir string) []sleepRecord {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []sleepRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var r sleepRecord
		if json.Unmarshal(data, &r) != nil || r.SessionName == "" || r.SessionID == "" {
			continue
		}
		out = append(out, r)
	}
	return out
}

// removeSleepRecord deletes a sleeper's record. Missing is fine.
func removeSleepRecord(dir, name string) {
	if dir == "" || name == "" {
		return
	}
	_ = os.Remove(sessionRecordFile(dir, name))
}

// readSleepRecord loads name's record from dir. ok is false when it is
// missing or unreadable.
func readSleepRecord(dir, name string) (r sleepRecord, ok bool) {
	if dir == "" || name == "" {
		return r, false
	}
	data, err := os.ReadFile(sessionRecordFile(dir, name))
	if err != nil || json.Unmarshal(data, &r) != nil || r.SessionName == "" {
		return sleepRecord{}, false
	}
	return r, true
}

// removeSleepRecordIfSame deletes r's record only while the file on disk is
// still that sleep (same session id and SleptAt): a new sleep of the name
// written since is kept.
func removeSleepRecordIfSame(dir string, r sleepRecord) {
	cur, ok := readSleepRecord(dir, r.SessionName)
	if !ok || cur.SessionID != r.SessionID || cur.SleptAt != r.SleptAt {
		return
	}
	removeSleepRecord(dir, r.SessionName)
}

// sleepingNames is the set of session names that are asleep.
func sleepingNames(recs []sleepRecord) map[string]bool {
	out := make(map[string]bool, len(recs))
	for _, r := range recs {
		out[r.SessionName] = true
	}
	return out
}

// sleepRefusal says why a session in the given published state may not sleep
// now, "" when it may. Only a settled Idle session can be shut down safely.
func sleepRefusal(state string) string {
	switch state {
	case "Idle":
		return ""
	case "Starting":
		return "still starting"
	}
	return "busy: let it finish, or d it"
}
