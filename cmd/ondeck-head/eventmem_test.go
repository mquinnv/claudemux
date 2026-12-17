package main

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// The account-changed notice is the one thing anything read off a raw line.
// It is decided at parse time now, so the line itself need not be kept.
func TestParseEventFlagsTheAccountChangedNotice(t *testing.T) {
	notice := `{"type":"system","subtype":"informational","content":"Remote Control disconnected — signed-in claude.ai account or organization changed on this machine — run /remote-control"}`
	other := `{"type":"system","subtype":"turn_duration"}`
	typed := `{"type":"user","message":{"role":"user","content":"why does it say account or organization changed?"}}`
	for _, tt := range []struct {
		name, line string
		want       bool
	}{
		{"the notice", notice, true},
		{"another system record", other, false},
		{"a prompt quoting it", typed, false},
	} {
		ev, ok := parseEvent(tt.line)
		if !ok {
			t.Fatalf("%s: not parsed", tt.name)
		}
		if ev.AccountChanged != tt.want {
			t.Errorf("%s: AccountChanged = %v, want %v", tt.name, ev.AccountChanged, tt.want)
		}
		if !tt.want {
			continue
		}
		if !accountSuspect([]Event{{Type: "assistant", UserText: "done"}, ev}) {
			t.Errorf("%s: accountSuspect missed the parsed notice", tt.name)
		}
	}
}

// Only an error result's text is read (turnStays looks for the clarify
// wording in it), so only an error result keeps its text, and only so much.
func TestParseEventKeepsToolResultTextOnlyForErrors(t *testing.T) {
	big := strings.Repeat("é", toolResultTextCap) // two bytes a rune: twice the cap
	line := func(isErr bool, content string) string {
		b, _ := json.Marshal(map[string]any{
			"type": "user",
			"message": map[string]any{"role": "user", "content": []any{map[string]any{
				"type": "tool_result", "tool_use_id": "toolu_1", "is_error": isErr, "content": content,
			}}},
		})
		return string(b)
	}
	ev, _ := parseEvent(line(false, "plain output"))
	if len(ev.ToolResults) != 1 || ev.ToolResults[0].ToolUseID != "toolu_1" {
		t.Fatalf("ToolResults = %+v, want the result with its id", ev.ToolResults)
	}
	if ev.ToolResults[0].Content != "" {
		t.Errorf("a successful result kept its text %q", ev.ToolResults[0].Content)
	}
	ev, _ = parseEvent(line(true, clarifyResultPrefix+" more"))
	if got := ev.ToolResults[0].Content; got != clarifyResultPrefix+" more" {
		t.Errorf("error result Content = %q, want it whole", got)
	}
	ev, _ = parseEvent(line(true, clarifyResultPrefix+big))
	got := ev.ToolResults[0].Content
	if len(got) > toolResultTextCap || !utf8.ValidString(got) || !strings.HasPrefix(got, clarifyResultPrefix) {
		t.Errorf("long error result: %d bytes, valid %v, prefix kept %v; want at most %d valid bytes from the start",
			len(got), utf8.ValidString(got), strings.HasPrefix(got, clarifyResultPrefix), toolResultTextCap)
	}
}

// Every reader of a tool call's input takes a top-level string: the remote's
// chip label, the wrap-up skill name, the worktree guess. Nested values are
// dropped and long strings kept only as far as toolInputStringCap.
func TestParseEventTrimsToolInput(t *testing.T) {
	long := strings.Repeat("ü", toolInputStringCap)
	b, _ := json.Marshal(map[string]any{
		"type": "assistant",
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{
			"type": "tool_use", "id": "t1", "name": "Write",
			"input": map[string]any{
				"file_path": "/repo/.claude/worktrees/x/a.go",
				"content":   long,
				"questions": []any{map[string]any{"question": "q?"}},
				"limit":     5,
			},
		}}},
	})
	ev, ok := parseEvent(string(b))
	if !ok || len(ev.ToolUses) != 1 {
		t.Fatalf("parse: ok=%v uses=%d", ok, len(ev.ToolUses))
	}
	in := ev.ToolUses[0].Input
	if in["file_path"] != "/repo/.claude/worktrees/x/a.go" {
		t.Errorf("file_path = %v, want it whole", in["file_path"])
	}
	c, _ := in["content"].(string)
	if len(c) == 0 || len(c) > toolInputStringCap || !utf8.ValidString(c) {
		t.Errorf("content: %d bytes, valid %v; want 1..%d valid bytes", len(c), utf8.ValidString(c), toolInputStringCap)
	}
	if _, kept := in["questions"]; kept {
		t.Errorf("a nested value was kept: %v", in["questions"])
	}
	if _, kept := in["limit"]; kept {
		t.Errorf("a number was kept: %v", in["limit"])
	}
	if got := remoteToolLabel(ev.ToolUses[0]); got != "a.go" {
		t.Errorf("remoteToolLabel = %q, want a.go", got)
	}
}

// The seed is handed over once; the reader must not hold the ring as well.
func TestSeededIsReleasedOnceTaken(t *testing.T) {
	path := writeTranscriptLines(t, `{"type":"user","message":{"content":"a"}}`)
	r := newEventReader(path)
	r.SeedFromEnd(10)
	if ev, err := r.Seeded(); err != nil || len(ev) != 1 {
		t.Fatalf("Seeded = %d, %v; want 1 event", len(ev), err)
	}
	if r.seeded != nil {
		t.Errorf("the reader still holds %d seeded events", len(r.seeded))
	}
}
