package main

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Actions on one session. → on a session row opens that session's own
// action list in place of the main list (Raycast-style): ← or esc returns
// with the query as it was. The list is filtered by typing like the main
// one. The session the client is on also gets the common ones at the top
// level ("Defer this session…", "Wrap up this session"), one query away
// without the →.
//
// Each action is a key the lobby or the head already has, and goes through
// the code path that key uses, to whoever owns the state:
//   - defer, blocker and sleep prompts live in the lobby: a lobby request
//     (newRequestDefer and kin) opens the prompt there with the session
//     selected, and the client goes to answer it;
//   - wrap-up and end are the head's `x`, which the head must decide (it
//     knows whether claude is resting, a dialog is open, the gate has
//     opened): an end request on the session (endRequestOption), the one
//     the phone remote uses, with endVerbWrap for the first `x`;
//   - first in line is the priority mark the lobby's `p` writes, written
//     the same way (priorityArgs);
//   - the stay is the head's armed stay (stayarm.go).

// The per-session action kinds. Each takes the session's name as its arg.
const (
	swActPriority switcherActionKind = iota + 100
	swActDefer
	swActDeferEdit
	swActSleep
	swActSleepEdit
	swActWake
	swActWrap
	swActEnd
	swActOpenPR
	swActCopyPR
)

// switcherEndValid reports whether "End session" would be taken: the head's
// final `x` from a ready gate with claude at rest, the same gate the phone's
// End button and the head itself apply (handleEnd, remoteEndAllowed).
func switcherEndValid(s swSession) bool {
	if s.HeadPane == "" || s.Closing != "ready" {
		return false
	}
	kind, ok := publishedStateKind(s.State)
	return ok && remoteEndAllowed(kind)
}

// switcherAct is an action on s, found by its label, words and keys.
func switcherAct(s swSession, kind switcherActionKind, keys, label string, words ...string) switcherAction {
	return switcherAction{kind: kind, label: label, arg: s.Name, keys: keys, match: append([]string{label}, words...)}
}

// sleepKeys are the keys Sleep answers to: `S` is its own row when there is
// a blocker to edit, and plain sleep when there is none.
func sleepKeys(s swSession) string {
	if s.Deferred {
		return "s"
	}
	return "sS"
}

// switcherWrapOffered reports whether "Wrap up" is offered: the session has
// a head to ask, and no teardown is under way. Whether it is taken (claude
// blocked on a dialog, still starting) is the head's call.
func switcherWrapOffered(s swSession) bool {
	return s.HeadPane != "" && s.Closing == ""
}

// sessionActions is the → panel for s, in display order.
func (m switcherModel) sessionActions(s swSession) []switcherAction {
	act := func(kind switcherActionKind, keys, label string, words ...string) switcherAction {
		return switcherAct(s, kind, keys, label, words...)
	}
	var out []switcherAction
	if s.Priority {
		out = append(out, act(swActPriority, "p", "Not first in line", "priority", "unpin"))
	} else {
		out = append(out, act(swActPriority, "p", "First in line", "priority", "pin"))
	}
	if m.lobbyLive() {
		if s.Deferred {
			out = append(out, act(swActDefer, "d", "Undefer…", "unblock"),
				act(swActDeferEdit, "D", "Edit blocker…", "reason", "defer"))
		} else {
			out = append(out, act(swActDefer, "d", "Defer…", "block", "later"))
		}
	}
	if s.HeadPane != "" {
		out = append(out, m.stayAction(s, "Stay for its next prompt"))
	}
	if m.lobbyLive() {
		out = append(out, act(swActSleep, sleepKeys(s), "Sleep…", "park"))
		if s.Deferred {
			out = append(out, act(swActSleepEdit, "S", "Sleep, edit blocker…", "park", "reason"))
		}
	}
	if switcherWrapOffered(s) {
		out = append(out, act(swActWrap, "x", "Wrap up (/done)", "done", "finish", "close"))
	}
	if switcherEndValid(s) {
		out = append(out, act(swActEnd, "x", "End session", "close", "quit", "exit"))
	}
	if prURL(s.PRRepo, s.PRNumber) != "" {
		out = append(out, act(swActOpenPR, "", "Open PR in browser", "pull request", "github"))
		if m.clipboard {
			out = append(out, act(swActCopyPR, "", "Copy PR link", "pull request", "url"))
		}
	}
	return out
}

// currentActions are the top-level actions on the session the client is
// on: the common per-session ones, worded for "this session".
func (m switcherModel) currentActions(s swSession) []switcherAction {
	act := func(kind switcherActionKind, keys, label string, words ...string) switcherAction {
		return switcherAct(s, kind, keys, label, words...)
	}
	var out []switcherAction
	if s.Priority {
		out = append(out, act(swActPriority, "p", "This session: not first in line", "not first", "unpin"))
	} else {
		out = append(out, act(swActPriority, "p", "This session: first in line", "first in line", "priority", "pin"))
	}
	if m.lobbyLive() {
		if s.Deferred {
			out = append(out, act(swActDefer, "d", "Undefer this session…", "unblock"),
				act(swActDeferEdit, "D", "Edit this session's blocker…", "edit blocker", "reason"))
		} else {
			out = append(out, act(swActDefer, "d", "Defer this session…", "block", "later"))
		}
	}
	if s.HeadPane != "" {
		out = append(out, m.stayAction(s, "Stay here for the next prompt"))
	}
	if m.lobbyLive() {
		out = append(out, act(swActSleep, sleepKeys(s), "Sleep this session…", "park"))
		if s.Deferred {
			out = append(out, act(swActSleepEdit, "S", "Sleep this session, edit blocker…"))
		}
	}
	if switcherWrapOffered(s) {
		out = append(out, act(swActWrap, "x", "Wrap up this session", "done", "wrap", "finish", "close"))
	}
	if switcherEndValid(s) {
		out = append(out, act(swActEnd, "x", "End this session", "end", "close", "quit", "exit"))
	}
	return out
}

// wakeActions is one "Wake name…" per sleeper: a sleeper is no tmux session,
// so it has no row, but its wake prompt is one query away. The lobby's `s`
// on a sleeper is the wake prompt.
func (m switcherModel) wakeActions() []switcherAction {
	if !m.lobbyLive() {
		return nil
	}
	var out []switcherAction
	for _, n := range m.sleepers {
		label := "Wake " + n + "…"
		out = append(out, switcherAction{kind: swActWake, label: label, arg: n, match: []string{label, "sleeping"}})
	}
	return out
}

// switcherSleepersFrom is the sleepers worth a Wake row: records whose name
// no live session has (the lobby hides those behind the live row too).
func switcherSleepersFrom(records []sleepRecord, live []swSession) []string {
	names := map[string]bool{}
	for _, s := range live {
		names[s.Name] = true
	}
	var out []string
	for _, r := range records {
		if r.SessionName != "" && !names[r.SessionName] {
			names[r.SessionName] = true
			out = append(out, r.SessionName)
		}
	}
	return out
}

// runSessionAction performs a per-session action on the session a names.
func (m switcherModel) runSessionAction(a switcherAction) error {
	if a.kind == swActWake {
		return m.promptFn(m.client, newRequestSleep, a.arg)
	}
	s, ok := m.session(a.arg)
	if !ok {
		return fmt.Errorf("%s is gone", a.arg)
	}
	switch a.kind {
	case swActPriority:
		return m.priorityFn(swDeferTarget(s), !s.Priority)
	case swActDefer:
		return m.promptFn(m.client, newRequestDefer, s.Name)
	case swActDeferEdit:
		return m.promptFn(m.client, newRequestDeferEdit, s.Name)
	case swActSleep:
		return m.promptFn(m.client, newRequestSleep, s.Name)
	case swActSleepEdit:
		return m.promptFn(m.client, newRequestSleepEdit, s.Name)
	case swActWrap:
		return m.endFn(s.HeadPane, endVerbWrap)
	case swActEnd:
		return m.endFn(s.HeadPane, endVerbEnd)
	case swActOpenPR:
		return m.openFn(prURL(s.PRRepo, s.PRNumber))
	case swActCopyPR:
		return m.copyFn(prURL(s.PRRepo, s.PRNumber))
	}
	return nil
}

// switcherSetPriority is the default priorityFn: the lobby's `p` write.
func switcherSetPriority(target string, on bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	_, err := swTmux(ctx, priorityArgs(target, on)...)
	return switcherExecErr(err)
}

// switcherEndRequest is the default endFn: the end request the phone remote
// writes (endRequestArgs), which the session's head reads on its next poll
// and decides. The popup closes at once; a refusal shows on the head's chip.
func switcherEndRequest(pane string, verb endVerb) error {
	args, ok := endRequestArgs(pane, verb, time.Now())
	if !ok {
		return fmt.Errorf("no status pane to ask")
	}
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	_, err := swTmux(ctx, args...)
	return switcherExecErr(err)
}

// switcherOpenURL is the default openFn: the platform's opener.
func switcherOpenURL(url string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, opener, url).Run()
}

// switcherCopy is the default copyFn: pbcopy.
func switcherCopy(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pbcopy")
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

// switcherHasClipboard reports whether Copy PR link can work here: pbcopy is
// on PATH (macOS). Elsewhere the action is left out rather than failing.
func switcherHasClipboard() bool {
	_, err := exec.LookPath("pbcopy")
	return err == nil
}
