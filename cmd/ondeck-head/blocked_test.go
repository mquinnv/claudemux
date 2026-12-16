package main

import (
	"net/http"
	"os"
	"path/filepath"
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

	// The dialog quoted in the conversation, with a prompt under it:
	// rejected by the prompt row under it.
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

// quietDialogOn asks accountDialogUp first. The first capture is one both
// detectors accept, so the order decides it; the second has "Esc to cancel"
// quoted above the account dialog; the third is the account dialog in the
// scrollback of a live permission dialog.
func TestQuietDialogOnPrecedence(t *testing.T) {
	both := readFixture(t, "dialog_account.txt") + "  press Esc to cancel\n"
	if !accountDialogUp(both) || !permissionDialogUp(both) {
		t.Fatal("the capture is not one both detectors accept: the test proves nothing")
	}
	if got := quietDialogOn(both); got != quietAccountDialog {
		t.Errorf("quietDialogOn = %v, want account", got)
	}

	above := "⏺ press Esc to cancel\n\n" + readFixture(t, "dialog_account.txt")
	if got := quietDialogOn(above); got != quietAccountDialog {
		t.Errorf("Esc to cancel above the dialog: quietDialogOn = %v, want account", got)
	}

	under := readFixture(t, "dialog_account.txt") + "\n" + readFixture(t, "dialog_permit_bash.txt")
	if got := quietDialogOn(under); got != quietPermissionDialog {
		t.Errorf("account dialog above a permission dialog: quietDialogOn = %v, want permission", got)
	}
}

// What sits under the footer decides between the live dialog and one quoted in
// the conversation: the real dialog replaces the prompt box, so the footer is
// the pane's last line (remix and ag-admin panes captured 2026-12-08), with
// slack for a border and a statusline.
func TestAccountDialogUpUnderFooter(t *testing.T) {
	dialog := readFixture(t, "dialog_account.txt")
	rule := strings.Repeat("─", 40) + "\n"
	status := "  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	tests := []struct {
		name  string
		under string
		want  bool
	}{
		{"nothing", "", true},
		{"blank rows", "\n\n\n", true},
		{"one border", rule, true},
		{"statusline", status, true},
		{"border and statusline", rule + status, true},
		{"border and a four-row statusline", rule + strings.Repeat(status, accountFooterSlackLines-1), true},
		{"as many rows as the slack allows", strings.Repeat(status, accountFooterSlackLines), true},
		{"one row past the slack", strings.Repeat(status, accountFooterSlackLines+1), false},
		{"prompt box", rule + "❯ \n" + rule, false},
		{"prompt box with a draft", rule + "❯ what is that dialog?\n" + rule, false},
		{"prompt box and statusline", rule + "❯ \n" + rule + status, false},
		{"prompt box, blank row and statusline", rule + "❯ \n" + rule + "\n" + status, false},
		{"a pair of borders with no prompt row", rule + rule, false},
		{"prompt row without borders", "❯ \n", false},
	}
	for _, tt := range tests {
		if got := accountDialogUp(dialog + tt.under); got != tt.want {
			t.Errorf("%s: accountDialogUp = %v, want %v", tt.name, got, tt.want)
		}
	}

	// A draft in a live prompt box that quotes the footer is not the footer.
	draft := "  This session belongs to another account\n  Started as    someone@example.com\n" + rule + "❯ what does Esc to exit do\n" + rule
	if accountDialogUp(draft) {
		t.Error("a prompt draft quoting the footer read as the account dialog")
	}
}

// The title is searched for in the accountDialogBodyLines non-blank lines above
// the footer, wherever the footer sits in the slack under it.
func TestAccountDialogUpTitleWindow(t *testing.T) {
	const (
		title  = "  This session belongs to another account\n\n"
		footer = "\n  Enter to confirm · Esc to exit\n"
	)
	// body builds a dialog whose title is the nth non-blank line above the footer.
	body := func(n int) string {
		return "⏺ Done.\n\n" + title + "  Started as    someone@example.com\n" +
			strings.Repeat("    a wrapped choice row\n", n-2) + footer
	}
	status := "  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	for _, under := range []int{0, accountFooterSlackLines} {
		tail := strings.Repeat(status, under)
		if !accountDialogUp(body(accountDialogBodyLines) + tail) {
			t.Errorf("title at the window's edge, %d lines under the footer: not recognised", under)
		}
		if accountDialogUp(body(accountDialogBodyLines+1) + tail) {
			t.Errorf("title one line past the window, %d lines under the footer: recognised", under)
		}
	}

	// The real dialog with every long row wrapped once, as a narrow pane
	// would draw it, alone and with as many rows under it as the slack allows.
	wrapped := "⏺ Done.\n\n" + title +
		"  Started as    someone@example.co.uk\n  (someone@example.com's Organization)\n" +
		"  Logged in as  someone@example.com\n  (Example Org Two)\n\n" +
		"  ❯ Exit Claude Code\n" +
		"    Change login\n" +
		"    Copy to someone@example.com (Example Org Two)\n    and continue\n" +
		"    Continue, and don't ask again for someone@example.co.uk\n    → someone@example.com\n" +
		footer
	if !accountDialogUp(wrapped) {
		t.Error("a wrapped dialog was not recognised")
	}
	if !accountDialogUp(wrapped + strings.Repeat(status, accountFooterSlackLines)) {
		t.Error("a wrapped dialog with a statusline under it was not recognised")
	}
}

// The detail between title and footer is a "Started as" row or the "Change
// login" choice; the footer is matched whatever its case.
func TestAccountDialogUpDetail(t *testing.T) {
	const title = "  This session belongs to another account\n\n"
	const footer = "\n  Enter to confirm · Esc to exit\n"
	tests := []struct {
		name    string
		capture string
		want    bool
	}{
		{"Started as alone", title + "  Started as    someone@example.com\n  ❯ Exit Claude Code\n" + footer, true},
		{"Change login alone", title + "  ❯ Exit Claude Code\n    Change login\n" + footer, true},
		{"Change login selected", title + "    Exit Claude Code\n  ❯ Change login\n" + footer, true},
		{"Logged in as alone", title + "  Logged in as  someone@example.com\n  ❯ Exit Claude Code\n" + footer, false},
		{"Change login as part of a longer row", title + "  ❯ Change login later\n" + footer, false},
		{"detail above the title", "  Started as    someone@example.com\n" + title + "  ❯ Exit Claude Code\n" + footer, false},
		{"upper-case footer", title + "    Change login\n\n  ENTER TO CONFIRM · ESC TO EXIT\n", true},
		{"lower-case footer", title + "    Change login\n\n  enter to confirm · esc to exit\n", true},
		{"permission footer", title + "    Change login\n\n  Enter to confirm · Esc to cancel\n", false},
		{"no footer", title + "  Started as    someone@example.com\n    Change login\n", false},
	}
	for _, tt := range tests {
		if got := accountDialogUp(tt.capture); got != tt.want {
			t.Errorf("%s: accountDialogUp = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestBlockedWhy(t *testing.T) {
	for reason, want := range map[string]string{
		blockedAccount: "on Claude Code's account dialog",
		"":             "blocked on a dialog",
		"something":    "blocked on a dialog",
	} {
		if got := blockedWhy(reason); got != want {
			t.Errorf("blockedWhy(%q) = %q, want %q", reason, got, want)
		}
	}
	if reason, ok := publishedBlocked("Blocked:something"); !ok || reason != "something" {
		t.Errorf("publishedBlocked = %q, %v", reason, ok)
	}
	if _, ok := publishedBlocked("Idle"); ok {
		t.Error("Idle read as blocked")
	}
}

// The trail as Claude Code 2.1.334 wrote it on a session the dialog stopped
// (redacted as testdata/README.md describes): the turn's final assistant
// record, its turn_duration, the Remote Control notice three hours later and
// an enqueue with no content that was never dequeued.
func TestAccountSuspectRealTranscript(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "account-dialog-trail.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var events []Event
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		e, ok := parseEvent(line)
		if !ok {
			t.Fatal("parseEvent rejected a captured line")
		}
		events = append(events, e)
	}
	if len(events) != 4 || events[0].Type != "assistant" || events[1].Type != "system" ||
		events[2].Type != "system" || events[3].QueueOp != "enqueue" {
		t.Fatalf("fixture is no longer assistant, turn_duration, notice, enqueue: %d events", len(events))
	}
	turn, duration, notice, enqueue := events[0], events[1], events[2], events[3]
	tests := []struct {
		name   string
		events []Event
		want   bool
	}{
		{"finished turn", []Event{turn, duration}, false},
		{"notice", []Event{turn, duration, notice}, true},
		{"enqueue with no dequeue", []Event{turn, duration, enqueue}, true},
		{"the whole trail", events, true},
	}
	for _, tt := range tests {
		if got := accountSuspect(tt.events); got != tt.want {
			t.Errorf("%s: accountSuspect = %v, want %v", tt.name, got, tt.want)
		}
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
		// Known gap (see accountSuspect): a prompt enqueued mid-turn sits
		// before the turn's final assistant record and is not counted.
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

// Idle is probed only on the account dialog's transcript trail: here, a queued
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
	// The transcript moving does not clear the account dialog by itself (a
	// bookkeeping record would do the same): the next tick captures the pane
	// at once, and that capture is what says the dialog has gone.
	if m.state.Kind != StateBlocked {
		t.Fatalf("state before the pane was read again = %v, want Blocked", m.state.Kind)
	}
	next, cmd = m.Update(tickMsg(now))
	m = next.(model)
	if !m.quiet.probing || cmd == nil {
		t.Fatal("the pane was not captured at once after the transcript moved")
	}
	next, _ = m.Update(quietProbeMsg{anchor: m.quiet.anchor, dialog: quietNoDialog, ok: true})
	m = next.(model)
	m.recomputeFromEvents(now)
	if m.state.Kind != StateThinking {
		t.Errorf("state after the dialog was answered = %v, want Thinking", m.state.Kind)
	}
}

// A task notification enqueued while the account dialog is up moves the
// transcript without the dialog having gone anywhere: the session stays
// Blocked with the same Since, and one capture confirms it.
func TestModelAccountDialogSurvivesEnqueue(t *testing.T) {
	now := time.Now()
	m := teardownTestModel()
	m.claudePane = "%9"
	m.polling = true
	m.allEvents = []Event{
		{Type: "assistant", Timestamp: now.Add(-2 * time.Hour).Format(time.RFC3339), UserText: "All done."},
		{Type: "queue-operation", QueueOp: "enqueue", Timestamp: now.Add(-time.Hour).Format(time.RFC3339),
			QueueText: "<task-notification>x</task-notification>"},
	}
	m.recomputeFromEvents(now)
	next, _ := m.Update(tickMsg(now))
	m = next.(model)
	next, _ = m.Update(quietProbeMsg{anchor: m.quiet.anchor, dialog: quietAccountDialog, ok: true})
	m = next.(model)
	m.recomputeFromEvents(now)
	if m.state.Kind != StateBlocked {
		t.Fatalf("state with the dialog up = %+v, want Blocked", m.state)
	}
	since, first := m.state.Since, m.quiet.anchor

	m.allEvents = append(m.allEvents, Event{Type: "queue-operation", QueueOp: "enqueue",
		Timestamp: now.Add(-time.Second).Format(time.RFC3339), QueueText: "<task-notification>y</task-notification>"})
	m.recomputeFromEvents(now)
	if m.quiet.anchor.Equal(first) {
		t.Fatal("the enqueue did not move the anchor: the test proves nothing")
	}
	if m.state.Kind != StateBlocked || !m.state.Since.Equal(since) {
		t.Fatalf("state after an enqueue under the dialog = %+v, want Blocked since %v", m.state, since)
	}
	next, cmd := m.Update(tickMsg(now))
	m = next.(model)
	if !m.quiet.probing || cmd == nil {
		t.Fatal("the pane was not captured at once after the enqueue")
	}
	next, _ = m.Update(quietProbeMsg{anchor: m.quiet.anchor, dialog: quietAccountDialog, ok: true})
	m = next.(model)
	m.recomputeFromEvents(now)
	if m.state.Kind != StateBlocked || !m.state.Since.Equal(since) {
		t.Errorf("state after the capture = %+v, want Blocked since %v", m.state, since)
	}
	if m.quiet.interval != quietProbeWhileUp {
		t.Errorf("interval = %v, want %v", m.quiet.interval, quietProbeWhileUp)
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

// paneBlank holds for a capture with no non-blank line, and for no other.
func TestPaneBlank(t *testing.T) {
	for _, capture := range []string{"", "\n", "   ", "\n  \t\n\n"} {
		if !paneBlank(capture) {
			t.Errorf("paneBlank(%q) = false, want true", capture)
		}
	}
	for _, capture := range []string{"x", "\n\n ❯ \n", readFixture(t, "dialog_account.txt"), readFixture(t, "prompt_empty.txt")} {
		if paneBlank(capture) {
			t.Errorf("paneBlank(%q) = true, want false", capture)
		}
	}
}
