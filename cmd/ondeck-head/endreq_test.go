package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestEndRequestRoundTrip(t *testing.T) {
	at := time.Unix(1754700000, 123456789)
	for _, verb := range []endVerb{endVerbEnd, endVerbForce, endVerbWrap} {
		v := endRequestValue(verb, at)
		gotVerb, gotAt, ok := parseEndRequest(v)
		if !ok || gotVerb != verb || !gotAt.Equal(at) {
			t.Errorf("parseEndRequest(%q) = %q, %v, %v; want %q, %v, true", v, gotVerb, gotAt, ok, verb, at)
		}
	}
	if got, want := endRequestValue("force", at), "force 1754700000123456789"; got != want {
		t.Errorf("endRequestValue = %q, want %q", got, want)
	}
}

func TestParseEndRequestRejectsGarbage(t *testing.T) {
	for _, v := range []string{"", "force", "kill 123", "end abc", "end 1 2", "end", "end 0", "force -1"} {
		if _, _, ok := parseEndRequest(v); ok {
			t.Errorf("parseEndRequest(%q) ok, want rejected", v)
		}
	}
}

func TestEndRequestArgs(t *testing.T) {
	at := time.Unix(1754700000, 0)
	got, ok := endRequestArgs("%7", endVerbForce, at)
	// The old verdict goes in the same invocation as the new request, so no
	// poll can read the new request beside a result meant for an older one.
	want := []string{"set-option", "-t", "%7", "-u", "@claudemux_end_result", ";",
		"set-option", "-t", "%7", "@claudemux_end_request", "force 1754700000000000000"}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("endRequestArgs = %v, %v; want %v", got, ok, want)
	}
	if a, ok := endRequestArgs("", endVerbEnd, at); ok || a != nil {
		t.Errorf("endRequestArgs with no pane = %v, %v; want nil, false", a, ok)
	}
}

// endRequestArgs' one invocation, run through execRemoteTmux the way the web
// remote runs it, against a private tmux server (as in
// TestSnapshotArgsAgainstRealTmux): the leading unset of a result that was
// never set must not fail the call before the request is written, and a
// result an older request left is gone once the new request is in.
func TestEndRequestArgsAgainstRealTmux(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	sock := filepath.Join(t.TempDir(), "s")
	tm := func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(tmuxBin, append([]string{"-S", sock}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := tm(args...)
		if err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
		return out
	}
	must("-f", "/dev/null", "new-session", "-d", "-s", "alpha", "-x", "80", "-y", "24", "sleep 600")
	t.Cleanup(func() { exec.Command(tmuxBin, "-S", sock, "kill-server").Run() })
	pane := strings.TrimSpace(must("display-message", "-p", "-t", "alpha:0.0", "#{pane_id}"))

	// execRemoteTmux runs plain `tmux`: a shim first on PATH pins it to the
	// private server, so the user's own server is never touched.
	bin := t.TempDir()
	shim := "#!/bin/sh\nexec '" + tmuxBin + "' -S '" + sock + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX", "")

	show := func(opt string) (string, bool) {
		t.Helper()
		out, err := tm("show-options", "-v", "-t", pane, opt)
		return strings.TrimSpace(out), err == nil && strings.TrimSpace(out) != ""
	}
	write := func(verb endVerb, at time.Time) string {
		t.Helper()
		args, ok := endRequestArgs(pane, verb, at)
		if !ok {
			t.Fatal("endRequestArgs refused a pane")
		}
		if err := (execRemoteTmux{}).run(args); err != nil {
			t.Fatalf("run(%q): %v", args, err)
		}
		return endRequestValue(verb, at)
	}

	// A fresh session: no result to unset.
	if v, set := show(endResultOption); set {
		t.Fatalf("fresh session already has %s = %q", endResultOption, v)
	}
	first := write(endVerbForce, time.Unix(1754700000, 0))
	if got, _ := show(endRequestOption); got != first {
		t.Errorf("%s = %q, want %q", endRequestOption, got, first)
	}

	// A verdict an older request left is unset by the next write.
	must("set-option", "-t", pane, endResultOption, endResultValue(time.Unix(1754700000, 0), endVerdictRefused, "not ready"))
	if _, set := show(endResultOption); !set {
		t.Fatal("the result did not stick")
	}
	second := write(endVerbEnd, time.Unix(1754700100, 0))
	if v, set := show(endResultOption); set {
		t.Errorf("%s = %q after a new request, want unset", endResultOption, v)
	}
	if got, _ := show(endRequestOption); got != second {
		t.Errorf("%s = %q, want %q", endRequestOption, got, second)
	}
}

// The head only carries the value out of the poll; a failed read must leave it
// empty so a stale request is never replayed from a read that found no row.
func TestApplyHeadPollCarriesEndRequest(t *testing.T) {
	var msg dataMsg
	applyHeadPoll(headPoll{ok: true, endReq: "end 1754700000000000000"}, &msg)
	if msg.endRequest != "end 1754700000000000000" {
		t.Errorf("endRequest = %q", msg.endRequest)
	}
	var missed dataMsg
	applyHeadPoll(headPoll{endReq: "end 1"}, &missed)
	if missed.endRequest != "" {
		t.Errorf("endRequest = %q on a failed read, want empty", missed.endRequest)
	}
}

// The unset is conditional on the option still holding the value read, so a
// newer request written since the poll survives it; a value that cannot be
// spliced into a tmux format safely is unset unconditionally.
func TestEndRequestClearArgs(t *testing.T) {
	raw := "end 1754700000000000000"
	got, ok := endRequestClearArgs("%7", raw)
	want := []string{"if-shell", "-F", "-t", "%7",
		"#{==:#{@claudemux_end_request},end 1754700000000000000}",
		"set-option -t %7 -u @claudemux_end_request"}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("endRequestClearArgs = %q, %v; want %q", got, ok, want)
	}
	plain := []string{"set-option", "-t", "%7", "-u", "@claudemux_end_request"}
	for _, garbage := range []string{"kill#{1}", "end 1,2", "x;y", "a'b", ""} {
		if got, ok := endRequestClearArgs("%7", garbage); !ok || !reflect.DeepEqual(got, plain) {
			t.Errorf("endRequestClearArgs(%q) = %q, %v; want the plain unset %q", garbage, got, ok, plain)
		}
	}
	// A pane id a format or the command parser would read specially gets
	// the plain unset too, even for a safe raw.
	unsafePlain := []string{"set-option", "-t", "%7#{x}", "-u", "@claudemux_end_request"}
	if got, ok := endRequestClearArgs("%7#{x}", raw); !ok || !reflect.DeepEqual(got, unsafePlain) {
		t.Errorf("endRequestClearArgs with an unsafe pane = %q, %v; want the plain unset %q", got, ok, unsafePlain)
	}
	if a, ok := endRequestClearArgs("", raw); ok || a != nil {
		t.Errorf("endRequestClearArgs with no pane = %v, %v; want nil, false", a, ok)
	}
}

// The conditional unset against a private tmux server: it removes the value
// it was built for, leaves a newer request written since untouched, and does
// not fail when the option is already gone. The plain fallback still unsets.
func TestEndRequestClearArgsAgainstRealTmux(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	sock := filepath.Join(t.TempDir(), "s")
	tm := func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(tmuxBin, append([]string{"-S", sock}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := tm(args...)
		if err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
		return out
	}
	must("-f", "/dev/null", "new-session", "-d", "-s", "alpha", "-x", "80", "-y", "24", "sleep 600")
	t.Cleanup(func() { exec.Command(tmuxBin, "-S", sock, "kill-server").Run() })
	pane := strings.TrimSpace(must("display-message", "-p", "-t", "alpha:0.0", "#{pane_id}"))

	bin := t.TempDir()
	shim := "#!/bin/sh\nexec '" + tmuxBin + "' -S '" + sock + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX", "")

	show := func() string {
		t.Helper()
		out, err := tm("show-options", "-v", "-t", pane, endRequestOption)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(out)
	}
	clear := func(raw string) {
		t.Helper()
		args, ok := endRequestClearArgs(pane, raw)
		if !ok {
			t.Fatal("endRequestClearArgs refused a pane")
		}
		if err := (execRemoteTmux{}).run(args); err != nil {
			t.Fatalf("run(%q): %v", args, err)
		}
	}

	old := endRequestValue(endVerbEnd, time.Unix(1754700000, 0))
	newer := endRequestValue(endVerbForce, time.Unix(1754700001, 0))
	must("set-option", "-t", pane, endRequestOption, newer)
	clear(old)
	if got := show(); got != newer {
		t.Errorf("after clearing the older value: %s = %q, want the newer %q kept", endRequestOption, got, newer)
	}
	clear(newer)
	if got := show(); got != "" {
		t.Errorf("after clearing the value it holds: %s = %q, want unset", endRequestOption, got)
	}
	clear(newer) // already gone: still no error
	must("set-option", "-t", pane, endRequestOption, "kill#{1}")
	clear("kill#{1}")
	if got := show(); got != "" {
		t.Errorf("after the plain unset of garbage: %s = %q, want unset", endRequestOption, got)
	}
}

// endReqTestModel is a head in the given phase and state whose start predates
// every request time used below, so only the case under test can refuse.
func endReqTestModel(phase teardownPhase, kind StateKind) model {
	m := teardownTestModel()
	m.teardown = phase
	m.state = State{Kind: kind}
	m.startedAt = time.Unix(1754700000, 0)
	return m
}

func TestHandleEndRequest(t *testing.T) {
	start := time.Unix(1754700000, 0)
	now := start.Add(10 * time.Minute)
	reqAt := now.Add(-2 * time.Second)
	fresh := func(verb endVerb) string { return endRequestValue(verb, reqAt) }
	const (
		notReady = "not ready"
		busy     = "claude is busy"
		starting = "claude is still starting"
	)
	// wantRefused is the reason of the refused verdict published back to the
	// phone ("" for none); its chip note is "remote end refused: " + it.
	// wantCommit rows commit an exit, so they carry remoteExitCmd and stamp
	// endRemoteAt; every other row with wantCmd is consume-only.
	cases := []struct {
		name        string
		phase       teardownPhase
		kind        StateKind
		blocked     bool
		submitted   bool // m.teardownSubmitted: the wrap-up's turn has started
		noPane      bool
		repeated    bool // m.endRequestSeen already holds raw
		raw         string
		wantPhase   teardownPhase
		wantRefused string
		wantNote    string // the chip note when nothing is refused
		wantCommit  bool
		wantSeen    bool // endRequestSeen == raw afterwards
		wantCmd     bool
		commitAt    time.Time // the committed stamp when raw is not fresh(...)
		resultAt    time.Time // the refused verdict's stamp when raw is not fresh(...)
		started     time.Time // m.startedAt when not start
	}{
		{name: "empty value is nothing", phase: teardownReady, kind: StateIdle, raw: "", wantPhase: teardownReady, wantSeen: true},
		{name: "end from ready exits", phase: teardownReady, kind: StateIdle, raw: fresh(endVerbEnd), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true},
		{name: "end from idle refused", phase: teardownIdle, kind: StateIdle, raw: fresh(endVerbEnd), wantPhase: teardownIdle, wantRefused: notReady, wantSeen: true, wantCmd: true},
		{name: "end from blocked wrap-up refused", phase: teardownSent, kind: StateAsking, blocked: true, submitted: true, raw: fresh(endVerbEnd), wantPhase: teardownSent, wantRefused: notReady, wantSeen: true, wantCmd: true},
		{name: "end from direct refused", phase: teardownDirect, kind: StateIdle, raw: fresh(endVerbEnd), wantPhase: teardownDirect, wantRefused: notReady, wantSeen: true, wantCmd: true},
		{name: "force from idle exits", phase: teardownIdle, kind: StateIdle, raw: fresh(endVerbForce), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true},
		{name: "force from blocked wrap-up exits", phase: teardownSent, kind: StateAsking, blocked: true, submitted: true, raw: fresh(endVerbForce), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true},
		// The wrap-up's keys landed but its turn has not started: the idle
		// state predates it, and /exit would land in the wrap-up.
		{name: "force while the wrap-up is starting refused", phase: teardownSent, kind: StateIdle, raw: fresh(endVerbForce), wantPhase: teardownSent, wantRefused: "the wrap-up is starting", wantSeen: true, wantCmd: true},
		{name: "force from a running wrap-up at rest exits", phase: teardownSent, kind: StateIdle, submitted: true, raw: fresh(endVerbForce), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true},
		{name: "force from direct exits", phase: teardownDirect, kind: StateIdle, raw: fresh(endVerbForce), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true},
		{name: "force from ready exits", phase: teardownReady, kind: StateIdle, raw: fresh(endVerbForce), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true},
		{name: "force from permission prompt exits", phase: teardownIdle, kind: StateAwaiting, raw: fresh(endVerbForce), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true},
		{name: "force on error exits", phase: teardownIdle, kind: StateError, raw: fresh(endVerbForce), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true},
		{name: "end from ready while thinking refused", phase: teardownReady, kind: StateThinking, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantRefused: busy, wantSeen: true, wantCmd: true},
		{name: "end from ready on a question refused", phase: teardownReady, kind: StateAsking, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantRefused: busy, wantSeen: true, wantCmd: true},
		{name: "end from ready on a permission prompt refused", phase: teardownReady, kind: StateAwaiting, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantRefused: busy, wantSeen: true, wantCmd: true},
		// The server's end gate is Idle only; the head's must not be looser.
		{name: "end from ready while starting refused", phase: teardownReady, kind: StateWaiting, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantRefused: starting, wantSeen: true, wantCmd: true},
		{name: "end from ready on error refused", phase: teardownReady, kind: StateError, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantRefused: busy, wantSeen: true, wantCmd: true},
		{name: "end from ready with background work refused", phase: teardownReady, kind: StateBackground, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantRefused: busy, wantSeen: true, wantCmd: true},
		{name: "end from ready while unsure refused", phase: teardownReady, kind: StateUnsure, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantRefused: busy, wantSeen: true, wantCmd: true},
		{name: "force while thinking refused", phase: teardownIdle, kind: StateThinking, raw: fresh(endVerbForce), wantPhase: teardownIdle, wantRefused: busy, wantSeen: true, wantCmd: true},
		{name: "force while tool refused", phase: teardownIdle, kind: StateTool, raw: fresh(endVerbForce), wantPhase: teardownIdle, wantRefused: busy, wantSeen: true, wantCmd: true},
		{name: "force while starting refused", phase: teardownIdle, kind: StateWaiting, raw: fresh(endVerbForce), wantPhase: teardownIdle, wantRefused: starting, wantSeen: true, wantCmd: true},
		// The account dialog: both verbs refuse it, naming it, not "busy".
		{name: "end from ready on the account dialog refused", phase: teardownReady, kind: StateBlocked, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantRefused: "claude is blocked on a dialog", wantSeen: true, wantCmd: true},
		{name: "force on the account dialog refused", phase: teardownIdle, kind: StateBlocked, raw: fresh(endVerbForce), wantPhase: teardownIdle, wantRefused: "claude is blocked on a dialog", wantSeen: true, wantCmd: true},
		{name: "force while compacting refused", phase: teardownSent, kind: StateCompacting, raw: fresh(endVerbForce), wantPhase: teardownSent, wantRefused: busy, wantSeen: true, wantCmd: true},
		{name: "force while exiting refused", phase: teardownExiting, kind: StateIdle, raw: fresh(endVerbForce), wantPhase: teardownExiting, wantRefused: "already exiting", wantSeen: true, wantCmd: true},
		{name: "end while exiting refused", phase: teardownExiting, kind: StateIdle, raw: fresh(endVerbEnd), wantPhase: teardownExiting, wantRefused: "already exiting", wantSeen: true, wantCmd: true},
		// The window's edges are inclusive, both ways.
		{name: "request exactly endRequestMaxAge old accepted", phase: teardownReady, kind: StateIdle, raw: endRequestValue(endVerbEnd, now.Add(-endRequestMaxAge)), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true, commitAt: now.Add(-endRequestMaxAge)},
		{name: "request exactly endRequestMaxAge ahead accepted", phase: teardownReady, kind: StateIdle, raw: endRequestValue(endVerbEnd, now.Add(endRequestMaxAge)), wantPhase: teardownExiting, wantCommit: true, wantSeen: true, wantCmd: true, commitAt: now.Add(endRequestMaxAge)},
		// Only just stale: the phone may still be waiting, so it is told.
		{name: "just-stale request refused as expired", phase: teardownReady, kind: StateIdle, raw: endRequestValue(endVerbForce, now.Add(-endRequestMaxAge-time.Second)), wantPhase: teardownReady, wantRefused: "request expired", resultAt: now.Add(-endRequestMaxAge - time.Second), wantSeen: true, wantCmd: true},
		{name: "request exactly 2x endRequestMaxAge old refused as expired", phase: teardownReady, kind: StateIdle, raw: endRequestValue(endVerbEnd, now.Add(-2*endRequestMaxAge)), wantPhase: teardownReady, wantRefused: "request expired", resultAt: now.Add(-2 * endRequestMaxAge), wantSeen: true, wantCmd: true},
		{name: "stale request consumed, not acted on", phase: teardownReady, kind: StateIdle, raw: endRequestValue(endVerbForce, now.Add(-2*endRequestMaxAge-time.Second)), wantPhase: teardownReady, wantSeen: true, wantCmd: true},
		{name: "just-stale pre-start request consumed, not acted on", phase: teardownReady, kind: StateIdle, started: now.Add(-endRequestMaxAge), raw: endRequestValue(endVerbEnd, now.Add(-endRequestMaxAge-time.Second)), wantPhase: teardownReady, wantSeen: true, wantCmd: true},
		{name: "far-future request consumed, not acted on", phase: teardownReady, kind: StateIdle, raw: endRequestValue(endVerbForce, now.Add(endRequestMaxAge+time.Second)), wantPhase: teardownReady, wantSeen: true, wantCmd: true},
		{name: "stale pre-start request consumed, not acted on", phase: teardownReady, kind: StateIdle, raw: endRequestValue(endVerbEnd, start.Add(-time.Second)), wantPhase: teardownReady, wantSeen: true, wantCmd: true},
		{name: "garbage consumed, not acted on", phase: teardownReady, kind: StateIdle, raw: "kill 1", wantPhase: teardownReady, wantSeen: true, wantCmd: true},
		{name: "repeated value ignored", phase: teardownReady, kind: StateIdle, repeated: true, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantSeen: true},
		{name: "no pane does nothing", phase: teardownReady, kind: StateIdle, noPane: true, raw: fresh(endVerbForce), wantPhase: teardownReady, wantSeen: true},
		// The no-pane check comes first: no verdict is queued for a request
		// that would otherwise be refused, since none could be written.
		{name: "no pane: just-stale request queues no verdict", phase: teardownReady, kind: StateIdle, noPane: true, raw: endRequestValue(endVerbForce, now.Add(-endRequestMaxAge-time.Second)), wantPhase: teardownReady, wantSeen: true},
		{name: "no pane: pre-start request queues no verdict", phase: teardownReady, kind: StateIdle, noPane: true, started: now, raw: fresh(endVerbEnd), wantPhase: teardownReady, wantSeen: true},
		{name: "no pane: exiting queues no verdict", phase: teardownExiting, kind: StateIdle, noPane: true, raw: fresh(endVerbEnd), wantPhase: teardownExiting, wantSeen: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := endReqTestModel(c.phase, c.kind)
			m.startedAt = start
			if !c.started.IsZero() {
				m.startedAt = c.started
			}
			m.teardownBlocked = c.blocked
			m.teardownSubmitted = c.submitted
			if c.blocked {
				m.teardownBlockReason = "unpushed"
				m.teardownAuto = true
			}
			if c.noPane {
				m.selfPane = ""
			}
			if c.repeated {
				m.endRequestSeen = c.raw
			}
			got, cmd := m.handleEndRequest(c.raw, now)
			if got.teardown != c.wantPhase {
				t.Errorf("phase = %v, want %v", got.teardown, c.wantPhase)
			}
			wantNote := c.wantNote
			var wantResults []string
			if c.wantRefused != "" {
				wantNote = "remote end refused: " + c.wantRefused
				resAt := reqAt
				if !c.resultAt.IsZero() {
					resAt = c.resultAt
				}
				wantResults = []string{endResultValue(resAt, endVerdictRefused, c.wantRefused)}
			}
			if got.teardownNote != wantNote {
				t.Errorf("note = %q, want %q", got.teardownNote, wantNote)
			}
			if wantNote != "" && !got.teardownNoteAt.Equal(now) {
				t.Errorf("noteAt = %v, want %v so the note TTL applies", got.teardownNoteAt, now)
			}
			if !reflect.DeepEqual(got.endResults, wantResults) {
				t.Errorf("published results = %q, want %q", got.endResults, wantResults)
			}
			wantAt := reqAt
			if !c.commitAt.IsZero() {
				wantAt = c.commitAt
			}
			if c.wantCommit && !got.endRemoteAt.Equal(wantAt) {
				t.Errorf("endRemoteAt = %v, want the request's stamp %v on a commit", got.endRemoteAt, wantAt)
			} else if !c.wantCommit && !got.endRemoteAt.IsZero() {
				t.Errorf("endRemoteAt = %v, want zero without a commit", got.endRemoteAt)
			}
			if seen := got.endRequestSeen == c.raw; seen != c.wantSeen {
				t.Errorf("endRequestSeen = %q, want recorded=%v", got.endRequestSeen, c.wantSeen)
			}
			if (cmd != nil) != c.wantCmd {
				t.Errorf("cmd non-nil = %v, want %v", cmd != nil, c.wantCmd)
			}
			if c.wantPhase == teardownExiting && c.phase != teardownExiting {
				if !got.teardownAt.Equal(now) || got.teardownExitPane != "" {
					t.Errorf("exiting bookkeeping: at=%v exitPane=%q", got.teardownAt, got.teardownExitPane)
				}
				// Nothing stale from the gate may reach the chip or the
				// lobby's closing value once the session is exiting.
				if got.teardownBlocked || got.teardownBlockReason != "" || got.teardownAuto {
					t.Errorf("stale gate fields: blocked=%v reason=%q auto=%v",
						got.teardownBlocked, got.teardownBlockReason, got.teardownAuto)
				}
				if v := closingPublishValue(got.teardown, got.teardownBlocked); v != "exiting" {
					t.Errorf("closing value = %q, want exiting", v)
				}
			}
		})
	}
}

// A refused value is recorded, so a re-read of it on the next poll (before
// the unset lands) is not refused, or acted on, a second time.
func TestHandleEndRequestRefusedOnceOnly(t *testing.T) {
	now := time.Unix(1754700000, 0).Add(10 * time.Minute)
	m := endReqTestModel(teardownIdle, StateIdle)
	raw := endRequestValue(endVerbEnd, now)
	m, _ = m.handleEndRequest(raw, now)
	m.teardownNote = ""
	m.teardown = teardownReady
	m, cmd := m.handleEndRequest(raw, now.Add(time.Second))
	if m.teardown != teardownReady || m.teardownNote != "" || cmd != nil {
		t.Errorf("second read of the same request acted: phase=%v note=%q cmd=%v", m.teardown, m.teardownNote, cmd != nil)
	}
}

// A remote commit ends the session: an armed `c` ladder must not stay armed
// under it, or a later `c` would respawn claude mid-exit.
func TestHandleEndRequestDisarmsRestart(t *testing.T) {
	now := time.Unix(1754700000, 0).Add(10 * time.Minute)
	m := endReqTestModel(teardownIdle, StateIdle)
	m.claudeRestartArmed = true
	got, _ := m.handleEndRequest(endRequestValue(endVerbForce, now), now)
	if got.teardown != teardownExiting || got.claudeRestartArmed {
		t.Errorf("phase=%v restartArmed=%v, want exiting and disarmed", got.teardown, got.claudeRestartArmed)
	}
}

// A remote force into an open dialog must close it before typing /exit: the
// Enter that submits /exit would otherwise confirm whatever option the dialog
// has highlighted. With no dialog open nothing is sent ahead of /exit, since a
// second Esc at an empty prompt opens claude's rewind menu.
func TestRemoteExitDismissArgs(t *testing.T) {
	esc := [][]string{{"send-keys", "-t", "%3", "Escape"}}
	for _, c := range []struct {
		kind StateKind
		want [][]string
	}{
		{StateAsking, esc},
		{StateAwaiting, esc},
		{StateIdle, nil},
		{StateBackground, nil},
		{StateUnsure, nil},
	} {
		if got := remoteExitDismissArgs("%3", c.kind); !reflect.DeepEqual(got, c.want) {
			t.Errorf("remoteExitDismissArgs(%v) = %v, want %v", c.kind, got, c.want)
		}
	}
	if got := remoteExitDismissArgs("", StateAsking); got != nil {
		t.Errorf("remoteExitDismissArgs with no pane = %v, want nil", got)
	}
}

// The one force predicate the head, the server and the page all share:
// mid-turn is busy, and so is a session still starting, whose screen may be
// one of claude's startup dialogs (folder trust, .mcp.json approval) where
// /exit's Enter would confirm the highlighted consent.
//
// remoteForceAllowed is an allow-list: every StateKind must be listed here,
// so adding a kind fails this test until its force verdict is decided. The
// walk runs until statePublishValue has no name for the kind (every real kind
// is published), and at least through StateUnsure, today's last.
func TestRemoteForceAllowed(t *testing.T) {
	want := map[StateKind]bool{
		StateIdle:       true,
		StateThinking:   false,
		StateTool:       false,
		StateAwaiting:   true,
		StateError:      true,
		StateCompacting: false,
		StateBackground: true,
		StateAsking:     true,
		StateWaiting:    false,
		StateUnsure:     true,
		StateBlocked:    false,
	}
	k := StateIdle
	for ; k <= StateUnsure || statePublishValue(State{Kind: k, ToolName: "x"}) != ""; k++ {
		w, listed := want[k]
		if !listed {
			t.Errorf("StateKind %d (%q) is not listed: decide whether force may end it", k, statePublishValue(State{Kind: k}))
			continue
		}
		if got := remoteForceAllowed(k); got != w {
			t.Errorf("remoteForceAllowed(%v) = %v, want %v", k, got, w)
		}
	}
	// Past the last kind, an undecided value is refused.
	if remoteForceAllowed(k) {
		t.Errorf("remoteForceAllowed(%d) = true for an unknown kind, want false", k)
	}
}

// The folder-trust dialog is published as Awaiting (trustOverride), so the
// server lets force through; the head knows it is still starting and refuses.
func TestHandleEndRequestRefusesTrustDialog(t *testing.T) {
	now := time.Unix(1754700000, 0).Add(10 * time.Minute)
	m := endReqTestModel(teardownIdle, StateWaiting)
	m.state = trustOverride(m.state, trustWatch{up: true, since: now})
	got, _ := m.handleEndRequest(endRequestValue(endVerbForce, now), now)
	if got.teardown != teardownIdle || got.teardownNote != "remote end refused: the folder trust prompt is open" {
		t.Errorf("phase=%v note=%q, want refused on the trust prompt", got.teardown, got.teardownNote)
	}
	// The server cannot see this dialog (it reads Awaiting), so the phone
	// learns why from the published verdict.
	want := []string{endResultValue(now, endVerdictRefused, "the folder trust prompt is open")}
	if !reflect.DeepEqual(got.endResults, want) {
		t.Errorf("results = %q, want %q", got.endResults, want)
	}
}

// Right before a remote /exit the head reads the claude pane: only a screen
// with no dialog on it is typed into. A dialog still up (the Esc didn't close
// it, or one opened after the state was read) and an unreadable pane both
// refuse, since /exit's Enter would answer whatever is highlighted.
func TestRemoteExitScreenNote(t *testing.T) {
	cases := []struct {
		name    string
		capture string
		err     error
		want    string
	}{
		{"capture error", "", errors.New("tmux: no such pane"), "couldn't read the screen"},
		{"blank capture", "\n\n  \n", nil, "couldn't read the screen"},
		{"permission dialog", readFixture(t, "dialog_permit_bash.txt"), nil, "a dialog is still open"},
		{"edit permission dialog", readFixture(t, "dialog_permit_edit.txt"), nil, "a dialog is still open"},
		{"question", readFixture(t, "dialog_ask_single.txt"), nil, "a dialog is still open"},
		{"multi-select question", readFixture(t, "dialog_ask_multi.txt"), nil, "a dialog is still open"},
		{"plan approval", readFixture(t, "dialog_plan.txt"), nil, "a dialog is still open"},
		// Claude Code's account dialog: refused by name, whatever row is
		// selected (the phone cannot see the selection).
		{"account dialog", readFixture(t, "dialog_account.txt"), nil, "claude is on Claude Code's account dialog"},
		{"account dialog, organization", readFixture(t, "dialog_account_org.txt"), nil, "claude is on Claude Code's account dialog"},
		{"account dialog, using", readFixture(t, "dialog_account_using.txt"), nil, "claude is on Claude Code's account dialog"},
		{"unrecognised select dialog", "Do you trust the files in this folder?\n\n❯ 1. Yes, proceed\n  2. No, exit\n\nEnter to confirm · Esc to cancel\n", nil, "a dialog is still open"},
		// A turn started since the poll: claude's working indicator.
		{"working", permitRunningCapture, nil, "claude is working"},
		// The indicator above a ten-item todo list, the prompt box and a
		// two-line statusline is still the bottom of the screen.
		{"working above a todo list", workingWithTodos, nil, "claude is working"},
		// The same words scrolled well up into the conversation are not.
		{"working words in scrollback", "(12s · esc to interrupt)\n" + strings.Repeat("output\n", remoteWorkingTailLines) + readFixture(t, "prompt_empty.txt"), nil, ""},
	}
	for _, name := range []string{"prompt_empty.txt", "prompt_bare.txt", "prompt_normal.txt", "prompt_draft.txt", "prompt_suggestion.txt", "prompt_trydraft.txt", "prompt_agentpanel.txt"} {
		cases = append(cases, struct {
			name    string
			capture string
			err     error
			want    string
		}{name, readFixture(t, name), nil, ""})
	}
	for _, c := range cases {
		if got := remoteExitScreenNote(c.capture, c.err); got != c.want {
			t.Errorf("%s: remoteExitScreenNote = %q, want %q", c.name, got, c.want)
		}
	}
}

// The pre-start guard needs a start stamp; a zero one would admit any
// leftover request from before a head restart.
func TestNewModelStampsStart(t *testing.T) {
	before := time.Now()
	m := newModel(defaultConfig(), filepath.Join(t.TempDir(), "x.jsonl"), "", false)
	if m.startedAt.Before(before) || m.startedAt.After(time.Now()) {
		t.Errorf("startedAt = %v, want stamped at construction", m.startedAt)
	}
}

// The poll delivers the request and the head acts on it.
func TestPollDeliversEndRequest(t *testing.T) {
	now := time.Now()
	m := teardownTestModel()
	m.teardown = teardownReady
	m.startedAt = now.Add(-time.Minute)
	raw := endRequestValue(endVerbEnd, now)
	next, cmd := m.Update(dataMsg{time: now, rateLimitErr: errors.New("no rate limits in this test"), endRequest: raw})
	got := next.(model)
	if got.teardown != teardownExiting || got.endRequestSeen != raw || cmd == nil {
		t.Errorf("phase=%v seen=%q cmd=%v, want exiting, consumed, cmds issued", got.teardown, got.endRequestSeen, cmd != nil)
	}
}

// A ready gate is only evidence as of the poll that opened it: when the same
// poll that carries the request also shows the session resumed, the gate
// reopens first and the request must not commit on the stale evidence.
func TestPollEndRequestJudgedAfterGateReopens(t *testing.T) {
	now := time.Now()
	base, _ := pollPrompt(teardownTestModel(), "start the work", now.Add(-time.Second))
	base.teardown = teardownReady
	base.startedAt = now.Add(-time.Minute)
	raw := endRequestValue(endVerbEnd, now)
	msg := dataMsg{time: now, rateLimitErr: errors.New("no rate limits in this test"), endRequest: raw}
	msg.newEvents = []Event{{Type: "user", UserText: "one more thing", Timestamp: now.Format(time.RFC3339)}}
	next, _ := base.Update(msg)
	got := next.(model)
	if got.teardown == teardownExiting {
		t.Fatal("end request committed on a gate the same poll reopened")
	}
	// Next poll, same value still set: judged against the reopened phase.
	next, _ = got.Update(dataMsg{time: now.Add(time.Second), rateLimitErr: errors.New("no rate limits in this test"), endRequest: raw})
	got = next.(model)
	if got.teardown == teardownExiting || got.teardownNote != "remote end refused: not ready" {
		t.Errorf("phase=%v note=%q, want refused as not ready", got.teardown, got.teardownNote)
	}
}

// A refusal right after a "left typed in prompt" warning is added to it, not
// written over it: that warning is what stops the next Enter at the desk
// submitting the leftover text unannounced. Once the warning has expired, or
// for any other note, the refusal replaces the note as before.
func TestRefuseEndRequestKeepsLeftTypedWarning(t *testing.T) {
	const left = "/exit typed but not submitted"
	const refusal = "remote end refused: not ready"
	at := time.Now()
	warned := func(t *testing.T, m model) model {
		t.Helper()
		next, _ := m.update(teardownSentMsg{note: left, keepNote: true, leftTyped: true, gen: m.teardownGen})
		got := next.(model)
		if got.teardownNote != left || !got.teardownNoteLeftTyped {
			t.Fatalf("note=%q leftTyped=%v, want the warning flagged", got.teardownNote, got.teardownNoteLeftTyped)
		}
		return got
	}

	t.Run("dropped answer, within TTL", func(t *testing.T) {
		m := warned(t, teardownTestModel())
		got := m.refuseEndRequest("not ready", "raw", at, m.teardownNoteAt.Add(time.Second))
		if want := left + "; " + refusal; got.teardownNote != want {
			t.Errorf("note = %q, want %q", got.teardownNote, want)
		}
		if len(got.endResults) != 1 {
			t.Errorf("results = %q, want the refusal published", got.endResults)
		}
	})
	t.Run("current answer aborts, within TTL", func(t *testing.T) {
		m := teardownTestModel()
		m.teardown = teardownExiting
		m.teardownAt = time.Now()
		m = warned(t, m)
		if m.teardown != teardownIdle {
			t.Fatalf("phase = %v, want aborted", m.teardown)
		}
		got := m.refuseEndRequest("not ready", "raw", at, m.teardownNoteAt.Add(time.Second))
		if want := left + "; " + refusal; got.teardownNote != want {
			t.Errorf("note = %q, want %q", got.teardownNote, want)
		}
	})
	t.Run("expired warning is replaced", func(t *testing.T) {
		m := warned(t, teardownTestModel())
		got := m.refuseEndRequest("not ready", "raw", at, m.teardownNoteAt.Add(teardownNoteTTL))
		if got.teardownNote != refusal || got.teardownNoteLeftTyped {
			t.Errorf("note=%q leftTyped=%v, want %q unflagged", got.teardownNote, got.teardownNoteLeftTyped, refusal)
		}
	})
	t.Run("other note is replaced", func(t *testing.T) {
		now := time.Now()
		m := teardownTestModel().abortTeardown("claude didn't exit", now)
		got := m.refuseEndRequest("not ready", "raw", at, now.Add(time.Second))
		if got.teardownNote != refusal {
			t.Errorf("note = %q, want %q", got.teardownNote, refusal)
		}
	})
}

// A request that arrives while the session is already exiting is refused
// through refuseEndRequest: its chip note joins a live "left typed in prompt"
// warning, keeping the warning's flag, and otherwise replaces the note, and
// it publishes a refused "already exiting" verdict under its own stamp.
func TestEndRequestWhileExitingKeepsLeftTypedWarning(t *testing.T) {
	const left = "/exit may be left typed in prompt"
	const refusedNote = "remote end refused: already exiting"
	base := time.Unix(1754700000, 0).Add(10 * time.Minute)
	exiting := func() model {
		m := endReqTestModel(teardownExiting, StateIdle)
		m.teardownAt = base.Add(-time.Second)
		return m
	}

	t.Run("live warning is kept", func(t *testing.T) {
		m := exiting().setLeftTypedNote(left, base)
		now := base.Add(time.Second)
		got, _ := m.handleEndRequest(endRequestValue(endVerbForce, now), now)
		if want := left + "; " + refusedNote; got.teardownNote != want || !got.teardownNoteLeftTyped {
			t.Errorf("note=%q leftTyped=%v, want %q still flagged", got.teardownNote, got.teardownNoteLeftTyped, want)
		}
		want := []string{endResultValue(now, endVerdictRefused, "already exiting")}
		if got.teardown != teardownExiting || !reflect.DeepEqual(got.endResults, want) {
			t.Errorf("phase=%v results=%q, want still exiting with %q", got.teardown, got.endResults, want)
		}
	})
	t.Run("expired warning is replaced", func(t *testing.T) {
		m := exiting().setLeftTypedNote(left, base)
		now := base.Add(teardownNoteTTL)
		got, _ := m.handleEndRequest(endRequestValue(endVerbEnd, now), now)
		if got.teardownNote != refusedNote || got.teardownNoteLeftTyped || !got.teardownNoteAt.Equal(now) {
			t.Errorf("note=%q leftTyped=%v at=%v, want %q unflagged at %v", got.teardownNote, got.teardownNoteLeftTyped, got.teardownNoteAt, refusedNote, now)
		}
	})
	t.Run("other note is replaced", func(t *testing.T) {
		m := exiting()
		m.teardownNote, m.teardownNoteAt = "some earlier note", base
		now := base.Add(time.Second)
		got, _ := m.handleEndRequest(endRequestValue(endVerbForce, now), now)
		if got.teardownNote != refusedNote || got.teardownNoteLeftTyped {
			t.Errorf("note=%q leftTyped=%v, want %q unflagged", got.teardownNote, got.teardownNoteLeftTyped, refusedNote)
		}
	})
}

// workingWithTodos is a running turn laid out the way claude draws it: the
// indicator, a ten-item todo list under it, the effort line, the prompt box,
// the mode line and a two-line statusline (18 non-blank lines from the
// indicator down).
var workingWithTodos = "⏺ Reading the config\n\n" +
	"✻ Cogitating… (42s · ↓ 1.2k tokens · esc to interrupt)\n" +
	"  ⎿  ☒ Read the teardown code\n" +
	"     ☒ Find where the kill starts\n" +
	"     ☐ Add the kill deadline\n" +
	"     ☐ Factor the abort helper\n" +
	"     ☐ Ignore esc during the kill\n" +
	"     ☐ Add the lookup failure tests\n" +
	"     ☐ Fix the record retry docs\n" +
	"     ☐ Log unparseable rows\n" +
	"     ☐ Log record removal errors\n" +
	"     ☐ Run the full test suite\n" +
	"\n" +
	"                                                  ◐ medium · /effort\n" +
	"────────────────────────────────────────────────────────────────────\n" +
	"❯ \n" +
	"────────────────────────────────────────────────────────────────────\n" +
	"  ⏵⏵ auto mode on (shift+tab to cycle)\n" +
	"  opus 5.5 · ctx 41%\n" +
	"  main · 3 changed\n" +
	"\n\n\n"

func TestClaudeWorkingUpUnderTodos(t *testing.T) {
	if !claudeWorkingUp(workingWithTodos) {
		t.Error("the working indicator above a ten-item todo list was not seen")
	}
	n := 0
	for _, l := range strings.Split(workingWithTodos, "\n") {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	// Everything from the indicator down, plus the two lines above it.
	if below := n - 2; below > remoteWorkingTailLines {
		t.Errorf("fixture has %d lines from the indicator down, over the bound %d", below, remoteWorkingTailLines)
	}
}

// An `end` or force commit clears a note left on the chip from an earlier
// attempt (a refusal), but keeps a live "left typed in prompt" warning:
// remoteExitCmd may refuse before its C-u, leaving /exit typed. The warning
// goes only when a send's success answer shows the C-u ran; a failure answer
// aborts with the warning still ahead of its own note.
func TestHandleEndRequestCommitKeepsLeftTypedWarning(t *testing.T) {
	const left = "/exit left typed in prompt"
	// The real clock: the send answer's handler judges the warning's TTL
	// against time.Now().
	now := time.Now()
	for _, verb := range []endVerb{endVerbEnd, endVerbForce} {
		t.Run(string(verb)+" refusal note cleared", func(t *testing.T) {
			m := endReqTestModel(teardownReady, StateIdle)
			m.teardownNote = "remote end refused: not ready"
			m.teardownNoteAt = now.Add(-time.Second)
			m, _ = m.handleEndRequest(endRequestValue(verb, now), now)
			if m.teardown != teardownExiting || m.teardownNote != "" || m.teardownNoteLeftTyped {
				t.Errorf("phase=%v note=%q leftTyped=%v, want committed with the note cleared", m.teardown, m.teardownNote, m.teardownNoteLeftTyped)
			}
		})
		commit := func(t *testing.T) model {
			t.Helper()
			m := endReqTestModel(teardownReady, StateIdle).setLeftTypedNote(left, now.Add(-time.Second))
			// A refusal joined the warning; the commit drops it, not the warning.
			m = m.setTeardownNote("remote end refused: not ready", now.Add(-time.Second))
			m, _ = m.handleEndRequest(endRequestValue(verb, now), now)
			if m.teardown != teardownExiting || m.teardownNote != left || !m.teardownNoteLeftTyped {
				t.Fatalf("phase=%v note=%q leftTyped=%v, want committed with only the warning kept", m.teardown, m.teardownNote, m.teardownNoteLeftTyped)
			}
			return m
		}
		t.Run(string(verb)+" warning kept until the C-u", func(t *testing.T) {
			m := commit(t)
			next, _ := m.update(teardownSentMsg{pane: "%1", gen: m.teardownGen})
			got := next.(model)
			if got.teardownNote != "" || got.teardownNoteLeftTyped || got.teardownNoteWarning != "" {
				t.Errorf("note=%q leftTyped=%v warning=%q, want cleared by the send's success", got.teardownNote, got.teardownNoteLeftTyped, got.teardownNoteWarning)
			}
		})
		t.Run(string(verb)+" refused send keeps the warning", func(t *testing.T) {
			m := commit(t)
			next, _ := m.update(teardownSentMsg{note: "a dialog is still open", keepNote: true, gen: m.teardownGen})
			got := next.(model)
			if want := left + "; a dialog is still open"; got.teardown != teardownIdle || got.teardownNote != want || !got.teardownNoteLeftTyped {
				t.Errorf("phase=%v note=%q leftTyped=%v, want aborted showing %q, still flagged", got.teardown, got.teardownNote, got.teardownNoteLeftTyped, want)
			}
		})
	}
}

// Repeated refusals while a left-typed warning is shown keep only the warning
// and the latest note; the note does not grow with each refusal.
func TestSetTeardownNoteDoesNotGrow(t *testing.T) {
	const left = "/exit may be left typed in prompt"
	base := time.Unix(1754700000, 0)
	m := teardownTestModel().setLeftTypedNote(left, base)
	for i := 1; i <= 5; i++ {
		m = m.setTeardownNote(fmt.Sprintf("remote end refused: try %d", i), base.Add(time.Duration(i)*time.Second))
	}
	if want := left + "; remote end refused: try 5"; m.teardownNote != want || !m.teardownNoteLeftTyped {
		t.Errorf("note=%q leftTyped=%v, want %q still flagged", m.teardownNote, m.teardownNoteLeftTyped, want)
	}
	// A flagged note set directly (no separate warning) is taken as the
	// warning once, and does not grow either.
	m = teardownTestModel()
	m.teardownNote, m.teardownNoteAt, m.teardownNoteLeftTyped = left, base, true
	m = m.setTeardownNote("a", base.Add(time.Second))
	m = m.setTeardownNote("b", base.Add(2*time.Second))
	if want := left + "; b"; m.teardownNote != want {
		t.Errorf("note = %q, want %q", m.teardownNote, want)
	}
}

// remoteExitPromptNote over every real prompt fixture, with claude's vim mode
// off and on: the idle screens a remote /exit meets (an agent panel under
// the footer, a suggested prompt, a one-line draft) pass, and only a box in
// vim NORMAL mode or a screen with no box refuses. A fixture added without a
// verdict here fails, so each new screen is decided.
func TestRemoteExitPromptNoteFixtures(t *testing.T) {
	const unrecognised = "the prompt isn't recognised"
	want := map[string][2]string{ // {vim off, vim on}
		"prompt_agentpanel.txt": {"", ""},
		"prompt_asking.txt":     {unrecognised, unrecognised},
		"prompt_bare.txt":       {"", ""},
		"prompt_draft.txt":      {"", ""},
		"prompt_empty.txt":      {"", ""},
		"prompt_exit_typed.txt": {"", ""},
		// No "-- INSERT --" footer: only vim mode makes that NORMAL.
		"prompt_normal.txt":     {"", remoteExitVimNormalNote},
		"prompt_suggestion.txt": {"", ""},
		"prompt_trydraft.txt":   {"", ""},
	}
	files, err := filepath.Glob("testdata/prompt_*.txt")
	if err != nil || len(files) == 0 {
		t.Fatalf("no prompt fixtures (err %v)", err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		w, ok := want[name]
		if !ok {
			t.Errorf("%s: no verdict decided for this fixture", name)
			continue
		}
		raw := readFixture(t, name)
		for i, vim := range []bool{false, true} {
			if got := remoteExitPromptNote(raw, vim); got != w[i] {
				t.Errorf("%s vim=%v: note = %q, want %q", name, vim, got, w[i])
			}
		}
	}
	// A draft spanning two rows is refused before typing, vim on or off.
	draft := readFixture(t, "prompt_draft.txt")
	const line = "please look at the half typed draft"
	twoRows := strings.Replace(draft, line, line+"\n  and a second line", 1)
	if twoRows == draft {
		t.Fatalf("prompt_draft.txt no longer holds %q", line)
	}
	for _, vim := range []bool{false, true} {
		if got := remoteExitPromptNote(twoRows, vim); got != remoteExitMultiLineNote {
			t.Errorf("two-row draft vim=%v: note = %q, want %q", vim, got, remoteExitMultiLineNote)
		}
	}
}

// promptBoxText reads the one line in claude's input box, whatever is drawn
// around it.
func TestPromptBoxText(t *testing.T) {
	rule := strings.Repeat("─", 30)
	footer := "  -- INSERT -- ⏵⏵ auto mode on\n"
	for _, c := range []struct {
		name   string
		screen string
		text   string
		ok     bool
	}{
		{name: "/exit typed, command menu below the box",
			screen: "● Done.\n" + rule + "\n❯ /exit\n" + rule + "\n  /exit      Exit the CLI\n  /export    Export the conversation\n  /extra-usage  Configure extra usage\n",
			text:   "/exit", ok: true},
		{name: "/exit typed, real capture (menu above the box)", screen: readFixture(t, "prompt_exit_typed.txt"), text: "/exit", ok: true},
		{name: "dim-only placeholder reads empty",
			screen: rule + "\n\x1b[39m❯ \x1b[2mTry \"fix typecheck errors\"\x1b[0m\n" + rule + "\n" + footer, text: "", ok: true},
		{name: "real placeholder", screen: readFixture(t, "prompt_empty.txt"), text: "", ok: true},
		{name: "NBSP after the glyph", screen: readFixture(t, "prompt_draft.txt"), text: "please look at the half typed draft", ok: true},
		{name: "two lines in the box", screen: rule + "\n❯ first line\n  second line\n" + rule + "\n" + footer},
		{name: "no glyph", screen: rule + "\n  1. Yes\n" + rule + "\n" + footer},
		{name: "adjacent rules", screen: "out\n" + rule + "\n" + rule + "\n" + footer},
		{name: "a single rule", screen: "out\n" + rule + "\n" + footer},
		{name: "no rules", screen: "some output\nand more\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			text, ok := promptBoxText(c.screen)
			if text != c.text || ok != c.ok {
				t.Errorf("promptBoxText = (%q, %v), want (%q, %v)", text, ok, c.text, c.ok)
			}
		})
	}
}

// promptBoxHolds looks inside the box only: claude's command menu, drawn
// above the box in the real capture, also says /exit.
func TestPromptBoxHolds(t *testing.T) {
	rule := strings.Repeat("─", 30)
	for _, c := range []struct {
		name   string
		screen string
		want   bool
	}{
		{"real capture with /exit typed", readFixture(t, "prompt_exit_typed.txt"), true},
		{"/exit on the box's second row", rule + "\n❯ draft\n  /exit\n" + rule + "\n", true},
		{"/exit only in the menu above the box", "  /exit   Exit the CLI\n" + rule + "\n❯ draft\n" + rule + "\n", false},
		{"empty box", readFixture(t, "prompt_empty.txt"), false},
		{"no box", "/exit\n", false},
	} {
		if got := promptBoxHolds(c.screen, exitCommandText); got != c.want {
			t.Errorf("%s: promptBoxHolds = %v, want %v", c.name, got, c.want)
		}
	}
}

// promptMenuOK reads only the block of rows directly on top of the box: a
// highlighted menu row must be /exit, no menu is fine, and an old prompt's
// "❯" above the blank row is not a menu.
func TestPromptMenuOK(t *testing.T) {
	rule := strings.Repeat("─", 30)
	box := rule + "\n❯ /exit\n" + rule + "\n  -- INSERT --\n"
	continuation := strings.Repeat(" ", 20) + "a description wrapped onto its own row\n"
	transcript := strings.Repeat("  some wrapped transcript prose\n  ⎿  a tool result row\n", promptMenuWindow)
	for _, c := range []struct {
		name   string
		screen string
		want   bool
	}{
		{"real capture, /exit highlighted", readFixture(t, "prompt_exit_typed.txt"), true},
		{"no menu", "● Done.\n\n" + box, true},
		{"menu highlighting /export", "out\n\n    /exit     Exit the CLI\n  ❯ /export   Export\n" + box, false},
		{"menu highlighting /exit-other", "out\n\n  ❯ /exit-other   Something\n    /exit   Exit the CLI\n" + box, false},
		{"menu highlighting /exit at the row's end", "out\n\n  ❯ /exit\n    /export   Export\n" + box, true},
		{"old prompt above the blank row", "❯ /export the answer\n\n" + box, true},
		{"old prompt above an earlier rule", "❯ /export the answer\n" + rule + "\n" + box, true},
		{"no box", "❯ /export\n", true},
		// A dialog's screen can put a past "❯" row right on the rule: read
		// as the menu, it refuses (the safe direction).
		{"past prompt directly on the top rule", "out\n❯ /export the answer\n" + box, false},
		// A block of menu-shaped rows (description continuations, deeply
		// indented) running past promptMenuWindow rows with no blank row,
		// earlier rule, non-menu row or top of screen to end it: not
		// readable as a menu.
		{"block longer than the window", "out\n\n" + strings.Repeat(continuation, promptMenuWindow+1) + box, false},
		// The same block that reaches the top of the screen within the
		// window is bounded, and has no "❯" row.
		{"block ending at the top of the screen", strings.Repeat(continuation, promptMenuWindow-1) + box, true},
		// A menu drawn straight against a long block of transcript text:
		// the first non-menu row ends the block, so it does not run into
		// the window cap, and the menu in it is read.
		{"menu against a long transcript block, /exit highlighted", "⏺ Done.\n" + transcript + "  ❯ /exit     Exit the CLI\n    /export   Export\n" + continuation + box, true},
		{"menu against a long transcript block, /export highlighted", "⏺ Done.\n" + transcript + "    /exit     Exit the CLI\n  ❯ /export   Export\n" + continuation + box, false},
		// A stray "❯" row read as the menu passes when it reads /exit.
		{"stray row reading /exit", "out\n❯ /exit\n" + box, true},
		// Known blind spot, pinned: a blank row inside a menu hides the "❯"
		// row above it, so the menu reads as none.
		{"blank row inside the menu", "out\n\n  ❯ /export   Export\n\n    /exit   Exit the CLI\n" + box, true},
	} {
		if got := promptMenuOK(c.screen); got != c.want {
			t.Errorf("%s: promptMenuOK = %v, want %v", c.name, got, c.want)
		}
	}
	// Every idle prompt capture in testdata (a blank row between the
	// conversation and the box) passes, menu or no menu. prompt_asking.txt is a question
	// dialog, not the idle box: its "❯ 1. Yes" sits on a rule and refuses.
	files, err := filepath.Glob("testdata/prompt_*.txt")
	if err != nil || len(files) == 0 {
		t.Fatalf("no prompt fixtures (err %v)", err)
	}
	for _, f := range files {
		want := filepath.Base(f) != "prompt_asking.txt"
		if got := promptMenuOK(readFixture(t, filepath.Base(f))); got != want {
			t.Errorf("%s: promptMenuOK = %v, want %v", f, got, want)
		}
	}
}
