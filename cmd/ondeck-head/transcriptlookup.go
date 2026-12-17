package main

import (
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Finding a session's transcript without a search on every tick.
//
// transcriptForSession globs projectsDir/*/<id>.jsonl, which reads every
// project directory Claude Code has ever made. Every head did that every
// second (the pane map's session, and each continuation it follows), and the
// web remote on each request. The answer rarely changes, so transcriptLookup
// remembers it per session id and checks it with a stat:
//
//   - A remembered file that still exists is the answer, and is searched for
//     again only every transcriptRecheck. A transcript moves to another
//     project directory when its cwd crosses into a worktree, and the old file
//     stays; the newest file wins, as before, within that much time.
//   - A remembered file that is gone is searched for at once, and then, while
//     nothing turns up, at most every transcriptRetry.
//   - hint is where the hook said the transcript would be. A session that has
//     not written its first line has no file anywhere; when it appears it
//     appears there, so the hint is stat'd on every call and no search waits
//     for it.

const (
	transcriptRecheck = 10 * time.Second
	transcriptRetry   = 3 * time.Second
)

// lookupStat is os.Stat; a test counts the calls through it.
var lookupStat = os.Stat

type transcriptLookup struct {
	now  func() time.Time
	glob func(string) ([]string, error)

	mu    sync.Mutex
	known map[string]lookupEntry
}

type lookupEntry struct {
	path     string    // "" when the last search found nothing
	searched time.Time // when that search ran
}

// lookupMax bounds the memory: one entry per session id asked about, and a
// long-lived lobby asks about many.
const lookupMax = 512

func newTranscriptLookup() *transcriptLookup {
	return &transcriptLookup{now: time.Now, glob: filepath.Glob, known: map[string]lookupEntry{}}
}

// transcripts is the process's lookup.
var transcripts = newTranscriptLookup()

// find is transcriptForSession, remembered. hint may be "".
func (l *transcriptLookup) find(projectsDir, sessionID, hint string) (string, bool) {
	if projectsDir == "" || sessionID == "" {
		return "", false
	}
	key := projectsDir + "\x00" + sessionID
	now := l.now()

	l.mu.Lock()
	e, ok := l.known[key]
	l.mu.Unlock()

	if ok {
		exists := e.path != "" && fileExists(e.path)
		switch {
		case exists && now.Sub(e.searched) < transcriptRecheck:
			return e.path, true
		case !exists && e.path == "" && now.Sub(e.searched) < transcriptRetry:
			// Nothing was found a moment ago; only the expected place is
			// worth a look before the next search.
			if hint != "" && filepath.Base(hint) == sessionID+".jsonl" && fileExists(hint) {
				l.remember(key, lookupEntry{path: hint, searched: e.searched})
				return hint, true
			}
			return "", false
		}
	}

	matches, err := l.glob(filepath.Join(projectsDir, "*", sessionID+".jsonl"))
	path, found := "", false
	if err == nil {
		path, found = newestByModTime(matches)
	}
	l.remember(key, lookupEntry{path: path, searched: now})
	return path, found
}

func (l *transcriptLookup) remember(key string, e lookupEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.known[key]; !ok && len(l.known) >= lookupMax {
		clear(l.known)
	}
	l.known[key] = e
}

func fileExists(path string) bool {
	_, err := lookupStat(path)
	return err == nil
}
