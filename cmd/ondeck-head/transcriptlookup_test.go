package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// lookupRig is a transcript lookup over a temp projects dir with a clock the
// test moves and a count of the globs it ran.
type lookupRig struct {
	t        *testing.T
	projects string
	now      time.Time
	globs    int
	l        *transcriptLookup
}

func newLookupRig(t *testing.T) *lookupRig {
	r := &lookupRig{t: t, projects: t.TempDir(), now: time.Unix(1_800_000_000, 0)}
	r.l = newTranscriptLookup()
	r.l.now = func() time.Time { return r.now }
	r.l.glob = func(pattern string) ([]string, error) {
		r.globs++
		return filepath.Glob(pattern)
	}
	return r
}

// write creates (or touches) projects/<proj>/<id>.jsonl with mtime at.
func (r *lookupRig) write(proj, id string, at time.Time) string {
	r.t.Helper()
	dir := filepath.Join(r.projects, proj)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *lookupRig) find(id, hint string) string {
	r.t.Helper()
	p, _ := r.l.find(r.projects, id, hint)
	return p
}

// A known transcript is stat'd, not searched for, on every tick.
func TestTranscriptLookupRemembersThePath(t *testing.T) {
	r := newLookupRig(t)
	p := r.write("-repo", "sid", r.now)
	for i := 0; i < 5; i++ {
		if got := r.find("sid", ""); got != p {
			t.Fatalf("tick %d: %q, want %q", i, got, p)
		}
		r.now = r.now.Add(time.Second)
	}
	if r.globs != 1 {
		t.Errorf("%d globs over 5 ticks, want 1", r.globs)
	}
}

// A transcript that moves while the old file stays is followed within
// about transcriptRecheck: the newest file still wins.
func TestTranscriptLookupFollowsAMoveWithinTheRecheck(t *testing.T) {
	r := newLookupRig(t)
	old := r.write("-repo", "sid", r.now)
	if got := r.find("sid", ""); got != old {
		t.Fatalf("first find %q, want %q", got, old)
	}
	moved := r.write("-repo--claude-worktrees-x", "sid", r.now.Add(time.Second))
	r.now = r.now.Add(time.Second)
	if got := r.find("sid", ""); got != old {
		t.Errorf("right after the move: %q, want the remembered %q", got, old)
	}
	r.now = r.now.Add(transcriptRecheck)
	if got := r.find("sid", ""); got != moved {
		t.Errorf("after the recheck: %q, want the newer %q", got, moved)
	}
	if transcriptRecheck > 10*time.Second {
		t.Errorf("transcriptRecheck = %v, want at most 10s", transcriptRecheck)
	}
}

// A remembered file that is gone is searched for again at once, then no
// more than once per transcriptRetry while nothing is found.
func TestTranscriptLookupSearchesAgainWhenGone(t *testing.T) {
	r := newLookupRig(t)
	old := r.write("-repo", "sid", r.now)
	r.find("sid", "")
	os.Remove(old)
	moved := r.write("-wt", "sid", r.now)
	r.now = r.now.Add(time.Second)
	if got := r.find("sid", ""); got != moved {
		t.Errorf("after the file went: %q, want %q", got, moved)
	}
	os.Remove(moved)
	before := r.globs
	for i := 0; i < 10; i++ {
		r.now = r.now.Add(time.Second)
		if got := r.find("sid", ""); got != "" {
			t.Fatalf("found %q with no file", got)
		}
	}
	if n := r.globs - before; n < 1 || n > int(10*time.Second/transcriptRetry)+1 {
		t.Errorf("%d globs in 10s with nothing to find, want 1..%d", n, int(10*time.Second/transcriptRetry)+1)
	}
}

// A session that has not written its transcript yet is adopted the tick its
// file appears where the hook said it would be, with no search.
func TestTranscriptLookupSeesTheExpectedPathAtOnce(t *testing.T) {
	r := newLookupRig(t)
	hint := filepath.Join(r.projects, "-repo", "sid.jsonl")
	if got := r.find("sid", hint); got != "" {
		t.Fatalf("found %q before it exists", got)
	}
	globs := r.globs
	r.now = r.now.Add(time.Second)
	p := r.write("-repo", "sid", r.now)
	if got := r.find("sid", hint); got != p {
		t.Errorf("the tick it appeared: %q, want %q", got, p)
	}
	if r.globs != globs {
		t.Errorf("%d searches to see a file at the expected path", r.globs-globs)
	}
}

// newestByModTime decides on one stat per file.
func TestNewestByModTimeStatsEachFileOnce(t *testing.T) {
	r := newLookupRig(t)
	var paths []string
	for i, name := range []string{"a", "b", "c", "d", "e", "f"} {
		paths = append(paths, r.write("-p", name, r.now.Add(time.Duration(i)*time.Second)))
	}
	paths = append(paths, filepath.Join(r.projects, "-p", "missing.jsonl"))
	stats := 0
	orig := lookupStat
	lookupStat = func(p string) (os.FileInfo, error) { stats++; return os.Stat(p) }
	defer func() { lookupStat = orig }()
	got, ok := newestByModTime(paths)
	if !ok || filepath.Base(got) != "f.jsonl" {
		t.Errorf("newest = %q %v, want f.jsonl", got, ok)
	}
	if stats != len(paths) {
		t.Errorf("%d stats for %d files", stats, len(paths))
	}
}
