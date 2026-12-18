package main

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func writeFileForTest(path string) error {
	return os.WriteFile(path, []byte("x"), 0o644)
}

func TestSleepRecordForPrefersPaneID(t *testing.T) {
	hb := sessionRecord{SessionName: "x", SessionID: "old", Topic: "t"}
	got := sleepRecordFor(hb, swSession{Name: "x"}, "new", "", deferLink{}, deferEvent{}, false, time.Unix(100, 0))
	if got.SessionID != "new" {
		t.Errorf("SessionID = %q, want the pane id", got.SessionID)
	}
	got = sleepRecordFor(hb, swSession{Name: "x"}, "", "", deferLink{}, deferEvent{}, false, time.Unix(100, 0))
	if got.SessionID != "old" {
		t.Errorf("SessionID = %q, want the heartbeat id when the pane has none", got.SessionID)
	}
	if got.Topic != "t" {
		t.Errorf("Topic = %q, want it copied from the heartbeat", got.Topic)
	}
}

func TestSleepRecordForCarriesLink(t *testing.T) {
	sess := swSession{Name: "me", Created: 55, Color: "aabbcc", Emoji: "E", Model: "opus", Summary: "sum", Context: 42, ParentCreated: 44}
	got := sleepRecordFor(sessionRecord{SessionID: "id"}, sess, "", " waiting on ci ", deferLink{On: "ci", Created: "77"}, deferEvent{}, true, time.Unix(1234, 0))
	if got.ParentCreated != 44 {
		t.Errorf("ParentCreated = %d, want the lobby row's 44", got.ParentCreated)
	}
	if !got.Deferred || !got.DeferWait {
		t.Errorf("Deferred/DeferWait = %v/%v, want true/true", got.Deferred, got.DeferWait)
	}
	if got.DeferReason != sanitizeDeferReason(" waiting on ci ") {
		t.Errorf("DeferReason = %q", got.DeferReason)
	}
	if got.DeferOn != "ci" || got.DeferOnCreated != "77" {
		t.Errorf("link = %q/%q, want ci/77", got.DeferOn, got.DeferOnCreated)
	}
	if got.SessionName != "me" || got.Created != 55 || got.SleptAt != 1234 {
		t.Errorf("name/created/sleptAt = %q/%d/%d", got.SessionName, got.Created, got.SleptAt)
	}
	if got.Color != "aabbcc" || got.Emoji != "E" || got.Model != "opus" || got.Summary != "sum" || got.Context != 42 {
		t.Errorf("display fields not carried: %+v", got)
	}
}

func TestSleepCmdWriteFailureKillsNothing(t *testing.T) {
	// A regular file where the directory should be makes MkdirAll fail.
	blocker := t.TempDir() + "/file"
	if err := writeFileForTest(blocker); err != nil {
		t.Fatal(err)
	}
	oldDir, oldKill := sleepDirFn, sleepKill
	defer func() { sleepDirFn, sleepKill = oldDir, oldKill }()
	sleepDirFn = func() string { return blocker + "/sub" }
	killed := false
	sleepKill = func(string) tea.Cmd { killed = true; return func() tea.Msg { return nil } }

	msg := sleepCmd(sleepRecord{sessionRecord: sessionRecord{SessionName: "s", SessionID: "i"}}, "%1")()
	f, ok := msg.(sleepFailedMsg)
	if !ok || f.name != "s" || f.err == nil {
		t.Fatalf("msg = %#v, want sleepFailedMsg with an error", msg)
	}
	if killed {
		t.Error("the session was killed after a failed write")
	}
}

func TestSleepCmdWritesRemovesKills(t *testing.T) {
	sleepDir, hbDir := t.TempDir(), t.TempDir()
	oldDir, oldHB, oldKill := sleepDirFn, heartbeatDirFn, sleepKill
	defer func() { sleepDirFn, heartbeatDirFn, sleepKill = oldDir, oldHB, oldKill }()
	sleepDirFn = func() string { return sleepDir }
	heartbeatDirFn = func() string { return hbDir }
	var killedPane string
	sleepKill = func(p string) tea.Cmd { killedPane = p; return func() tea.Msg { return nil } }

	hb := sessionRecord{SessionName: "s", SessionID: "i"}
	if err := writeSessionRecord(hbDir, hb); err != nil {
		t.Fatal(err)
	}
	msg := sleepCmd(sleepRecord{sessionRecord: hb}, "%9")()
	if s, ok := msg.(sleptMsg); !ok || s.name != "s" {
		t.Fatalf("msg = %#v, want sleptMsg", msg)
	}
	if got := readSleepRecords(sleepDir); len(got) != 1 || got[0].SessionName != "s" {
		t.Errorf("sleep records = %+v", got)
	}
	if got := readSessionRecords(hbDir); len(got) != 0 {
		t.Errorf("heartbeat record survived: %+v", got)
	}
	if killedPane != "%9" {
		t.Errorf("killed pane = %q, want %%9", killedPane)
	}
}

func TestMergeSleepTmux(t *testing.T) {
	hb := sessionRecord{Account: "head-acct"}
	r, created, parentCreated, ok := mergeSleepTmux(hb, "sess\t/work/dir\tparent\tacct\t1733000000\t1732000000\n")
	if !ok || r.SessionName != "sess" || r.LaunchDir != "/work/dir" || r.Parent != "parent" || r.Account != "acct" || created != 1733000000 || parentCreated != 1732000000 {
		t.Errorf("got %+v created %d parentCreated %d ok %v", r, created, parentCreated, ok)
	}
	// No account or parent set in tmux: the head's own account survives and
	// the parent stamp is 0.
	r, created, parentCreated, ok = mergeSleepTmux(hb, "sess\t/work/dir\t\t\t1733000000\t\n")
	if !ok || r.Account != "head-acct" || created != 1733000000 || parentCreated != 0 {
		t.Errorf("empty account: got %+v created %d parentCreated %d ok %v", r, created, parentCreated, ok)
	}
	if _, _, _, ok := mergeSleepTmux(hb, "garbage"); ok {
		t.Error("garbage must not parse")
	}
	if _, _, _, ok := mergeSleepTmux(hb, "sess\t1733000000"); ok {
		t.Error("a line missing the leading fields must not parse")
	}
}

func TestSleepSessionCmdNoRecord(t *testing.T) {
	oldHB := heartbeatDirFn
	defer func() { heartbeatDirFn = oldHB }()
	heartbeatDirFn = func() string { return t.TempDir() }
	msg := sleepSessionCmd(swSession{Name: "nobody"}, "", deferLink{}, deferEvent{}, false)()
	f, ok := msg.(sleepFailedMsg)
	if !ok || !strings.Contains(f.err.Error(), "no session record yet") {
		t.Fatalf("msg = %#v, want the no-record failure", msg)
	}
}

func TestSleepRecordForEvent(t *testing.T) {
	ev := deferEvent{Name: "beejax-roll", Since: "1700000000000"}
	hb := sessionRecord{SessionID: "id", DeferEvent: "old", DeferEventSince: "1", DeferOn: "ci"}
	got := sleepRecordFor(hb, swSession{Name: "x"}, "", "@beejax-roll", deferLink{}, ev, false, time.Unix(100, 0))
	if got.DeferEvent != "beejax-roll" || got.DeferEventSince != "1700000000000" || got.DeferOn != "" {
		t.Errorf("event record = %+v", got)
	}
	// A zero ev clears what the heartbeat carried, as a link does.
	got = sleepRecordFor(hb, swSession{Name: "x"}, "", "waiting", deferLink{}, deferEvent{}, false, time.Unix(100, 0))
	if got.DeferEvent != "" || got.DeferEventSince != "" {
		t.Errorf("zero ev left %q/%q", got.DeferEvent, got.DeferEventSince)
	}
}
