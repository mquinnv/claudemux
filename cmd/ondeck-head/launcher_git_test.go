package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every git the launcher runs goes through project_git, which carries the
// same options as the head's gitSafetyArgs.
func TestLauncherRunsGitOnlyThroughProjectGit(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	body, ok := shellFuncBody(string(src), "project_git")
	if !ok {
		t.Fatal("project_git not found")
	}
	for i := 0; i+1 < len(gitSafetyArgs); i += 2 {
		if want := gitSafetyArgs[i] + " " + gitSafetyArgs[i+1]; !strings.Contains(body, want) {
			t.Errorf("project_git lacks %q; keep it in step with gitSafetyArgs", want)
		}
	}
	// A git command word: start of a command, after $( | && ; or a backtick.
	direct := regexp.MustCompile("(^|[$(|;&`]|\\s)git\\s+-")
	for i, line := range strings.Split(string(src), "\n") {
		code := strings.TrimSpace(line)
		if strings.HasPrefix(code, "#") || strings.Contains(code, "command git -c core.fsmonitor") {
			continue
		}
		if direct.MatchString(code) {
			t.Errorf("%s:%d runs git directly; use project_git: %s", launcherPath, i+1, code)
		}
	}
}

// project_git in a repository whose config names an fsmonitor, and in a bare
// repository: nothing runs, and the bare one is not found by walking up.
func TestLauncherProjectGitRunsNothingFromRepoConfig(t *testing.T) {
	dir, marks := hostileRepo(t)
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	body, ok := shellFuncBody(string(src), "project_git")
	if !ok {
		t.Fatal("project_git not found")
	}
	script := "project_git() {\n" + body + "\n}\nproject_git \"$@\""
	run := func(args ...string) ([]byte, error) {
		return exec.Command("bash", append([]string{"-c", script, "bash"}, args...)...).CombinedOutput()
	}
	if out, err := run("-C", dir, "status", "--porcelain", "--ignore-submodules=all"); err != nil {
		// The filters still fire in status; that is the head's gitStatusCmd's
		// job, and the launcher never runs status. Only the fsmonitor counts.
		t.Logf("status: %v\n%s", err, out)
	}
	for _, m := range ranFromRepo(t, marks) {
		if m == "fsmonitor" || strings.HasPrefix(m, "hook-") {
			t.Errorf("project_git ran the repository's %s", m)
		}
	}

	bare := filepath.Join(t.TempDir(), "b.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := run("-C", bare, "rev-parse", "--git-dir"); err == nil {
		t.Errorf("project_git found a bare repository implicitly: %s", out)
	}
}

// project_git carries gitSafetyEnv, and in a repository that would lazy-fetch
// from a promisor whose uploadpack is a command, none of the launcher's git
// calls runs it.
func TestLauncherProjectGitNeverLazyFetches(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	body, ok := shellFuncBody(string(src), "project_git")
	if !ok {
		t.Fatal("project_git not found")
	}
	for _, env := range gitSafetyEnv {
		if !strings.Contains(body, env) {
			t.Errorf("project_git lacks %s; keep it in step with gitSafetyEnv", env)
		}
	}
	dir, marks := promisorRepo(t)
	script := "project_git() {\n" + body + "\n}\nproject_git \"$@\""
	for _, args := range [][]string{
		{"-C", dir, "status", "--porcelain"},
		{"-C", dir, "rev-parse", "HEAD:d/f"},
		{"-C", dir, "cat-file", "-t", "HEAD:d"},
	} {
		_ = exec.Command("bash", append([]string{"-c", script, "bash"}, args...)...).Run()
	}
	if got := ranFromRepo(t, marks); len(got) > 0 {
		t.Errorf("project_git ran the repository's commands: %v", got)
	}
}
