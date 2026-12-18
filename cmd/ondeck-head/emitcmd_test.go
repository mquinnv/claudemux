package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitTmux fakes `tmux list-sessions` for the waiter lookup.
func waitTmux(rows string) tmuxRunner {
	return func(args ...string) (string, error) {
		if args[0] == "list-sessions" {
			return rows, nil
		}
		return "", nil
	}
}

func TestEmitAppendsAndReports(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.log")
	var out, errb bytes.Buffer
	tm := waitTmux("bjx\twait\tbeejax-roll\nother\twait\telse\nplain\t\t\n")
	rc := runEmit([]string{"beejax-roll"}, &out, &errb, log, func() time.Time { return fixedNow }, tm, t.TempDir())
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errb.String())
	}
	if got := strings.TrimSpace(out.String()); got != "emitted @beejax-roll; releasing: bjx" {
		t.Errorf("stdout = %q", got)
	}
	m, _ := readEventLog(log)
	if e, ok := m["beejax-roll"]; !ok || e.At != fixedNow.UnixMilli() {
		t.Errorf("log = %+v", m)
	}
}

func TestEmitNoWaitersAndNote(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.log")
	var out, errb bytes.Buffer
	rc := runEmit([]string{"roll", "--note", "v42"}, &out, &errb, log, func() time.Time { return fixedNow }, waitTmux(""), t.TempDir())
	if rc != 0 || strings.TrimSpace(out.String()) != "emitted @roll" {
		t.Fatalf("rc=%d out=%q err=%q", rc, out.String(), errb.String())
	}
	if m, _ := readEventLog(log); m["roll"].Note != "v42" {
		t.Errorf("note = %q", m["roll"].Note)
	}
}

func TestEmitInvalidName(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.log")
	var out, errb bytes.Buffer
	if rc := runEmit([]string{"Bad"}, &out, &errb, log, time.Now, waitTmux(""), t.TempDir()); rc != 2 {
		t.Errorf("rc=%d", rc)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("log written for an invalid name")
	}
}

func TestEmitNoArgsListsEvents(t *testing.T) {
	var out, errb bytes.Buffer
	tm := waitTmux("bjx\twait\tbeejax-roll\n")
	rc := runEmit(nil, &out, &errb, filepath.Join(t.TempDir(), "events.log"), time.Now, tm, t.TempDir())
	if rc != 2 || !strings.Contains(out.String(), "@beejax-roll") || !strings.Contains(errb.String(), "usage") {
		t.Errorf("rc=%d out=%q err=%q", rc, out.String(), errb.String())
	}
}

func TestEventsListing(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "events.log")
	if err := appendEvent(log, "a", "", fixedNow.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	sleepDir := filepath.Join(dir, "sleeping")
	if err := writeSleepRecord(sleepDir, sleepRecord{sessionRecord: sessionRecord{
		SessionName: "napper", SessionID: "id1", DeferEvent: "b"}}); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if rc := runEvents(&out, &errb, log, waitTmux("s1\twait\ta\n"), sleepDir, fixedNow); rc != 0 {
		t.Fatalf("rc=%d err=%s", rc, errb.String())
	}
	for _, w := range []string{"@a\t3h ago\ts1\n", "@b\tnever\tnapper\n"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("output lacks %q:\n%s", w, out.String())
		}
	}
}

func TestEventsTmuxFailureListsLogged(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.log")
	if err := appendEvent(log, "a", "", fixedNow.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	tm := func(args ...string) (string, error) { return "", os.ErrInvalid }
	if rc := runEvents(&out, &errb, log, tm, t.TempDir(), fixedNow); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	if !strings.Contains(out.String(), "@a\t2m ago\t-") || errb.Len() == 0 {
		t.Errorf("out=%q err=%q", out.String(), errb.String())
	}
}

// Flags may come before the name: `ondeck emit --note x beejax-roll`.
func TestEmitNameAfterFlags(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.log")
	var out, errb bytes.Buffer
	rc := runEmit([]string{"--note", "rolled 1a2b", "beejax-roll"}, &out, &errb, log, func() time.Time { return fixedNow }, waitTmux(""), t.TempDir())
	if rc != 0 || strings.TrimSpace(out.String()) != "emitted @beejax-roll" {
		t.Fatalf("rc=%d out=%q err=%q", rc, out.String(), errb.String())
	}
	if m, _ := readEventLog(log); m["beejax-roll"].Note != "rolled 1a2b" {
		t.Errorf("log = %+v", m)
	}
	// Two names are still a usage error, whichever side of the flags.
	out.Reset()
	if rc := runEmit([]string{"a", "--note", "x", "b"}, &out, &errb, log, time.Now, waitTmux(""), t.TempDir()); rc != 2 {
		t.Errorf("two names: rc=%d", rc)
	}
}

// A live session and a sleep record hidden behind it under the same name are
// one waiter, listed once.
func TestEmitWaitersListedOnce(t *testing.T) {
	dir := t.TempDir()
	sleepDir := filepath.Join(dir, "sleeping")
	if err := writeSleepRecord(sleepDir, sleepRecord{sessionRecord: sessionRecord{
		SessionName: "bjx", SessionID: "id1", DeferEvent: "beejax-roll"}}); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	tm := waitTmux("bjx\twait\tbeejax-roll\n")
	if rc := runEmit([]string{"beejax-roll"}, &out, &errb, filepath.Join(dir, "events.log"), func() time.Time { return fixedNow }, tm, sleepDir); rc != 0 {
		t.Fatalf("rc=%d err=%q", rc, errb.String())
	}
	if got := strings.TrimSpace(out.String()); got != "emitted @beejax-roll; releasing: bjx" {
		t.Errorf("stdout = %q", got)
	}
}

// The usage line states the whole name rule, as the README does.
func TestEmitUsageStatesNameRule(t *testing.T) {
	var out, errb bytes.Buffer
	runEmit([]string{"Bad"}, &out, &errb, filepath.Join(t.TempDir(), "events.log"), time.Now, waitTmux(""), t.TempDir())
	if want := "lowercase letter or digit first, then lowercase letters, digits, . _ -, at most 64 characters"; !strings.Contains(errb.String(), want) {
		t.Errorf("usage = %q, want it to contain %q", errb.String(), want)
	}
}
