package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"
)

// projectField returns the trimmed, unquoted value of the first top-level
// `key: value` line in dir's project config, "" when absent, with control
// characters removed (stripControls). It is the Go twin
// of project_field in bin/ondeck (same semantics), which is how
// claude_account is read. shell_command, op_env and op_account are not read
// with it: they need the user's approval (projectapprove.go).
func projectField(dir, key string) string {
	data, err := readProjectFile(projectConfigPath(dir))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		t := strings.TrimLeft(line, " \t")
		if !strings.HasPrefix(t, key+":") {
			continue
		}
		v := strings.TrimSpace(strings.TrimPrefix(t, key+":"))
		v = strings.TrimPrefix(strings.TrimPrefix(v, `"`), "'")
		v = strings.TrimSuffix(strings.TrimSuffix(v, `"`), "'")
		return stripControls(v)
	}
	return ""
}

// The per-project config file ondeck reads from a project's root.
//
// projectConfigName is the current name. It carries no brand, so it never
// needs renaming again, and every released version already reads it.
// legacyProjectConfigName is the deprecated name from before the rename to
// ondeck. It is read first, because some projects keep local settings in it
// beside a committed .project.yml, so it wins when both exist.
//
// bin/project-color-resolve.sh and project_config_file in bin/ondeck apply the
// same order. Keep the three in step.
const (
	projectConfigName       = ".project.yml"
	legacyProjectConfigName = ".claudemux.yml"
)

var projectConfigNames = []string{legacyProjectConfigName, projectConfigName}

// projectConfigPath returns the project config file to read from dir: the
// first of projectConfigNames that exists, else the current name
// (.project.yml), which is the name to create.
//
// The no-file case returns a path rather than "" because every caller reads the
// result and treats a missing file as "nothing declared" — projectDeclaredName
// already does exactly that — so there is no second code path to write.
func projectConfigPath(dir string) string {
	for _, name := range projectConfigNames {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return filepath.Join(dir, projectConfigName)
}

// projectFileMaxBytes caps a project config file. Real ones are a few lines.
const projectFileMaxBytes = 1 << 20

// readProjectFile reads a project config file, or any other small file the
// repository wrote (gitMainRoot reads .git, commondir and gitdir with it).
// It must be a regular file (a symlink to one is fine) of at most
// projectFileMaxBytes: a FIFO would block the read for good, and a device or
// a huge file would read without end. The open does not block, so a file
// swapped for a FIFO after the check is refused rather than waited on.
func readProjectFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() > projectFileMaxBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, projectFileMaxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, projectFileMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > projectFileMaxBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, projectFileMaxBytes)
	}
	return data, nil
}

// stripControls removes what a terminal or tmux would act on from a string a
// project file supplied: C0 controls (ESC, BEL, tab, newline...), DEL, C1
// controls (U+0080-U+009F, CSI and OSC among them) and bytes that are not
// UTF-8, which some terminals read as C1. Everything else is kept as written.
func stripControls(s string) string {
	clean := true
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if isStrippedControl(r, n) {
			clean = false
			break
		}
		i += n
	}
	if clean {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if !isStrippedControl(r, n) {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

func isStrippedControl(r rune, size int) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || (r == utf8.RuneError && size == 1)
}
