package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSleepRecordRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := sleepRecord{
		sessionRecord:  sessionRecord{SessionName: "a/b", SessionID: "sid", LaunchDir: "/x", Deferred: true, DeferReason: "r"},
		SleptAt:        1733700500,
		Created:        1733600000,
		DeferOnCreated: "1733700000",
		DeferOnSeen:    true,
		Color:          "red",
		Emoji:          "x",
		Model:          "opus",
		Summary:        "sum",
		Context:        42,
	}
	if err := writeSleepRecord(dir, want); err != nil {
		t.Fatal(err)
	}
	got := readSleepRecords(dir)
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if n := sleepingNames(got); !n["a/b"] || len(n) != 1 {
		t.Fatalf("names %v", n)
	}
	removeSleepRecord(dir, "a/b")
	if got := readSleepRecords(dir); len(got) != 0 {
		t.Fatalf("not removed: %+v", got)
	}
}

func TestReadSleepRecordsSkipsJunk(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"bad.json":    "{not json",
		"noname.json": `{"session_id":"x"}`,
		"noid.json":   `{"session_name":"x"}`,
		"note.txt":    `{"session_name":"x","session_id":"y"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeSleepRecord(dir, sleepRecord{sessionRecord: sessionRecord{SessionName: "ok", SessionID: "1"}}); err != nil {
		t.Fatal(err)
	}
	got := readSleepRecords(dir)
	if len(got) != 1 || got[0].SessionName != "ok" {
		t.Fatalf("got %+v", got)
	}
	if readSleepRecords("") != nil {
		t.Fatal("empty dir should give nil")
	}
}

func TestSleepRefusal(t *testing.T) {
	if got := sleepRefusal("Idle"); got != "" {
		t.Fatalf("Idle: %q", got)
	}
	if got := sleepRefusal("Starting"); got != "still starting" {
		t.Fatalf("Starting: %q", got)
	}
	for _, s := range []string{"Thinking", "Awaiting", "Asking", "Background:2", "Unsure:1", "Blocked:account"} {
		if got := sleepRefusal(s); got != "busy: let it finish, or d it" {
			t.Fatalf("%s: %q", s, got)
		}
	}
}
