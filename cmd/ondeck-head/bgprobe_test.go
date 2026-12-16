package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// bgProbedShellLaunch is a background shell launch carrying the harness's
// backgroundOutputPath, as Claude Code 2.1.2xx writes it — captured from the
// ag-admin-2 poll loop (2026-12-07) with the path moved under a temp dir.
func bgProbedShellLaunch(t *testing.T, id, ts, outputPath string) []Event {
	t.Helper()
	use := "toolu_" + id
	res := bgShellResult(id)
	res["backgroundOutputPath"] = outputPath
	return bgParse(t,
		bgToolUseLine(t, use, "Bash", ts, map[string]any{
			"command": "while true; do sleep 300; done", "run_in_background": true,
		}),
		bgResultLine(t, use, "Command running in background with ID: "+id+
			". Output is being written to: "+outputPath, ts, res),
	)
}

// shellOutputFile makes the output file a probed shell's launch names.
func shellOutputFile(t *testing.T, id string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tasks", id+".output")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

var shellLaunchAt = time.Date(2026, 12, 7, 14, 51, 0, 0, time.UTC)

// trackedProbedShell is a tracker holding one confirmed probed shell launched
// at shellLaunchAt, observed live.
func trackedProbedShell(t *testing.T, id string) (*bgTracker, string) {
	t.Helper()
	path := shellOutputFile(t, id)
	b := newBgTracker()
	b.observe(bgProbedShellLaunch(t, id, shellLaunchAt.Format(time.RFC3339), path), shellLaunchAt)
	return &b, path
}

func TestExtractLaunchReadsBackgroundOutputPath(t *testing.T) {
	events := bgProbedShellLaunch(t, "bze1qik6z", "2026-12-07T14:51:00Z", "/private/tmp/claude-501/p/s/tasks/bze1qik6z.output")
	var got []bgLaunch
	for _, e := range events {
		got = append(got, bgLaunches(e)...)
	}
	if len(got) != 1 || got[0].ID != "bze1qik6z" || got[0].OutputPath != "/private/tmp/claude-501/p/s/tasks/bze1qik6z.output" {
		t.Fatalf("launches = %+v, want one shell carrying its output path", got)
	}
}

// The ag-admin-2 bug (2026-12-07): a poll loop waiting on a job at 20:00 went
// Unsure at the 30-minute shell cap while its pane read "1 shell still
// running". A probe that finds the output file held must keep it counting.
func TestBgShellPastCapCountsWhileProbeFindsItRunning(t *testing.T) {
	b, path := trackedProbedShell(t, "bze1qik6z")
	late := shellLaunchAt.Add(bgShellMaxAge + time.Minute)

	// Before any verdict: still counting, and a probe is due.
	if n, _ := b.outstanding(late); n != 1 {
		t.Fatalf("outstanding = %d, want 1 while the first probe is out", n)
	}
	due := b.shellProbesDue(late)
	if due["bze1qik6z"] != path {
		t.Fatalf("shellProbesDue = %v, want the shell's output path", due)
	}
	if again := b.shellProbesDue(late); len(again) != 0 {
		t.Errorf("shellProbesDue = %v while a probe is out, want none", again)
	}

	b.observeShellProbe("bze1qik6z", path, true, true, late)
	hours := shellLaunchAt.Add(5 * time.Hour)
	if n, oldest := b.outstanding(hours); n != 1 || !oldest.Equal(shellLaunchAt) {
		t.Errorf("outstanding = %d, %v; want 1 since the launch", n, oldest)
	}
	if b.unsure() != 0 {
		t.Errorf("unsure = %d, want 0: the shell is running", b.unsure())
	}
}

func TestBgShellProbeIsThrottled(t *testing.T) {
	b, path := trackedProbedShell(t, "aaa")
	late := shellLaunchAt.Add(bgShellMaxAge + time.Minute)
	b.shellProbesDue(late)
	b.observeShellProbe("aaa", path, true, true, late)
	if due := b.shellProbesDue(late.Add(bgShellProbeEvery - time.Second)); len(due) != 0 {
		t.Errorf("shellProbesDue = %v inside bgShellProbeEvery, want none", due)
	}
	if due := b.shellProbesDue(late.Add(bgShellProbeEvery)); len(due) != 1 {
		t.Errorf("shellProbesDue = %v after bgShellProbeEvery, want the shell again", due)
	}
}

func TestBgShellInsideCapIsNotProbed(t *testing.T) {
	b, _ := trackedProbedShell(t, "aaa")
	if due := b.shellProbesDue(shellLaunchAt.Add(bgShellMaxAge)); len(due) != 0 {
		t.Errorf("shellProbesDue = %v inside the cap, want none", due)
	}
}

// A shell the probe finds gone drops with doubt, exactly as the cap did: the
// head never saw it finish.
func TestBgShellProbeFindingItGoneLeavesDoubt(t *testing.T) {
	b, path := trackedProbedShell(t, "aaa")
	late := shellLaunchAt.Add(bgShellMaxAge + time.Minute)
	b.shellProbesDue(late)
	b.observeShellProbe("aaa", path, false, true, late)
	if n, _ := b.outstanding(late); n != 0 {
		t.Errorf("outstanding = %d, want 0", n)
	}
	if b.unsure() != 1 {
		t.Errorf("unsure = %d, want 1", b.unsure())
	}
}

// A probe that could not run is the cap's answer, not a reprieve: an unknown
// must not hold a session in Background for a day.
func TestBgShellFailedProbeIsDead(t *testing.T) {
	b, path := trackedProbedShell(t, "aaa")
	late := shellLaunchAt.Add(bgShellMaxAge + time.Minute)
	b.shellProbesDue(late)
	b.observeShellProbe("aaa", path, true, false, late)
	if n, _ := b.outstanding(late); n != 0 {
		t.Errorf("outstanding = %d, want 0 after a failed probe", n)
	}
}

func TestBgShellOutputFileGoneIsDeadWithoutProbe(t *testing.T) {
	b, path := trackedProbedShell(t, "aaa")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	late := shellLaunchAt.Add(bgShellMaxAge + time.Minute)
	if n, _ := b.outstanding(late); n != 0 {
		t.Errorf("outstanding = %d, want 0: no output file, nothing to probe", n)
	}
}

func TestBgShellProbedHasTheHardCap(t *testing.T) {
	b, path := trackedProbedShell(t, "aaa")
	late := shellLaunchAt.Add(bgShellMaxAge + time.Minute)
	b.shellProbesDue(late)
	b.observeShellProbe("aaa", path, true, true, late)
	if n, _ := b.outstanding(shellLaunchAt.Add(bgAgentMaxAge + time.Minute)); n != 0 {
		t.Errorf("outstanding = %d, want 0 past bgAgentMaxAge", n)
	}
}

// A verdict for a task already retired — or relaunched elsewhere — is dropped.
func TestBgShellStaleProbeVerdictIsIgnored(t *testing.T) {
	b, path := trackedProbedShell(t, "aaa")
	late := shellLaunchAt.Add(bgShellMaxAge + time.Minute)
	b.shellProbesDue(late)
	b.observe([]Event{bgDoneEvent("aaa")}, late)
	b.observeShellProbe("aaa", path, true, true, late)
	if n, _ := b.outstanding(late); n != 0 {
		t.Errorf("outstanding = %d, want 0: the completion retired it", n)
	}
	if b.unsure() != 0 {
		t.Errorf("unsure = %d, want 0: a completion is a fact", b.unsure())
	}
}

// A head restarted hours into a probed shell's run replays its launch. It
// must count (Background, never an Idle flash) while the first probe is out,
// and stay counting if the probe finds it running.
func TestBgShellSeededPastCapIsProbedAndKept(t *testing.T) {
	path := shellOutputFile(t, "aaa")
	now := shellLaunchAt.Add(3 * time.Hour)
	b := newBgTracker()
	b.observe(bgProbedShellLaunch(t, "aaa", shellLaunchAt.Format(time.RFC3339), path), now)
	if n, _ := b.outstanding(now); n != 1 {
		t.Fatalf("outstanding = %d, want 1 while the first probe is out", n)
	}
	b.shellProbesDue(now)
	b.observeShellProbe("aaa", path, true, true, now)
	if n, _ := b.outstanding(now); n != 1 {
		t.Errorf("outstanding = %d, want 1: the probe found it running", n)
	}
}

// The same replay of a shell that is long gone (a dev server killed hours ago
// whose output file remains) is history, not news: the probe drops it without
// doubt, which no replayed event could ever clear.
func TestBgShellSeededPastCapFoundGoneIsHistoryNotDoubt(t *testing.T) {
	path := shellOutputFile(t, "aaa")
	now := shellLaunchAt.Add(8 * time.Hour)
	b := newBgTracker()
	b.observe(bgProbedShellLaunch(t, "aaa", shellLaunchAt.Format(time.RFC3339), path), now)
	b.shellProbesDue(now)
	b.observeShellProbe("aaa", path, false, true, now)
	if n, _ := b.outstanding(now); n != 0 {
		t.Errorf("outstanding = %d, want 0", n)
	}
	if b.unsure() != 0 {
		t.Errorf("unsure = %d, want 0: the head never saw this shell alive", b.unsure())
	}
}

// fileHeldOpen against the real lsof: a file a live process holds open, then
// the same file once that process is gone.
func TestFileHeldOpenWithLsof(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof not installed")
	}
	path := shellOutputFile(t, "held")
	holder := exec.Command("sh", "-c", "exec sleep 30 >>\"$0\"", path)
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer holder.Process.Kill()

	ctx, cancel := context.WithTimeout(context.Background(), shellProbeTimeout)
	defer cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		alive, ok := fileHeldOpen(ctx, path)
		if !ok {
			t.Fatal("probe failed against a held file")
		}
		if alive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fileHeldOpen never saw the holder")
		}
		time.Sleep(100 * time.Millisecond)
	}

	holder.Process.Kill()
	holder.Wait()
	if alive, ok := fileHeldOpen(ctx, path); alive || !ok {
		t.Errorf("fileHeldOpen = %v, %v after the holder exited; want false, true", alive, ok)
	}
	if alive, ok := fileHeldOpen(ctx, path+".missing"); alive || !ok {
		t.Errorf("fileHeldOpen = %v, %v for a missing file; want false, true", alive, ok)
	}
}
