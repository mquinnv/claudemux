package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The rename to ondeck keeps every old name working. These tests pin the
// fallbacks: the config directory, the project file, the environment
// variables, the head's process name, hook ensure, and the launcher.

// modernBash is the bash on PATH, found before a test narrows PATH: macOS's
// /bin/bash 3.2 cannot source a process substitution.
func modernBash(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	return p
}

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// touchAt makes an empty file, and its folder.
func touchAt(t *testing.T, p string) {
	t.Helper()
	mkdirs(t, filepath.Dir(p))
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The folder holding a config.yml wins over a folder that merely exists.
// An empty or env-only ondeck/ must not hide claudemux/config.yml.
func TestConfigDirPrefersNewThenOld(t *testing.T) {
	for _, xdg := range []bool{false, true} {
		for _, tc := range []struct {
			name     string
			dirs     []string // folders to make
			files    []string // files to make, relative to the root
			wantBase string
		}{
			{"neither", nil, nil, "ondeck"},
			{"old only", []string{"claudemux"}, nil, "claudemux"},
			{"new only", []string{"ondeck"}, nil, "ondeck"},
			{"both folders", []string{"ondeck", "claudemux"}, nil, "ondeck"},
			{"empty new, old config", []string{"ondeck"}, []string{"claudemux/config.yml"}, "claudemux"},
			{"new env only, old config", nil, []string{"ondeck/env", "claudemux/config.yml"}, "claudemux"},
			{"both configs", nil, []string{"ondeck/config.yml", "claudemux/config.yml"}, "ondeck"},
			{"new config only", []string{"claudemux"}, []string{"ondeck/config.yml"}, "ondeck"},
			{"old env only", []string{"ondeck"}, []string{"claudemux/env"}, "ondeck"},
		} {
			home := t.TempDir()
			t.Setenv("HOME", home)
			root := filepath.Join(home, ".config")
			if xdg {
				root = filepath.Join(t.TempDir(), "xdg")
				t.Setenv("XDG_CONFIG_HOME", root)
				// Files under ~/.config must not count when XDG is set.
				touchAt(t, filepath.Join(home, ".config", "claudemux", "config.yml"))
			} else {
				t.Setenv("XDG_CONFIG_HOME", "")
			}
			for _, d := range tc.dirs {
				mkdirs(t, filepath.Join(root, d))
			}
			for _, f := range tc.files {
				touchAt(t, filepath.Join(root, f))
			}
			got, err := configDir()
			if err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(root, tc.wantBase); got != want {
				t.Errorf("xdg=%v %s: configDir() = %s, want %s", xdg, tc.name, got, want)
			}
		}
	}
}

// A dangling config.yml link counts as no config.yml.
func TestConfigDirIgnoresDanglingConfigLink(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	mkdirs(t, filepath.Join(root, "ondeck"))
	if err := os.Symlink(filepath.Join(root, "gone.yml"), filepath.Join(root, "ondeck", "config.yml")); err != nil {
		t.Fatal(err)
	}
	touchAt(t, filepath.Join(root, "claudemux", "config.yml"))
	got, err := configDir()
	if want := filepath.Join(root, "claudemux"); err != nil || got != want {
		t.Fatalf("configDir() = %q, %v; want %s", got, err, want)
	}
}

// With no api_key_file and no ONDECK_ENV, the env file is found on its own:
// ondeck/env, else claudemux/env, else env in the config folder.
func TestDefaultEnvFileFoundOnItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		dirs  []string
		files []string
		want  string // relative to the root
	}{
		{"nothing", nil, nil, "ondeck/env"},
		{"old folder only", []string{"claudemux"}, nil, "claudemux/env"},
		{"new env, old config", nil, []string{"ondeck/env", "claudemux/config.yml"}, "ondeck/env"},
		{"old env, new config", nil, []string{"claudemux/env", "ondeck/config.yml"}, "claudemux/env"},
		{"both envs", nil, []string{"ondeck/env", "claudemux/env"}, "ondeck/env"},
		{"no env, old config", []string{"ondeck"}, []string{"claudemux/config.yml"}, "claudemux/env"},
		{"no env, new config", []string{"claudemux"}, []string{"ondeck/config.yml"}, "ondeck/env"},
	} {
		root := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", root)
		t.Setenv("HOME", t.TempDir())
		t.Setenv("ONDECK_ENV", "")
		t.Setenv("CLAUDEMUX_ENV", "")
		for _, d := range tc.dirs {
			mkdirs(t, filepath.Join(root, d))
		}
		for _, f := range tc.files {
			touchAt(t, filepath.Join(root, f))
		}
		cfg, err := loadConfig()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		want := filepath.Join(root, tc.want)
		if cfg.Summary.APIKeyFile != want {
			t.Errorf("%s: api_key_file = %s, want %s", tc.name, cfg.Summary.APIKeyFile, want)
		}
		if got := claudeHeadEnvPaths(""); len(got) != 1 || got[0] != want {
			t.Errorf("%s: claudeHeadEnvPaths(\"\") = %v, want [%s]", tc.name, got, want)
		}
	}
}

// The env file can be a 1Password pipe. Choosing it must not open it, and a
// dangling link there counts as absent.
func TestDefaultEnvFileByNameOnly(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("ONDECK_ENV", "")
	t.Setenv("CLAUDEMUX_ENV", "")
	mkdirs(t, filepath.Join(root, "ondeck"), filepath.Join(root, "claudemux"))
	if err := os.Symlink(filepath.Join(root, "gone"), filepath.Join(root, "ondeck", "env")); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(root, "claudemux", "env")
	if err := exec.Command("mkfifo", fifo).Run(); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	// A pipe with no writer blocks on open, so a test that opened it would hang.
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Summary.APIKeyFile != fifo {
		t.Errorf("api_key_file = %s, want %s", cfg.Summary.APIKeyFile, fifo)
	}
}

// config set must write the file that is read, not an empty ondeck/ folder.
func TestConfigSetWritesTheFileThatIsRead(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	mkdirs(t, filepath.Join(root, "ondeck"))
	old := filepath.Join(root, "claudemux", "config.yml")
	mkdirs(t, filepath.Dir(old))
	if err := os.WriteFile(old, []byte("summary:\n  tab_title: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := configSet("summary.enabled", "false"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "ondeck", "config.yml")); err == nil {
		t.Error("config set wrote ondeck/config.yml; the settings live in claudemux/config.yml")
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Summary.Enabled || cfg.Summary.TabTitle {
		t.Errorf("after set: enabled=%v tab_title=%v, want both false", cfg.Summary.Enabled, cfg.Summary.TabTitle)
	}
}

// The env file may be a FIFO: choosing the directory must not open it.
func TestConfigDirDoesNotOpenTheEnvFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	old := filepath.Join(home, ".config", "claudemux")
	mkdirs(t, old)
	if err := exec.Command("mkfifo", filepath.Join(old, "env")).Run(); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	got, err := configDir()
	if err != nil || got != old {
		t.Fatalf("configDir() = %q, %v; want %s", got, err, old)
	}
}

func TestEnvCompat(t *testing.T) {
	t.Setenv("ONDECK_T5_X", "")
	t.Setenv("CLAUDEMUX_T5_X", "")
	if got := envCompat("T5_X"); got != "" {
		t.Errorf("neither set: %q", got)
	}
	t.Setenv("CLAUDEMUX_T5_X", "old")
	if got := envCompat("T5_X"); got != "old" {
		t.Errorf("old only: %q, want old", got)
	}
	t.Setenv("ONDECK_T5_X", "new")
	if got := envCompat("T5_X"); got != "new" {
		t.Errorf("both: %q, want new", got)
	}
	t.Setenv("CLAUDEMUX_T5_X", "")
	if got := envCompat("T5_X"); got != "new" {
		t.Errorf("new only: %q, want new", got)
	}
}

func TestRemoteTokenUnderEitherName(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		file string
		want string
	}{
		{"new in env", map[string]string{"ONDECK_REMOTE_TOKEN": "env-new"}, "", "env-new"},
		{"old in env", map[string]string{"CLAUDEMUX_REMOTE_TOKEN": "env-old"}, "", "env-old"},
		{"both in env", map[string]string{"ONDECK_REMOTE_TOKEN": "env-new", "CLAUDEMUX_REMOTE_TOKEN": "env-old"}, "", "env-new"},
		{"new in file", nil, "ONDECK_REMOTE_TOKEN=file-new\n", "file-new"},
		{"old in file", nil, "CLAUDEMUX_REMOTE_TOKEN=file-old\n", "file-old"},
		{"both in file", nil, "CLAUDEMUX_REMOTE_TOKEN=file-old\nONDECK_REMOTE_TOKEN=file-new\n", "file-new"},
		{"old env beats new file", map[string]string{"CLAUDEMUX_REMOTE_TOKEN": "env-old"}, "ONDECK_REMOTE_TOKEN=file-new\n", "env-old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ONDECK_REMOTE_TOKEN", "")
			t.Setenv("CLAUDEMUX_REMOTE_TOKEN", "")
			t.Setenv("ONDECK_ENV", "")
			t.Setenv("CLAUDEMUX_ENV", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			file := filepath.Join(t.TempDir(), "env")
			if err := os.WriteFile(file, []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := defaultConfig()
			cfg.Summary.APIKeyFile = file
			if got := remoteToken(cfg); got != tc.want {
				t.Errorf("remoteToken = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsHeadCommand(t *testing.T) {
	for name, want := range map[string]bool{
		"ondeck-head": true, "claudemux-head": true,
		"ondeck": false, "claudemux": false, "claude": false, "": false, "ondeck-head2": false,
	} {
		if got := isHeadCommand(name); got != want {
			t.Errorf("isHeadCommand(%q) = %v, want %v", name, got, want)
		}
	}
}

// hook ensure, run by the new binary over what the old one set up: the
// registered commands stay byte for byte, the new skill arrives, and the old
// skill goes only when it is a copy we shipped.
func TestHookEnsureAfterRename(t *testing.T) {
	fixture, err := os.ReadFile("testdata/settings-claudemux-0a3f1fd.json")
	if err != nil {
		t.Fatal(err)
	}
	oldSkill, err := os.ReadFile("testdata/claudemux-handoff-SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, edited := range []bool{false, true} {
		home := filepath.Join(t.TempDir(), "home")
		t.Setenv("HOME", home)
		settings := bytes.ReplaceAll(fixture, []byte("@HOME@"), []byte(home))
		p := filepath.Join(home, ".claude", "settings.json")
		oldDir := filepath.Join(home, ".claude", "skills", "claudemux-handoff")
		mkdirs(t, oldDir)
		if err := os.WriteFile(p, settings, 0o644); err != nil {
			t.Fatal(err)
		}
		skill := oldSkill
		if edited {
			skill = append(append([]byte{}, oldSkill...), "\nmy own note\n"...)
		}
		if err := os.WriteFile(filepath.Join(oldDir, "SKILL.md"), skill, 0o644); err != nil {
			t.Fatal(err)
		}

		var out, errb bytes.Buffer
		if rc := runHookEnsure(nil, &out, &errb); rc != 0 {
			t.Fatalf("edited=%v: rc=%d stderr=%s", edited, rc, errb.String())
		}
		after, _ := os.ReadFile(p)
		if !bytes.Equal(after, settings) {
			t.Errorf("edited=%v: settings.json changed:\n%s", edited, after)
		}
		if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "ondeck-handoff", "SKILL.md")); err != nil {
			t.Errorf("edited=%v: ondeck-handoff not installed: %v", edited, err)
		}
		_, statErr := os.Stat(oldDir)
		if edited {
			if statErr != nil {
				t.Error("an edited claudemux-handoff was removed")
			}
			if !strings.Contains(errb.String(), "claudemux-handoff") {
				t.Errorf("no message about the edited skill; stderr %q", errb.String())
			}
		} else if !os.IsNotExist(statErr) {
			t.Errorf("our own claudemux-handoff was left behind (stat err %v)", statErr)
		}
	}
}

// Every SKILL.md we shipped as claudemux-handoff is in the list, the fixture
// included, so removal recognises it.
func TestShippedOldSkillSumsIncludeFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/claudemux-handoff-SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if !shippedOldHandoffSkill(b) {
		t.Errorf("sum %s missing from the list", hex.EncodeToString(sum[:]))
	}
	if shippedOldHandoffSkill(append(b, 'x')) {
		t.Error("an edited copy counts as ours")
	}
}

// The old launcher name is a chain of links: ~/.local/bin/claudemux ->
// <repo>/bin/claudemux -> ondeck. resolve_self must land on the real file, with
// and without greadlink, so the launcher finds the scripts beside it.
func TestLauncherResolvesClaudemuxSymlinkChain(t *testing.T) {
	binDir, err := filepath.Abs(filepath.Dir(launcherPath))
	if err != nil {
		t.Fatal(err)
	}
	oldLink := filepath.Join(binDir, "claudemux")
	if fi, err := os.Lstat(oldLink); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink (err %v)", oldLink, err)
	}
	local := filepath.Join(t.TempDir(), "claudemux")
	if err := os.Symlink(oldLink, local); err != nil {
		t.Fatal(err)
	}
	script := `source <(sed -n '/^resolve_self()/,/^}/p' ` + launcherPath + `); resolve_self "$1"`
	for _, path := range []string{"/usr/bin:/bin", os.Getenv("PATH")} {
		cmd := exec.Command("bash", "-c", script, "bash", local)
		cmd.Env = append(os.Environ(), "PATH="+path)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("resolve_self: %v: %s", err, out)
		}
		got := strings.TrimSpace(string(out))
		real, _ := filepath.EvalSymlinks(filepath.Join(binDir, "ondeck"))
		if got != real && got != filepath.Join(binDir, "ondeck") {
			t.Errorf("PATH=%s: resolve_self = %s, want %s", path, got, real)
		}
		for _, sib := range []string{"ondeck-tab-color", "project-color-resolve.sh"} {
			if _, err := os.Stat(filepath.Join(filepath.Dir(got), sib)); err != nil {
				t.Errorf("sibling %s not beside %s", sib, got)
			}
		}
	}
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `/ondeck-tab-color"`) {
		t.Error("the launcher does not look for ondeck-tab-color beside itself")
	}
}

// The launcher runs ondeck-head, or claudemux-head from an older install.
func TestLauncherFindsHeadUnderEitherName(t *testing.T) {
	for _, tc := range []struct {
		have []string
		want string
	}{
		{[]string{"ondeck-head", "claudemux-head"}, "ondeck-head"},
		{[]string{"claudemux-head"}, "claudemux-head"},
		{nil, ""},
	} {
		dir := t.TempDir()
		for _, n := range tc.have {
			if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		script := `source <(sed -n '/^find_head()/,/^}/p' ` + launcherPath + `); find_head`
		cmd := exec.Command(modernBash(t), "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin")
		out, _ := cmd.CombinedOutput()
		got := filepath.Base(strings.TrimSpace(string(out)))
		if tc.want == "" {
			got = strings.TrimSpace(string(out))
		}
		if got != tc.want {
			t.Errorf("with %v: find_head = %q, want %q", tc.have, out, tc.want)
		}
	}
}

// Scripts in other repos read CLAUDEMUX_OP_ENV, so the launcher sets it and
// ONDECK_OP_ENV.
func TestLauncherSetsBothOpEnvNames(t *testing.T) {
	dir := t.TempDir()
	op := "#!/bin/sh\nprintf 'SECRET=1\\000'\n"
	if err := os.WriteFile(filepath.Join(dir, "op"), []byte(op), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "tmux.log")
	script := `source <(sed -n '/^inject_op_env()/,/^}/p;/^op_exec_clean()/,/^}/p;/^tmux_set_env_line()/,/^}/p;/^tmux_quote()/,/^}/p' ` + launcherPath + `)
op_account_for() { :; }
tmux() { [ "$1" = source-file ] && cat "$2" >> "$LOG"; }
inject_op_env sess /tmp env-123 ""`
	cmd := exec.Command(modernBash(t), "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin", "LOG="+log)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("inject_op_env: %v: %s", err, out)
	}
	got, _ := os.ReadFile(log)
	for _, want := range []string{`set-environment -t "sess:" "CLAUDEMUX_OP_ENV" "env-123"`, `set-environment -t "sess:" "ONDECK_OP_ENV" "env-123"`, `set-environment -t "sess:" "SECRET" "1"`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("tmux calls lack %q:\n%s", want, got)
		}
	}
}

// A 1.6 launcher run from a checkout set tmux's client-session-changed hook
// to <checkout>/bin/claudemux-tab-color, and a tmux server keeps that hook
// until the new launcher replaces it. No release shipped the helper, so only
// a checkout can be named; there the old name must stay a link to the new.
func TestOldTabColorNameInCheckout(t *testing.T) {
	target, err := os.Readlink(filepath.Join("..", "..", "bin", "claudemux-tab-color"))
	if err != nil || target != "ondeck-tab-color" {
		t.Fatalf("bin/claudemux-tab-color -> %q (%v), want a link to ondeck-tab-color", target, err)
	}
}
