package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLastModel(t *testing.T) {
	cases := []struct{ name, jsonl, want string }{
		{"last assistant wins (a /model switch mid-session)",
			`{"type":"assistant","message":{"model":"claude-opus-5-5"}}
{"type":"user","message":{"content":"hi"}}
{"type":"assistant","message":{"model":"claude-fable-5-2"}}
`, "claude-fable-5-2"},
		{"synthetic records are skipped",
			`{"type":"assistant","message":{"model":"claude-opus-5-5"}}
{"type":"assistant","message":{"model":"<synthetic>"}}
`, "claude-opus-5-5"},
		{"user records and junk ignored; no trailing newline",
			`not json
{"type":"user","message":{"model":"x"}}
{"type":"assistant","message":{"model":"claude-sonnet-5-5"}}`, "claude-sonnet-5-5"},
		{"no assistant yet", `{"type":"user","message":{"content":"hi"}}` + "\n", ""},
	}
	for _, c := range cases {
		if got := lastModel(strings.NewReader(c.jsonl)); got != c.want {
			t.Errorf("%s: lastModel = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRunSessionModel(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "-Users-x-proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"assistant","message":{"model":"claude-fable-5-2"}}` + "\n"
	if err := os.WriteFile(filepath.Join(proj, "sess-1.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	if code := runSessionModel([]string{"--config-dir", dir, "sess-1"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if got := strings.TrimSpace(out.String()); got != "claude-fable-5-2" {
		t.Errorf("model = %q, want claude-fable-5-2", got)
	}

	out.Reset()
	errb.Reset()
	if code := runSessionModel([]string{"--config-dir", dir, "missing"}, &out, &errb); code != 1 || out.Len() != 0 || errb.Len() != 0 {
		t.Errorf("missing session: exit %d, stdout %q, stderr %q; want 1 and silence", code, out.String(), errb.String())
	}
	if code := runSessionModel(nil, &out, &errb); code != 2 {
		t.Errorf("no args: exit %d, want 2", code)
	}
}
