package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is a bytes.Buffer safe to read while a process writes it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// launchRig runs the real bin/ondeck against a private tmux server, a temp
// HOME, a fake claude and a fake op. ondeck-head is a wrapper: the launcher's
// lookups (project, config, account, hook) go to a head built from this
// package, and the panes it would draw just sleep.
type launchRig struct {
	t                   *testing.T
	base, home, bin     string
	tmuxBin, sock, logs string
	env                 []string
}

// The values the fake op hands back. They carry everything that has broken
// quoting before: both quotes, $, a format, ;, a newline, a trailing
// backslash, an escape, a byte that is not UTF-8.
var rigSecrets = map[string]string{
	"QUOTES":   `it's "quoted" $HOME #{session_name}; x`,
	"NEWLINE":  "line1\nline2",
	"TRAILING": `ends in a backslash\`,
	"ESCAPES":  "\x1b[31mred\x1b[0m \xff tab\there ~/x",
	"TILDE":    "~root",
}

const rigOpSession = "op-session-token-from-env"

func newLaunchRig(t *testing.T) *launchRig {
	t.Helper()
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	r := &launchRig{t: t, tmuxBin: tmuxBin}
	r.base, err = filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.home = filepath.Join(r.base, "home")
	r.bin = filepath.Join(r.base, "bin")
	r.logs = filepath.Join(r.base, "logs")
	// A socket path has to fit in sun_path (104 bytes on macOS), which a
	// test's own temp dir does not.
	sockDir, err := os.MkdirTemp("/tmp", "ondeck-t")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	r.sock = filepath.Join(sockDir, "s")
	tmp := filepath.Join(r.base, "tmp")
	mkdirs(t, r.home, r.bin, r.logs, tmp, filepath.Join(r.base, "real"))

	realHead := filepath.Join(r.base, "real", "ondeck-head")
	if out, err := exec.Command("go", "build", "-o", realHead, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(r.bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("ondeck-head", "#!/bin/sh\ncase \"$1\" in\n  project|config|account|session) exec '"+realHead+"' \"$@\" ;;\n  hook) exit 0 ;;\n  onboard) exit 1 ;;\nesac\nexec sleep 600\n")
	write("claude", "#!/bin/sh\nexec sleep 600\n")
	// Every tmux call is logged, and pinned to the private server. For a
	// source-file, the file's mode is logged too.
	write("tmux", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+r.logs+"/tmux-argv'\n"+
		"if [ \"$1\" = source-file ]; then stat -f %Lp \"$2\" >> '"+r.logs+"/source-mode' 2>/dev/null || stat -c %a \"$2\" >> '"+r.logs+"/source-mode'; fi\n"+
		"exec '"+tmuxBin+"' -S '"+r.sock+"' \"$@\"\n")
	write("env", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+r.logs+"/env-argv'\nexec /usr/bin/env \"$@\"\n")
	var op strings.Builder
	op.WriteString("#!/bin/bash\n{ printf 'argv:%s\\n' \"$*\"; /usr/bin/env; } > '" + r.logs + "/op'\n")
	for k, v := range rigSecrets {
		op.WriteString("printf '%s=%s\\0' " + k + " " + bashQuote(v) + "\n")
	}
	write("op", op.String())

	r.env = []string{
		"HOME=" + r.home,
		"PATH=" + r.bin + ":/usr/bin:/bin",
		"XDG_CONFIG_HOME=" + filepath.Join(r.home, ".config"),
		"TMPDIR=" + tmp,
		"USER=" + os.Getenv("USER"),
		"LOGNAME=" + os.Getenv("LOGNAME"),
		"LANG=en_US.UTF-8",
		"CLAUDEMUX_ENV=" + filepath.Join(r.base, "absent-env"),
		"OP_SESSION_test=" + rigOpSession,
	}
	t.Cleanup(func() { exec.Command(tmuxBin, "-S", r.sock, "kill-server").Run() })
	return r
}

// bashQuote is a $'...' word for bash's printf: every byte octal-escaped.
func bashQuote(s string) string {
	var b strings.Builder
	b.WriteString("$'")
	for i := 0; i < len(s); i++ {
		b.WriteString("\\" + octal(s[i]))
	}
	b.WriteString("'")
	return b.String()
}

func octal(c byte) string {
	return string([]byte{'0' + c>>6, '0' + (c>>3)&7, '0' + c&7})
}

// launch runs `ondeck -n -d DIR` and returns the session name.
func (r *launchRig) launch(dir string) string {
	r.t.Helper()
	cmd := exec.Command("bash", launcherPath, "-n", "-d", dir)
	cmd.Env = r.env
	cmd.Stdin = nil
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		r.t.Fatalf("ondeck -d %s: %v\n%s", dir, err, stderr)
	}
	return strings.TrimSpace(string(out))
}

func (r *launchRig) tmux(args ...string) string {
	r.t.Helper()
	out, err := exec.Command(r.tmuxBin, append([]string{"-S", r.sock}, args...)...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("tmux %v: %v: %s", args, err, out)
	}
	return string(out)
}

// rigWaitFor polls cond every 100ms for up to 10s.
func rigWaitFor(cond func() bool) bool {
	for i := 0; i < 100; i++ {
		if cond() {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return cond()
}

// approve records dir's current values as approved, as answering yes would.
func (r *launchRig) approve(dir string) {
	r.t.Helper()
	r.t.Setenv("HOME", r.home)
	v, err := readProjectValues(dir)
	if err != nil {
		r.t.Fatal(err)
	}
	key, err := approvalKey(dir)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := saveApproval(key, v); err != nil {
		r.t.Fatal(err)
	}
}

func (r *launchRig) project(body string) string {
	r.t.Helper()
	dir := filepath.Join(r.base, "proj")
	writeProject(r.t, dir, body)
	return dir
}

func (r *launchRig) panes(session string) []string {
	return strings.Fields(r.tmux("list-panes", "-t", session+":", "-F", "#{pane_id}"))
}

func TestLauncherWithholdsUnapprovedProjectValues(t *testing.T) {
	r := newLaunchRig(t)
	marker := filepath.Join(r.base, "ran")
	dir := r.project("shell_command: touch " + marker + "\nop_env: env-123\n")

	session := r.launch(dir)
	panes := r.panes(session)
	if len(panes) != 3 {
		t.Fatalf("panes = %v, want head, claude and shell", panes)
	}
	shell := panes[len(panes)-1]
	if !rigWaitFor(func() bool {
		return strings.Contains(r.tmux("capture-pane", "-p", "-J", "-t", shell), "ondeck approve")
	}) {
		t.Errorf("shell pane has no approval notice:\n%s", r.tmux("capture-pane", "-p", "-J", "-t", shell))
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("an unapproved shell_command ran")
	}
	if _, err := os.Stat(filepath.Join(r.logs, "op")); err == nil {
		t.Error("op ran for an unapproved op_env")
	}
	if env := r.tmux("show-environment", "-t", session+":"); strings.Contains(env, "ONDECK_OP_ENV") {
		t.Errorf("session environment has the op_env id:\n%s", env)
	}
}

func TestLauncherUsesApprovedProjectValues(t *testing.T) {
	r := newLaunchRig(t)
	marker := filepath.Join(r.base, "ran")
	dir := r.project("shell_command: touch " + marker + "\nop_env: env-123\nop_account: me.example.com\n")
	r.approve(dir)

	session := r.launch(dir)
	if !rigWaitFor(func() bool { _, err := os.Stat(marker); return err == nil }) {
		t.Error("the approved shell_command did not run")
	}
	var envOut string
	if !rigWaitFor(func() bool {
		envOut = r.tmux("show-environment", "-t", session+":")
		return strings.Contains(envOut, "ONDECK_OP_ENV=env-123")
	}) {
		t.Fatalf("op_env was not injected:\n%s", envOut)
	}
	for k, want := range rigSecrets {
		got := strings.TrimSuffix(r.tmux("show-environment", "-t", session+":", k), "\n")
		if got != k+"="+want {
			t.Errorf("%s arrived as %q, want %q", k, got, k+"="+want)
		}
	}

	opLog, _ := os.ReadFile(filepath.Join(r.logs, "op"))
	if !strings.Contains(string(opLog), "argv:run --no-masking --account me.example.com --environment env-123 -- ") {
		t.Errorf("op argv:\n%s", opLog)
	}
	if !strings.Contains(string(opLog), "OP_SESSION_test="+rigOpSession) {
		t.Error("op did not get OP_SESSION_test in its environment")
	}
	for _, f := range []string{"tmux-argv", "env-argv"} {
		data, _ := os.ReadFile(filepath.Join(r.logs, f))
		for _, secret := range []string{rigOpSession, "line1", "quoted", "backslash", "red"} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s carries %q on a command line", f, secret)
			}
		}
	}
	if modes, _ := os.ReadFile(filepath.Join(r.logs, "source-mode")); strings.TrimSpace(string(modes)) != "600" {
		t.Errorf("source-file modes %q, want one 0600 file", modes)
	}
	left, _ := filepath.Glob(filepath.Join(r.base, "tmp", "*"))
	if len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

// A file changed after it was approved is a new set of values.
func TestLauncherWithholdsValuesChangedSinceApproval(t *testing.T) {
	r := newLaunchRig(t)
	marker := filepath.Join(r.base, "ran")
	dir := r.project("shell_command: true\n")
	r.approve(dir)
	writeProject(t, dir, "shell_command: touch "+marker+"\n")
	session := r.launch(dir)
	panes := r.panes(session)
	shell := panes[len(panes)-1]
	if !rigWaitFor(func() bool {
		return strings.Contains(r.tmux("capture-pane", "-p", "-J", "-t", shell), "ondeck approve")
	}) {
		t.Error("no approval notice")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the changed shell_command ran")
	}
}

// Only `project check` may read the three keys: a second read could see a
// different file than the one that was approved.
func TestLauncherReadsApprovalKeysOnlyThroughTheHead(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	read := regexp.MustCompile(`project_field "[^"]*" "?(shell_command|op_env|op_account)\b`)
	for i, line := range strings.Split(string(src), "\n") {
		if read.MatchString(line) && !strings.Contains(line, "# presence only") {
			t.Errorf("%s:%d reads an approval key directly: %s", launcherPath, i+1, strings.TrimSpace(line))
		}
	}
}

// `ondeck approve [DIR...]` is `ondeck-head project approve`, on the current
// directory when none is named.
func TestLauncherApproveCommand(t *testing.T) {
	// Hermetic: if the launcher ever fell through to a launch here, tmux and
	// claude are stubs that fail, HOME is empty and zoxide is off PATH, so
	// nothing reaches the real tmux server or a real project.
	stubDir := t.TempDir()
	for name, body := range map[string]string{
		"ondeck-head": "#!/bin/sh\n[ \"$1\" = hook ] && exit 0\necho \"stub-head $*\"\n",
		"tmux":        "#!/bin/sh\nexit 1\n",
		"claude":      "#!/bin/sh\nexit 1\n",
	} {
		if err := os.WriteFile(filepath.Join(stubDir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"PATH=" + stubDir + ":/usr/bin:/bin", "HOME=" + t.TempDir(), "TMUX=", "TMUX_PANE="}
	for args, want := range map[string]string{
		"approve":           "stub-head project approve .",
		"approve /a /b c d": "stub-head project approve /a /b c d",
	} {
		cmd := exec.Command("bash", append([]string{launcherPath}, strings.Fields(args)...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("ondeck %s = %q (err %v), want %q", args, out, err, want)
		}
	}
}

// A launch from a terminal asks, and a yes both approves and uses the values.
// script(1) gives the launcher a terminal; the attach it ends with goes to the
// private server, and killing that server ends it.
func TestLauncherAsksOnATerminal(t *testing.T) {
	if _, err := exec.LookPath("script"); err != nil {
		t.Skip("no script(1)")
	}
	r := newLaunchRig(t)
	marker := filepath.Join(r.base, "ran")
	dir := r.project("shell_command: touch " + marker + "\n")
	abs, _ := filepath.Abs(launcherPath)
	cmd := exec.Command("script", "-q", "/dev/null", "bash", abs, dir)
	cmd.Env = append(r.env, "TERM=xterm")
	// The answer is typed once the question is on screen, and stdin stays
	// open: at EOF script(1) sends the terminal a ^D.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	var out lockedBuffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if rigWaitFor(func() bool { return strings.Contains(out.String(), "[y/N]") }) {
		io.WriteString(stdin, "y\n")
	}
	ran := rigWaitFor(func() bool { _, err := os.Stat(marker); return err == nil })
	exec.Command(r.tmuxBin, "-S", r.sock, "kill-server").Run()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		<-done
	}
	if !ran {
		t.Errorf("the approved shell_command did not run; terminal:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "shell_command: touch "+marker) || !strings.Contains(out.String(), "[y/N]") {
		t.Errorf("no prompt on the terminal:\n%s", out.String())
	}
	t.Setenv("HOME", r.home)
	if rc, _, _ := checkProject(t, dir, false, ""); rc != 0 {
		t.Error("the yes was not remembered")
	}
}

// The client-session-changed hook hands the tab-color helper the session id,
// a name tmux makes, never the session's path: a directory name is the
// user's (or a repository's) to choose, and tmux 3.2's #{q:} leaves a newline
// in it unescaped. Whatever the path holds, nothing in it runs.
func TestTabColorHookRunsNothingFromThePath(t *testing.T) {
	r := newLaunchRig(t)
	pwned := filepath.Join(r.base, "pwned")
	// Balanced quotes, so that a quoting mistake runs it rather than failing
	// to parse; a newline for 3.2's #{q:}.
	evil := filepath.Join(r.base, "x\";touch "+pwned+";\" $(touch "+pwned+") #{session_name}\ntouch "+pwned)
	mkdirs(t, evil)
	args := filepath.Join(r.logs, "helper-args")
	helper := filepath.Join(r.bin, "tab-color")
	os.WriteFile(helper, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+args+"'\n"), 0o755)

	r.tmux("-f", "/dev/null", "new-session", "-d", "-s", "evil", "-c", evil, "sleep 600")
	script := `eval "$(sed -n '/^set_tab_color_hook()/,/^}/p' "$1")"; set_tab_color_hook "$2"`
	cmd := exec.Command("bash", "-c", script, "bash", launcherPath, helper)
	cmd.Env = r.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("set_tab_color_hook: %v: %s", err, out)
	}
	hook := strings.TrimSpace(r.tmux("show-hooks", "-g", "client-session-changed"))
	_, command, ok := strings.Cut(hook, "] ")
	if !ok {
		command = strings.TrimPrefix(hook, "client-session-changed ")
	}
	// Run the hook's command as tmux would; "evil" is the only session, so
	// it is the one the formats expand against.
	cmdFile := filepath.Join(r.base, "hook.tmux")
	os.WriteFile(cmdFile, []byte(command+"\n"), 0o600)
	r.tmux("source-file", cmdFile)
	ran := rigWaitFor(func() bool { _, err := os.Stat(args); return err == nil })
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(pwned); err == nil {
		t.Error("the session path ran a command")
	}
	if !ran {
		t.Fatalf("helper never ran; hook %q", hook)
	}
	got, _ := os.ReadFile(args)
	id := strings.TrimSpace(r.tmux("display-message", "-p", "-t", "evil:", "#{session_id}"))
	if lines := strings.Split(strings.TrimSpace(string(got)), "\n"); lines[len(lines)-1] != id {
		t.Errorf("helper args %q, want the session id %s last", got, id)
	}
}

// Given a session id, the helper paints the color of that session's project.
func TestTabColorHelperResolvesSessionID(t *testing.T) {
	r := newLaunchRig(t)
	dir := r.project("color: blue\n")
	r.tmux("-f", "/dev/null", "new-session", "-d", "-s", "blue", "-c", dir, "sleep 600")
	id := strings.TrimSpace(r.tmux("display-message", "-p", "-t", "blue:", "#{session_id}"))
	tty := filepath.Join(r.base, "tty")
	os.WriteFile(tty, nil, 0o600)
	helper, _ := filepath.Abs(filepath.Join("..", "..", "bin", "ondeck-tab-color"))
	cmd := exec.Command(helper, tty, id)
	cmd.Env = r.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v: %s", err, out)
	}
	got, _ := os.ReadFile(tty)
	if !strings.Contains(string(got), "blue;brightness;255") {
		t.Errorf("painted %q, want the project's blue", got)
	}
}

// The M-S binding's formats are #{q:}-quoted, with no quotes around them, and
// passed as --flag=value so an empty theme is still a value.
func TestSwitcherBindingQuotesItsFormats(t *testing.T) {
	src, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	want := `switcher --open --client=#{q:client_name} --theme=#{q:client_theme}`
	if !strings.Contains(string(src), want) {
		t.Errorf("%s: M-S binding lacks %q", launcherPath, want)
	}
	// A shell line made from formats: each one #{q:}, none quoted by hand.
	handQuoted := regexp.MustCompile(`['"]#\{`)
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, "run-shell") && handQuoted.MatchString(line) {
			t.Errorf("%s:%d quotes a format by hand: %s", launcherPath, i+1, strings.TrimSpace(line))
		}
	}
}
