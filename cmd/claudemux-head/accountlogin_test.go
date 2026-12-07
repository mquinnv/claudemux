package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLogin(t *testing.T, path, uuid string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"numStartups":3,"oauthAccount":{"accountUuid":"` + uuid + `","emailAddress":"x@example.com"}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAccountLoginID(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "acct")
	if got := accountLoginID(home, dir); got != "" {
		t.Fatalf("missing file: got %q", got)
	}
	writeLogin(t, filepath.Join(home, ".claude.json"), "home-uuid")
	writeLogin(t, filepath.Join(dir, ".claude.json"), "dir-uuid")
	if got := accountLoginID(home, ""); got != "home-uuid" {
		t.Fatalf("~/.claude account: got %q", got)
	}
	if got := accountLoginID(home, dir); got != "dir-uuid" {
		t.Fatalf("dir account: got %q", got)
	}
	os.WriteFile(filepath.Join(dir, ".claude.json"), []byte("{not json"), 0o600)
	if got := accountLoginID(home, dir); got != "" {
		t.Fatalf("bad json: got %q", got)
	}
}

func TestSharedLoginWarning(t *testing.T) {
	home := t.TempDir()
	ag := filepath.Join(home, "ag")
	hl := filepath.Join(home, "hl")
	dirs := map[string]string{"bespoke": "", "ameriglide": ag, "homelife": hl}

	writeLogin(t, filepath.Join(home, ".claude.json"), "u-bespoke")
	writeLogin(t, filepath.Join(ag, ".claude.json"), "u-ag")
	// homelife not logged in yet: no file, so it cannot collide.
	if w := sharedLoginWarning(home, dirs); w != "" {
		t.Fatalf("distinct logins warned: %q", w)
	}

	writeLogin(t, filepath.Join(ag, ".claude.json"), "u-bespoke")
	w := sharedLoginWarning(home, dirs)
	if !strings.HasPrefix(w, "accounts ameriglide and bespoke share one Claude login") {
		t.Fatalf("warn = %q", w)
	}
	if strings.Contains(w, "example.com") {
		t.Fatalf("warning leaks the email: %q", w)
	}

	writeLogin(t, filepath.Join(hl, ".claude.json"), "u-bespoke")
	if w := sharedLoginWarning(home, dirs); !strings.HasPrefix(w, "accounts ameriglide and bespoke and homelife share") {
		t.Fatalf("three-way warn = %q", w)
	}
}

func TestAccountCheckCmdSharedLogin(t *testing.T) {
	home := acctHome(t, "settings.json")
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "acct")
	setupAccountDir(home, dir)
	dirs := map[string]string{"bespoke": "", "ameriglide": dir}

	writeLogin(t, filepath.Join(home, ".claude.json"), "same")
	writeLogin(t, filepath.Join(dir, ".claude.json"), "same")
	msg := accountCheckCmd(dirs)().(swAccountWarnMsg)
	if !strings.HasPrefix(msg.warn, "accounts ameriglide and bespoke share one Claude login") {
		t.Fatalf("warn = %q", msg.warn)
	}

	writeLogin(t, filepath.Join(dir, ".claude.json"), "other")
	if msg := accountCheckCmd(dirs)().(swAccountWarnMsg); msg.warn != "" {
		t.Fatalf("distinct logins warned: %q", msg.warn)
	}

	if accountCheckCmd(map[string]string{"default": ""}) != nil {
		t.Fatal("lone ~/.claude account: nothing to check, nothing must run")
	}
}
