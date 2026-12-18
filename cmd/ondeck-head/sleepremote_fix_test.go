package main

import (
	"net/http"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// A deferred session slept from the phone keeps its blocker link and its
// WAIT mark, as the lobby's sleep prompt does (sleepPromptEnter). The link
// and wait handed to sleepSessionCmd are what sleepRecordFor writes into
// the record (DeferOn, DeferOnCreated, DeferWait).
func TestLobbyRemoteSleepKeepsLinkAndWait(t *testing.T) {
	var gotLink deferLink
	var gotWait bool
	oldSleep, oldRead := swSleepSessionCmd, swReadDeferMark
	swSleepSessionCmd = func(sess swSession, reason string, link deferLink, ev deferEvent, wait bool) tea.Cmd {
		gotLink, gotWait = link, wait
		return func() tea.Msg { return sleptMsg{name: sess.Name} }
	}
	swReadDeferMark = func(string) deferMark { return deferMark{Link: deferLink{On: "web", Created: "77"}} }
	defer func() { swSleepSessionCmd, swReadDeferMark = oldSleep, oldRead }()
	m := swTestModel()
	m.snap.Sessions[0].Deferred, m.snap.Sessions[0].DeferWait, m.snap.Sessions[0].DeferReason = true, true, "web's deploy"
	done := make(chan error, 1)
	_, cmd := m.Update(remoteSleepMsg{name: "api", reason: "still the deploy", done: done})
	if cmd == nil {
		t.Fatal("no sleep")
	}
	cmd()
	if err := lobbyDone(t, done); err != nil {
		t.Fatal(err)
	}
	if gotLink != (deferLink{On: "web", Created: "77"}) || !gotWait {
		t.Errorf("link %+v wait %v, want the current link and WAIT kept", gotLink, gotWait)
	}
	rec := sleepRecordFor(sessionRecord{SessionID: "x"}, m.snap.Sessions[0], "", "still the deploy", gotLink, deferEvent{}, gotWait, rt0)
	if rec.DeferOn != "web" || rec.DeferOnCreated != "77" || !rec.DeferWait {
		t.Errorf("record = %+v", rec)
	}
}

// writeMu is held only for the checks: a slow lobby call must not block
// every other phone write.
func TestRemoteLobbyCallDoesNotHoldWriteMu(t *testing.T) {
	r, _, h := newTestRemote(t, testFleet(napSession()), nil)
	started, release := make(chan struct{}), make(chan struct{})
	r.setLobbyFns(nil, func(string, string, bool) error {
		close(started)
		<-release
		return nil
	})
	finished := make(chan int)
	go func() {
		finished <- remoteDo(t, h, "POST", "/api/remote/wake", testRemoteToken, remoteWakeReq{Name: "nap"}).Code
	}()
	<-started
	if !r.writeMu.TryLock() {
		t.Error("writeMu is held while waiting on the lobby")
	} else {
		r.writeMu.Unlock()
	}
	close(release)
	if code := <-finished; code != http.StatusOK {
		t.Errorf("wake = %d", code)
	}
}

func TestRemoteWakeNoteNeedsUndefer(t *testing.T) {
	r, _, h := newTestRemote(t, testFleet(napSession()), nil)
	_, wakes := installLobbyFns(r, nil, nil)
	rec := remoteDo(t, h, "POST", "/api/remote/wake", testRemoteToken, remoteWakeReq{Name: "nap", Note: "hi"})
	if rec.Code != http.StatusBadRequest || remoteCode(t, rec) != "note" {
		t.Errorf("got %d %s, want 400 note", rec.Code, rec.Body)
	}
	if len(*wakes) != 0 {
		t.Errorf("woke anyway: %+v", *wakes)
	}
}

func TestRemoteWakeWaitCoversALaunch(t *testing.T) {
	if remoteWakeTimeout < swLaunchTimeout {
		t.Errorf("remoteWakeTimeout %s is shorter than a launch (%s)", remoteWakeTimeout, swLaunchTimeout)
	}
	if remoteWakeWriteDeadline <= remoteWakeTimeout {
		t.Errorf("the write deadline %s must outlast the wait %s", remoteWakeWriteDeadline, remoteWakeTimeout)
	}
}

func TestPagesSleepFixes(t *testing.T) {
	if !strings.Contains(string(webPageHTML), "td('num dim asleep', asleepText(s, now))") {
		t.Error("webpage.html must show asleep <age> as visible text")
	}
	if !strings.Contains(string(webRemoteHTML), "if (s.sleeping) { toast(") {
		t.Error("webremote.html's send has no sleeping guard")
	}
}
