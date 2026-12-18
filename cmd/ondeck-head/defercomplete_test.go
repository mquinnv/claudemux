package main

import (
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func completeRows() []fleetRow {
	return []fleetRow{
		{Name: "phenix", Created: "100"},
		{Name: "phenix-2", Created: "200"},
		{Name: "remix", Created: "300"},
	}
}

func TestDeferCandidatesChildrenFirst(t *testing.T) {
	rows := []fleetRow{
		{Name: "phenix"},
		{Name: "beejax"},
		{Name: "beejax-platform", Parent: "beejax"},
		{Name: "remix"},
	}
	got := deferCandidates("beejax", rows, nil)
	want := []string{"beejax-platform", "phenix", "remix"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("deferCandidates = %v, want %v", got, want)
	}
}

func TestDeferCompleterPrefix(t *testing.T) {
	cands := []string{"phenix", "phenix-2", "remix"}
	var c deferCompleter
	in := c.next("ph", cands, +1)
	if in != "phenix" {
		t.Fatalf("first tab = %q, want phenix", in)
	}
	if in = c.next(in, cands, +1); in != "phenix-2" {
		t.Fatalf("second tab = %q, want phenix-2", in)
	}
	if in = c.next(in, cands, +1); in != "phenix" {
		t.Fatalf("third tab = %q, want a wrap to phenix", in)
	}
	var back deferCompleter
	if got := back.next("ph", cands, -1); got != "phenix-2" {
		t.Errorf("shift+tab from the start = %q, want phenix-2", got)
	}
}

func TestDeferCompleterCaseInsensitive(t *testing.T) {
	var c deferCompleter
	if got := c.next("PH", []string{"phenix", "remix"}, +1); got != "phenix" {
		t.Errorf("tab on PH = %q, want phenix", got)
	}
}

func TestDeferCompleterEmpty(t *testing.T) {
	cands := []string{"phenix", "phenix-2", "remix"}
	var c deferCompleter
	in := ""
	for i, want := range append(cands, cands[0]) {
		if in = c.next(in, cands, +1); in != want {
			t.Fatalf("tab %d = %q, want %q", i+1, in, want)
		}
	}
}

func TestDeferCompleterNoMatch(t *testing.T) {
	cands := []string{"phenix", "remix"}
	var c deferCompleter
	if got := c.next("zz", cands, +1); got != "zz" {
		t.Fatalf("tab on zz = %q, want zz unchanged", got)
	}
	if got := c.next("ph", cands, +1); got != "phenix" {
		t.Errorf("tab on ph after a miss = %q, want phenix (the miss must not start a cycle)", got)
	}
}

func TestDeferCompleterResetOnEdit(t *testing.T) {
	cands := []string{"phenix", "phenix-2", "remix"}
	var c deferCompleter
	in := c.next("ph", cands, +1)
	c.reset()
	if in = c.next(in, cands, +1); in != "phenix" {
		t.Fatalf("tab after reset = %q, want phenix (base is now phenix)", in)
	}
	if in = c.next(in, cands, +1); in != "phenix-2" {
		t.Errorf("second tab after reset = %q, want phenix-2", in)
	}
}

func TestDeferLinkForExact(t *testing.T) {
	rows := completeRows()
	if got, want := deferLinkFor("phenix", "beejax", rows), (deferLink{On: "phenix", Created: "100"}); got != want {
		t.Errorf("deferLinkFor(phenix) = %+v, want %+v", got, want)
	}
	for _, in := range []string{"phenix-2: note", "Phenix", "beejax", "gone"} {
		self := "beejax"
		rs := append(rows, fleetRow{Name: "beejax", Created: "400"})
		if got := deferLinkFor(in, self, rs); got != (deferLink{}) {
			t.Errorf("deferLinkFor(%q) = %+v, want no link", in, got)
		}
	}
	if got := deferLinkFor("remix", "beejax", []fleetRow{{Name: "remix", Created: "0"}}); got != (deferLink{}) {
		t.Errorf("deferLinkFor with an unknown creation stamp = %+v, want no link", got)
	}
}

func TestDeferPromptTextLinked(t *testing.T) {
	if got := deferPromptText("phenix", true); !strings.Contains(got, "↳ links") {
		t.Errorf("deferPromptText(linked) = %q, want the link marker", got)
	}
	if got := deferPromptText("phenix", false); strings.Contains(got, "↳ links") {
		t.Errorf("deferPromptText(unlinked) = %q, want no link marker", got)
	}
}

func TestFleetFromSnapshot(t *testing.T) {
	got := fleetFromSnapshot([]swSession{
		{Name: "a", Created: 42, State: "Idle", Deferred: true, Parent: "p"},
		{Name: "b"},
	})
	want := []fleetRow{
		{Name: "a", Created: "42", State: "Idle", Deferred: true, Parent: "p"},
		{Name: "b", Created: "0"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fleetFromSnapshot = %+v, want %+v", got, want)
	}
	if deferCandidates("x", got, nil)[1] != "b" {
		t.Error("a row with no creation stamp must still be offered")
	}
}

// A fresh defer always writes the "1" mark, linked or not.
func TestDeferSubmitCmdFresh(t *testing.T) {
	writes := captureDeferWrites(t)
	rows := completeRows()
	got := runDeferCmd(t, writes, deferSubmitCmd("%1", "", "phenix ", "beejax", rows, time.Now(), deferEvent{}))
	want := deferLinkedArgs("%1", deferOnValue, "phenix ", deferLink{On: "phenix", Created: "100"})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fresh linked = %v, want %v", got, want)
	}
	got = runDeferCmd(t, writes, deferSubmitCmd("%1", "", "CI", "beejax", rows, time.Now(), deferEvent{}))
	if want := deferLinkedArgs("%1", deferOnValue, "CI", deferLink{}); !reflect.DeepEqual(got, want) {
		t.Errorf("fresh free text = %v, want %v", got, want)
	}
}

// Editing a defer's blocker to free text touches the reason alone; editing it
// to a session's exact name relinks and keeps the mark's value.
func TestDeferSubmitCmdEdit(t *testing.T) {
	writes := captureDeferWrites(t)
	rows := completeRows()
	got := runDeferCmd(t, writes, deferSubmitCmd("%1", deferWaitValue, "waiting on phenix-2: ship it", "beejax", rows, time.Now(), deferEvent{}))
	if want := append(deferReasonArgs("%1", "waiting on phenix-2: ship it"), unsetEventArgs("%1")...); !reflect.DeepEqual(got, want) {
		t.Errorf("edit to free text = %v, want %v", got, want)
	}
	for _, o := range []string{deferOption, deferOnOption, deferOnCreatedOption, deferOnSeenOption} {
		if _, set, unset := argvSets(got, o); set || unset {
			t.Errorf("free-text edit touched %s: %v", o, got)
		}
	}
	got = runDeferCmd(t, writes, deferSubmitCmd("%1", deferWaitValue, "phenix-2", "beejax", rows, time.Now(), deferEvent{}))
	want := deferLinkedArgs("%1", deferWaitValue, "phenix-2", deferLink{On: "phenix-2", Created: "200"})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("edit to a session = %v, want %v", got, want)
	}
}

// captureDeferWrites swaps the defer tmux runner for one that records argv,
// so a test can run the cmd a prompt returned and see the write it makes.
func captureDeferWrites(t *testing.T) *[][]string {
	t.Helper()
	var got [][]string
	prev := deferTmuxRun
	deferTmuxRun = func(args []string) { got = append(got, args) }
	t.Cleanup(func() { deferTmuxRun = prev })
	return &got
}

// runDeferCmd runs cmd and returns the one tmux write it made.
func runDeferCmd(t *testing.T, writes *[][]string, cmd tea.Cmd) []string {
	t.Helper()
	if cmd == nil {
		t.Fatal("no cmd, want a defer write")
	}
	*writes = nil
	cmd()
	if len(*writes) != 1 {
		t.Fatalf("writes = %v, want exactly one", *writes)
	}
	return (*writes)[0]
}

// headCompleteModel is a head whose fleet is completeRows, each publishing a
// ondeck state as a real session's head does, plus its own session.
func headCompleteModel(mark deferMark) model {
	var fleet []fleetRow
	for _, r := range append(completeRows(), fleetRow{Name: "beejax", Created: "50"}) {
		r.State = "Idle"
		fleet = append(fleet, r)
	}
	return model{ready: true, width: 500, height: 4, selfPane: "%1", deferMark: mark,
		sessionName: "beejax", fleetOK: true, fleet: fleet}
}

// The head offers and links only what the lobby lists: sessions that publish
// an ondeck state. The lobby's own session and plain tmux sessions publish
// none.
func TestHeadDeferPromptClaudemuxSessionsOnly(t *testing.T) {
	writes := captureDeferWrites(t)
	hm := headCompleteModel(deferMark{})
	hm.fleet = append(hm.fleet,
		fleetRow{Name: "claudemux", Created: "10"},
		fleetRow{Name: "phlog", Created: "20"})
	var m tea.Model = hm
	for _, k := range []tea.KeyMsg{keyRunes("d"), keyRunes("phl"), keyTab} {
		m, _ = m.Update(k)
	}
	if got := m.(model).deferInput; got != "phl" {
		t.Fatalf("tab on a plain tmux session's prefix = %q, want phl untouched", got)
	}
	var seen []string
	m, _ = m.Update(keyBack)
	m, _ = m.Update(keyBack)
	m, _ = m.Update(keyBack)
	for range 5 {
		m, _ = m.Update(keyTab)
		seen = append(seen, m.(model).deferInput)
	}
	for _, s := range seen {
		if s == "claudemux" || s == "phlog" {
			t.Errorf("tab on an empty line offered %q; cycle = %v", s, seen)
		}
	}
	m = hm
	for _, k := range []tea.KeyMsg{keyRunes("d"), keyRunes("phlog")} {
		m, _ = m.Update(k)
	}
	if line := ansi.Strip(m.(model).deferChipText()); strings.Contains(line, "↳ links") {
		t.Errorf("prompt = %q, want no link marker for a non-claudemux session", line)
	}
	_, cmd := m.Update(keyEnter)
	if got, want := runDeferCmd(t, writes, cmd), deferLinkedArgs("%1", deferOnValue, "phlog", deferLink{}); !reflect.DeepEqual(got, want) {
		t.Errorf("enter wrote %v, want the plain defer %v", got, want)
	}
}

var (
	keyTab      = tea.KeyMsg{Type: tea.KeyTab}
	keyShiftTab = tea.KeyMsg{Type: tea.KeyShiftTab}
	keyBack     = tea.KeyMsg{Type: tea.KeyBackspace}
	keyEnter    = tea.KeyMsg{Type: tea.KeyEnter}
)

func TestHeadDeferPromptTabCompletes(t *testing.T) {
	writes := captureDeferWrites(t)
	var m tea.Model = headCompleteModel(deferMark{})
	for _, k := range []tea.KeyMsg{keyRunes("d"), keyRunes("ph"), keyTab} {
		m, _ = m.Update(k)
	}
	if got := m.(model).deferInput; got != "phenix" {
		t.Fatalf("after tab deferInput = %q, want phenix", got)
	}
	if line := ansi.Strip(m.(model).deferChipText()); !strings.Contains(line, "phenix▌ ↳ links") {
		t.Errorf("prompt = %q, want the link marker for an exact name", line)
	}
	m, _ = m.Update(keyTab)
	if got := m.(model).deferInput; got != "phenix-2" {
		t.Fatalf("second tab = %q, want phenix-2", got)
	}
	// An edit resets the cycle: tab now completes from "phenix-", not onward
	// from phenix-2 (which would wrap to phenix).
	m, _ = m.Update(keyBack)
	m, _ = m.Update(keyTab)
	if got := m.(model).deferInput; got != "phenix-2" {
		t.Fatalf("tab after an edit = %q, want phenix-2 (cycle restarted from phenix-)", got)
	}
	m, _ = m.Update(keyShiftTab)
	m, _ = m.Update(keyBack)
	m, _ = m.Update(keyBack)
	if got := m.(model).deferInput; got != "phenix" {
		t.Fatalf("deferInput = %q, want phenix", got)
	}
	m, cmd := m.Update(keyEnter)
	got := runDeferCmd(t, writes, cmd)
	want := deferLinkedArgs("%1", deferOnValue, "phenix", deferLink{On: "phenix", Created: "100"})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("enter wrote %v, want %v", got, want)
	}
	if reason, link, _ := deferSubmit("phenix", "beejax", m.(model).fleet, time.Now()); reason != "phenix" || link.On != "phenix" {
		t.Errorf("deferSubmit = %q %+v, want phenix's link", reason, link)
	}
}

// Without its own session name or a good listing the head cannot tell itself
// from a candidate: Tab does nothing and enter makes a plain defer.
func TestHeadDeferPromptNoScope(t *testing.T) {
	writes := captureDeferWrites(t)
	for _, mut := range []func(*model){
		func(m *model) { m.sessionName = "" },
		func(m *model) { m.fleetOK = false },
	} {
		hm := headCompleteModel(deferMark{})
		mut(&hm)
		var m tea.Model = hm
		for _, k := range []tea.KeyMsg{keyRunes("d"), keyRunes("phenix"), keyTab} {
			m, _ = m.Update(k)
		}
		if got := m.(model).deferInput; got != "phenix" {
			t.Fatalf("deferInput = %q, want phenix untouched by tab", got)
		}
		_, cmd := m.Update(keyEnter)
		if got, want := runDeferCmd(t, writes, cmd), deferLinkedArgs("%1", deferOnValue, "phenix", deferLink{}); !reflect.DeepEqual(got, want) {
			t.Errorf("enter wrote %v, want the plain defer %v", got, want)
		}
	}
}

// D on a deferred session: free text rewrites the reason alone; a session's
// exact name relinks with the mark's own value.
func TestHeadDeferEditKeepsMarkAndLink(t *testing.T) {
	writes := captureDeferWrites(t)
	mark := deferMark{Raw: deferWaitValue, Reason: "waiting on phenix: goal", Link: deferLink{"phenix", "100"}, Seen: true}
	var m tea.Model = headCompleteModel(mark)
	m, _ = m.Update(keyRunes("D"))
	m, _ = m.Update(keyRunes("!"))
	_, cmd := m.Update(keyEnter)
	if got, want := runDeferCmd(t, writes, cmd), append(deferReasonArgs("%1", "waiting on phenix: goal!"), unsetEventArgs("%1")...); !reflect.DeepEqual(got, want) {
		t.Errorf("free-text edit wrote %v, want %v", got, want)
	}

	m = headCompleteModel(mark)
	m, _ = m.Update(keyRunes("D"))
	hm := m.(model)
	hm.deferInput = "remix"
	_, cmd = hm.Update(keyEnter)
	want := deferLinkedArgs("%1", deferWaitValue, "remix", deferLink{"remix", "300"})
	if got := runDeferCmd(t, writes, cmd); !reflect.DeepEqual(got, want) {
		t.Errorf("relink wrote %v, want %v", got, want)
	}
}

func lobbyCompleteModel() swModel {
	m := swTestModel()
	for i := range m.snap.Sessions {
		m.snap.Sessions[i].Created = int64(100 * (i + 1))
	}
	m.snap.Sessions[2].Parent = "web"
	m.sel = 1
	return m
}

func TestLobbyDeferPromptTabCompletes(t *testing.T) {
	writes := captureDeferWrites(t)
	var m tea.Model = lobbyCompleteModel()
	m, _ = m.Update(keyRunes("d"))
	var seen []string
	for i := 0; i < 3; i++ {
		m, _ = m.Update(keyTab)
		seen = append(seen, m.(swModel).deferInput)
	}
	if want := []string{"scratch", "api", "scratch"}; !reflect.DeepEqual(seen, want) {
		t.Fatalf("tab cycle = %v, want %v (child first, web itself never)", seen, want)
	}
	m, _ = m.Update(keyTab)
	if view := ansi.Strip(m.View()); !strings.Contains(view, "◆ blocker: api▌ ↳ links") {
		t.Errorf("status line missing the link marker:\n%s", view)
	}
	_, cmd := m.Update(keyEnter)
	want := deferLinkedArgs("web:", deferOnValue, "api", deferLink{"api", "100"})
	if got := runDeferCmd(t, writes, cmd); !reflect.DeepEqual(got, want) {
		t.Errorf("enter wrote %v, want %v", got, want)
	}
}

func TestLobbyDeferEditKeepsMarkAndLink(t *testing.T) {
	writes := captureDeferWrites(t)
	base := lobbyCompleteModel()
	base.snap.Sessions[1].Deferred = true
	base.snap.Sessions[1].DeferWait = true
	base.snap.Sessions[1].DeferReason = "waiting on api: goal"

	var m tea.Model = base
	m, _ = m.Update(keyRunes("D"))
	m, _ = m.Update(keyRunes("!"))
	_, cmd := m.Update(keyEnter)
	if got, want := runDeferCmd(t, writes, cmd), append(deferReasonArgs("web:", "waiting on api: goal!"), unsetEventArgs("web:")...); !reflect.DeepEqual(got, want) {
		t.Errorf("free-text edit wrote %v, want %v", got, want)
	}

	m, _ = tea.Model(base).Update(keyRunes("D"))
	sm := m.(swModel)
	sm.deferInput = "api"
	_, cmd = sm.Update(keyEnter)
	want := deferLinkedArgs("web:", deferWaitValue, "api", deferLink{"api", "100"})
	if got := runDeferCmd(t, writes, cmd); !reflect.DeepEqual(got, want) {
		t.Errorf("relink wrote %v, want %v", got, want)
	}
}

func TestDeferCandidatesEvents(t *testing.T) {
	got := deferCandidates("beejax", completeRows(), []string{"beejax-roll"})
	want := []string{"phenix", "phenix-2", "remix", "@beejax-roll"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("deferCandidates = %v, want %v", got, want)
	}
	var c deferCompleter
	if in := c.next("@b", got, +1); in != "@beejax-roll" {
		t.Errorf("tab on @b = %q, want @beejax-roll", in)
	}
}

func TestDeferSubmitEvent(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	reason, link, ev := deferSubmit("@beejax-roll clean flags", "beejax", completeRows(), now)
	if reason != "@beejax-roll clean flags" || link != (deferLink{}) ||
		ev != (deferEvent{Name: "beejax-roll", Since: "1700000000000"}) {
		t.Errorf("got %q %+v %+v", reason, link, ev)
	}
	if reason, _, ev := deferSubmit("@beejax-roll", "beejax", completeRows(), now); reason != "@beejax-roll" || !ev.set() {
		t.Errorf("bare event = %q %+v", reason, ev)
	}
	if _, _, ev := deferSubmit("beejax-roll", "beejax", completeRows(), now); ev.set() {
		t.Errorf("no @ gave event %+v", ev)
	}
}

func TestDeferSubmitCmdEvent(t *testing.T) {
	writes := captureDeferWrites(t)
	got := strings.Join(runDeferCmd(t, writes, deferSubmitCmd("%1", "", "@beejax-roll", "beejax", completeRows(), time.Now(), deferEvent{})), " ")
	if !strings.Contains(got, "@claudemux_defer_event beejax-roll") || !strings.Contains(got, "@claudemux_defer 1") {
		t.Errorf("new event defer = %q", got)
	}
	got = strings.Join(runDeferCmd(t, writes, deferSubmitCmd("%1", deferWaitValue, "@beejax-roll", "beejax", completeRows(), time.Now(), deferEvent{})), " ")
	if !strings.Contains(got, "@claudemux_defer "+deferWaitValue) {
		t.Errorf("edit keeps value: %q", got)
	}
}

func TestDeferSubmitCmdEditDropsEvent(t *testing.T) {
	writes := captureDeferWrites(t)
	got := strings.Join(runDeferCmd(t, writes, deferSubmitCmd("%1", deferOnValue, "waiting on Ana", "beejax", completeRows(), time.Now(), deferEvent{})), " ")
	if !strings.Contains(got, "-u @claudemux_defer_event") {
		t.Errorf("argv %q does not unset the event", got)
	}
	if strings.Contains(got, "-u @claudemux_defer_on ") {
		t.Errorf("argv %q unsets the session link", got)
	}
}

// The new-event hint shows in the chip slot, ahead of the chip, even after a
// poll reads the new mark, for a new defer and a D edit alike; the next key
// acknowledges it.
func TestHeadDeferNewEventNote(t *testing.T) {
	captureDeferWrites(t)
	logPath := filepath.Join(t.TempDir(), "events.jsonl")
	since := strconv.FormatInt(time.Now().UnixMilli(), 10)
	poll := func(m tea.Model, mark deferMark) tea.Model {
		next, _ := m.Update(deferPoll(time.Now(), mark, m.(model).fleet, true))
		return next
	}
	cases := []struct {
		name  string
		start deferMark
		keys  []tea.KeyMsg
		ev    string
	}{
		{"d", deferMark{}, []tea.KeyMsg{keyRunes("d"), keyRunes("@fresh-one"), keyEnter}, "fresh-one"},
		{"D", deferMark{Raw: deferOnValue},
			[]tea.KeyMsg{keyRunes("D"), keyRunes("@fresh-two"), keyEnter}, "fresh-two"},
	}
	for _, c := range cases {
		hm := headCompleteModel(c.start)
		hm.events = newEventLogReader(logPath)
		var m tea.Model = hm
		for _, k := range c.keys {
			m, _ = m.Update(k)
		}
		m = poll(m, deferMark{Raw: deferOnValue, Reason: "@" + c.ev, Event: deferEvent{Name: c.ev, Since: since}})
		m = poll(m, deferMark{Raw: deferOnValue, Reason: "@" + c.ev, Event: deferEvent{Name: c.ev, Since: since}})
		if got := ansi.Strip(m.(model).deferChipText()); got != newEventHint(c.ev) {
			t.Errorf("%s: chip after polls = %q, want the new-event hint", c.name, got)
		}
		m, _ = m.Update(keyRunes("?"))
		m, _ = m.Update(keyRunes("?"))
		if got := ansi.Strip(m.(model).deferChipText()); got != "⧗ @"+c.ev {
			t.Errorf("%s: chip after a key = %q, want the event chip", c.name, got)
		}
	}
}

func TestLobbyDeferNewEventNote(t *testing.T) {
	captureDeferWrites(t)
	m := lobbyCompleteModel()
	m.events = newEventLogReader(t.TempDir() + "/events.jsonl")
	var tm tea.Model = m
	for _, k := range []tea.KeyMsg{keyRunes("d"), keyRunes("@new-name"), keyEnter} {
		tm, _ = tm.Update(k)
	}
	if got := tm.(swModel).undeferNote; got != newEventHint("new-name") {
		t.Errorf("note = %q, want %q", got, newEventHint("new-name"))
	}
}

func TestLobbyDeferTabCompletesEvent(t *testing.T) {
	captureDeferWrites(t)
	path := t.TempDir() + "/events.jsonl"
	if err := appendEvent(path, "beejax-roll", "", time.UnixMilli(5000)); err != nil {
		t.Fatal(err)
	}
	m := lobbyCompleteModel()
	m.events = newEventLogReader(path)
	var tm tea.Model = m
	for _, k := range []tea.KeyMsg{keyRunes("d"), keyRunes("@b"), keyTab} {
		tm, _ = tm.Update(k)
	}
	if got := tm.(swModel).deferInput; got != "@beejax-roll" {
		t.Errorf("tab on @b = %q, want @beejax-roll", got)
	}
}

// With no self (a head outside a named session) sessions cannot link, so
// none are offered, but events still complete.
func TestDeferCandidatesNoSelfStillOffersEvents(t *testing.T) {
	got := deferCandidates("", completeRows(), []string{"beejax-roll"})
	if want := []string{"@beejax-roll"}; !reflect.DeepEqual(got, want) {
		t.Errorf("deferCandidates = %v, want %v", got, want)
	}
}

// beejaxRollMark is a live defer on @beejax-roll set at 1000.
var beejaxRollMark = deferMark{Raw: deferOnValue, Reason: "@beejax-roll",
	Event: deferEvent{Name: "beejax-roll", Since: "1000"}}

// `D` then enter on an unchanged event defer keeps its set-time: restamping
// would lose an emit that landed but has not been acted on yet. A different
// event gets a fresh one.
func TestHeadDeferEditKeepsEventSince(t *testing.T) {
	writes := captureDeferWrites(t)
	var m tea.Model = headCompleteModel(beejaxRollMark)
	m, _ = m.Update(keyRunes("D"))
	_, cmd := m.Update(keyEnter)
	want := deferEventArgs("%1", deferOnValue, "@beejax-roll", deferEvent{Name: "beejax-roll", Since: "1000"})
	if got := runDeferCmd(t, writes, cmd); !reflect.DeepEqual(got, want) {
		t.Errorf("unchanged resubmit wrote %v, want %v", got, want)
	}
	m, _ = tea.Model(headCompleteModel(beejaxRollMark)).Update(keyRunes("D"))
	hm := m.(model)
	hm.deferInput = "@other-roll"
	_, cmd = hm.Update(keyEnter)
	if got := strings.Join(runDeferCmd(t, writes, cmd), " "); strings.Contains(got, " 1000") || !strings.Contains(got, "other-roll") {
		t.Errorf("new event wrote %q, want a fresh since", got)
	}
}

// The lobby's `D` reads the live mark off the Update loop for the same rule.
func TestLobbyDeferEditKeepsEventSince(t *testing.T) {
	writes := captureDeferWrites(t)
	old := swReadDeferMark
	swReadDeferMark = func(string) deferMark { return beejaxRollMark }
	defer func() { swReadDeferMark = old }()
	base := lobbyCompleteModel()
	base.snap.Sessions[1].Deferred = true
	base.snap.Sessions[1].DeferReason = "@beejax-roll"

	m, _ := tea.Model(base).Update(keyRunes("D"))
	_, cmd := m.Update(keyEnter)
	want := deferEventArgs("web:", deferOnValue, "@beejax-roll", deferEvent{Name: "beejax-roll", Since: "1000"})
	if got := runDeferCmd(t, writes, cmd); !reflect.DeepEqual(got, want) {
		t.Errorf("unchanged resubmit wrote %v, want %v", got, want)
	}
	m, _ = tea.Model(base).Update(keyRunes("D"))
	sm := m.(swModel)
	sm.deferInput = "@other-roll"
	_, cmd = sm.Update(keyEnter)
	if got := strings.Join(runDeferCmd(t, writes, cmd), " "); strings.Contains(got, " 1000") || !strings.Contains(got, "other-roll") {
		t.Errorf("new event wrote %q, want a fresh since", got)
	}
}

// An emit that lands before any key in the head releases the defer; the chip
// then says the event happened, not the stale "run ondeck emit" hint.
func TestHeadNewEventHintGoesOnRelease(t *testing.T) {
	captureDeferWrites(t)
	logPath := filepath.Join(t.TempDir(), "events.jsonl")
	hm := headCompleteModel(deferMark{})
	hm.deferAutoNudge = true
	hm.events = newEventLogReader(logPath)
	var m tea.Model = hm
	for _, k := range []tea.KeyMsg{keyRunes("d"), keyRunes("@new-ev"), keyEnter} {
		m, _ = m.Update(k)
	}
	now := time.Now()
	mark := deferMark{Raw: deferOnValue, Reason: "@new-ev",
		Event: deferEvent{Name: "new-ev", Since: strconv.FormatInt(now.Add(-time.Second).UnixMilli(), 10)}}
	poll := func(at time.Time, mk deferMark) {
		m, _ = m.Update(deferPoll(at, mk, m.(model).fleet, true))
	}
	poll(now, mark)
	if got := ansi.Strip(m.(model).deferChipText()); got != newEventHint("new-ev") {
		t.Fatalf("before the emit chip = %q, want the hint", got)
	}
	if err := appendEvent(logPath, "new-ev", "", now); err != nil {
		t.Fatal(err)
	}
	poll(now.Add(time.Second), mark)
	poll(now.Add(time.Second+deferGrace), mark)
	poll(now.Add(2*time.Second+deferGrace), deferMark{})
	if got := ansi.Strip(m.(model).deferChipText()); !strings.Contains(got, "@new-ev happened") {
		t.Errorf("after the release chip = %q, want the done note", got)
	}
}
