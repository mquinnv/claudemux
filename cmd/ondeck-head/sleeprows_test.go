package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func testSleepRecord(name, id string) sleepRecord {
	r := sleepRecord{SleptAt: time.Now().Add(-3 * time.Hour).Unix(), Created: 1700000000,
		Color: "ff8800", Emoji: "🦊", Model: "claude-opus-4-7", Summary: "waiting on the API review", Context: 42}
	r.SessionName = name
	r.SessionID = id
	r.LaunchDir = "/Users/x/Projects/widget/.claude/worktrees/feature"
	r.Topic = "api review"
	r.Deferred = true
	r.DeferReason = "Ana's review"
	r.Account = "ameriglide"
	return r
}

func TestSleeperSessionIsDeferred(t *testing.T) {
	r := testSleepRecord("nap", "sid-1")
	r.DeferWait = true
	r.Parent = "boss"
	s := sleeperSession(r)
	if s.Name != "nap" || !s.Deferred || !s.DeferWait || !s.Sleeping {
		t.Fatalf("sleeperSession = %+v, want deferred, waiting, sleeping nap", s)
	}
	if s.SleptAt != r.SleptAt || s.Created != r.Created || s.Parent != "boss" {
		t.Errorf("stamps/parent not carried: %+v", s)
	}
	if s.DeferReason != "Ana's review" || s.Topic != "api review" || s.Summary != r.Summary ||
		s.Model != r.Model || s.Color != r.Color || s.Emoji != r.Emoji || s.Context != 42 || s.Account != "ameriglide" {
		t.Errorf("display fields not carried: %+v", s)
	}
	if s.Project != "widget" {
		t.Errorf("Project = %q, want widget", s.Project)
	}
	if s.State != "" || s.ClaudePane != "" || s.HeadPane != "" {
		t.Errorf("a sleeper has no state or panes: %+v", s)
	}
	if g := swGroupOf(s); g != swGroupDeferred {
		t.Errorf("swGroupOf = %v, want deferred", g)
	}
	// Even a sleeper whose record somehow carries a waiting-looking state is
	// never conducted to.
	s.State = "Idle"
	snap := swSnapshot{Sessions: []swSession{s}}
	if q := snap.waitingQueue(nil, time.Now()); len(q) != 0 {
		t.Errorf("waitingQueue = %v, want the sleeper excluded", q)
	}
}

func liveSnap(sessions ...swSession) swSnapshot {
	return swSnapshot{Sessions: swArrangeFamilies(sessions), Lobby: "switchboard"}
}

func TestMergeSleepersStale(t *testing.T) {
	snap := liveSnap(swSession{Name: "nap", State: "Idle"})
	out, stale, coll := mergeSleepers(snap, []sleepRecord{testSleepRecord("nap", "sid-1")}, map[string]string{"nap": "sid-1"})
	if !reflect.DeepEqual(stale, []string{"nap"}) {
		t.Errorf("stale = %v, want [nap]", stale)
	}
	if len(coll) != 0 {
		t.Errorf("collisions = %v, want none", coll)
	}
	if len(out.Sessions) != 1 || out.Sessions[0].Sleeping {
		t.Errorf("sessions = %+v, want only the live nap", out.Sessions)
	}
}

func TestMergeSleepersCollision(t *testing.T) {
	snap := liveSnap(swSession{Name: "nap", State: "Idle"}, swSession{Name: "other", State: "Idle"})
	recs := []sleepRecord{testSleepRecord("nap", "sid-1"), testSleepRecord("other", "sid-2")}
	// nap's live claude is someone else; other's id is unknown (no pane map).
	out, stale, coll := mergeSleepers(snap, recs, map[string]string{"nap": "sid-9"})
	if len(stale) != 0 {
		t.Errorf("stale = %v, want none", stale)
	}
	if !reflect.DeepEqual(coll, []string{"nap", "other"}) {
		t.Errorf("collisions = %v, want [nap other]", coll)
	}
	for _, s := range out.Sessions {
		if s.Sleeping {
			t.Errorf("a colliding record must be hidden, got row %+v", s)
		}
	}
	if len(out.Sessions) != 2 {
		t.Errorf("len(sessions) = %d, want the 2 live ones", len(out.Sessions))
	}
}

func TestMergeSleepersAppendsAndArranges(t *testing.T) {
	snap := liveSnap(
		swSession{Name: "boss", State: "Thinking", Created: 1600000000},
		swSession{Name: "busy", State: "Thinking", Created: 1600000001},
	)
	child := testSleepRecord("kid", "sid-3")
	child.Parent = "boss"
	loner := testSleepRecord("alone", "sid-4")
	out, stale, coll := mergeSleepers(snap, []sleepRecord{child, loner}, map[string]string{"boss": "b", "busy": "c"})
	if len(stale) != 0 || len(coll) != 0 {
		t.Fatalf("stale=%v coll=%v, want none", stale, coll)
	}
	var names []string
	for _, s := range out.Sessions {
		names = append(names, s.Name)
	}
	// kid is drawn under its live parent, up in the active block; the lone
	// sleeper sinks to the deferred block.
	if want := []string{"boss", "kid", "busy", "alone"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("order = %v, want %v", names, want)
	}
	kid := out.Sessions[1]
	if kid.ParentLink != "boss" || kid.Depth != 1 {
		t.Errorf("kid: ParentLink=%q Depth=%d, want boss/1", kid.ParentLink, kid.Depth)
	}
	if !out.Sessions[3].Sleeping || out.Sessions[3].FamilyGroup != swGroupDeferred {
		t.Errorf("alone = %+v, want a sleeping row in the deferred group", out.Sessions[3])
	}
	// The input snapshot is not modified.
	if len(snap.Sessions) != 2 {
		t.Errorf("input snapshot changed: %v", snap.Sessions)
	}
}

func TestDeferBadgeSleep(t *testing.T) {
	cases := []struct {
		sess swSession
		want string
	}{
		{swSession{Deferred: true}, "  DEFER "},
		{swSession{Deferred: true, DeferWait: true}, "  WAIT "},
		{swSession{Deferred: true, DeferWait: true, Sleeping: true}, "  SLEEP "},
		{swSession{Deferred: true, Sleeping: true}, "  SLEEP "},
	}
	for _, c := range cases {
		if got := ansi.Strip(swDeferBadgeText(c.sess)); got != c.want {
			t.Errorf("swDeferBadgeText(%+v) = %q, want %q", c.sess, got, c.want)
		}
	}
	if lipgloss.Width(swDeferBadgeText(swSession{Sleeping: true})) > lipgloss.Width(swDeferBadgeText(swSession{})) {
		t.Error("SLEEP must not be wider than DEFER, which the topic reserve measures")
	}
}

func TestSleepingRowStateText(t *testing.T) {
	now := time.Now()
	s := sleeperSession(testSleepRecord("nap", "sid-1"))
	s.SleptAt = now.Add(-3 * time.Hour).Unix()
	text, _ := swRowState(s, now, false)
	if got := strings.TrimSpace(text); !strings.HasPrefix(got, "asleep 3h") {
		t.Errorf("state = %q, want asleep 3h…", got)
	}
	if w := lipgloss.Width(text); w > swStateColW {
		t.Errorf("state %q is %d cells, over the %d-cell column", text, w, swStateColW)
	}

	m := swTestModel()
	m.width = 140 // room for the badge past the topic column's minimum
	m.snap.Sessions = append(m.snap.Sessions, s)
	m.snap.Sessions = swArrangeFamilies(m.snap.Sessions)
	view := ansi.Strip(m.View())
	for _, want := range []string{"asleep 3h", "SLEEP"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
}

func TestSleepingRowPreviewShowsSummaryAndBlocker(t *testing.T) {
	m := swPreviewModel()
	m.snap.Sessions = []swSession{sleeperSession(testSleepRecord("nap", "sid-1"))}
	m.sel = 0
	if cmd := m.previewCmd(); cmd != nil {
		t.Error("a sleeper has no pane to capture")
	}
	view := ansi.Strip(m.View())
	if strings.Contains(view, "no claude pane") {
		t.Errorf("a sleeper's preview must not say 'no claude pane':\n%s", view)
	}
	// The detail line also carries both, so look inside the box's own lines.
	box := view[strings.LastIndex(view, "┌"):]
	for _, want := range []string{"waiting on the API review", "Ana's review"} {
		if !strings.Contains(box, want) {
			t.Errorf("preview box missing %q:\n%s", want, box)
		}
	}
}

func TestStatusLineNamesCollision(t *testing.T) {
	m := swTestModel()
	m.sleepCollisions = []string{"x"}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "x: asleep under a name now in use") {
		t.Errorf("status line missing the collision:\n%s", view)
	}
}

func TestStatusLineCountsSleepersAsDeferred(t *testing.T) {
	s := snapAt("switchboard", sleeperSession(testSleepRecord("nap", "sid-1")))
	var c conductor
	if got := c.statusLine(s, time.Now()); !strings.Contains(got, "1 deferred") {
		t.Errorf("statusLine = %q, want the sleeper counted as deferred", got)
	}
}

func TestSnapshotMsgMergesSleepers(t *testing.T) {
	dir := t.TempDir()
	old := sleepDirFn
	sleepDirFn = func() string { return dir }
	defer func() { sleepDirFn = old }()
	stale := testSleepRecord("api", "sid-api")
	if err := writeSleepRecord(dir, stale); err != nil {
		t.Fatal(err)
	}
	reconciled := recordReconciles(t)
	m := swTestModel()
	snap := m.snap
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), snap: snap,
		sleepers: []sleepRecord{stale, testSleepRecord("nap", "sid-1"), testSleepRecord("web", "sid-w")},
		liveIDs:  map[string]string{"api": "sid-api", "web": "someone-else"}})
	got := next.(swModel)
	if _, ok := got.snap.session("nap"); !ok {
		t.Error("the sleeper nap must be listed")
	}
	if _, ok := got.sleepers["nap"]; !ok || len(got.sleepers) != 1 {
		t.Errorf("m.sleepers = %v, want just nap", got.sleepers)
	}
	if !reflect.DeepEqual(got.sleepCollisions, []string{"web"}) {
		t.Errorf("sleepCollisions = %v, want [web]", got.sleepCollisions)
	}
	// The stale record for api is retired by the reconcile (sleepwatch.go),
	// which relinks its waiters before it deletes it.
	if len(*reconciled) != 1 || (*reconciled)[0].SessionName != "api" {
		t.Errorf("reconciles = %+v, want the stale api record", *reconciled)
	}
}

func sleepKeyMsg(k string) tea.KeyMsg {
	if k == "enter" {
		return tea.KeyMsg{Type: tea.KeyEnter}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}

func TestSleepingRowKeysAreNoOps(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions = []swSession{sleeperSession(testSleepRecord("nap", "sid-1"))}
	m.sel = 0
	for _, k := range []string{"d", "D", "p", "enter"} {
		next, cmd := m.Update(sleepKeyMsg(k))
		got := next.(swModel)
		if cmd != nil || got.deferring || got.snap.Sessions[0].Priority {
			t.Errorf("%s on a sleeping row: cmd=%v deferring=%v priority=%v, want a no-op",
				k, cmd != nil, got.deferring, got.snap.Sessions[0].Priority)
		}
	}
	// Find, then enter: the query matches the sleeper, but there is no tmux
	// session to switch to ("nap:" could prefix-match a live "nap-v2").
	f := m
	f.startFind()
	f.findInput = "nap"
	next, cmd := f.Update(sleepKeyMsg("enter"))
	if cmd != nil {
		t.Errorf("find-enter on a sleeping row must not switch the client")
	}
	if next.(swModel).finding {
		t.Errorf("find-enter must still close the prompt")
	}
	if argvs := swFleetRestartArgs([]swSession{{Name: "nap", Sleeping: true, HeadPane: "%3"}}); len(argvs) != 0 {
		t.Errorf("fleet restart must skip sleepers, got %v", argvs)
	}
}

func TestSleepingRowStateFitsColumn(t *testing.T) {
	now := time.Now()
	for _, age := range []time.Duration{90 * time.Second, 3 * time.Hour, 99 * time.Hour, 100 * time.Hour, 60 * 24 * time.Hour, 5000 * 24 * time.Hour} {
		s := swSession{Name: "nap", Deferred: true, Sleeping: true, SleptAt: now.Add(-age).Unix()}
		text, _ := swRowState(s, now, false)
		if w := lipgloss.Width(text); w > swStateColW {
			t.Errorf("age %v: state %q is %d cells, over the %d-cell column", age, text, w, swStateColW)
		}
	}
	s := swSession{Sleeping: true, SleptAt: now.Add(-60 * 24 * time.Hour).Unix()}
	if text, _ := swRowState(s, now, false); !strings.Contains(text, "asleep 60d") {
		t.Errorf("60-day sleep = %q, want asleep 60d", text)
	}
}

// The record's own parent stamp wins over the by-name fill, so a parent name
// now held by a stranger does not adopt the sleeper.
func TestMergeSleepersUsesRecordParentCreated(t *testing.T) {
	snap := liveSnap(swSession{Name: "boss", State: "Thinking", Created: 1600000099})
	kid := testSleepRecord("kid", "sid-3")
	kid.Parent = "boss"
	kid.ParentCreated = 1600000000 // the original boss, long gone
	out, _, _ := mergeSleepers(snap, []sleepRecord{kid}, nil)
	k, ok := out.session("kid")
	if !ok || k.ParentLink != "" || k.From != "boss" {
		t.Errorf("kid = %+v, want an orphan from boss (stamp mismatch)", k)
	}
	kid.ParentCreated = 1600000099
	out, _, _ = mergeSleepers(snap, []sleepRecord{kid}, nil)
	if k, _ := out.session("kid"); k.ParentLink != "boss" {
		t.Errorf("kid.ParentLink = %q, want boss when the stamp matches", k.ParentLink)
	}
}

// A record whose sleep is still in flight (written, kill not landed) is
// hidden, not deleted: deleting it would lose the session once the kill lands.
func TestMergeSleepersMidSleepIsNotStale(t *testing.T) {
	now := time.Now()
	r := testSleepRecord("nap", "sid-1")
	r.SleptAt = now.Add(-2 * time.Second).Unix()
	snap := liveSnap(swSession{Name: "nap", State: "Idle"})
	out, stale, coll := mergeSleepersAt(snap, []sleepRecord{r}, map[string]string{"nap": "sid-1"}, now)
	if len(stale) != 0 || len(coll) != 0 {
		t.Errorf("stale=%v coll=%v, want neither inside the grace", stale, coll)
	}
	if len(out.Sessions) != 1 || out.Sessions[0].Sleeping {
		t.Errorf("sessions = %+v, want only the live nap", out.Sessions)
	}
}
