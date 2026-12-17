package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// lateExitModel is a model whose /exit was typed and submitted (a verified
// send into %1) at sentAt, for a remote request stamped reqAt when remote.
func lateExitModel(sentAt, reqAt time.Time, remote bool) model {
	m := teardownTestModel()
	m.selfPane = "%0"
	m.sessionID = "sess-1"
	m.teardown = teardownReady
	m, _ = m.commitTeardownExit(sentAt)
	m.teardownExitPane = "%1"
	if remote {
		m.endRemoteAt = reqAt
	}
	return m
}

// Seen 2026-12-17: /done finished, /exit was sent, claude took about 30s to
// go, and the head gave up at 15s and left the session standing with no
// claude in it. Past the timeout a verified /exit is still waited on: the
// chip says the session is still closing, nothing tells the phone it stayed,
// and the exit pane keeps being probed.
func TestLateExitKeepsWaiting(t *testing.T) {
	now := time.Now()
	m := lateExitModel(now.Add(-teardownExitTimeout-time.Second), now.Add(-20*time.Second), true)
	next, cmd := m.update(tickMsg(now))
	got := next.(model)
	if got.teardown != teardownExiting {
		t.Fatalf("phase = %v note=%q, want still exiting", got.teardown, got.teardownNote)
	}
	if len(got.endResults) != 0 {
		t.Errorf("published %q, want no verdict while still closing", got.endResults)
	}
	if !got.teardownProbing || cmd == nil {
		t.Error("the exit pane is no longer probed")
	}
	chip := got.teardownChipText(now)
	if !strings.Contains(chip, "still closing") || strings.Contains(chip, "didn't exit") {
		t.Errorf("chip = %q, want it to say still closing", chip)
	}
	if !strings.Contains(chip, "esc cancels") {
		t.Errorf("chip = %q, want the esc hint: esc still cancels", chip)
	}
}

// Before the timeout the chip is unchanged.
func TestExitChipBeforeTheTimeout(t *testing.T) {
	now := time.Now()
	m := lateExitModel(now.Add(-time.Second), time.Time{}, false)
	if chip := m.teardownChipText(now); strings.Contains(chip, "still closing") {
		t.Errorf("chip = %q before the timeout", chip)
	}
}

// When claude finally leaves its pane, the session closes as usual: the
// record goes to closed/ and the kill is issued.
func TestLateExitClosesWhenClaudeLeaves(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeEndTmux(t, "")
	now := time.Now()
	m := lateExitModel(now.Add(-time.Minute), time.Time{}, false)
	next, _ := m.update(tickMsg(now))
	m = next.(model)
	if m.teardown != teardownExiting {
		t.Fatalf("phase = %v, want still exiting", m.teardown)
	}
	next, cmd := m.update(claudeGoneMsg{gone: true, gen: m.teardownGen})
	got := next.(model)
	if !got.killing() || cmd == nil {
		t.Fatalf("killing=%v cmd=%v, want the kill issued", got.killing(), cmd != nil)
	}
}

// esc at the status pane still calls it off, and a remote request learns why.
func TestLateExitCancelledByEsc(t *testing.T) {
	now := time.Now()
	reqAt := now.Add(-20 * time.Second)
	m := lateExitModel(now.Add(-time.Minute), reqAt, true)
	next, _ := m.update(tickMsg(now))
	m = next.(model)
	next, _ = m.update(tea.KeyMsg{Type: tea.KeyEsc})
	got := next.(model)
	if got.teardown != teardownIdle {
		t.Fatalf("phase = %v, want idle", got.teardown)
	}
	want := []string{endResultValue(reqAt, endVerdictFailed, "cancelled at the status pane")}
	if !reflect.DeepEqual(got.endResults, want) {
		t.Errorf("results = %q, want %q", got.endResults, want)
	}
	// A probe in flight at the esc that then finds claude gone kills
	// nothing: nobody wants the session closed any more.
	if _, cmd := got.update(claudeGoneMsg{gone: true, gen: got.teardownGen}); cmd != nil {
		t.Error("claude leaving after the esc started a kill")
	}
}

// New work in the session (a prompt typed or sent while claude was still
// there) calls the close off: the exit did not take, and the person is using
// the session.
func TestLateExitCancelledByNewWork(t *testing.T) {
	now := time.Now()
	reqAt := now.Add(-20 * time.Second)
	m := lateExitModel(now.Add(-time.Minute), reqAt, true)
	next, _ := m.update(tickMsg(now))
	m = next.(model)
	poll := dataMsg{time: now.Add(time.Second), rateLimitErr: errors.New("none"),
		newEvents: []Event{{Type: "user", UserText: "actually, one more thing", Timestamp: now.Format(time.RFC3339)}}}
	next, _ = m.update(poll)
	got := next.(model)
	if got.teardown != teardownIdle || got.teardownNote != "session resumed" {
		t.Fatalf("phase=%v note=%q, want aborted as session resumed", got.teardown, got.teardownNote)
	}
	want := []string{endResultValue(reqAt, endVerdictFailed, "session resumed")}
	if !reflect.DeepEqual(got.endResults, want) {
		t.Errorf("results = %q, want %q", got.endResults, want)
	}
}

// The /exit itself showing up in the transcript late is not new work.
func TestLateExitIgnoresTheExitItself(t *testing.T) {
	now := time.Now()
	m := lateExitModel(now.Add(-time.Minute), time.Time{}, false)
	next, _ := m.update(tickMsg(now))
	m = next.(model)
	got, _ := pollPrompt(m, exitCommandText, now.Add(time.Second))
	if got.teardown != teardownExiting {
		t.Errorf("phase=%v note=%q, want still exiting", got.teardown, got.teardownNote)
	}
}

// A poll without new prompts leaves the wait alone.
func TestLateExitSurvivesAQuietPoll(t *testing.T) {
	now := time.Now()
	m := lateExitModel(now.Add(-time.Minute), time.Time{}, false)
	next, _ := m.update(tickMsg(now))
	m = next.(model)
	next, _ = m.Update(dataMsg{time: now.Add(time.Second), rateLimitErr: errors.New("none")})
	if got := next.(model); got.teardown != teardownExiting {
		t.Errorf("phase=%v note=%q, want still exiting", got.teardown, got.teardownNote)
	}
}

// A send nobody confirmed (its Enter failed) may never have submitted /exit:
// that wait still ends at the timeout, as before, and says so.
func TestUnverifiedExitStillTimesOut(t *testing.T) {
	now := time.Now()
	m := lateExitModel(now.Add(-teardownExitTimeout-time.Second), time.Time{}, false)
	m.teardownSentUnverified = true
	next, _ := m.update(tickMsg(now))
	if got := next.(model); got.teardown != teardownIdle || !strings.Contains(got.teardownNote, "claude didn't exit") {
		t.Errorf("phase=%v note=%q, want the old abort", got.teardown, got.teardownNote)
	}
}

// claude leaving the exit pane is not enough while another claude runs in the
// session: the kill would take that one with it.
func TestClaudeLeftNeedsNoLiveClaude(t *testing.T) {
	for _, c := range []struct {
		name, listing string
		want          bool
	}{
		{"exit pane gone", "%0 @1 ondeck-head /tmp\n%2 @1 zsh /tmp\n", true},
		{"exit pane still there", "%0 @1 ondeck-head /tmp\n%1 @1 claude /tmp\n", false},
		{"exit pane still there, running its shell", "%0 @1 ondeck-head /tmp\n%1 @1 zsh /tmp\n", false},
		{"another claude in the shell pane", "%0 @1 ondeck-head /tmp\n%2 @1 claude /tmp\n", false},
		{"a node dev server in the shell pane", "%0 @1 ondeck-head /tmp\n%2 @1 node /tmp\n", true},
		{"tmux did not answer", "", false},
	} {
		if got := claudeLeft(c.listing, "%0", "%1"); got != c.want {
			t.Errorf("%s: claudeLeft = %v, want %v", c.name, got, c.want)
		}
	}
}

// A head that starts while the lobby still lists it as closing (it was
// restarted mid-exit, or crashed) clears that, rather than leaving the
// session listed as exiting with nobody waiting on the exit.
func TestHeadStartClearsAStaleClosingMark(t *testing.T) {
	m := newModel(Config{}, "/tmp/p/s.jsonl", "s", true)
	m.selfPane = "%0"
	if cmd := m.maybePublishClosing(); cmd == nil || m.publishedClosing != "" {
		t.Errorf("first publish: cmd=%v published=%q, want the mark unset", cmd != nil, m.publishedClosing)
	}
	if cmd := m.maybePublishClosing(); cmd != nil {
		t.Error("the unset was repeated on the next tick")
	}
}
