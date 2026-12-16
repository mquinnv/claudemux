package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Raw tmux outputs as the switchboard's three -F formats produce them.
// An unset user option renders as an empty field.
const (
	swSessOut = "api\tIdle\t1754700000\t37\tfixing the build\trun the tests\tclaude-opus-4-7\tb34dff\t1\t\t🧵\t\n" +
		"web\tTool:AskUserQuestion\t1754700100\t82\tpicking a color\twhich hue?\tclaude-fable-5\t\t\t\txy\t\n" +
		"scratch\t\t\t\t\t\t\t\t\t\t\t\n" +
		"switchboard\t\t\t\t\t\t\t\t\t\t\t\n" +
		"plain\t\t\t\t\t\t\t\t\t\t\t\n"
	// web and the lobby run the head under its old name, as panes started
	// before the rename do: both names count.
	swPaneOut = "api\t%1\tondeck-head\tbuild fixes\n" +
		"api\t%2\tclaude\tbuild fixes\n" +
		"web\t%5\tclaudemux-head\tcolor picker\n" +
		"scratch\t%7\tondeck-head\t\n" +
		"switchboard\t%9\tclaudemux-head\tswitchboard\n" +
		"plain\t%11\tzsh\tplain\n"
	swClientOut = "/dev/ttys001\tswitchboard\n/dev/ttys002\tplain\n"
)

func TestBuildSwSnapshot(t *testing.T) {
	s := buildSwSnapshot(swSessOut, swPaneOut, swClientOut, "%9")
	if s.Lobby != "switchboard" {
		t.Errorf("Lobby = %q, want switchboard", s.Lobby)
	}
	// plain has no head pane; switchboard is the lobby: both excluded.
	if len(s.Sessions) != 3 {
		t.Fatalf("Sessions = %v, want api, web, scratch", s.Sessions)
	}
	api, ok := s.session("api")
	if !ok || api.State != "Idle" || !api.Since.Equal(time.Unix(1754700000, 0)) {
		t.Errorf("api = %+v, ok=%v", api, ok)
	}
	if api.Context != 37 || api.Topic != "build fixes" || api.Summary != "fixing the build" || api.Prompt != "run the tests" {
		t.Errorf("api info fields = %+v", api)
	}
	if api.Model != "claude-opus-4-7" {
		t.Errorf("api.Model = %q, want claude-opus-4-7", api.Model)
	}
	web, _ := s.session("web")
	if web.State != "Tool:AskUserQuestion" {
		t.Errorf("web.State = %q", web.State)
	}
	if !api.Deferred {
		t.Errorf("api.Deferred = %v, want true", api.Deferred)
	}
	if web.Deferred {
		t.Errorf("web.Deferred = %v, want false", web.Deferred)
	}
	scratch, _ := s.session("scratch")
	if scratch.State != "" || !scratch.Since.IsZero() {
		t.Errorf("unset options must parse to zero values, got %+v", scratch)
	}
	if scratch.Context != -1 {
		t.Errorf("unset context must parse to -1, got %d", scratch.Context)
	}
	if scratch.Topic != "" || scratch.Summary != "" || scratch.Prompt != "" || scratch.Model != "" {
		t.Errorf("unset info fields must be empty, got %+v", scratch)
	}
	if s.Clients["/dev/ttys001"] != "switchboard" || s.Clients["/dev/ttys002"] != "plain" {
		t.Errorf("Clients = %v", s.Clients)
	}
}

// A tmux session with no head pane stays out of Sessions but is named in
// Headless (sorted, lobby excluded), so the phone remote can tell a dead head
// from a session that ended.
func TestBuildSwSnapshotReportsHeadless(t *testing.T) {
	sessOut := swSessOut + "zeta\t\t\t\t\t\t\t\t\t\t\t\n"
	paneOut := swPaneOut + "zeta\t%13\tclaude\tz\n"
	s := buildSwSnapshot(sessOut, paneOut, swClientOut, "%9")
	if want := []string{"plain", "zeta"}; !slices.Equal(s.Headless, want) {
		t.Errorf("Headless = %v, want %v", s.Headless, want)
	}
	for _, name := range []string{"plain", "zeta"} {
		if _, ok := s.session(name); ok {
			t.Errorf("headless %s is listed in Sessions", name)
		}
	}
	if len(s.Sessions) != 3 {
		t.Errorf("Sessions = %v, want api, web, scratch", s.Sessions)
	}
	if slices.Contains(s.Headless, "switchboard") {
		t.Error("the lobby is reported as headless")
	}
}

// A session in the listing with no pane rows was killed between the
// list-sessions and list-panes calls (a successful remote End). It ended; it
// must not be reported as headless, nor listed in Sessions.
func TestBuildSwSnapshotPanelessSessionIsNotHeadless(t *testing.T) {
	sessOut := swSessOut + "gone\t\t\t\t\t\t\t\t\t\t\t\n"
	s := buildSwSnapshot(sessOut, swPaneOut, swClientOut, "%9")
	if slices.Contains(s.Headless, "gone") {
		t.Errorf("paneless session reported as headless: %v", s.Headless)
	}
	if _, ok := s.session("gone"); ok {
		t.Error("paneless session is listed in Sessions")
	}
	if want := []string{"plain"}; !slices.Equal(s.Headless, want) {
		t.Errorf("Headless = %v, want %v", s.Headless, want)
	}
}

// A session whose listing row fails the field-count check, but which still
// has panes (a head pane here), is listed as headless rather than dropped:
// dropped, a pending end on it would read as the session having ended.
func TestBuildSwSnapshotMalformedRowWithHeadIsHeadless(t *testing.T) {
	// 15 fields: the family triple half-present, which is malformed.
	sessOut := swSessOut + "odd" + strings.Repeat("\t", 14) + "\n"
	paneOut := swPaneOut + "odd\t%14\t" + headName + "\to\n"
	s := buildSwSnapshot(sessOut, paneOut, swClientOut, "%9")
	if _, ok := s.session("odd"); ok {
		t.Error("malformed row is listed in Sessions")
	}
	if !slices.Contains(s.Headless, "odd") {
		t.Errorf("Headless = %v, want odd listed", s.Headless)
	}
	// Without panes it ended, as for a readable row.
	s = buildSwSnapshot(sessOut, swPaneOut, swClientOut, "%9")
	if slices.Contains(s.Headless, "odd") {
		t.Errorf("paneless malformed row reported as headless: %v", s.Headless)
	}
	// The lobby's own row never is, malformed or not.
	s = buildSwSnapshot("switchboard"+strings.Repeat("\t", 14)+"\n", swPaneOut, swClientOut, "%9")
	if slices.Contains(s.Headless, "switchboard") {
		t.Error("malformed lobby row reported as headless")
	}
}

func TestBuildSwSnapshotUnknownSelfPane(t *testing.T) {
	s := buildSwSnapshot(swSessOut, swPaneOut, swClientOut, "%404")
	if s.Lobby != "" {
		t.Errorf("Lobby = %q, want empty for unknown pane", s.Lobby)
	}
	// Without a lobby to exclude, all four head-bearing sessions survive.
	if len(s.Sessions) != 4 {
		t.Errorf("Sessions = %v, want 4", s.Sessions)
	}
}

func TestBuildSwSnapshotMalformedLines(t *testing.T) {
	s := buildSwSnapshot("half\n\n", "junk\n", "alsojunk\n", "%9")
	if len(s.Sessions) != 0 || len(s.Clients) != 0 {
		t.Errorf("malformed lines must be skipped, got %+v", s)
	}
	// Old-format (3- and 6-field) session and pane lines must be skipped
	oldFmt := buildSwSnapshot("api\tIdle\t1754700000\n", "api\t%1\tclaudemux-head\n", "", "%9")
	if len(oldFmt.Sessions) != 0 {
		t.Errorf("old-format lines must be skipped, got %+v", oldFmt.Sessions)
	}
	sixField := buildSwSnapshot("api\tIdle\t1754700000\t37\tsum\tprompt\n", "api\t%1\tclaudemux-head\tt\n", "", "%9")
	if len(sixField.Sessions) != 0 {
		t.Errorf("pre-model 6-field lines must be skipped, got %+v", sixField.Sessions)
	}
	sevenField := buildSwSnapshot("api\tIdle\t1754700000\t37\tsum\tprompt\tm\n", "api\t%1\tclaudemux-head\tt\n", "", "%9")
	if len(sevenField.Sessions) != 0 {
		t.Errorf("pre-color 7-field lines must be skipped, got %+v", sevenField.Sessions)
	}
	eightField := buildSwSnapshot("api\tIdle\t1754700000\t37\tsum\tprompt\tm\tc\n", "api\t%1\tclaudemux-head\tt\n", "", "%9")
	if len(eightField.Sessions) != 0 {
		t.Errorf("pre-defer 8-field lines must be skipped, got %+v", eightField.Sessions)
	}
	elevenField := buildSwSnapshot("api\tIdle\t1754700000\t37\tsum\tprompt\tm\tc\t1\tr\te\n", "api\t%1\tclaudemux-head\tt\n", "", "%9")
	if len(elevenField.Sessions) != 0 {
		t.Errorf("pre-stay 11-field lines must be skipped, got %+v", elevenField.Sessions)
	}
	tenField := buildSwSnapshot("api\tIdle\t1754700000\t37\tsum\tprompt\tm\tc\t1\tr\n", "api\t%1\tclaudemux-head\tt\n", "", "%9")
	if len(tenField.Sessions) != 0 {
		t.Errorf("pre-emoji 10-field lines must be skipped, got %+v", tenField.Sessions)
	}
}

// Emoji parses from the eleventh field. It is a tmux user option, so anything
// at all can be in it: only a value validProjectEmoji accepts survives, the
// same guard isHex6 is for Color.
func TestBuildSwSnapshotParsesEmoji(t *testing.T) {
	s := buildSwSnapshot(swSessOut, swPaneOut, swClientOut, "%9")
	api, ok := s.session("api")
	if !ok || api.Emoji != "🧵" {
		t.Errorf("api.Emoji = %q, want 🧵", api.Emoji)
	}
	web, ok := s.session("web")
	if !ok || web.Emoji != "" {
		t.Errorf("web.Emoji = %q, want empty: %q is not one grapheme", web.Emoji, "xy")
	}
}

// The topic is the tmux window name, which the head leads with the project
// badge. The lobby already gives the badge its own column, so it comes off the
// front of the topic — otherwise every badged row shows it twice.
func TestBuildSwSnapshotStripsBadgeFromTopic(t *testing.T) {
	sessOut := "api\tIdle\t1754700000\t37\t\t\t\t\t\t\t🧵\t\n" +
		"web\tIdle\t1754700000\t37\t\t\t\t\t\t\t\t\n"
	paneOut := "api\t%1\tclaudemux-head\t🧵 build fixes\n" +
		"web\t%5\tclaudemux-head\t🧵 not my badge\n"
	s := buildSwSnapshot(sessOut, paneOut, "", "%9")
	if api, _ := s.session("api"); api.Topic != "build fixes" {
		t.Errorf("api.Topic = %q, want the badge stripped", api.Topic)
	}
	// Only the session's OWN badge is stripped: a topic that merely starts
	// with some emoji is left alone.
	if web, _ := s.session("web"); web.Topic != "🧵 not my badge" {
		t.Errorf("web.Topic = %q, want it untouched", web.Topic)
	}
}

// The lobby reads the published machine form, not a StateKind. Every value
// statePublishValue can emit maps back to the kind that emitted it, so the
// lobby and the head draw the same action with the same emoji.
func TestPublishedStateKindRoundTrips(t *testing.T) {
	kinds := []StateKind{
		StateIdle, StateThinking, StateTool, StateAwaiting, StateError,
		StateCompacting, StateBackground, StateAsking, StateWaiting, StateUnsure, StateBlocked,
	}
	for _, k := range kinds {
		v := statePublishValue(State{Kind: k, ToolName: "Bash", BgCount: 2})
		got, ok := publishedStateKind(v)
		if !ok || got != k {
			t.Errorf("publishedStateKind(%q) = %v, %v; want %v, true", v, got, ok, k)
		}
	}
}

// An open question arrives as the AskUserQuestion tool. isWaiting already
// treats it as Asking; the emoji does too, rather than drawing a wrench on a
// session that is waiting for you.
func TestPublishedStateKindAskUserQuestionIsAsking(t *testing.T) {
	if got, ok := publishedStateKind("Tool:AskUserQuestion"); !ok || got != StateAsking {
		t.Errorf("publishedStateKind(Tool:AskUserQuestion) = %v, %v; want StateAsking, true", got, ok)
	}
}

func TestPublishedStateKindRejectsUnknown(t *testing.T) {
	for _, v := range []string{"", "Sleeping", "tool:Bash", "Idle "} {
		if _, ok := publishedStateKind(v); ok {
			t.Errorf("publishedStateKind(%q) ok = true, want false", v)
		}
	}
}

// Deferred parses from the ninth field: "1" is deferred, anything else
// (empty, or any other value) is not.
func TestBuildSwSnapshotParsesDeferred(t *testing.T) {
	sessOut := "api\tIdle\t1754700000\t37\t\t\t\t\t1\t\t\t\n" +
		"web\tIdle\t1754700000\t37\t\t\t\t\t0\t\t\t\n" +
		"scratch\tIdle\t1754700000\t37\t\t\t\t\t\t\t\t\n"
	paneOut := "api\t%1\tclaudemux-head\tt\n" +
		"web\t%2\tclaudemux-head\tt\n" +
		"scratch\t%3\tclaudemux-head\tt\n"
	s := buildSwSnapshot(sessOut, paneOut, "", "")
	api, _ := s.session("api")
	if !api.Deferred {
		t.Errorf("api.Deferred = %v, want true", api.Deferred)
	}
	web, _ := s.session("web")
	if web.Deferred {
		t.Errorf("web.Deferred = %v, want false (value \"0\")", web.Deferred)
	}
	scratch, _ := s.session("scratch")
	if scratch.Deferred {
		t.Errorf("scratch.Deferred = %v, want false (unset)", scratch.Deferred)
	}
}

// The project color rides along as the eighth field. A session whose project
// declares no color publishes an empty one — the lobby renders those rows
// exactly as it did before there was a color at all.
func TestBuildSwSnapshotParsesColor(t *testing.T) {
	s := buildSwSnapshot(swSessOut, swPaneOut, swClientOut, "%9")
	api, ok := s.session("api")
	if !ok || api.Color != "b34dff" {
		t.Errorf("api.Color = %q, want b34dff", api.Color)
	}
	web, ok := s.session("web")
	if !ok || web.Color != "" {
		t.Errorf("web.Color = %q, want empty: its project declares no color", web.Color)
	}
}

// The preview needs the claude pane, not the head pane: swPaneOut gives api
// both, web only a head pane.
func TestBuildSwSnapshotRecordsClaudePane(t *testing.T) {
	s := buildSwSnapshot(swSessOut, swPaneOut, swClientOut, "%9")
	api, ok := s.session("api")
	if !ok || api.ClaudePane != "%2" {
		t.Errorf("api.ClaudePane = %q, want %%2", api.ClaudePane)
	}
	web, ok := s.session("web")
	if !ok || web.ClaudePane != "" {
		t.Errorf("web.ClaudePane = %q, want empty: it has no claude pane", web.ClaudePane)
	}
}

// HeadPane records the session's own ondeck-head pane, distinct from
// ClaudePane: the fleet-restart key needs it to know where to type R.
func TestBuildSwSnapshotRecordsHeadPane(t *testing.T) {
	s := buildSwSnapshot(swSessOut, swPaneOut, swClientOut, "%9")
	api, ok := s.session("api")
	if !ok || api.HeadPane != "%1" {
		t.Errorf("api.HeadPane = %q, want %%1", api.HeadPane)
	}
	web, ok := s.session("web")
	if !ok || web.HeadPane != "%5" {
		t.Errorf("web.HeadPane = %q, want %%5", web.HeadPane)
	}
	// plain has no ondeck-head pane at all: it must not surface as a
	// session, let alone with a stray HeadPane.
	if _, ok := s.session("plain"); ok {
		t.Error("plain has no head pane and must be excluded from Sessions")
	}
}

// "node" identifies claude only as a fallback. A session that has both a real
// claude pane and some other node process must preview claude, whatever order
// tmux lists them in.
func TestBuildSwSnapshotPrefersClaudeOverNode(t *testing.T) {
	paneOut := "api\t%1\tclaudemux-head\ttopic\n" +
		"api\t%2\tnode\ttopic\n" +
		"api\t%3\tclaude\ttopic\n" +
		"shim\t%4\tclaudemux-head\ttopic\n" +
		"shim\t%5\tnode\ttopic\n"
	sessOut := "api\tIdle\t1754700000\t37\t\t\t\t\t\t\t\t\n" +
		"shim\tIdle\t1754700000\t37\t\t\t\t\t\t\t\t\n"
	s := buildSwSnapshot(sessOut, paneOut, swClientOut, "")
	api, _ := s.session("api")
	if api.ClaudePane != "%3" {
		t.Errorf("api.ClaudePane = %q, want %%3: a real claude pane outranks node", api.ClaudePane)
	}
	shim, _ := s.session("shim")
	if shim.ClaudePane != "%5" {
		t.Errorf("shim.ClaudePane = %q, want %%5: node is the fallback", shim.ClaudePane)
	}
}

// Deferred sessions sort to the bottom of the fleet, so the rows the
// conductor can actually drive to stay together at the top. The order is
// stable within each group: tmux's list-sessions order is what the lobby has
// always shown, and deferring one session must move that row alone rather
// than reshuffle the fleet around it.
func TestBuildSwSnapshotSortsDeferredLast(t *testing.T) {
	sessOut := "api\tIdle\t1754700000\t37\t\t\t\t\t1\t\t\t\n" +
		"web\tIdle\t1754700000\t37\t\t\t\t\t0\t\t\t\n" +
		"scratch\tIdle\t1754700000\t37\t\t\t\t\t1\t\t\t\n" +
		"zeta\tIdle\t1754700000\t37\t\t\t\t\t\t\t\t\n"
	paneOut := "api\t%1\tclaudemux-head\tt\n" +
		"web\t%2\tclaudemux-head\tt\n" +
		"scratch\t%3\tclaudemux-head\tt\n" +
		"zeta\t%4\tclaudemux-head\tt\n"
	s := buildSwSnapshot(sessOut, paneOut, "", "")
	var got []string
	for _, sess := range s.Sessions {
		got = append(got, sess.Name)
	}
	want := []string{"web", "zeta", "api", "scratch"}
	if !slices.Equal(got, want) {
		t.Errorf("Sessions = %v, want %v", got, want)
	}
}

func TestIsWaiting(t *testing.T) {
	cases := map[string]bool{
		"Idle":                 true,
		"Tool:AskUserQuestion": true,
		"Thinking":             false,
		"Tool:Bash":            false,
		"Compacting":           false,
		"":                     false,
	}
	for state, want := range cases {
		if got := isWaiting(state); got != want {
			t.Errorf("isWaiting(%q) = %v, want %v", state, got, want)
		}
	}
}

// An unparseable row is warned about once per name and field count; the
// entry is keyed by name alone (one per session, however many counts it
// shows) and is dropped once the session's row parses again, so a later
// breakage is warned about afresh.
func TestBadSwRowWarnedOnceAndForgotten(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(warnLogDirEnv, dir)
	const name = "badrow-test"
	t.Cleanup(func() { badSwRowsLogged.Delete(name) })
	warnings := func() int {
		b, _ := os.ReadFile(filepath.Join(dir, warnLogName))
		return strings.Count(string(b), "unparseable session row for \""+name+"\"")
	}
	bad := swSessOut + name + "\tIdle\n" // 2 fields
	paneOut := swPaneOut + name + "\t%20\tclaudemux-head\tt\n"
	buildSwSnapshot(bad, paneOut, swClientOut, "%9")
	buildSwSnapshot(bad, paneOut, swClientOut, "%9")
	if n := warnings(); n != 1 {
		t.Fatalf("%d warnings for a repeated bad row, want 1", n)
	}
	buildSwSnapshot(swSessOut+name+"\tIdle\tx\n", paneOut, swClientOut, "%9") // 3 fields
	if n := warnings(); n != 2 {
		t.Fatalf("%d warnings after the field count changed, want 2", n)
	}
	if v, ok := badSwRowsLogged.Load(name); !ok || v != 3 {
		t.Errorf("entry = %v, %v; want the last count (3) under the name", v, ok)
	}
	good := swSessOut + name + "\t\t\t\t\t\t\t\t\t\t\t\n"
	buildSwSnapshot(good, paneOut, swClientOut, "%9")
	if _, ok := badSwRowsLogged.Load(name); ok {
		t.Error("entry kept after the row parsed again")
	}
	buildSwSnapshot(bad, paneOut, swClientOut, "%9")
	if n := warnings(); n != 3 {
		t.Errorf("%d warnings after the row broke again, want 3", n)
	}
}
