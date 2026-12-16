package main

import (
	"strings"
	"testing"
)

func TestProjectOfPath(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/m/Projects/remix":                              "remix",
		"/Users/m/Projects/remix/":                             "remix",
		"/Users/m/Projects/remix/.claude/worktrees/agent-a9e3": "remix",
		"/Users/m/Projects/beejax/sites/homelife":              "homelife",
		"":  "",
		"/": "",
	} {
		if got := projectOfPath(in); got != want {
			t.Errorf("projectOfPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildSwSnapshotParsesProject(t *testing.T) {
	base := []string{"s", "Idle", "100", "10", "sum", "prm", "m", "", "", "", "", "", "d", "", "777", "", "", "", "work"}
	with := strings.Join(append(append([]string{}, base...), "/p/claudemux/.claude/worktrees/x"), "\t")
	old := append([]string{}, base...)
	old[0] = "t"
	paneOut := "s\t%1\tclaudemux-head\ttopic\nt\t%2\tclaudemux-head\ttopic"
	snap := buildSwSnapshot(with+"\n"+strings.Join(old, "\t"), paneOut, "", "")
	if len(snap.Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(snap.Sessions))
	}
	for _, s := range snap.Sessions {
		want := map[string]string{"s": "claudemux", "t": ""}[s.Name]
		if s.Project != want || s.Account != "work" {
			t.Errorf("%s: project %q account %q, want %q / work", s.Name, s.Project, s.Account, want)
		}
		if got := toRemoteSession(s, 0).Project; got != want {
			t.Errorf("%s: remote project %q, want %q", s.Name, got, want)
		}
	}
}
