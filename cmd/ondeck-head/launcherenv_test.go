package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// launcherPlainTools are the only real programs a hermetic launcher run can
// reach: enough to get through the launcher's preamble and its reserved
// words, and none that starts a session, a claude, a shell or a network call.
var launcherPlainTools = []string{
	"basename", "cat", "dirname", "grep", "head", "mkdir", "mktemp",
	"readlink", "rm", "sed", "tail", "tr",
}

// launcherStubs are the programs a launch would run. Each stub records that it
// ran and fails, so a test that falls through to a launch fails too, instead
// of reaching the real tmux server, a real claude or the user's 1Password.
var launcherStubs = []string{"tmux", "claude", "op", "zoxide", "git", "ondeck", "claudemux", "osascript", "open"}

// hermeticLauncher is the environment for running bin/ondeck itself in a test:
// an empty HOME, no tmux client, and a PATH of the given head stub, the
// launcherStubs and links to launcherPlainTools only. Nothing else from the
// developer's environment reaches it. ran reports which stubs were run.
type hermeticLauncher struct {
	env   []string
	marks string
}

func newHermeticLauncher(t *testing.T, head string) *hermeticLauncher {
	t.Helper()
	base := t.TempDir()
	bin := filepath.Join(base, "bin")
	home := filepath.Join(base, "home")
	marks := filepath.Join(base, "marks")
	mkdirs(t, bin, home, marks)
	for _, tool := range launcherPlainTools {
		real, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if err := os.Symlink(real, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range launcherStubs {
		body := "#!/bin/sh\necho \"$0 $*\" >> '" + filepath.Join(marks, name) + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "ondeck-head"), []byte(head), 0o755); err != nil {
		t.Fatal(err)
	}
	return &hermeticLauncher{
		marks: marks,
		env: []string{
			"PATH=" + bin,
			"HOME=" + home,
			"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
			"TMPDIR=" + base,
			"CLAUDEMUX_ENV=" + filepath.Join(base, "absent-env"),
			"TMUX=", "TMUX_PANE=",
		},
	}
}

// run runs `bash bin/ondeck args...`. bash itself is found on the test's own
// PATH; the launcher sees only the hermetic one.
func (h *hermeticLauncher) run(args ...string) ([]byte, error) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bash, append([]string{launcherPath}, args...)...)
	cmd.Env = h.env
	return cmd.CombinedOutput()
}

// ran lists the stubs that were run, with their arguments.
func (h *hermeticLauncher) ran(t *testing.T) string {
	t.Helper()
	ents, err := os.ReadDir(h.marks)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range ents {
		data, _ := os.ReadFile(filepath.Join(h.marks, e.Name()))
		b.Write(data)
	}
	return b.String()
}

// The hermetic PATH really is closed: none of the programs a launch needs can
// be found on it except as a stub.
func TestHermeticLauncherPathHoldsNoRealLauncher(t *testing.T) {
	h := newHermeticLauncher(t, "#!/bin/sh\nexit 0\n")
	dir := strings.TrimPrefix(h.env[0], "PATH=")
	for _, name := range launcherStubs {
		st, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || st.Mode()&os.ModeSymlink != 0 {
			t.Errorf("%s on the hermetic PATH is not a stub (%v)", name, err)
		}
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != len(launcherPlainTools)+len(launcherStubs)+1 {
		t.Errorf("hermetic PATH holds %d entries, want only the tools, the stubs and the head", len(ents))
	}
}
