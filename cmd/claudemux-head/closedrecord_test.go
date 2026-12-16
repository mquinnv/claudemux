package main

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func TestCloseSessionRecordMovesAndStamps(t *testing.T) {
	hb, closed := t.TempDir(), t.TempDir()
	if err := writeSessionRecord(hb, sessionRecord{SessionName: "a", SessionID: "id-a", LaunchDir: "/x"}); err != nil {
		t.Fatal(err)
	}
	if err := closeSessionRecord(hb, closed, "a", time.Unix(1000, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sessionRecordFile(hb, "a")); !os.IsNotExist(err) {
		t.Fatalf("heartbeat record still present: %v", err)
	}
	got := readSessionRecords(closed)
	if len(got) != 1 || got[0].Rec.ClosedAt != 1000 || got[0].Rec.SessionID != "id-a" {
		t.Fatalf("closed records = %+v", got)
	}
}

func TestCloseSessionRecordMissingHeartbeat(t *testing.T) {
	hb, closed := t.TempDir(), t.TempDir()
	if err := closeSessionRecord(hb, closed, "nope", time.Unix(1000, 0)); err != nil {
		t.Fatal(err)
	}
	if got := readSessionRecords(closed); len(got) != 0 {
		t.Fatalf("closed dir not empty: %+v", got)
	}
}

func TestReadClosedRecordsOrderCapPrune(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= 25; i++ {
		r := sessionRecord{SessionName: fmt.Sprintf("s%02d", i), SessionID: fmt.Sprintf("id%d", i), ClosedAt: int64(i)}
		if err := writeSessionRecord(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeSessionRecord(dir, sessionRecord{SessionName: "old", SessionID: "idold", ClosedAt: 99}); err != nil {
		t.Fatal(err)
	}
	oldPath := sessionRecordFile(dir, "old")
	past := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(oldPath, past, past); err != nil {
		t.Fatal(err)
	}
	got := readClosedRecords(dir, time.Now())
	if len(got) != closedListMax {
		t.Fatalf("len = %d, want %d", len(got), closedListMax)
	}
	if got[0].Rec.ClosedAt != 25 || got[1].Rec.ClosedAt != 24 {
		t.Fatalf("order wrong: %d, %d", got[0].Rec.ClosedAt, got[1].Rec.ClosedAt)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("stale record not pruned: %v", err)
	}
}
