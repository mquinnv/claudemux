package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

func swTestModel() swModel {
	m := newSwModel("%9")
	m.width, m.height = 100, 24
	m.snap = swSnapshot{
		Sessions: []swSession{
			{Name: "api", State: "Idle", Since: time.Now().Add(-2 * time.Minute),
				Context: 37, Topic: "build fixes", Summary: "fixing the build", Prompt: "run the tests",
				Model: "claude-opus-4-7"},
			{Name: "web", State: "Thinking", Since: time.Now(), Context: -1},
			{Name: "scratch", Context: -1},
		},
		Lobby:   "switchboard",
		Clients: map[string]string{"/dev/ttys001": "switchboard"},
	}
	m.cond.client = "/dev/ttys001"
	return m
}

// swPreviewModel is swTestModel with claude panes attached — the preview needs
// something to capture.
func swPreviewModel() swModel {
	m := swTestModel()
	m.height = 46
	m.snap.Sessions[0].ClaudePane = "%2"
	m.snap.Sessions[1].ClaudePane = "%5"
	// Sessions[2] ("scratch") deliberately keeps none.
	return m
}

func TestSwModelSelectionRequestsPreview(t *testing.T) {
	m := swPreviewModel()
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	if cmd == nil {
		t.Fatal("moving the selection must request a capture")
	}
	if !next.(swModel).previewInFlight {
		t.Error("a requested capture must be marked in flight")
	}
}

func TestSwModelNoPreviewWithoutClaudePane(t *testing.T) {
	m := swPreviewModel()
	m.sel = 2 // scratch: no claude pane
	if cmd := m.previewCmd(); cmd != nil {
		t.Error("a session with no claude pane must not request a capture")
	}
}

func TestSwModelPreviewInFlightGuard(t *testing.T) {
	m := swPreviewModel()
	if cmd := m.previewCmd(); cmd == nil {
		t.Fatal("the first request must fire")
	}
	if cmd := m.previewCmd(); cmd != nil {
		t.Error("a second request must be dropped while one is in flight")
	}
}

func TestSwModelStorePreview(t *testing.T) {
	m := swPreviewModel()
	m.previewInFlight = true
	next, _ := m.Update(swPreviewMsg{pane: "%2", out: "hello\n"})
	got := next.(swModel)
	if got.previewOut != "hello\n" || got.previewPane != "%2" {
		t.Errorf("preview not stored: out=%q pane=%q", got.previewOut, got.previewPane)
	}
	if got.previewInFlight {
		t.Error("a landed capture must clear the in-flight flag")
	}
	if got.previewErr {
		t.Error("a successful capture must not be flagged as an error")
	}
}

// A capture that lands after the cursor moved belongs to a session the user is
// no longer looking at; painting it would flash the wrong screen under the
// right title. The drop must compare against the CURRENTLY selected session's
// pane, not against the pane the request was issued for: the two happen to be
// the same value at request time, so the selection has to move between
// request and reply for a test to tell those comparisons apart.
//
// Finding 3 changed what happens next: a dropped result now re-issues a
// capture for the current selection (session 1, pane "%5") instead of just
// clearing the flag and waiting for the next poll. That re-issue goes through
// previewCmd, which clears previewOut/previewPane whenever the pane being
// requested differs from what's currently held — so the sentinel "current"
// value (deliberately parked under the OLD pane, "%2", to prove it isn't the
// thing a same-pane comparison would keep) gets wiped rather than kept. What
// must still hold is the actual invariant: the stale reply's own payload
// ("stale") is never the thing painted.
func TestSwModelDropsStalePreview(t *testing.T) {
	m := swPreviewModel()
	if cmd := m.previewCmd(); cmd == nil {
		t.Fatal("request against session 0 (%2) must fire")
	}
	m.previewOut = "current"
	m.previewPane = "%2"
	m.sel = 1 // user moves to session 1 ("%5") before the capture lands
	next, _ := m.Update(swPreviewMsg{pane: "%2", out: "stale"})
	got := next.(swModel)
	if got.previewOut == "stale" || got.previewPane == "%2" {
		t.Errorf("the stale reply must never be painted: out=%q pane=%q", got.previewOut, got.previewPane)
	}
	// A dropped capture with a claude pane still selected re-issues (Finding
	// 3), so the flag goes back to true here rather than staying cleared.
	if !got.previewInFlight {
		t.Error("a dropped capture with a claude pane still selected must re-issue, leaving the flag set")
	}
}

// Finding 3: without a re-issue, a stale-dropped capture leaves the preview
// blank until the next 1s poll — up to a full second behind a fast j/k, the
// exact lag the selection-change trigger exists to remove. previewCmd clears
// previewOut on a pane change (see previewCmd), so "blank" not "wrong" is
// what a fast scroll used to show.
func TestSwModelStalePreviewReissuesForCurrentSelection(t *testing.T) {
	m := swPreviewModel()
	if cmd := m.previewCmd(); cmd == nil {
		t.Fatal("request against session 0 (%2) must fire")
	}
	m.previewOut = "current"
	m.previewPane = "%2"
	m.sel = 1 // user moves to session 1 ("%5") before the capture lands
	next, cmd := m.Update(swPreviewMsg{pane: "%2", out: "stale"})
	if cmd == nil {
		t.Fatal("a stale result must re-issue a capture for the current selection, not just drop it")
	}
	if !next.(swModel).previewInFlight {
		t.Error("the re-issued capture must be marked in flight")
	}
}

// The poll and the key handler are two independent triggers for a capture;
// nothing else exercises the poll path landing a request, so a regression
// that dropped the previewCmd() call from the swSnapshotMsg case would leave
// the preview refreshing only on j/k and no test would notice.
func TestSwModelSnapshotRequestsPreview(t *testing.T) {
	m := swPreviewModel()
	next, cmd := m.Update(swSnapshotMsg{snap: m.snap})
	if cmd == nil {
		t.Fatal("a snapshot must always schedule the next tick")
	}
	if !next.(swModel).previewInFlight {
		t.Error("a snapshot poll must also request a capture for the selected session")
	}
}

func TestSwModelPreviewErrorFlagged(t *testing.T) {
	m := swPreviewModel()
	m.previewInFlight = true
	next, _ := m.Update(swPreviewMsg{pane: "%2", err: errors.New("no such pane")})
	got := next.(swModel)
	if !got.previewErr {
		t.Error("a failed capture must be flagged")
	}
	if got.lastErr != "" {
		t.Errorf("lastErr = %q: a preview failure must not claim the fleet-poll error line", got.lastErr)
	}
}

func TestSwModelSelectionKeys(t *testing.T) {
	m := swTestModel()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = next.(swModel)
	if m.sel != 1 {
		t.Errorf("sel = %d, want 1", m.sel)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	m = next.(swModel)
	if m.sel != 0 {
		t.Errorf("sel = %d, want 0", m.sel)
	}
	// k at the top and j past the end clamp.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	if next.(swModel).sel != 0 {
		t.Error("k at top must clamp")
	}
}

func TestSwModelEnterSwitchesToSelection(t *testing.T) {
	m := swTestModel()
	m.sel = 1
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Error("enter with a client must produce a switch cmd")
	}
	m.cond.client = ""
	m.snap.Clients = map[string]string{}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Error("enter without a client must be a no-op")
	}
}

func TestSwModelEscReturnsToLastSession(t *testing.T) {
	m := swTestModel()
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if cmd == nil {
		t.Error("esc with a client must produce a switch-back cmd")
	}
	m.cond.client = ""
	m.snap.Clients = map[string]string{}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if cmd != nil {
		t.Error("esc without a client must be a no-op")
	}
}

func TestSwModelQuits(t *testing.T) {
	m := swTestModel()
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if cmd == nil {
		t.Fatal("q must quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("q must produce tea.Quit")
	}
}

func TestSwModelSnapshotClampsSelection(t *testing.T) {
	m := swTestModel()
	m.sel = 2
	next, _ := m.Update(swSnapshotMsg{snap: swSnapshot{
		Sessions: []swSession{{Name: "api", State: "Idle"}},
		Lobby:    "switchboard",
		Clients:  map[string]string{"/dev/ttys001": "switchboard"},
	}})
	if next.(swModel).sel != 0 {
		t.Errorf("sel = %d, want clamped to 0", next.(swModel).sel)
	}
}

func TestSwModelViewShowsFleet(t *testing.T) {
	m := swTestModel()
	view := m.View()
	for _, want := range []string{"api", "web", "scratch", "waiting"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
}

func TestSwModelViewShowsInfo(t *testing.T) {
	m := swTestModel()
	view := m.View()
	for _, want := range []string{"37%", "build fixes", "fixing the build", "opus 4.7"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
}

func TestSwModelViewPromptFallback(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions[0].Summary = ""
	m.snap.Sessions[0].Prompt = "run the tests"
	if view := m.View(); !strings.Contains(view, "run the tests") {
		t.Errorf("prompt fallback missing:\n%s", view)
	}
}

func TestSwModelViewOmitsUnsetContext(t *testing.T) {
	m := swTestModel()
	if view := m.View(); strings.Contains(view, "-1%") {
		t.Errorf("unset context must be omitted, not rendered:\n%s", view)
	}
}

// Every line-1 field sits in a fixed-width column, so the context meters (and
// the topics after them) stack instead of drifting with each row's name,
// state, and age. Asserting on the topic's start column catches drift
// anywhere to its left; asserting the meter cell's own span catches a bar or
// a percentage that grew past its column.
func TestSwModelViewAlignsColumns(t *testing.T) {
	now := time.Now()
	m := newSwModel("%9")
	// Wide enough that clipLine never fires: this test is about where the
	// columns start, and a clipped row would fail it for the wrong reason.
	m.width, m.height = 140, 24
	m.snap = swSnapshot{Sessions: []swSession{
		{Name: "api", State: "Idle", Since: now.Add(-2 * time.Minute), Context: 7, Topic: "one-digit ctx",
			Model: "claude-opus-4-7"},
		{Name: "a-very-long-session-name-that-overflows", State: "Tool:AskUserQuestion",
			Since: now.Add(-3 * time.Hour), Context: 100, Topic: "long name, long state",
			Model: "claude-sonnet-4-5[1m]"},
		{Name: "web", State: "Thinking", Since: now, Context: -1, Topic: "no context yet"},
		{Name: "scratch", Context: -1, Topic: "no state, no age"},
	}}

	const (
		topicCol = 1 + swGutterW + 1 + emojiCellW + 1 + swNameColW + 1
		ctxCol   = topicCol + swTopicColW + 1 + swStateColW + swAgeColW + 2
	)
	view := m.View()
	for _, sess := range m.snap.Sessions {
		line := ""
		for _, l := range strings.Split(view, "\n") {
			if strings.Contains(ansi.Strip(l), sess.Topic) {
				line = ansi.Strip(l)
			}
		}
		if line == "" {
			t.Fatalf("no row rendered for %q:\n%s", sess.Name, view)
		}
		// The topic is a fixed-width cell now, not the line's free tail: it
		// must fill exactly swTopicColW cells so state/age/context/model
		// start at the same column on every row.
		if got, want := ansi.Cut(line, topicCol, topicCol+swTopicColW), swPad(sess.Topic, swTopicColW); got != want {
			t.Errorf("%s: topic cell at %d = %q, want %q\n%s",
				sess.Name, topicCol, got, want, view)
		}
		wantCtx := strings.Repeat(" ", swCtxColW)
		if sess.Context >= 0 {
			wantCtx = fmt.Sprintf("%d%%", sess.Context)
		}
		if got := ansi.Cut(line, ctxCol, ctxCol+swCtxColW); !strings.HasSuffix(got, wantCtx) {
			t.Errorf("%s: context cell = %q, want it to end in %q\n%s", sess.Name, got, wantCtx, view)
		}
	}
}

// A name wider than its column is clipped rather than allowed to push every
// column to its right — the one case where alignment costs information.
func TestSwModelViewClipsLongName(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions[0].Name = strings.Repeat("x", swNameColW+10)
	// Scoped to the fleet row itself (line index 2: title, blank, then the
	// first session's row) rather than the whole view. This test's intent is
	// "the name COLUMN truncates" — it must not also constrain the preview
	// box title, which is full pane width and free to show more of a long
	// name than the row's fixed swNameColW allows.
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	row := lines[2]
	if strings.Contains(row, strings.Repeat("x", swNameColW+1)) {
		t.Errorf("over-long name must be truncated to %d cells in the fleet row:\n%s", swNameColW, row)
	}
}

// Mutation guard for the clipLine call on line 1 (and, by the same
// mechanism, line 2 and the status/footer lines): every rendered line must
// fit within m.width in display cells. A long name/state/topic combination
// assembles a line far wider than the pane before clipping, so if the width
// guard is ever dropped this fails instead of merely looking wrong on a real
// terminal.
func TestSwModelViewNeverExceedsWidth(t *testing.T) {
	now := time.Now()
	m := newSwModel("%9")
	m.width, m.height = 40, 24
	m.snap = swSnapshot{Sessions: []swSession{
		{Name: "a-very-long-session-name-that-overflows-the-grid",
			State: "Tool:AskUserQuestion", Since: now.Add(-3 * time.Hour), Context: 100,
			Topic:   "a topic long enough to overflow the configured pane width many times over",
			Summary: "a summary long enough to overflow the pane width on its own, several times over"},
	}}
	for _, l := range strings.Split(m.View(), "\n") {
		if w := lipgloss.Width(l); w > m.width {
			t.Errorf("line measures %d cells, want <= %d: %q", w, m.width, l)
		}
	}
}

// CJK runes measure two cells each. The name column must clip and pad by
// display width, not rune count, or a wide-rune session name truncated to
// swNameColW RUNES still measures 2x that many CELLS, overrunning the
// column and pushing state/age/context/topic to the right — same failure
// mode TestSwModelViewAlignsColumns guards for ordinary names.
func TestSwModelViewClipsWideRuneNameToColumn(t *testing.T) {
	now := time.Now()
	m := newSwModel("%9")
	// The chrome plus 25 cells: room for the whole 24-cell topic, so the
	// assertion below is about where it starts, not about it being clipped.
	m.width, m.height = swRowChromeW+25, 24
	m.snap = swSnapshot{Sessions: []swSession{
		{Name: strings.Repeat("囲", swNameColW+5), State: "Idle", Since: now,
			Context: 42, Topic: "wide-rune-name-alignment"},
	}}
	const topicCol = 1 + swGutterW + 1 + emojiCellW + 1 + swNameColW + 1
	view := ansi.Strip(m.View())
	line := ""
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "wide-rune-name-alignment") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no row rendered:\n%s", view)
	}
	// Cut by display CELL width, not rune index: the name is wide-rune
	// content, so a rune-indexed slice (as ordinary-name tests use) would
	// itself misalign against the CJK text and false-fail. ansi.Cut is the
	// same grapheme/wide-rune-aware measure clipLine and swCell use.
	topic := "wide-rune-name-alignment"
	if got := ansi.Cut(line, topicCol, topicCol+len([]rune(topic))); got != topic {
		t.Errorf("topic starts at the wrong column with a wide-rune name; from cell %d got %q, want %q\n%s",
			topicCol, got, topic, view)
	}
}

func TestSwModelViewEmptyFleet(t *testing.T) {
	m := newSwModel("%9")
	m.width, m.height = 80, 24
	if v := m.View(); !strings.Contains(v, "no ondeck sessions") {
		t.Errorf("empty fleet needs a hint, got:\n%s", v)
	}
}

func TestSwModelSpaceTogglesStandby(t *testing.T) {
	m := swTestModel()
	m.cond.phase = swEscorting
	m.cond.escortee = "api"
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m = next.(swModel)
	if !m.standby {
		t.Fatal("space must enter standby")
	}
	if m.cond.escortee != "" || m.cond.phase != swPaused {
		t.Errorf("standby must neutralize the conductor, got phase=%v escortee=%q", m.cond.phase, m.cond.escortee)
	}
	if len(m.cond.snoozed) != 0 {
		t.Error("entering standby must not snooze the escortee")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if next.(swModel).standby {
		t.Error("space again must leave standby")
	}
}

// A head's space lands here as a request on the poll, and flips conduct mode
// through the same path the lobby's own space key uses.
func TestSwModelAppliesHeadConductRequest(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	m.cond.phase = swEscorting
	m.cond.escortee = "api"
	req := conductRequestValue(now)
	next, _ := m.Update(swSnapshotMsg{at: now, conductReq: req, err: errors.New("tmux is wedged")})
	m = next.(swModel)
	// Deliberately on the tmux-error path: standby is a local flag, and a
	// fleet listing that failed is no reason to ignore a key the user pressed.
	if !m.standby {
		t.Fatal("a fresh request must enter standby")
	}
	if m.cond.escortee != "" || m.cond.phase != swPaused {
		t.Errorf("a requested toggle must neutralize the conductor, got phase=%v escortee=%q",
			m.cond.phase, m.cond.escortee)
	}
	// The same token again is the same press, re-read because the head leaves
	// it published; re-applying it would toggle the mode back on every poll.
	next, _ = m.Update(swSnapshotMsg{at: now, conductReq: req})
	m = next.(swModel)
	if !m.standby {
		t.Error("a re-read of an already-applied request must not toggle again")
	}
	// A new press does toggle again.
	next, _ = m.Update(swSnapshotMsg{at: now, conductReq: conductRequestValue(now.Add(time.Millisecond))})
	if next.(swModel).standby {
		t.Error("a second request must leave standby")
	}
}

// A request older than the staleness window is a keypress from before this
// lobby existed (or from one that could not reach it), and must not fire late.
func TestSwModelIgnoresStaleConductRequest(t *testing.T) {
	m := swTestModel()
	stale := conductRequestValue(time.Now().Add(-conductStaleAfter - time.Second))
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), conductReq: stale})
	if next.(swModel).standby {
		t.Error("a stale request must not toggle conduct mode")
	}
}

func TestSwModelStandbyNeverDispatches(t *testing.T) {
	m := swTestModel()
	m.standby = true
	m.cond.phase = swPaused
	snap := swSnapshot{
		Sessions: []swSession{{Name: "api", State: "Idle", Since: time.Unix(100, 0)}},
		Lobby:    "switchboard",
		Clients:  map[string]string{"/dev/ttys001": "switchboard"},
	}
	// Two snapshots: an active conductor would go Paused->Parked on the
	// first and dispatch on the second. Standby must do neither.
	for i := 0; i < 2; i++ {
		next, _ := m.Update(swSnapshotMsg{snap: snap})
		m = next.(swModel)
	}
	if m.cond.phase != swPaused || m.cond.escortee != "" {
		t.Errorf("standby stepped the conductor: phase=%v escortee=%q", m.cond.phase, m.cond.escortee)
	}
}

// Regression: standby freezes step() entirely, so a hand-back latched right
// before standby began must not survive it. Otherwise the client could
// wander off to another session and back while standby was on (invisible to
// the conductor) and, on standby-off, get yanked by a latch describing a
// completely different moment.
func TestSwModelStandbySpaceClearsStaleHandBackLatch(t *testing.T) {
	m := swTestModel()
	// Simulate: the user had already handed "api" back (latched
	// pausedHandedBack with the queue empty at that instant, so nothing
	// dispatched yet), and is still sitting at "api" when standby toggles on.
	m.cond.phase = swPaused
	m.cond.pausedCur = "api"
	m.cond.pausedCurWaiting = false
	m.cond.pausedHandedBack = true
	m.snap.Clients = map[string]string{"/dev/ttys001": "api"}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m = next.(swModel)
	if !m.standby {
		t.Fatal("space must enter standby")
	}
	if m.cond.pausedCur != "" || m.cond.pausedCurWaiting || m.cond.pausedHandedBack {
		t.Fatalf("standby must clear the paused observation, got pausedCur=%q pausedCurWaiting=%v pausedHandedBack=%v",
			m.cond.pausedCur, m.cond.pausedCurWaiting, m.cond.pausedHandedBack)
	}

	// Leave standby, then feed a snapshot where "api" is current again (busy)
	// and a session is waiting. If the stale latch had survived, this would
	// dispatch immediately; it must not.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m = next.(swModel)
	if m.standby {
		t.Fatal("space again must leave standby")
	}
	snap := swSnapshot{
		Sessions: []swSession{
			{Name: "api", State: "Thinking", Since: time.Unix(1_754_700_000, 0)},
			{Name: "queued", State: "Idle", Since: time.Unix(1_754_700_000, 0)},
		},
		Lobby:   "switchboard",
		Clients: map[string]string{"/dev/ttys001": "api"},
	}
	next, _ = m.Update(swSnapshotMsg{snap: snap})
	m = next.(swModel)
	if m.cond.phase == swEscorting {
		t.Errorf("a stale hand-back latch must not survive standby: phase=%v escortee=%q", m.cond.phase, m.cond.escortee)
	}
}

func TestSwModelStandbyStatusLine(t *testing.T) {
	m := swTestModel()
	m.standby = true
	if v := m.View(); !strings.Contains(v, "standby") {
		t.Errorf("view must show standby state:\n%s", v)
	}
}

func TestSwModelViewShowsPreview(t *testing.T) {
	m := swPreviewModel()
	m.previewPane = "%2"
	m.previewOut = "● Bash(git push)\n⎿  pushed\n"
	view := ansi.Strip(m.View())
	for _, want := range []string{"● Bash(git push)", "⎿  pushed", "api"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
}

func TestSwModelViewPreviewOmittedWhenShort(t *testing.T) {
	m := swPreviewModel()
	m.height = 15 // below the floor: fleet wins
	m.previewPane = "%2"
	m.previewOut = "captured content here\n"
	if view := ansi.Strip(m.View()); strings.Contains(view, "captured content here") {
		t.Errorf("a short pane must drop the preview, not squeeze it:\n%s", view)
	}
}

// Finding 1 regression: under the old `list < 2` guard, height 16 admitted
// the box (list=2) but left only a 1-row budget after View's own "+N more"
// reservation — not enough for even one session, which has a 2-row floor
// once it carries a summary or prompt. The lobby rendered a box and ZERO
// session rows. With the guard raised to `list < 3`, height 16 now falls
// below the floor and the box is omitted, so the fleet renders exactly as
// it does with no preview at all.
func TestSwModelViewOneRowShortDropsBoxAndShowsFleet(t *testing.T) {
	m := swPreviewModel()
	m.height = 16
	view := ansi.Strip(m.View())
	if strings.Contains(view, "┌") {
		t.Errorf("height 16 is below the preview floor; the box must not render:\n%s", view)
	}
	if !strings.Contains(view, "fixing the build") {
		t.Errorf("the fleet must still render at least one full session row:\n%s", view)
	}
}

// Finding 1: at the smallest height where computePreviewLayout now shows a
// box (list=3, budget 2 after the "+N more" reservation), the fleet must
// still render at least one full session row alongside it — not the
// zero-rows-plus-box the old `list < 2` floor allowed one row lower.
func TestSwModelViewSmallestPreviewHeightStillShowsASessionRow(t *testing.T) {
	m := swPreviewModel()
	m.height = 17
	m.previewPinned = true // the fleet doesn't fit beside the box at this height
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "┌") {
		t.Errorf("height 17 should be tall enough to show the preview box:\n%s", view)
	}
	if !strings.Contains(view, "fixing the build") {
		t.Errorf("even at the smallest height that shows a box, a session row must render:\n%s", view)
	}
}

func TestSwModelViewPreviewPlaceholders(t *testing.T) {
	m := swPreviewModel()
	m.sel = 2 // scratch has no claude pane
	if view := ansi.Strip(m.View()); !strings.Contains(view, "no claude pane") {
		t.Errorf("a session with no claude pane needs a reason in the box:\n%s", view)
	}

	m = swPreviewModel()
	m.previewErr = true
	if view := ansi.Strip(m.View()); !strings.Contains(view, "preview unavailable") {
		t.Errorf("a failed capture needs a reason in the box:\n%s", view)
	}
}

// The preview must not be pushed off the bottom by a long fleet: the list is
// capped and says so.
func TestSwModelViewCapsListForPreview(t *testing.T) {
	m := swPreviewModel()
	m.height = 20
	var sessions []swSession
	for i := 0; i < 30; i++ {
		sessions = append(sessions, swSession{
			Name: fmt.Sprintf("sess-%02d", i), State: "Idle", Context: -1, ClaudePane: "%2",
		})
	}
	m.snap.Sessions = sessions
	m.previewPinned = true // reopened with p; unpinned, a crowding box closes
	raw := m.View()
	view := ansi.Strip(raw)
	if !strings.Contains(view, "more") {
		t.Errorf("a capped list must say how many it dropped:\n%s", view)
	}
	if strings.Contains(view, "sess-29") {
		t.Errorf("the list must be capped, not rendered in full:\n%s", view)
	}
	// The box must have actually rendered — a regression that dropped it
	// while keeping the row cap would otherwise pass this test silently.
	if !strings.Contains(view, "┌") {
		t.Errorf("the preview box must still render when the list is capped:\n%s", view)
	}
	// strings.Count counts SEPARATORS: an N-line view (the footer has no
	// trailing newline) contains N-1 of them, so Count permits m.height+1
	// lines and would not have caught a one-row overflow here.
	// len(strings.Split(...)) counts the lines themselves. Proven by
	// mutation: deleting `budget--` in View's row-budget computation lets a
	// 6th session row through at this height, producing 21 lines in this
	// 20-row pane — Count(view, "\n") stays at 20 (<= m.height) and the old
	// assertion would have stayed green.
	rawLines := strings.Split(raw, "\n")
	if len(rawLines) > m.height {
		t.Errorf("view is %d lines, want at most %d", len(rawLines), m.height)
	}
	// Every line must also fit within the pane's width — a row-count check
	// alone would miss a box or row that overflows sideways.
	for i, l := range rawLines {
		if w := lipgloss.Width(l); w > m.width {
			t.Errorf("line %d is %d cells wide, want at most %d: %q", i, w, m.width, l)
		}
	}
}

// A small fleet must not strand rows as blank space between the list and the
// preview: the box grows into whatever the fleet doesn't use, filling the pane.
func TestSwModelViewPreviewGrowsIntoUnusedListRows(t *testing.T) {
	m := swPreviewModel() // fleet wants 4 rows; height 46
	raw := m.View()
	view := ansi.Strip(raw)
	lines := strings.Split(view, "\n")
	top, bottom := -1, -1
	for i, l := range lines {
		if strings.Contains(l, "┌") {
			top = i
		}
		if strings.Contains(l, "└") {
			bottom = i
		}
	}
	if top < 0 || bottom < 0 {
		t.Fatalf("no preview box rendered:\n%s", view)
	}
	// avail 40, claim 13, list share 25, fleet needs 4 -> 34 content rows.
	if got := bottom - top - 1; got != 34 {
		t.Errorf("box has %d content rows, want 34 (grown past the %d-row ceiling):\n%s",
			got, swPreviewMaxRows, view)
	}
	// The whole point: the view fills the pane instead of leaving dead space.
	if got := len(strings.Split(raw, "\n")); got != m.height {
		t.Errorf("view is %d lines, want %d (the full pane)", got, m.height)
	}
}

func TestSwModelNKeyOpensCreatePrompt(t *testing.T) {
	m := swTestModel()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = next.(swModel)
	if !m.creating {
		t.Fatal("n must open the create prompt")
	}
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "new session:") {
		t.Errorf("view must show the create prompt:\n%s", view)
	}
	if !strings.Contains(view, "esc cancel") {
		t.Errorf("footer must switch to the input-mode keys:\n%s", view)
	}
}

// While typing a query, every printable key is a literal character: q must
// not quit, j/k must not move the selection, and space must not toggle
// standby — a zoxide query can legitimately contain any of them.
func TestSwModelCreateInputIsLiteral(t *testing.T) {
	m := swTestModel()
	m.creating = true
	for _, key := range []tea.KeyMsg{
		{Type: tea.KeyRunes, Runes: []rune{'q'}},
		{Type: tea.KeyRunes, Runes: []rune{'j'}},
		{Type: tea.KeySpace},
		{Type: tea.KeyRunes, Runes: []rune{'k'}},
	} {
		next, cmd := m.Update(key)
		if cmd != nil {
			t.Fatalf("typing %q must not produce a command", key.String())
		}
		m = next.(swModel)
	}
	if m.createInput != "qj k" {
		t.Errorf("createInput = %q, want %q", m.createInput, "qj k")
	}
	if m.sel != 0 || m.standby {
		t.Errorf("literal keys leaked into navigation: sel=%d standby=%v", m.sel, m.standby)
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	if got := next.(swModel).createInput; got != "qj " {
		t.Errorf("backspace must trim the last rune: %q", got)
	}
}

func TestSwModelCreateEscCancels(t *testing.T) {
	m := swTestModel()
	m.creating = true
	m.createInput = "api"
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(swModel)
	if m.creating || m.createInput != "" {
		t.Errorf("esc must cancel and clear: creating=%v input=%q", m.creating, m.createInput)
	}
	if cmd != nil || m.createBusy {
		t.Error("a cancelled prompt must not launch anything")
	}
}

func TestSwModelCreateEnterLaunches(t *testing.T) {
	m := swTestModel()
	m.creating = true
	m.createInput = "  api  "
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := next.(swModel)
	if cmd == nil {
		t.Fatal("enter with a query must launch a create command")
	}
	if !got.createBusy || got.creating {
		t.Errorf("a launched create must be busy and out of input mode: busy=%v creating=%v",
			got.createBusy, got.creating)
	}
}

func TestSwModelCreateEnterBlankIsNoop(t *testing.T) {
	m := swTestModel()
	m.creating = true
	m.createInput = "   "
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := next.(swModel)
	if cmd != nil || got.createBusy {
		t.Error("a blank query must not launch anything")
	}
	if got.creating {
		t.Error("enter on a blank query must still close the prompt")
	}
}

func TestSwModelNKeyIgnoredWhileBusy(t *testing.T) {
	m := swTestModel()
	m.createBusy = true
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if next.(swModel).creating {
		t.Error("n while a launch is in flight must not reopen the prompt")
	}
}

// The conductor must sit out the create flow: dispatching mid-typing yanks
// the user off the prompt, and dispatching mid-launch races the switch the
// landed swCreateMsg is about to issue.
func TestSwModelCreateSuppressesConductor(t *testing.T) {
	snap := swSnapshot{
		Sessions: []swSession{{Name: "api", State: "Idle", Since: time.Unix(100, 0)}},
		Lobby:    "switchboard",
		Clients:  map[string]string{"/dev/ttys001": "switchboard"},
	}
	for _, tc := range []struct {
		name string
		prep func(*swModel)
	}{
		{"typing", func(m *swModel) { m.creating = true }},
		{"launch in flight", func(m *swModel) { m.createBusy = true }},
	} {
		m := swTestModel()
		tc.prep(&m)
		next, _ := m.Update(swSnapshotMsg{snap: snap})
		got := next.(swModel)
		if got.cond.phase != swParked || got.cond.escortee != "" {
			t.Errorf("%s: conductor dispatched: phase=%v escortee=%q",
				tc.name, got.cond.phase, got.cond.escortee)
		}
	}
}

func TestSwModelCreateResultSwitchesToNewSession(t *testing.T) {
	m := swTestModel()
	m.createBusy = true
	next, cmd := m.Update(swCreateMsg{name: "api-2"})
	got := next.(swModel)
	if got.createBusy {
		t.Error("a landed create must clear the busy flag")
	}
	if cmd == nil {
		t.Error("a created session must be switched to")
	}

	m = swTestModel()
	m.createBusy = true
	m.cond.client = ""
	if _, cmd := m.Update(swCreateMsg{name: "api-2"}); cmd != nil {
		t.Error("with no client to move, a landed create must not switch")
	}
}

func TestSwModelCreateFailureShownOnStatusLine(t *testing.T) {
	m := swTestModel()
	m.createBusy = true
	next, cmd := m.Update(swCreateMsg{err: errors.New("'nope' is not a directory and has no zoxide match")})
	got := next.(swModel)
	if cmd != nil {
		t.Error("a failed create must not switch anywhere")
	}
	if got.createBusy {
		t.Error("a failed create must clear the busy flag")
	}
	if view := ansi.Strip(got.View()); !strings.Contains(view, "create failed: 'nope' is not a directory") {
		t.Errorf("the failure must reach the status line:\n%s", view)
	}
}

func TestSwModelCreateBusyStatusLine(t *testing.T) {
	m := swTestModel()
	m.createBusy = true
	if view := ansi.Strip(m.View()); !strings.Contains(view, "creating session") {
		t.Errorf("an in-flight launch must say so on the status line:\n%s", view)
	}
}

func TestSwModelViewEmptyFleetHasNoPreview(t *testing.T) {
	m := newSwModel("%9")
	m.width, m.height = 80, 46
	if view := ansi.Strip(m.View()); strings.Contains(view, "┌") {
		t.Errorf("an empty fleet must not draw a preview box:\n%s", view)
	}
}

func TestSwitchboardRestartKey(t *testing.T) {
	m := newSwModel("%1")
	got, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	sm := got.(swModel)
	if !sm.restart {
		t.Error("R must request a restart")
	}
	if cmd == nil {
		t.Error("R must quit the program")
	}
}

func TestSwitchboardRestartKeyStaysLiteralWhileCreating(t *testing.T) {
	m := newSwModel("%1")
	m.creating = true
	got, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	sm := got.(swModel)
	if sm.restart {
		t.Error("R inside the create prompt is input, not a restart")
	}
	if sm.createInput != "R" {
		t.Errorf("createInput = %q, want R", sm.createInput)
	}
}

// The restore strip (swrestore.go) is drawn unconditionally by View whenever
// m.restore is set, even when the preview box itself is hidden or too small
// to show — so the "no box" fallback in listWindow must budget a row for it
// exactly like it already does for the tmux-error and meters lines, or the
// fleet list overruns the pane's footer by one row.
func TestSwitchboardListWindowBudgetsRestoreStripRow(t *testing.T) {
	m := newSwModel("%9")
	m.previewHidden = true
	m.height = 30
	sessions := make([]swSession, 50)
	for i := range sessions {
		sessions[i] = swSession{Name: fmt.Sprintf("s%d", i)}
	}
	m.snap = swSnapshot{Sessions: sessions}

	_, startWithout, endWithout := m.listWindow()
	withoutRows := endWithout - startWithout

	m.restore = &swRestoreOffer{lost: []lostSession{lostRec("a", "1", "/p", "", 1, false)}}
	_, startWith, endWith := m.listWindow()
	withRows := endWith - startWith

	if withRows != withoutRows-1 {
		t.Errorf("restore strip must cost exactly one row of list budget: without=%d with=%d", withoutRows, withRows)
	}

	// While picking, the strip is not drawn (the picker replaces the whole
	// list+preview area instead), so it must not cost a list row either.
	m.restore.picking = true
	_, startPicking, endPicking := m.listWindow()
	if got := endPicking - startPicking; got != withoutRows {
		t.Errorf("picking must not cost a list row: got=%d want=%d", got, withoutRows)
	}
}

// The conductor must sit out the restore picker the same way it sits out the
// create and defer prompts: dispatching the client away while the user is
// checking boxes would yank them off the picker mid-decision.
func TestSwModelRestorePickingSuppressesConductor(t *testing.T) {
	snap := swSnapshot{
		Sessions: []swSession{{Name: "api", State: "Idle", Since: time.Unix(100, 0)}},
		Lobby:    "switchboard",
		Clients:  map[string]string{"/dev/ttys001": "switchboard"},
	}
	m := swTestModel()
	m.restore = &swRestoreOffer{picking: true}
	next, _ := m.Update(swSnapshotMsg{snap: snap})
	got := next.(swModel)
	if got.cond.phase != swParked || got.cond.escortee != "" {
		t.Errorf("conductor dispatched while picking: phase=%v escortee=%q", got.cond.phase, got.cond.escortee)
	}
}

func TestSwitchboardShouldAutoRestart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(p, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	stamp, _ := launchBinStampOf(p)
	m := newSwModel("%1")
	m.launchBin, m.launchBinOK = stamp, true
	now := time.Now()
	if m.shouldAutoRestart(now) {
		t.Error("unchanged binary must not restart")
	}
	if err := os.WriteFile(p, []byte("v2-longer"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-time.Minute)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if !m.shouldAutoRestart(now) {
		t.Error("replaced binary must restart a parked lobby")
	}
	for _, tweak := range []func(*swModel){
		func(m *swModel) { m.creating = true },
		func(m *swModel) { m.createBusy = true },
		func(m *swModel) { m.deferring = true },
		func(m *swModel) { m.fleetRestarting = true },
		func(m *swModel) { m.restore = &swRestoreOffer{busy: true} },
		func(m *swModel) { m.restore = &swRestoreOffer{picking: true} },
	} {
		mm := newSwModel("%1")
		mm.launchBin, mm.launchBinOK = stamp, true
		tweak(&mm)
		if mm.shouldAutoRestart(now) {
			t.Errorf("non-quiescent lobby must not restart (%+v)", mm)
		}
	}

	// The conductor's phase is no longer a gate: writeConductHandoff carries
	// phase, escortee and snoozes across the exec, so the busiest lobby is as
	// good a moment to upgrade as a parked one. Requiring swParked meant a user
	// who works inside sessions never got the upgrade at all.
	for _, phase := range []swPhase{swEscorting, swPaused} {
		mm := newSwModel("%1")
		mm.launchBin, mm.launchBinOK = stamp, true
		mm.cond.phase = phase
		mm.cond.escortee = "phenix"
		if !mm.shouldAutoRestart(now) {
			t.Errorf("phase %v must not block a rebuilt binary", phase)
		}
	}
	// Nor is standby: the handoff carries it. Gating on it left a lobby in
	// standby on a days-old binary, web remote included.
	mm := newSwModel("%1")
	mm.launchBin, mm.launchBinOK = stamp, true
	mm.standby = true
	if !mm.shouldAutoRestart(now) {
		t.Error("standby must not block a rebuilt binary")
	}
}

// TestSwitchboardShouldAutoRestartLiveSnooze covers a lobby with a live snooze:
// the user walked an escortee back to the lobby, so conductor.snoozed holds the
// episode they just skipped. This used to block the restart, because a re-exec
// would drop the map and the fresh conductor would escort them straight back
// into that session. The handoff now carries the map across, so the restart
// proceeds and the snooze survives it.
func TestSwitchboardShouldAutoRestartLiveSnooze(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(p, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	stamp, _ := launchBinStampOf(p)
	m := newSwModel("%1")
	m.launchBin, m.launchBinOK = stamp, true
	m.cond.phase = swParked

	if err := os.WriteFile(p, []byte("v2-longer"), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.Add(-time.Minute)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}

	m.cond.snoozed = map[string]swSnooze{"x": {since: time.Unix(100, 0), at: now}}
	if !m.shouldAutoRestart(now) {
		t.Error("a live snooze must not block a rebuilt binary; the handoff carries it")
	}

	// And the snooze must actually survive the trip, or the escort the old gate
	// was protecting against happens anyway.
	path := filepath.Join(t.TempDir(), "handoff.json")
	if err := writeConductHandoff(path, m.cond, false, now); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, _, ok := readConductHandoff(path, now)
	if !ok {
		t.Fatal("handoff not readable")
	}
	if sn, hit := got.snoozed["x"]; !hit || !sn.since.Equal(time.Unix(100, 0)) {
		t.Errorf("snooze lost across the handoff: %#v", got.snoozed)
	}
}

func TestFleetRestartArgs(t *testing.T) {
	sessions := []swSession{
		{Name: "a", HeadPane: "%10"},
		{Name: "b"}, // no head pane recorded: must be skipped, not sent to pane ""
		{Name: "c", HeadPane: "%12"},
	}
	got := swFleetRestartArgs(sessions)
	want := [][]string{
		{"send-keys", "-t", "%10", "R"},
		{"send-keys", "-t", "%12", "R"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d argvs, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if strings.Join(got[i], " ") != strings.Join(want[i], " ") {
			t.Errorf("argv[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestSwitchboardFleetRestartKey(t *testing.T) {
	m := newSwModel("%1")
	got, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	sm := got.(swModel)
	if sm.restart {
		t.Error("ctrl+r must not restart self before the sends complete")
	}
	if !sm.fleetRestarting {
		t.Error("ctrl+r must mark a sweep in flight, so a racing poll can't auto-restart out from under it")
	}
	if cmd == nil {
		t.Fatal("ctrl+r must dispatch the fleet-restart cmd")
	}
	got2, cmd2 := sm.Update(swFleetRestartMsg{})
	sm2 := got2.(swModel)
	if !sm2.restart {
		t.Error("fleet-restart completion must request self-restart")
	}
	if cmd2 == nil {
		t.Error("fleet-restart completion must quit the program")
	}
}

// TestSwitchboardFleetRestartKeyDoublePress covers the case a second ctrl+r
// lands while a sweep is already in flight: dispatching another sweep would
// race two goroutines' send-keys against each other, so the second press
// must be a no-op rather than issuing swRestartFleetCmd again.
func TestSwitchboardFleetRestartKeyDoublePress(t *testing.T) {
	m := newSwModel("%1")
	got, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	sm := got.(swModel)

	got2, cmd2 := sm.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	sm2 := got2.(swModel)
	if cmd2 != nil {
		t.Error("a second ctrl+r while a sweep is in flight must not dispatch another")
	}
	if sm2.restart != sm.restart || !sm2.fleetRestarting {
		t.Errorf("model must be unchanged by the no-op second press: got restart=%v fleetRestarting=%v",
			sm2.restart, sm2.fleetRestarting)
	}
}

func TestSwitchboardFleetRestartKeyInertWhileCreating(t *testing.T) {
	m := newSwModel("%1")
	m.creating = true
	got, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	sm := got.(swModel)
	if sm.restart {
		t.Error("ctrl+r inside the create prompt must be inert")
	}
	if sm.createInput != "" {
		t.Errorf("ctrl+r must not type into the create prompt, got %q", sm.createInput)
	}
}

// The title line carries a mode badge so conduct-vs-standby is readable at a
// glance, not just in the faint status line at the bottom.
func TestSwModeBadge(t *testing.T) {
	cases := []struct {
		name    string
		standby bool
		phase   swPhase
		want    string
	}{
		{"conducting", false, swParked, "CONDUCTING"},
		{"escorting is conducting", false, swEscorting, "CONDUCTING"},
		{"paused", false, swPaused, "PAUSED"},
		{"standby", true, swParked, "STANDBY"},
	}
	for _, c := range cases {
		if got := swModeBadge(c.standby, c.phase); !strings.Contains(got, c.want) {
			t.Errorf("%s: swModeBadge = %q, want it to contain %q", c.name, got, c.want)
		}
	}
}

func TestSwModelViewShowsModeBadge(t *testing.T) {
	m := swTestModel()
	if view := m.View(); !strings.Contains(view, "CONDUCTING") {
		t.Errorf("view missing CONDUCTING badge:\n%s", view)
	}
	m.standby = true
	if view := m.View(); !strings.Contains(view, "STANDBY") {
		t.Errorf("standby view missing STANDBY badge:\n%s", view)
	}
	m.standby = false
	m.cond.phase = swPaused
	if view := m.View(); !strings.Contains(view, "PAUSED") {
		t.Errorf("paused view missing PAUSED badge:\n%s", view)
	}
}

// A session's project color tints its name cell, so a row is identifiable by
// the same color as its tmux status bar and terminal tab.
func TestSwNameStyleTintsWithProjectColor(t *testing.T) {
	got := swNameStyle("b34dff", false).GetForeground()
	if want := lipgloss.Color("#b34dff"); got != want {
		t.Errorf("foreground = %v, want %v", got, want)
	}
}

// @claudemux_color is a tmux user option: anything can write it. A value that
// is not a bare 6-digit hex must render as a plain name rather than reaching
// lipgloss, which would emit a broken escape sequence into the row.
func TestSwNameStyleRejectsNonHexColor(t *testing.T) {
	for _, in := range []string{"", "purple", "#b34dff", "b34df", "b34dfff", "zzzzzz"} {
		if fg := swNameStyle(in, false).GetForeground(); fg != lipgloss.TerminalColor(lipgloss.NoColor{}) {
			t.Errorf("swNameStyle(%q) foreground = %v, want none", in, fg)
		}
	}
}

// Selection must stay legible on every project color, so the highlight wins
// outright rather than compositing with a tint.
func TestSwNameStyleSelectionBeatsProjectColor(t *testing.T) {
	if !swNameStyle("b34dff", true).GetReverse() {
		t.Error("selected name lost its reverse highlight")
	}
	if fg := swNameStyle("b34dff", true).GetForeground(); fg != lipgloss.TerminalColor(lipgloss.NoColor{}) {
		t.Errorf("selected name foreground = %v, want none", fg)
	}
}

// The topic is what the lobby is FOR — it is how you tell one session from
// another when every row says "Thinking". It was rendered in swUnknownStyle,
// the same dim gray the row uses for an age, a model, and a state it could not
// read, which made the one field carrying the answer the quietest thing on the
// line. It carries weight instead.
func TestSwModelViewEmphasizesTheTopic(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(orig)

	m := swTestModel()
	view := m.View()

	if !strings.Contains(view, swTopicStyle.Render("build fixes")) {
		t.Errorf("topic is not rendered with swTopicStyle:\n%s", view)
	}
	if strings.Contains(view, swUnknownStyle.Render("build fixes")) {
		t.Errorf("topic is still rendered in the dim unknown style:\n%s", view)
	}
}

// The topic column yields cells to the columns behind it on a pane too narrow
// for both, rather than shoving the context meters and the model off the right
// edge. It never grows past swTopicColW, because the topic itself is clamped
// to that upstream and the extra cells would be padding.
func TestSwTopicWShrinksOnlyWhenItMust(t *testing.T) {
	for _, tt := range []struct {
		width, reserve, want int
		why                  string
	}{
		{0, 0, swTopicColW, "unmeasured pane keeps the full column"},
		{200, 0, swTopicColW, "wide pane is capped, not grown"},
		{swRowChromeW + swTopicColW, 0, swTopicColW, "exactly enough is enough"},
		{swRowChromeW + swTopicColW - 5, 0, swTopicColW - 5, "five cells short yields five cells"},
		{swRowChromeW + swTopicColMinW, 0, swTopicColMinW, "the floor is reachable"},
		{40, 0, swTopicColMinW, "far too narrow stops at the floor"},
		{swRowChromeW + swTopicColW, 8, swTopicColW - 8, "reserve shrinks the column just like less width would"},
		{swRowChromeW + swTopicColMinW, 8, swTopicColMinW, "reserve cannot push the column below the floor"},
	} {
		if got := swTopicW(tt.width, tt.reserve); got != tt.want {
			t.Errorf("swTopicW(%d, %d) = %d, want %d (%s)", tt.width, tt.reserve, got, tt.want, tt.why)
		}
	}
}

// The whole point of yielding: at a width that cannot fit both, the meters and
// the model survive. This is the case that regressed when the topic first
// moved to the second column with a hard 40-cell width.
func TestSwModelViewKeepsMetersOnANarrowPane(t *testing.T) {
	m := swTestModel() // 100 cells: too narrow for name + full topic + the rest
	if w := swTopicW(m.width, 0); w >= swTopicColW {
		t.Fatalf("swTopicW(%d) = %d; this test needs a width that forces a shrink", m.width, w)
	}
	view := ansi.Strip(m.View())
	for _, want := range []string{"37%", "opus 4.7", "build fixes"} {
		if !strings.Contains(view, want) {
			t.Errorf("narrow lobby dropped %q:\n%s", want, view)
		}
	}
}

// A session that has published no topic yet still has to hold the column
// open. As the LAST field a missing topic simply ended the line; as the second
// field it would pull state, age, context, and model four columns left on that
// row alone and shear the grid — the exact failure the fixed widths exist to
// prevent.
func TestSwModelViewHoldsTheTopicColumnWhenEmpty(t *testing.T) {
	now := time.Now()
	m := newSwModel("%9")
	m.width, m.height = 140, 24
	m.snap = swSnapshot{Sessions: []swSession{
		{Name: "has-topic", State: "Idle", Since: now, Context: 40, Topic: "build fixes", Model: "claude-opus-4-7"},
		{Name: "no-topic", State: "Idle", Since: now, Context: 40, Model: "claude-opus-4-7"},
	}}

	// "Idle" only appears on the fleet rows; the preview box below is titled
	// with the session name, so matching on the name alone would catch it too.
	var rows []string
	for _, l := range strings.Split(ansi.Strip(m.View()), "\n") {
		if strings.Contains(l, "Idle") {
			rows = append(rows, l)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("expected both rows, got %d:\n%s", len(rows), ansi.Strip(m.View()))
	}
	// Both rows put "Idle" at the same cell; a collapsed empty topic cell
	// would move it left on the second.
	first, second := strings.Index(rows[0], "Idle"), strings.Index(rows[1], "Idle")
	if first != second {
		t.Errorf("state column moved when the topic was empty: %d vs %d\n%s\n%s",
			first, second, rows[0], rows[1])
	}
}

// Same rule as the head pane's promptEmphasisStyle: emphasis through weight,
// with no Foreground of its own. The lobby is full-screen over the terminal's
// own background, so a hardcoded light color reads as emphasis on a dark
// terminal and disappears on a light one; the terminal's default foreground is
// the most prominent color available under either.
func TestSwTopicStyleHasNoHardcodedColor(t *testing.T) {
	if !swTopicStyle.GetBold() {
		t.Error("swTopicStyle is not bold, so the topic has no emphasis at all")
	}
	if fg := swTopicStyle.GetForeground(); fg != lipgloss.TerminalColor(lipgloss.NoColor{}) {
		t.Errorf("swTopicStyle sets Foreground(%v); it must stay unset so the terminal default applies", fg)
	}
}

// TestSwModelDeferKeyPromptsThenDefers: d on an undeferred row opens the
// blocker prompt against that row, and enter fires the tmux set. Guarded like
// every other row key — TestSwModelDeferKeyEmptyListNoop covers the
// empty-list side.
func TestSwModelDeferKeyPromptsThenDefers(t *testing.T) {
	m := swTestModel()
	m.sel = 1
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if cmd != nil {
		t.Fatal("d must open the prompt, not fire yet")
	}
	m = next.(swModel)
	if !m.deferring || m.deferName != "web" {
		t.Fatalf("deferring = %v name = %q, want prompt for web", m.deferring, m.deferName)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("CI")})
	m = next.(swModel)
	if view := ansi.Strip(m.View()); !strings.Contains(view, "defer web ◆ blocker: CI") {
		t.Errorf("status line missing the prompt:\n%s", view)
	}
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter must fire the defer cmd")
	}
	if next.(swModel).deferring {
		t.Error("enter must close the prompt")
	}
}

// D on a deferred row re-opens the blocker prompt pre-filled with the
// recorded reason instead of clearing the defer, and the status line and
// footer say "blocker"/"save" rather than "defer".
func TestSwModelShiftDEditsBlocker(t *testing.T) {
	m := swTestModel()
	m.sel = 1
	m.snap.Sessions[1].Deferred = true
	m.snap.Sessions[1].DeferReason = "Ana's review"
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'D'}})
	if cmd != nil {
		t.Fatal("D must open the prompt, not fire yet")
	}
	m = next.(swModel)
	if !m.deferring || !m.deferEditing || m.deferName != "web" {
		t.Fatalf("deferring = %v editing = %v name = %q, want an edit prompt for web", m.deferring, m.deferEditing, m.deferName)
	}
	if m.deferInput != "Ana's review" {
		t.Errorf("deferInput = %q, want the recorded blocker pre-filled", m.deferInput)
	}
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "blocker web ◆ blocker: Ana's review") {
		t.Errorf("status line missing the edit prompt:\n%s", view)
	}
	if !strings.Contains(view, "enter save · tab session · esc cancel") {
		t.Errorf("footer missing the edit wording:\n%s", view)
	}
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter must fire the defer cmd")
	}
	if got := next.(swModel); got.deferring || got.deferEditing {
		t.Error("enter must close the prompt and clear the edit flag")
	}
}

// D on a row that isn't deferred has no blocker to edit: d's prompt, empty,
// and worded as a fresh defer.
func TestSwModelShiftDOnUndeferredIsAnEmptyPrompt(t *testing.T) {
	m := swTestModel()
	m.sel = 1
	m.snap.Sessions[1].DeferReason = "stale"
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'D'}})
	m = next.(swModel)
	if !m.deferring || m.deferEditing || m.deferInput != "" {
		t.Fatalf("deferring = %v editing = %v input = %q, want an empty defer prompt", m.deferring, m.deferEditing, m.deferInput)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "enter defer · tab session · esc cancel") {
		t.Errorf("footer must keep the defer wording:\n%s", view)
	}
}

// D on an empty list is a no-op, guarded like every other row key.
func TestSwModelShiftDEmptyListNoop(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions = nil
	m.sel = 0
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'D'}})
	if cmd != nil {
		t.Error("D on an empty list must issue no cmd")
	}
	if next.(swModel).deferring {
		t.Error("D on an empty list must not open the prompt")
	}
}

// swUndeferModel is swTestModel with "web" selected, deferred on "waiting on
// Ana", and carrying a claude pane in the given published state.
func swUndeferModel(state string) swModel {
	m := swTestModel()
	m.sel = 1
	m.snap.Sessions[1].Deferred = true
	m.snap.Sessions[1].DeferReason = "waiting on Ana"
	m.snap.Sessions[1].ClaudePane = "%2"
	m.snap.Sessions[1].State = state
	return m
}

func swKeyRunes(m swModel, s string) swModel {
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	return next.(swModel)
}

func swOpenUndefer(t *testing.T, state string) swModel {
	t.Helper()
	m := swUndeferModel(state)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if cmd != nil {
		t.Fatal("d must open the prompt without a command")
	}
	return next.(swModel)
}

func TestUndeferOpensPrompt(t *testing.T) {
	m := swOpenUndefer(t, "Idle")
	if !m.deferring || !m.deferClearing || m.deferWas != "waiting on Ana" || m.deferName != "web" {
		t.Fatalf("deferring=%v clearing=%v was=%q name=%q", m.deferring, m.deferClearing, m.deferWas, m.deferName)
	}
}

func TestUndeferEscKeepsDefer(t *testing.T) {
	m := swKeyRunes(swOpenUndefer(t, "Idle"), "ok")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	got := next.(swModel)
	if cmd != nil || got.deferring || got.deferClearing || got.deferWas != "" {
		t.Errorf("esc: cmd=%v deferring=%v clearing=%v was=%q, want a closed prompt and no command", cmd != nil, got.deferring, got.deferClearing, got.deferWas)
	}
}

func TestUndeferEmptyEnterClearsSilently(t *testing.T) {
	for _, typed := range []string{"", "   "} {
		m := swKeyRunes(swOpenUndefer(t, "Idle"), typed)
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if got := next.(swModel); got.deferring || got.deferClearing || cmd == nil {
			t.Errorf("typed %q: deferring=%v clearing=%v cmd=%v, want closed prompt and a clear cmd", typed, got.deferring, got.deferClearing, cmd != nil)
		}
	}
}

func TestUndeferEnterSends(t *testing.T) {
	m := swKeyRunes(swOpenUndefer(t, "Idle"), "ok")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := next.(swModel); got.deferring || got.deferClearing || cmd == nil {
		t.Errorf("deferring=%v clearing=%v cmd=%v, want closed prompt and a cmd", got.deferring, got.deferClearing, cmd != nil)
	}
}

func TestUndeferBlockedHoldsInput(t *testing.T) {
	m := swKeyRunes(swOpenUndefer(t, "Awaiting"), "ok")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := next.(swModel)
	if cmd != nil || !got.deferring || got.deferInput != "ok" {
		t.Fatalf("cmd=%v deferring=%v input=%q, want the prompt held with its input", cmd != nil, got.deferring, got.deferInput)
	}
	if view := ansi.Strip(got.View()); !strings.Contains(view, "can't send: on a permission prompt") {
		t.Errorf("footer missing the reason:\n%s", view)
	}
}

func TestUndeferBoundToNameAcrossReorder(t *testing.T) {
	m := swKeyRunes(swOpenUndefer(t, "Idle"), "ok")
	s := m.snap.Sessions
	m.snap.Sessions = []swSession{s[2], s[1], s[0]}
	m.sel = 0
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := next.(swModel); got.deferring || cmd == nil {
		t.Errorf("deferring=%v cmd=%v, want closed prompt and a cmd", got.deferring, cmd != nil)
	}
}

func TestUndeferSessionAlreadyClear(t *testing.T) {
	m := swKeyRunes(swOpenUndefer(t, "Idle"), "ok")
	m.snap.Sessions[1].Deferred = false
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := next.(swModel); got.deferring || cmd == nil {
		t.Errorf("deferring=%v cmd=%v, want closed prompt and a cmd", got.deferring, cmd != nil)
	}
}

func TestUndeferSessionGone(t *testing.T) {
	m := swKeyRunes(swOpenUndefer(t, "Idle"), "ok")
	m.snap.Sessions = []swSession{m.snap.Sessions[0], m.snap.Sessions[2]}
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := next.(swModel); got.deferring || got.deferClearing || cmd != nil {
		t.Errorf("deferring=%v clearing=%v cmd=%v, want a closed prompt and no command", got.deferring, got.deferClearing, cmd != nil)
	}
}

// Sending text holds the conductor so it cannot carry the user into the
// session they just unblocked; the silent blank-enter clear sets no hold.
func TestUndeferHoldSetOnlyWhenSending(t *testing.T) {
	before := time.Now()
	sent, _ := swKeyRunes(swOpenUndefer(t, "Idle"), "ok").Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := sent.(swModel).undeferHoldUntil; got.Before(before.Add(undeferHold)) {
		t.Errorf("hold = %v after a send, want at least %v", got, before.Add(undeferHold))
	}
	blank, _ := swOpenUndefer(t, "Idle").Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := blank.(swModel).undeferHoldUntil; !got.IsZero() {
		t.Errorf("hold = %v after a blank enter, want none", got)
	}
	// A blocked send keeps the prompt open and holds nothing.
	blocked, _ := swKeyRunes(swOpenUndefer(t, "Awaiting"), "ok").Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := blocked.(swModel).undeferHoldUntil; !got.IsZero() {
		t.Errorf("hold = %v after a blocked enter, want none", got)
	}
}

func TestUndeferHeld(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	if m.undeferHeld(now) {
		t.Error("a fresh model must not be held")
	}
	m.undeferHoldUntil = now.Add(time.Second)
	if !m.undeferHeld(now) {
		t.Error("before the deadline the conductor must be held")
	}
	if m.undeferHeld(now.Add(time.Second)) {
		t.Error("at the deadline the hold must be over")
	}
}

// While the hold is live the conductor sits out a poll that would dispatch it,
// as it does for the prompts; once it lapses the same poll dispatches.
func TestUndeferHoldSuppressesConductor(t *testing.T) {
	snap := swSnapshot{
		Sessions: []swSession{{Name: "api", State: "Idle", Since: time.Unix(100, 0)}},
		Lobby:    "switchboard",
		Clients:  map[string]string{"/dev/ttys001": "switchboard"},
	}
	m := swTestModel()
	m.undeferHoldUntil = time.Now().Add(time.Minute)
	next, _ := m.Update(swSnapshotMsg{snap: snap})
	if got := next.(swModel); got.cond.phase != swParked || got.cond.escortee != "" {
		t.Errorf("conductor dispatched during the hold: phase=%v escortee=%q", got.cond.phase, got.cond.escortee)
	}
	m.undeferHoldUntil = time.Now().Add(-time.Second)
	next, _ = m.Update(swSnapshotMsg{snap: snap})
	if got := next.(swModel); got.cond.phase == swParked && got.cond.escortee == "" {
		t.Error("conductor did not dispatch once the hold lapsed")
	}
}

// D opens the plain blocker prompt, so it must not inherit a stale clearing
// flag or blocker from an earlier undefer.
func TestDeferEditKeyResetsUndeferState(t *testing.T) {
	m := swUndeferModel("Idle")
	m.deferClearing, m.deferWas = true, "stale"
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'D'}})
	if got := next.(swModel); !got.deferring || got.deferClearing || got.deferWas != "" {
		t.Errorf("deferring=%v clearing=%v was=%q, want an edit prompt with no undefer state", got.deferring, got.deferClearing, got.deferWas)
	}
}

func TestUndeferViewPrompt(t *testing.T) {
	view := ansi.Strip(swOpenUndefer(t, "Idle").View())
	for _, want := range []string{"undefer web", "◆ unblocked: ", "enter undefer · esc cancel"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
}

// The blocker leads a deferred row's detail line; a deferred row with no
// summary or prompt still gets a detail line for it, and the row count agrees.
func TestSwDetailLineShowsDeferReason(t *testing.T) {
	sess := swSession{Name: "api", Deferred: true, DeferReason: "Ana's review", Summary: "fixing"}
	if got := ansi.Strip(swDetailLine(sess, false)); got != "Ana's review · fixing" {
		t.Errorf("swDetailLine = %q", got)
	}
	bare := swSession{Name: "web", Deferred: true, DeferReason: "CI"}
	if swSessionRows(bare, false) != 2 {
		t.Error("a deferred row with a blocker needs its detail line counted")
	}
	stale := swSession{Name: "web", DeferReason: "CI"}
	if swDetailLine(stale, false) != "" || swSessionRows(stale, false) != 1 {
		t.Error("a reason without the defer mark must not render")
	}
}

// The deferred rows are parked below a labelled rule, so the boundary between
// the sessions the conductor can drive to and the ones it never will is
// visible without reading every badge down the column.
func TestSwModelViewDrawsDeferredDivider(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions[2].Deferred = true // scratch, already last
	m.snap.Sessions = swArrangeFamilies(m.snap.Sessions)
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	row := -1
	for i, l := range lines {
		if strings.Contains(l, "scratch") {
			row = i
			break
		}
	}
	if row <= 0 {
		t.Fatalf("could not find scratch's row:\n%s", strings.Join(lines, "\n"))
	}
	if !strings.Contains(lines[row-1], swDividerLabel) {
		t.Errorf("the line above the first deferred row must be the divider, got %q", lines[row-1])
	}
	if got := strings.Count(strings.Join(lines, "\n"), swDividerLabel); got != 1 {
		t.Errorf("the divider must be drawn once, found %d", got)
	}
}

func TestSwModelViewNoDividerWithoutDeferred(t *testing.T) {
	m := swTestModel()
	if view := ansi.Strip(m.View()); strings.Contains(view, swDividerLabel) {
		t.Errorf("a fleet with nothing deferred needs no divider:\n%s", view)
	}
}

// A divider above the very first row would separate the deferred sessions
// from nothing at all — it is a boundary, not a heading.
func TestSwModelViewNoDividerWhenEveryRowIsDeferred(t *testing.T) {
	m := swTestModel()
	for i := range m.snap.Sessions {
		m.snap.Sessions[i].Deferred = true
	}
	if view := ansi.Strip(m.View()); strings.Contains(view, swDividerLabel) {
		t.Errorf("an all-deferred fleet needs no divider:\n%s", view)
	}
}

// The divider costs a line, so the list budget has to pay for it: unpaid, a
// full pane renders one row too many and pushes the footer off the bottom.
func TestSwModelViewDividerCountedInListBudget(t *testing.T) {
	m := swPreviewModel()
	m.height = 20
	var sessions []swSession
	for i := 0; i < 30; i++ {
		sessions = append(sessions, swSession{
			Name: fmt.Sprintf("sess-%02d", i), State: "Idle", Context: -1, ClaudePane: "%2",
			Deferred: i >= 25,
		})
	}
	m.snap.Sessions = swArrangeFamilies(sessions)
	m.sel = 27 // scrolled to the bottom, where the divider is on screen
	raw := m.View()
	if !strings.Contains(ansi.Strip(raw), swDividerLabel) {
		t.Fatalf("expected the divider on screen at this selection:\n%s", ansi.Strip(raw))
	}
	if got := len(strings.Split(raw, "\n")); got > m.height {
		t.Errorf("view is %d lines, want at most %d", got, m.height)
	}
}

// Deferring a session moves its row, and the selection must ride along with
// the session the user was looking at rather than staying on an index that
// now holds somebody else.
func TestSwModelSnapshotKeepsSelectionOnTheSameSession(t *testing.T) {
	m := swTestModel()
	m.sel = 1 // web
	snap := m.snap
	snap.Sessions = []swSession{
		{Name: "api", State: "Idle", Context: -1},
		{Name: "scratch", Context: -1},
		{Name: "web", State: "Thinking", Context: -1, Deferred: true},
	}
	next, _ := m.Update(swSnapshotMsg{snap: snap, at: time.Now()})
	nm := next.(swModel)
	if got := nm.snap.Sessions[nm.sel].Name; got != "web" {
		t.Errorf("selection landed on %q, want web", got)
	}
}

// A selected session that leaves the fleet has no row to follow: the
// selection stays where it was, clamped to the shortened list.
func TestSwModelSnapshotSelectionSurvivesVanishedSession(t *testing.T) {
	m := swTestModel()
	m.sel = 2 // scratch
	snap := m.snap
	snap.Sessions = []swSession{
		{Name: "api", State: "Idle", Context: -1},
		{Name: "web", State: "Thinking", Context: -1},
	}
	next, _ := m.Update(swSnapshotMsg{snap: snap, at: time.Now()})
	if got := next.(swModel).sel; got != 1 {
		t.Errorf("sel = %d, want 1 (clamped to the shortened fleet)", got)
	}
}

func TestSwModelDeferKeyEmptyListNoop(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions = nil
	m.sel = 0
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if cmd != nil {
		t.Error("d on an empty list must be a no-op")
	}
}

// swDeferNarrowestW is the narrowest pane a deferred row fits in whole: the
// fixed chrome, the topic column at its floor, and the DEFER badge. Derived
// rather than written down, so it moves with the layout — it was 97 before
// the emoji marker and badge columns added four cells to the chrome.
func swDeferNarrowestW() int {
	return swRowChromeW + swTopicColMinW + lipgloss.Width(swDeferBadgeText(swSession{}))
}

func TestSwModelViewShowsDeferBadge(t *testing.T) {
	// A pane three cells above swDeferNarrowestW is deliberate here: narrow
	// enough that the topic column fills the rest of the pane (see
	// TestSwModelViewKeepsMetersOnANarrowPane), which is exactly the width
	// that used to make swTopicW leave the DEFER badge no room and let
	// clipLine drop it. A wide pane like 140 never exercised that path.
	m := swTestModel()
	m.width = swDeferNarrowestW() + 3
	m.snap.Sessions[0].Deferred = true
	view := ansi.Strip(m.View())
	var row string
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "api") {
			row = l
			break
		}
	}
	if row == "" {
		t.Fatalf("could not find api's row:\n%s", view)
	}
	if !strings.HasSuffix(row, "DEFER ") {
		t.Errorf("deferred row missing full DEFER badge at the end:\n%q", row)
	}
}

// A handoff's wait mark wears WAIT where the user's defer wears DEFER.
func TestSwModelViewHandoffWaitBadge(t *testing.T) {
	m := swTestModel()
	m.width = swDeferNarrowestW() + 3
	m.snap.Sessions[0].Deferred = true
	m.snap.Sessions[0].DeferWait = true
	view := ansi.Strip(m.View())
	var row string
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "api") {
			row = l
			break
		}
	}
	if row == "" {
		t.Fatalf("could not find api's row:\n%s", view)
	}
	if !strings.HasSuffix(row, " WAIT ") || strings.Contains(row, "DEFER") {
		t.Errorf("handoff-deferred row should end with WAIT, not DEFER:\n%q", row)
	}
}

// The badge must survive across a sweep of widths, not just the default one:
// swTopicW's reserve has to hold everywhere the topic column is still
// shrinking (100), right up to where it caps out at swTopicColW and the
// reserve is the only thing standing between the badge and clipLine (120).
// 97 is the narrowest width at which the badge can appear at all — below it
// even the topic's own floor (swTopicColMinW) leaves no room, a pane too
// narrow for this row's other columns regardless of defer, and outside what
// this fix is about.
func TestSwModelViewDeferBadgeSurvivesNarrowWidths(t *testing.T) {
	for _, width := range []int{swDeferNarrowestW(), swDeferNarrowestW() + 3, 120} {
		m := swTestModel()
		m.width = width
		m.snap.Sessions[0].Deferred = true
		view := ansi.Strip(m.View())
		var row string
		for _, l := range strings.Split(view, "\n") {
			if strings.Contains(l, "api") {
				row = l
				break
			}
		}
		if row == "" {
			t.Fatalf("width %d: could not find api's row:\n%s", width, view)
		}
		if !strings.HasSuffix(row, "DEFER ") {
			t.Errorf("width %d: deferred row does not end with the full DEFER badge (partial or dropped):\n%q", width, row)
		}
	}
}

func TestSwModelViewNormalRowHasNoDeferMarkerOrBadge(t *testing.T) {
	m := swTestModel()
	view := ansi.Strip(m.View())
	var row string
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "api") {
			row = l
			break
		}
	}
	if row == "" {
		t.Fatalf("could not find api's row:\n%s", view)
	}
	if strings.Contains(row, "◆") {
		t.Errorf("non-deferred row must not show the ◆ marker:\n%q", row)
	}
	if strings.Contains(row, "DEFER") {
		t.Errorf("non-deferred row must not show the DEFER badge:\n%q", row)
	}
}

// The row's front carries no attention marker any more: a deferred, waiting
// session says so with its DEFER badge and its state cell, and the gutter
// stays blank beside a lone session.
func TestSwModelViewDeferredWaitingSessionHasNoMarker(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions[1].State = "Idle"
	m.snap.Sessions[1].Deferred = true
	view := ansi.Strip(m.View())
	var row string
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "web") {
			row = l
			break
		}
	}
	if row == "" {
		t.Fatalf("could not find web's row:\n%s", view)
	}
	if strings.ContainsAny(row, "◆●") {
		t.Errorf("row must carry no ◆ or ● marker:\n%q", row)
	}
	if !strings.Contains(row, "Idle") || !strings.Contains(row, "DE") {
		t.Errorf("row must still show its state and its DEFER badge:\n%q", row)
	}
}

func TestSwModelFooterMentionsDefer(t *testing.T) {
	m := swTestModel()
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "d defer") {
		t.Errorf("footer missing \"d defer\":\n%s", view)
	}
}

// TestSwDeferTargetUsesHeadPane pins the lobby's set-option target to the
// session's head pane id, never its name. A bare name is a target-PANE to
// tmux, which tries a window-name prefix match in the caller's own session
// before it tries session names — and the lobby's own window is called
// "ondeck-head", so a session named "claudemux" resolved to the lobby's
// window and the toggle silently landed on the switchboard session.
func TestSwDeferTargetUsesHeadPane(t *testing.T) {
	got := swDeferTarget(swSession{Name: "claudemux", HeadPane: "%25"})
	if got != "%25" {
		t.Fatalf("target = %q, want the head pane id", got)
	}
	// No head pane recorded: fall back to the explicit session form, which
	// tmux resolves as a session and nothing else.
	got = swDeferTarget(swSession{Name: "claudemux"})
	if got != "claudemux:" {
		t.Fatalf("fallback target = %q, want %q", got, "claudemux:")
	}
}

// A session name that prefixes the lobby's window name ("ondeck-head")
// must not be handed to tmux bare — see swDeferTarget's comment and
// docs/superpowers/specs/2026-09-17-tmux-target-resolution-and-lobby-restart.md.
func TestSwSwitchTargetIsSessionScoped(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"claudemux", "claudemux:"},
		{"gh-hud", "gh-hud:"},
		{"switchboard", "switchboard:"},
	} {
		if got := swSwitchTarget(tc.in); got != tc.want {
			t.Errorf("swSwitchTarget(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// An empty session is not a target at all; passing ":" to tmux would resolve to
// the caller's own current session, which is exactly the bug being fixed.
func TestSwSwitchTargetEmpty(t *testing.T) {
	if got := swSwitchTarget(""); got != "" {
		t.Errorf("swSwitchTarget(\"\") = %q, want \"\"", got)
	}
}

// A standby lobby still has to know which client it is driving: the user's
// terminal can be restarted (new tmux client, new tty) while standby is on,
// and enter/esc must move the client that exists now, not the one that went
// away. The conductor's step() — which normally re-resolves the client —
// never runs in standby, so the poll has to keep the client current itself.
func TestSwModelStandbyReadoptsReplacedClient(t *testing.T) {
	m := swTestModel()
	m.standby = true
	m.cond.phase = swPaused
	// The old client (/dev/ttys001) is gone; a new one sits on the lobby.
	snap := swSnapshot{
		Sessions: m.snap.Sessions,
		Lobby:    "switchboard",
		Clients:  map[string]string{"/dev/ttys018": "switchboard"},
	}
	next, _ := m.Update(swSnapshotMsg{snap: snap})
	m = next.(swModel)
	if m.cond.client != "/dev/ttys018" {
		t.Fatalf("standby poll must adopt the replacement client, got %q", m.cond.client)
	}
	if !m.standby {
		t.Error("re-adopting the client must not leave standby")
	}
	m.sel = 1
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd == nil {
		t.Error("enter after the client was replaced must produce a switch cmd")
	}
}

// The gutter is a family's bar and nothing else: the root's color on every
// member of a family, blank beside a lone session or when the color is junk
// (a tmux option can hold anything). Every answer is exactly one cell, so the
// columns after it never move.
func TestSwGutter(t *testing.T) {
	tests := []struct {
		name string
		sess swSession
		want string
	}{
		{"family member", swSession{FamilyColor: "b34dff"}, swGutterGlyph},
		{"lone session", swSession{Color: "b34dff"}, " "},
		{"junk color", swSession{FamilyColor: "purple"}, " "},
		{"waiting lone session has no marker", swSession{State: "Idle"}, " "},
		{"deferred lone session has no marker", swSession{State: "Idle", Deferred: true}, " "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := swGutter(tt.sess)
			if ansi.Strip(got) != tt.want {
				t.Errorf("swGutter = %q, want %q", ansi.Strip(got), tt.want)
			}
			if w := lipgloss.Width(got); w != swGutterW {
				t.Errorf("width(swGutter) = %d, want %d", w, swGutterW)
			}
		})
	}
}

// The action glyph sits with the action word, in the state cell, and an
// unknown state keeps a blank glyph slot so its word starts where every other
// row's does.
func TestSwStateText(t *testing.T) {
	tests := []struct{ state, want string }{
		{"Thinking", "🧠 Thinking"},
		{"Idle", "🔔 Idle"},
		{"Tool:Bash", "🔧 Tool:Bash"},
		{"Tool:AskUserQuestion", "🙋 Tool:AskUserQuestion"},
		{"", "   unknown"},
	}
	for _, tt := range tests {
		if got := swStateText(tt.state); got != tt.want {
			t.Errorf("swStateText(%q) = %q, want %q", tt.state, got, tt.want)
		}
	}
}

// In the rendered row, the action glyph is beside the word in the middle of
// the row, not at the front beside the project badge.
func TestSwViewPutsActionGlyphWithStateWord(t *testing.T) {
	m := swTestModel()
	m.width = 140
	m.snap.Sessions[1].Emoji = "🐝"
	view := ansi.Strip(m.View())
	var row string
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, " web ") {
			row = l
		}
	}
	if !strings.Contains(row, "🧠 Thinking") {
		t.Errorf("web row = %q, want the glyph beside its state word", row)
	}
	if strings.HasPrefix(strings.TrimLeft(row, " "), "🧠") {
		t.Errorf("web row = %q, still leads with the action glyph", row)
	}
}

// A project badge sits between the marker and the name, and a session without
// one keeps the slot blank: the name column starts at the same display cell on
// every row, badge or no badge.
func TestSwViewShowsBadgeAndHoldsNameColumn(t *testing.T) {
	m := swTestModel()
	m.snap.Sessions[0].Emoji = "🧵"
	view := m.View()
	if !strings.Contains(view, "🧵 api") {
		t.Fatalf("view missing the badged name:\n%s", view)
	}
	nameCol := func(name string) int {
		for _, line := range strings.Split(view, "\n") {
			if i := strings.Index(line, name+" "); i >= 0 && strings.Contains(line, "  ") {
				return lipgloss.Width(line[:i])
			}
		}
		t.Fatalf("no row for %q:\n%s", name, view)
		return -1
	}
	if api, web := nameCol("api"), nameCol("web"); api != web {
		t.Errorf("name column: api at %d, web at %d — want the same cell", api, web)
	}
	for _, line := range strings.Split(view, "\n") {
		if w := lipgloss.Width(line); w > m.width {
			t.Errorf("line is %d cells, wider than the %d-cell pane: %q", w, m.width, line)
		}
	}
}

func TestSwSnapshotPublishesToWebFleet(t *testing.T) {
	m := swTestModel()
	m.web = newWebFleet()
	next, _ := m.Update(swSnapshotMsg{snap: m.snap, at: time.Now()})
	if v := next.(swModel).web.view(); len(v.Sessions) != 3 {
		t.Fatalf("web fleet after a snapshot has %d sessions, want 3", len(v.Sessions))
	}
	// A tmux error keeps the old fleet on the page rather than blanking it.
	next, _ = next.(swModel).Update(swSnapshotMsg{at: time.Now(), err: errors.New("tmux is wedged")})
	if v := next.(swModel).web.view(); len(v.Sessions) != 3 {
		t.Errorf("a failed poll must not empty the web fleet, got %d sessions", len(v.Sessions))
	}
}

func TestSwViewShowsWebAddressOrError(t *testing.T) {
	m := swTestModel()
	m.webAddr = "100.64.0.15:7474"
	if out := m.View(); !strings.Contains(out, "http://100.64.0.15:7474/") {
		t.Errorf("title must show the page URL; got first line %q", strings.SplitN(out, "\n", 2)[0])
	}
	m.webAddr = ""
	m.webErr = "listen tcp 100.64.0.15:7474: bind: address already in use"
	out := m.View()
	if !strings.Contains(out, "web: listen tcp") {
		t.Errorf("title must show the web error; got first line %q", strings.SplitN(out, "\n", 2)[0])
	}
	next, _ := m.Update(swSnapshotMsg{snap: m.snap, at: time.Now()})
	if !strings.Contains(next.(swModel).View(), "web: listen tcp") {
		t.Error("the web error must survive a successful poll (unlike lastErr)")
	}
}

// The Cloudflare URL sits beside the local one, and is the first thing
// dropped when the title row is too narrow for both.
func TestSwViewShowsCloudflareAddress(t *testing.T) {
	m := swTestModel()
	m.webAddr = "127.0.0.1:7474"
	m.webPublic = "fleet.example.com"
	m.width = 200
	first := strings.SplitN(m.View(), "\n", 2)[0]
	if !strings.Contains(first, "http://127.0.0.1:7474/") || !strings.Contains(first, "https://fleet.example.com/") {
		t.Errorf("wide title must show both URLs; got %q", first)
	}
	m.width = lipgloss.Width(first) - 1
	first = strings.SplitN(m.View(), "\n", 2)[0]
	if strings.Contains(first, "fleet.example.com") {
		t.Errorf("narrow title must drop the Cloudflare URL; got %q", first)
	}
	if !strings.Contains(first, "http://127.0.0.1:7474/") {
		t.Errorf("narrow title must keep the local URL; got %q", first)
	}
}

// The divider follows where a row is drawn (FamilyGroup), not what the
// session is on its own: a deferred parent with a live child stays in the
// active block, and a deferred child under it must not draw a deferred rule.
func TestSwDividerAtUsesFamilyGroup(t *testing.T) {
	sessions := []swSession{
		{Name: "remix-3", FamilyGroup: swGroupActive},
		{Name: "iai-admin", Deferred: true, FamilyGroup: swGroupActive},
		{Name: "beejax", Deferred: true, Depth: 1, FamilyGroup: swGroupActive},
		{Name: "digiscreener", Deferred: true, FamilyGroup: swGroupDeferred},
	}
	for i := 0; i < 3; i++ {
		if got := swDividerAt(sessions, i); got != "" {
			t.Errorf("swDividerAt(%d) = %q, want none", i, got)
		}
	}
	if got := swDividerAt(sessions, 3); got != swDividerLabel {
		t.Errorf("swDividerAt(3) = %q, want %q", got, swDividerLabel)
	}
}

// The orphan tag leads the detail line, ahead of the summary.
func TestSwDetailLineOrphanTagLeads(t *testing.T) {
	got := ansi.Strip(swDetailLine(swSession{From: "iai-admin", Summary: "x"}, false))
	if !strings.HasPrefix(got, "← iai-admin · x") {
		t.Errorf("detail line = %q, want it to start with the orphan tag", got)
	}
	if got := ansi.Strip(swDetailLine(swSession{Summary: "x"}, false)); strings.Contains(got, "←") {
		t.Errorf("no parent, yet detail line = %q", got)
	}
}

// swCol is the display column where sub starts in line (bytes are not cells:
// a tree glyph is three bytes and one cell).
func swCol(line, sub string) int {
	i := strings.Index(line, sub)
	if i < 0 {
		return -1
	}
	return lipgloss.Width(line[:i])
}

// A child's tree prefix is drawn ahead of its emoji, so the child steps right
// at the row's left edge; its width comes out of the name column, so every
// later column starts at the same cell on the parent's line and the child's.
func TestViewIndentsChildrenAndKeepsGrid(t *testing.T) {
	now := time.Now()
	m := newSwModel("%9")
	m.width, m.height = 140, 24
	m.snap = swSnapshot{Sessions: swArrangeFamilies([]swSession{
		{Name: "parent", State: "Idle", Since: now, Context: 40, Topic: "ptopic", Created: 10, Model: "claude-opus-4-7"},
		{Name: "child", State: "Idle", Since: now, Context: 40, Topic: "ctopic", Created: 20,
			Parent: "parent", ParentCreated: 10, Model: "claude-opus-4-7", Summary: "kid summary"},
	})}
	var pl, cl string
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	for i, l := range lines {
		switch {
		case strings.Contains(l, "ptopic"):
			pl = l
		case strings.Contains(l, "ctopic"):
			cl = l
			// The detail text starts in the child's own name column.
			if i+1 < len(lines) && swCol(lines[i+1], "kid summary") != swCol(l, "child") {
				t.Errorf("child detail line = %q, want its text under the child's name in %q", lines[i+1], l)
			}
		}
	}
	if !strings.HasPrefix(cl, strings.Repeat(" ", 1+swGutterW+1)+"└ ") {
		t.Fatalf("child line does not open with its tree glyph: %q", cl)
	}
	if d := swCol(cl, "child") - swCol(pl, "parent"); d != 2 {
		t.Errorf("child name sits %d cells right of the parent's, want 2:\n%s\n%s", d, pl, cl)
	}
	pw := lipgloss.Width(pl[:strings.Index(pl, "ptopic")])
	cw := lipgloss.Width(cl[:strings.Index(cl, "ctopic")])
	if pw != cw {
		t.Errorf("topic column at %d on parent, %d on child:\n%s\n%s", pw, cw, pl, cl)
	}
}

// Nesting deeper than the name column is wide must not shear the grid: the
// prefix loses its leading cells first and the name keeps at least one.
func TestViewDeepNestingKeepsGrid(t *testing.T) {
	now := time.Now()
	m := newSwModel("%9")
	m.width, m.height = 160, 60
	var chain []swSession
	for i := 0; i < 15; i++ {
		s := swSession{Name: fmt.Sprintf("n%02d", i), State: "Idle", Since: now, Context: 40,
			Topic: fmt.Sprintf("t%02dtopic", i), Created: int64(i + 1), Model: "claude-opus-4-7"}
		if i > 0 {
			s.Parent, s.ParentCreated = fmt.Sprintf("n%02d", i-1), int64(i)
		}
		chain = append(chain, s)
	}
	m.snap = swSnapshot{Sessions: swArrangeFamilies(chain)}
	if d := m.snap.Sessions[14].Depth; d*2 <= swNameColW {
		t.Fatalf("depth %d is not deep enough to overflow the %d-cell name column", d, swNameColW)
	}
	var rl, dl string
	for _, l := range strings.Split(ansi.Strip(m.View()), "\n") {
		switch {
		case strings.Contains(l, "t00topic"):
			rl = l
		case strings.Contains(l, "t14topic"):
			dl = l
		}
	}
	if rl == "" || dl == "" {
		t.Fatalf("rows not found:\n%s", ansi.Strip(m.View()))
	}
	rw := lipgloss.Width(rl[:strings.Index(rl, "t00topic")])
	dw := lipgloss.Width(dl[:strings.Index(dl, "t14topic")])
	if rw != dw {
		t.Errorf("topic column at %d on the root, %d on the deepest row:\n%s\n%s", rw, dw, rl, dl)
	}
	if !strings.Contains(dl, "n14") && !strings.Contains(dl, "…") {
		t.Errorf("deepest row lost its name cell: %q", dl)
	}
}

// A detail line continues the tree's vertical bars: an earlier sibling's
// detail line keeps the bar down to the next sibling's tee, and a parent's
// detail line carries a bar down into its first child.
func TestViewDetailLinesContinueTreeBars(t *testing.T) {
	now := time.Now()
	m := newSwModel("%9")
	m.width, m.height = 140, 30
	row := func(name string, created int64, parent string, pcreated int64) swSession {
		return swSession{Name: name, State: "Idle", Since: now, Context: 40, Topic: name + "-topic",
			Created: created, Parent: parent, ParentCreated: pcreated, Model: "claude-opus-4-7",
			Summary: name + " summary"}
	}
	m.snap = swSnapshot{Sessions: swArrangeFamilies([]swSession{
		row("root", 10, "", 0),
		row("mid", 20, "root", 10),
		row("a", 30, "mid", 20),
		row("b", 40, "mid", 20),
	})}
	// No Color on these rows, so the gutter is blank: the lead is three
	// spaces, then the bars, then the text at the row's own name column.
	ind := strings.Repeat(" ", 1+swGutterW+1)
	want := map[string]string{
		"root summary": ind + "│  root summary",
		"mid summary":  ind + "  │  mid summary",
		"a summary":    ind + "  │    a summary",
		"b summary":    ind + "       b summary",
	}
	for _, l := range strings.Split(ansi.Strip(m.View()), "\n") {
		for k, w := range want {
			if strings.Contains(l, k) {
				if !strings.HasPrefix(l, w) {
					t.Errorf("detail line = %q, want prefix %q", l, w)
				}
				delete(want, k)
			}
		}
	}
	for k := range want {
		t.Errorf("no detail line for %q", k)
	}
}

// A deferred row's blocker sits after its DEFER badge on line 1 when the pane
// has room for all of it, and the row then needs no detail line for it; on a
// pane too narrow it falls back to line 2, in the defer hue either way.
func TestViewDeferReasonInlineWhenRoom(t *testing.T) {
	now := time.Now()
	sess := swSession{Name: "api", State: "Idle", Since: now, Context: 40, Topic: "atopic",
		Model: "claude-opus-4-7", Deferred: true, DeferReason: "Ana's review"}
	render := func(width int) []string {
		m := newSwModel("%9")
		m.width, m.height = width, 24
		m.snap = swSnapshot{Sessions: []swSession{sess}}
		return strings.Split(ansi.Strip(m.View()), "\n")
	}
	find := func(lines []string) (int, string) {
		for i, l := range lines {
			if strings.Contains(l, "atopic") {
				return i, l
			}
		}
		t.Fatal("row not rendered")
		return 0, ""
	}

	wide := render(220)
	i, l := find(wide)
	if !strings.HasSuffix(strings.TrimRight(l, " "), " DEFER  Ana's review") {
		t.Errorf("wide line 1 = %q, want the blocker after the badge", l)
	}
	if i+1 < len(wide) && strings.Contains(wide[i+1], "Ana's review") {
		t.Errorf("blocker drawn twice; line 2 = %q", wide[i+1])
	}

	narrow := render(swRowChromeW + swTopicColMinW + 8)
	i, l = find(narrow)
	if strings.Contains(l, "Ana's review") {
		t.Errorf("narrow line 1 = %q, want the blocker on line 2", l)
	}
	if i+1 >= len(narrow) || !strings.Contains(narrow[i+1], "Ana's review") {
		t.Errorf("narrow pane lost the blocker")
	}

	if !strings.Contains(swDetailLine(sess, false), swDeferStyle.Render("Ana's review")) {
		t.Error("line-2 blocker is not in the defer hue")
	}
}

// The selection bar runs the full width of the pane, under every cell, and
// survives the resets each styled cell ends with.
func TestSwHighlightRowSpansTheRow(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(orig)

	line := " " + swWaitStyle.Render("waiting") + " " + swUnknownStyle.Render("3m")
	got := swHighlightRow(line, 40)

	if w := lipgloss.Width(got); w != 40 {
		t.Errorf("highlighted row is %d cells wide, want 40", w)
	}
	open, _, _ := strings.Cut(lipgloss.NewStyle().Background(swSelRowBG).Render("x"), "x")
	if !strings.HasPrefix(got, open) {
		t.Errorf("row does not open with the selection background: %q", got)
	}
	// Every reset inside the row is followed by the background again, so no
	// cell after the first styled one falls back to the terminal default.
	for _, part := range strings.Split(got, "\x1b[0m")[1:] {
		if part != "" && !strings.HasPrefix(part, open) {
			t.Errorf("background not re-asserted after a reset: %q", got)
			break
		}
	}
	if !strings.Contains(got, swWaitStyle.Render("waiting")[:len(swWaitStyle.Render("waiting"))-len("\x1b[0m")]) {
		t.Errorf("cell foreground lost under the highlight: %q", got)
	}
}

// Without a color profile there is no bar to draw; the row is left alone.
func TestSwHighlightRowNoColorIsANoop(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	defer lipgloss.SetColorProfile(orig)

	if got := swHighlightRow(" plain row", 40); got != " plain row" {
		t.Errorf("swHighlightRow without color = %q, want the row untouched", got)
	}
}

// A message that could not be typed leaves the session deferred: the lobby
// says so, lets the conductor go again, and drops the note on the next key.
func TestUndeferNotSentNote(t *testing.T) {
	m := swOpenUndefer(t, "Idle")
	m.closeDeferPrompt()
	m.undeferHoldUntil = time.Now().Add(undeferHold)
	next, _ := m.Update(undeferDoneMsg{name: "web"})
	got := next.(swModel)
	if got.undeferNote != "web "+undeferNotSent || got.undeferHeld(time.Now()) {
		t.Fatalf("note=%q held=%v, want the note and no hold", got.undeferNote, got.undeferHeld(time.Now()))
	}
	if view := ansi.Strip(got.View()); !strings.Contains(view, "web "+undeferNotSent) {
		t.Errorf("status line missing the note:\n%s", view)
	}
	next, _ = got.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	if next.(swModel).undeferNote != "" {
		t.Error("a key must acknowledge the note")
	}
}

// A delivered message leaves no note and keeps the conductor's hold.
func TestUndeferSentKeepsHold(t *testing.T) {
	m := swOpenUndefer(t, "Idle")
	m.closeDeferPrompt()
	m.undeferHoldUntil = time.Now().Add(undeferHold)
	next, _ := m.Update(undeferDoneMsg{name: "web", sent: true})
	if got := next.(swModel); got.undeferNote != "" || !got.undeferHeld(time.Now()) {
		t.Errorf("note=%q held=%v, want no note and the hold kept", got.undeferNote, got.undeferHeld(time.Now()))
	}
}

// Tab in the undefer prompt is not session-name completion: what unblocked
// it is free text.
func TestUndeferPromptIgnoresTab(t *testing.T) {
	m := swKeyRunes(swOpenUndefer(t, "Idle"), "ok")
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if got := next.(swModel); got.deferInput != "ok" || !got.deferClearing {
		t.Errorf("input=%q clearing=%v, want the text untouched", got.deferInput, got.deferClearing)
	}
}

// The lobby's list-sessions format and buildSwSnapshot's 22-field parser
// must agree: 21 tabs, the account 19th, the session path 20th, the priority
// 21st and the end result last. A row laid out field-for-field on the format
// parses into those fields.
func TestSwSessionListFormatMatchesParser(t *testing.T) {
	if n := strings.Count(swSessionListFormat, "\t"); n != 21 {
		t.Fatalf("format has %d tabs, want 21 (22 fields)", n)
	}
	fields := strings.Split(swSessionListFormat, "\t")
	if fields[0] != "#{session_name}" || fields[18] != "#{"+accountOption+"}" || fields[19] != "#{session_path}" ||
		fields[20] != "#{"+priorityOption+"}" || fields[21] != "#{"+endResultOption+"}" {
		t.Fatalf("format fields 1/19/20/21/22 = %q %q %q %q %q, want session name, account, path, priority, end result",
			fields[0], fields[18], fields[19], fields[20], fields[21])
	}
	row := make([]string, len(fields))
	row[0], row[1], row[18], row[19], row[20], row[21] = "api", "Idle", "work", "/tmp/api", "1", "1754700000123456789 refused claude is busy"
	s := buildSwSnapshot(strings.Join(row, "\t")+"\n", "api\t%1\tondeck-head\tt\n", "", "%9")
	if len(s.Sessions) != 1 || s.Sessions[0].Account != "work" || !s.Sessions[0].Priority || s.Sessions[0].EndResult != row[21] {
		t.Fatalf("parsed %+v, want account %q, priority and end result %q", s.Sessions, row[18], row[21])
	}
}

// A lobby row deferred on an event shows its blocker as ⧗ @name, inline or
// on the detail line; free text keeps no glyph.
func TestLobbyRowShowsEventGlyph(t *testing.T) {
	for _, width := range []int{200, 60} {
		m := swTestModel()
		m.width = width
		m.snap.Sessions[0].Deferred = true
		m.snap.Sessions[0].DeferReason = "@beejax-roll clean up"
		m.snap.Sessions[2].Deferred = true
		m.snap.Sessions[2].DeferReason = "waiting on Ana"
		view := ansi.Strip(m.View())
		if !strings.Contains(view, "⧗ @beejax-roll clean up") {
			t.Errorf("width %d: view lacks ⧗ @beejax-roll:\n%s", width, view)
		}
		if strings.Contains(view, "⧗ waiting on Ana") {
			t.Errorf("width %d: free text got the event glyph:\n%s", width, view)
		}
	}
}

// ⌫ and forward-delete in the lobby are esc: back to the last session.
func TestSwModelBackspaceReturnsToLastSession(t *testing.T) {
	for _, k := range []tea.KeyMsg{{Type: tea.KeyBackspace}, {Type: tea.KeyDelete}} {
		m := swTestModel()
		if _, cmd := m.Update(k); cmd == nil {
			t.Errorf("%v with a client must produce a switch-back cmd", k)
		}
		m.cond.client = ""
		m.snap.Clients = map[string]string{}
		if _, cmd := m.Update(k); cmd != nil {
			t.Errorf("%v without a client must be a no-op", k)
		}
	}
}

// The find prompt still owns backspace: it edits the query.
func TestSwModelBackspaceInFindEdits(t *testing.T) {
	m := swTestModel()
	m = swKeyRunes(m, "/")
	m = swKeyRunes(m, "ap")
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	m = next.(swModel)
	if !m.finding {
		t.Fatal("backspace in find must not leave the lobby")
	}
	if m.findInput != "a" {
		t.Errorf("findInput = %q, want a", m.findInput)
	}
}
