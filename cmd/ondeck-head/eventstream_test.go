package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// writeTranscriptLines writes lines, each newline-terminated, to a fresh
// transcript and returns its path.
func writeTranscriptLines(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.jsonl")
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendTranscript(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func userLine(text string) string {
	return fmt.Sprintf(`{"type":"user","timestamp":"2026-12-17T10:00:00Z","message":{"role":"user","content":%q}}`, text)
}

func assistantLine(text string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-17T10:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`, text)
}

// oversizedLine is one JSON record longer than the line cap.
func oversizedLine() string {
	return userLine(strings.Repeat("x", transcriptLineCap+1))
}

func userTexts(events []Event) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.UserText)
	}
	return out
}

// A line over the cap is skipped, never the end of reading: everything after
// it is seeded, and the offset sits at the end so Tail starts there.
func TestSeedFromEndSkipsAnOversizedLine(t *testing.T) {
	path := writeTranscriptLines(t, userLine("before"), oversizedLine(), assistantLine("after"))
	r := newEventReader(path)
	r.SeedFromEnd(10)
	ev, err := r.Seeded()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(userTexts(ev), ","); got != "before,after" {
		t.Errorf("seeded %q, want before,after", got)
	}
	st, _ := os.Stat(path)
	if r.offset != st.Size() {
		t.Errorf("offset = %d, want the end %d", r.offset, st.Size())
	}
	appendTranscript(t, path, userLine("next")+"\n")
	tail, _ := r.Tail()
	if got := strings.Join(userTexts(tail), ","); got != "next" {
		t.Errorf("tail %q, want next", got)
	}
}

// Tail skips an oversized line and keeps the lines after it, in the same
// read and in later ones.
func TestTailSkipsAnOversizedLine(t *testing.T) {
	path := writeTranscriptLines(t, userLine("seed"))
	r := newEventReader(path)
	r.SeedFromEnd(10)
	r.Seeded()
	appendTranscript(t, path, userLine("a")+"\n"+oversizedLine()+"\n"+userLine("b")+"\n")
	tail, err := r.Tail()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(userTexts(tail), ","); got != "a,b" {
		t.Errorf("tail %q, want a,b", got)
	}
	appendTranscript(t, path, userLine("c")+"\n")
	tail, _ = r.Tail()
	if got := strings.Join(userTexts(tail), ","); got != "c" {
		t.Errorf("second tail %q, want c", got)
	}
}

// An oversized line still being written is skipped once it completes, and
// what follows it is read.
func TestTailSkipsAnOversizedLineWrittenInParts(t *testing.T) {
	path := writeTranscriptLines(t, userLine("seed"))
	r := newEventReader(path)
	r.SeedFromEnd(10)
	r.Seeded()
	big := oversizedLine()
	appendTranscript(t, path, big[:len(big)-10])
	if tail, _ := r.Tail(); len(tail) != 0 {
		t.Errorf("a partial line produced %d events", len(tail))
	}
	appendTranscript(t, path, big[len(big)-10:]+"\n"+userLine("after")+"\n")
	tail, _ := r.Tail()
	if got := strings.Join(userTexts(tail), ","); got != "after" {
		t.Errorf("tail %q, want after", got)
	}
}

// The same when the seed itself ends inside an oversized partial line.
func TestSeedEndingInAnOversizedPartialLine(t *testing.T) {
	big := oversizedLine()
	path := writeTranscriptLines(t, userLine("seed"))
	appendTranscript(t, path, big[:len(big)-10])
	r := newEventReader(path)
	r.SeedFromEnd(10)
	ev, _ := r.Seeded()
	if got := strings.Join(userTexts(ev), ","); got != "seed" {
		t.Errorf("seeded %q, want seed", got)
	}
	appendTranscript(t, path, big[len(big)-10:]+"\n"+userLine("after")+"\n")
	tail, _ := r.Tail()
	if got := strings.Join(userTexts(tail), ","); got != "after" {
		t.Errorf("tail %q, want after", got)
	}
}

// A partial last line of normal size is picked up when it completes, in
// pieces across several tails.
func TestTailPicksUpALineCompletedInPieces(t *testing.T) {
	path := writeTranscriptLines(t, userLine("seed"))
	r := newEventReader(path)
	r.SeedFromEnd(10)
	r.Seeded()
	l := userLine("late")
	appendTranscript(t, path, l[:5])
	r.Tail()
	appendTranscript(t, path, l[5:12])
	r.Tail()
	appendTranscript(t, path, l[12:]+"\n")
	tail, _ := r.Tail()
	if got := strings.Join(userTexts(tail), ","); got != "late" {
		t.Errorf("tail %q, want late", got)
	}
}

// The streamed seed keeps exactly what the whole-file parse kept: the last
// maxEvents events, and the first prompt, first reply and PRs from the whole
// file, however far back they are.
func TestSeedFromEndMatchesAWholeFileParse(t *testing.T) {
	lines := []string{
		`{"type":"file-history-snapshot"}`,
		userLine("/clear"),
		assistantLine("cleared"),
		`{"type":"pr-link","prNumber":7,"prRepository":"o/r","prUrl":"https://github.com/o/r/pull/7"}`,
		userLine("the real first prompt"),
		`{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"sidechain"}]}}`,
		assistantLine("the first reply"),
		`not json at all`,
	}
	for i := 0; i < 40; i++ {
		lines = append(lines, userLine(fmt.Sprintf("p%d", i)), assistantLine(fmt.Sprintf("r%d", i)))
	}
	lines = append(lines, `{"type":"pr-link","prNumber":9,"prRepository":"o/r","prUrl":"https://github.com/o/r/pull/9"}`)
	path := writeTranscriptLines(t, lines...)

	var all []Event
	for _, l := range lines {
		if e, ok := parseEvent(l); ok {
			all = append(all, e)
		}
	}
	wantFirst := firstUserPrompt(all)
	wantReply := firstAssistantReply(all, wantFirst)
	wantPRs := addPRLinks(all, nil)
	wantTail := userTexts(all[len(all)-25:])

	r := newEventReader(path)
	r.SeedFromEnd(25)
	ev, _ := r.Seeded()
	if r.FirstPrompt() != wantFirst || r.FirstReply() != wantReply {
		t.Errorf("first prompt/reply = %q/%q, want %q/%q", r.FirstPrompt(), r.FirstReply(), wantFirst, wantReply)
	}
	if fmt.Sprint(r.PRs()) != fmt.Sprint(wantPRs) {
		t.Errorf("PRs = %v, want %v", r.PRs(), wantPRs)
	}
	if fmt.Sprint(userTexts(ev)) != fmt.Sprint(wantTail) {
		t.Errorf("ring = %v, want %v", userTexts(ev), wantTail)
	}
}

// Only slash commands: the first one stands, and nothing is its reply.
func TestSeedFromEndSlashOnlySession(t *testing.T) {
	path := writeTranscriptLines(t, userLine("/color red"), assistantLine("ok"), userLine("/clear"))
	r := newEventReader(path)
	r.SeedFromEnd(10)
	r.Seeded()
	if r.FirstPrompt() != "/color red" || r.FirstReply() != "" {
		t.Errorf("first prompt/reply = %q/%q, want /color red and none", r.FirstPrompt(), r.FirstReply())
	}
}

func TestTranscriptHasConversationPastAnOversizedLine(t *testing.T) {
	path := writeTranscriptLines(t, `{"type":"mode"}`, oversizedLine(), userLine("hi"))
	// The oversized line is itself a user record; make it not count by
	// replacing its type so only the line after it can answer.
	data, _ := os.ReadFile(path)
	data = []byte(strings.Replace(string(data), `"type":"user","timestamp":"2026-12-17T10:00:00Z","message":{"role":"user","content":"xxx`, `"type":"junk","timestamp":"2026-12-17T10:00:00Z","message":{"role":"user","content":"xxx`, 1))
	os.WriteFile(path, data, 0o600)
	if !transcriptHasConversation(path) {
		t.Error("the conversation after an oversized line was not seen")
	}
}

// A tail with nothing new allocates no read buffer: it runs every second in
// every head.
func TestQuietTailAllocatesNoBuffer(t *testing.T) {
	path := writeTranscriptLines(t, userLine("seed"))
	r := newEventReader(path)
	r.SeedFromEnd(10)
	r.Seeded()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := 0; i < 100; i++ {
		r.Tail()
	}
	runtime.ReadMemStats(&after)
	if per := (after.TotalAlloc - before.TotalAlloc) / 100; per > 8*1024 {
		t.Errorf("a quiet tail allocates %d bytes", per)
	}
}
