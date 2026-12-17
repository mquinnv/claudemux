package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/option"
)

// The summary model comparison: the same recent sessions through two models,
// with ondeck's own prompts and request shapes, for all four paid calls. It
// is not part of the shipped binary: only a build with the modelcompare tag
// can reach it (modelcompare_cmd.go), and scripts/compare-summary-models is
// how a person runs it. It spends money on their key, so it prints what it
// sends where and what it may cost, and asks first.

const (
	// compareHardCap is the most calls one run may make, whatever the flags.
	compareHardCap = 200
	// compareTimeout bounds one call; longer than the head's, since a slow
	// answer is a measurement here, not a stalled poll.
	compareTimeout = 60 * time.Second
	// compareHeadlineGroup is how many sessions one headline call covers.
	compareHeadlineGroup = 5
)

// comparePrices are dollars per million tokens, input and output, for prompts
// up to 100K tokens (every prompt here is far shorter). Checked 2026-12-17.
var comparePrices = map[string][2]float64{
	"claude-haiku-4-5": {1.00, 5.00},
	"claude-haiku-5-5": {0.10, 0.50},
}

// compareBusyHour is what one busy hour is taken to cost, in calls of each
// kind: one session working all hour (a summary at most every 20s, the
// default summary.min_interval), the status page open (a headline every 2m,
// the default web.headline_interval), and ten suggested-reply screens on each
// remote.
var compareBusyHour = map[callKind]int{
	callSummary:        180,
	callHeadline:       30,
	callGlassesSuggest: 10,
	callPhoneSuggest:   10,
}

var compareKinds = []callKind{callSummary, callHeadline, callGlassesSuggest, callPhoneSuggest}

// compareSession is what one transcript contributes.
type compareSession struct {
	name          string
	firstPrompt   string
	firstReply    string
	events        []Event
	lastAssistant string
	lastPrompt    string
}

// compareResult is one call's outcome.
type compareResult struct {
	rec  callRecord
	text string // the answer as ondeck would show it
}

func runModelCompare(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compare-models", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sessions := fs.Int("sessions", 20, "how many of the most recent sessions to use")
	modelsFlag := fs.String("models", "claude-haiku-4-5,claude-haiku-5-5", "the two models to compare, comma separated")
	projects := fs.String("projects", "", "Claude Code's projects directory (default: $CLAUDE_CONFIG_DIR/projects or ~/.claude/projects)")
	maxCalls := fs.Int("max-calls", compareHardCap, fmt.Sprintf("refuse a run that needs more calls than this (at most %d)", compareHardCap))
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *maxCalls > compareHardCap || *maxCalls < 1 {
		fmt.Fprintf(stderr, "--max-calls must be between 1 and the hard cap of %d\n", compareHardCap)
		return 2
	}
	models := strings.Split(*modelsFlag, ",")
	if len(models) != 2 {
		fmt.Fprintln(stderr, "--models takes exactly two models")
		return 2
	}
	for i, m := range models {
		models[i] = strings.TrimSpace(m)
		if _, ok := comparePrices[models[i]]; !ok {
			fmt.Fprintf(stderr, "no price known for %s; the comparison knows %s\n", models[i], strings.Join(sortedKeys(comparePrices), ", "))
			return 2
		}
	}

	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 1
	}
	opts := summarizerEnvOptions(cfg.Summary)
	if opts == nil {
		fmt.Fprintf(stderr, "No API key found: set ANTHROPIC_API_KEY, or put it in %s (summary.api_key_file), the way ondeck reads it.\n", cfg.Summary.APIKeyFile)
		return 1
	}
	baseURL := configValue(cfg.Summary.APIKeyFile, "ANTHROPIC_BASE_URL")
	if baseURL == "" {
		baseURL = "https://api.anthropic.com"
	}

	dir := *projects
	if dir == "" {
		dir = defaultProjectsDir()
	}
	picked, err := recentCompareSessions(dir, *sessions)
	if err != nil {
		fmt.Fprintf(stderr, "reading sessions in %s: %v\n", dir, err)
		return 1
	}
	if len(picked) == 0 {
		fmt.Fprintf(stderr, "no sessions with a prompt and a reply in %s\n", dir)
		return 1
	}

	perModel := 3*len(picked) + (len(picked)+compareHeadlineGroup-1)/compareHeadlineGroup
	total := 2 * perModel
	if total > *maxCalls {
		fmt.Fprintf(stderr, "this run needs %d calls, over the cap of %d; use --sessions to send fewer\n", total, *maxCalls)
		return 1
	}

	fmt.Fprintf(stdout, "This compares %s with %s on ondeck's summaries, status page headline and suggested replies.\n\n", models[0], models[1])
	fmt.Fprintf(stdout, "It sends parts of your %d recent sessions (the first prompt and reply, the last %d transcript events, the last reply) to %s/v1/messages, the API ondeck already uses with your key.\n", len(picked), summaryMaxEvents, strings.TrimRight(baseURL, "/"))
	fmt.Fprintf(stdout, "That is %d calls, %d to each model, at most $%.4f (every answer at its token cap; the real cost is lower).\n\n", total, perModel, estimateCompareCost(picked, models))
	fmt.Fprint(stdout, "Send them? [y/N] ")
	answer, _ := bufio.NewReader(stdin).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
		fmt.Fprintln(stdout, "Nothing sent.")
		return 1
	}

	results := map[string]map[callKind][]compareResult{}
	calls := 0
	for _, model := range models {
		results[model] = map[callKind][]compareResult{}
		mcfg := cfg.Summary
		mcfg.Enabled = true
		mcfg.Model = model
		s := newSummarizer(mcfg, append(append([]option.RequestOption{}, opts...), option.WithMaxRetries(0), option.WithRequestTimeout(compareTimeout))...)
		var last callRecord
		s.observe = func(r callRecord) { last = r }
		run := func(kind callKind, f func(ctx context.Context) (string, error)) {
			if calls >= *maxCalls {
				return
			}
			calls++
			last = callRecord{Kind: kind, Model: model}
			ctx, cancel := context.WithTimeout(context.Background(), compareTimeout)
			text, err := f(ctx)
			cancel()
			if err != nil && last.Err == nil {
				last.Err = err
			}
			results[model][kind] = append(results[model][kind], compareResult{rec: last, text: text})
			fmt.Fprintf(stdout, "\r%s: %d/%d", model, len(results[model][callSummary])+len(results[model][callHeadline])+len(results[model][callGlassesSuggest])+len(results[model][callPhoneSuggest]), perModel)
		}
		for _, cs := range picked {
			run(callSummary, func(ctx context.Context) (string, error) {
				out, err := s.Summarize(ctx, cs.firstPrompt, cs.firstReply, cs.events, "")
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("topic: %s\nnow: %s\ntab: %s", out.Topic, out.Now, out.Tab), nil
			})
			run(callGlassesSuggest, func(ctx context.Context) (string, error) {
				out, err := s.SuggestReplies(ctx, cs.lastAssistant)
				return strings.Join(out, "\n"), err
			})
			run(callPhoneSuggest, func(ctx context.Context) (string, error) {
				sess := swSession{Name: cs.name, State: "Idle", Prompt: cs.lastPrompt, Topic: truncateRunes(collapseWhitespace(cs.firstPrompt), 80), Context: -1}
				out, err := s.SuggestWebReplies(ctx, sess, compareScreen(cs.lastAssistant), nil)
				var lines []string
				for _, r := range out {
					if r.Key != "" {
						lines = append(lines, fmt.Sprintf("[%s] key %s", r.Label, r.Key))
					} else {
						lines = append(lines, fmt.Sprintf("[%s] %s", r.Label, r.Text))
					}
				}
				return strings.Join(lines, "\n"), err
			})
		}
		for _, group := range compareHeadlineGroups(picked) {
			run(callHeadline, func(ctx context.Context) (string, error) {
				return s.Headline(ctx, group)
			})
		}
		fmt.Fprintln(stdout)
	}

	report := compareReport(picked, models, results)
	path, err := writeCompareReport(report)
	if err != nil {
		fmt.Fprintf(stderr, "writing results: %v\n", err)
		fmt.Fprint(stdout, report)
		return 1
	}
	fmt.Fprint(stdout, compareTotals(models, results))
	fmt.Fprintf(stdout, "\nResults: %s\n(it holds text from your sessions; it is readable only by you)\n", path)
	return 0
}

// defaultProjectsDir is where Claude Code keeps transcripts for the login in
// use.
func defaultProjectsDir() string {
	if d := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); d != "" {
		return filepath.Join(d, "projects")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

// recentCompareSessions reads the n most recently written transcripts that
// have a prompt and a reply. Subagent transcripts (in subdirectories) are
// left out: only a project directory's own top-level .jsonl files are read.
func recentCompareSessions(dir string, n int) ([]compareSession, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	type file struct {
		path string
		mod  time.Time
	}
	var files []file
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			files = append(files, file{p, st.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	var out []compareSession
	for _, f := range files {
		if len(out) == n {
			break
		}
		r := newEventReader(f.path)
		r.SeedFromEnd(500)
		events, err := r.Seeded()
		if err != nil {
			continue
		}
		cs := compareSession{
			name:        fmt.Sprintf("s%02d", len(out)+1),
			firstPrompt: r.FirstPrompt(),
			firstReply:  r.FirstReply(),
			events:      events,
		}
		// The glasses remote's own reading of the last reply.
		cs.lastAssistant = lastAssistantText(f.path)
		for i := len(events) - 1; i >= 0; i-- {
			if e := events[i]; e.Type == "user" && e.UserText != "" {
				cs.lastPrompt = e.UserText
				break
			}
		}
		if cs.firstPrompt == "" || cs.lastAssistant == "" {
			continue
		}
		out = append(out, cs)
	}
	return out, nil
}

// compareScreen stands in for the bottom of a waiting session's terminal:
// the last reply, then an empty prompt box. The real phone remote sends the
// captured screen, which also has whatever else the reply printed.
func compareScreen(lastAssistant string) string {
	return "● " + lastAssistant + "\n\n────────────────\n> \n────────────────\n"
}

func compareHeadlineGroups(picked []compareSession) [][]swSession {
	var groups [][]swSession
	for i := 0; i < len(picked); i += compareHeadlineGroup {
		var g []swSession
		for _, cs := range picked[i:min(i+compareHeadlineGroup, len(picked))] {
			g = append(g, swSession{
				Name:    cs.name,
				State:   "Idle",
				Topic:   truncateRunes(collapseWhitespace(cs.firstPrompt), 80),
				Summary: truncateRunes(collapseWhitespace(cs.lastAssistant), 80),
			})
		}
		groups = append(groups, g)
	}
	return groups
}

// estimateCompareCost is the most the run can cost: input estimated at four
// characters a token (and 30% more for models numbered 5.5 and up, whose
// tokenizer counts the same text higher), every answer at its token cap.
func estimateCompareCost(picked []compareSession, models []string) float64 {
	var total float64
	for _, model := range models {
		price := comparePrices[model]
		_, v, _ := modelVersion(model)
		scale := 1.0
		if v >= 55 {
			scale = 1.3
		}
		p := profileFor(model)
		headroom := int64(0)
		if p.thinks {
			headroom = thinkingHeadroom
		}
		in := func(chars int) float64 { return float64(chars) / 4 * scale }
		const toolChars = 600
		for _, cs := range picked {
			sum := len(summarySystemPrompt) + len(condenseTranscript(cs.firstPrompt, cs.firstReply, cs.events, summaryMaxEvents)) + toolChars
			gl := len(suggestSystemPrompt) + len(cs.lastAssistant) + toolChars
			ph := len(webSuggestSystemPrompt) + len(compareScreen(cs.lastAssistant)) + len(cs.lastPrompt) + toolChars
			total += (in(sum)*price[0] + float64(summaryMaxTokens+headroom)*price[1]) / 1e6
			total += (in(gl)*price[0] + float64(suggestMaxTokens+headroom)*price[1]) / 1e6
			total += (in(ph)*price[0] + float64(webSuggestMaxTokens+headroom)*price[1]) / 1e6
		}
		for _, g := range compareHeadlineGroups(picked) {
			hl := len(headlineSystemPrompt) + len(buildHeadlinePrompt(g)) + toolChars
			total += (in(hl)*price[0] + float64(headlineMaxTokens+headroom)*price[1]) / 1e6
		}
	}
	return total
}

func callCost(model string, r callRecord) float64 {
	p := comparePrices[model]
	return (float64(r.Usage.InputTokens)*p[0] + float64(r.Usage.OutputTokens)*p[1]) / 1e6
}

func compareReport(picked []compareSession, models []string, results map[string]map[callKind][]compareResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Summary model comparison, %s\n\n", time.Now().Format("2006-01-02 15:04"))
	fmt.Fprintf(&b, "%s against %s, %d sessions. Prices per million tokens (input/output, prompts up to 100K tokens, checked 2026-12-17): ", models[0], models[1], len(picked))
	for i, m := range models {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s $%.2f/$%.2f", m, comparePrices[m][0], comparePrices[m][1])
	}
	b.WriteString(".\n\n")
	b.WriteString(compareTotals(models, results))
	b.WriteString("\n## Side by side\n")
	answer := func(model string, kind callKind, i int) string {
		rs := results[model][kind]
		if i >= len(rs) {
			return "(not run: call cap)"
		}
		r := rs[i]
		if r.rec.Err != nil {
			return "FAILED: " + r.rec.Err.Error()
		}
		return fmt.Sprintf("%s\n(%d in, %d out, %s, %dms)", r.text, r.rec.Usage.InputTokens, r.rec.Usage.OutputTokens, r.rec.Stop, r.rec.Latency.Milliseconds())
	}
	for i, cs := range picked {
		fmt.Fprintf(&b, "\n### %s: %s\n\n", cs.name, truncateRunes(collapseWhitespace(cs.firstPrompt), 100))
		for _, kind := range []callKind{callSummary, callGlassesSuggest, callPhoneSuggest} {
			fmt.Fprintf(&b, "**%s**\n\n", kind)
			for _, m := range models {
				fmt.Fprintf(&b, "%s:\n```\n%s\n```\n", m, answer(m, kind, i))
			}
		}
	}
	for i := range compareHeadlineGroups(picked) {
		fmt.Fprintf(&b, "\n### headline, sessions %d-%d\n\n", i*compareHeadlineGroup+1, min((i+1)*compareHeadlineGroup, len(picked)))
		for _, m := range models {
			fmt.Fprintf(&b, "%s:\n```\n%s\n```\n", m, answer(m, callHeadline, i))
		}
	}
	return b.String()
}

// compareTotals is the table of calls, failures, tokens, cost and latency per
// model and kind, and the cost of a busy hour on each model.
func compareTotals(models []string, results map[string]map[callKind][]compareResult) string {
	var b strings.Builder
	b.WriteString("| model | call | calls | failed | input tokens | output tokens | cost | mean latency | max latency |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for _, m := range models {
		var all []compareResult
		for _, kind := range compareKinds {
			all = append(all, results[m][kind]...)
		}
		for _, kind := range append(append([]callKind{}, compareKinds...), "all") {
			rs := results[m][kind]
			if kind == "all" {
				rs = all
			}
			var in, out int64
			var cost float64
			var failed int
			var sum, maxL time.Duration
			for _, r := range rs {
				in += r.rec.Usage.InputTokens
				out += r.rec.Usage.OutputTokens
				cost += callCost(m, r.rec)
				if r.rec.Err != nil {
					failed++
				}
				sum += r.rec.Latency
				maxL = max(maxL, r.rec.Latency)
			}
			mean := time.Duration(0)
			if len(rs) > 0 {
				mean = sum / time.Duration(len(rs))
			}
			fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | $%.4f | %dms | %dms |\n", m, kind, len(rs), failed, in, out, cost, mean.Milliseconds(), maxL.Milliseconds())
		}
	}
	b.WriteString("\nCost per busy hour (")
	for i, kind := range compareKinds {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%d %s", compareBusyHour[kind], kind)
	}
	b.WriteString(", at the measured mean cost of each call):\n\n")
	for _, m := range models {
		var hour float64
		for _, kind := range compareKinds {
			rs := results[m][kind]
			if len(rs) == 0 {
				continue
			}
			var cost float64
			for _, r := range rs {
				cost += callCost(m, r.rec)
			}
			hour += cost / float64(len(rs)) * float64(compareBusyHour[kind])
		}
		fmt.Fprintf(&b, "- %s: $%.4f per busy hour\n", m, hour)
	}
	return b.String()
}

// writeCompareReport writes the results, readable only by the user, to the
// state directory: outside any repository, since they hold session text.
func writeCompareReport(report string) (string, error) {
	dir, err := claudemuxStateDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "model-compare-"+time.Now().Format("20060102-150405")+".md")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := io.WriteString(f, report); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}

func sortedKeys[V any](m map[string]V) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
