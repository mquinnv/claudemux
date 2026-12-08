package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The account dialog as Claude Code 2.1.337 draws it, plus the organization
// and "Using" variants the binary's strings allow for. Accounts are redacted.
func TestAccountDialogUp(t *testing.T) {
	for _, name := range []string{"dialog_account.txt", "dialog_account_org.txt", "dialog_account_using.txt"} {
		if !accountDialogUp(readFixture(t, name)) {
			t.Errorf("%s: account dialog not recognised", name)
		}
		if got := quietDialogOn(readFixture(t, name)); got != quietAccountDialog {
			t.Errorf("%s: quietDialogOn = %v, want quietAccountDialog", name, got)
		}
	}
}

func TestAccountDialogUpNegatives(t *testing.T) {
	for _, name := range []string{"dialog_permit_bash.txt", "dialog_permit_subagent.txt", "dialog_plan.txt", "dialog_ask_single.txt"} {
		if accountDialogUp(readFixture(t, name)) {
			t.Errorf("%s: read as the account dialog", name)
		}
	}
	plain := "⏺ Done.\n\n────────────\n❯ \n────────────\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	if accountDialogUp(plain) {
		t.Error("a plain prompt read as the account dialog")
	}
	if got := quietDialogOn(plain); got != quietNoDialog {
		t.Errorf("quietDialogOn(plain) = %v, want none", got)
	}
	if got := quietDialogOn(readFixture(t, "dialog_permit_bash.txt")); got != quietPermissionDialog {
		t.Errorf("quietDialogOn(permit) = %v, want permission", got)
	}

	// The dialog quoted in the conversation, with a prompt under it: the
	// footer is not at the bottom.
	quoted := readFixture(t, "dialog_account.txt") + "\n⏺ That is the account dialog.\n" +
		strings.Repeat("filler line\n", 12) + "────────────\n❯ \n────────────\n"
	if accountDialogUp(quoted) {
		t.Error("a quoted dialog above the prompt read as up")
	}

	// Title and footer without an account row or the Change login choice.
	bare := "  This session belongs to another account\n\n  ❯ Exit\n\n  Enter to confirm · Esc to exit\n"
	if accountDialogUp(bare) {
		t.Error("title and footer alone read as the account dialog")
	}
}

func TestAccountSuspect(t *testing.T) {
	user := Event{Type: "user", Timestamp: "2026-12-04T18:00:00Z", UserText: "<task-notification>…"}
	asst := Event{Type: "assistant", Timestamp: "2026-12-04T17:59:00Z", UserText: "done"}
	enq := Event{Type: "queue-operation", QueueOp: "enqueue", Timestamp: "2026-12-04T19:01:55Z"}
	deq := Event{Type: "queue-operation", QueueOp: "dequeue", Timestamp: "2026-12-04T19:01:56Z"}
	notice := Event{Type: "system", Timestamp: "2026-12-04T18:06:06Z",
		RawLine: `{"type":"system","subtype":"informational","content":"Remote Control disconnected — signed-in claude.ai account or organization changed on this machine — run /remote-control"}`}
	other := Event{Type: "system", Timestamp: "2026-12-04T18:06:06Z", RawLine: `{"type":"system","subtype":"turn_duration"}`}
	compact := Event{Type: "user", IsCompactSummary: true, Timestamp: "2026-12-04T19:00:00Z"}

	tests := []struct {
		name   string
		events []Event
		want   bool
	}{
		{"nothing after the turn", []Event{asst}, false},
		{"trailing enqueue", []Event{asst, enq}, true},
		{"enqueue then dequeue", []Event{asst, enq, deq}, false},
		{"enqueue then remove", []Event{asst, enq, {Type: "queue-operation", QueueOp: "remove"}}, false},
		{"enqueue then popAll", []Event{asst, enq, enq, {Type: "queue-operation", QueueOp: "popAll"}}, false},
		{"two enqueues, one dequeue", []Event{asst, enq, enq, deq}, true},
		{"enqueue answered by a turn", []Event{asst, enq, deq, user}, false},
		{"enqueue before the newest turn", []Event{enq, asst}, false},
		{"account notice", []Event{user, notice}, true},
		{"account notice before the newest turn", []Event{notice, asst}, false},
		{"other system records", []Event{asst, other}, false},
		{"compaction summary is not a turn", []Event{asst, enq, compact}, true},
		{"no turn at all", []Event{enq}, true},
	}
	for _, tt := range tests {
		if got := accountSuspect(tt.events); got != tt.want {
			t.Errorf("%s: accountSuspect = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestQuietOverrideAccountDialog(t *testing.T) {
	w := quietWatch{up: true, dialog: quietAccountDialog, upSince: time.Unix(100, 0)}
	for _, k := range []StateKind{StateTool, StateThinking, StateBackground, StateUnsure, StateIdle} {
		got := quietOverride(State{Kind: k, ToolName: "Bash"}, w)
		if got.Kind != StateBlocked || got.ToolName != blockedAccount || !got.Since.Equal(w.upSince) {
			t.Errorf("%v: override = %+v, want Blocked: account since %v", k, got, w.upSince)
		}
	}
	for _, k := range []StateKind{StateAsking, StateAwaiting, StateWaiting, StateCompacting, StateError} {
		if got := quietOverride(State{Kind: k}, w); got.Kind != k {
			t.Errorf("%v changed to %v", k, got.Kind)
		}
	}
	// A permission dialog still leaves Idle alone: only a busy state can hide one.
	pw := quietWatch{up: true, dialog: quietPermissionDialog, upSince: time.Unix(100, 0)}
	if got := quietOverride(State{Kind: StateIdle}, pw); got.Kind != StateIdle {
		t.Errorf("permission dialog changed Idle to %v", got.Kind)
	}
}

func TestBlockedStatePublishing(t *testing.T) {
	s := State{Kind: StateBlocked, ToolName: blockedAccount}
	if got := s.Label(); got != "Blocked: account" {
		t.Errorf("Label = %q", got)
	}
	v := statePublishValue(s)
	if v != "Blocked:account" {
		t.Fatalf("published %q, want Blocked:account", v)
	}
	if k, ok := publishedStateKind(v); !ok || k != StateBlocked {
		t.Errorf("publishedStateKind(%q) = %v, %v", v, k, ok)
	}
	if !isWaiting(v) {
		t.Error("Blocked is not a waiting state: the conductor would never route the human to it")
	}
	if suggestWaiting(v) {
		t.Error("Blocked would get drafted replies it can never take")
	}
	if !suggestWaiting("Idle") {
		t.Error("suggestWaiting dropped Idle")
	}
	if !teardownAwaitingAnswer(StateBlocked) || teardownGateOpen(StateBlocked, false, false) {
		t.Error("a teardown gate would open over the account dialog")
	}
}

// Thinking for hours on a user record: the quiet watch probes once the
// transcript has been still for quietAfter, the account verdict turns the
// session Blocked, the dialog keeps the fast re-probe, and the answer
// restores the transcript's verdict.
func TestModelAccountDialogBusyPath(t *testing.T) {
	now := time.Now()
	m := teardownTestModel()
	m.claudePane = "%9"
	m.polling = true
	m.allEvents = []Event{{Type: "user", Timestamp: now.Add(-time.Hour).Format(time.RFC3339), UserText: "<task-notification>x</task-notification>"}}
	m.recomputeFromEvents(now)
	if m.state.Kind != StateThinking {
		t.Fatalf("baseline = %v, want Thinking", m.state.Kind)
	}

	next, cmd := m.Update(tickMsg(now))
	m = next.(model)
	if !m.quiet.probing || cmd == nil {
		t.Fatal("a quiet Thinking session was not probed")
	}
	next, _ = m.Update(quietProbeMsg{anchor: m.quiet.anchor, dialog: quietAccountDialog, ok: true})
	m = next.(model)
	m.recomputeFromEvents(now)
	if m.state.Kind != StateBlocked || statePublishValue(m.state) != "Blocked:account" {
		t.Fatalf("state with the dialog up = %+v, want Blocked:account", m.state)
	}
	if m.quiet.interval != quietProbeWhileUp {
		t.Errorf("re-probe interval while up = %v, want %v", m.quiet.interval, quietProbeWhileUp)
	}

	next, _ = m.Update(quietProbeMsg{anchor: m.quiet.anchor, dialog: quietNoDialog, ok: true})
	m = next.(model)
	m.recomputeFromEvents(now)
	if m.state.Kind != StateThinking {
		t.Errorf("state after the dialog was answered = %v, want Thinking", m.state.Kind)
	}
}

// Idle is probed only on the account dialog's transcript trail: a queued
// prompt that was never dequeued.
func TestModelAccountDialogIdlePath(t *testing.T) {
	now := time.Now()
	m := teardownTestModel()
	m.claudePane = "%9"
	m.polling = true
	turn := Event{Type: "assistant", Timestamp: now.Add(-2 * time.Hour).Format(time.RFC3339), UserText: "All done."}
	m.allEvents = []Event{turn}
	m.recomputeFromEvents(now)
	if m.state.Kind != StateIdle {
		t.Fatalf("baseline = %v, want Idle", m.state.Kind)
	}
	next, _ := m.Update(tickMsg(now))
	if next.(model).quiet.probing {
		t.Fatal("probed a plain Idle session")
	}

	m.allEvents = append(m.allEvents, Event{Type: "queue-operation", QueueOp: "enqueue",
		Timestamp: now.Add(-time.Minute).Format(time.RFC3339), QueueText: "<task-notification>x</task-notification>"})
	m.recomputeFromEvents(now)
	if m.state.Kind != StateIdle {
		t.Fatalf("with a stalled queue = %v, want Idle until the pane is read", m.state.Kind)
	}
	next, cmd := m.Update(tickMsg(now))
	m = next.(model)
	if !m.quiet.probing || cmd == nil {
		t.Fatal("an Idle session with a stalled queue was not probed")
	}
	next, _ = m.Update(quietProbeMsg{anchor: m.quiet.anchor, dialog: quietAccountDialog, ok: true})
	m = next.(model)
	m.recomputeFromEvents(now)
	if m.state.Kind != StateBlocked {
		t.Fatalf("state with the dialog up = %+v, want Blocked", m.state)
	}
	if why := undeferBlocked(statePublishValue(m.state), m.claudePane); why == "" {
		t.Error("undefer would type into the account dialog")
	}

	// Answered: Claude Code dequeues and starts the turn.
	m.allEvents = append(m.allEvents,
		Event{Type: "queue-operation", QueueOp: "dequeue", Timestamp: now.Format(time.RFC3339)},
		Event{Type: "user", Timestamp: now.Format(time.RFC3339), UserText: "<task-notification>x</task-notification>"})
	m.recomputeFromEvents(now)
	if m.state.Kind != StateThinking {
		t.Errorf("state after the dialog was answered = %v, want Thinking", m.state.Kind)
	}
}

func TestTeardownKeyRefusedWhileBlocked(t *testing.T) {
	m := teardownTestModel()
	m.state = State{Kind: StateBlocked, ToolName: blockedAccount}
	next, cmd := m.teardownKey()
	if cmd != nil || next.teardown != teardownIdle {
		t.Fatalf("x armed a wrap-up over the account dialog: phase %v", next.teardown)
	}
	if !strings.Contains(next.teardownNote, "account dialog") {
		t.Errorf("note = %q, want it to say why", next.teardownNote)
	}
}

func TestRemoteRefusesToTypeIntoBlocked(t *testing.T) {
	s := idleSession()
	s.State = "Blocked:account"
	gen := &fakeSuggester{}
	r, ft, h := newTestRemote(t, testFleet(s), gen)
	ft.screens["%1"] = readFixture(t, "dialog_account.txt")
	for _, escape := range []bool{false, true} {
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "continue", Escape: escape})
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
			t.Fatalf("escape=%v: got %d %s", escape, rec.Code, rec.Body)
		}
	}
	rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Key: "Escape"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "blocked" {
		t.Fatalf("Escape: got %d %s", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("wrote into a blocked session: %q", got)
	}
	// Arrows and Enter still reach it: that is how the dialog is answered.
	rec = remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "Down"})
	if rec.Code != http.StatusOK {
		t.Fatalf("Down: got %d %s", rec.Code, rec.Body)
	}
	if r.suggest.needsCall(s) || r.suggest.get(s).Status != suggestStatusOff {
		t.Error("replies would be drafted for a blocked session")
	}
}
