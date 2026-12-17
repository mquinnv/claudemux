package main

import (
	"os"
	"path/filepath"
	"strings"
)

// projectField returns the trimmed, unquoted value of the first top-level
// `key: value` line in dir's project config, "" when absent. It is the Go twin
// of project_field in bin/ondeck (same semantics), which is how
// claude_account is read. shell_command, op_env and op_account are not read
// with it: they need the user's approval (projectapprove.go).
func projectField(dir, key string) string {
	data, err := os.ReadFile(projectConfigPath(dir))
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
		return v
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
