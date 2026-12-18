package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeTmux answers the reads runDefer makes and records every other
// invocation, so tests can assert on the exact set-option argv.
type fakeTmux struct {
	self, mark, fleet string
	calls             [][]string
	logPath           string
}

func (f *fakeTmux) run(args ...string) (string, error) {
	switch args[0] {
	case "display-message":
		if strings.Contains(args[len(args)-1], "session_name") {
			return f.self + "\n", nil
		}
		return f.mark + "\n", nil
	case "list-sessions":
		return f.fleet, nil
	}
	f.calls = append(f.calls, args)
	return "", nil
}

var fixedNow = time.UnixMilli(1766000000000)

func newFakeTmux(mark string) *fakeTmux {
	return &fakeTmux{self: "claudemux", mark: mark,
		fleet: "claudemux\t1762000000\nphenix\t1762999999\nphenix-2\t1763000000\n"}
}

func paneEnv(k string) string {
	if k == "TMUX_PANE" {
		return "%7"
	}
	return ""
}

func runDeferT(f *fakeTmux, env func(string) string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	rc := runDefer(args, &out, &errb, env, f.run, func() time.Time { return fixedNow }, f.logPath)
	return rc, out.String(), errb.String()
}

func TestDeferCmdWaitOn(t *testing.T) {
	f := newFakeTmux("")
	rc, _, errs := runDeferT(f, paneEnv, "--wait-on", "phenix-2", "--reason", "waiting on phenix-2: fix")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	want := deferLinkedArgs("%7", deferWaitValue, "waiting on phenix-2: fix", deferLink{"phenix-2", "1763000000"})
	if len(f.calls) != 1 || !reflect.DeepEqual(f.calls[0], want) {
		t.Errorf("calls = %q, want one call %q", f.calls, want)
	}
}

func TestDeferCmdDefaultReason(t *testing.T) {
	f := newFakeTmux("")
	if rc, _, errs := runDeferT(f, paneEnv, "--wait-on", "phenix"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	want := deferLinkedArgs("%7", deferWaitValue, "waiting on phenix", deferLink{"phenix", "1762999999"})
	if len(f.calls) != 1 || !reflect.DeepEqual(f.calls[0], want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
}

// A reason alone defers with no link. Over an earlier linked wait it must also
// remove that link, or the old blocker finishing would release the new defer.
func TestDeferCmdReasonOnly(t *testing.T) {
	const reason = "AG-1678 portal resize at 9 PM ET"
	for _, mark := range []string{"", "wait\twaiting on phenix\tphenix\t1762999999\t1"} {
		f := newFakeTmux(mark)
		rc, _, errs := runDeferT(f, paneEnv, "--reason", reason)
		if rc != 0 {
			t.Fatalf("mark %q: rc=%d stderr=%s", mark, rc, errs)
		}
		want := deferValueArgs("%7", true, deferWaitValue, reason)
		if len(f.calls) != 1 || !reflect.DeepEqual(f.calls[0], want) {
			t.Fatalf("mark %q: calls = %q, want one call %q", mark, f.calls, want)
		}
		argv := strings.Join(f.calls[0], " ")
		for _, opt := range []string{deferOnOption, deferOnCreatedOption, deferOnSeenOption} {
			if !strings.Contains(argv+" ", "-u "+opt+" ") {
				t.Errorf("mark %q: %s is not unset: %q", mark, opt, argv)
			}
		}
	}
}

func TestDeferCmdRespectsUserMark(t *testing.T) {
	for _, args := range [][]string{{"--wait-on", "phenix"}, {"--reason", "CI"}, {"--clear"}} {
		f := newFakeTmux(deferOnValue)
		rc, out, _ := runDeferT(f, paneEnv, args...)
		if rc != 0 || !strings.Contains(out, "skipped: this session is deferred by the user") {
			t.Errorf("%v: rc=%d out=%q", args, rc, out)
		}
		if len(f.calls) != 0 {
			t.Errorf("%v: touched tmux: %q", args, f.calls)
		}
	}
}

func TestDeferCmdClear(t *testing.T) {
	f := newFakeTmux(deferWaitValue)
	if rc, _, errs := runDeferT(f, paneEnv, "--clear"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	want := deferArgs("%7", false, "")
	if len(f.calls) != 1 || !reflect.DeepEqual(f.calls[0], want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
}

func TestDeferCmdUnknownSession(t *testing.T) {
	f := newFakeTmux("")
	rc, _, _ := runDeferT(f, paneEnv, "--wait-on", "nope")
	if rc != 1 || len(f.calls) != 0 {
		t.Errorf("rc=%d calls=%q", rc, f.calls)
	}
}

func TestDeferCmdSelf(t *testing.T) {
	f := newFakeTmux("")
	rc, _, _ := runDeferT(f, paneEnv, "--wait-on", "claudemux")
	if rc != 1 || len(f.calls) != 0 {
		t.Errorf("rc=%d calls=%q", rc, f.calls)
	}
}

func TestDeferCmdNoPane(t *testing.T) {
	f := newFakeTmux("")
	rc, _, _ := runDeferT(f, func(string) string { return "" }, "--wait-on", "phenix")
	if rc != 1 || len(f.calls) != 0 {
		t.Errorf("rc=%d calls=%q", rc, f.calls)
	}
}

func TestDeferCmdSessionNameWithPrefixSibling(t *testing.T) {
	f := newFakeTmux("")
	if rc, _, errs := runDeferT(f, paneEnv, "--wait-on", "phenix"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	want := deferLinkedArgs("%7", deferWaitValue, "waiting on phenix", deferLink{"phenix", "1762999999"})
	if !reflect.DeepEqual(f.calls[0], want) {
		t.Errorf("got %q, want %q", f.calls[0], want)
	}
}

func TestDeferCmdBadUsage(t *testing.T) {
	for _, args := range [][]string{
		{}, {"--wait-on"}, {"--wait-on", "a", "--clear"}, {"--bogus"},
		{"--reason", ""}, {"--reason", " \t\n"}, {"--reason", "CI", "--clear"}, {"--reason", "CI", "extra"},
		// An empty --wait-on is a name that went missing, not a reason-only
		// defer: setting an unlinked mark would lose the automatic release.
		{"--wait-on", "", "--reason", "CI"},
	} {
		f := newFakeTmux("")
		if rc, _, _ := runDeferT(f, paneEnv, args...); rc != 2 || len(f.calls) != 0 {
			t.Errorf("%v: rc=%d calls=%q", args, rc, f.calls)
		}
	}
}

func TestDeferCmdTmuxFailureWritesNothing(t *testing.T) {
	var calls int
	rc := runDefer([]string{"--clear"}, &bytes.Buffer{}, &bytes.Buffer{}, paneEnv,
		func(args ...string) (string, error) {
			if args[0] == "set-option" {
				calls++
			}
			return "", errors.New("boom")
		}, time.Now, "")
	if rc != 1 || calls != 0 {
		t.Errorf("rc=%d set-option calls=%d, want 1 and 0", rc, calls)
	}
}

func TestDeferOnEventWrites(t *testing.T) {
	f := newFakeTmux("")
	rc, _, errs := runDeferT(f, paneEnv, "--on-event", "beejax-roll")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	want := deferEventArgs("%7", deferWaitValue, "@beejax-roll", deferEvent{"beejax-roll", "1766000000000"})
	if len(f.calls) != 1 || !reflect.DeepEqual(f.calls[0], want) {
		t.Fatalf("calls = %q, want one call %q", f.calls, want)
	}
	chain := strings.Join(f.calls[0], " ")
	for _, w := range []string{
		"@claudemux_defer wait",
		"@claudemux_defer_reason @beejax-roll",
		"@claudemux_defer_event beejax-roll",
		"@claudemux_defer_event_since 1766000000000",
		"-u " + deferOnOption,
	} {
		if !strings.Contains(chain, w) {
			t.Errorf("chain lacks %q: %s", w, chain)
		}
	}
}

func TestDeferOnEventReason(t *testing.T) {
	f := newFakeTmux("")
	if rc, _, errs := runDeferT(f, paneEnv, "--on-event", "x", "--reason", "clean flags"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	want := deferEventArgs("%7", deferWaitValue, "@x clean flags", deferEvent{"x", "1766000000000"})
	if len(f.calls) != 1 || !reflect.DeepEqual(f.calls[0], want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
}

func TestDeferOnEventUsage(t *testing.T) {
	for _, args := range [][]string{
		{"--on-event", "x", "--wait-on", "y"},
		{"--on-event", "x", "--clear"},
		{"--on-event", "Bad"},
		{"--on-event", ""},
	} {
		f := newFakeTmux("")
		if rc, _, _ := runDeferT(f, paneEnv, args...); rc != 2 || len(f.calls) != 0 {
			t.Errorf("%v: rc=%d calls=%q", args, rc, f.calls)
		}
	}
	f := newFakeTmux(deferOnValue)
	rc, out, _ := runDeferT(f, paneEnv, "--on-event", "x")
	if rc != 0 || len(f.calls) != 0 || !strings.Contains(out, "skipped") {
		t.Errorf("user mark: rc=%d out=%q calls=%q", rc, out, f.calls)
	}
}

func TestDeferOnEventNewHint(t *testing.T) {
	f := newFakeTmux("")
	f.logPath = filepath.Join(t.TempDir(), "events.log")
	_, out, _ := runDeferT(f, paneEnv, "--on-event", "x")
	if strings.TrimSpace(out) != newEventHint("x") {
		t.Errorf("empty log: out = %q, want hint %q", out, newEventHint("x"))
	}
	if err := appendEvent(f.logPath, "x", "", fixedNow); err != nil {
		t.Fatal(err)
	}
	_, out, _ = runDeferT(f, paneEnv, "--on-event", "x")
	if out != "" {
		t.Errorf("known event printed %q", out)
	}
}
