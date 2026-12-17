package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// tmux expands formats in a -c start directory, a -s session name and a
// rename-window name: "#S" becomes the session's name and "##" one "#". A
// project directory, or a name, holding a "#" must arrive as it is.
func TestTmuxNamesAndDirsKeepTheirHashes(t *testing.T) {
	const dir = "/p/a#Sb#{session_name};"
	if got := shellSplitArgs("%1", "30%", dir); !slices.Contains(got, `/p/a##Sb##{session_name}\;`) {
		t.Errorf("shellSplitArgs = %q", got)
	}
	plan := recreateSplit{target: "%1"}
	if got := recreateSplitArgs(plan, dir); !slices.Contains(got, `/p/a##Sb##{session_name}\;`) {
		t.Errorf("recreateSplitArgs = %q", got)
	}
	if got, _ := recreateRespawnArgs("%1", "claude", "", dir); !slices.Contains(got, `/p/a##Sb##{session_name}\;`) {
		t.Errorf("recreateRespawnArgs = %q", got)
	}
	if got, _ := tabRenameArgs("%1", "fix #12 for #S"); got[len(got)-1] != "fix ##12 for ##S" {
		t.Errorf("tabRenameArgs = %q", got)
	}
	if got := tabResetTmuxArgs("%1", "", "Remix #2", "", ""); len(got) == 0 || got[0][len(got[0])-1] != "Remix ##2" {
		t.Errorf("tabResetTmuxArgs = %q", got)
	}
}

// On a real (private) tmux server: a project directory whose name holds "#"
// opens as itself, and the session is named after it as it is.
func TestLauncherOpensADirectoryWithAHash(t *testing.T) {
	r := newLaunchRig(t)
	dir := filepath.Join(r.base, "a#Sb ##1")
	mkdirs(t, dir)
	pwd := filepath.Join(r.logs, "claude-pwd")
	if err := os.WriteFile(filepath.Join(r.bin, "claude"), []byte("#!/bin/sh\npwd -P > '"+pwd+"'\nexec sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	session := r.launch(dir)
	if session != "a#Sb ##1" {
		t.Errorf("session = %q, want the directory's name", session)
	}
	got := strings.TrimSpace(r.tmux("display-message", "-p", "-t", session+":", "#{session_name}|#{session_path}"))
	if got != "a#Sb ##1|"+dir {
		t.Errorf("tmux has %q, want %q", got, "a#Sb ##1|"+dir)
	}
	if !rigWaitFor(func() bool { b, err := os.ReadFile(pwd); return err == nil && len(b) > 0 }) {
		t.Fatal("claude never started")
	}
	if b, _ := os.ReadFile(pwd); strings.TrimSpace(string(b)) != dir {
		t.Errorf("claude started in %q, want %q", strings.TrimSpace(string(b)), dir)
	}
}
