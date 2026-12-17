package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/term"
)

// Project approval: three keys in a project's own .project.yml (or
// .claudemux.yml) make ondeck run something on the user's machine before
// Claude Code has asked whether the directory is trusted at all.
//
//   - shell_command runs in the shell pane at launch.
//   - op_env reads a 1Password Environment into the session.
//   - op_account picks the 1Password account it is read from.
//
// A repository can ship any of them, so they take effect only once the user
// has approved those exact values for that project. The launcher asks through
// `project check --ask DIR` and uses only what that call prints, which comes
// from the same single read of the file as the hash it checked: a file
// changed between the check and the launch cannot swap in other values.
// `ondeck approve DIR` (`project approve`) approves from a terminal.
//
// launch.shell_command in the user's own config.yml is not part of this: the
// user wrote it.
//
// Everything fails closed. A store that cannot be read or trusted, a
// directory whose key cannot be worked out, an old head that has no `project
// check`: each means "not approved", and the launch goes ahead without the
// values.

// approvalStoreName is the store's file name in the state directory.
const approvalStoreName = "approved-projects.json"

// approvalKeys are the project keys that need approval, in the order `project
// check` prints them and the hash covers them.
var approvalKeys = []string{"shell_command", "op_env", "op_account"}

// approvalHelp says what each key does, for the prompt.
var approvalHelp = map[string]string{
	"shell_command": "runs in the shell pane when the session starts",
	"op_env":        "loads this 1Password Environment's secrets into the session",
	"op_account":    "the 1Password account op_env is read from",
}

// projectValues are the approval keys' values from one read of a project's
// config file. An empty value is an absent key: both mean "not used".
type projectValues struct {
	ShellCommand string
	OpEnv        string
	OpAccount    string
	// File is the config file the values were read from.
	File string
}

func (v projectValues) list() []string {
	return []string{v.ShellCommand, v.OpEnv, v.OpAccount}
}

// declared reports whether any key has a value.
func (v projectValues) declared() bool {
	return v.ShellCommand != "" || v.OpEnv != "" || v.OpAccount != ""
}

// names lists the keys that have a value.
func (v projectValues) names() []string {
	var out []string
	for i, val := range v.list() {
		if val != "" {
			out = append(out, approvalKeys[i])
		}
	}
	return out
}

// hash is a digest of the three values, each length-prefixed after its key
// name, so no two different sets of values encode alike: moving bytes from
// one value to the next, or removing a key, changes it.
func (v projectValues) hash() string {
	h := sha256.New()
	io.WriteString(h, "ondeck project approval v1\x00")
	var n [8]byte
	for i, val := range v.list() {
		io.WriteString(h, approvalKeys[i])
		binary.BigEndian.PutUint64(n[:], uint64(len(val)))
		h.Write(n[:])
		io.WriteString(h, val)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// readProjectValues reads dir's project config once and returns the
// approval keys' values from that read. A file that is not a regular file of
// at most projectFileMaxBytes, or a value holding a NUL, is an error: nothing
// is used.
func readProjectValues(dir string) (projectValues, error) {
	path := projectConfigPath(dir)
	data, err := readProjectFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return projectValues{File: path}, nil
	}
	if err != nil {
		return projectValues{}, err
	}
	v := projectValues{
		ShellCommand: launcherField(data, "shell_command"),
		OpEnv:        launcherField(data, "op_env"),
		OpAccount:    launcherField(data, "op_account"),
		File:         path,
	}
	// `project check` prints the values NUL-terminated, so a NUL inside one
	// would end it early and start the next: text approved as part of
	// shell_command would arrive as op_env. No real value holds one.
	for i, val := range v.list() {
		if strings.IndexByte(val, 0) >= 0 {
			return projectValues{}, fmt.Errorf("%s: %s holds a NUL byte", path, approvalKeys[i])
		}
	}
	return v, nil
}

// posixSpace is [[:space:]] in the C locale.
const posixSpace = " \t\n\v\f\r"

// launcherField is project_field from bin/ondeck, which used to read these
// three keys, applied to the file's bytes: the first line that is key: after
// optional leading space, the rest of it with surrounding space trimmed,
// then one leading and one trailing quote of either kind removed. It differs
// from projectField, which strips quotes differently, so that every existing
// .project.yml keeps meaning what it meant.
func launcherField(data []byte, key string) string {
	for _, line := range strings.Split(string(data), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimLeft(line, posixSpace), key+":")
		if !ok {
			continue
		}
		v := strings.TrimRight(strings.TrimLeft(rest, posixSpace), posixSpace)
		if v != "" && (v[0] == '"' || v[0] == '\'') {
			v = v[1:]
		}
		if v != "" && (v[len(v)-1] == '"' || v[len(v)-1] == '\'') {
			v = v[:len(v)-1]
		}
		return v
	}
	return ""
}

// approvalKey is where dir's approval is kept: the repository's main
// checkout joined with dir's place inside its own worktree, so the main
// checkout and every worktree of it share one approval; outside git, dir's
// physical path. Symlinks are resolved.
//
// It is worked out by reading .git files rather than by running git, which
// would run with the repository's own configuration. Those files are the
// project's to write, and sharing another project's key is not harmless:
// approval covers the command text, not the scripts it calls, so a project
// that borrowed another's approval of `./dev.sh` would run its own dev.sh.
// gitMainRoot therefore shares the main checkout's key only with a worktree
// the main repository itself has registered.
func approvalKey(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	phys, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	for top := phys; ; {
		if root, ok := gitMainRoot(top); ok {
			rel, err := filepath.Rel(top, phys)
			if err != nil {
				return "", err
			}
			return filepath.Join(root, rel), nil
		}
		parent := filepath.Dir(top)
		if parent == top {
			return phys, nil
		}
		top = parent
	}
}

// gitMainRoot reports whether top is the top of a git worktree, and if so the
// main checkout whose approval it shares: top itself when .git is a
// directory, a gitdir file with no commondir (a submodule, or
// --separate-git-dir), or a gitdir file the main repository does not vouch
// for; else the directory holding the common git dir.
//
// A linked worktree's .git file names <common>/worktrees/<id>, and that entry
// names the worktree back in its gitdir file. Both halves must hold, with
// paths resolved: the .git file and its commondir alone are the project's
// own to write, the entry under <common> is not. A worktree moved without
// telling git fails the check (and keys on itself) until `git worktree
// repair` or `git worktree move` mends the entry.
//
// All three files are read with readProjectFile: regular files of at most
// projectFileMaxBytes, opened without blocking, so a FIFO or an endless file
// among them cannot hang a launch. One that fails to read keys on top.
func gitMainRoot(top string) (string, bool) {
	dotgit := filepath.Join(top, ".git")
	st, err := os.Lstat(dotgit)
	if err != nil {
		return "", false
	}
	if st.IsDir() {
		return top, true
	}
	if !st.Mode().IsRegular() {
		return "", false
	}
	data, err := readProjectFile(dotgit)
	if err != nil {
		return "", false
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	gitdir = resolvedPath(top, strings.TrimSpace(gitdir))
	common, err := readProjectFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return top, true
	}
	c := resolvedPath(gitdir, strings.TrimSpace(string(common)))
	if filepath.Dir(gitdir) != filepath.Join(c, "worktrees") {
		return top, true
	}
	back, err := readProjectFile(filepath.Join(gitdir, "gitdir"))
	if err != nil || resolvedPath(gitdir, strings.TrimSpace(string(back))) != resolvedPath(top, ".git") {
		return top, true
	}
	if filepath.Base(c) == ".git" {
		return filepath.Dir(c), true
	}
	return c, true // a bare repository's worktree
}

// resolvedPath is p, taken relative to dir when it is not absolute, with
// symlinks resolved where it exists.
func resolvedPath(dir, p string) string {
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// approvalStorePath is the store's path in the state directory.
func approvalStorePath() (string, error) {
	dir, err := claudemuxStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, approvalStoreName), nil
}

// approvalStore is the store's contents: approval key to values hash.
type approvalStore struct {
	Projects map[string]string `json:"projects"`
}

// loadApprovals reads the store. A missing store is empty. Anything else that
// is not a private regular file of ours that parses is an error, which every
// caller treats as "nothing approved".
func loadApprovals(path string) (approvalStore, error) {
	s := approvalStore{Projects: map[string]string{}}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	defer f.Close()
	if err := privateRegularFile(f); err != nil {
		return s, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	if s.Projects == nil {
		s.Projects = map[string]string{}
	}
	return s, nil
}

// privateRegularFile checks that f is a regular file owned by this user that
// no one else can write.
func privateRegularFile(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", f.Name())
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by others (mode %v)", f.Name(), st.Mode().Perm())
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not owned by this user", f.Name())
	}
	return nil
}

// isApproved reports whether v is approved for key. Every error is "no".
func isApproved(key string, v projectValues) bool {
	path, err := approvalStorePath()
	if err != nil {
		return false
	}
	s, err := loadApprovals(path)
	if err != nil {
		return false
	}
	return s.Projects[key] == v.hash()
}

// saveApproval records v as approved for key, replacing what key had. The
// store is rewritten atomically under a lock, 0600 in the 0700 state dir. A
// store that cannot be read is started afresh: what it held is lost, which
// only means being asked again.
func saveApproval(key string, v projectValues) error {
	path, err := approvalStorePath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	s, err := loadApprovals(path)
	if err != nil {
		s = approvalStore{Projects: map[string]string{}}
	}
	s.Projects[key] = v.hash()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, approvalStoreName+".tmp.*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(data, '\n'))
	if err := tmp.Chmod(0o600); werr == nil {
		werr = err
	}
	if err := tmp.Close(); werr == nil {
		werr = err
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}
	return werr
}

// visibleText makes s safe to show in a terminal and impossible to misread:
// control characters, invisible format characters (bidi overrides,
// zero-width spaces), other non-printing runes and bytes that are not UTF-8
// are written as \r, \x1b, \u202e and so on. When anything had to be written
// that way, backslashes are doubled too, so the escaped text cannot be
// mistaken for a value that really contains "\x1b". A value with nothing to
// hide is shown exactly as it is.
func visibleText(s string) string {
	var b strings.Builder
	hidden := false
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
			hidden = true
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\t':
			b.WriteString(`\t`)
			hidden = true
		case r == '\n':
			b.WriteString(`\n`)
			hidden = true
		case r == '\r':
			b.WriteString(`\r`)
			hidden = true
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
			hidden = true
		case r == ' ':
			b.WriteRune(r)
		case !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r):
			if r > 0xffff {
				fmt.Fprintf(&b, `\U%08x`, r)
			} else {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
			hidden = true
		default:
			b.WriteRune(r)
		}
		i += size
	}
	if !hidden {
		return s
	}
	return b.String()
}

// approvalPrompt writes what dir's config asks for, value by value.
func approvalPrompt(w io.Writer, dir string, v projectValues) {
	fmt.Fprintf(w, "ondeck: %s sets options that run commands or read secrets.\n", visibleText(v.File))
	fmt.Fprintln(w, "Since ondeck 2.0.1 they need your approval, once per project:")
	for i, val := range v.list() {
		if val == "" {
			continue
		}
		fmt.Fprintf(w, "  %s: %s\n", approvalKeys[i], visibleText(val))
		fmt.Fprintf(w, "      (%s)\n", approvalHelp[approvalKeys[i]])
	}
}

// askYes asks question on w and reads the answer from r. Only y or yes is
// yes; anything else, including no answer at all, is no.
func askYes(r io.Reader, w io.Writer, question string) bool {
	fmt.Fprintf(w, "%s [y/N] ", question)
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil {
		fmt.Fprintln(w) // no Enter was echoed to end the line
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// shellWord quotes s for the approve command the user is told to run.
func shellWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+,:@~") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// stdioIsTerminal reports whether stdin and stderr are both a terminal: the
// only case where someone can read a question and answer it.
func stdioIsTerminal() bool {
	return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stderr.Fd())
}

// runProjectCheck implements `ondeck-head project check [--ask] DIR`.
//
// stdout is four NUL-terminated fields: shell_command, op_env, op_account,
// and the names of the keys withheld, space-separated. Exit status:
//
//	0 — use the three values (approved, or nothing declared).
//	1 — values are declared and not approved; the three fields are empty.
//	2 — usage.
//	3 — dir could not be read or keyed; nothing printed.
//
// With --ask and a terminal (interactive), unapproved values are shown on
// stderr and the user is asked; yes approves them and exits 0.
func runProjectCheck(args []string, stdin io.Reader, stdout, stderr io.Writer, interactive bool) int {
	ask := false
	if len(args) > 0 && args[0] == "--ask" {
		ask, args = true, args[1:]
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: ondeck-head project check [--ask] <dir>")
		return 2
	}
	dir := args[0]
	v, err := readProjectValues(dir)
	if err != nil {
		fmt.Fprintf(stderr, "ondeck-head: %v\n", err)
		return 3
	}
	emit := func(use projectValues, withheld []string) {
		for _, f := range append(use.list(), strings.Join(withheld, " ")) {
			io.WriteString(stdout, f)
			io.WriteString(stdout, "\x00")
		}
	}
	if !v.declared() {
		emit(projectValues{}, nil)
		return 0
	}
	key, err := approvalKey(dir)
	if err != nil {
		fmt.Fprintf(stderr, "ondeck-head: %v\n", err)
		return 3
	}
	if isApproved(key, v) {
		emit(v, nil)
		return 0
	}
	if ask && interactive {
		approvalPrompt(stderr, dir, v)
		if askYes(stdin, stderr, "Use them for this project?") {
			if err := saveApproval(key, v); err != nil {
				fmt.Fprintf(stderr, "ondeck: could not save the approval (%v); using them for this launch only\n", err)
			}
			emit(v, nil)
			return 0
		}
		fmt.Fprintf(stderr, "ondeck: launching without them. To approve later: ondeck approve %s\n", shellWord(dir))
	}
	emit(projectValues{}, v.names())
	return 1
}

// runProjectApprove implements `ondeck-head project approve DIR...`, which
// `ondeck approve` runs: for each directory, show the values and ask. It
// needs a terminal. Something that cannot show the user the values (a
// script, an agent's shell) must not be able to approve them.
func runProjectApprove(args []string, stdin io.Reader, stdout, stderr io.Writer, interactive bool) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: ondeck-head project approve <dir>...")
		return 2
	}
	if !interactive {
		fmt.Fprintln(stderr, "ondeck approve: run it in a terminal; it shows each value and asks before approving")
		return 1
	}
	in := bufio.NewReader(stdin)
	rc := 0
	for _, dir := range args {
		v, err := readProjectValues(dir)
		if err != nil {
			fmt.Fprintf(stderr, "ondeck approve: %v\n", err)
			rc = 1
			continue
		}
		if !v.declared() {
			fmt.Fprintf(stderr, "ondeck approve: %s sets nothing that needs approval\n", visibleText(dir))
			continue
		}
		key, err := approvalKey(dir)
		if err != nil {
			fmt.Fprintf(stderr, "ondeck approve: %v\n", err)
			rc = 1
			continue
		}
		if isApproved(key, v) {
			fmt.Fprintf(stderr, "ondeck approve: %s is already approved\n", visibleText(dir))
			continue
		}
		approvalPrompt(stderr, dir, v)
		if !askYes(in, stderr, "Approve them?") {
			rc = 1
			continue
		}
		if err := saveApproval(key, v); err != nil {
			fmt.Fprintf(stderr, "ondeck approve: %v\n", err)
			rc = 1
			continue
		}
		fmt.Fprintf(stdout, "approved %s\n", visibleText(dir))
	}
	return rc
}
