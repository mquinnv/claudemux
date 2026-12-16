package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// touch writes an empty file, failing the test rather than the caller.
func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// projectFileCases lists, for each set of files in a directory, the file every
// reader must pick and the color that file declares. Each file declares a
// different color, so the resolver's answer shows which file it read.
var projectFileCases = []struct {
	have      []string
	wantFile  string
	wantColor string // 6-digit hex; "" when no file declares one
}{
	{[]string{".project.yml"}, ".project.yml", "4d79ff"},
	{[]string{".claudemux.yml"}, ".claudemux.yml", "ff4d4d"},
	{[]string{".claudemux.yml", ".project.yml"}, ".claudemux.yml", "ff4d4d"},
	{nil, ".project.yml", ""},
	{[]string{".ondeck.yml"}, ".project.yml", ""},
	{[]string{".ondeck.yml", ".project.yml"}, ".project.yml", "4d79ff"},
}

var projectFileColors = map[string]string{
	".project.yml":   "blue",
	".claudemux.yml": "red",
	".ondeck.yml":    "green",
}

func writeProjectFiles(t *testing.T, dir string, have []string) {
	t.Helper()
	for _, f := range have {
		body := "color: " + projectFileColors[f] + "\n"
		if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// launcherConfigFile runs project_config_file from bin/ondeck. The launcher
// cannot be sourced whole, so the function is cut out of it.
func launcherConfigFile(t *testing.T, dir string) string {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "bin", "ondeck"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", "-c",
		`eval "$(sed -n '/^project_config_file()/,/^}/p' "$1")"; project_config_file "$2"`,
		"_", script, dir).Output()
	if err != nil {
		t.Fatalf("project_config_file: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// The Go reader, the launcher and the color resolver agree on every case.
func TestProjectFileReadersAgree(t *testing.T) {
	for _, tc := range projectFileCases {
		dir := t.TempDir()
		writeProjectFiles(t, dir, tc.have)
		if got := filepath.Base(projectConfigPath(dir)); got != tc.wantFile {
			t.Errorf("with %v: projectConfigPath = %s, want %s", tc.have, got, tc.wantFile)
		}
		if got := filepath.Base(launcherConfigFile(t, dir)); got != tc.wantFile {
			t.Errorf("with %v: project_config_file = %s, want %s", tc.have, got, tc.wantFile)
		}
		out, _ := exec.Command("bash", "-c", `. "$1"; resolve_project_hex "$2"`,
			"_", resolverPathForTest(t), dir).Output()
		if got := strings.TrimSpace(string(out)); got != tc.wantColor {
			t.Errorf("with %v: resolve_project_hex = %q, want %q", tc.have, got, tc.wantColor)
		}
	}
}

// The name a reset restores comes from .claudemux.yml when a project has both
// files, exercised through the caller rather than the helper.
func TestProjectDeclaredNameReadsLegacyNameFirst(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, projectConfigName), []byte("name: Current\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, legacyProjectConfigName), []byte("name: Legacy\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := projectDeclaredName(projectConfigPath(dir)); got != "Legacy" {
		t.Errorf("name = %q, want %q", got, "Legacy")
	}
}
