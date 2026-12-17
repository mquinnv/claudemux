package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
)

// The summary model: which model id a paid call goes to, and how the request
// is shaped for it. Four calls use it (summary.go, webheadline.go,
// remotesuggest.go, webremotesuggest.go), all through Summarizer.callTool.
//
// summary.model is either a family name (haiku, sonnet, opus) or a full id.
// A family name means the version this release was tested with
// (testedSummaryModels), not the newest: price and the parameters a model
// accepts change between versions, so moving up is a release's decision. The
// one exception is a shutdown. When the API answers that the tested version
// does not exist, the newest model of the same family takes its place (from
// GET /v1/models, which is free), remembered on disk for a day and shared by
// every head. A full id is used exactly as written and never replaced: when it
// is shut down, the head says so and names the fix.

// testedSummaryModels is the version each family name means in this release.
var testedSummaryModels = map[string]string{
	"haiku":  "claude-haiku-5-5",
	"sonnet": "claude-sonnet-5-5",
	"opus":   "claude-opus-5-5",
}

// summaryModelFamily returns the family a summary.model value names, or ""
// when it is a full id.
func summaryModelFamily(name string) string {
	f := strings.ToLower(strings.TrimSpace(name))
	if _, ok := testedSummaryModels[f]; ok {
		return f
	}
	return ""
}

// callKind is one of the four paid calls.
type callKind string

const (
	callSummary        callKind = "summary"
	callHeadline       callKind = "headline"
	callGlassesSuggest callKind = "glasses replies"
	callPhoneSuggest   callKind = "phone replies"
)

// callEffort is the effort each call asks of a model that takes one. All four
// are short, structured answers over text the prompt hands them (a topic line,
// a headline, a few replies), where more reasoning buys little and costs
// output tokens. Haiku 5.5 skips thinking anyway under a forced tool, so there
// effort only trims the answer; on a model that thinks (no forced tool) low
// keeps the thinking, and so the bill and the latency, small.
var callEffort = map[callKind]anthropic.OutputConfigEffort{
	callSummary:        anthropic.OutputConfigEffortLow,
	callHeadline:       anthropic.OutputConfigEffortLow,
	callGlassesSuggest: anthropic.OutputConfigEffortLow,
	callPhoneSuggest:   anthropic.OutputConfigEffortLow,
}

// thinkingHeadroom is added to max_tokens on a model that thinks before it
// answers: the thinking counts toward the cap, and a cap sized for the
// answer alone would end the turn at max_tokens before the tool call.
const thinkingHeadroom = 2048

// modelProfile is how a request to one model id is shaped.
type modelProfile struct {
	// forceTool sends tool_choice naming the tool. Off, the request uses auto
	// and the system prompt says to answer with the tool.
	forceTool bool
	// effort is sent when the model takes it (Haiku 4.5 rejects it).
	effort bool
	// thinks: thinking runs and counts toward max_tokens.
	thinks bool
}

// modelIDPattern splits claude-<family>-<major>[-<minor>][-<date>].
var modelIDPattern = regexp.MustCompile(`^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$`)

// modelVersion returns a model id's family and its version times ten (5.5 is
// 55, 6 is 60), or ok false for an id of another shape (claude-3-5-haiku-...,
// a gateway's own alias).
func modelVersion(id string) (family string, v int, ok bool) {
	m := modelIDPattern.FindStringSubmatch(strings.TrimSpace(id))
	if m == nil {
		return "", 0, false
	}
	major, _ := strconv.Atoi(m[2])
	minor := 0
	if m[3] != "" {
		minor, _ = strconv.Atoi(m[3])
	}
	return m[1], major*10 + minor, true
}

// profileFor returns the request shape for a model id.
//
//   - Haiku 5.5 accepts a forced tool and then skips thinking: forced, with
//     low effort.
//   - The 5.5 Sonnet and Opus, and every model numbered after 5.5 (which is
//     what a shutdown replacement will be), reject a forced tool: auto, low
//     effort, room to think.
//   - Everything else (Haiku 4.5 and older, ids of another shape) keeps the
//     request ondeck has always sent: a forced tool, no effort.
func profileFor(id string) modelProfile {
	family, v, ok := modelVersion(id)
	switch {
	case !ok || v < 55:
		return modelProfile{forceTool: true}
	case family == "haiku" && v == 55:
		return modelProfile{forceTool: true, effort: true}
	default:
		return modelProfile{effort: true, thinks: true}
	}
}

// toolCall is one paid call: a system prompt, one user message, and the one
// tool the answer must come back through.
type toolCall struct {
	kind      callKind
	maxTokens int64
	system    string
	tool      anthropic.ToolParam
	user      string
}

// Errors a call returns when the answer is not one to show. Neither is worth
// an immediate retry: the same input draws the same answer.
var (
	errModelRefused = errors.New("the model declined to answer (refusal)")
	errAnswerCutOff = errors.New("the answer was cut off at max_tokens")
)

// answerError is a call that was made, and billed, but whose answer is not
// one to show: refused, cut off, or without the tool call.
type answerError struct{ err error }

func (e *answerError) Error() string { return e.err.Error() }
func (e *answerError) Unwrap() error { return e.err }

// callRecord is what one call cost and how it ended, for an observer.
type callRecord struct {
	Kind    callKind
	Model   string
	Usage   anthropic.Usage
	Stop    anthropic.StopReason
	Latency time.Duration
	Err     error
}

// callTool sends c to the summary model and returns the call of c.tool, with
// the model resolved and the request shaped for it. A family name whose
// version the API no longer serves moves to the newest of its family and
// retries once; a full id does not move (modelGoneError).
func (s *Summarizer) callTool(ctx context.Context, c toolCall) (anthropic.ToolUseBlock, error) {
	family := summaryModelFamily(s.model)
	id := strings.TrimSpace(s.model)
	if family != "" {
		id = resolveSummaryModel(family)
	}
	tu, err := s.send(ctx, id, c)
	if err == nil || !modelNotFound(err, id) {
		return tu, err
	}
	if family == "" {
		return tu, &modelGoneError{model: id, cause: err}
	}
	next, lerr := replaceSummaryModel(ctx, s, family, id)
	if lerr != nil {
		return tu, &modelGoneError{model: id, family: family, lookup: lerr, cause: err}
	}
	return s.send(ctx, next, c)
}

func (s *Summarizer) send(ctx context.Context, id string, c toolCall) (anthropic.ToolUseBlock, error) {
	p := profileFor(id)
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(id),
		MaxTokens: c.maxTokens,
		System:    []anthropic.TextBlockParam{{Text: c.system}},
		Tools:     []anthropic.ToolUnionParam{{OfTool: &c.tool}},
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(c.user))},
	}
	if p.forceTool {
		params.ToolChoice = anthropic.ToolChoiceParamOfTool(c.tool.Name)
	} else {
		params.ToolChoice = anthropic.ToolChoiceUnionParam{OfAuto: &anthropic.ToolChoiceAutoParam{}}
		params.System[0].Text += "\n\nAnswer only by calling the " + c.tool.Name + " tool."
	}
	if p.effort {
		params.OutputConfig = anthropic.OutputConfigParam{Effort: callEffort[c.kind]}
	}
	if p.thinks {
		params.MaxTokens += thinkingHeadroom
	}
	start := time.Now()
	resp, err := s.client.Messages.New(ctx, params)
	rec := callRecord{Kind: c.kind, Model: id, Latency: time.Since(start), Err: err}
	if resp != nil {
		rec.Usage, rec.Stop = resp.Usage, resp.StopReason
	}
	tu, err := toolUseOf(resp, err, c.tool.Name)
	if rec.Err == nil {
		rec.Err = err
	}
	if s.observe != nil {
		s.observe(rec)
	}
	s.logFailure(rec)
	return tu, err
}

// logFailure writes a failed call to the warning log: which call, which model
// and why, never what was sent. A pane without a summary otherwise looks the
// same whatever the reason.
func (s *Summarizer) logFailure(rec callRecord) {
	failure := ""
	if rec.Err != nil {
		failure = fmt.Sprintf("%s call to %s failed: %v", rec.Kind, rec.Model, rec.Err)
	}
	s.failMu.Lock()
	repeat := failure == s.lastFailure
	s.lastFailure = failure
	s.failMu.Unlock()
	if failure == "" || repeat {
		return
	}
	warnLogf("%s (after %s, %d output tokens)", failure, rec.Latency.Round(time.Millisecond), rec.Usage.OutputTokens)
}

// toolUseOf checks how the answer ended before reading it, then finds the
// tool call by block type: a thinking or text block may come first.
func toolUseOf(resp *anthropic.Message, err error, name string) (anthropic.ToolUseBlock, error) {
	if err != nil {
		return anthropic.ToolUseBlock{}, err
	}
	switch resp.StopReason {
	case anthropic.StopReasonEndTurn, anthropic.StopReasonToolUse, anthropic.StopReasonStopSequence, "":
	case anthropic.StopReasonRefusal:
		return anthropic.ToolUseBlock{}, &answerError{errModelRefused}
	case anthropic.StopReasonMaxTokens:
		return anthropic.ToolUseBlock{}, &answerError{errAnswerCutOff}
	default:
		return anthropic.ToolUseBlock{}, &answerError{fmt.Errorf("stop reason %s", resp.StopReason)}
	}
	for _, block := range resp.Content {
		if tu, ok := block.AsAny().(anthropic.ToolUseBlock); ok && tu.Name == name {
			return tu, nil
		}
	}
	return anthropic.ToolUseBlock{}, &answerError{fmt.Errorf("no %s tool call in response", name)}
}

// modelNotFound reports the API's answer for a model it does not serve: a 404
// not_found_error whose message names the model. A 404 that names nothing (a
// gateway's missing route) is not one.
func modelNotFound(err error, id string) bool {
	var ae *anthropic.Error
	if !errors.As(err, &ae) || ae.StatusCode != 404 || ae.Type() != anthropic.ErrorTypeNotFoundError {
		return false
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(ae.RawJSON()), &body) != nil {
		return false
	}
	return regexp.MustCompile(`(^|[^a-z0-9-])` + regexp.QuoteMeta(id) + `($|[^a-z0-9-])`).MatchString(body.Error.Message)
}

// modelGoneError is a summary model the API no longer serves, with nothing
// to move to: a full id, or a family whose replacement could not be found.
type modelGoneError struct {
	model  string
	family string // set when summary.model is a family name
	lookup error  // why no replacement was found
	cause  error
}

func (e *modelGoneError) Error() string {
	if e.lookup != nil {
		return fmt.Sprintf("%s (no replacement: %v)", e.Notice(), e.lookup)
	}
	return e.Notice()
}

func (e *modelGoneError) Unwrap() error { return e.cause }

// Notice is the one line the head and the remote show.
func (e *modelGoneError) Notice() string {
	if e.family != "" {
		return fmt.Sprintf("summary model %s is no longer offered and no newer %s was found; retrying later", e.model, e.family)
	}
	return fmt.Sprintf("summary model %s is no longer offered; set summary.model: haiku in config.yml", e.model)
}

// summaryClientErrNotice is how many summary calls in a row must fail with a
// client error before the head says so: one can be a blip, two of the same
// kind are the setup.
const summaryClientErrNotice = 2

// summaryClientError reports whether err is the API refusing the request
// itself (a 4xx other than a rate limit or a timeout), with the notice to
// show for it. A gateway in front of the API (ANTHROPIC_BASE_URL) that does
// not serve the tested model answers this way, with an error of its own that
// modelNotFound cannot read as a shutdown, and summaries then never came
// with nothing to say why.
func summaryClientError(err error) (string, bool) {
	var ae *anthropic.Error
	if !errors.As(err, &ae) || ae.StatusCode < 400 || ae.StatusCode >= 500 ||
		ae.StatusCode == 408 || ae.StatusCode == 429 {
		return "", false
	}
	notice := fmt.Sprintf("summary calls are refused (HTTP %d", ae.StatusCode)
	if d := apiErrorDetail(ae.RawJSON()); d != "" {
		notice += ": " + d
	}
	return notice + "); check the API key, or set summary.model to a model your endpoint serves", true
}

// summaryModelRecord is a family's replacement, shared by every head.
type summaryModelRecord struct {
	// Tested is the version that was gone. A record only stands for the
	// release whose tested version it names.
	Tested string    `json:"tested"`
	Use    string    `json:"use,omitempty"`
	At     time.Time `json:"at,omitempty"`
	// LookupFailedAt is the last lookup that found nothing.
	LookupFailedAt time.Time `json:"lookup_failed_at,omitempty"`
}

const (
	// summaryModelRecordTTL is how long a replacement stands before the
	// tested version is tried again.
	summaryModelRecordTTL = 24 * time.Hour
	// summaryModelLookupRetry is the floor between failed lookups, across
	// every head.
	summaryModelLookupRetry = 10 * time.Minute
)

// summaryModelStorePathFn is where the replacements are kept; tests swap it.
var summaryModelStorePathFn = func() string {
	dir, err := claudemuxStateDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "summary-model.json")
}

// summaryModelNow is the clock the records are read and written against.
var summaryModelNow = time.Now

// summaryModelMu serializes this process's reads and writes of the store;
// heads in other processes may race a write, which is harmless: they write
// the same answer, and the file is replaced atomically.
var summaryModelMu sync.Mutex

func readSummaryModelStore() map[string]summaryModelRecord {
	out := map[string]summaryModelRecord{}
	path := summaryModelStorePathFn()
	if path == "" {
		return out
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(data, &out)
	return out
}

func writeSummaryModelStore(m map[string]summaryModelRecord) error {
	path := summaryModelStorePathFn()
	if path == "" {
		return errors.New("no state directory")
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicWrite(path, append(data, '\n'), 0o600)
}

// rememberSummaryModel stores a family's record.
func rememberSummaryModel(family string, rec summaryModelRecord) error {
	summaryModelMu.Lock()
	defer summaryModelMu.Unlock()
	m := readSummaryModelStore()
	m[family] = rec
	return writeSummaryModelStore(m)
}

// resolveSummaryModel is the id a family name means right now: a replacement
// remembered within the day for this release's tested version, else the
// tested version.
func resolveSummaryModel(family string) string {
	tested := testedSummaryModels[family]
	summaryModelMu.Lock()
	rec, ok := readSummaryModelStore()[family]
	summaryModelMu.Unlock()
	if ok && rec.Tested == tested && rec.Use != "" && summaryModelNow().Sub(rec.At) < summaryModelRecordTTL {
		return rec.Use
	}
	return tested
}

// replaceSummaryModel finds the newest model of family other than gone (and
// other than the tested version, which is gone too when a replacement is the
// one failing), remembers it, and returns it. A lookup that found nothing is
// not repeated, by any head, within summaryModelLookupRetry.
func replaceSummaryModel(ctx context.Context, s *Summarizer, family, gone string) (string, error) {
	tested := testedSummaryModels[family]
	now := summaryModelNow()
	summaryModelMu.Lock()
	rec := readSummaryModelStore()[family]
	summaryModelMu.Unlock()
	if rec.Tested == tested && !rec.LookupFailedAt.IsZero() && now.Sub(rec.LookupFailedAt) < summaryModelLookupRetry {
		return "", errors.New("the last lookup found nothing; not asking again yet")
	}
	id, err := newestOfFamily(ctx, s, family, map[string]bool{gone: true, tested: true})
	if err != nil {
		_ = rememberSummaryModel(family, summaryModelRecord{Tested: tested, LookupFailedAt: now})
		return "", err
	}
	if err := rememberSummaryModel(family, summaryModelRecord{Tested: tested, Use: id, At: now}); err != nil {
		teardownLogf("summary: remembering %s for %s: %v", id, family, err)
	}
	teardownLogf("summary: %s is gone; using %s, the newest %s", gone, id, family)
	return id, nil
}

// newestOfFamily lists the models the key can use and picks the newest whose
// id is a plain version of family, skipping the ids in skip.
func newestOfFamily(ctx context.Context, s *Summarizer, family string, skip map[string]bool) (string, error) {
	pager := s.client.Models.ListAutoPaging(ctx, anthropic.ModelListParams{Limit: anthropic.Int(1000)})
	var best anthropic.ModelInfo
	for pager.Next() {
		m := pager.Current()
		f, _, ok := modelVersion(m.ID)
		if !ok || f != family || skip[m.ID] {
			continue
		}
		if best.ID == "" || m.CreatedAt.After(best.CreatedAt) {
			best = m
		}
	}
	if err := pager.Err(); err != nil {
		return "", fmt.Errorf("listing models: %w", err)
	}
	if best.ID == "" {
		return "", fmt.Errorf("no other %s model is offered", family)
	}
	return best.ID, nil
}
