package main

import (
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

func headKeysSleeper() swSession {
	return swSession{Name: "z", State: "Idle", Since: rt0, Sleeping: true, Context: -1}
}

func TestRemotePriorityWritesOption(t *testing.T) {
	_, ft, h := newTestRemote(t, testFleet(idleSession(), headKeysSleeper()), nil)
	rec := remoteDo(t, h, "POST", "/api/remote/priority", testRemoteToken, remotePriorityReq{Name: "a", On: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("on: got %d %s", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/priority", testRemoteToken, remotePriorityReq{Name: "a", On: false})
	if rec.Code != http.StatusOK {
		t.Fatalf("off: got %d %s", rec.Code, rec.Body)
	}
	want := []string{
		"run set-option -t %0 @claudemux_priority 1",
		"run set-option -t %0 -u @claudemux_priority",
	}
	if got := ft.log(); !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/priority", testRemoteToken, remotePriorityReq{Name: "z", On: true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"sleeping"`) {
		t.Fatalf("sleeper: got %d %s", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/priority", testRemoteToken, remotePriorityReq{Name: "nope", On: true})
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"gone"`) {
		t.Fatalf("unknown: got %d %s", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 2 {
		t.Fatalf("refusals wrote to tmux: %q", got)
	}
}

func TestRemoteForgetOnlySleepers(t *testing.T) {
	dir := t.TempDir()
	old := sleepDirFn
	sleepDirFn = func() string { return dir }
	defer func() { sleepDirFn = old }()
	rec0 := sleepRecord{sessionRecord: sessionRecord{SessionName: "z"}}
	if err := writeSleepRecord(dir, rec0); err != nil {
		t.Fatal(err)
	}
	_, _, h := newTestRemote(t, testFleet(idleSession(), headKeysSleeper()), nil)

	rec := remoteDo(t, h, "POST", "/api/remote/forget", testRemoteToken, remoteForgetReq{Name: "a"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"awake"`) {
		t.Fatalf("awake: got %d %s", rec.Code, rec.Body)
	}
	if _, ok := readSleepRecord(dir, "z"); !ok {
		t.Fatal("refusing an awake name removed the sleeper's record")
	}
	rec = remoteDo(t, h, "POST", "/api/remote/forget", testRemoteToken, remoteForgetReq{Name: "z"})
	if rec.Code != http.StatusOK {
		t.Fatalf("sleeper: got %d %s", rec.Code, rec.Body)
	}
	if _, ok := readSleepRecord(dir, "z"); ok {
		t.Fatal("the sleeper's record is still there")
	}
	if _, err := os.Stat(sessionRecordFile(dir, "z")); !os.IsNotExist(err) {
		t.Fatalf("record file remains: %v", err)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/forget", testRemoteToken, remoteForgetReq{Name: "nope"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown: got %d %s", rec.Code, rec.Body)
	}
}

func TestRemoteRestartSendsHeadKeys(t *testing.T) {
	headless := idleSession()
	headless.Name, headless.HeadPane = "b", ""
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s, headless, headKeysSleeper()), nil)
	ep := webRemoteEpisode(s)

	rec := remoteDo(t, h, "POST", "/api/remote/restart", testRemoteToken, remoteRestartReq{Name: "a", Episode: ep})
	if rec.Code != http.StatusOK {
		t.Fatalf("resume: got %d %s", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/restart", testRemoteToken, remoteRestartReq{Name: "a", Episode: ep, Fresh: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("fresh: got %d %s", rec.Code, rec.Body)
	}
	want := []string{
		"run send-keys -t %0 c", "run send-keys -t %0 c",
		"run send-keys -t %0 c", "run send-keys -t %0 n",
	}
	if got := ft.log(); !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}

	rec = remoteDo(t, h, "POST", "/api/remote/restart", testRemoteToken, remoteRestartReq{Name: "b", Episode: webRemoteEpisode(headless)})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"headless"`) {
		t.Fatalf("headless: got %d %s", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/restart", testRemoteToken, remoteRestartReq{Name: "a", Episode: "Busy@2020-01-01T00:00:00Z"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"stale"`) {
		t.Fatalf("stale: got %d %s", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/restart", testRemoteToken, remoteRestartReq{Name: "a"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"episode"`) {
		t.Fatalf("no episode: got %d %s", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/restart", testRemoteToken, remoteRestartReq{Name: "z", Episode: ep})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"asleep"`) {
		t.Fatalf("sleeper: got %d %s", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 4 {
		t.Fatalf("refusals wrote to tmux: %q", got)
	}
}

func TestSwitchboardHelpNamesVAndP(t *testing.T) {
	if !slices.Contains(switchboardShortcuts, "v Toggle preview") {
		t.Fatal("no v Toggle preview entry")
	}
	if !slices.ContainsFunc(switchboardShortcuts, func(e string) bool { return strings.HasPrefix(e, "p First") }) {
		t.Fatal("no p First entry")
	}
	if slices.Contains(switchboardShortcuts, "p Toggle preview") {
		t.Fatal("stale p Toggle preview entry")
	}
}
