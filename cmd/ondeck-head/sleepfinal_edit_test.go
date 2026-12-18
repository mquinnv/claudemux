package main

import (
	"strconv"
	"testing"
	"time"
)

// `S` on a sleeper changes only the reason (and the link, when the text
// names one) of the record on disk: a seen flag or relink written since the
// poll read it survives.
func TestRewriteSleeperRereadsTheRecord(t *testing.T) {
	dir := useSleepDir(t)
	m := swSleeperModel()
	shown := m.sleepers["nap"]
	shown.DeferOn, shown.DeferOnCreated = "ci", "77"
	m.sleepers["nap"] = shown
	disk := shown
	disk.DeferOnCreated, disk.DeferOnSeen = "900", true // relinked and seen since
	if err := writeSleepRecord(dir, disk); err != nil {
		t.Fatal(err)
	}
	if err := m.rewriteSleeper("nap", "reworded"); err != nil {
		t.Fatal(err)
	}
	got, ok := readSleepRecord(dir, "nap")
	if !ok {
		t.Fatal("record gone")
	}
	if got.DeferReason != "reworded" || got.DeferOnCreated != "900" || !got.DeferOnSeen {
		t.Errorf("record = %q %q/%v, want reworded with 900/seen kept", got.DeferReason, got.DeferOnCreated, got.DeferOnSeen)
	}
	if m.sleepers["nap"].DeferOnCreated != "900" {
		t.Errorf("shown record = %+v, want the disk copy", m.sleepers["nap"])
	}
}

// A record gone from disk (woken or forgotten meanwhile) is not written back.
func TestRewriteSleeperGoneRecordNotResurrected(t *testing.T) {
	dir := useSleepDir(t)
	m := swSleeperModel()
	if err := m.rewriteSleeper("nap", "reworded"); err == nil {
		t.Error("a missing record must be refused")
	}
	if _, ok := readSleepRecord(dir, "nap"); ok {
		t.Error("the record was written back")
	}
}

// markSleeperSeen that writes nothing (the record changed meanwhile) must not
// mark the shown copy seen either.
func TestMarkSleeperSeenOnlyUpdatesWhenWritten(t *testing.T) {
	dir := useSleepDir(t)
	recordWakes(t)
	rec := linkedSleeper("nap")
	m, msg := sleepWatchModel(t, rec, "Thinking")
	// The record on disk has been relinked to another blocker since the poll.
	moved := rec
	moved.DeferOn, moved.DeferOnCreated = "other", "5"
	if err := writeSleepRecord(dir, moved); err != nil {
		t.Fatal(err)
	}
	msg.at = time.Now()
	next, _ := m.Update(msg)
	if next.(swModel).sleepers["nap"].DeferOnSeen {
		t.Error("the shown record was marked seen though nothing was written")
	}
	if got, _ := readSleepRecord(dir, "nap"); got.DeferOnSeen {
		t.Error("the moved record must not be marked seen")
	}
}

func TestRemoteEditDropsEvent(t *testing.T) {
	dir := useSleepDir(t)
	m := swSleeperModel()
	rec := m.sleepers["nap"]
	rec.DeferReason, rec.DeferEvent, rec.DeferEventSince = "@beejax-roll", "beejax-roll", "1000"
	m.sleepers["nap"] = rec
	if err := writeSleepRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	if err := m.rewriteSleeper("nap", "waiting on Ana"); err != nil {
		t.Fatal(err)
	}
	got, _ := readSleepRecord(dir, "nap")
	if got.DeferEvent != "" || got.DeferEventSince != "" || got.DeferReason != "waiting on Ana" {
		t.Errorf("record = %+v, want the event dropped", got)
	}
}

func TestRemoteEditSetsEvent(t *testing.T) {
	dir := useSleepDir(t)
	m := swSleeperModel()
	rec := m.sleepers["nap"]
	rec.DeferOn, rec.DeferOnCreated, rec.DeferOnSeen = "ci", "77", true
	m.sleepers["nap"] = rec
	if err := writeSleepRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UnixMilli()
	if err := m.rewriteSleeper("nap", "@beejax-roll after the roll"); err != nil {
		t.Fatal(err)
	}
	got, _ := readSleepRecord(dir, "nap")
	if got.DeferEvent != "beejax-roll" || got.DeferOn != "" || got.DeferOnCreated != "" || got.DeferOnSeen {
		t.Errorf("record = %+v, want the event set and the link dropped", got)
	}
	if since, _ := strconv.ParseInt(got.DeferEventSince, 10, 64); since < before {
		t.Errorf("since = %q, want now", got.DeferEventSince)
	}
}

// Re-entering the event a sleeper already waits on keeps its set-time, so an
// emit since then is not lost; a different event gets a fresh one.
func TestRewriteSleeperKeepsSinceOfSameEvent(t *testing.T) {
	dir := useSleepDir(t)
	m := swSleeperModel()
	rec := m.sleepers["nap"]
	rec.DeferReason, rec.DeferEvent, rec.DeferEventSince = "@beejax-roll", "beejax-roll", "1000"
	m.sleepers["nap"] = rec
	if err := writeSleepRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	if err := m.rewriteSleeper("nap", "@beejax-roll then clean up"); err != nil {
		t.Fatal(err)
	}
	if got, _ := readSleepRecord(dir, "nap"); got.DeferEvent != "beejax-roll" || got.DeferEventSince != "1000" {
		t.Errorf("same event: record event %q since %q, want since 1000 kept", got.DeferEvent, got.DeferEventSince)
	}
	if err := m.rewriteSleeper("nap", "@other-roll"); err != nil {
		t.Fatal(err)
	}
	if got, _ := readSleepRecord(dir, "nap"); got.DeferEvent != "other-roll" || got.DeferEventSince == "1000" {
		t.Errorf("new event: record event %q since %q, want a fresh since", got.DeferEvent, got.DeferEventSince)
	}
}
