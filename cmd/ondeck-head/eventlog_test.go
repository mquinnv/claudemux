package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestValidEventName(t *testing.T) {
	for _, ok := range []string{"beejax-roll", "ci.green", "a", "x_1"} {
		if !validEventName(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "Beejax", "-x", "a b", "@x", "a/b", strings.Repeat("a", 65)} {
		if validEventName(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestAppendEventRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "events.log")
	for _, e := range []struct {
		name, note string
		ms         int64
	}{{"beejax-roll", "first", 1000}, {"ci", "green", 1500}, {"beejax-roll", "second", 2000}} {
		if err := appendEvent(p, e.name, e.note, time.UnixMilli(e.ms)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readEventLog(p)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]eventEntry{
		"beejax-roll": {Name: "beejax-roll", At: 2000, Note: "second"},
		"ci":          {Name: "ci", At: 1500, Note: "green"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestAppendEventNoteSanitizedAndCapped(t *testing.T) {
	p := filepath.Join(t.TempDir(), "events.log")
	if err := appendEvent(p, "x", "a\tb\nc", time.UnixMilli(1)); err != nil {
		t.Fatal(err)
	}
	got, _ := readEventLog(p)
	if n := got["x"].Note; strings.ContainsAny(n, "\t\n") || n != "a b c" {
		t.Fatalf("note %q", n)
	}
	p2 := filepath.Join(t.TempDir(), "events.log")
	if err := appendEvent(p2, "x", strings.Repeat("é", 1000), time.UnixMilli(1)); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p2)
	if len(b) > 512 || !utf8.Valid(b) {
		t.Fatalf("len %d valid %v", len(b), utf8.Valid(b))
	}
}

func TestReadEventLogMissingFile(t *testing.T) {
	got, err := readEventLog(filepath.Join(t.TempDir(), "none"))
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestReadEventLogSkipsMalformed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "events.log")
	body := "1\tonlytwo\n" + "abc\tx\tn\n" + "5\tBad Name\tn\n" + "7\tgood\thello\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readEventLog(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["good"].At != 7 || got["good"].Note != "hello" {
		t.Fatalf("got %v", got)
	}
}

func TestAppendEventCompacts(t *testing.T) {
	p := filepath.Join(t.TempDir(), "events.log")
	var sb strings.Builder
	var i int64
	for sb.Len() < eventLogCompactBytes {
		i++
		fmt.Fprintf(&sb, "%d\tn%d\tnote\n", i, i%3)
	}
	if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendEvent(p, "n0", "last", time.UnixMilli(i+1)); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines %d: %q", len(lines), lines)
	}
	got, _ := readEventLog(p)
	if got["n0"].At != i+1 || got["n0"].Note != "last" {
		t.Fatalf("n0 %v", got["n0"])
	}
	for _, n := range []string{"n1", "n2"} {
		if got[n].At < i-2 {
			t.Fatalf("%s not latest: %v", n, got[n])
		}
	}
}

func TestEventLogReaderCachesUntilChange(t *testing.T) {
	p := filepath.Join(t.TempDir(), "events.log")
	r := newEventLogReader(p)
	if l, ok := r.Latest(); !ok || len(l) != 0 {
		t.Fatalf("missing: %v %v", l, ok)
	}
	if err := appendEvent(p, "a", "", time.UnixMilli(10)); err != nil {
		t.Fatal(err)
	}
	l1, ok := r.Latest()
	if !ok || l1["a"].At != 10 {
		t.Fatalf("after append: %v %v", l1, ok)
	}
	l2, _ := r.Latest()
	if !reflect.DeepEqual(l1, l2) {
		t.Fatalf("unstable: %v vs %v", l1, l2)
	}
	if err := appendEvent(p, "b", "", time.UnixMilli(20)); err != nil {
		t.Fatal(err)
	}
	l3, _ := r.Latest()
	if l3["b"].At != 20 {
		t.Fatalf("b missing: %v", l3)
	}
	if !reflect.DeepEqual(r.Names(), []string{"a", "b"}) {
		t.Fatalf("names %v", r.Names())
	}
}

// A compaction failure after the line landed must not fail the append: the
// emit is durable, so reporting it as failed would be a lie.
func TestAppendEventCompactionFailureIsNotAnError(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "events.log")
	big := strings.Repeat("1\told\tx\n", eventLogCompactBytes/8+1)
	if err := os.WriteFile(p, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	// A read-only dir lets the append through but stops compaction's temp file.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if err := appendEvent(p, "new", "", time.UnixMilli(5)); err != nil {
		t.Fatalf("appendEvent = %v, want nil", err)
	}
	if got, _ := readEventLog(p); got["new"].At != 5 {
		t.Errorf("the line did not land: %v", got["new"])
	}
}
