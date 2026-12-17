package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cwdClaude answers get_usage and records the directory it ran in and its
// PWD.
func cwdClaude(t *testing.T, out string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-claude")
	script := "#!/bin/sh\nprintf '%s\\n%s\\n' \"$(pwd -P)\" \"$PWD\" > '" + out + "'\n" +
		"cat <<'EOF'\n" + `{"type":"control_response","response":{"subtype":"success","request_id":"usage-1","response":{"rate_limits_available":true,"limits":[]}}}` + "\nEOF\ncat >/dev/null\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// withProbeDir points the probe at dir for one test.
func withProbeDir(t *testing.T, dir string) {
	t.Helper()
	prev := usageProbeDirFn
	usageProbeDirFn = func() string { return dir }
	t.Cleanup(func() { usageProbeDirFn = prev })
}

// The probe is a real `claude -p`: started in a project, it would load that
// project's settings, hooks and all, before anyone trusted it. It runs in an
// empty private directory of ondeck's instead, with PWD to match.
func TestUsageProbeRunsInItsOwnEmptyDirectory(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	probe := filepath.Join(base, "state", "probe")
	withProbeDir(t, probe)
	project := filepath.Join(base, "project")
	mkdirs(t, project)
	t.Chdir(project)
	t.Setenv("PWD", project)
	out := filepath.Join(base, "cwd")

	if _, err := fetchPlanUsage(context.Background(), cwdClaude(t, out), "", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(out)
	if want := probe + "\n" + probe + "\n"; string(got) != want {
		t.Errorf("probe ran in %q, want %q", got, want)
	}
	if st, err := os.Lstat(probe); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Errorf("probe dir %v (%v), want a 0700 directory", st, err)
	}
}

func TestUsageProbeRefusesADirectoryItCannotTrust(t *testing.T) {
	for name, spoil := range map[string]func(probe, base string){
		"symlink": func(probe, base string) {
			other := filepath.Join(base, "elsewhere")
			mkdirs(t, other)
			os.Symlink(other, probe)
		},
		"not empty": func(probe, base string) {
			mkdirs(t, probe)
			os.Chmod(probe, 0o700)
			os.WriteFile(filepath.Join(probe, ".mcp.json"), []byte("{}"), 0o600)
		},
		"open to others": func(probe, base string) {
			mkdirs(t, probe)
			os.Chmod(probe, 0o777)
		},
		"a file": func(probe, base string) {
			os.WriteFile(probe, nil, 0o600)
		},
	} {
		base, _ := filepath.EvalSymlinks(t.TempDir())
		probe := filepath.Join(base, "probe")
		withProbeDir(t, probe)
		spoil(probe, base)
		out := filepath.Join(base, "cwd")
		_, err := fetchPlanUsage(context.Background(), cwdClaude(t, out), "", time.Now())
		if err == nil || !strings.Contains(err.Error(), "probe") {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
		if _, statErr := os.Stat(out); statErr == nil {
			t.Errorf("%s: claude ran anyway", name)
		}
	}
}
