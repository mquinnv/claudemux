package main

import (
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Closed records: what "undo close session" reopens from.
//
// When a session is ended on purpose its heartbeat record is normally just
// deleted (removeSessionRecord), so it is never offered back after a reboot.
// To let the lobby reopen it later, the head instead moves the record here,
// stamped with the close time. The directory is separate from the heartbeat
// one so a closed session can never be mistaken for one that was alive when
// the machine went down.

// closedListMax caps how many recently closed sessions the lobby lists.
const closedListMax = 20

// closedDirFn resolves the closed-record directory; a var so tests can
// point it at a temp dir.
var closedDirFn = closedRecordDir

// closedRecordDir is ~/.claude/claudemux/closed, "" when the home dir can't
// be resolved (every caller treats "" as "no records").
func closedRecordDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "claudemux", "closed")
}

// closedRecordFile is the closed/ path for a session id. Keyed by id, not
// name, so closing two sessions that shared a name keeps both, while closing
// the same conversation twice still overwrites.
func closedRecordFile(dir, id string) string {
	return sessionRecordFile(dir, id)
}

// closeSessionRecord moves a session's heartbeat record into closedDir,
// stamped with now. A missing or unparseable heartbeat just gets removed:
// there is nothing worth reopening. The heartbeat is removed even when the
// closed write fails, because a deliberate close must never be offered back
// as a lost session after a reboot; the write error is returned.
func closeSessionRecord(hbDir, closedDir, name string, now time.Time) error {
	var rec sessionRecord
	found := false
	for _, l := range readSessionRecords(hbDir) {
		if l.Path == sessionRecordFile(hbDir, name) {
			rec, found = l.Rec, true
			break
		}
	}
	if !found {
		removeSessionRecord(hbDir, name)
		return nil
	}
	rec.ClosedAt = now.Unix()
	err := writeSessionRecordAt(closedDir, closedRecordFile(closedDir, rec.SessionID), rec)
	removeSessionRecord(hbDir, name)
	return err
}

// readClosedRecords returns the recently closed sessions, newest first (ties
// by name), capped at closedListMax. Records older than sessionRecordMaxAge
// are pruned from disk first.
func readClosedRecords(dir string, now time.Time) []loadedRecord {
	pruneSessionRecords(dir, now, sessionRecordMaxAge)
	recs := readSessionRecords(dir)
	sort.Slice(recs, func(i, j int) bool {
		a, b := recs[i].Rec, recs[j].Rec
		if a.ClosedAt != b.ClosedAt {
			return a.ClosedAt > b.ClosedAt
		}
		return a.SessionName < b.SessionName
	})
	if len(recs) > closedListMax {
		recs = recs[:closedListMax]
	}
	return recs
}

// removeClosedRecord deletes a closed record once it has been reopened.
// Missing is fine; any other failure goes to the warning log.
func removeClosedRecord(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		warnLogf("closed record: removing %s failed: %v", path, err)
	}
}
