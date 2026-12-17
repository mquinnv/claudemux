package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// scriptedAPI is a fake Anthropic API that answers /v1/messages and
// /v1/models from scripts, and records every request.
type scriptedAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// messages answers one /v1/messages request; the request's model is passed.
	messages func(model string) (int, string)
	// models answers GET /v1/models; nil is a gateway without the endpoint.
	models func() (int, string)

	msgReqs   []map[string]any
	modelReqs int
}

func newScriptedAPI(t *testing.T) *scriptedAPI {
	t.Helper()
	a := &scriptedAPI{t: t}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("retry-after-ms", "1")
		a.mu.Lock()
		defer a.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
			raw, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(raw, &req)
			a.msgReqs = append(a.msgReqs, req)
			model, _ := req["model"].(string)
			status, body := 200, toolUseResponse("a topic", "doing a thing")
			if a.messages != nil {
				status, body = a.messages(model)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			a.modelReqs++
			if a.models == nil {
				w.WriteHeader(404)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"not_found_error","message":"Not Found"}}`)
				return
			}
			status, body := a.models()
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		default:
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"not_found_error","message":"no route"}}`)
		}
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *scriptedAPI) summarizer(model string) *Summarizer {
	cfg := defaultConfig().Summary
	cfg.Enabled = true
	cfg.Model = model
	return newSummarizer(cfg, option.WithBaseURL(a.srv.URL), option.WithAPIKey("x"))
}

func (a *scriptedAPI) requests() []map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]map[string]any(nil), a.msgReqs...)
}

func (a *scriptedAPI) modelCalls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.modelReqs
}

func (a *scriptedAPI) lastRequest() map[string]any {
	a.t.Helper()
	reqs := a.requests()
	if len(reqs) == 0 {
		a.t.Fatal("no /v1/messages request was made")
	}
	return reqs[len(reqs)-1]
}

// modelGoneBody is the API's answer for a model it no longer serves.
func modelGoneBody(model string) string {
	return fmt.Sprintf(`{"type":"error","error":{"type":"not_found_error","message":"model: %s"}}`, model)
}

// modelsList is a /v1/models page.
func modelsList(models ...[2]string) string {
	var data []map[string]any
	for _, m := range models {
		data = append(data, map[string]any{
			"id": m[0], "type": "model", "display_name": m[0], "created_at": m[1],
			"max_input_tokens": 1000000, "max_tokens": 128000, "capabilities": map[string]any{},
		})
	}
	b, _ := json.Marshal(map[string]any{"data": data, "has_more": false, "first_id": "", "last_id": ""})
	return string(b)
}

// useFallbackStore points the shared fallback record at a temp file.
func useFallbackStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state", "summary-model.json")
	old := summaryModelStorePathFn
	summaryModelStorePathFn = func() string { return path }
	t.Cleanup(func() { summaryModelStorePathFn = old })
	return path
}

func summarizeOnce(t *testing.T, s *Summarizer) (Summary, error) {
	t.Helper()
	return s.Summarize(context.Background(), "fix the chip", "", []Event{{Type: "user", UserText: "fix the chip"}}, "")
}

func TestDefaultSummaryModelIsTheHaikuFamily(t *testing.T) {
	if got := defaultConfig().Summary.Model; got != "haiku" {
		t.Errorf("default summary.model = %q, want %q", got, "haiku")
	}
}

func TestFamilyNameMeansTheTestedVersion(t *testing.T) {
	useFallbackStore(t)
	for family, want := range map[string]string{
		"haiku": "claude-haiku-5-5", "Haiku": "claude-haiku-5-5", " sonnet ": "claude-sonnet-5-5", "opus": "claude-opus-5-5",
	} {
		api := newScriptedAPI(t)
		if _, err := summarizeOnce(t, api.summarizer(family)); err != nil {
			t.Fatalf("%q: Summarize: %v", family, err)
		}
		if got := api.lastRequest()["model"]; got != want {
			t.Errorf("summary.model %q sent model %v, want %s", family, got, want)
		}
	}
}

func TestFullModelIDIsSentAsWritten(t *testing.T) {
	useFallbackStore(t)
	api := newScriptedAPI(t)
	if _, err := summarizeOnce(t, api.summarizer("claude-haiku-4-5")); err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	req := api.lastRequest()
	if req["model"] != "claude-haiku-4-5" {
		t.Errorf("model = %v, want claude-haiku-4-5 as written", req["model"])
	}
	// Haiku 4.5 rejects effort: parameters follow the model in use.
	if _, ok := req["output_config"]; ok {
		t.Errorf("claude-haiku-4-5 request carries output_config %v; that model rejects effort", req["output_config"])
	}
	if choice, _ := req["tool_choice"].(map[string]any); choice["type"] != "tool" {
		t.Errorf("tool_choice = %v, want the forced tool Haiku 4.5 has always had", req["tool_choice"])
	}
}

// Every paid call: the request shape Haiku 5.5 gets. A forced tool, which
// Haiku 5.5 accepts and which skips thinking; low effort; no sampling
// parameters, no thinking parameter, no prefill.
func TestHaiku55RequestShapeForEveryCallKind(t *testing.T) {
	useFallbackStore(t)
	api := newScriptedAPI(t)
	s := api.summarizer("haiku")
	ctx := context.Background()
	tools := map[string]string{}
	api.messages = func(string) (int, string) {
		return 200, toolUseResponse("a", "b")
	}
	if _, err := s.Summarize(ctx, "go", "", []Event{{Type: "user", UserText: "go"}}, ""); err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	tools["summary"] = summarizeToolName
	api.messages = func(string) (int, string) {
		return 200, toolUseResponseRaw(headlineToolName, json.RawMessage(`{"text":"shipping the fix"}`))
	}
	if _, err := s.Headline(ctx, []swSession{{Name: "a", State: "Idle"}}); err != nil {
		t.Fatalf("Headline: %v", err)
	}
	api.messages = func(string) (int, string) {
		return 200, toolUseResponseRaw(suggestToolName, json.RawMessage(`{"text":"run the tests"}`))
	}
	if _, err := s.SuggestReplies(ctx, "Done."); err != nil {
		t.Fatalf("SuggestReplies: %v", err)
	}
	api.messages = func(string) (int, string) {
		return 200, webSuggestResponse("tool_use", webSuggestToolName, suggestReplies(remoteSuggestion{Label: "x", Text: "do x"}))
	}
	if _, err := s.SuggestWebReplies(ctx, waitingSession("Idle"), "● Done.\n", nil); err != nil {
		t.Fatalf("SuggestWebReplies: %v", err)
	}
	reqs := api.requests()
	if len(reqs) != 4 {
		t.Fatalf("%d requests, want 4", len(reqs))
	}
	minCaps := []float64{260, 160, 260, 1600}
	for i, req := range reqs {
		if req["model"] != "claude-haiku-5-5" {
			t.Errorf("request %d: model = %v", i, req["model"])
		}
		if choice, _ := req["tool_choice"].(map[string]any); choice["type"] != "tool" {
			t.Errorf("request %d: tool_choice = %v, want forced", i, req["tool_choice"])
		}
		oc, _ := req["output_config"].(map[string]any)
		if oc["effort"] != "low" {
			t.Errorf("request %d: output_config = %v, want effort low", i, req["output_config"])
		}
		for _, k := range []string{"temperature", "top_p", "top_k", "thinking"} {
			if _, ok := req[k]; ok {
				t.Errorf("request %d sends %s", i, k)
			}
		}
		if mt, _ := req["max_tokens"].(float64); mt < minCaps[i] {
			t.Errorf("request %d: max_tokens = %v, want at least %v (the same text is ~30%% more tokens on 5.5)", i, mt, minCaps[i])
		}
		msgs, _ := req["messages"].([]any)
		if last, _ := msgs[len(msgs)-1].(map[string]any); last["role"] != "user" {
			t.Errorf("request %d ends with a %v turn: no prefill", i, last["role"])
		}
	}
}

// Models that reject a forced tool get auto, low effort, an instruction to
// answer with the tool, and room for thinking under max_tokens.
func TestModelsThatRejectAForcedToolGetAutoWithRoomToThink(t *testing.T) {
	useFallbackStore(t)
	for _, model := range []string{"opus", "sonnet", "claude-opus-5-5", "claude-haiku-6"} {
		api := newScriptedAPI(t)
		if _, err := summarizeOnce(t, api.summarizer(model)); err != nil {
			t.Fatalf("%s: Summarize: %v", model, err)
		}
		req := api.lastRequest()
		if choice, _ := req["tool_choice"].(map[string]any); choice["type"] != "auto" {
			t.Errorf("%s: tool_choice = %v, want auto", model, req["tool_choice"])
		}
		if oc, _ := req["output_config"].(map[string]any); oc["effort"] != "low" {
			t.Errorf("%s: output_config = %v, want effort low", model, req["output_config"])
		}
		if mt, _ := req["max_tokens"].(float64); mt < 260+2048 {
			t.Errorf("%s: max_tokens = %v, want room for thinking on top of the answer", model, mt)
		}
		sys, _ := json.Marshal(req["system"])
		if !strings.Contains(string(sys), "Answer only by calling the "+summarizeToolName+" tool") {
			t.Errorf("%s: system prompt does not say to answer with the tool: %s", model, sys)
		}
	}
}

func TestThinkingBlocksBeforeTheToolCallAreSkipped(t *testing.T) {
	useFallbackStore(t)
	api := newScriptedAPI(t)
	api.messages = func(string) (int, string) {
		input, _ := json.Marshal(map[string]string{"topic": "t", "now": "n", "tab": "tab"})
		body, _ := json.Marshal(map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "tool_use",
			"content": []any{
				map[string]any{"type": "thinking", "thinking": "", "signature": "sig"},
				map[string]any{"type": "text", "text": "I will call the tool."},
				map[string]any{"type": "tool_use", "id": "toolu_1", "name": summarizeToolName, "input": json.RawMessage(input)},
			},
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
		})
		return 200, string(body)
	}
	got, err := summarizeOnce(t, api.summarizer("opus"))
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if got.Topic != "t" || got.Now != "n" {
		t.Errorf("got %+v", got)
	}
}

func TestRefusalAndMaxTokensShowNothing(t *testing.T) {
	useFallbackStore(t)
	for _, tc := range []struct {
		stop string
		want error
	}{
		{"refusal", errModelRefused},
		{"max_tokens", errAnswerCutOff},
	} {
		api := newScriptedAPI(t)
		api.messages = func(string) (int, string) {
			body := strings.Replace(toolUseResponse("half a top", "half"), `"stop_reason":"tool_use"`, `"stop_reason":"`+tc.stop+`"`, 1)
			return 200, body
		}
		s := api.summarizer("haiku")
		if got, err := summarizeOnce(t, s); !errors.Is(err, tc.want) || got != (Summary{}) {
			t.Errorf("%s: Summarize = %+v, %v; want nothing and %v", tc.stop, got, err, tc.want)
		}
		if got, err := s.Headline(context.Background(), []swSession{{Name: "a"}}); !errors.Is(err, tc.want) || got != "" {
			t.Errorf("%s: Headline = %q, %v; want nothing and %v", tc.stop, got, err, tc.want)
		}
		if got, err := s.SuggestReplies(context.Background(), "Done."); !errors.Is(err, tc.want) || got != nil {
			t.Errorf("%s: SuggestReplies = %q, %v; want nothing and %v", tc.stop, got, err, tc.want)
		}
	}
}

// A refusal recurs on the same transcript, so it must not arm the retry.
func TestSummaryRefusalDoesNotArmTheRetry(t *testing.T) {
	m := model{summarizing: true}
	next, _ := m.Update(summaryMsg{gen: m.summaryGen, err: errModelRefused, at: time.Now()})
	if next.(model).summaryRetry {
		t.Error("a refusal armed the summary retry; it would bill a call every floor interval for the same refusal")
	}
}

func TestShutDownTestedModelMovesToTheNewestOfItsFamily(t *testing.T) {
	store := useFallbackStore(t)
	api := newScriptedAPI(t)
	api.messages = func(model string) (int, string) {
		if model == "claude-haiku-5-5" {
			return 404, modelGoneBody(model)
		}
		return 200, toolUseResponse("a", "b")
	}
	api.models = func() (int, string) {
		return 200, modelsList(
			[2]string{"claude-sonnet-9", "2027-09-01T00:00:00Z"}, // newer, other family: never
			[2]string{"claude-haiku-6", "2027-06-01T00:00:00Z"},
			[2]string{"claude-haiku-5-5", "2026-10-01T00:00:00Z"},
			[2]string{"claude-haiku-5-8", "2027-01-01T00:00:00Z"},
		)
	}
	if _, err := summarizeOnce(t, api.summarizer("haiku")); err != nil {
		t.Fatalf("Summarize after the shutdown: %v", err)
	}
	reqs := api.requests()
	if len(reqs) != 2 || reqs[1]["model"] != "claude-haiku-6" {
		var got []any
		for _, r := range reqs {
			got = append(got, r["model"])
		}
		t.Fatalf("models sent = %v, want [claude-haiku-5-5 claude-haiku-6]", got)
	}
	st, err := os.Stat(store)
	if err != nil {
		t.Fatalf("the replacement was not remembered on disk: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("store mode = %v, want 0600", st.Mode().Perm())
	}

	// Another head, same store: it goes straight to the replacement.
	other := newScriptedAPI(t)
	if _, err := summarizeOnce(t, other.summarizer("haiku")); err != nil {
		t.Fatalf("second head: %v", err)
	}
	if got := other.lastRequest()["model"]; got != "claude-haiku-6" || len(other.requests()) != 1 || other.modelCalls() != 0 {
		t.Errorf("second head sent %v in %d requests with %d model lookups; want claude-haiku-6 at once", got, len(other.requests()), other.modelCalls())
	}
}

func TestRememberedReplacementLastsADay(t *testing.T) {
	useFallbackStore(t)
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	old := summaryModelNow
	summaryModelNow = func() time.Time { return now }
	t.Cleanup(func() { summaryModelNow = old })
	if err := rememberSummaryModel("haiku", summaryModelRecord{Tested: "claude-haiku-5-5", Use: "claude-haiku-6", At: now}); err != nil {
		t.Fatal(err)
	}
	if got := resolveSummaryModel("haiku"); got != "claude-haiku-6" {
		t.Errorf("within the day: %q, want claude-haiku-6", got)
	}
	now = now.Add(25 * time.Hour)
	if got := resolveSummaryModel("haiku"); got != "claude-haiku-5-5" {
		t.Errorf("after a day: %q, want the tested claude-haiku-5-5 again", got)
	}
	// A record made for another release's tested version is not this one's.
	now = now.Add(-25 * time.Hour)
	if err := rememberSummaryModel("haiku", summaryModelRecord{Tested: "claude-haiku-4-5", Use: "claude-haiku-6", At: now}); err != nil {
		t.Fatal(err)
	}
	if got := resolveSummaryModel("haiku"); got != "claude-haiku-5-5" {
		t.Errorf("record for another tested version: %q, want claude-haiku-5-5", got)
	}
}

func TestOnlyAModelNotFoundAnswerLooksForAReplacement(t *testing.T) {
	useFallbackStore(t)
	for _, tc := range []struct {
		what   string
		status int
		body   string
	}{
		{"server error", 500, `{"type":"error","error":{"type":"api_error","message":"boom"}}`},
		{"bad request", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"model: claude-haiku-5-5 bad"}}`},
		{"auth", 401, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`},
		{"a 404 that names no model (gateway route)", 404, `{"type":"error","error":{"type":"not_found_error","message":"Not Found"}}`},
		{"a 404 naming another model", 404, modelGoneBody("claude-haiku-4-5")},
	} {
		api := newScriptedAPI(t)
		api.messages = func(string) (int, string) { return tc.status, tc.body }
		api.models = func() (int, string) { return 200, modelsList([2]string{"claude-haiku-6", "2027-06-01T00:00:00Z"}) }
		if _, err := summarizeOnce(t, api.summarizer("haiku")); err == nil {
			t.Errorf("%s: no error", tc.what)
		}
		if api.modelCalls() != 0 {
			t.Errorf("%s: looked up models %d times, want never", tc.what, api.modelCalls())
		}
		for _, r := range api.requests() {
			if r["model"] != "claude-haiku-5-5" {
				t.Errorf("%s: switched to %v", tc.what, r["model"])
			}
		}
	}
}

func TestPinnedModelShutDownGivesANoticeAndNeverSwitches(t *testing.T) {
	useFallbackStore(t)
	api := newScriptedAPI(t)
	api.messages = func(model string) (int, string) { return 404, modelGoneBody(model) }
	api.models = func() (int, string) { return 200, modelsList([2]string{"claude-haiku-6", "2027-06-01T00:00:00Z"}) }
	_, err := summarizeOnce(t, api.summarizer("claude-haiku-5-5"))
	var gone *modelGoneError
	if !errors.As(err, &gone) {
		t.Fatalf("err = %v, want a modelGoneError", err)
	}
	notice := gone.Notice()
	for _, want := range []string{"claude-haiku-5-5", "summary.model: haiku"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice %q lacks %q", notice, want)
		}
	}
	if api.modelCalls() != 0 || len(api.requests()) != 1 {
		t.Errorf("a pinned model looked up %d times and sent %d requests; want no switch", api.modelCalls(), len(api.requests()))
	}
}

func TestFailedLookupIsRetriedAtALimitedRate(t *testing.T) {
	useFallbackStore(t)
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	old := summaryModelNow
	summaryModelNow = func() time.Time { return now }
	t.Cleanup(func() { summaryModelNow = old })

	api := newScriptedAPI(t) // models nil: a gateway with no /v1/models
	api.messages = func(model string) (int, string) {
		if model == "claude-haiku-5-5" {
			return 404, modelGoneBody(model)
		}
		return 200, toolUseResponse("a", "b")
	}
	_, err := summarizeOnce(t, api.summarizer("haiku"))
	var gone *modelGoneError
	if !errors.As(err, &gone) || !strings.Contains(gone.Notice(), "claude-haiku-5-5") {
		t.Fatalf("err = %v, want a modelGoneError naming the model", err)
	}
	if api.modelCalls() != 1 {
		t.Fatalf("model lookups = %d, want 1", api.modelCalls())
	}
	// Another head, a minute later: no second lookup.
	now = now.Add(time.Minute)
	other := newScriptedAPI(t)
	other.messages = api.messages
	_, _ = summarizeOnce(t, other.summarizer("haiku"))
	if other.modelCalls() != 0 {
		t.Errorf("a lookup was retried after a minute by another head")
	}
	// After the retry interval it looks again, and finds one.
	now = now.Add(summaryModelLookupRetry)
	other.models = func() (int, string) { return 200, modelsList([2]string{"claude-haiku-6", "2027-06-01T00:00:00Z"}) }
	if _, err := summarizeOnce(t, other.summarizer("haiku")); err != nil {
		t.Fatalf("after the retry interval: %v", err)
	}
	if other.modelCalls() != 1 || other.lastRequest()["model"] != "claude-haiku-6" {
		t.Errorf("after the retry interval: %d lookups, model %v", other.modelCalls(), other.lastRequest()["model"])
	}
}

func TestNoReplacementInTheFamilyIsNotASwitch(t *testing.T) {
	useFallbackStore(t)
	api := newScriptedAPI(t)
	api.messages = func(model string) (int, string) { return 404, modelGoneBody(model) }
	api.models = func() (int, string) {
		return 200, modelsList([2]string{"claude-sonnet-9", "2027-09-01T00:00:00Z"}, [2]string{"claude-haiku-5-5", "2026-10-01T00:00:00Z"})
	}
	_, err := summarizeOnce(t, api.summarizer("haiku"))
	var gone *modelGoneError
	if !errors.As(err, &gone) {
		t.Fatalf("err = %v, want a modelGoneError", err)
	}
	for _, r := range api.requests() {
		if r["model"] != "claude-haiku-5-5" {
			t.Errorf("switched to %v", r["model"])
		}
	}
}

func TestPinnedModelNoticeShowsInTheHead(t *testing.T) {
	m := model{summarizing: true, firstPrompt: "fix it", lastPrompt: "go"}
	gone := &modelGoneError{model: "claude-haiku-5-5"}
	next, _ := m.Update(summaryMsg{gen: m.summaryGen, err: fmt.Errorf("x: %w", gone), at: time.Now()})
	_, _, label, text := next.(model).promptRows()
	if label != "note " || text != gone.Notice() {
		t.Errorf("bottom row = %q %q, want the notice", label, text)
	}
	// A summary that lands clears it.
	next, _ = next.(model).Update(summaryMsg{gen: m.summaryGen, summary: Summary{Topic: "t", Now: "n", Tab: "x"}, at: time.Now()})
	if next.(model).summaryNotice != "" {
		t.Error("notice outlived a successful summary")
	}
}

func TestPhoneSuggestionReasonForAShutDownModel(t *testing.T) {
	gone := &modelGoneError{model: "claude-haiku-5-5"}
	got := suggestReason(gone)
	if !strings.HasPrefix(got, suggestErrAPI+" 404") || !strings.Contains(got, "summary.model: haiku") {
		t.Errorf("reason = %q", got)
	}
	if suggestBackoff(got) != suggestConfigRetry {
		t.Errorf("backoff = %v, want the long config back-off", suggestBackoff(got))
	}
}

func TestContextBudgetKnowsHaiku55(t *testing.T) {
	if got := contextBudget("claude-haiku-5-5"); got != 1_000_000 {
		t.Errorf("contextBudget(claude-haiku-5-5) = %d, want 1M", got)
	}
}

func TestAConfigNamingHaiku45KeepsIt(t *testing.T) {
	writeConfig(t, "summary:\n  model: claude-haiku-4-5\n")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Summary.Model != "claude-haiku-4-5" {
		t.Errorf("summary.model = %q, want claude-haiku-4-5 kept", cfg.Summary.Model)
	}
}

// B4: a gateway that does not serve the tested model answers with its own
// 4xx (here a 400 that names nothing), which is not a shutdown, so nothing
// said why summaries never came. A second client error in a row puts a
// notice in the head; one alone (a blip) does not; a summary clears it.
func TestRepeatedClientErrorsShowANotice(t *testing.T) {
	useFallbackStore(t)
	api := newScriptedAPI(t)
	api.messages = func(string) (int, string) {
		return 400, `{"type":"error","error":{"type":"invalid_request_error","message":"unknown model on this gateway"}}`
	}
	_, err := summarizeOnce(t, api.summarizer("haiku"))
	if err == nil {
		t.Fatal("the gateway's 400 was not an error")
	}
	m := model{summarizing: true, firstPrompt: "fix it", lastPrompt: "go"}
	next, _ := m.Update(summaryMsg{gen: m.summaryGen, err: err, at: time.Now()})
	if n := next.(model).summaryNotice; n != "" {
		t.Errorf("one client error already shows %q", n)
	}
	next, _ = next.(model).Update(summaryMsg{gen: m.summaryGen, err: err, at: time.Now()})
	_, _, label, text := next.(model).promptRows()
	if label != "note " || !strings.Contains(text, "400") || !strings.Contains(text, "summary.model") ||
		!strings.Contains(text, "unknown model on this gateway") {
		t.Errorf("bottom row = %q %q, want a notice naming the 400 and summary.model", label, text)
	}
	// Rate limits and timeouts are not the user's to fix.
	m2 := model{summarizing: true}
	for i := 0; i < 3; i++ {
		m2v, _ := m2.Update(summaryMsg{gen: m2.summaryGen, err: &anthropic.Error{StatusCode: 429}, at: time.Now()})
		m2 = m2v.(model)
	}
	if m2.summaryNotice != "" {
		t.Errorf("429s show %q", m2.summaryNotice)
	}
	next, _ = next.(model).Update(summaryMsg{gen: m.summaryGen, summary: Summary{Topic: "t", Now: "n", Tab: "x"}, at: time.Now()})
	if next.(model).summaryNotice != "" {
		t.Error("notice outlived a successful summary")
	}
}

// A failed call leaves one line in the warning log, without what was sent: a
// pane with no summary is otherwise silent about why. A repeat adds nothing
// until an answer has come in between.
func TestFailedCallIsLoggedOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(warnLogDirEnv, dir)
	s := &Summarizer{}
	fail := callRecord{Kind: callSummary, Model: "claude-haiku-5-5", Err: errAnswerCutOff}
	ok := callRecord{Kind: callSummary, Model: "claude-haiku-5-5"}
	for _, r := range []callRecord{ok, fail, fail, ok, fail} {
		s.logFailure(r)
	}
	b, err := os.ReadFile(filepath.Join(dir, warnLogName))
	if err != nil {
		t.Fatal(err)
	}
	want := "summary call to claude-haiku-5-5 failed: " + errAnswerCutOff.Error()
	if n := strings.Count(string(b), want); n != 2 {
		t.Errorf("logged %d times, want 2:\n%s", n, b)
	}
}
