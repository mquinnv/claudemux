package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestWakeRelinkArgsRewritesWaiters(t *testing.T) {
	rows := []fleetRow{
		{Name: "a", Created: "1"},
		{Name: "b", Created: "2"},
		{Name: "c", Created: "3"},
		{Name: "nap", Created: "900"},
	}
	links := map[string]deferLink{
		"a": {On: "nap", Created: "100"}, // linked to the old stamp: relinked
		"b": {On: "nap", Created: "55"},  // an older nap: left alone
		"c": {On: "other", Created: "100"},
	}
	got := wakeRelinkArgs("nap", "100", "900", rows, links)
	want := [][]string{{
		"set-option", "-t", "a:", deferOnCreatedOption, "900", ";",
		"set-option", "-t", "a:", "-u", deferOnSeenOption}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("wakeRelinkArgs = %q, want %q", got, want)
	}
	if got := wakeRelinkArgs("nap", "100", "", rows, links); got != nil {
		t.Errorf("no new stamp must relink nothing, got %q", got)
	}
}

func TestRelinkSleepRecords(t *testing.T) {
	dir := t.TempDir()
	linked := testSleepRecord("waiter", "sid-w")
	linked.DeferOn, linked.DeferOnCreated, linked.DeferOnSeen = "nap", "100", true
	other := testSleepRecord("other", "sid-o")
	other.DeferOn, other.DeferOnCreated, other.DeferOnSeen = "nap", "55", true
	for _, r := range []sleepRecord{linked, other} {
		if err := writeSleepRecord(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	relinkSleepRecords(dir, "nap", "100", "900")
	for _, r := range readSleepRecords(dir) {
		switch r.SessionName {
		case "waiter":
			if r.DeferOnCreated != "900" || r.DeferOnSeen {
				t.Errorf("waiter = %q/%v, want 900/unseen", r.DeferOnCreated, r.DeferOnSeen)
			}
		case "other":
			if r.DeferOnCreated != "55" || !r.DeferOnSeen {
				t.Errorf("other must be untouched, got %q/%v", r.DeferOnCreated, r.DeferOnSeen)
			}
		}
	}
}

// stubWake swaps every exec wakeCmd makes for a recorder.
type wakeStub struct {
	launched [][]string
	ran      [][]string
	listing  string
	launch   error
	// listFails is how many listings fail before one succeeds; lists
	// counts the listings made.
	listFails, lists int
	// runErr, when set, decides each tmux write's error.
	runErr func(args []string) error
}

func stubWake(t *testing.T, s *wakeStub) {
	t.Helper()
	dir := t.TempDir()
	oldLaunch, oldOut, oldRun, oldDir, oldExists := wakeLaunch, wakeTmuxOut, wakeTmuxRun, sleepDirFn, wakeDirExists
	wakeLaunch = func(args []string) error { s.launched = append(s.launched, args); return s.launch }
	wakeTmuxOut = func(args ...string) (string, error) {
		s.lists++
		if s.lists <= s.listFails {
			return "", errors.New("tmux: server busy")
		}
		return s.listing, nil
	}
	wakeTmuxRun = func(args []string) error {
		s.ran = append(s.ran, args)
		if s.runErr != nil {
			return s.runErr(args)
		}
		return nil
	}
	sleepDirFn = func() string { return dir }
	wakeDirExists = func(string) bool { return true }
	t.Cleanup(func() {
		wakeLaunch, wakeTmuxOut, wakeTmuxRun, sleepDirFn, wakeDirExists = oldLaunch, oldOut, oldRun, oldDir, oldExists
	})
}

// wakeListingLine is one wakeListFormat row.
func wakeListingLine(name, created, raw, on, onCreated string) string {
	return name + "\t" + created + "\tIdle\t" + raw + "\t\t" + raw + "\treason\t" + on + "\t" + onCreated + "\t\t\t\t"
}

func TestWakeCmdRelaunchesMarksAndRelinks(t *testing.T) {
	s := &wakeStub{}
	stubWake(t, s)
	rec := testSleepRecord("nap", "sid-1")
	rec.Created = 100
	rec.DeferOn, rec.DeferOnCreated = "ci", "77"
	if err := writeSleepRecord(sleepDirFn(), rec); err != nil {
		t.Fatal(err)
	}
	s.listing = strings.Join([]string{
		wakeListingLine("nap", "900", "", "", ""),
		wakeListingLine("ci", "77", "", "", ""),
		wakeListingLine("waiter", "5", "1", "nap", "100"),
	}, "\n") + "\n"
	msg := wakeCmd(rec, ClaudeConfig{}, wakeUndefer, "note")().(swWokeMsg)
	if msg.err != nil || msg.name != "nap" || msg.then != wakeUndefer || msg.note != "note" {
		t.Fatalf("msg = %+v", msg)
	}
	if len(s.launched) != 1 || s.launched[0][len(s.launched[0])-1] != rec.LaunchDir {
		t.Fatalf("launched = %q", s.launched)
	}
	if len(s.ran) != 2 {
		t.Fatalf("tmux writes = %q, want the mark and one relink", s.ran)
	}
	mark := s.ran[0]
	if !reflect.DeepEqual(mark, deferLinkedArgs("nap:", deferOnValue, rec.DeferReason, deferLink{On: "ci", Created: "77"})) {
		t.Errorf("mark argv = %q", mark)
	}
	if !reflect.DeepEqual(s.ran[1], wakeRelinkArgs("nap", "100", "900", []fleetRow{{Name: "waiter"}},
		map[string]deferLink{"waiter": {On: "nap", Created: "100"}})[0]) {
		t.Errorf("relink argv = %q", s.ran[1])
	}
	if len(readSleepRecords(sleepDirFn())) != 0 {
		t.Error("the record must be deleted after a wake")
	}
}

func TestWakeCmdBlockerGoneComesBackPlain(t *testing.T) {
	s := &wakeStub{}
	stubWake(t, s)
	rec := testSleepRecord("nap", "sid-1")
	rec.DeferWait = true
	rec.DeferOn, rec.DeferOnCreated = "ci", "77"
	s.listing = wakeListingLine("nap", "900", "", "", "") + "\n" + wakeListingLine("ci", "78", "", "", "") + "\n"
	if msg := wakeCmd(rec, ClaudeConfig{}, wakeSwitch, "")().(swWokeMsg); msg.err != nil {
		t.Fatal(msg.err)
	}
	if want := deferLinkedArgs("nap:", deferWaitValue, rec.DeferReason, deferLink{}); !reflect.DeepEqual(s.ran[0], want) {
		t.Errorf("mark argv = %q, want plain wait %q", s.ran[0], want)
	}
}

func TestWakeCmdLaunchFailureKeepsRecord(t *testing.T) {
	s := &wakeStub{launch: errors.New("no such dir")}
	stubWake(t, s)
	rec := testSleepRecord("nap", "sid-1")
	if err := writeSleepRecord(sleepDirFn(), rec); err != nil {
		t.Fatal(err)
	}
	msg := wakeCmd(rec, ClaudeConfig{}, wakeSwitch, "")().(swWokeMsg)
	if msg.err == nil || !strings.Contains(msg.err.Error(), "no such dir") {
		t.Errorf("err = %v", msg.err)
	}
	if len(s.ran) != 0 {
		t.Errorf("a failed launch must write nothing, got %q", s.ran)
	}
	if len(readSleepRecords(sleepDirFn())) != 1 {
		t.Error("a failed launch must leave the record")
	}
}

func TestWakeRestoresSeenOnlyOnKeptLink(t *testing.T) {
	seenSet := func(argv []string) bool {
		for i := 0; i+4 < len(argv); i++ {
			if argv[i] == "set-option" && argv[i+2] == "nap:" && argv[i+3] == deferOnSeenOption && argv[i+4] == "1" {
				return true
			}
		}
		return false
	}
	cases := []struct {
		name     string
		ciStamp  string
		seen     bool
		wantSeen bool
	}{
		{"kept link, seen", "77", true, true},
		{"kept link, unseen", "77", false, false},
		{"stamp differs, seen", "78", true, false},
		{"blocker gone, seen", "", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &wakeStub{}
			stubWake(t, s)
			rec := testSleepRecord("nap", "sid-1")
			rec.DeferOn, rec.DeferOnCreated, rec.DeferOnSeen = "ci", "77", c.seen
			s.listing = wakeListingLine("nap", "900", "", "", "") + "\n"
			if c.ciStamp != "" {
				s.listing += wakeListingLine("ci", c.ciStamp, "", "", "") + "\n"
			}
			if msg := wakeCmd(rec, ClaudeConfig{}, wakeSwitch, "")().(swWokeMsg); msg.err != nil {
				t.Fatal(msg.err)
			}
			if got := seenSet(s.ran[0]); got != c.wantSeen {
				t.Errorf("seen set = %v, want %v in %q", got, c.wantSeen, s.ran[0])
			}
		})
	}
}

// wakeWaiterFixture is a sleeper nap (stamp 100) with one live waiter and
// one sleeping waiter linked to that stamp.
func wakeWaiterFixture(t *testing.T, s *wakeStub) sleepRecord {
	t.Helper()
	stubWake(t, s)
	rec := testSleepRecord("nap", "sid-1")
	rec.Created = 100
	sleeper := testSleepRecord("dozer", "sid-d")
	sleeper.DeferOn, sleeper.DeferOnCreated = "nap", "100"
	for _, r := range []sleepRecord{rec, sleeper} {
		if err := writeSleepRecord(sleepDirFn(), r); err != nil {
			t.Fatal(err)
		}
	}
	s.listing = wakeListingLine("nap", "900", "", "", "") + "\n" +
		wakeListingLine("waiter", "5", "1", "nap", "100") + "\n"
	return rec
}

func sleepRecordNamed(name string) (sleepRecord, bool) {
	for _, r := range readSleepRecords(sleepDirFn()) {
		if r.SessionName == name {
			return r, true
		}
	}
	return sleepRecord{}, false
}

func TestWakeMarkFailureStillRelinks(t *testing.T) {
	s := &wakeStub{}
	rec := wakeWaiterFixture(t, s)
	s.runErr = func(args []string) error {
		if len(args) > 3 && args[3] == deferOption {
			return errors.New("mark refused")
		}
		return nil
	}
	msg := wakeCmd(rec, ClaudeConfig{}, wakeSwitch, "")().(swWokeMsg)
	if msg.err == nil || !msg.live || !strings.Contains(msg.err.Error(), "mark refused") {
		t.Errorf("msg = %+v, want a live error naming the mark", msg)
	}
	if len(s.ran) != 2 {
		t.Fatalf("writes = %q, want the mark and the waiter's relink", s.ran)
	}
	if d, ok := sleepRecordNamed("dozer"); !ok || d.DeferOnCreated != "900" {
		t.Errorf("sleeping waiter = %+v, want relinked to 900", d)
	}
	if _, ok := sleepRecordNamed("nap"); ok {
		t.Error("the woken record must be removed")
	}
}

func TestWakeListingRetriedOnce(t *testing.T) {
	s := &wakeStub{listFails: 1}
	rec := wakeWaiterFixture(t, s)
	if msg := wakeCmd(rec, ClaudeConfig{}, wakeSwitch, "")().(swWokeMsg); msg.err != nil {
		t.Fatalf("one failed listing must be retried: %v", msg.err)
	}
	if s.lists != 2 || len(s.ran) != 2 {
		t.Errorf("lists = %d, writes = %q", s.lists, s.ran)
	}
	if _, ok := sleepRecordNamed("nap"); ok {
		t.Error("the woken record must be removed")
	}
}

func TestWakeListingFailureKeepsRecord(t *testing.T) {
	s := &wakeStub{listFails: 2}
	rec := wakeWaiterFixture(t, s)
	msg := wakeCmd(rec, ClaudeConfig{}, wakeSwitch, "")().(swWokeMsg)
	if msg.err == nil || !msg.live {
		t.Errorf("msg = %+v, want a live error", msg)
	}
	// No listing shows the session, so not even the mark is written: "nap:"
	// could resolve by prefix to another session (wakeCmd). The kept record
	// lets the stale reconcile put the mark back later.
	if len(s.ran) != 0 {
		t.Errorf("writes = %q, want none", s.ran)
	}
	if _, ok := sleepRecordNamed("nap"); !ok {
		t.Error("with the new stamp unknown the record must stay, so its waiters hold")
	}
	if d, _ := sleepRecordNamed("dozer"); d.DeferOnCreated != "100" {
		t.Errorf("sleeping waiter = %q, want untouched", d.DeferOnCreated)
	}
}

func TestWakeRelinkFailuresAreCounted(t *testing.T) {
	s := &wakeStub{}
	rec := wakeWaiterFixture(t, s)
	s.runErr = func(args []string) error {
		if len(args) > 3 && args[3] == deferOnCreatedOption {
			return errors.New("gone")
		}
		return nil
	}
	msg := wakeCmd(rec, ClaudeConfig{}, wakeSwitch, "")().(swWokeMsg)
	if msg.err == nil || !msg.live || !strings.Contains(msg.err.Error(), "1 waiter not relinked") {
		t.Errorf("msg = %+v, want a live error counting the waiter", msg)
	}
}

// undeferRecorder swaps swUndeferCmd for a counter.
func undeferRecorder(t *testing.T) *[]string {
	t.Helper()
	var calls []string
	old := swUndeferCmd
	swUndeferCmd = func(target, pane, name, message string) tea.Cmd {
		calls = append(calls, target+"|"+pane+"|"+name+"|"+message)
		return func() tea.Msg { return nil }
	}
	t.Cleanup(func() { swUndeferCmd = old })
	return &calls
}

func wakeSnap(state string) swSnapshot {
	m := swTestModel()
	s := m.snap
	s.Sessions = append(append([]swSession{}, s.Sessions...),
		swSession{Name: "nap", State: state, ClaudePane: "%5", HeadPane: "%6", Deferred: true})
	return s
}

func TestPendingWakeFiresWhenPromptReady(t *testing.T) {
	calls := undeferRecorder(t)
	m := swTestModel()
	m.pendingWake = map[string]pendingWake{"nap": {note: "Blocker cleared: go", since: time.Now()}}
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), snap: wakeSnap("Starting")})
	if len(*calls) != 0 {
		t.Fatalf("a starting session must not be typed into: %q", *calls)
	}
	next, _ = next.(swModel).Update(swSnapshotMsg{at: time.Now(), snap: wakeSnap("Idle")})
	if want := []string{"%6|%5|nap|Blocker cleared: go"}; !reflect.DeepEqual(*calls, want) {
		t.Fatalf("calls = %q, want %q", *calls, want)
	}
	if _, ok := next.(swModel).pendingWake["nap"]; ok {
		t.Error("a fired wake must be dropped")
	}
	next.(swModel).Update(swSnapshotMsg{at: time.Now(), snap: wakeSnap("Idle")})
	if len(*calls) != 1 {
		t.Errorf("fired again: %q", *calls)
	}
}

func TestPendingWakeBlankNoteClearsDefer(t *testing.T) {
	calls := undeferRecorder(t)
	var clears []string
	old := swSetDeferCmd
	swSetDeferCmd = func(target string, on bool, reason string) tea.Cmd {
		if !on {
			clears = append(clears, target)
		}
		return func() tea.Msg { return nil }
	}
	defer func() { swSetDeferCmd = old }()
	m := swTestModel()
	m.pendingWake = map[string]pendingWake{"nap": {since: time.Now()}}
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), snap: wakeSnap("Starting")})
	if len(*calls) != 0 {
		t.Errorf("a blank wake types nothing: %q", *calls)
	}
	if !reflect.DeepEqual(clears, []string{"%6"}) {
		t.Errorf("clears = %q, want one on %%6", clears)
	}
	next.(swModel).Update(swSnapshotMsg{at: time.Now(), snap: wakeSnap("Idle")})
	if len(clears) != 1 {
		t.Errorf("cleared again: %q", clears)
	}
}

func TestPendingWakeTimesOut(t *testing.T) {
	calls := undeferRecorder(t)
	m := swTestModel()
	m.pendingWake = map[string]pendingWake{"nap": {note: "x", since: time.Now().Add(-3 * time.Minute)}}
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), snap: wakeSnap("Starting")})
	got := next.(swModel)
	if _, ok := got.pendingWake["nap"]; ok {
		t.Error("an expired wake must be dropped")
	}
	if len(*calls) != 0 {
		t.Errorf("an expired wake must not fire: %q", *calls)
	}
	if !strings.Contains(got.undeferNote, undeferNotSent) || !strings.Contains(got.undeferNote, "nap") {
		t.Errorf("note = %q, want nap + undeferNotSent", got.undeferNote)
	}
}

// An event-bearing mark in a wake listing leaves ParentCreated and the link
// in their own fields.
func TestParseWakeListingEventMark(t *testing.T) {
	line := "n\t9\tIdle\t\t\t1\t@beejax-roll\tci\t77\t\tbeejax-roll\t1700000000000\t55"
	rows, links := parseWakeListing(line + "\n")
	if len(rows) != 1 || rows[0].ParentCreated != "55" {
		t.Fatalf("rows = %+v", rows)
	}
	if links["n"] != (deferLink{On: "ci", Created: "77"}) {
		t.Errorf("links = %+v", links)
	}
}

func TestRecordMarkArgsEvent(t *testing.T) {
	r := testSleepRecord("nap", "sid-1")
	r.DeferReason, r.DeferEvent, r.DeferEventSince = "@beejax-roll", "beejax-roll", "1700000000000"
	got := recordMarkArgs(r, nil)
	want := deferEventArgs("nap:", deferOnValue, "@beejax-roll", deferEvent{Name: "beejax-roll", Since: "1700000000000"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %q, want %q", got, want)
	}
	j := strings.Join(got, " ")
	for _, w := range []string{"@claudemux_defer_event beejax-roll", "@claudemux_defer_event_since 1700000000000", "-u @claudemux_defer_on "} {
		if !strings.Contains(j, w) {
			t.Errorf("argv %q lacks %q", j, w)
		}
	}
	if strings.Contains(j, "@claudemux_defer_on ") && !strings.Contains(j, "-u @claudemux_defer_on ") {
		t.Errorf("argv %q sets the session link", j)
	}
}
