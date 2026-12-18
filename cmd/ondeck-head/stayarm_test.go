package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

var armT0 = time.Unix(1_800_000_000, 0)

func promptAt(text string, at time.Time) Event {
	return Event{Type: "user", UserText: text, Timestamp: at.UTC().Format(time.RFC3339Nano)}
}

func TestStayArmRecordRoundTrip(t *testing.T) {
	for _, a := range []stayArm{
		{armedAt: armT0, session: "web"},
		{armedAt: armT0, boundAt: armT0.Add(time.Second), session: "web"},
	} {
		got, ok := parseStayArm(a.String())
		if !ok || got != a {
			t.Errorf("%q: %+v %v", a.String(), got, ok)
		}
	}
	for _, bad := range []string{"", "armed", "armed x web", "bound 1 web", "armed 0 web", "other 1 web"} {
		if _, ok := parseStayArm(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestStayArmPath(t *testing.T) {
	if got := stayArmPath("/d", "%12"); got != filepath.Join("/d", "12") {
		t.Errorf("got %q", got)
	}
	for _, bad := range []string{"", "12", "%", "%../x", "%1/2"} {
		if got := stayArmPath("/d", bad); got != "" {
			t.Errorf("%q: %q", bad, got)
		}
	}
	if stayArmPath("", "%1") != "" {
		t.Error("no dir, no path")
	}
}

// One-shot: the first prompt after the arm binds it and stays; the next
// prompt ends it.
func TestSettleStayArmOneShot(t *testing.T) {
	arm := stayArm{armedAt: armT0, session: "web"}
	before := promptAt("earlier", armT0.Add(-time.Second))
	events := []Event{before}
	// No prompt yet: still waiting, nothing to write.
	if next, changed := settleStayArm(arm, events, "web", armT0.Add(time.Minute)); changed || next != arm {
		t.Fatalf("waiting: %+v %v", next, changed)
	}
	if stayArmHolds(arm, events) {
		t.Error("an unbound arm holds no turn")
	}
	// The prompt after it binds the arm, and the turn stays.
	p1 := armT0.Add(2 * time.Second)
	events = append(events, promptAt("go on", p1))
	next, changed := settleStayArm(arm, events, "web", armT0.Add(time.Minute))
	if !changed || !next.boundAt.Equal(p1.UTC()) {
		t.Fatalf("bind: %+v %v", next, changed)
	}
	if !stayArmHolds(next, events) {
		t.Error("the bound prompt's turn must stay")
	}
	// Binding again is idempotent (the file may still say armed).
	if again, _ := settleStayArm(arm, events, "web", armT0.Add(time.Minute)); again != next {
		t.Errorf("rebind %+v, want %+v", again, next)
	}
	// Re-settling the bound arm on the same events keeps it.
	if kept, changed := settleStayArm(next, events, "web", armT0.Add(time.Hour)); changed || kept != next {
		t.Errorf("bound kept: %+v %v", kept, changed)
	}
	// The next prompt is not a stay turn, and the record is done.
	events = append(events, promptAt("and then", p1.Add(time.Minute)))
	if stayArmHolds(next, events) {
		t.Error("the following prompt must not stay")
	}
	if done, changed := settleStayArm(next, events, "web", armT0.Add(time.Hour)); !changed || done != (stayArm{}) {
		t.Errorf("done: %+v %v", done, changed)
	}
}

func TestSettleStayArmTTLAndSession(t *testing.T) {
	arm := stayArm{armedAt: armT0, session: "web"}
	if next, changed := settleStayArm(arm, nil, "web", armT0.Add(stayArmTTL)); !changed || next != (stayArm{}) {
		t.Errorf("expired: %+v %v", next, changed)
	}
	if arm.waiting(armT0.Add(stayArmTTL)) || !arm.waiting(armT0.Add(stayArmTTL-time.Second)) {
		t.Error("waiting must end at the TTL")
	}
	// Another session's record (a pane id reused by another server) is not
	// this head's: ignored, and not written.
	if next, changed := settleStayArm(arm, []Event{promptAt("x", armT0.Add(time.Second))}, "api", armT0); changed || next != (stayArm{}) {
		t.Errorf("foreign: %+v %v", next, changed)
	}
}

// A `!` command after the bound prompt decides its own turn, as it does for
// #stay; the arm does not hold it.
func TestStayArmBangDecides(t *testing.T) {
	p1 := armT0.Add(time.Second)
	bound := stayArm{armedAt: armT0, boundAt: p1, session: "web"}
	events := []Event{promptAt("go", p1), {Type: "user", UserText: bangInputPrefix + "ls"}}
	if stayArmHolds(bound, events) {
		t.Error("a newer ! command decides the turn")
	}
}

// The head folds a bound arm into turnStays and publishes it with the busy
// state from the same poll, and writes the binding back.
func TestHeadPublishesArmedStayWithState(t *testing.T) {
	dir := t.TempDir()
	old := stayArmDirFn
	stayArmDirFn = func() string { return dir }
	t.Cleanup(func() { stayArmDirFn = old })
	m := teardownTestModel()
	m.selfPane, m.sessionName = "%41", "web"
	path := stayArmPath(dir, "%41")
	now := time.Now()
	arm := stayArm{armedAt: now.Add(-time.Minute), session: "web"}
	if err := writeStayArm(path, arm); err != nil {
		t.Fatal(err)
	}
	if got := conductChipFor(conductPublishValue("conducting", now), now, false, readStayArm(path).waiting(now)); got == "" || !containsPlain(got, "#stay next") {
		t.Errorf("armed chip %q", got)
	}
	ev := Event{Type: "user", UserText: "keep going", Timestamp: now.Add(-time.Second).UTC().Format(time.RFC3339Nano)}
	// The returned cmds are not run: they would publish to a pane on
	// whatever tmux server the suite runs under.
	next, _ := m.Update(dataMsg{time: now, newEvents: []Event{ev}, stayArm: readStayArm(path), stayArmRead: true})
	m = next.(model)
	if !m.turnStays || !m.publishedStay {
		t.Fatalf("turnStays %v publishedStay %v, want the stay published with this poll's state", m.turnStays, m.publishedStay)
	}
	if m.stayArm.boundAt.IsZero() {
		t.Fatalf("arm not bound: %+v", m.stayArm)
	}
	// The write-back the poll queues, run on its own.
	stayArmSettleCmd(path, arm, m.stayArm)()
	if got := readStayArm(path); !got.same(m.stayArm) {
		t.Errorf("record %+v, want %+v", got, m.stayArm)
	}
}

func containsPlain(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

func TestReplaceStayArmSparesNewerArm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "7")
	old := stayArm{armedAt: armT0, session: "web"}
	newer := stayArm{armedAt: armT0.Add(time.Hour), session: "web"}
	if err := writeStayArm(path, newer); err != nil {
		t.Fatal(err)
	}
	if err := replaceStayArm(path, old, stayArm{}); err != nil {
		t.Fatal(err)
	}
	if got := readStayArm(path); got != newer {
		t.Errorf("newer arm lost: %+v", got)
	}
	if err := replaceStayArm(path, newer, stayArm{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("record not removed")
	}
}

func TestSwitcherStayArmAndArmedList(t *testing.T) {
	dir := t.TempDir()
	old := stayArmDirFn
	stayArmDirFn = func() string { return dir }
	t.Cleanup(func() { stayArmDirFn = old })
	if err := switcherStayArm("%5", "web", true); err != nil {
		t.Fatal(err)
	}
	if got := readStayArmed(dir, time.Now()); !got["%5"] || len(got) != 1 {
		t.Errorf("armed %v", got)
	}
	if err := switcherStayArm("%5", "web", false); err != nil {
		t.Fatal(err)
	}
	if got := readStayArmed(dir, time.Now()); len(got) != 0 {
		t.Errorf("after cancel %v", got)
	}
	if err := switcherStayArm("", "web", true); err == nil {
		t.Error("no pane must fail")
	}
}

func TestSwitcherStayAction(t *testing.T) {
	rows := swRows("c", "a")
	rows[0].HeadPane, rows[1].HeadPane = "%1", "%2"
	m := newTestSwitcher(rows, "c", nil)
	type call struct {
		pane, name string
		arm        bool
	}
	var calls []call
	m.stayFn = func(p, n string, arm bool) error { calls = append(calls, call{p, n, arm}); return nil }
	got := switcherType(m, "stay")
	if selectedTitle(got) != "Stay here for the next prompt" {
		t.Fatalf("selected %q (%v)", selectedTitle(got), itemTitles(got))
	}
	_, cmd := swKey(got, tea.KeyMsg{Type: tea.KeyEnter})
	if !isQuit(cmd) || len(calls) != 1 || calls[0] != (call{"%1", "c", true}) {
		t.Errorf("arm: %+v", calls)
	}
	// Armed: the action cancels.
	calls = nil
	m.stayArmed = map[string]bool{"%1": true}
	got = switcherType(m, "stay")
	if selectedTitle(got) != "Cancel stay" {
		t.Fatalf("armed: selected %q", selectedTitle(got))
	}
	swKey(got, tea.KeyMsg{Type: tea.KeyEnter})
	if len(calls) != 1 || calls[0] != (call{"%1", "c", false}) {
		t.Errorf("cancel: %+v", calls)
	}
	// Not offered on the lobby, or a session with no status pane.
	for _, cur := range []string{swLobbySession, "x"} {
		r := swRows("x", "a")
		m := newTestSwitcher(r, cur, nil)
		for _, a := range m.actions() {
			if a.kind == swActStay {
				t.Errorf("cur %q: offered %q", cur, a.label)
			}
		}
	}
}
