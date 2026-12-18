package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// The named-event log: `ondeck emit <name>` appends one line here, and a
// session deferred on `@<name>` wakes when the name's latest emit is newer
// than the moment it deferred. The log is local, append-only and tiny; it
// only ever needs the latest emit per name.

// eventLogCompactBytes is the size at which appendEvent rewrites the log down
// to one line per name.
const eventLogCompactBytes = 256 << 10

// eventLineMax caps a whole log line (including the newline) so a single
// O_APPEND write stays atomic with respect to other appenders.
const eventLineMax = 512

var eventNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// validEventName reports whether name is usable as an event name.
func validEventName(name string) bool { return eventNameRE.MatchString(name) }

// eventLogPath is ~/.claude/claudemux/events.log (beside the sleeping/ dir),
// "" when the home dir can't be resolved.
func eventLogPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "claudemux", "events.log")
}

// eventEntry is one emit. At is Unix milliseconds.
type eventEntry struct {
	Name string
	At   int64
	Note string
}

// appendEvent records an emit of name at now. The note is flattened with
// sanitizeDeferReason (no tabs or newlines to break the line format) and cut
// on a rune boundary so the whole line stays within eventLineMax.
func appendEvent(path, name, note string, now time.Time) error {
	if path == "" {
		return errors.New("no event log path")
	}
	if !validEventName(name) {
		return fmt.Errorf("invalid event name %q", name)
	}
	prefix := fmt.Sprintf("%d\t%s\t", now.UnixMilli(), name)
	note = sanitizeDeferReason(note)
	if room := eventLineMax - len(prefix) - 1; len(note) > room {
		if room < 0 {
			room = 0
		}
		note = note[:room]
		for !utf8.ValidString(note) {
			note = note[:len(note)-1]
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(prefix + note + "\n")
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() >= eventLogCompactBytes {
		// Best-effort: the line is already durably appended, so a failed
		// compaction (read-only dir, full disk) must not make the emit look
		// failed. The log just stays big until the next successful compaction.
		_ = compactEventLog(path)
	}
	return nil
}

// compactEventLog rewrites the log to the latest entry per name via a temp
// file in the same dir and a rename. An append landing between the read and
// the rename is lost; that is acceptable because there is one emitter, the
// user, running one command at a time.
func compactEventLog(path string) error {
	latest, err := readEventLog(path)
	if err != nil {
		return err
	}
	entries := make([]eventEntry, 0, len(latest))
	for _, e := range latest {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].At < entries[j].At })
	tmp, err := os.CreateTemp(filepath.Dir(path), ".events-*.tmp")
	if err != nil {
		return err
	}
	w := bufio.NewWriter(tmp)
	for _, e := range entries {
		fmt.Fprintf(w, "%d\t%s\t%s\n", e.At, e.Name, e.Note)
	}
	if err := w.Flush(); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// readEventLog returns the latest entry per name. A missing file is an empty
// map; malformed lines are skipped.
func readEventLog(path string) (map[string]eventEntry, error) {
	out := map[string]eventEntry{}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		at, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || !validEventName(parts[1]) {
			continue
		}
		if cur, ok := out[parts[1]]; !ok || at >= cur.At {
			out[parts[1]] = eventEntry{Name: parts[1], At: at, Note: parts[2]}
		}
	}
	return out, nil
}

// eventLogReader serves the latest-per-name map to callers that poll often
// (the lobby tick), re-reading only when the file's mtime or size changed.
type eventLogReader struct {
	path string

	mu     sync.Mutex
	loaded bool
	mtime  time.Time
	size   int64
	latest map[string]eventEntry
}

func newEventLogReader(path string) *eventLogReader { return &eventLogReader{path: path} }

// Latest returns the latest entry per name. ok is false on a read error other
// than "not exist"; the last good map is returned alongside it.
func (r *eventLogReader) Latest() (map[string]eventEntry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fi, err := os.Stat(r.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.loaded, r.latest, r.mtime, r.size = true, map[string]eventEntry{}, time.Time{}, 0
		return r.latest, true
	case err != nil:
		return r.latest, false
	}
	if r.loaded && fi.ModTime().Equal(r.mtime) && fi.Size() == r.size {
		return r.latest, true
	}
	m, err := readEventLog(r.path)
	if err != nil {
		return r.latest, false
	}
	r.loaded, r.latest, r.mtime, r.size = true, m, fi.ModTime(), fi.Size()
	return m, true
}

// Names returns the known event names, sorted.
func (r *eventLogReader) Names() []string {
	latest, _ := r.Latest()
	names := make([]string, 0, len(latest))
	for n := range latest {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
