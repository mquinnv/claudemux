package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

const testRemoteToken = "0123456789abcdef-test"

// fakeRemoteTmux records every write and serves canned captures per pane.
type fakeRemoteTmux struct {
	mu      sync.Mutex
	screens map[string]string
	calls   []string
	// failCapture makes every capture fail; a pane with no screen fails too.
	failCapture bool
	// failType makes typeText fail.
	failType bool
	// failKeys names the keys whose press fails ("*" = every key).
	failKeys map[string]bool
	// failRun makes run (the defer toggle) fail.
	failRun bool
	// runErr, when set, is what run answers (a timeout, say).
	runErr error
	// typing, when set, receives once per typeText call, and the call then
	// blocks until release is closed: a write held mid-flight.
	typing  chan string
	release chan struct{}
	// captures lists the pane of every capture, in order (reads are not in
	// calls, which is writes only).
	captures []string
	// escapeScreen, when set, is what the pane shows after an Escape
	// (default: the empty prompt).
	escapeScreen string
	// insertScreen, when set, is what the pane shows after an "i" (vim
	// NORMAL -> INSERT); unset, the "i" changes nothing.
	insertScreen string
	// bspaceScreen, when set, is what the pane shows after a BSpace.
	bspaceScreen string
	// clearScreen, when set, is what the pane shows after a C-u (default:
	// the empty prompt). Set it to a draft to model a C-u that cleared
	// nothing (a multi-line draft, a mode the remote misread).
	clearScreen string
	// sgrCaptures, when set, makes a capture taken with escapes come back
	// with colour around every row, as tmux's -e does: a check that needs
	// plain text and asks for escapes then misses its dialog.
	sgrCaptures bool
	// events is every capture, write and settle sleep, in order ("capture
	// %1", "keys %1 Escape", "sleep 400ms", ...): calls stays writes only so
	// its many assertions are unaffected, and events checks the interleaving.
	events []string
}

// sleep stands in for webRemote.sleep: it records the pause, never waits.
func (f *fakeRemoteTmux) sleep(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "sleep "+d.String())
}

func (f *fakeRemoteTmux) eventLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeRemoteTmux) captured() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.captures...)
}

func (f *fakeRemoteTmux) capture(pane string, escapes bool, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.captures = append(f.captures, pane)
	f.events = append(f.events, "capture "+pane)
	if f.failCapture {
		return "", errors.New("tmux down")
	}
	s, ok := f.screens[pane]
	if !ok {
		return "", errors.New("no such pane")
	}
	if escapes && f.sgrCaptures {
		s = sgrRows(s)
	}
	return s, nil
}

// sgrRows wraps every row of screen in a colour, like a tmux -e capture.
func sgrRows(screen string) string {
	rows := strings.Split(screen, "\n")
	for i, row := range rows {
		rows[i] = "\x1b[38;5;246m" + row + "\x1b[0m"
	}
	return strings.Join(rows, "\n")
}

func (f *fakeRemoteTmux) typeText(pane, text string) error {
	f.mu.Lock()
	if f.failType {
		f.mu.Unlock()
		return errors.New("tmux down")
	}
	f.calls = append(f.calls, "type "+pane+" "+text)
	f.events = append(f.events, "type "+pane+" "+text)
	typing, release := f.typing, f.release
	f.mu.Unlock()
	if typing != nil {
		typing <- text
		<-release
	}
	return nil
}

func (f *fakeRemoteTmux) keys(pane string, keys ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range keys {
		if f.failKeys["*"] || f.failKeys[k] {
			return errors.New("tmux down")
		}
	}
	f.calls = append(f.calls, "keys "+pane+" "+strings.Join(keys, " "))
	f.events = append(f.events, "keys "+pane+" "+strings.Join(keys, " "))
	// An Esc closes a dialog: the fake shows the empty prompt behind it.
	if len(keys) == 1 && keys[0] == "Escape" {
		f.screens[pane] = idleScreen("")
		if f.escapeScreen != "" {
			f.screens[pane] = f.escapeScreen
		}
	}
	if len(keys) == 1 && keys[0] == "i" && f.insertScreen != "" {
		f.screens[pane] = f.insertScreen
	}
	if len(keys) == 1 && keys[0] == "BSpace" && f.bspaceScreen != "" {
		f.screens[pane] = f.bspaceScreen
	}
	if len(keys) == 1 && keys[0] == "C-u" {
		f.screens[pane] = idleScreen("")
		if f.clearScreen != "" {
			f.screens[pane] = f.clearScreen
		}
	}
	return nil
}

func (f *fakeRemoteTmux) run(args []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRun {
		return errors.New("tmux down")
	}
	if f.runErr != nil {
		return f.runErr
	}
	f.calls = append(f.calls, "run "+strings.Join(args, " "))
	f.events = append(f.events, "run "+strings.Join(args, " "))
	return nil
}

func (f *fakeRemoteTmux) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeRemoteTmux) set(fn func(f *fakeRemoteTmux)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// idleScreen is claude's idle input box with draft typed in it ("" = empty).
func idleScreen(draft string) string {
	rule := strings.Repeat("─", 30)
	return "● Done. Tests pass.\n\n" + rule + "\n❯ " + draft + "\n" + rule + "\n  ? for shortcuts\n"
}

func dialogScreen() string {
	return "Which database?\n❯ 1. postgres\n  2. sqlite\n  3. Type something.\n"
}

// fakeSuggester answers every call with out/err and counts the calls.
type fakeSuggester struct {
	mu    sync.Mutex
	calls int
	out   []remoteSuggestion
	err   error
}

func (f *fakeSuggester) SuggestWebReplies(_ context.Context, _ swSession, _ string, _ []string) ([]remoteSuggestion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.out, f.err
}

func (f *fakeSuggester) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// gatedSuggester holds each call until its episode's gate is closed, then
// answers with an item naming that episode's Since.
type gatedSuggester struct {
	mu      sync.Mutex
	gates   map[time.Time]chan struct{}
	started int
	done    int
}

func (g *gatedSuggester) gate(since time.Time) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gates[since] == nil {
		g.gates[since] = make(chan struct{})
	}
	return g.gates[since]
}

func (g *gatedSuggester) SuggestWebReplies(_ context.Context, sess swSession, _ string, _ []string) ([]remoteSuggestion, error) {
	g.mu.Lock()
	g.started++
	g.mu.Unlock()
	<-g.gate(sess.Since)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.done++
	tag := sess.Since.UTC().Format(time.RFC3339)
	return []remoteSuggestion{{Label: tag, Text: "reply for " + tag}}, nil
}

// begun is how many calls have reached the suggester (held or not).
func (g *gatedSuggester) begun() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.started
}

func (g *gatedSuggester) finished() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.done
}

// fakeClock is a settable now() safe to read from the suggest goroutines.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// waitFor polls cond until it holds, failing the test after ten seconds
// (generous, for a loaded -race run).
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// suggestEntryCount is how many sessions have a suggest entry. ensureSig makes
// the entry synchronously before any call starts, so zero entries proves no
// call was ever started.
func suggestEntryCount(c *remoteSuggestions) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

var rt0 = time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

func testFleet(sessions ...swSession) *webFleet {
	f := newWebFleet()
	f.publish(swSnapshot{Sessions: sessions}, RateLimits{}, false, nil, rt0)
	return f
}

func newTestRemote(t *testing.T, fleet *webFleet, gen remoteSuggester) (*webRemote, *fakeRemoteTmux, http.Handler) {
	t.Helper()
	return newTestRemoteWith(t, fleet, gen, testRemoteToken, nil)
}

func newTestRemoteWith(t *testing.T, fleet *webFleet, gen remoteSuggester, token string, tokenErr error) (*webRemote, *fakeRemoteTmux, http.Handler) {
	t.Helper()
	// newWebRemote reads claude's editor mode from $HOME or CLAUDE_CONFIG_DIR:
	// point HOME at an empty dir and clear CLAUDE_CONFIG_DIR so construction
	// never reads the developer's own settings. vimMode and vimAssumed are then
	// pinned to false below.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ft := &fakeRemoteTmux{screens: map[string]string{}}
	cfg := defaultConfig()
	r := newWebRemote(fleet, cfg, token, gen)
	r.tmux = ft
	r.vimMode = false
	r.vimAssumed = false
	r.vimFresh = func() bool { return true }
	r.sleep = ft.sleep
	r.transcript = nil
	h := webHandlerWith(fleet, webAllow{}, nil, func(mux *http.ServeMux) { r.register(mux, tokenErr) })
	return r, ft, h
}

// remoteDoRaw sends body as-is with a raw Authorization header ("" = none).
func remoteDoRaw(t *testing.T, h http.Handler, method, path, auth, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = "localhost:7474"
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func remoteDo(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	auth := ""
	if token != "" {
		auth = "Bearer " + token
	}
	return remoteDoRaw(t, h, method, path, auth, raw)
}

func remoteCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e remoteErrorBody
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	return e.Code
}

func decodeSessionView(t *testing.T, rec *httptest.ResponseRecorder) remoteSessionView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("session: got %d %s", rec.Code, rec.Body)
	}
	var v remoteSessionView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func idleSession() swSession {
	return swSession{Name: "a", State: "Idle", Since: rt0, ClaudePane: "%1", HeadPane: "%0", Context: -1}
}

// remoteRoute is one API call with a body that would succeed if authorized.
type remoteRoute struct {
	method, path string
	body         any
}

func remoteRoutes(s swSession) []remoteRoute {
	ep := webRemoteEpisode(s)
	return []remoteRoute{
		{"GET", "/api/remote/queue", nil},
		{"GET", "/api/remote/session?name=a", nil},
		{"POST", "/api/remote/send", remoteSendReq{Name: "a", Episode: ep, Text: "hello"}},
		{"POST", "/api/remote/key", remoteKeyReq{Name: "a", Episode: ep, Key: "1"}},
		{"POST", "/api/remote/defer", remoteDeferReq{Name: "a", On: true, Reason: "x"}},
		{"POST", "/api/remote/end", remoteEndReq{Name: "a", Force: true}},
	}
}

func routeBody(t *testing.T, rt remoteRoute) string {
	t.Helper()
	if rt.body == nil {
		return ""
	}
	b, err := json.Marshal(rt.body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWebRemoteRequiresToken(t *testing.T) {
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	for _, rt := range remoteRoutes(s) {
		for _, auth := range []string{
			"",
			"Bearer wrong-token-wrong-token",
			"Bearer " + testRemoteToken + "x",
			"Basic " + testRemoteToken,
			"bearer " + testRemoteToken,
			"Bearer ",
			testRemoteToken,
		} {
			rec := remoteDoRaw(t, h, rt.method, rt.path, auth, routeBody(t, rt))
			if rec.Code != http.StatusUnauthorized || remoteCode(t, rec) != "token" {
				t.Errorf("%s %s with %q: got %d %s, want 401 token", rt.method, rt.path, auth, rec.Code, rec.Body)
			}
		}
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("unauthorized requests reached tmux: %q", got)
	}
	if rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("right token: got %d %s", rec.Code, rec.Body)
	}
	// The page itself carries no data and loads without one.
	if rec := remoteDo(t, h, "GET", "/remote", "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ondeck remote") {
		t.Fatalf("page: got %d", rec.Code)
	}
}

// An empty configured token must never match an empty presented one.
func TestRemoteEmptyTokenNeverAuthorizes(t *testing.T) {
	s := idleSession()
	s.State = "Awaiting"
	_, ft, h := newTestRemoteWith(t, testFleet(s), nil, "", nil)
	ft.screens["%1"] = dialogScreen()
	for _, auth := range []string{"", "Bearer ", "Bearer    ", "Bearer \t"} {
		rec := remoteDoRaw(t, h, "POST", "/api/remote/key", auth, routeBody(t, remoteRoute{body: remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "1"}}))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("auth %q: got %d %s, want 401", auth, rec.Code, rec.Body)
		}
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("pressed keys with no token configured: %q", got)
	}
}

func TestRemoteStillTailnetOnly(t *testing.T) {
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	for _, rt := range remoteRoutes(s) {
		req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(routeBody(t, rt)))
		req.RemoteAddr = "203.0.113.9:4444"
		req.Header.Set("Authorization", "Bearer "+testRemoteToken)
		if rt.method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s off-tailnet with a good token: got %d, want 403", rt.method, rt.path, rec.Code)
		}
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("off-tailnet requests reached tmux: %q", got)
	}
}

func TestRemoteSetupErrorIsReported(t *testing.T) {
	s := idleSession()
	_, ft, h := newTestRemoteWith(t, testFleet(s), nil, "", errors.New("no token set"))
	ft.screens["%1"] = idleScreen("")
	for _, rt := range remoteRoutes(s) {
		rec := remoteDoRaw(t, h, rt.method, rt.path, "Bearer "+testRemoteToken, routeBody(t, rt))
		if rec.Code != http.StatusServiceUnavailable || remoteCode(t, rec) != "setup" {
			t.Errorf("%s %s: got %d %s, want 503 setup", rt.method, rt.path, rec.Code, rec.Body)
		}
		// A plain error has no public reason: the fallback says where the
		// details went.
		var e remoteErrorBody
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		if e.Message != remoteSetupFallback || !strings.Contains(e.Message, "ONDECK_TEARDOWN_LOG") {
			t.Errorf("%s %s: message %q, want the fallback naming ONDECK_TEARDOWN_LOG", rt.method, rt.path, e.Message)
		}
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("setup-error requests reached tmux: %q", got)
	}
}

func TestRemoteOffWithoutControl(t *testing.T) {
	h := webHandler(testFleet(), webAllow{}, nil)
	for _, p := range []string{"/remote", "/api/remote/queue"} {
		if rec := remoteDo(t, h, "GET", p, testRemoteToken, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s with control off: got %d, want 404", p, rec.Code)
		}
	}
}

func TestRemotePageHeaders(t *testing.T) {
	_, _, h := newTestRemote(t, testFleet(), nil)
	rec := remoteDo(t, h, "GET", "/remote", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	for k, want := range map[string]string{
		"Cache-Control":           "no-store",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": webContentSecurityPolicy,
		"Referrer-Policy":         "no-referrer",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	// The page holds the token and sends keystrokes: no other origin may
	// frame it (clickjacking), by CSP and, for older browsers, X-Frame-Options.
	if got := rec.Header().Get("X-Frame-Options"); got != webFrameOptions {
		t.Errorf("X-Frame-Options = %q, want %q", got, webFrameOptions)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("Content-Security-Policy = %q, want frame-ancestors 'none'", csp)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestRemotePostNeedsJSON(t *testing.T) {
	fleet := testFleet(swSession{Name: "a", State: "Idle", Since: rt0, ClaudePane: "%1", Context: -1})
	_, ft, h := newTestRemote(t, fleet, nil)
	req := httptest.NewRequest("POST", "/api/remote/send", strings.NewReader(`{"name":"a","text":"hi"}`))
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = "localhost"
	req.Header.Set("Authorization", "Bearer "+testRemoteToken)
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("got %d", rec.Code)
	}
	if len(ft.log()) != 0 {
		t.Fatalf("typed anyway: %q", ft.log())
	}
}

func TestRemoteQueueOrderMatchesConductor(t *testing.T) {
	fleet := testFleet(
		swSession{Name: "busy", State: "Thinking", Since: rt0, Context: -1},
		swSession{Name: "newer", State: "Idle", Since: rt0.Add(time.Minute), Context: -1},
		swSession{Name: "older", State: "Asking", Since: rt0, Context: -1},
		swSession{Name: "parked", State: "Idle", Since: rt0.Add(-time.Hour), Deferred: true, Context: -1},
		swSession{Name: "closing", State: "Idle", Since: rt0.Add(2 * time.Minute), Closing: "ready", Context: -1},
	)
	_, _, h := newTestRemote(t, fleet, nil)
	rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
	var v remoteQueueView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	want := []string{"closing", "older", "newer"}
	if !reflect.DeepEqual(v.Queue, want) {
		t.Fatalf("queue = %v, want %v", v.Queue, want)
	}
	if len(v.Sessions) != 5 {
		t.Fatalf("sessions = %d, want all 5", len(v.Sessions))
	}
	if !reflect.DeepEqual(v.Replies, defaultWebReplies) {
		t.Fatalf("replies = %v", v.Replies)
	}
	for _, s := range v.Sessions {
		if s.Name == "older" && (!s.Dialog || s.Queue != 2) {
			t.Errorf("older: dialog=%v queue=%d", s.Dialog, s.Queue)
		}
	}
}

func TestRemoteSeesPrivacyHiddenSessions(t *testing.T) {
	f := newWebFleet()
	f.privacy = &webPrivacy{orgs: map[string]bool{"me": true}, hidden: map[string]bool{}, cache: map[string]webVisEntry{}, kick: make(chan struct{}, 1)}
	// Nothing resolved yet, so the privacy filter fails closed and hides
	// everything from the status page...
	f.publish(swSnapshot{Sessions: []swSession{{Name: "secret", State: "Idle", Since: rt0, ClaudePane: "%1", Context: -1}}}, RateLimits{}, false, nil, rt0)
	if n := len(f.view().Sessions); n != 0 {
		t.Fatalf("status page shows %d sessions, want 0", n)
	}
	// ...but the owner's remote still sees it, through its own API.
	_, _, h := newTestRemote(t, f, nil)
	rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
	var v remoteQueueView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sessions) != 1 || v.Sessions[0].Name != "secret" || !reflect.DeepEqual(v.Queue, []string{"secret"}) {
		t.Fatalf("remote queue = %+v, want the hidden session", v)
	}
}

func TestRemoteSendTypesThenSubmits(t *testing.T) {
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "run the tests\n"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	want := []string{"type %1 run the tests", "keys %1 Enter"}
	if got := ft.log(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestRemoteSendMultiLineAndSemicolon(t *testing.T) {
	s := idleSession()
	for _, tc := range []struct{ in, typed string }{
		// CRLF from a phone keyboard becomes LF, trailing newlines go, and
		// the message is typed in ONE call (a paste), submitted once.
		{"line1\r\nline2\n\n", "line1\nline2"},
		// A trailing ';' reaches typeText unchanged. This runs against the
		// fake tmux, so it says nothing about tmux's own ';' separator: the
		// real-tmux check is TestExecRemoteTmuxTypeTextSingleLine.
		{"ls;", "ls;"},
		{"a\tb", "a\tb"},
	} {
		_, ft, h := newTestRemote(t, testFleet(s), nil)
		ft.screens["%1"] = idleScreen("")
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: tc.in})
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: got %d %s", tc.in, rec.Code, rec.Body)
		}
		want := []string{"type %1 " + tc.typed, "keys %1 Enter"}
		if got := ft.log(); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: calls = %q, want %q", tc.in, got, want)
		}
	}
}

func TestRemoteSendBodyValidation(t *testing.T) {
	s := idleSession()
	ep := webRemoteEpisode(s)
	sendJSON := func(text string) string {
		b, _ := json.Marshal(remoteSendReq{Name: "a", Episode: ep, Text: text})
		return string(b)
	}
	for _, tc := range []struct {
		what, body, code string
	}{
		{"whitespace only", sendJSON("  \n\t \n"), "empty"},
		{"over the rune cap", sendJSON(strings.Repeat("é", remoteTextMaxRunes+1)), "long"},
		{"unknown field", `{"name":"a","episode":"` + ep + `","text":"hi","submit":true}`, "body"},
		{"not JSON", `name=a`, "body"},
		{"over the body cap", sendJSON(strings.Repeat("a", webRemoteBodyMax+1)), "body"},
		{"escape sequence", sendJSON("hi\x1b[2Jthere"), "control"},
		{"bell", sendJSON("ding\x07"), "control"},
		{"lone CR", sendJSON("one\rtwo"), "control"},
		{"DEL", sendJSON("a\x7fb"), "control"},
		{"C1 control", sendJSON("a\u0085b"), "control"},
		{"C1 CSI", sendJSON("a\u009b2Jb"), "control"},
	} {
		_, ft, h := newTestRemote(t, testFleet(s), nil)
		ft.screens["%1"] = idleScreen("")
		rec := remoteDoRaw(t, h, "POST", "/api/remote/send", "Bearer "+testRemoteToken, tc.body)
		if rec.Code != http.StatusBadRequest || remoteCode(t, rec) != tc.code {
			t.Errorf("%s: got %d %s, want 400 %s", tc.what, rec.Code, rec.Body, tc.code)
		}
		if got := ft.log(); len(got) != 0 {
			t.Errorf("%s: typed anyway: %q", tc.what, got)
		}
	}

	// Exactly at the cap, in multi-byte runes, is accepted whole.
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	full := strings.Repeat("é", remoteTextMaxRunes)
	rec := remoteDoRaw(t, h, "POST", "/api/remote/send", "Bearer "+testRemoteToken, sendJSON(full))
	if rec.Code != http.StatusOK {
		t.Fatalf("at the cap: got %d %s", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 2 || got[0] != "type %1 "+full {
		t.Fatalf("at the cap: calls = %d entries", len(got))
	}
}

func TestRemoteSendRefusesToTypeOverADraft(t *testing.T) {
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("half a thought")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "continue"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "draft" {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if len(ft.log()) != 0 {
		t.Fatalf("typed anyway: %q", ft.log())
	}
	rec = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "continue", Replace: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("replace: got %d %s", rec.Code, rec.Body)
	}
	want := []string{"keys %1 C-u", "type %1 continue", "keys %1 Enter"}
	if got := ft.log(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestRemoteSendIntoDialog(t *testing.T) {
	s := idleSession()
	s.State = "Asking"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = dialogScreen()
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "use postgres"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "dialog" {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "use postgres", Escape: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("escape: got %d %s", rec.Code, rec.Body)
	}
	want := []string{"keys %1 Escape", "type %1 use postgres", "keys %1 Enter"}
	if got := ft.log(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	// The pauses sit where they matter: after the Esc (so the capture sees
	// the prompt, not the closing dialog) and between typing and Enter.
	// The refused first send captured nothing, so the log starts at the
	// read that checks for the account dialog before the Esc.
	order := []string{
		"capture %1",
		"keys %1 Escape",
		"sleep " + remoteEscapeSettle.String(),
		"capture %1",
		"type %1 use postgres",
		"sleep " + teardownKeyDelay.String(),
		"keys %1 Enter",
	}
	if got := ft.eventLog(); !reflect.DeepEqual(got, order) {
		t.Fatalf("events = %q, want %q", got, order)
	}
}

func TestRemoteSendTmuxFailures(t *testing.T) {
	for _, tc := range []struct {
		what   string
		state  string
		screen string
		req    remoteSendReq
		break_ func(f *fakeRemoteTmux)
		code   string
		msg    string // a substring the message must hold ("" = unchecked)
		calls  []string
	}{
		{
			what: "capture fails", state: "Idle", screen: idleScreen(""),
			req:    remoteSendReq{Text: "go"},
			break_: func(f *fakeRemoteTmux) { f.failCapture = true },
			code:   "tmux", calls: nil,
		},
		{
			// typeText may have written some of the text before it failed.
			what: "type fails on an empty prompt", state: "Idle", screen: idleScreen(""),
			req:    remoteSendReq{Text: "go"},
			break_: func(f *fakeRemoteTmux) { f.failType = true },
			// The tmux error is in the message, not only in the log.
			code: "partial", msg: "tmux down", calls: nil,
		},
		{
			what: "type fails after the draft was cleared", state: "Idle", screen: idleScreen("draft"),
			req:    remoteSendReq{Text: "go", Replace: true},
			break_: func(f *fakeRemoteTmux) { f.failType = true },
			code:   "partial", calls: []string{"keys %1 C-u"},
		},
		{
			what: "C-u fails", state: "Idle", screen: idleScreen("draft"),
			req:    remoteSendReq{Text: "go", Replace: true},
			break_: func(f *fakeRemoteTmux) { f.failKeys = map[string]bool{"C-u": true} },
			code:   "tmux", calls: nil,
		},
		{
			what: "Enter fails after typing", state: "Idle", screen: idleScreen(""),
			req:    remoteSendReq{Text: "go"},
			break_: func(f *fakeRemoteTmux) { f.failKeys = map[string]bool{"Enter": true} },
			code:   "partial", calls: []string{"type %1 go"},
		},
		{
			what: "Escape fails", state: "Asking", screen: dialogScreen(),
			req:    remoteSendReq{Text: "go", Escape: true},
			break_: func(f *fakeRemoteTmux) { f.failKeys = map[string]bool{"Escape": true} },
			code:   "tmux", calls: nil,
		},
		{
			what: "type fails after the dialog was dismissed", state: "Asking", screen: dialogScreen(),
			req:    remoteSendReq{Text: "go", Escape: true},
			break_: func(f *fakeRemoteTmux) { f.failType = true },
			code:   "partial", calls: []string{"keys %1 Escape"},
		},
		{
			// The read before the Esc fails, so nothing is pressed. The
			// failure after the Esc is TestRemoteSendCaptureFailsAfterDismiss.
			what: "capture fails before the dialog is dismissed", state: "Asking", screen: dialogScreen(),
			req:    remoteSendReq{Text: "go", Escape: true},
			break_: func(f *fakeRemoteTmux) { f.failCapture = true },
			code:   "tmux", calls: nil,
		},
	} {
		s := idleSession()
		s.State = tc.state
		_, ft, h := newTestRemote(t, testFleet(s), nil)
		ft.screens["%1"] = tc.screen
		ft.set(tc.break_)
		tc.req.Name, tc.req.Episode = "a", webRemoteEpisode(s)
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken, tc.req)
		if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != tc.code {
			t.Errorf("%s: got %d %s, want 502 %s", tc.what, rec.Code, rec.Body, tc.code)
		}
		if tc.msg != "" {
			var e remoteErrorBody
			_ = json.Unmarshal(rec.Body.Bytes(), &e)
			if !strings.Contains(e.Message, tc.msg) {
				t.Errorf("%s: message %q does not contain %q", tc.what, e.Message, tc.msg)
			}
		}
		if got := ft.log(); !reflect.DeepEqual(got, tc.calls) {
			t.Errorf("%s: calls = %q, want %q (never Enter after a failure)", tc.what, got, tc.calls)
		}
	}
}

func TestRemoteKeyTmuxFailure(t *testing.T) {
	s := idleSession()
	s.State = "Awaiting"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = dialogScreen()
	ft.set(func(f *fakeRemoteTmux) { f.failKeys = map[string]bool{"*": true} })
	rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2"})
	if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "tmux" {
		t.Fatalf("got %d %s, want 502 tmux", rec.Code, rec.Body)
	}
}

// Two sends at once must not interleave keystrokes: the second waits for the
// first's Enter before it captures or types anything. The lock is global, so
// it holds across sessions too (the second send here is to another session,
// since a second answer to the same episode is refused as "moved").
func TestRemoteWritesAreSerialized(t *testing.T) {
	a := idleSession()
	b := swSession{Name: "b", State: "Idle", Since: rt0, ClaudePane: "%2", Context: -1}
	r, ft, h := newTestRemote(t, testFleet(a, b), nil)
	ft.screens["%1"] = idleScreen("")
	ft.screens["%2"] = idleScreen("")
	typing, release := make(chan string, 2), make(chan struct{})
	ft.set(func(f *fakeRemoteTmux) { f.typing, f.release = typing, release })

	var wg sync.WaitGroup
	codes := make([]int, 2)
	send := func(i int, s swSession, text string) {
		defer wg.Done()
		codes[i] = remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: s.Name, Episode: webRemoteEpisode(s), Text: text}).Code
	}
	wg.Add(1)
	go send(0, a, "first")
	if got := <-typing; got != "first" {
		t.Fatalf("typing %q, want first", got)
	}
	// The first send is mid-type: the write lock is held.
	if r.writeMu.TryLock() {
		r.writeMu.Unlock()
		t.Fatal("write lock not held while a send is typing")
	}
	if got := ft.captured(); len(got) != 1 {
		t.Fatalf("captures before the second send = %q, want just the first's", got)
	}
	wg.Add(1)
	go send(1, b, "second")
	// The second send is parked on the write lock; holding it, the first
	// keeps it from capturing (or typing) anything.
	waitWriteMuWaiters(t, "handleSend", 1)
	if got := ft.captured(); len(got) != 1 {
		t.Fatalf("second send captured while the first held the lock: captures %q", got)
	}
	if got := ft.log(); !reflect.DeepEqual(got, []string{"type %1 first"}) {
		t.Fatalf("second send wrote while the first held the lock: calls %q", got)
	}
	close(release)
	if got := <-typing; got != "second" {
		t.Fatalf("typing %q, want second", got)
	}
	wg.Wait()
	if codes[0] != http.StatusOK || codes[1] != http.StatusOK {
		t.Fatalf("codes = %v", codes)
	}
	want := []string{"type %1 first", "keys %1 Enter", "type %2 second", "keys %2 Enter"}
	if got := ft.log(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

// writeMuWaiters counts goroutines inside (*webRemote).<handler> that are
// parked acquiring a sync.Mutex. The only mutex a handler waits on for long
// is writeMu: the fake's own lock is never held across a block, and a
// goroutine inside the fake is excluded anyway.
func writeMuWaiters(handler string) int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	count := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "(*webRemote)."+handler) && strings.Contains(g, "(*Mutex).Lock") &&
			!strings.Contains(g, "(*fakeRemoteTmux)") {
			count++
		}
	}
	return count
}

// waitWriteMuWaiters waits until n requests in handler are blocked on the
// write lock: a deterministic "they are queued", where a sleep only hopes.
func waitWriteMuWaiters(t *testing.T, handler string, n int) {
	t.Helper()
	waitFor(t, fmt.Sprintf("%d %s request(s) blocked on writeMu", n, handler), func() bool {
		return writeMuWaiters(handler) >= n
	})
}

func TestRemoteWriteRefusedWhenEpisodeMoved(t *testing.T) {
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	stale := swSession{State: "Asking", Since: rt0.Add(-time.Minute)}
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/api/remote/send", remoteSendReq{Name: "a", Episode: webRemoteEpisode(stale), Text: "yes"}},
		{"/api/remote/key", remoteKeyReq{Name: "a", Episode: webRemoteEpisode(stale), Key: "1"}},
	} {
		rec := remoteDo(t, h, "POST", tc.path, testRemoteToken, tc.body)
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "moved" {
			t.Errorf("%s: got %d %s", tc.path, rec.Code, rec.Body)
		}
	}
	if len(ft.log()) != 0 {
		t.Fatalf("wrote to a moved session: %q", ft.log())
	}
}

func TestRemoteKeyWhitelist(t *testing.T) {
	s := idleSession()
	s.State = "Awaiting"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("") // a digit re-reads the pane first
	for _, k := range []string{"C-c", "C-z", "q", "10", ""} {
		rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: k})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("key %q: got %d", k, rec.Code)
		}
	}
	rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("key 2: got %d %s", rec.Code, rec.Body)
	}
	if got := ft.log(); !reflect.DeepEqual(got, []string{"keys %1 2"}) {
		t.Fatalf("calls = %q", got)
	}
}

func TestRemoteDeferTargetsThePaneNotTheName(t *testing.T) {
	_, ft, h := newTestRemote(t, testFleet(idleSession()), nil)
	rec := remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "a", On: true, Reason: "waiting on CI"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	want := "run " + strings.Join(deferArgs("%0", true, "waiting on CI"), " ")
	if got := ft.log(); len(got) != 1 || got[0] != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestRemoteDeferEdges(t *testing.T) {
	noHead := idleSession()
	noHead.HeadPane = ""
	noPanes := swSession{Name: "bare", State: "Idle", Since: rt0, Context: -1}
	_, ft, h := newTestRemote(t, testFleet(noHead, noPanes), nil)

	// No head pane: the claude pane addresses the session instead.
	rec := remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "a", On: true, Reason: "later"})
	if rec.Code != http.StatusOK {
		t.Fatalf("claude-pane fallback: got %d %s", rec.Code, rec.Body)
	}
	// On:false clears the mark.
	rec = remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "a", On: false})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear: got %d %s", rec.Code, rec.Body)
	}
	want := []string{
		"run " + strings.Join(deferArgs("%1", true, "later"), " "),
		"run " + strings.Join(deferArgs("%1", false, ""), " "),
	}
	if got := ft.log(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}

	rec = remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "bare", On: true})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "nopane" {
		t.Errorf("no panes: got %d %s, want 409 nopane", rec.Code, rec.Body)
	}
	rec = remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "ghost", On: true})
	if rec.Code != http.StatusNotFound || remoteCode(t, rec) != "gone" {
		t.Errorf("unknown: got %d %s, want 404 gone", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 2 {
		t.Fatalf("refused defers ran tmux: %q", got)
	}
}

func TestRemoteSessionDetailAndSuggestions(t *testing.T) {
	s := idleSession()
	next := swSession{Name: "b", State: "Idle", Since: rt0.Add(time.Minute), ClaudePane: "%2", Context: -1}
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "run tests", Text: "run the tests"}}}
	r, ft, h := newTestRemote(t, testFleet(s, next), gen)
	ft.screens["%1"] = idleScreen("")
	ft.screens["%2"] = idleScreen("")

	v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if !v.PromptEmpty || !strings.Contains(v.Screen, "Tests pass") || v.Session.Queue != 1 || v.ScreenError != "" {
		t.Fatalf("detail = %+v", v)
	}
	// Drafting runs in the background, for a and as a prefetch for b.
	waitFor(t, "suggestions for a and b", func() bool {
		return r.suggest.get(s).Status == suggestStatusReady && r.suggest.get(next).Status == suggestStatusReady
	})
	if gen.count() != 2 {
		t.Fatalf("suggest calls = %d, want 2 (current + next in queue)", gen.count())
	}
	// Polling again in the same episode serves the cache. ensureScreen would have
	// reset the entry to pending synchronously had it started a new call, so
	// a ready answer here proves it did not.
	v = decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if v.Suggestions.Status != suggestStatusReady || len(v.Suggestions.Items) != 1 || v.Suggestions.Items[0].Text != "run the tests" {
		t.Fatalf("re-poll suggestions = %+v", v.Suggestions)
	}
	if st := r.suggest.get(next).Status; st != suggestStatusReady {
		t.Fatalf("re-poll refetched the prefetch: b is %q", st)
	}
	if gen.count() != 2 {
		t.Fatalf("suggest calls after re-poll = %d, want 2", gen.count())
	}
}

func TestRemoteSessionEdges(t *testing.T) {
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "x", Text: "x"}}}

	t.Run("unknown", func(t *testing.T) {
		_, _, h := newTestRemote(t, testFleet(idleSession()), gen)
		rec := remoteDo(t, h, "GET", "/api/remote/session?name=ghost", testRemoteToken, nil)
		if rec.Code != http.StatusNotFound || remoteCode(t, rec) != "gone" {
			t.Fatalf("got %d %s, want 404 gone", rec.Code, rec.Body)
		}
	})
	t.Run("not waiting", func(t *testing.T) {
		busy := idleSession()
		busy.State = "Thinking"
		other := swSession{Name: "b", State: "Idle", Since: rt0, ClaudePane: "%2", Context: -1}
		r, ft, h := newTestRemote(t, testFleet(busy, other), gen)
		ft.screens["%1"] = idleScreen("")
		ft.screens["%2"] = idleScreen("")
		v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
		if v.Suggestions.Status != suggestStatusOff {
			t.Errorf("status = %q, want off", v.Suggestions.Status)
		}
		if n := suggestEntryCount(r.suggest); n != 0 {
			t.Errorf("started %d suggest calls for a busy session", n)
		}
	})
	t.Run("capture fails", func(t *testing.T) {
		r, _, h := newTestRemote(t, testFleet(idleSession()), gen) // no screen for %1
		v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
		if v.ScreenError == "" || v.Screen != "" {
			t.Errorf("screen_error = %q, screen = %q", v.ScreenError, v.Screen)
		}
		if v.Suggestions.Status != suggestStatusError || v.Suggestions.Error != suggestErrNoScreen {
			t.Errorf("suggestions = %+v, want error %q", v.Suggestions, suggestErrNoScreen)
		}
		if n := suggestEntryCount(r.suggest); n != 0 {
			t.Errorf("drafted replies from a screen that could not be read (%d entries)", n)
		}
	})
	t.Run("waiting without a pane", func(t *testing.T) {
		bare := swSession{Name: "a", State: "Idle", Since: rt0, Context: -1}
		r, _, h := newTestRemote(t, testFleet(bare), gen)
		v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
		if v.Suggestions.Status != suggestStatusError || v.Suggestions.Error != suggestErrNoPane {
			t.Errorf("suggestions = %+v, want error %q", v.Suggestions, suggestErrNoPane)
		}
		if n := suggestEntryCount(r.suggest); n != 0 {
			t.Errorf("started %d suggest calls with no pane", n)
		}
	})
}

func TestRemoteSuggestionsOffWithoutKey(t *testing.T) {
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if v.Suggestions.Status != suggestStatusOff {
		t.Fatalf("status = %q, want off", v.Suggestions.Status)
	}
}

func TestRemoteSuggestionsNewEpisodeRedrafts(t *testing.T) {
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "x", Text: "x"}}}
	c := newRemoteSuggestions(gen)
	s := idleSession()
	c.ensureScreen(s, nil, "screen", "")
	waitFor(t, "first draft", func() bool { return c.get(s).Status == suggestStatusReady })
	s.Since = s.Since.Add(time.Minute)
	if st := c.get(s).Status; st != suggestStatusPending {
		t.Fatalf("new episode status = %q, want pending", st)
	}
	c.ensureScreen(s, nil, "screen", "")
	waitFor(t, "second draft", func() bool { return c.get(s).Status == suggestStatusReady })
	if gen.count() != 2 {
		t.Fatalf("calls = %d, want 2", gen.count())
	}
}

// A slow call for an episode the session has left must not overwrite the
// state of the episode it is in now.
func TestRemoteSuggestionsDiscardStaleResult(t *testing.T) {
	gen := &gatedSuggester{gates: map[time.Time]chan struct{}{}}
	c := newRemoteSuggestions(gen)
	ep1 := idleSession()
	ep2 := ep1
	ep2.Since = ep1.Since.Add(time.Minute)

	c.ensureScreen(ep1, nil, "screen 1", "")
	c.ensureScreen(ep2, nil, "screen 2", "")
	// Both calls hold a slot of the in-flight semaphore, and a call gives its
	// slot back only after finish has stored (or discarded) its result.
	waitFor(t, "both calls in flight", func() bool { return len(c.sem) == 2 })
	close(gen.gate(ep1.Since))
	waitFor(t, "the stale call to finish", func() bool { return gen.finished() == 1 && len(c.sem) == 1 })
	if st := c.get(ep2); st.Status != suggestStatusPending || len(st.Items) != 0 {
		t.Fatalf("after the stale result: %+v, want pending with no items", st)
	}
	close(gen.gate(ep2.Since))
	waitFor(t, "the current call", func() bool { return c.get(ep2).Status == suggestStatusReady })
	got := c.get(ep2).Items
	want := "reply for " + ep2.Since.UTC().Format(time.RFC3339)
	if len(got) != 1 || got[0].Text != want {
		t.Fatalf("items = %+v, want only %q", got, want)
	}
}

func TestRemoteSuggestionsRetryBackoff(t *testing.T) {
	clock := &fakeClock{t: rt0}
	s := idleSession()

	failing := &fakeSuggester{err: errors.New("boom")}
	c := newRemoteSuggestions(failing)
	c.now = clock.now
	c.ensureScreen(s, nil, "screen", "")
	waitFor(t, "the failed call", func() bool { return c.get(s).Status == suggestStatusError })
	if failing.count() != 1 {
		t.Fatalf("calls = %d, want 1", failing.count())
	}
	if st := c.get(s); st.Error == "" {
		t.Errorf("failed state carries no error reason: %+v", st)
	}
	// Inside the back-off a poll does not retry (a retry would flip the entry
	// to pending synchronously).
	clock.advance(suggestRetryAfter - time.Second)
	c.ensureScreen(s, nil, "screen", "")
	if st := c.get(s).Status; st != suggestStatusError || failing.count() != 1 {
		t.Fatalf("retried inside the back-off: status %q, calls %d", st, failing.count())
	}
	// Past it, the next poll retries.
	clock.advance(2 * time.Second)
	c.ensureScreen(s, nil, "screen", "")
	waitFor(t, "the retry", func() bool { return failing.count() == 2 && c.get(s).Status == suggestStatusError })

	// A ready answer is kept for the whole episode, however long it lasts.
	ok := &fakeSuggester{out: []remoteSuggestion{{Label: "x", Text: "x"}}}
	c = newRemoteSuggestions(ok)
	c.now = clock.now
	c.ensureScreen(s, nil, "screen", "")
	waitFor(t, "the draft", func() bool { return c.get(s).Status == suggestStatusReady })
	clock.advance(time.Hour)
	c.ensureScreen(s, nil, "screen", "")
	if st := c.get(s).Status; st != suggestStatusReady || ok.count() != 1 {
		t.Fatalf("ready refetched: status %q, calls %d", st, ok.count())
	}
}

func TestToRemoteSession(t *testing.T) {
	s := idleSession()
	s.Color = "not-a-colour"
	rs := toRemoteSession(s, 0)
	if rs.Color != "" {
		t.Errorf("bad colour passed through: %q", rs.Color)
	}
	if rs.ContextPct != nil {
		t.Errorf("context_pct = %d, want absent for -1", *rs.ContextPct)
	}
	b, _ := json.Marshal(rs)
	if strings.Contains(string(b), "context_pct") || strings.Contains(string(b), `"color"`) {
		t.Errorf("JSON carries absent fields: %s", b)
	}

	s.Color = "ff8800"
	s.Context = 0
	rs = toRemoteSession(s, 3)
	if rs.Color != "#ff8800" {
		t.Errorf("colour = %q, want #ff8800", rs.Color)
	}
	if rs.ContextPct == nil || *rs.ContextPct != 0 {
		t.Errorf("context_pct = %v, want 0", rs.ContextPct)
	}
	if rs.Queue != 3 || !rs.Pane || !rs.Waiting {
		t.Errorf("session = %+v", rs)
	}
}

// The remote's rows carry the PR the status page shows: number, link, state
// word, and checks only while the PR is open.
func TestToRemoteSessionPR(t *testing.T) {
	s := idleSession()
	rs := toRemoteSession(s, 0)
	b, _ := json.Marshal(rs)
	if strings.Contains(string(b), `"pr"`) || strings.Contains(string(b), `"pr_`) {
		t.Errorf("no PR, but JSON carries PR fields: %s", b)
	}

	s.PRRepo, s.PRNumber = "acme/app", 42
	s.PRStatus, s.PRStatusKnown = PRStatus{State: "OPEN", Draft: true, Checks: prChecksFail}, true
	rs = toRemoteSession(s, 0)
	if rs.PR != "#42" || rs.PRURL != "https://github.com/acme/app/pull/42" || rs.PRState != "draft" || rs.PRChecks != "fail" {
		t.Errorf("open draft PR = %+v", rs)
	}

	s.PRStatus = PRStatus{State: "MERGED", Checks: prChecksFail}
	rs = toRemoteSession(s, 0)
	if rs.PRState != "merged" || rs.PRChecks != "" {
		t.Errorf("merged PR: state %q checks %q, want merged and no checks", rs.PRState, rs.PRChecks)
	}

	s.PRStatusKnown = false
	rs = toRemoteSession(s, 0)
	if rs.PR != "#42" || rs.PRState != "" || rs.PRChecks != "" {
		t.Errorf("unknown status: %+v", rs)
	}
}

// The remote carries the handoff families the lobby draws: the validated
// parent, the orphan's From, and each parent's children in launch order, in
// both the queue and the session detail. A link whose created time does not
// match (a recycled name) is not a parent; a lone session carries none of it.
func TestRemoteFamilies(t *testing.T) {
	sessions := swArrangeFamilies([]swSession{
		{Name: "root", State: "Thinking", Since: rt0, Created: 100, Context: -1},
		{Name: "kid2", State: "Idle", Since: rt0, Created: 300, Parent: "root", ParentCreated: 100, Context: -1},
		{Name: "kid1", State: "Thinking", Since: rt0, Created: 200, Parent: "root", ParentCreated: 100, Context: -1},
		{Name: "grand", State: "Thinking", Since: rt0, Created: 400, Parent: "kid1", ParentCreated: 200, Context: -1},
		{Name: "orphan", State: "Thinking", Since: rt0, Created: 500, Parent: "gone", ParentCreated: 50, Context: -1},
		{Name: "stranger", State: "Thinking", Since: rt0, Created: 600, Parent: "root", ParentCreated: 99, Context: -1},
		{Name: "loner", State: "Thinking", Since: rt0, Created: 700, Context: -1},
	})
	_, _, h := newTestRemote(t, testFleet(sessions...), nil)
	rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
	var v remoteQueueView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	type fam struct {
		parent, from string
		children     []string
	}
	want := map[string]fam{
		"root":     {children: []string{"kid1", "kid2"}},
		"kid1":     {parent: "root", children: []string{"grand"}},
		"kid2":     {parent: "root"},
		"grand":    {parent: "kid1"},
		"orphan":   {from: "gone"},
		"stranger": {from: "root"},
		"loner":    {},
	}
	if len(v.Sessions) != len(want) {
		t.Fatalf("sessions = %d, want %d", len(v.Sessions), len(want))
	}
	for _, s := range v.Sessions {
		got := fam{s.Parent, s.From, s.Children}
		if !reflect.DeepEqual(got, want[s.Name]) {
			t.Errorf("%s: family = %+v, want %+v", s.Name, got, want[s.Name])
		}
	}

	d := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=kid1", testRemoteToken, nil))
	if d.Session.Parent != "root" || !reflect.DeepEqual(d.Session.Children, []string{"grand"}) {
		t.Errorf("detail kid1 = parent %q children %v", d.Session.Parent, d.Session.Children)
	}

	// A lone session carries none of it on the wire, as the queue serves it.
	var raw struct {
		Sessions []map[string]json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range raw.Sessions {
		if string(s["name"]) != `"loner"` {
			continue
		}
		found = true
		for _, k := range []string{"parent", "from", "children"} {
			if v, ok := s[k]; ok {
				t.Errorf("lone session JSON carries %q: %s", k, v)
			}
		}
	}
	if !found {
		t.Error("lone session missing from the queue JSON")
	}
}

// The queue tells the page which wrap-up command its /done button sends:
// teardown.command when it is a slash command, and nothing (the button
// hidden) when it is opted out or not a slash command.
// The lobby's headless sessions (head pane gone, tmux session still there)
// reach the queue JSON, and the key is omitted when there are none.
func TestRemoteQueueReportsHeadless(t *testing.T) {
	fleet := newWebFleet()
	fleet.publish(swSnapshot{Sessions: []swSession{idleSession()}, Headless: []string{"dead", "zombie"}}, RateLimits{}, false, nil, rt0)
	_, _, h := newTestRemote(t, fleet, nil)
	rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
	var v struct {
		Headless []string `json:"headless"`
		Sessions []struct {
			Name string `json:"name"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if want := []string{"dead", "zombie"}; !slices.Equal(v.Headless, want) {
		t.Errorf("headless = %v, want %v", v.Headless, want)
	}
	for _, s := range v.Sessions {
		if s.Name == "dead" || s.Name == "zombie" {
			t.Errorf("headless %s is listed in sessions", s.Name)
		}
	}

	_, _, h = newTestRemote(t, testFleet(idleSession()), nil)
	rec = remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if got, present := raw["headless"]; present {
		t.Errorf("no headless sessions: queue carries headless %v", got)
	}
}

func TestRemoteQueueDoneCommand(t *testing.T) {
	for _, tc := range []struct {
		teardown string
		want     string
	}{
		{"/done", "/done"},
		{"  /wrap-up  ", "/wrap-up"},
		{"", ""},
		{"exit", ""},
	} {
		cfg := defaultConfig()
		cfg.Teardown.Command = tc.teardown
		r := newWebRemote(testFleet(idleSession()), cfg, testRemoteToken, nil)
		if r.doneCommand != tc.want {
			t.Errorf("teardown %q: doneCommand = %q, want %q", tc.teardown, r.doneCommand, tc.want)
		}
	}

	r, _, h := newTestRemote(t, testFleet(idleSession()), nil)
	for _, cmd := range []string{"/done", ""} {
		r.doneCommand = cmd
		rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
		var raw map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		got, present := raw["done_command"]
		switch {
		case cmd == "" && present:
			t.Errorf("empty done command: queue carries done_command %v", got)
		case cmd != "" && got != cmd:
			t.Errorf("done_command = %v, want %q", got, cmd)
		}
	}
}

func TestRemoteTokenRules(t *testing.T) {
	cfg := defaultConfig()
	cfg.Summary.APIKeyFile = t.TempDir() + "/env"
	t.Setenv(remoteTokenKey, "")
	if _, err := webRemoteToken(cfg); err == nil {
		t.Fatal("no token: want error")
	}
	t.Setenv(remoteTokenKey, "short")
	if _, err := webRemoteToken(cfg); err == nil {
		t.Fatal("short token: want error")
	}
	t.Setenv(remoteTokenKey, testRemoteToken)
	if tok, err := webRemoteToken(cfg); err != nil || tok != testRemoteToken {
		t.Fatalf("got %q %v", tok, err)
	}
}

func TestRemoteRepliesConfigValidation(t *testing.T) {
	cfg := defaultConfig()
	cfg.Web.Replies = []string{"ok", "  "}
	if err := cfg.validate(); err == nil {
		t.Fatal("blank reply: want error")
	}
	cfg.Web.Replies = []string{"1", "2", "3", "4", "5", "6", "7"}
	if err := cfg.validate(); err == nil {
		t.Fatal("too many replies: want error")
	}
	for _, tc := range []struct {
		what    string
		replies []string
		ok      bool
	}{
		{"exactly the cap", []string{"1", "2", "3", "4", "5", "6"}, true},
		{"one rune over the length cap", []string{strings.Repeat("a", webReplyMaxRunes+1)}, false},
		{"the length cap in multi-byte runes", []string{strings.Repeat("é", webReplyMaxRunes)}, true},
		{"an escape sequence", []string{"ok\x1b[2J"}, false},
		{"a C1 control", []string{"a\u009bb"}, false},
	} {
		cfg.Web.Replies = tc.replies
		if err := cfg.validate(); (err == nil) != tc.ok {
			t.Errorf("%s: validate() = %v, want ok=%v", tc.what, err, tc.ok)
		}
	}
	cfg.Web.Replies = []string{"  ship it  ", "continue"}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	r := newWebRemote(newWebFleet(), cfg, testRemoteToken, nil)
	if !reflect.DeepEqual(r.replies, []string{"ship it", "continue"}) {
		t.Fatalf("replies = %q, want trimmed", r.replies)
	}
}

func TestRemoteTrimPromptBox(t *testing.T) {
	screen := remoteScreenText(idleScreen(""), 50)
	if got := remoteTrimPromptBox(screen); got != "● Done. Tests pass." {
		t.Fatalf("got %q", got)
	}
	if got := remoteTrimPromptBox("no box here"); got != "no box here" {
		t.Fatalf("got %q", got)
	}
}

// The colored screen is the same rows as the plain one, escapes kept: the
// empty prompt box cut off the bottom of one is cut off the other.
func TestRemoteScreenColor(t *testing.T) {
	raw := "\x1b[1m● Done.\x1b[0m Tests pass.\n" + strings.SplitN(idleScreen(""), "\n", 2)[1]
	_, shown, empty := remoteScreenFrom(raw, false)
	if !empty {
		t.Fatalf("prompt not read as empty: %q", raw)
	}
	got := remoteScreenColor(raw, shown)
	if got != "\x1b[1m● Done.\x1b[0m Tests pass." {
		t.Fatalf("got %q (shown %q)", got, shown)
	}
	if ansi.Strip(got) != shown {
		t.Fatalf("stripped %q != shown %q", ansi.Strip(got), shown)
	}
	if remoteScreenColor(raw, "") != "" {
		t.Fatal("an empty screen has no colored copy")
	}
}

// A send must name the episode it answers; a key too, except Escape, which
// acts on whatever the session is doing now (closing a dialog or
// interrupting a turn).
func TestRemoteWritesNeedAnEpisode(t *testing.T) {
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/api/remote/send", remoteSendReq{Name: "a", Text: "yes"}},
		{"/api/remote/key", remoteKeyReq{Name: "a", Key: "1"}},
		{"/api/remote/key", remoteKeyReq{Name: "a", Key: "Enter"}},
	} {
		rec := remoteDo(t, h, "POST", tc.path, testRemoteToken, tc.body)
		if rec.Code != http.StatusBadRequest || remoteCode(t, rec) != "episode" {
			t.Errorf("%s %+v: got %d %s, want 400 episode", tc.path, tc.body, rec.Code, rec.Body)
		}
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("wrote without an episode: %q", got)
	}
	if got := ft.captured(); len(got) != 0 {
		t.Fatalf("captured without an episode: %q", got)
	}

	// Escape with no episode reaches a session that has moved on since the
	// page last looked (it is mid-turn now): interrupting is the point.
	moved := idleSession()
	moved.State = "Thinking"
	moved.Since = rt0.Add(time.Minute)
	_, ft, h = newTestRemote(t, testFleet(moved), nil)
	rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken, remoteKeyReq{Name: "a", Key: "Escape"})
	if rec.Code != http.StatusOK {
		t.Fatalf("Escape without an episode: got %d %s, want 200", rec.Code, rec.Body)
	}
	if got := ft.log(); !reflect.DeepEqual(got, []string{"keys %1 Escape"}) {
		t.Fatalf("calls = %q, want just the Escape", got)
	}
}

func TestRemoteWriteTargetRefusals(t *testing.T) {
	bare := swSession{Name: "bare", State: "Asking", Since: rt0, Context: -1}
	for _, tc := range []struct {
		what   string
		path   string
		body   any
		status int
		code   string
	}{
		{"send to a gone session", "/api/remote/send", remoteSendReq{Name: "ghost", Episode: "x", Text: "hi"}, http.StatusNotFound, "gone"},
		{"key to a gone session", "/api/remote/key", remoteKeyReq{Name: "ghost", Episode: "x", Key: "1"}, http.StatusNotFound, "gone"},
		{"Escape to a gone session", "/api/remote/key", remoteKeyReq{Name: "ghost", Key: "Escape"}, http.StatusNotFound, "gone"},
		{"send with no claude pane", "/api/remote/send", remoteSendReq{Name: "bare", Episode: webRemoteEpisode(bare), Text: "hi", Escape: true}, http.StatusConflict, "nopane"},
		{"key with no claude pane", "/api/remote/key", remoteKeyReq{Name: "bare", Episode: webRemoteEpisode(bare), Key: "1"}, http.StatusConflict, "nopane"},
	} {
		_, ft, h := newTestRemote(t, testFleet(bare), nil)
		rec := remoteDo(t, h, "POST", tc.path, testRemoteToken, tc.body)
		if rec.Code != tc.status || remoteCode(t, rec) != tc.code {
			t.Errorf("%s: got %d %s, want %d %s", tc.what, rec.Code, rec.Body, tc.status, tc.code)
		}
		if got := ft.log(); len(got) != 0 {
			t.Errorf("%s: tmux writes %q", tc.what, got)
		}
		if got := ft.captured(); len(got) != 0 {
			t.Errorf("%s: tmux captures %q", tc.what, got)
		}
	}
}

// Escape closed the dialog but the prompt behind it holds a draft: the send
// stops there (the episode the page answered is gone), even with replace.
func TestRemoteSendDismissedIntoADraft(t *testing.T) {
	for _, replace := range []bool{false, true} {
		s := idleSession()
		s.State = "Asking"
		_, ft, h := newTestRemote(t, testFleet(s), nil)
		ft.screens["%1"] = dialogScreen()
		ft.escapeScreen = idleScreen("half a thought")
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "use postgres", Escape: true, Replace: replace})
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "dismissed_draft" {
			t.Errorf("replace=%v: got %d %s, want 409 dismissed_draft", replace, rec.Code, rec.Body)
		}
		if got := ft.log(); !reflect.DeepEqual(got, []string{"keys %1 Escape"}) {
			t.Errorf("replace=%v: calls = %q, want the Escape only (nothing typed or cleared)", replace, got)
		}
	}
}

// Requests whose client left while another write held the lock type nothing
// once they get it, and answer nothing.
func TestRemoteWritesDroppedWhenClientGone(t *testing.T) {
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	typing, release := make(chan string, 2), make(chan struct{})
	ft.set(func(f *fakeRemoteTmux) { f.typing, f.release = typing, release })

	firstDone := make(chan int, 1)
	go func() {
		firstDone <- remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "first"}).Code
	}()
	if got := <-typing; got != "first" {
		t.Fatalf("typing %q, want first", got)
	}

	// The requests start with a LIVE context and queue behind the lock; the
	// phone gives up only once they are parked there.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	routes := []remoteRoute{
		{"POST", "/api/remote/send", remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "second"}},
		{"POST", "/api/remote/key", remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "1"}},
		{"POST", "/api/remote/key", remoteKeyReq{Name: "a", Key: "Escape"}},
		{"POST", "/api/remote/defer", remoteDeferReq{Name: "a", On: true}},
		// Idle with a head pane: force-eligible, so only the gone client
		// stops the end request being written.
		{"POST", "/api/remote/end", remoteEndReq{Name: "a", Force: true}},
	}
	recs := make([]*httptest.ResponseRecorder, len(routes))
	var wg sync.WaitGroup
	for i, rt := range routes {
		req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(routeBody(t, rt))).WithContext(ctx)
		req.RemoteAddr = "127.0.0.1:5555"
		req.Host = "localhost:7474"
		req.Header.Set("Authorization", "Bearer "+testRemoteToken)
		req.Header.Set("Content-Type", "application/json")
		recs[i] = httptest.NewRecorder()
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h.ServeHTTP(recs[i], req)
		}(i)
	}
	waitWriteMuWaiters(t, "handleSend", 1)
	waitWriteMuWaiters(t, "handleKey", 2)
	waitWriteMuWaiters(t, "handleDefer", 1)
	waitWriteMuWaiters(t, "handleEnd", 1)
	if got := ft.log(); !reflect.DeepEqual(got, []string{"type %1 first"}) {
		t.Fatalf("queued requests wrote before the lock was free: %q", got)
	}
	cancel()
	close(release)
	if code := <-firstDone; code != http.StatusOK {
		t.Fatalf("first send: %d", code)
	}
	wg.Wait()
	for i, rec := range recs {
		if rec.Body.Len() != 0 {
			t.Errorf("%s %+v answered a gone client: %s", routes[i].path, routes[i].body, rec.Body)
		}
	}
	want := []string{"type %1 first", "keys %1 Enter"}
	got := ft.log()
	for _, c := range got {
		if strings.Contains(c, endRequestOption) {
			t.Errorf("an end request was written for a gone client: %q", c)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %q, want only the first send's", got)
	}
	// The dropped end request is the one that reaches the warning log.
	w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
	wantWarn := "remote: end(force=true) for a dropped before writing, client gone: context canceled"
	if !strings.Contains(string(w), wantWarn) {
		t.Errorf("warning log = %q, want a line containing %q", w, wantWarn)
	}
}

// A session that leaves the fleet loses its suggestion entry at the next
// queue poll.
func TestRemoteQueuePrunesGoneSessions(t *testing.T) {
	a, b := idleSession(), swSession{Name: "b", State: "Idle", Since: rt0, ClaudePane: "%2", Context: -1}
	fleet := testFleet(a, b)
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "x", Text: "x"}}}
	r, _, h := newTestRemote(t, fleet, gen)
	r.suggest.ensureScreen(a, nil, "screen", "")
	r.suggest.ensureScreen(b, nil, "screen", "")
	waitFor(t, "both drafts", func() bool {
		return r.suggest.get(a).Status == suggestStatusReady && r.suggest.get(b).Status == suggestStatusReady
	})
	fleet.publish(swSnapshot{Sessions: []swSession{b}}, RateLimits{}, false, nil, rt0)
	if rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("queue: %d %s", rec.Code, rec.Body)
	}
	r.suggest.mu.Lock()
	_, hasA := r.suggest.entries["a"]
	_, hasB := r.suggest.entries["b"]
	r.suggest.mu.Unlock()
	if hasA || !hasB {
		t.Fatalf("after prune: a kept=%v, b kept=%v; want only b", hasA, hasB)
	}
}

// prefetch reads the next stop's screen only when a call is actually due.
func TestRemotePrefetchSkipsWhenNoCallIsDue(t *testing.T) {
	next := swSession{Name: "b", State: "Idle", Since: rt0, ClaudePane: "%2", Context: -1}

	ready := &fakeSuggester{out: []remoteSuggestion{{Label: "x", Text: "x"}}}
	r, ft, _ := newTestRemote(t, testFleet(next), ready)
	ft.screens["%2"] = idleScreen("")
	r.prefetch(next)
	waitFor(t, "the prefetched draft", func() bool { return r.suggest.get(next).Status == suggestStatusReady })
	if got := ft.captured(); !reflect.DeepEqual(got, []string{"%2"}) {
		t.Fatalf("first prefetch captures = %q, want one of %%2", got)
	}
	r.prefetch(next)
	if got := ft.captured(); len(got) != 1 || ready.count() != 1 {
		t.Fatalf("prefetch of a ready stop: captures %q, calls %d", got, ready.count())
	}

	// Failed inside its back-off: no capture either.
	clock := &fakeClock{t: rt0}
	failing := &fakeSuggester{err: errors.New("boom")}
	r, ft, _ = newTestRemote(t, testFleet(next), failing)
	r.suggest.now = clock.now
	ft.screens["%2"] = idleScreen("")
	r.prefetch(next)
	waitFor(t, "the failed prefetch", func() bool { return r.suggest.get(next).Status == suggestStatusError })
	clock.advance(suggestRetryAfter - time.Second)
	r.prefetch(next)
	if got := ft.captured(); len(got) != 1 || failing.count() != 1 {
		t.Fatalf("prefetch inside the back-off: captures %q, calls %d", got, failing.count())
	}

	// Not waiting, or no suggester: nothing to draft, nothing captured.
	busy := next
	busy.State = "Thinking"
	r, ft, _ = newTestRemote(t, testFleet(busy), ready)
	ft.screens["%2"] = idleScreen("")
	r.prefetch(busy)
	r2, ft2, _ := newTestRemote(t, testFleet(next), nil)
	ft2.screens["%2"] = idleScreen("")
	r2.prefetch(next)
	if len(ft.captured())+len(ft2.captured()) != 0 {
		t.Fatalf("captured with nothing to draft: %q %q", ft.captured(), ft2.captured())
	}
}

// A next stop whose screen can't be read is skipped, not drafted from an
// empty capture: no entry is made for it, so its own visit still drafts it.
func TestRemotePrefetchSkipsUnreadableScreen(t *testing.T) {
	s := idleSession()
	next := swSession{Name: "b", State: "Idle", Since: rt0.Add(time.Minute), ClaudePane: "%2", Context: -1}
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "run tests", Text: "run the tests"}}}
	r, ft, h := newTestRemote(t, testFleet(s, next), gen)
	ft.screens["%1"] = idleScreen("") // %2 has no screen: its capture fails

	decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	waitFor(t, "suggestions for a", func() bool { return r.suggest.get(s).Status == suggestStatusReady })
	if got := ft.captured(); !reflect.DeepEqual(got, []string{"%1", "%2"}) {
		t.Fatalf("captures = %q, want a's then the prefetch's attempt at b", got)
	}
	if n := suggestEntryCount(r.suggest); n != 1 {
		t.Fatalf("suggest entries = %d, want 1 (a only, none for unreadable b)", n)
	}
	if !r.suggest.needsCall(next) {
		t.Error("needsCall false for b after a failed prefetch: its visit would not draft it")
	}
	if gen.count() != 1 {
		t.Fatalf("suggest calls = %d, want 1 (a only)", gen.count())
	}
}

// startSwitchboardWeb with web.control on: the page always loads, and the
// API answers 503 setup until a usable token is present.
func TestStartSwitchboardWebWithControl(t *testing.T) {
	cfg := defaultConfig()
	cfg.Web.Listen = "127.0.0.1:0"
	cfg.Web.Control = true
	cfg.Summary.Enabled = false
	cfg.Summary.APIKeyFile = t.TempDir() + "/env" // never the real one
	noSuffix := func() (webAllow, error) { return webAllow{}, nil }
	noIP := func() (string, error) { return "", errors.New("unused") }

	get := func(t *testing.T, w *swWeb, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequest("GET", "http://"+w.addr()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testRemoteToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}

	t.Run("no token", func(t *testing.T) {
		t.Setenv(remoteTokenKey, "")
		w, err := startSwitchboardWeb(cfg, noIP, noSuffix)
		if err != nil || w == nil {
			t.Fatalf("got %+v, %v", w, err)
		}
		defer w.stop()
		if code, body := get(t, w, "/remote"); code != http.StatusOK || !strings.Contains(body, "ondeck remote") {
			t.Fatalf("page: %d", code)
		}
		code, body := get(t, w, "/api/remote/queue")
		var e remoteErrorBody
		_ = json.Unmarshal([]byte(body), &e)
		if code != http.StatusServiceUnavailable || e.Code != "setup" {
			t.Fatalf("queue: %d %s, want 503 setup", code, body)
		}
		if want := remoteTokenKey + " is not set (looked in the environment and the summary key file)"; e.Message != want {
			t.Errorf("setup message = %q, want %q", e.Message, want)
		}
		if strings.Contains(body, cfg.Summary.APIKeyFile) {
			t.Errorf("setup body leaks the key file path: %s", body)
		}
	})
	t.Run("short token", func(t *testing.T) {
		t.Setenv(remoteTokenKey, "8bytes!!")
		w, err := startSwitchboardWeb(cfg, noIP, noSuffix)
		if err != nil || w == nil {
			t.Fatalf("got %+v, %v", w, err)
		}
		defer w.stop()
		code, body := get(t, w, "/api/remote/queue")
		var e remoteErrorBody
		_ = json.Unmarshal([]byte(body), &e)
		if code != http.StatusServiceUnavailable || e.Code != "setup" {
			t.Fatalf("queue: %d %s, want 503 setup", code, body)
		}
		if want := remoteTokenKey + " is too short (8 bytes; it needs at least 16)"; e.Message != want {
			t.Errorf("setup message = %q, want %q", e.Message, want)
		}
		if strings.Contains(body, cfg.Summary.APIKeyFile) || strings.Contains(body, "8bytes!!") {
			t.Errorf("setup body leaks the key file path or the token: %s", body)
		}
	})
	t.Run("token", func(t *testing.T) {
		t.Setenv(remoteTokenKey, testRemoteToken)
		w, err := startSwitchboardWeb(cfg, noIP, noSuffix)
		if err != nil || w == nil {
			t.Fatalf("got %+v, %v", w, err)
		}
		defer w.stop()
		code, body := get(t, w, "/api/remote/queue")
		if code != http.StatusOK {
			t.Fatalf("queue: %d %s", code, body)
		}
		var raw map[string]any
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			t.Fatal(err)
		}
		if got, ok := raw["suggest"].(bool); !ok || got {
			t.Errorf("suggest = %v, want false with summaries disabled", raw["suggest"])
		}
	})
}

// tmuxIsolated points every tmux call this process makes (execRemoteTmux
// included) at a private server, starts it with one pane running shell, and
// returns that pane's id.
func tmuxIsolated(t *testing.T, shell string) string {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	// Short and outside $TMPDIR: a unix socket path is capped near 104 bytes.
	dir, err := os.MkdirTemp("/tmp", "cmxrt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("TMUX_TMPDIR", dir)
	out, err := exec.Command("tmux", "-f", "/dev/null", "new-session", "-d", "-x", "120", "-y", "20",
		"-s", "t", "-P", "-F", "#{pane_id}", shell).CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })
	return strings.TrimSpace(string(out))
}

// tmuxRemoteBuffers lists the remote's paste buffers left in the server.
func tmuxRemoteBuffers(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("tmux", "list-buffers", "-F", "#{buffer_name}").CombinedOutput()
	if err != nil {
		t.Fatalf("list-buffers: %v: %s", err, out)
	}
	var names []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "ondeck-remote-") {
			names = append(names, l)
		}
	}
	return names
}

// A multi-line message goes in as ONE bracketed paste: the newline arrives
// inside the paste brackets (where claude treats it as text), never as a
// bare Enter between the lines.
func TestExecRemoteTmuxTypeTextMultiLine(t *testing.T) {
	// The pane asks for bracketed paste as claude does, then shows every
	// byte it gets: a raw tty (no echo, CR kept as CR) read by cat -v.
	pane := tmuxIsolated(t, `printf '\033[?2004h'; stty raw -echo; echo READY; exec cat -v`)
	tm := execRemoteTmux{}
	waitFor(t, "the pane to be ready", func() bool {
		s, err := tm.capture(pane, false, 0)
		return err == nil && strings.Contains(s, "READY")
	})
	if err := tm.typeText(pane, "a\nb"); err != nil {
		t.Fatalf("typeText: %v", err)
	}
	// cat -v flushes at a newline: a raw LF (C-j) shows what came before it.
	if err := tm.keys(pane, "C-j"); err != nil {
		t.Fatal(err)
	}
	var screen string
	waitFor(t, "the paste to show", func() bool {
		s, err := tm.capture(pane, false, 0)
		screen = s
		return err == nil && strings.Contains(s, "201~")
	})
	if want := "^[[200~a^Mb^[[201~"; !strings.Contains(screen, want) {
		t.Fatalf("pane shows:\n%s\nwant one bracketed paste %q (a, then b, no Enter outside the brackets)", screen, want)
	}
	if bufs := tmuxRemoteBuffers(t); len(bufs) != 0 {
		t.Fatalf("paste buffers left behind: %q", bufs)
	}
}

func TestExecRemoteTmuxTypeTextMissingPane(t *testing.T) {
	tmuxIsolated(t, "cat")
	err := execRemoteTmux{}.typeText("%999", "a\nb")
	if err == nil {
		t.Fatal("paste into a missing pane: want an error")
	}
	if msg := err.Error(); !strings.Contains(msg, "paste-buffer") && !strings.Contains(msg, "%999") {
		t.Errorf("error %q names neither paste-buffer nor the pane", msg)
	}
	if bufs := tmuxRemoteBuffers(t); len(bufs) != 0 {
		t.Fatalf("a failed paste left its buffer behind: %q", bufs)
	}
}

// The episode check happens UNDER the write lock: a request that queued
// behind another write while its session moved on is refused once it gets
// the lock, instead of answering a question it never saw. The first write is
// to another session so the refusal can only come from the episode check.
func TestRemoteEpisodeCheckedUnderTheLock(t *testing.T) {
	for _, tc := range []struct {
		what, path, handler, state string
		body                       func(s swSession) any
	}{
		{"send", "/api/remote/send", "handleSend", "Idle", func(s swSession) any {
			return remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "yes"}
		}},
		{"key", "/api/remote/key", "handleKey", "Awaiting", func(s swSession) any {
			return remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "1"}
		}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			a := idleSession()
			a.State = tc.state
			b := swSession{Name: "b", State: "Idle", Since: rt0, ClaudePane: "%2", Context: -1}
			fleet := testFleet(a, b)
			r, ft, h := newTestRemote(t, fleet, nil)
			ft.screens["%1"] = idleScreen("")
			if tc.state == "Awaiting" {
				ft.screens["%1"] = dialogScreen()
			}
			ft.screens["%2"] = idleScreen("")
			typing, release := make(chan string, 1), make(chan struct{})
			ft.set(func(f *fakeRemoteTmux) { f.typing, f.release = typing, release })

			first := make(chan int, 1)
			go func() {
				first <- remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
					remoteSendReq{Name: "b", Episode: webRemoteEpisode(b), Text: "first"}).Code
			}()
			if got := <-typing; got != "first" {
				t.Fatalf("typing %q, want first", got)
			}
			second := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				second <- remoteDo(t, h, "POST", tc.path, testRemoteToken, tc.body(a))
			}()
			waitWriteMuWaiters(t, tc.handler, 1)
			if r.writeMu.TryLock() {
				r.writeMu.Unlock()
				t.Fatal("write lock not held while the first send is typing")
			}
			if got := ft.captured(); !reflect.DeepEqual(got, []string{"%2"}) {
				t.Fatalf("captures while queued = %q, want only the first send's", got)
			}
			// While #2 waits, a moves on to a new episode.
			moved := a
			moved.State = "Thinking"
			moved.Since = rt0.Add(time.Minute)
			fleet.publish(swSnapshot{Sessions: []swSession{moved, b}}, RateLimits{}, false, nil, rt0)
			close(release)
			if code := <-first; code != http.StatusOK {
				t.Fatalf("first send: %d", code)
			}
			rec := <-second
			if rec.Code != http.StatusConflict || remoteCode(t, rec) != "moved" {
				t.Fatalf("queued %s: got %d %s, want 409 moved", tc.what, rec.Code, rec.Body)
			}
			want := []string{"type %2 first", "keys %2 Enter"}
			if got := ft.log(); !reflect.DeepEqual(got, want) {
				t.Fatalf("calls = %q, want only the first send's %q", got, want)
			}
		})
	}
}

// vimInsertScreen is the idle input box as vim mode draws it while typing.
func vimInsertScreen(draft string) string {
	rule := strings.Repeat("─", 30)
	return "● Done. Tests pass.\n\n" + rule + "\n❯ " + draft + "\n" + rule + "\n  -- INSERT --\n"
}

// handleSend only types into a prompt it has recognised as empty, and only
// clears a draft it has recognised as a draft; anything else is refused with
// a code the page can explain, before any key is pressed.
func TestRemoteSendVimAndReplaceSafety(t *testing.T) {
	for _, tc := range []struct {
		what        string
		vim         bool
		screen      string
		clearScreen string
		replace     bool
		status      int
		code        string
		msg         string // a substring the message must hold ("" = unchecked)
		calls       []string
	}{
		// Known vim mode, empty box: "i" is pressed, but this pane never
		// shows INSERT, so the send is refused after it.
		{what: "vim NORMAL, empty box, INSERT never shows", vim: true, screen: idleScreen(""),
			status: http.StatusConflict, code: "vim_normal", msg: "pressed i", calls: []string{"keys %1 i"}},
		{what: "vim NORMAL, replace, INSERT never shows", vim: true, screen: idleScreen(""), replace: true,
			status: http.StatusConflict, code: "vim_normal", calls: []string{"keys %1 i"}},
		{what: "vim NORMAL, draft, replace", vim: true, screen: idleScreen("half"), replace: true,
			status: http.StatusConflict, code: "vim_normal"},
		{what: "vim INSERT, empty box", vim: true, screen: vimInsertScreen(""),
			status: http.StatusOK, calls: []string{"type %1 go", "keys %1 Enter"}},
		{what: "vim INSERT, draft", vim: true, screen: vimInsertScreen("half"),
			status: http.StatusConflict, code: "draft"},
		{what: "vim INSERT, draft, replace", vim: true, screen: vimInsertScreen("half"), clearScreen: vimInsertScreen(""), replace: true,
			status: http.StatusOK, calls: []string{"keys %1 C-u", "type %1 go", "keys %1 Enter"}},
		{what: "no input box", screen: "Running the tests…\n",
			status: http.StatusConflict, code: "unrecognized"},
		{what: "no input box, replace", screen: "Running the tests…\n", replace: true,
			status: http.StatusConflict, code: "unrecognized"},
		// A box between two rules whose first line has no ❯ is not the input
		// box (a numbered dialog drawn in a frame, say).
		{what: "box without the prompt glyph, replace", screen: strings.Repeat("─", 30) + "\n  1. Yes\n" + strings.Repeat("─", 30) + "\n", replace: true,
			status: http.StatusConflict, code: "unrecognized"},
		{what: "box far above the end of the screen, replace", screen: farUpScreen(), replace: true,
			status: http.StatusConflict, code: "unrecognized"},
		// vim mode off, but the footer names NORMAL: the footer wins.
		{what: "vim off, NORMAL footer, draft, replace", screen: normalFooterScreen("half"), replace: true,
			status: http.StatusConflict, code: "vim_normal"},
		{what: "draft, replace, C-u clears nothing", screen: idleScreen("half"), clearScreen: idleScreen("half"), replace: true,
			status: http.StatusConflict, code: "not_cleared", msg: "not typed", calls: []string{"keys %1 C-u"}},
		{what: "draft, replace, C-u clears it", screen: idleScreen("half"), replace: true,
			status: http.StatusOK, calls: []string{"keys %1 C-u", "type %1 go", "keys %1 Enter"}},
	} {
		s := idleSession()
		r, ft, h := newTestRemote(t, testFleet(s), nil)
		r.vimMode = tc.vim
		ft.screens["%1"] = tc.screen
		ft.clearScreen = tc.clearScreen
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go", Replace: tc.replace})
		if rec.Code != tc.status || (tc.code != "" && remoteCode(t, rec) != tc.code) {
			t.Errorf("%s: got %d %s, want %d %s", tc.what, rec.Code, rec.Body, tc.status, tc.code)
		}
		if tc.msg != "" {
			var e remoteErrorBody
			_ = json.Unmarshal(rec.Body.Bytes(), &e)
			if !strings.Contains(e.Message, tc.msg) {
				t.Errorf("%s: message %q does not contain %q", tc.what, e.Message, tc.msg)
			}
		}
		if got := ft.log(); !reflect.DeepEqual(got, tc.calls) {
			t.Errorf("%s: calls = %q, want %q", tc.what, got, tc.calls)
		}
	}
}

// farUpScreen is an empty input box followed by more output lines than
// promptTailLines allows: the box is history, not the live prompt.
func farUpScreen() string {
	return idleScreen("") + "line one\nline two\nline three\nline four\n"
}

// normalFooterScreen is an input box whose footer names vim NORMAL mode.
func normalFooterScreen(draft string) string {
	rule := strings.Repeat("─", 30)
	return "● Done.\n\n" + rule + "\n❯ " + draft + "\n" + rule + "\n  -- NORMAL --\n"
}

// remotePromptState's structural guards, one screen per guard.
func TestRemotePromptStateGuards(t *testing.T) {
	rule := strings.Repeat("─", 30)
	for _, tc := range []struct {
		what   string
		screen string
		vim    bool
		empty  bool
		code   string
	}{
		{what: "empty box", screen: idleScreen(""), empty: true},
		{what: "no rules at all", screen: "out\nmore output\n", code: "unrecognized"},
		{what: "a single rule", screen: "out\n" + rule + "\n  ? for shortcuts\n", code: "unrecognized"},
		{what: "draft", screen: idleScreen("half"), code: "draft"},
		{what: "bottom rule too far above the end", screen: farUpScreen(), code: "unrecognized"},
		// idleScreen's footer is one line; two more reach promptTailLines (3).
		{what: "tail exactly at promptTailLines", screen: idleScreen("") + "a\nb\n", empty: true},
		{what: "tail one over promptTailLines", screen: idleScreen("half") + "a\nb\nc\n", code: "unrecognized"},
		{what: "adjacent rules", screen: "out\n" + rule + "\n" + rule + "\n  ? for shortcuts\n", code: "unrecognized"},
		{what: "first inner line lacks the prompt glyph", screen: "out\n" + rule + "\n  1. Yes\n  2. No\n" + rule + "\n", code: "unrecognized"},
		{what: "vim off, NORMAL footer, draft", screen: normalFooterScreen("half"), code: "vim_normal"},
		{what: "vim off, NORMAL footer, empty box", screen: normalFooterScreen(""), code: "vim_normal"},
		{what: "vim on, INSERT, empty box", screen: vimInsertScreen(""), vim: true, empty: true},
		{what: "vim on, no INSERT footer, empty box", screen: idleScreen(""), vim: true, code: "vim_normal"},
	} {
		empty, code := remotePromptState(tc.screen, tc.vim)
		if empty != tc.empty || code != tc.code {
			t.Errorf("%s: got (%v, %q), want (%v, %q)", tc.what, empty, code, tc.empty, tc.code)
		}
	}
}

// newWebRemote derives vimMode/vimAssumed from claude's settings: with none
// readable it assumes vim (and says so); a parsed editorMode is taken as is.
// Not parallel: it sets HOME and CLAUDE_CONFIG_DIR.
func TestNewWebRemoteVimMode(t *testing.T) {
	for _, tc := range []struct {
		name          string
		file, content string
		// configDir points CLAUDE_CONFIG_DIR at an empty dir, so the file
		// written under HOME must be ignored.
		configDir bool
		// noHome sets HOME to "": os.UserHomeDir then fails on darwin/linux.
		noHome       bool
		vim, assumed bool
	}{
		{name: "no settings", vim: true, assumed: true},
		{name: "settings.json normal", file: filepath.Join(".claude", "settings.json"), content: `{"editorMode":"normal"}`},
		{name: ".claude.json vim", file: ".claude.json", content: `{"editorMode":"vim"}`, vim: true},
		{name: "empty CLAUDE_CONFIG_DIR hides HOME", file: ".claude.json", content: `{"editorMode":"vim"}`, configDir: true, vim: true, assumed: true},
		{name: "no home dir", noHome: true, vim: true, assumed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			if tc.noHome {
				t.Setenv("HOME", "")
			}
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			if tc.configDir {
				t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			}
			if tc.file != "" {
				p := filepath.Join(home, tc.file)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := newWebRemote(testFleet(), defaultConfig(), testRemoteToken, nil)
			if r.vimMode != tc.vim || r.vimAssumed != tc.assumed {
				t.Errorf("vimMode, vimAssumed = %v, %v; want %v, %v", r.vimMode, r.vimAssumed, tc.vim, tc.assumed)
			}
		})
	}
}

// When vim mode is only assumed (no claude settings readable), the
// vim_normal refusal says so.
func TestRemoteSendVimAssumedMessage(t *testing.T) {
	s := idleSession()
	r, ft, h := newTestRemote(t, testFleet(s), nil)
	r.vimMode = true
	r.vimAssumed = true
	ft.screens["%1"] = idleScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "vim_normal" {
		t.Fatalf("got %d %s, want 409 vim_normal", rec.Code, rec.Body)
	}
	var e remoteErrorBody
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if !strings.Contains(e.Message, "assumes vim mode") {
		t.Errorf("message %q does not say vim mode is assumed", e.Message)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("calls = %q, want none", got)
	}
}

// One send per episode: a second send for the same name+episode is refused
// as "moved" even before the session publishes its new state. Keys are not
// covered (a multi-question dialog keeps one episode across its questions):
// they rely on the episode check alone.
func TestRemoteAnsweredEpisodeIsNotAnsweredTwice(t *testing.T) {
	t.Run("send", func(t *testing.T) {
		s := idleSession()
		fleet := testFleet(s)
		_, ft, h := newTestRemote(t, fleet, nil)
		ft.screens["%1"] = idleScreen("")
		send := func(sess swSession) *httptest.ResponseRecorder {
			return remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
				remoteSendReq{Name: "a", Episode: webRemoteEpisode(sess), Text: "go"})
		}
		if rec := send(s); rec.Code != http.StatusOK {
			t.Fatalf("first send: %d %s", rec.Code, rec.Body)
		}
		if rec := send(s); rec.Code != http.StatusConflict || remoteCode(t, rec) != "moved" {
			t.Fatalf("resend: got %d %s, want 409 moved", rec.Code, rec.Body)
		}
		if got := ft.log(); len(got) != 2 {
			t.Fatalf("resend wrote: %q", got)
		}
		// A new episode is a new question.
		next := s
		next.Since = rt0.Add(time.Minute)
		fleet.publish(swSnapshot{Sessions: []swSession{next}}, RateLimits{}, false, nil, rt0)
		if rec := send(next); rec.Code != http.StatusOK {
			t.Fatalf("send in the next episode: %d %s", rec.Code, rec.Body)
		}
		if got := ft.log(); len(got) != 4 {
			t.Fatalf("calls = %q, want two full sends", got)
		}
	})
	t.Run("keys are never refused as answered", func(t *testing.T) {
		s := idleSession()
		s.State = "Awaiting"
		_, ft, h := newTestRemote(t, testFleet(s), nil)
		ft.screens["%1"] = dialogScreen()
		keys := []string{"Down", "Up", "Tab", "BTab", "Space", "1", "1", "2", "Enter", "Enter", "Escape"}
		var want []string
		for _, k := range keys {
			rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken,
				remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: k})
			if rec.Code != http.StatusOK {
				t.Errorf("%s: got %d %s, want 200", k, rec.Code, rec.Body)
			}
			want = append(want, "keys %1 "+k)
		}
		if got := ft.log(); !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %q, want %q", got, want)
		}
	})
	t.Run("a key does not block a send", func(t *testing.T) {
		s := idleSession()
		_, ft, h := newTestRemote(t, testFleet(s), nil)
		ft.screens["%1"] = idleScreen("")
		if rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken,
			remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "1"}); rec.Code != http.StatusOK {
			t.Fatalf("key: %d %s", rec.Code, rec.Body)
		}
		if rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go"}); rec.Code != http.StatusOK {
			t.Fatalf("send after a key in the same episode: %d %s, want 200", rec.Code, rec.Body)
		}
	})
}

// A digit or Enter can move a dialog on to its next question in the same
// episode, so the chips drafted for the old question are dropped: the next
// poll shows pending with no items rather than replies to a question that is
// gone. Keys that only move the cursor, and keys that never reached the pane,
// leave the chips alone.
func TestRemoteKeyDropsSuggestions(t *testing.T) {
	for _, tc := range []struct {
		what    string
		state   string
		key     string
		failKey bool
		code    int
		drops   bool
	}{
		{"a digit picks an option", "Tool:AskUserQuestion", "1", false, http.StatusOK, true},
		{"Enter confirms the option", "Tool:AskUserQuestion", "Enter", false, http.StatusOK, true},
		{"Down only moves the cursor", "Tool:AskUserQuestion", "Down", false, http.StatusOK, false},
		{"a key tmux failed to send", "Tool:AskUserQuestion", "1", true, http.StatusBadGateway, false},
		// No dialog is open, so there is no question for the key to move on:
		// the reply chips stay and no new billed call starts.
		{"Enter at an idle prompt", "Idle", "Enter", false, http.StatusOK, false},
		{"a digit at an idle prompt", "Idle", "1", false, http.StatusOK, false},
	} {
		s := idleSession()
		s.State = tc.state
		// In a dialog the chips are option picks, so they carry a Key; at an
		// idle prompt they are text replies.
		chip := remoteSuggestion{Label: "postgres", Key: "1"}
		screen := dialogScreen()
		if !remoteDialog(tc.state) {
			chip = remoteSuggestion{Label: "run tests", Text: "run the tests"}
			screen = idleScreen("")
		}
		gen := &fakeSuggester{out: []remoteSuggestion{chip}}
		r, ft, h := newTestRemote(t, testFleet(s), gen)
		// A frozen clock keeps the post-key hold from expiring mid-test.
		clock := &fakeClock{t: rt0}
		r.suggest.now = clock.now
		ft.screens["%1"] = screen

		decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
		waitFor(t, "suggestions for a", func() bool { return r.suggest.get(s).Status == suggestStatusReady })
		v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
		if v.Suggestions.Status != suggestStatusReady || len(v.Suggestions.Items) != 1 {
			t.Fatalf("%s: before the key: suggestions = %+v, want ready with one item", tc.what, v.Suggestions)
		}

		if tc.failKey {
			ft.set(func(f *fakeRemoteTmux) { f.failKeys = map[string]bool{tc.key: true} })
		}
		rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken,
			remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: tc.key})
		if rec.Code != tc.code {
			t.Fatalf("%s: key: got %d %s, want %d", tc.what, rec.Code, rec.Body, tc.code)
		}
		v = decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
		if tc.drops {
			if v.Suggestions.Status != suggestStatusPending || len(v.Suggestions.Items) != 0 {
				t.Errorf("%s: after the key: suggestions = %+v, want pending with no items", tc.what, v.Suggestions)
			}
			continue
		}
		if v.Suggestions.Status != suggestStatusReady || len(v.Suggestions.Items) != 1 {
			t.Errorf("%s: after the key: suggestions = %+v, want still ready with one item", tc.what, v.Suggestions)
		}
		if gen.count() != 1 {
			t.Errorf("%s: suggest calls = %d, want 1 (the chips kept, not redrafted)", tc.what, gen.count())
		}
	}
}

// A send to a session mid-turn (not waiting) with an empty prompt types and
// submits: claude queues the message for after the turn.
func TestRemoteSendToBusySession(t *testing.T) {
	s := idleSession()
	s.State = "Thinking"
	if isWaiting(s.State) {
		t.Fatalf("%q counts as waiting; pick a busy state", s.State)
	}
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "also check the docs"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s, want 200", rec.Code, rec.Body)
	}
	want := []string{"type %1 also check the docs", "keys %1 Enter"}
	if got := ft.log(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

// A two-question AskUserQuestion dialog is ONE episode (one state, one
// Since) across both questions: answering the first with a digit must not
// lock out the second digit or the final Enter that submits.
func TestRemoteMultiQuestionDialogKeys(t *testing.T) {
	s := idleSession()
	s.State = "Tool:AskUserQuestion"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = dialogScreen()
	for _, k := range []string{"1", "2", "Enter"} {
		rec := remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken,
			remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: k})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: got %d %s, want 200 (same episode, next question)", k, rec.Code, rec.Body)
		}
	}
	want := []string{"keys %1 1", "keys %1 2", "keys %1 Enter"}
	if got := ft.log(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

// A write that failed is not an answer: the phone can retry it in the same
// episode once tmux is back.
func TestRemoteRetryAfterFailure(t *testing.T) {
	t.Run("key", func(t *testing.T) {
		s := idleSession()
		s.State = "Awaiting"
		_, ft, h := newTestRemote(t, testFleet(s), nil)
		ft.screens["%1"] = dialogScreen()
		press := func() *httptest.ResponseRecorder {
			return remoteDo(t, h, "POST", "/api/remote/key", testRemoteToken,
				remoteKeyReq{Name: "a", Episode: webRemoteEpisode(s), Key: "1"})
		}
		ft.set(func(f *fakeRemoteTmux) { f.failKeys = map[string]bool{"*": true} })
		if rec := press(); rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "tmux" {
			t.Fatalf("failing press: got %d %s, want 502 tmux", rec.Code, rec.Body)
		}
		ft.set(func(f *fakeRemoteTmux) { f.failKeys = nil })
		if rec := press(); rec.Code != http.StatusOK {
			t.Fatalf("retry: got %d %s, want 200", rec.Code, rec.Body)
		}
		if got := ft.log(); !reflect.DeepEqual(got, []string{"keys %1 1"}) {
			t.Fatalf("calls = %q, want the retried press only", got)
		}
	})
	t.Run("send whose type failed", func(t *testing.T) {
		s := idleSession()
		_, ft, h := newTestRemote(t, testFleet(s), nil)
		ft.screens["%1"] = idleScreen("")
		send := func() *httptest.ResponseRecorder {
			return remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
				remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go"})
		}
		ft.set(func(f *fakeRemoteTmux) { f.failType = true })
		if rec := send(); rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "partial" {
			t.Fatalf("failing send: got %d %s, want 502 partial", rec.Code, rec.Body)
		}
		ft.set(func(f *fakeRemoteTmux) { f.failType = false })
		rec := send()
		if rec.Code == http.StatusConflict && remoteCode(t, rec) == "moved" {
			t.Fatalf("retry refused as moved: the failed send was recorded as answered")
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("retry: got %d %s, want 200", rec.Code, rec.Body)
		}
	})
}

// After the Esc that closed a dialog the screen behind it is re-read: a vim
// NORMAL box or an unrecognised screen stops the send with its own code,
// saying the dialog is already gone, and nothing is typed.
func TestRemoteSendDismissedIntoAnUnusablePrompt(t *testing.T) {
	for _, tc := range []struct {
		what   string
		vim    bool
		screen string
		code   string
	}{
		{"vim NORMAL", true, idleScreen(""), "vim_normal"},
		{"unrecognized", false, "Running the tests…\n", "unrecognized"},
	} {
		s := idleSession()
		s.State = "Asking"
		r, ft, h := newTestRemote(t, testFleet(s), nil)
		r.vimMode = tc.vim
		ft.screens["%1"] = dialogScreen()
		ft.escapeScreen = tc.screen
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "use postgres", Escape: true, Replace: true})
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != tc.code {
			t.Errorf("%s: got %d %s, want 409 %s", tc.what, rec.Code, rec.Body, tc.code)
			continue
		}
		var e remoteErrorBody
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		if !strings.Contains(e.Message, "dialog dismissed, but") {
			t.Errorf("%s: message %q does not say the dialog was dismissed", tc.what, e.Message)
		}
		want := []string{"keys %1 Escape"}
		if tc.vim {
			want = append(want, "keys %1 i") // the empty NORMAL box gets its "i"
		}
		if got := ft.log(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: calls = %q, want %q", tc.what, got, want)
		}
	}
}

// The answered record for a session that left the fleet is dropped at the
// next queue poll: a session that comes back (same name, same episode) can
// be sent to again.
func TestRemoteQueuePrunesAnswered(t *testing.T) {
	s := idleSession()
	fleet := testFleet(s)
	_, ft, h := newTestRemote(t, fleet, nil)
	ft.screens["%1"] = idleScreen("")
	send := func() *httptest.ResponseRecorder {
		return remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go"})
	}
	if rec := send(); rec.Code != http.StatusOK {
		t.Fatalf("first send: %d %s", rec.Code, rec.Body)
	}
	fleet.publish(swSnapshot{}, RateLimits{}, false, nil, rt0)
	if rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("queue: %d %s", rec.Code, rec.Body)
	}
	fleet.publish(swSnapshot{Sessions: []swSession{s}}, RateLimits{}, false, nil, rt0)
	if rec := send(); rec.Code != http.StatusOK {
		t.Fatalf("send after the prune: got %d %s, want 200", rec.Code, rec.Body)
	}
}

// A defer whose tmux call fails answers 502 tmux.
func TestRemoteDeferTmuxFailure(t *testing.T) {
	_, ft, h := newTestRemote(t, testFleet(idleSession()), nil)
	ft.set(func(f *fakeRemoteTmux) { f.failRun = true })
	rec := remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "a", On: true})
	if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "tmux" {
		t.Fatalf("got %d %s, want 502 tmux", rec.Code, rec.Body)
	}
}

// A single line goes in through send-keys -l: shell metacharacters and a
// leading dash arrive literally, with no paste brackets. Empty text is an
// error, not a no-op.
func TestExecRemoteTmuxTypeTextSingleLine(t *testing.T) {
	pane := tmuxIsolated(t, `printf '\033[?2004h'; stty raw -echo; echo READY; exec cat -v`)
	tm := execRemoteTmux{}
	waitFor(t, "the pane to be ready", func() bool {
		s, err := tm.capture(pane, false, 0)
		return err == nil && strings.Contains(s, "READY")
	})
	if err := tm.typeText(pane, "-x; ls"); err != nil {
		t.Fatalf("typeText: %v", err)
	}
	if err := tm.keys(pane, "C-j"); err != nil {
		t.Fatal(err)
	}
	var screen string
	waitFor(t, "the text to show", func() bool {
		s, err := tm.capture(pane, false, 0)
		screen = s
		return err == nil && strings.Contains(s, "-x; ls")
	})
	if strings.Contains(screen, "200~") || strings.Contains(screen, "201~") {
		t.Fatalf("pane shows:\n%s\nwant the line typed literally, without paste brackets", screen)
	}
	if err := tm.typeText(pane, ""); err == nil {
		t.Fatal("typeText of empty text: want an error")
	}
}

// The defer reason is shown at the desk and on the phone: control characters
// are refused, and so is a reason over remoteDeferReasonMaxRunes.
func TestRemoteDeferReason(t *testing.T) {
	_, ft, h := newTestRemote(t, testFleet(idleSession()), nil)
	for _, reason := range []string{"ci\x1b[2J", "ding\x07", "a\u009bb"} {
		rec := remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "a", On: true, Reason: reason})
		if rec.Code != http.StatusBadRequest || remoteCode(t, rec) != "control" {
			t.Errorf("reason %q: got %d %s, want 400 control", reason, rec.Code, rec.Body)
		}
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("refused defers ran tmux: %q", got)
	}
	long := strings.Repeat("é", remoteDeferReasonMaxRunes+1)
	rec := remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "a", On: true, Reason: long})
	if rec.Code != http.StatusBadRequest || remoteCode(t, rec) != "long" {
		t.Fatalf("long reason: got %d %s, want 400 long", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("refused long reason ran tmux: %q", got)
	}
	// At the cap (counted in runes, not bytes) it goes through whole.
	atCap := strings.Repeat("é", remoteDeferReasonMaxRunes)
	rec = remoteDo(t, h, "POST", "/api/remote/defer", testRemoteToken, remoteDeferReq{Name: "a", On: true, Reason: atCap})
	if rec.Code != http.StatusOK {
		t.Fatalf("reason at the cap: got %d %s", rec.Code, rec.Body)
	}
	want := "run " + strings.Join(deferArgs("%0", true, atCap), " ")
	if got := ft.log(); len(got) != 1 || got[0] != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

// Every error code the page branches on is one the server emits, and the
// page's send and key calls carry an episode field, which the server
// requires for everything but Escape.
func TestRemotePageAndServerAgreeOnCodes(t *testing.T) {
	page := string(webRemoteHTML)
	src, err := os.ReadFile("webremote.go")
	if err != nil {
		t.Fatal(err)
	}
	control, err := os.ReadFile("webcontrol.go")
	if err != nil {
		t.Fatal(err)
	}
	src = append(src, control...)
	// "episode" and "control" are emitted too, but the page has no special
	// handling for them: they reach the user through the generic error toast.
	for _, code := range []string{"token", "not_allowed", "setup", "draft", "dismissed_draft", "dialog", "moved", "partial",
		"vim_normal", "unrecognized", "not_cleared"} {
		if !strings.Contains(page, "'"+code+"'") {
			t.Errorf("the page never checks for code %q", code)
		}
		if !strings.Contains(string(src), `"`+code+`"`) {
			t.Errorf("webremote.go and webcontrol.go never emit code %q", code)
		}
	}
	for _, path := range []string{"send", "key"} {
		re := regexp.MustCompile(`api\('/api/remote/` + path + `',\s*\{[^}]*\bepisode\b`)
		if !re.MatchString(page) {
			t.Errorf("the page's %s call does not carry an episode", path)
		}
	}
	if strings.Contains(page, "Haiku had nothing to suggest") || !strings.Contains(page, "Nothing to suggest for this one.") {
		t.Error("the empty-suggestions note should read \"Nothing to suggest for this one.\"")
	}
}

// The page's End/Force end button posts to /api/remote/end, and its
// Force end offer agrees with the server's force gate state by state: a
// button the server would refuse as busy (or one hidden where force would
// work) is a page that lies about what it can do.
func TestRemotePageEndButton(t *testing.T) {
	page := string(webRemoteHTML)
	for _, want := range []string{`id="endBtn"`, "api('/api/remote/end', { name, force })", "'Force end…'", "'End session'"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	// The head drops a request older than endRequestMaxAge; the page's
	// "did not end" follow-up must come after the last moment one can commit,
	// with at least 5s to spare for the commit to show in a poll.
	fu := regexp.MustCompile(`const END_FOLLOWUP_MS = (\d+);`).FindStringSubmatch(page)
	if fu == nil {
		t.Fatal("END_FOLLOWUP_MS not found in the page")
	}
	if ms, _ := strconv.Atoi(fu[1]); time.Duration(ms)*time.Millisecond-endRequestMaxAge < 5*time.Second {
		t.Errorf("END_FOLLOWUP_MS = %sms, want at least 5s more than endRequestMaxAge (%v)", fu[1], endRequestMaxAge)
	}
	// The backstop has no exiting case of its own: a non-blind first fire
	// implies a poll (and settleEndPending) after watchEnd, which holds only
	// while the first follow-up outlasts the staleness window.
	st := regexp.MustCompile(`const END_STALE_MS = (\d+);`).FindStringSubmatch(page)
	if st == nil {
		t.Fatal("END_STALE_MS not found in the page")
	}
	fuMS, _ := strconv.Atoi(fu[1])
	if stMS, _ := strconv.Atoi(st[1]); fuMS <= stMS {
		t.Errorf("END_FOLLOWUP_MS = %sms, want more than END_STALE_MS (%sms)", fu[1], st[1])
	}
	// Once exiting shows, the head may wait teardownExitTimeout for claude to
	// quit, then teardownKillTimeout for its kill of the tmux session to land,
	// before it aborts; the re-armed backstop must outlast both waits.
	ex := regexp.MustCompile(`const END_EXITING_FOLLOWUP_MS = (\d+);`).FindStringSubmatch(page)
	if ex == nil {
		t.Fatal("END_EXITING_FOLLOWUP_MS not found in the page")
	}
	if ms, _ := strconv.Atoi(ex[1]); time.Duration(ms)*time.Millisecond <= teardownExitTimeout+teardownKillTimeout {
		t.Errorf("END_EXITING_FOLLOWUP_MS = %sms, want more than teardownExitTimeout + teardownKillTimeout (%v)",
			ex[1], teardownExitTimeout+teardownKillTimeout)
	}
	// The follow-up's logic is run for real in TestRemotePageEndFollowupJS;
	// these pin only the wiring around it that the harness doesn't run.
	for _, want := range []string{
		"Background agents and shells it is running stop too.",
		// Force types C-u before /exit, so a draft at the desk goes.
		"A one-line draft in the prompt at the desk is erased first; a longer draft, or one that cannot be cleared, stops the force end with nothing submitted.",
		// The lobby's headless list reaches the page for endedToast.
		"S.headless = q.headless || [];",
		// The button taps through onEndTap for the session on screen
		// (onEndTap, its sheets and sendEnd are run in
		// TestRemotePageEndFollowupJS).
		"$('endBtn').onclick = () => { const s = byName(S.current); if (s) onEndTap(s); };",
		// renderComposer shows or hides the button for the session on screen
		// (renderEndBtn itself is run in TestRemotePageEndFollowupJS).
		"renderEndBtn($('endBtn'), s);",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	// The skew allowance must be generous (lobby and phone are usually
	// different machines), and the give-up cap about two minutes.
	for _, c := range []struct {
		name     string
		min, max time.Duration
	}{
		{"END_CLOCK_SKEW_MS", 5 * time.Second, 30 * time.Second},
		{"END_GIVEUP_MS", 90 * time.Second, 3 * time.Minute},
	} {
		v := regexp.MustCompile(`const ` + c.name + ` = (\d+);`).FindStringSubmatch(page)
		if v == nil {
			t.Fatalf("%s not found in the page", c.name)
		}
		if ms, _ := strconv.Atoi(v[1]); time.Duration(ms)*time.Millisecond < c.min || time.Duration(ms)*time.Millisecond > c.max {
			t.Errorf("%s = %sms, want between %v and %v", c.name, v[1], c.min, c.max)
		}
	}
	// The page's End session offer is the server's end gate: not blocked,
	// closing ready and waiting && !dialog, which must be exactly
	// remoteEndAllowed. A blocked session offers neither verb.
	for _, want := range []string{"if (s.closing === 'exiting' || s.blocked) return '';",
		"if (s.closing === 'ready' && s.waiting && !s.dialog) return 'end';"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page's endMode lacks %s", want)
		}
	}
	for _, st := range []string{"Idle", "Thinking", "Awaiting", "Error", "Compacting", "Asking", "Tool:AskUserQuestion",
		"Starting", "Tool:Bash", "Background:2", "Unsure:1", blockedPublishPrefix + blockedAccount, webStateWord(""), "Weird"} {
		_, blocked := publishedBlocked(st)
		page := isWaiting(st) && !remoteDialog(st) && !blocked
		kind, known := publishedStateKind(st)
		if server := known && remoteEndAllowed(kind); page != server {
			t.Errorf("state %q: page offers end = %v, server accepts end = %v", st, page, server)
		}
	}
	m := regexp.MustCompile(`const FORCE_RESTING = new Set\(\[([^\]]*)\]\)`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("FORCE_RESTING not found in the page")
	}
	resting := map[string]bool{}
	for _, q := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(m[1], -1) {
		resting[q[1]] = true
	}
	pm := regexp.MustCompile(`const forceRests = st => .*`).FindString(page)
	var prefixes []string
	for _, q := range regexp.MustCompile(`startsWith\('([^']*)'\)`).FindAllStringSubmatch(pm, -1) {
		prefixes = append(prefixes, q[1])
	}
	pageForce := func(st string) bool {
		if resting[st] {
			return true
		}
		for _, p := range prefixes {
			if strings.HasPrefix(st, p) {
				return true
			}
		}
		return false
	}
	for _, st := range []string{"Idle", "Thinking", "Awaiting", "Error", "Compacting", "Asking", "Tool:AskUserQuestion",
		"Starting", "Tool:Bash", "Background:2", "Unsure:1", blockedPublishPrefix + blockedAccount, webStateWord(""), "Weird"} {
		kind, known := publishedStateKind(st)
		server := known && remoteForceAllowed(kind)
		_, blocked := publishedBlocked(st)
		if got := pageForce(st) && !blocked; got != server {
			t.Errorf("state %q: page offers force = %v, server accepts force = %v", st, got, server)
		}
	}
}

// A tab goes in through the paste path, not send-keys -l (where tmux would
// read it as a key): it arrives as a literal tab inside the paste brackets.
func TestExecRemoteTmuxTypeTextTab(t *testing.T) {
	pane := tmuxIsolated(t, `printf '\033[?2004h'; stty raw -echo; echo READY; exec cat -v`)
	tm := execRemoteTmux{}
	waitFor(t, "the pane to be ready", func() bool {
		s, err := tm.capture(pane, false, 0)
		return err == nil && strings.Contains(s, "READY")
	})
	if err := tm.typeText(pane, "a\tb"); err != nil {
		t.Fatalf("typeText: %v", err)
	}
	if err := tm.keys(pane, "C-j"); err != nil {
		t.Fatal(err)
	}
	var screen string
	waitFor(t, "the paste to show", func() bool {
		s, err := tm.capture(pane, false, 0)
		screen = s
		return err == nil && strings.Contains(s, "201~")
	})
	// cat -v leaves a tab as a tab, and the capture may expand it to spaces:
	// either way it must sit inside the paste brackets.
	if want := regexp.MustCompile(`\^\[\[200~a[\t ]+b\^\[\[201~`); !want.MatchString(screen) {
		t.Fatalf("pane shows:\n%s\nwant one bracketed paste of a<tab>b", screen)
	}
	if bufs := tmuxRemoteBuffers(t); len(bufs) != 0 {
		t.Fatalf("paste buffers left behind: %q", bufs)
	}
}

// remoteDialog is what marks a session's screen as a picker: the page shows
// option chips, send refuses to type over it, and keys can move it on.
func TestRemoteDialogStates(t *testing.T) {
	for _, tc := range []struct {
		state  string
		dialog bool
	}{
		{"Asking", true},
		{"Tool:AskUserQuestion", true},
		{"Awaiting", true},
		{"Idle", false},
		{"Thinking", false},
	} {
		s := idleSession()
		s.State = tc.state
		if got := toRemoteSession(s, 0).Dialog; got != tc.dialog {
			t.Errorf("%s: Dialog = %v, want %v", tc.state, got, tc.dialog)
		}
	}
}

// An Awaiting picker (a permission prompt) is a dialog too: a send without
// escape is refused rather than typed into it.
func TestRemoteSendIntoAwaitingDialog(t *testing.T) {
	s := idleSession()
	s.State = "Awaiting"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = dialogScreen()
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "yes", Escape: false})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "dialog" {
		t.Fatalf("got %d %s, want 409 dialog", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Fatalf("calls = %q, want none", got)
	}
}

// With a suggester configured the queue tells the page to show chips.
func TestRemoteQueueReportsSuggest(t *testing.T) {
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "x", Text: "x"}}}
	_, _, h := newTestRemote(t, testFleet(idleSession()), gen)
	rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	var v remoteQueueView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !v.Suggest {
		t.Errorf("suggest = false, want true with a suggester")
	}
}

// Every API answer, served or refused, is uncacheable and unframeable: the
// responses carry screen text and drive the token-gated controls.
func TestRemoteAPIHeaders(t *testing.T) {
	check := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		for k, want := range map[string]string{
			"Cache-Control":          "no-store",
			"X-Content-Type-Options": "nosniff",
			"X-Frame-Options":        webFrameOptions,
		} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("%s: %s = %q, want %q", what, k, got, want)
			}
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("%s: Content-Security-Policy = %q, want frame-ancestors 'none'", what, csp)
		}
	}
	s := idleSession()
	for _, rt := range remoteRoutes(s) {
		what := rt.method + " " + rt.path
		_, ft, h := newTestRemote(t, testFleet(s), nil)
		ft.screens["%1"] = idleScreen("")
		rec := remoteDoRaw(t, h, rt.method, rt.path, "Bearer "+testRemoteToken, routeBody(t, rt))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: got %d %s, want 200", what, rec.Code, rec.Body)
		}
		check(what, rec)
		rec = remoteDoRaw(t, h, rt.method, rt.path, "Bearer wrong", routeBody(t, rt))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: bad token: got %d %s, want 401", what, rec.Code, rec.Body)
		}
		check(what+" (401)", rec)
	}
}

// The page renders screen text and session names that come from panes: it
// must build the DOM with textContent, never by parsing HTML strings.
func TestRemotePageNeverParsesHTML(t *testing.T) {
	page := string(webRemoteHTML)
	for _, banned := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write"} {
		if strings.Contains(page, banned) {
			t.Errorf("webremote.html uses %s", banned)
		}
	}
}

func TestBuildRemoteFocus(t *testing.T) {
	// The page reads the escape-stripped -e capture, so test from the ansi fixture.
	screen := remoteScreenText(readFixture(t, "dialog_ask_single_ansi.txt"), remoteScreenLines)
	f := buildRemoteFocus(screen, "ignored: a dialog wins")
	if f == nil || f.Kind != "ask" || f.Text != "Which colour do you choose?" {
		t.Fatalf("ask focus = %+v", f)
	}
	if len(f.Options) < 3 || f.Options[0] != (remoteFocusRow{N: 1, Label: "Red", Desc: "Choose red"}) || f.Options[2] != (remoteFocusRow{N: 3, Label: "Blue", Desc: "Choose blue"}) {
		t.Errorf("ask options = %+v", f.Options)
	}

	permit := buildRemoteFocus(remoteScreenText(readFixture(t, "dialog_permit_bash_ansi.txt"), remoteScreenLines), "")
	if permit == nil || permit.Kind != "permit" || permit.Text == "" || len(permit.Options) == 0 {
		t.Errorf("permit focus = %+v", permit)
	}

	msg := buildRemoteFocus(idleScreen(""), "  Tests pass. Merge it?  ")
	if msg == nil || msg.Kind != "message" || msg.Text != "Tests pass. Merge it?" || len(msg.Options) != 0 {
		t.Errorf("message focus = %+v", msg)
	}
	if got := buildRemoteFocus(idleScreen(""), ""); got != nil {
		t.Errorf("no dialog, no text: focus = %+v, want nil", got)
	}
}

func TestRemoteTranscriptCache(t *testing.T) {
	path := t.TempDir() + "/t.jsonl"
	if err := os.WriteFile(path, []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	c := &remoteTranscriptCache{read: func(string) remoteTranscriptView {
		reads++
		return remoteTranscriptView{LastText: fmt.Sprint("read ", reads)}
	}}
	for i := 0; i < 3; i++ {
		c.get(path)
	}
	if reads != 1 {
		t.Fatalf("unchanged file: %d reads, want 1", reads)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("more\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if v := c.get(path); reads != 2 || v.LastText != "read 2" {
		t.Fatalf("appended file: %d reads, view %+v", reads, v)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if v := c.get(path); reads != 2 || v.LastText != "" || len(v.Context.Items) != 0 {
		t.Fatalf("deleted file: %d reads, view %+v", reads, v)
	}
}

func TestRemoteSessionContext(t *testing.T) {
	r, ft, h := newTestRemote(t, testFleet(idleSession()), nil)
	ft.screens["%1"] = idleScreen("")
	r.transcript = func(pane string) remoteTranscriptView {
		if pane != "%1" {
			t.Errorf("pane %q", pane)
		}
		return remoteTranscriptView{Context: remoteContextView{Items: []remoteContextItem{
			{Kind: "prompt", Text: "fix it"}, {Kind: "text", Text: "done"},
		}}}
	}
	v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if v.Context == nil || len(v.Context.Items) != 2 || v.Context.Items[1].Text != "done" {
		t.Fatalf("context: %+v", v.Context)
	}
}

// With no dialog on screen, the transcript's LastText becomes the message focus.
func TestRemoteSessionMessageFocus(t *testing.T) {
	r, ft, h := newTestRemote(t, testFleet(idleSession()), nil)
	ft.screens["%1"] = idleScreen("")
	r.transcript = func(string) remoteTranscriptView {
		return remoteTranscriptView{LastText: "Tests pass. Merge it?"}
	}
	v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil))
	if v.Focus == nil || v.Focus.Kind != "message" || v.Focus.Text != "Tests pass. Merge it?" {
		t.Fatalf("focus = %+v, want message %q", v.Focus, "Tests pass. Merge it?")
	}
}

func TestRemoteSessionNoContext(t *testing.T) {
	r, ft, h := newTestRemote(t, testFleet(idleSession()), nil)
	ft.screens["%1"] = idleScreen("")
	r.transcript = func(string) remoteTranscriptView {
		return remoteTranscriptView{Context: remoteContextView{Truncated: true}}
	}
	rec := remoteDo(t, h, "GET", "/api/remote/session?name=a", testRemoteToken, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"context"`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

// endCalls is the end-request writes the fake tmux saw, minus their trailing
// timestamp, so a test compares the target and verb without a clock.
func endCalls(ft *fakeRemoteTmux) []string {
	var out []string
	for _, c := range ft.log() {
		f := strings.Fields(c)
		if len(f) > 1 {
			f = f[:len(f)-1]
		}
		out = append(out, strings.Join(f, " "))
	}
	return out
}

func TestRemoteEnd(t *testing.T) {
	mk := func(name, state, closing string) swSession {
		return swSession{Name: name, State: state, Since: rt0, Closing: closing, ClaudePane: "%1", HeadPane: "%0", Context: -1}
	}
	noHead := mk("nohead", "Idle", "ready")
	noHead.HeadPane = ""
	noPanes := swSession{Name: "bare", State: "Idle", Since: rt0, Closing: "ready", Context: -1}
	fleet := testFleet(
		mk("plain", "Idle", ""),
		mk("blocked", "Idle", "blocked"),
		mk("blockedask", "Asking", "blocked"),
		mk("direct", "Idle", "direct"),
		mk("ready", "Idle", "ready"),
		mk("readybusy", "Thinking", "ready"),
		mk("readyask", "Asking", "ready"),
		mk("busy", "Thinking", ""),
		mk("errored", "Error", ""),
		mk("bg", "Background:2", ""),
		mk("unsure", "Unsure:1", ""),
		mk("compacting", "Compacting", ""),
		mk("tooling", "Tool:Bash", ""),
		mk("starting", "Starting", ""),
		mk("exiting", "Idle", "exiting"),
		mk("unknown", "", ""),
		mk("readyawait", "Awaiting", "ready"),
		mk("awaiting", "Awaiting", ""),
		mk("readyerr", "Error", "ready"),
		mk("readystarting", "Starting", "ready"),
		mk("account", "Blocked:account", "ready"),
		noHead, noPanes,
	)
	_, ft, h := newTestRemote(t, fleet, nil)
	set := func(verb string) string {
		return "run set-option -t %0 -u " + endResultOption + " ; set-option -t %0 " + endRequestOption + " " + verb
	}
	cases := []struct {
		name   string
		force  bool
		status int
		code   string
		call   string
	}{
		{"ghost", false, 404, "gone", ""},
		{"bare", false, 409, "nohead", ""},
		{"bare", true, 409, "nohead", ""},
		{"exiting", false, 409, "exiting", ""},
		{"exiting", true, 409, "exiting", ""},
		{"plain", false, 409, "notready", ""},
		{"blocked", false, 409, "notready", ""},
		{"direct", false, 409, "notready", ""},
		{"readybusy", false, 409, "busy", ""},
		{"readyask", false, 409, "busy", ""},
		{"ready", false, 200, "", set("end")},
		{"busy", true, 409, "busy", ""},
		{"readybusy", true, 409, "busy", ""},
		{"errored", true, 200, "", set("force")},
		{"bg", true, 200, "", set("force")},
		{"unsure", true, 200, "", set("force")},
		{"compacting", true, 409, "busy", ""},
		{"tooling", true, 409, "busy", ""},
		{"starting", true, 409, "busy", ""},
		{"plain", true, 200, "", set("force")},
		{"blocked", true, 200, "", set("force")},
		{"blockedask", true, 200, "", set("force")},
		{"direct", true, 200, "", set("force")},
		{"ready", true, 200, "", set("force")},
		// A state the head would not publish is refused rather than guessed at.
		{"unknown", true, 409, "unknownstate", ""},
		{"unknown", false, 409, "unknownstate", ""},
		// end mirrors the head's remoteEndAllowed: Idle only.
		{"readyawait", false, 409, "busy", ""},
		{"readyerr", false, 409, "busy", ""},
		{"readystarting", false, 409, "busy", ""},
		// Force on Awaiting (a trust or permission prompt) is accepted: the
		// head, which sees the screen, judges the trust prompt and refuses it
		// there with a verdict.
		{"awaiting", true, 200, "", set("force")},
		{"readyawait", true, 200, "", set("force")},
		// No head: nobody would read the request, so nothing is written, not
		// even through the claude pane.
		{"nohead", false, 409, "nohead", ""},
		{"nohead", true, 409, "nohead", ""},
		// The account dialog: both verbs refuse it as blocked, not busy
		// (waiting will not clear it).
		{"account", false, 409, "blocked", ""},
		{"account", true, 409, "blocked", ""},
	}
	for _, c := range cases {
		before := len(ft.log())
		rec := remoteDo(t, h, "POST", "/api/remote/end", testRemoteToken, remoteEndReq{Name: c.name, Force: c.force})
		if rec.Code != c.status || (c.code != "" && remoteCode(t, rec) != c.code) {
			t.Errorf("%s force=%v: got %d %s, want %d %s", c.name, c.force, rec.Code, rec.Body, c.status, c.code)
			continue
		}
		got := endCalls(ft)[before:]
		if c.call == "" && len(got) != 0 {
			t.Errorf("%s force=%v: tmux calls %q, want none", c.name, c.force, got)
		}
		if c.call != "" && (len(got) != 1 || got[0] != c.call) {
			t.Errorf("%s force=%v: calls %q, want %q", c.name, c.force, got, c.call)
		}
	}
	// The page shows the server's sentence, so it must name the way out.
	rec := remoteDo(t, h, "POST", "/api/remote/end", testRemoteToken, remoteEndReq{Name: "unknown", Force: true})
	var e remoteErrorBody
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if want := "unknown's state isn't recognised; end it from its status pane"; e.Message != want {
		t.Errorf("unknown state message = %q, want %q", e.Message, want)
	}
	// A blocked session names what it is blocked on.
	rec = remoteDo(t, h, "POST", "/api/remote/end", testRemoteToken, remoteEndReq{Name: "account", Force: true})
	e = remoteErrorBody{}
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if want := "account is on Claude Code's account dialog: answer it on its screen. Nothing was typed"; e.Message != want {
		t.Errorf("blocked message = %q, want %q", e.Message, want)
	}
	// Force on a session still starting says why, not just "busy".
	rec = remoteDo(t, h, "POST", "/api/remote/end", testRemoteToken, remoteEndReq{Name: "starting", Force: true})
	e = remoteErrorBody{}
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if want := "starting is still starting; wait for it to finish"; e.Message != want {
		t.Errorf("force while starting message = %q, want %q", e.Message, want)
	}
}

// A successful end returns the request's stamp, which is the very nanos
// written to tmux: the page keys the head's verdict by it.
func TestRemoteEndReturnsStamp(t *testing.T) {
	s := idleSession()
	s.Closing = "ready"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	rec := remoteDo(t, h, "POST", "/api/remote/end", testRemoteToken, remoteEndReq{Name: "a"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	var got remoteEndOK
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.OK || got.At == "" {
		t.Fatalf("response = %+v, want ok with a stamp", got)
	}
	// The stamp is a JSON string: a number this large loses its low digits
	// as a JavaScript float.
	if !strings.Contains(rec.Body.String(), `"at":"`+got.At+`"`) {
		t.Errorf("body = %s, want at as a string", rec.Body)
	}
	calls := ft.log()
	if len(calls) != 1 || !strings.HasSuffix(calls[0], endRequestOption+" end "+got.At) {
		t.Errorf("calls = %q, want the request stamped %s", calls, got.At)
	}
}

// The head's published verdict reaches the page on the queue's session row,
// parsed; a malformed or absent one is left off.
func TestRemoteQueueCarriesEndResult(t *testing.T) {
	refused := idleSession()
	refused.Closing = "ready"
	refused.EndResult = "1754700000123456789 refused the folder trust prompt is open"
	garbage := idleSession()
	garbage.Name = "b"
	garbage.EndResult = "nonsense"
	plain := idleSession()
	plain.Name = "c"
	_, _, h := newTestRemote(t, testFleet(refused, garbage, plain), nil)
	rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
	var v remoteQueueView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	byName := map[string]remoteSession{}
	for _, s := range v.Sessions {
		byName[s.Name] = s
	}
	want := &remoteEndResult{At: "1754700000123456789", Verdict: "refused", Reason: "the folder trust prompt is open"}
	if got := byName["a"].EndResult; got == nil || *got != *want {
		t.Errorf("a: end_result = %+v, want %+v", got, want)
	}
	for _, n := range []string{"b", "c"} {
		if got := byName[n].EndResult; got != nil {
			t.Errorf("%s: end_result = %+v, want none", n, got)
		}
	}
	if !strings.Contains(rec.Body.String(), `"end_result":{"at":"1754700000123456789","verdict":"refused","reason":"the folder trust prompt is open"}`) {
		t.Errorf("body lacks the end_result object: %s", rec.Body)
	}
}

// A malformed end result is logged once per value per session: the same
// value on the next poll is not, a new value is, and a readable or empty
// result clears the entry so the map holds only sessions still showing one.
func TestBadEndResultLoggedOnce(t *testing.T) {
	const n = "bad-end-result-test"
	t.Cleanup(func() { forgetBadEndResult(n) })
	steps := []struct {
		raw  string
		want bool
	}{
		{"nonsense", true},
		{"nonsense", false},
		{"other", true},
		{"other", false},
	}
	for i, st := range steps {
		if got := firstBadEndResult(n, st.raw); got != st.want {
			t.Errorf("step %d (%q): log = %v, want %v", i, st.raw, got, st.want)
		}
	}
	s := idleSession()
	s.Name = n
	s.EndResult = "1754700000123456789 refused fine"
	toRemoteSession(s, 0)
	if _, ok := badEndResults.Load(n); ok {
		t.Error("a readable end result left the entry in place")
	}
	if !firstBadEndResult(n, "other") {
		t.Error("the value logged before the readable one was not logged again")
	}
	s.EndResult = ""
	toRemoteSession(s, 0)
	if _, ok := badEndResults.Load(n); ok {
		t.Error("an empty end result left the entry in place")
	}
}

// A failed write of the end request is refused (502 tmux) and written to the
// warning log, naming the verb, the session and the head pane.
func TestRemoteEndTmuxFailure(t *testing.T) {
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	s := idleSession()
	s.Closing = "ready"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.set(func(f *fakeRemoteTmux) { f.failRun = true })
	rec := remoteDo(t, h, "POST", "/api/remote/end", testRemoteToken, remoteEndReq{Name: "a"})
	if rec.Code != http.StatusBadGateway || remoteCode(t, rec) != "tmux" {
		t.Fatalf("got %d %s, want 502 tmux", rec.Code, rec.Body)
	}
	w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
	lines := strings.Split(strings.TrimSpace(string(w)), "\n")
	want := "remote: end(force=false) for a: writing the request to " + s.HeadPane + " failed: tmux down"
	if len(lines) != 1 || !strings.Contains(lines[0], want) {
		t.Errorf("warning log = %q, want one line containing %q", w, want)
	}
}

// A write of the end request that timed out may still have landed, and the
// head would act on it: the answer is "unconfirmed" (504), the code the page
// already treats as watch-for-the-verdict (sendEnd), not a refusal, and the
// warning log says it may have landed.
func TestRemoteEndTmuxTimeoutIsUnconfirmed(t *testing.T) {
	warnDir := t.TempDir()
	t.Setenv(warnLogDirEnv, warnDir)
	s := idleSession()
	s.Closing = "ready"
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	timeout := fmt.Errorf("tmux set-option: signal: killed (%w after %v)", context.DeadlineExceeded, teardownTmuxTimeout)
	ft.set(func(f *fakeRemoteTmux) { f.runErr = timeout })
	rec := remoteDo(t, h, "POST", "/api/remote/end", testRemoteToken, remoteEndReq{Name: "a"})
	if rec.Code != http.StatusGatewayTimeout || remoteCode(t, rec) != "unconfirmed" {
		t.Fatalf("got %d %s, want 504 unconfirmed", rec.Code, rec.Body)
	}
	w, _ := os.ReadFile(filepath.Join(warnDir, warnLogName))
	lines := strings.Split(strings.TrimSpace(string(w)), "\n")
	want := "remote: end(force=false) for a: writing the request to " + s.HeadPane + " timed out; it may have landed"
	if len(lines) != 1 || !strings.Contains(lines[0], want) {
		t.Errorf("warning log = %q, want one line containing %q", w, want)
	}
}

// execRemoteTmux.run answers a command killed for its timeout with an error
// that wraps context.DeadlineExceeded (exec itself reports only the kill),
// which handleEnd reads as "may have landed".
func TestExecRemoteTmuxRunTimeoutWrapsDeadline(t *testing.T) {
	setTmuxTimeout(t, 200*time.Millisecond)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	err := execRemoteTmux{}.run([]string{"set-option", "-t", "%0", "@x", "1"})
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "tmux set-option") {
		t.Errorf("err = %v, want tmux's error wrapping context.DeadlineExceeded", err)
	}
}

func TestSwDetailLineMatchesParts(t *testing.T) {
	cases := []swSession{
		{Name: "orphan", From: "parent", Summary: "s", Prompt: "p"},
		{Name: "closing", Closing: "ready", Summary: "wrapping up"},
		{Name: "def", Deferred: true, DeferReason: "waiting on api", Summary: "s"},
		{Name: "plain", Topic: "t", Summary: "sum", Prompt: "prompt"},
		{Name: "bare"},
	}
	for _, s := range cases {
		for _, inline := range []bool{false, true} {
			var texts []string
			for _, p := range swDetailParts(s, inline) {
				texts = append(texts, p.Text)
			}
			want := strings.Join(texts, " · ")
			if got := ansi.Strip(swDetailLine(s, inline)); got != want {
				t.Errorf("%s inline=%v: line %q, parts %q", s.Name, inline, got, want)
			}
		}
	}
}

func TestRemoteSessionRowFacts(t *testing.T) {
	since := time.Unix(1700000000, 0)
	s := swSession{Name: "a", Priority: true, Account: "work", Stay: true, State: "Starting",
		Since: since, Depth: 1, TreePrefix: "└ ", FamilyColor: "aabbcc", Summary: "sum"}
	rs := toRemoteSession(s, 0)
	if !rs.Priority || !rs.Stay || !rs.Booting || rs.Depth != 1 ||
		rs.TreePrefix != "└ " || rs.SinceUnix != since.Unix() || rs.FamilyColor != "#aabbcc" {
		t.Errorf("row facts wrong: %+v", rs)
	}
	if !reflect.DeepEqual(rs.Badges, []remoteBadge{{"FIRST", "first"}}) {
		t.Errorf("badges = %+v", rs.Badges)
	}
	if len(rs.Detail) != 1 || rs.Detail[0].T != "sum" || rs.Detail[0].K != "text" {
		t.Errorf("detail = %+v", rs.Detail)
	}
	cases := []struct {
		name string
		s    swSession
		want []remoteBadge
	}{
		{"wait", swSession{Deferred: true, DeferWait: true}, []remoteBadge{{"WAIT", "defer"}}},
		{"defer", swSession{Deferred: true}, []remoteBadge{{"DEFER", "defer"}}},
		{"sleep", swSession{Deferred: true, Sleeping: true}, []remoteBadge{{"SLEEP", "sleep"}}},
		{"ready", swSession{Closing: "ready"}, []remoteBadge{{"READY", "close"}}},
		{"closing beats deferred", swSession{Closing: "ready", Deferred: true}, []remoteBadge{{"READY", "close"}}},
		{"priority+defer", swSession{Priority: true, Deferred: true, DeferWait: true}, []remoteBadge{{"FIRST", "first"}, {"WAIT", "defer"}}},
		{"priority+closing", swSession{Priority: true, Closing: "ready"}, []remoteBadge{{"FIRST", "first"}, {"READY", "close"}}},
		{"none", swSession{}, []remoteBadge{}},
	}
	for _, c := range cases {
		c.s.Name = "x"
		got := toRemoteSession(c.s, 0).Badges
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: badges = %+v, want %+v", c.name, got, c.want)
		}
	}
	if b, _ := json.Marshal(toRemoteSession(swSession{Name: "n"}, 0)); !strings.Contains(string(b), `"badges":[]`) {
		t.Errorf("badges not an empty array: %s", b)
	}
	if n := toRemoteSession(swSession{Name: "n"}, 0); n.SinceUnix != 0 {
		t.Errorf("plain: %+v", n)
	}
}

func TestWebRemoteRowAccount(t *testing.T) {
	multi := &webRemote{claude: ClaudeConfig{Accounts: map[string]ClaudeAccount{
		"work": {ConfigDir: "/w"}, "home": {},
	}}}
	if got := multi.rowAccount("work"); got != "work" {
		t.Errorf("named = %q", got)
	}
	if got := multi.rowAccount(""); got != "home" {
		t.Errorf("empty maps to the ~/.claude account, got %q", got)
	}
	if got := multi.rowAccount("nobody"); got != "" {
		t.Errorf("unknown = %q", got)
	}
	single := &webRemote{claude: ClaudeConfig{Accounts: map[string]ClaudeAccount{"only": {}}}}
	if got := single.rowAccount("only"); got != "" {
		t.Errorf("single mode = %q, want empty", got)
	}
}

// TestWebRemoteWideHasSwitchboard: the wide page draws the terminal
// switchboard when nothing is open, with the TUI's title and key footer.
func TestWebRemoteWideHasSwitchboard(t *testing.T) {
	page := string(webRemoteHTML)
	for _, want := range []string{
		"function renderSwitchboard(",
		"ondeck switchboard",
		"? keys · space conduct/standby · j/k select · enter jump · esc back · v preview · n new · d defer · D blocker · p first · / find · s sleep · T theme · R reload",
		// Drawn on LOBBY, not merely when no session is current.
		"function swShown() { return WIDE.matches && S.view === WebConductor.LOBBY; }",
		// The preview never starts suggestion drafting.
		"/api/remote/session?preview=1&name=",
		// The burn gauge, after 5h as the lobby draws it.
		"swMeterBar({ used_pct: b.burn.fill_pct, color: b.burn.color })",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// TestWebRemoteWideHasSessionView: the wide page draws an open session as
// the terminal's session head (head line, screen, answers, composer) with
// the session view's exact key footer.
func TestWebRemoteWideHasSessionView(t *testing.T) {
	page := string(webRemoteHTML)
	for _, want := range []string{
		"function renderSessionView(",
		"? keys · space conduct/standby · esc skip · tab reply · 1-9 choose · j/k next/prev · d defer · D blocker · s sleep · p parent · x wrap up · X close · c restart",
		// Digits are unique in the view: a key suggestion marks the option
		// (or bare key) it would press instead of taking a chip of its own,
		// and text suggestions number on after every digit already shown.
		"function svNumberChips(chips, root) {",
		"target.classList.add('suggested')",
		"const used = Array.from(root.querySelectorAll('[data-key]'))",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// The context excerpt stays out (7932cde removed it; the terminal has
	// none).
	for _, gone := range []string{"svExcerpt", "sv-ctx-", "since your last message"} {
		if strings.Contains(page, gone) {
			t.Errorf("page still has %q", gone)
		}
	}
}

// The web's arrival card draws the terminal's locomotive; this keeps the art
// from drifting from banner.go.
func TestWebRemoteArrivalCardUsesBannerTrain(t *testing.T) {
	page := string(webRemoteHTML)
	for _, l := range swBannerTrain {
		if !strings.Contains(page, html.EscapeString(l)) {
			t.Errorf("page lacks banner train line %q", l)
		}
	}
	for _, want := range []string{"escorted by ondeck", "ARRIVAL_HOLD_MS = 2000"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// A known-vim NORMAL box that is empty gets one "i", then the footer is read
// until it shows INSERT, and the message goes in as for any empty INSERT box.
func TestRemoteSendPressesIForEmptyVimNormal(t *testing.T) {
	for _, tc := range []struct {
		what    string
		screen  string
		replace bool
	}{
		{what: "plain box", screen: idleScreen("")},
		{what: "NORMAL footer", screen: normalFooterScreen("")},
		{what: "replace set", screen: idleScreen(""), replace: true},
	} {
		s := idleSession()
		r, ft, h := newTestRemote(t, testFleet(s), nil)
		r.vimMode = true
		ft.screens["%1"] = tc.screen
		ft.insertScreen = vimInsertScreen("")
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go", Replace: tc.replace})
		if rec.Code != http.StatusOK {
			t.Errorf("%s: got %d %s, want 200", tc.what, rec.Code, rec.Body)
		}
		want := []string{"keys %1 i", "type %1 go", "keys %1 Enter"}
		if got := ft.log(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: calls = %q, want %q", tc.what, got, want)
		}
	}
}

// Never press "i" when vim mode is only assumed, or the box holds a draft;
// and a NORMAL box whose INSERT never shows is retried only a bounded number
// of times, then refused.
func TestRemoteSendVimInsertGuards(t *testing.T) {
	for _, tc := range []struct {
		what     string
		assumed  bool
		screen   string
		calls    []string
		captures int // captures after the first
	}{
		{what: "assumed vim, empty box", assumed: true, screen: idleScreen("")},
		{what: "known vim, draft", screen: idleScreen("half")},
		{what: "known vim, NORMAL footer, draft", screen: normalFooterScreen("half")},
		{what: "INSERT never appears", screen: idleScreen(""), calls: []string{"keys %1 i"}, captures: remoteInsertPolls},
	} {
		s := idleSession()
		r, ft, h := newTestRemote(t, testFleet(s), nil)
		r.vimMode = true
		r.vimAssumed = tc.assumed
		ft.screens["%1"] = tc.screen
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go"})
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "vim_normal" {
			t.Errorf("%s: got %d %s, want 409 vim_normal", tc.what, rec.Code, rec.Body)
		}
		if got := ft.log(); !reflect.DeepEqual(got, tc.calls) {
			t.Errorf("%s: calls = %q, want %q", tc.what, got, tc.calls)
		}
		if got := len(ft.captured()) - 1; got != tc.captures {
			t.Errorf("%s: %d captures after the first, want %d", tc.what, got, tc.captures)
		}
	}
}

// vim mode off: an empty box with no INSERT footer is typed into as before,
// no "i".
func TestRemoteSendNonVimNoI(t *testing.T) {
	s := idleSession()
	_, ft, h := newTestRemote(t, testFleet(s), nil)
	ft.screens["%1"] = idleScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s, want 200", rec.Code, rec.Body)
	}
	if got := ft.log(); !reflect.DeepEqual(got, []string{"type %1 go", "keys %1 Enter"}) {
		t.Errorf("calls = %q, want type and Enter only", got)
	}
}

// A dialog dismissed into an empty vim NORMAL box: the "i" goes in and the
// send continues.
func TestRemoteSendDismissedThenInsert(t *testing.T) {
	s := idleSession()
	s.State = "Asking"
	r, ft, h := newTestRemote(t, testFleet(s), nil)
	r.vimMode = true
	ft.screens["%1"] = dialogScreen()
	ft.escapeScreen = idleScreen("")
	ft.insertScreen = vimInsertScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "use postgres", Escape: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s, want 200", rec.Code, rec.Body)
	}
	want := []string{"keys %1 Escape", "keys %1 i", "type %1 use postgres", "keys %1 Enter"}
	if got := ft.log(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

// vim mode is re-read before the "i": a config that no longer says vim (turned
// off by /vim since the head started) or that can't be parsed gets no "i".
func TestRemoteSendNoIWhenFreshConfigNotVim(t *testing.T) {
	s := idleSession()
	r, ft, h := newTestRemote(t, testFleet(s), nil)
	r.vimMode = true
	r.vimFresh = func() bool { return false }
	ft.screens["%1"] = idleScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "vim_normal" {
		t.Fatalf("got %d %s, want 409 vim_normal", rec.Code, rec.Body)
	}
	if got := ft.log(); len(got) != 0 {
		t.Errorf("calls = %q, want none", got)
	}
}

// An "i" that was typed as text (vim was off after all) is backspaced away and
// the refusal says so.
func TestRemoteSendLiteralIRemoved(t *testing.T) {
	s := idleSession()
	r, ft, h := newTestRemote(t, testFleet(s), nil)
	r.vimMode = true
	ft.screens["%1"] = idleScreen("")
	ft.insertScreen = idleScreen("i")
	ft.bspaceScreen = idleScreen("")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "vim_normal" {
		t.Fatalf("got %d %s, want 409 vim_normal", rec.Code, rec.Body)
	}
	var e remoteErrorBody
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if !strings.Contains(e.Message, "Backspace removed it") {
		t.Errorf("message %q does not say the i was removed", e.Message)
	}
	if got := ft.log(); !reflect.DeepEqual(got, []string{"keys %1 i", "keys %1 BSpace"}) {
		t.Errorf("calls = %q, want i then BSpace", got)
	}
}

// After the "i" the screen is judged again: INSERT plus a draft stops the send.
func TestRemoteSendRevalidatesAfterI(t *testing.T) {
	s := idleSession()
	r, ft, h := newTestRemote(t, testFleet(s), nil)
	r.vimMode = true
	ft.screens["%1"] = idleScreen("")
	ft.insertScreen = vimInsertScreen("surprise draft")
	rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
		remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "go"})
	if rec.Code != http.StatusConflict || remoteCode(t, rec) != "draft" {
		t.Fatalf("got %d %s, want 409 draft", rec.Code, rec.Body)
	}
	if got := ft.log(); !reflect.DeepEqual(got, []string{"keys %1 i"}) {
		t.Errorf("calls = %q, want the i only", got)
	}
}
