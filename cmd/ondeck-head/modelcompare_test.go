package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// compareEnv is a made-up machine for the model comparison: a temp HOME
// with a few invented transcripts, a key in the environment, and a fake API
// at ANTHROPIC_BASE_URL that answers each tool with a canned call.
type compareEnv struct {
	home     string
	projects string
	srv      *httptest.Server

	mu   sync.Mutex
	reqs []map[string]any
}

func newCompareEnv(t *testing.T, sessions int) *compareEnv {
	t.Helper()
	e := &compareEnv{home: t.TempDir()}
	t.Setenv("HOME", e.home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(e.home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	e.projects = filepath.Join(e.home, ".claude", "projects")
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i := 0; i < sessions; i++ {
		dir := filepath.Join(e.projects, fmt.Sprintf("-Users-someone-proj%d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, fmt.Sprintf("sess-%d.jsonl", i))
		body := strings.Join([]string{
			userLine(fmt.Sprintf("invented task %d: rename the widget", i)),
			assistantLine("I'll rename it."),
			userLine("go ahead"),
			assistantLine(fmt.Sprintf("Renamed widget %d. Want me to run the tests?", i)),
		}, "\n") + "\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		at := base.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		e.mu.Lock()
		e.reqs = append(e.reqs, req)
		e.mu.Unlock()
		tools, _ := req["tools"].([]any)
		tool, _ := tools[0].(map[string]any)
		name, _ := tool["name"].(string)
		var input string
		switch name {
		case summarizeToolName:
			input = `{"topic":"renaming the widget","now":"waiting on a test run","tab":"widget rename"}`
		case headlineToolName:
			input = `{"text":"Renaming widgets across projects; all waiting on you."}`
		case suggestToolName:
			input = `{"text":"Run the tests"}`
		case webSuggestToolName:
			input = `{"replies":[{"label":"Run tests","text":"run the tests"}]}`
		}
		body, _ := json.Marshal(map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": req["model"], "stop_reason": "tool_use",
			"content": []any{map[string]any{"type": "tool_use", "id": "toolu_1", "name": name, "input": json.RawMessage(input)}},
			"usage":   map[string]any{"input_tokens": 1000, "output_tokens": 50},
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(e.srv.Close)
	t.Setenv("ANTHROPIC_API_KEY", "sk-test-not-a-key")
	t.Setenv("ANTHROPIC_BASE_URL", e.srv.URL)
	return e
}

func (e *compareEnv) requests() []map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]map[string]any(nil), e.reqs...)
}

func runCompare(t *testing.T, stdin string, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := runModelCompare(args, strings.NewReader(stdin), &out, &out)
	return code, out.String()
}

func TestModelCompareAsksBeforeSpending(t *testing.T) {
	e := newCompareEnv(t, 3)
	code, out := runCompare(t, "n\n")
	if code != 1 {
		t.Errorf("exit = %d, want 1 when the answer is no", code)
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("%d calls were made before a yes", n)
	}
	for _, want := range []string{
		"3 recent sessions",
		e.srv.URL,
		"claude-haiku-4-5", "claude-haiku-5-5",
		"20 calls",
		"at most $",
		"[y/N]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if files, _ := filepath.Glob(filepath.Join(e.home, ".claude", "claudemux", "model-compare-*")); len(files) != 0 {
		t.Errorf("a results file was written without a yes: %v", files)
	}
}

func TestModelCompareRunsBothModelsAndWritesAPrivateFile(t *testing.T) {
	e := newCompareEnv(t, 3)
	code, out := runCompare(t, "y\n")
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, out)
	}
	reqs := e.requests()
	if len(reqs) != 20 { // per model: 3 summaries, 3 + 3 replies, 1 headline
		t.Fatalf("%d calls, want 20", len(reqs))
	}
	perModel := map[any]int{}
	for _, r := range reqs {
		perModel[r["model"]]++
	}
	if perModel["claude-haiku-4-5"] != 10 || perModel["claude-haiku-5-5"] != 10 {
		t.Errorf("calls per model = %v", perModel)
	}
	m := regexp.MustCompile(`Results: (\S+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no results path printed:\n%s", out)
	}
	path := m[1]
	if !strings.HasPrefix(path, filepath.Join(e.home, ".claude", "claudemux")) {
		t.Errorf("results at %s, want under the state directory", path)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("results mode = %v, want 0600", st.Mode().Perm())
	}
	data, _ := os.ReadFile(path)
	text := string(data)
	for _, want := range []string{
		"renaming the widget", "Run the tests", "run the tests", "Renaming widgets across projects",
		"| claude-haiku-4-5 | summary |", "| claude-haiku-5-5 | phone replies |",
		"per busy hour",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("results lack %q", want)
		}
	}
	// 10 calls × (1000 in, 50 out): 4.5 is 10×(1000×$1 + 50×$5)/1e6.
	if !strings.Contains(text, "$0.0125") {
		t.Errorf("results lack the measured Haiku 4.5 cost $0.0125:\n%s", text)
	}
}

func TestModelCompareRefusesAPlanOverTheCap(t *testing.T) {
	e := newCompareEnv(t, 3)
	code, out := runCompare(t, "y\n", "--max-calls", "10")
	if code == 0 || !strings.Contains(out, "cap") {
		t.Errorf("exit = %d, output:\n%s\nwant a refusal naming the cap", code, out)
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("%d calls made over the cap", n)
	}
	if code, out := runCompare(t, "y\n", "--max-calls", "500"); code == 0 || !strings.Contains(out, "cap") {
		t.Errorf("a cap above the hard cap was accepted: %d\n%s", code, out)
	}
}

func TestModelCompareNeedsAKey(t *testing.T) {
	e := newCompareEnv(t, 2)
	t.Setenv("ANTHROPIC_API_KEY", "")
	code, out := runCompare(t, "y\n")
	if code == 0 || !strings.Contains(out, "ANTHROPIC_API_KEY") {
		t.Errorf("exit = %d, output:\n%s\nwant it to say no key was found", code, out)
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("%d calls made with no key", n)
	}
}

func TestModelCompareTakesTheMostRecentSessions(t *testing.T) {
	e := newCompareEnv(t, 5)
	code, out := runCompare(t, "y\n", "--sessions", "2")
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, out)
	}
	var sent strings.Builder
	for _, r := range e.requests() {
		b, _ := json.Marshal(r["messages"])
		sent.Write(b)
	}
	for _, want := range []string{"invented task 4", "invented task 3"} {
		if !strings.Contains(sent.String(), want) {
			t.Errorf("the newest sessions were not used: %q missing", want)
		}
	}
	if strings.Contains(sent.String(), "invented task 2") {
		t.Error("an older session was sent")
	}
}
