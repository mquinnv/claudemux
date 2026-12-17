package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hostileName holds what must never reach a terminal from a project file: an
// OSC title sequence ended by BEL, a CSI, DEL, and C1 controls in both their
// UTF-8 form (U+009B, U+009D) and as a lone byte.
const hostileName = "Re\x1b]0;pwned\x07mix\x1b[2J\x7f\u009b1m\u009d2\x9bx"

// cleanHostileName is hostileName with every control removed.
const cleanHostileName = "Re]0;pwnedmix[2J1m2x"

// launcherFuncs returns a bash script defining the named launcher functions.
func launcherFuncs(t *testing.T, names ...string) string {
	t.Helper()
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, n := range names {
		body, ok := shellFuncBody(string(src), n)
		if !ok {
			t.Fatalf("%s not found in the launcher", n)
		}
		b.WriteString(n + "() {\n" + body + "\n}\n")
	}
	return b.String()
}

func runBash(t *testing.T, script string, args ...string) string {
	t.Helper()
	out, err := exec.Command("bash", append([]string{"-c", script, "bash"}, args...)...).Output()
	if err != nil {
		t.Fatalf("bash: %v", err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

// S3: no project-file string reaches a title, a tmux option or the lobby with
// a control character in it.
func TestProjectStringsCarryNoControls(t *testing.T) {
	// YAML refuses most raw controls, but its double-quoted escapes and a
	// raw NEL (U+0085, a C1 control YAML counts as printable) get through.
	yamlDir := t.TempDir()
	quoted := `"Re\e]0;pwned\amix\e[2J\x7f\u009b1m\x9d2` + "\u0085" + `x"`
	writeProject(t, yamlDir, "name: "+quoted+"\ndescription: "+quoted+"\n")
	cfg := projectConfigPath(yamlDir)
	// YAML folds the NEL into a space on its own.
	const cleanYAML = "Re]0;pwnedmix[2J1m2 x"
	if got := projectDeclaredName(cfg); got != cleanYAML {
		t.Errorf("projectDeclaredName = %q, want %q", got, cleanYAML)
	}
	if got := projectDeclaredDescription(cfg); got != cleanYAML {
		t.Errorf("projectDeclaredDescription = %q, want %q", got, cleanYAML)
	}
	dir := t.TempDir()
	writeProject(t, dir, "name: "+hostileName+"\ncolor: "+hostileName+"\n")
	if got := projectField(dir, "color"); got != cleanHostileName {
		t.Errorf("projectField = %q, want %q", got, cleanHostileName)
	}

	fns := launcherFuncs(t, "strip_controls", "project_config_file", "project_field", "session_title_name")
	if got := runBash(t, fns+`project_field "$1" name`, dir); got != cleanHostileName {
		t.Errorf("project_field = %q, want %q", got, cleanHostileName)
	}
	// The declared name, and the session name it falls back to.
	if got := runBash(t, fns+`session_title_name "$1" s ""`, hostileName); got != cleanHostileName {
		t.Errorf("session_title_name(declared) = %q, want %q", got, cleanHostileName)
	}
	if got := runBash(t, fns+`session_title_name "" "$1" ""`, hostileName); got != cleanHostileName {
		t.Errorf("session_title_name(session) = %q, want %q", got, cleanHostileName)
	}
	// Ordinary text, UTF-8 and "#" doubling are untouched.
	if got := runBash(t, fns+`session_title_name "$1" s 2`, "Café #1 🍜"); got != "Café ##1 🍜 2" {
		t.Errorf("session_title_name(plain) = %q", got)
	}
}

// S7: a NUL in an approval value would split `project check`'s NUL-separated
// output and move text into the next field. Such a value is refused.
func TestProjectCheckRefusesNUL(t *testing.T) {
	approvalHome(t)
	dir := t.TempDir()
	writeProject(t, dir, "shell_command: make dev\x00my-env\n")
	rc, fields, _ := checkProject(t, dir, true, "y\n")
	if rc != 3 {
		t.Errorf("rc = %d, want 3 (refused)", rc)
	}
	for i, f := range fields {
		if f != "" {
			t.Errorf("field %d = %q, want nothing printed", i, f)
		}
	}
}

// S8: a project file that is not a regular file (a FIFO would hang the
// reader) or is over the size cap reads as nothing declared, and a symlink to
// a regular file still works.
func TestProjectFileMustBeRegularAndSmall(t *testing.T) {
	approvalHome(t)
	fifoDir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(fifoDir, ".project.yml"), 0o644); err != nil {
		t.Fatal(err)
	}
	bigDir := t.TempDir()
	big := "name: big\nshell_command: make dev\n" + strings.Repeat("#\n", projectFileMaxBytes/2)
	writeProject(t, bigDir, big)
	linkDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "real.yml")
	if err := os.WriteFile(target, []byte("name: linked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linkDir, ".project.yml")); err != nil {
		t.Fatal(err)
	}

	within := func(what string, f func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { f(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s hung on a FIFO", what)
		}
	}
	for _, dir := range []string{fifoDir, bigDir} {
		cfg := projectConfigPath(dir)
		within("projectDeclaredName", func() {
			if got := projectDeclaredName(cfg); got != "" {
				t.Errorf("projectDeclaredName(%s) = %q, want none", dir, got)
			}
		})
		within("projectField", func() {
			if got := projectField(dir, "name"); got != "" {
				t.Errorf("projectField(%s) = %q, want none", dir, got)
			}
		})
		within("project check", func() {
			if rc, _, _ := checkProject(t, dir, false, ""); rc != 3 {
				t.Errorf("project check %s rc = %d, want 3", dir, rc)
			}
		})
	}
	if got := projectDeclaredName(projectConfigPath(linkDir)); got != "linked" {
		t.Errorf("symlinked config: name = %q, want linked", got)
	}

	fns := launcherFuncs(t, "strip_controls", "project_config_file", "project_field")
	for _, dir := range []string{fifoDir, bigDir} {
		within("project_field", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, _ := exec.CommandContext(ctx, "bash", "-c", fns+`project_field "$1" name`, "bash", dir).Output()
			if len(out) > 0 {
				t.Errorf("project_field(%s) = %q, want none", dir, out)
			}
		})
	}
	if got := runBash(t, fns+`project_field "$1" name`, linkDir); got != "linked" {
		t.Errorf("project_field(symlink) = %q, want linked", got)
	}
}

// S8, the color resolver: a FIFO .project.yml (which -f already refused) and
// one over the size cap are skipped, and the walk goes on to the color above.
func TestColorResolverSkipsAFIFOAndAHugeFile(t *testing.T) {
	parent := t.TempDir()
	writeProject(t, parent, "color: red\n")
	child := filepath.Join(parent, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(child, ".project.yml"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "bash", "-c", `. "$1"; resolve_project_hex "$2"`,
		"_", resolverPathForTest(t), child).Output()
	if ctx.Err() != nil {
		t.Fatal("resolve_project_hex hung on a FIFO")
	}
	if err != nil || string(out) != "ff4d4d\n" {
		t.Errorf("resolve_project_hex = %q, %v; want ff4d4d", out, err)
	}

	huge := filepath.Join(parent, "huge")
	writeProject(t, huge, "color: blue\n"+strings.Repeat("#\n", projectFileMaxBytes/2))
	out, err = exec.Command("bash", "-c", `. "$1"; resolve_project_hex "$2"`,
		"_", resolverPathForTest(t), huge).Output()
	if err != nil || string(out) != "ff4d4d\n" {
		t.Errorf("huge file: resolve_project_hex = %q, %v; want ff4d4d from the parent", out, err)
	}
}

// A byte that is not UTF-8 in a project value (a Latin-1 "é") or in the
// directory's name must not end the launch: iconv -c exits 1 after dropping
// it, and the launcher runs under set -e and pipefail. Nothing on the way
// may complain about the byte either.
func TestLauncherSurvivesBytesThatAreNotUTF8(t *testing.T) {
	r := newLaunchRig(t)
	dir := r.project("name: caf\xe9\ncolor: re\xe9d\n")
	launchQuiet := func(dir string) {
		t.Helper()
		cmd := exec.Command("bash", launcherPath, "-n", "-d", dir)
		cmd.Env = r.env
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("ondeck -d %q: %v\n%s", dir, err, stderr.String())
		}
		if strings.Contains(stderr.String(), "llegal byte") {
			t.Errorf("stderr: %s", stderr.String())
		}
		session := strings.TrimSpace(string(out))
		title := r.tmux("show-options", "-v", "-t", session+":", "set-titles-string")
		if strings.ContainsRune(title, '\xe9') || strings.Contains(title, "\xe9") {
			t.Errorf("title kept the byte: %q", title)
		}
	}
	launchQuiet(dir)

	odd := filepath.Join(r.base, "caf\xe9")
	if err := os.Mkdir(odd, 0o755); err != nil {
		t.Logf("this filesystem refuses a name that is not UTF-8 (%v); directory case skipped", err)
		return
	}
	launchQuiet(odd)
}

// The color resolver reads the same file in the user's (UTF-8) locale: a
// stray byte must not put "illegal byte sequence" on the terminal.
func TestColorResolverQuietOnBytesThatAreNotUTF8(t *testing.T) {
	dir := t.TempDir()
	writeProject(t, dir, "color: re\xe9d\n")
	cmd := exec.Command("bash", "-c", `. "$1"; resolve_project_hex "$2"`, "_", resolverPathForTest(t), dir)
	cmd.Env = append(os.Environ(), "LANG=en_US.UTF-8", "LC_ALL=")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, _ := cmd.Output()
	if stderr.Len() > 0 || len(out) > 0 {
		t.Errorf("resolve_project_hex = %q, stderr %q; want nothing", out, stderr.String())
	}
}

// The origin URL is the repository's text too: op_account_for must not end
// the launch (set -e, pipefail) on a byte that is not UTF-8 in it.
func TestOpAccountForSurvivesBytesThatAreNotUTF8(t *testing.T) {
	fns := launcherFuncs(t, "op_account_for")
	script := "set -euo pipefail\n" +
		"project_git() { printf 'git@github.com:caf\\351/x.git\\n'; }\n" +
		"ch_config_get() { CH_CONFIG_VALUE=''; CH_CONFIG_ERR=''; }\n" + fns +
		"a=\"$(op_account_for /p '')\"; printf 'ok:%s' \"$a\""
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "LANG=en_US.UTF-8", "LC_ALL=")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || !strings.HasPrefix(string(out), "ok:") || stderr.Len() > 0 {
		t.Errorf("op_account_for: %v, out %q, stderr %q", err, out, stderr.String())
	}
}
