package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestSwitcherEventsFrom(t *testing.T) {
	// name, last-attached, conduct, prefix, prefix2, defer mark, defer event
	last := strings.Join([]string{
		"web\t10\tc\tC-b\tNone\t1\tbeejax-roll",
		"api\t11\tc\tC-b\tNone\t1\tbeejax-roll",
		"docs\t12\tc\tC-b\tNone\t\tstale-event", // mark cleared: not waiting
		"ops\t13\tc\tC-b\tNone\twait\tci-green",
		"old\t14", // a listing from before the defer fields
	}, "\n")
	recs := []sleepRecord{{sessionRecord: sessionRecord{SessionName: "zzz", DeferEvent: "ci-green"}}}
	logged := map[string]eventEntry{"beejax-roll": {}, "aaa-logged": {}, "stale-event": {}}
	got := switcherEventsFrom(last, recs, logged)
	want := []swEvent{
		{"beejax-roll", []string{"api", "web"}},
		{"ci-green", []string{"ops", "zzz"}},
		{"aaa-logged", nil},
		{"stale-event", nil},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events\n got %+v\nwant %+v", got, want)
	}
}

func TestSwitcherEventQuery(t *testing.T) {
	for _, c := range []struct {
		q, rest string
		ok      bool
	}{
		{"@", "", true},
		{"@bee", "bee", true},
		{"emit", "", true},
		{"em", "", true},
		{"e", "", false},
		{"event", "", true},
		{"events ci", "ci", true},
		{"emit @ci", "ci", true},
		{"Emit Bee", "bee", true},
		{"emitter", "", false},
		{"new", "", false},
	} {
		rest, ok := switcherEventQuery(c.q)
		if rest != c.rest || ok != c.ok {
			t.Errorf("%q: (%q, %v), want (%q, %v)", c.q, rest, ok, c.rest, c.ok)
		}
	}
}

func testEventSwitcher() switcherModel {
	m := newTestSwitcher(swRows("c", "a"), "c", nil)
	m.events = []swEvent{
		{"beejax-roll", []string{"api", "web"}},
		{"ci-green", []string{"ops"}},
		{"aaa-logged", nil},
	}
	return m
}

func actionTitles(m switcherModel) []string {
	var out []string
	for _, it := range m.items() {
		if it.isAction {
			out = append(out, it.title())
		}
	}
	return out
}

func TestSwitcherEventRows(t *testing.T) {
	// "emit" lists every known event, waited-on first, ahead of other actions.
	m := switcherType(testEventSwitcher(), "emit")
	got := actionTitles(m)
	if len(got) < 3 || !reflect.DeepEqual(got[:3], []string{"Emit @beejax-roll", "Emit @ci-green", "Emit @aaa-logged"}) {
		t.Errorf("emit: %v", got)
	}
	if selectedTitle(m) != "Emit @beejax-roll" {
		t.Errorf("emit: selected %q", selectedTitle(m))
	}
	// The hint says who is released.
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "releases api, web") || !strings.Contains(view, "no one waiting") {
		t.Errorf("view lacks hints:\n%s", view)
	}
	// @ narrows by name. A prefix of a known name is still a name of its
	// own, so it is offered as new too, after the known match, which keeps
	// the cursor.
	m = switcherType(testEventSwitcher(), "@ci")
	if got := actionTitles(m); !reflect.DeepEqual(got, []string{"Emit @ci-green", "Emit @ci (new)"}) || selectedTitle(m) != "Emit @ci-green" {
		t.Errorf("@ci: %v selected %q", got, selectedTitle(m))
	}
	// A known name exactly has no (new) row.
	m = switcherType(testEventSwitcher(), "@ci-green")
	if got := actionTitles(m); !reflect.DeepEqual(got, []string{"Emit @ci-green"}) {
		t.Errorf("@ci-green: %v", got)
	}
	// An unknown valid name is offered as new; an invalid one is not.
	m = switcherType(testEventSwitcher(), "@deploy-done")
	if got := actionTitles(m); !reflect.DeepEqual(got, []string{"Emit @deploy-done (new)"}) {
		t.Errorf("@deploy-done: %v", got)
	}
	m = switcherType(testEventSwitcher(), "@Bad!")
	for _, a := range actionTitles(m) {
		if strings.Contains(a, "(new)") {
			t.Errorf("@Bad!: offered %q", a)
		}
	}
	// No event rows without the trigger.
	m = switcherType(testEventSwitcher(), "beejax")
	for _, a := range actionTitles(m) {
		if strings.HasPrefix(a, "Emit") {
			t.Errorf("beejax: offered %q", a)
		}
	}
}

func TestSwitcherEmitRuns(t *testing.T) {
	var got []string
	m := testEventSwitcher()
	m.emitFn = func(name string) error { got = append(got, name); return nil }
	m = switcherType(m, "@dep")
	m = switcherType(m, "loy")
	_, cmd := swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !isQuit(cmd) || !reflect.DeepEqual(got, []string{"deploy"}) {
		t.Errorf("emit new: calls %v quit %v", got, isQuit(cmd))
	}
	// A failed emit stays open and says why.
	m = testEventSwitcher()
	m.emitFn = func(string) error { return errors.New("log is read-only") }
	m = switcherType(m, "@ci")
	m, cmd = swKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if isQuit(cmd) || !strings.Contains(m.View(), "log is read-only") {
		t.Errorf("failed emit: quit %v view %q", isQuit(cmd), ansi.Strip(m.View()))
	}
}

// emitEvent is the command's own path: it appends and names the waiters.
func TestEmitEventShared(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "events.log")
	tm := func(args ...string) (string, error) { return "web\t1\tci-green\napi\t\tci-green\n", nil }
	now := time.UnixMilli(1_800_000_000_000)
	released, listErr, err := emitEvent(log, "ci-green", "", now, tm, t.TempDir())
	if err != nil || listErr != nil || !reflect.DeepEqual(released, []string{"web"}) {
		t.Fatalf("released %v listErr %v err %v", released, listErr, err)
	}
	if got, _ := readEventLog(log); got["ci-green"].At != now.UnixMilli() {
		t.Errorf("log %+v", got)
	}
	// A failed append is the error; nothing is listed.
	if _, _, err := emitEvent(filepath.Join(dir, "nope", "\x00"), "x", "", now, tm, ""); err == nil {
		t.Error("want an append error")
	}
	_ = os.Remove(log)
}
