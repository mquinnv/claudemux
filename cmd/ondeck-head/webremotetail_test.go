package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func newTestTails(t *testing.T) (*remoteTranscriptTails, *time.Time) {
	now := time.Unix(1_800_000_000, 0)
	tails := newRemoteTranscriptTails(50)
	tails.now = func() time.Time { return now }
	return tails, &now
}

// The view of a growing transcript is tailed, not re-read, and stays what a
// full read would give.
func TestRemoteTailsFollowAppends(t *testing.T) {
	tails, _ := newTestTails(t)
	path := writeTranscriptLines(t, userLine("start"), assistantLine("r0"))
	if v := tails.view(path); v.LastText != "r0" {
		t.Fatalf("first view LastText %q", v.LastText)
	}
	for i := 1; i <= 120; i++ {
		appendTranscript(t, path, userLine(fmt.Sprintf("p%d", i))+"\n"+assistantLine(fmt.Sprintf("r%d", i))+"\n")
		if i%7 != 0 {
			continue
		}
		got := tails.view(path)
		want := readRemoteTranscriptN(path, 50)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("after %d appends: view %+v, want %+v", i, got, want)
		}
	}
	if tails.seeds != 1 {
		t.Errorf("%d full reads, want 1", tails.seeds)
	}
}

// A truncated or replaced transcript is read again from the start.
func TestRemoteTailsReseedOnTruncationAndReplacement(t *testing.T) {
	tails, _ := newTestTails(t)
	path := writeTranscriptLines(t, userLine("a"), assistantLine("first"), userLine("b"), assistantLine("second"))
	tails.view(path)

	if err := os.WriteFile(path, []byte(assistantLine("short")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := tails.view(path); v.LastText != "short" {
		t.Errorf("after truncation LastText %q, want short", v.LastText)
	}
	if tails.seeds != 2 {
		t.Errorf("truncation: %d seeds, want 2", tails.seeds)
	}

	repl := filepath.Join(filepath.Dir(path), "new.jsonl")
	body := userLine("x") + "\n" + assistantLine("replaced, and longer than what was there") + "\n" + userLine("y") + "\n"
	if err := os.WriteFile(repl, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(repl, path); err != nil {
		t.Fatal(err)
	}
	if v := tails.view(path); v.LastText != "replaced, and longer than what was there" {
		t.Errorf("after replacement LastText %q", v.LastText)
	}
	if tails.seeds != 3 {
		t.Errorf("replacement: %d seeds, want 3", tails.seeds)
	}
}

// A transcript nobody has asked about for remoteTailIdle is let go, and the
// number held is bounded.
func TestRemoteTailsEvict(t *testing.T) {
	tails, now := newTestTails(t)
	a := writeTranscriptLines(t, assistantLine("a"))
	tails.view(a)
	*now = now.Add(remoteTailIdle + time.Second)
	b := writeTranscriptLines(t, assistantLine("b"))
	tails.view(b)
	if tails.holds(a) {
		t.Error("an idle transcript is still held")
	}
	for i := 0; i < remoteTailMax+5; i++ {
		tails.view(writeTranscriptLines(t, assistantLine(fmt.Sprint(i))))
	}
	if n := tails.count(); n > remoteTailMax {
		t.Errorf("%d transcripts held, want at most %d", n, remoteTailMax)
	}
	if err := os.Remove(b); err == nil {
		if v := tails.view(b); v.LastText != "" {
			t.Errorf("a deleted transcript still has a view: %+v", v)
		}
		if tails.holds(b) {
			t.Error("a deleted transcript is still held")
		}
	}
}
