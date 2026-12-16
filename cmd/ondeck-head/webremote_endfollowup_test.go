package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// jsFunction returns the source of the top-level function name in page,
// from "function name(" (or "async function name(") to its closing brace,
// skipping braces inside strings and comments. The page's functions use no
// regex literals with braces, which this does not understand.
func jsFunction(t *testing.T, page, name string) string {
	t.Helper()
	src, err := jsFunctionSource(page, name)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// jsFunctionSource is jsFunction's scan, failing with an error rather than
// the test, so the scan itself can be tested (TestJSFunctionSource).
func jsFunctionSource(page, name string) (string, error) {
	m := regexp.MustCompile(`(?m)^(async )?function ` + regexp.QuoteMeta(name) + `\(`).FindStringIndex(page)
	if m == nil {
		return "", errors.New("function " + name + " not found in the page")
	}
	start := m[0]
	open := strings.IndexByte(page[start:], '{')
	if open < 0 {
		return "", errors.New("function " + name + " has no body")
	}
	depth := 0
scan:
	for i := start + open; i < len(page); i++ {
		switch c := page[i]; c {
		case '\'', '"', '`':
			for i++; i < len(page) && page[i] != c; i++ {
				if page[i] == '\\' {
					i++
				}
			}
		case '/':
			// A comment with no end (a "//" on the page's last line, an
			// unterminated "/*") ends the scan: the function never closes.
			if i+1 < len(page) && page[i+1] == '/' {
				n := strings.IndexByte(page[i:], '\n')
				if n < 0 {
					break scan
				}
				i += n
			} else if i+1 < len(page) && page[i+1] == '*' {
				n := strings.Index(page[i+2:], "*/")
				if n < 0 {
					break scan
				}
				i += n + 3
			}
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return page[start : i+1], nil
			}
		}
	}
	return "", errors.New("function " + name + " never closes")
}

// jsFunctionSource's own guards: braces in strings and comments are
// skipped, and a comment with no end (a "//" on the last line, an
// unterminated "/*") stops the scan as a function that never closes, rather
// than running off the page or returning a truncated body.
func TestJSFunctionSource(t *testing.T) {
	for _, c := range []struct {
		name, page, want string
		wantErr          bool
	}{
		{name: "plain", page: "function f() { return 1; }\n", want: "function f() { return 1; }"},
		{name: "async", page: "async function f() { await g(); }\n", want: "async function f() { await g(); }"},
		{name: "braces in strings and comments", page: "function f() {\n  const s = '}' + \"{\" + `}`; // }\n  /* { */ return s;\n}\nfunction g() {}\n",
			want: "function f() {\n  const s = '}' + \"{\" + `}`; // }\n  /* { */ return s;\n}"},
		{name: "unterminated line comment", page: "function f() { return 1; // }", wantErr: true},
		{name: "unterminated block comment", page: "function f() { /* } */ return 1; /* }\n", wantErr: true},
		{name: "never closes", page: "function f() { if (x) { return 1; }\n", wantErr: true},
		{name: "not found", page: "function g() {}\n", wantErr: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := jsFunctionSource(c.page, "f")
			if (err != nil) != c.wantErr || got != c.want {
				t.Errorf("jsFunctionSource = %q, %v; want %q (error: %v)", got, err, c.want, c.wantErr)
			}
		})
	}
}

// jsLine returns the page's single-line top-level declaration of name
// ("const name = …;" or "let name = …;").
func jsLine(t *testing.T, page, name string) string {
	t.Helper()
	l := regexp.MustCompile(`(?m)^(const|let) ` + regexp.QuoteMeta(name) + ` = .*;$`).FindString(page)
	if l == "" {
		t.Fatalf("declaration of %s not found in the page", name)
	}
	return l
}

// The end follow-up, run for real: the page's own functions, extracted
// from the embedded page and driven in node against a fake S, a recording
// toast, a manual clock and a scripted API. Each scenario's toasts are
// compared whole, so a missing, extra or repeated announcement fails.
func TestRemotePageEndFollowupJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		// CI (or anyone who sets CLAUDEMUX_REQUIRE_NODE) must run the
		// harness: a silent skip there would hide every scenario below.
		if os.Getenv("CI") != "" || os.Getenv("CLAUDEMUX_REQUIRE_NODE") != "" {
			t.Fatal("node not installed, and CI or CLAUDEMUX_REQUIRE_NODE is set")
		}
		t.Skip("node not installed")
	}
	page := string(webRemoteHTML)
	var src strings.Builder
	// The real conductor module first: the page's goView and sessionVanished
	// use WebConductor.LOBBY and afterVanish.
	src.WriteString(string(webConductorJS) + "\n")
	src.WriteString(endHarnessPrelude)
	for _, name := range []string{
		"END_FOLLOWUP_MS", "END_EXITING_FOLLOWUP_MS", "END_STALE_MS", "END_RECHECK_MS", "END_GIVEUP_MS",
		"END_CLOCK_SKEW_MS", "END_FRESH_MS", "END_STAMPS_MAX", "FORCE_RESTING", "forceRests", "byName", "endNote", "isGlobalFailure",
		"queueTimer",                   // also declares detailTimer, detailSeq and queueSeq
		"KEYS", "FIND", "PRIO_HOLD_MS", // goView disarms the view's keys; pollQueue applies p's holds
	} {
		src.WriteString(jsLine(t, page, name) + "\n")
	}
	for _, name := range []string{
		"endMode", "goView", "setConduct", "sessionVanished", "pollQueue", "pollDetail", "endUnavailable", "endAtConfirm", "sendEnd",
		"handleWriteFailure", "watchEnd", "noteEndStamp", "endVerdictMatches", "armEndFollowup", "endFailed",
		"endedToast", "settleEndPending", "renderEndBtn", "onEndTap", "applyPriorityHolds",
	} {
		src.WriteString(jsFunction(t, page, name) + "\n")
	}
	src.WriteString(endHarnessScenarios)
	file := filepath.Join(t.TempDir(), "endfollowup.js")
	if err := os.WriteFile(file, []byte(src.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, file).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("node output is not JSON: %v\n%s", err, out)
	}
	list := func(s ...string) []any {
		r := make([]any, len(s))
		for i, v := range s {
			r[i] = v
		}
		return r
	}
	want := map[string]any{
		// (a) The verdict stamped with the POST's own stamp says why.
		"a": list("! a did not end: the folder trust prompt is open."),
		// (b) Stampless: at or after since, but not the verdict listed at the tap.
		"b.match":  []any{true, true, false, false, false},
		"b.warned": list("end verdict with bad stamp junk"),
		"b":        list("! b did not end: refused."),
		// (c) Leaving the list, not headless: ended, once, off screen or on.
		"c":   list("c ended"),
		"c2":  list("c2 ended"),
		"c.n": float64(0),
		// (d) Leaving the list headless: not ended.
		"d": list("! d lost its status pane; check tmux."),
		// (e) The detail poll's gone comes first, while S.headless is stale;
		// the queue poll it starts lists the session as headless.
		"e": list("! e lost its status pane; check tmux."),
		// The same with a draft: the draft toast, then the verdict repeating it.
		"e.draft": list("! e is gone; your draft is kept and conducting is paused",
			"! e lost its status pane; check tmux; your draft is kept and conducting is paused."),
		"e.draftKept": "keep me",
		// Gone from the screen, but the backstop fires before a queue poll
		// has judged it: it waits for that poll instead of reading the old list.
		"e.unjudged": list("e3 ended"),
		// (f) Exiting, then not exiting with no verdict: one more poll first.
		"f": []any{list(), list(), list("! f did not end; check its status pane.")},
		// The same, but the verdict lands on the poll after: its reason, once.
		"f.verdict": []any{list(), list(), list("! f did not end: claude didn't exit.")},
		// A pending end's session vanishes on a dropped write: the
		// nothing-sent note now, then the queue poll that no longer lists it
		// says ended, repeating the note.
		"vanished.dropped": list("! x is gone; nothing was sent", "x ended; nothing was sent."),
		// The End button (renderEndBtn): End session once ready, Force end on
		// a resting Error, hidden mid-turn.
		"endBtn": []any{
			map[string]any{"hidden": false, "danger": false, "text": "End session", "title": "Exit claude and close the tmux session"},
			map[string]any{"hidden": false, "danger": true, "text": "Force end…", "title": "Exit claude and close the tmux session, skipping the wrap-up check"},
			map[string]any{"hidden": true, "danger": false, "text": "End session", "title": "Exit claude and close the tmux session"},
			// Ready but a dialog is open: Force end, not End session.
			map[string]any{"hidden": false, "danger": true, "text": "Force end…", "title": "Exit claude and close the tmux session, skipping the wrap-up check"},
			// Exiting: nothing to offer.
			map[string]any{"hidden": true, "danger": false, "text": "End session", "title": "Exit claude and close the tmux session"},
		},
		// Exiting, exiting, gone: ended once, nothing pending, and on screen
		// no second "ended" from sessionVanished and no "did not end" after.
		"happy":          map[string]any{"toasts": list("z ended"), "pending": float64(0)},
		"happy.onScreen": map[string]any{"toasts": list("z ended"), "pending": float64(0), "current": nil},
		// The body sendEnd posts: force tapped, now ready, sends end; a
		// real force sends force.
		"send.bodies": []any{
			map[string]any{"name": "fz", "force": false},
			map[string]any{"name": "fy", "force": true},
		},
		// Refused as gone: one nothing-sent toast (the page's own on screen,
		// the server's off it), nothing pending, the queue re-read.
		"send.gone":    map[string]any{"pending": false, "toasts": list("! gn is gone; nothing was sent"), "polled": true},
		"send.goneOff": map[string]any{"pending": false, "toasts": list(`! no session named "gn"`), "polled": true},
		// A global failure goes to handleApiFailure (the banner), not a toast.
		"send.offline": map[string]any{"pending": false, "toasts": list(), "online": false},
		// The End button's tap: the sheet for the mode that holds, or why not.
		"tap.ready": map[string]any{"sheets": []any{map[string]any{"title": "End t1?",
			"body": "The wrap-up finished. Exits claude and closes the tmux session. A one-line draft in the prompt at the desk is erased first; a longer draft, or one that cannot be cleared, stops the end with nothing submitted.", "label": "End session"}}, "toasts": list()},
		"tap.force": map[string]any{"sheets": []any{map[string]any{"title": "Force end t2?",
			"body":  "Skips the wrap-up check: exits claude and closes the tmux session as it stands. A one-line draft in the prompt at the desk is erased first; a longer draft, or one that cannot be cleared, stops the force end with nothing submitted. Uncommitted or unpushed work in its worktree stays on disk. Background agents and shells it is running stop too.",
			"label": "Force end"}}, "bodies": []any{map[string]any{"name": "t2", "force": true}}, "pending": true},
		"tap.busy": map[string]any{"sheets": list(), "toasts": list("! t3 is busy; wait for it to finish its turn."), "polled": true},
		// (g) A stale queue warns once and gives up at the first recheck at
		// or after END_GIVEUP_MS from the tap: not before it, and within
		// END_RECHECK_MS of it (rechecks run every END_RECHECK_MS).
		"g": []any{
			list("! Couldn't confirm g ended; the lobby is not answering."),
			list(),
			list("! Stopped checking on g; check the lobby."),
		},
		"g.left": float64(0),
		// Item 3: the confirm re-reads the session.
		"confirm.prevAt":  "500",
		"confirm.force":   false,
		"confirm.toEnd":   map[string]any{"force": false, "prevAt": ""},
		"confirm.toForce": list("! cf2 is no longer ready to end; nothing was sent. Tap again to force end it."),
		"confirm.busy":    list("! cf3 is busy; wait for it to finish its turn."),
		"confirm.gone":    list("! ghost is gone; nothing was sent."),
		// The plain backstop: still listed on fresh polls, no verdict, never
		// exiting.
		"plain":   list("! h did not end; check its status pane."),
		"plain.n": float64(0),
		// Exiting seen at +2s and still showing: the backstop moves to
		// END_EXITING_FOLLOWUP_MS after it, so nothing at +26s or +40s, once by +44s.
		"exiting": []any{list(), list(), list("! x did not end; check its status pane.")},
		// A second tap replaces the first: the first's verdict and timer are
		// silent, the second's backstop fires once.
		"retap": []any{list(), list("! r did not end; check its status pane.")},
		// Ended with a draft on screen, not headless.
		"draftEnded": list("! c3 is gone; your draft is kept and conducting is paused",
			"c3 ended; your draft is kept and conducting is paused."),
		// endUnavailable's sentences, through endAtConfirm.
		"unavail": list("! u1 is already exiting.", "! u2 is still starting; wait for it to finish.",
			"! u3 is busy; wait for it to finish its turn.",
			"! u4's state isn't recognised; end it from its status pane.",
			"! u5's state isn't recognised; end it from its status pane."),
		// The lobby comes back after the stale warning, the session gone.
		"recover": list("! Couldn't confirm l ended; the lobby is not answering.", "l ended"),
		// The end sheet's confirm (sendEnd).
		"send.ok":          map[string]any{"at": "42", "toasts": list("Ending s1…"), "stamps": list("42")},
		"send.unconfirmed": map[string]any{"at": "", "since": "floor", "toasts": list("! maybe written"), "polled": true},
		"send.busy":        map[string]any{"pending": false, "toasts": list("! s3 is busy; wait"), "polled": true},
		// A stampless request ignores the verdicts of this page's earlier
		// requests (sent or reported), then takes its own.
		"stamps.match": []any{false, true},
		"stamps":       []any{list(), list("! k did not end: second."), list(), float64(1)},
		// A backstop on an old poll waits once for a fresh one: gone reads
		// as ended, still listed as did not end (once).
		"fresh.gone":  list("fr ended"),
		"fresh.stays": []any{list(), list("! fs did not end; check its status pane.")},
		// Not on screen, gone: ended once, the session on screen kept,
		// nothing pending.
		"offScreen": map[string]any{"toasts": list("p ended"), "current": "q", "pending": float64(0)},
	}
	for k, w := range want {
		if g, ok := got[k]; !ok || !reflect.DeepEqual(g, w) {
			t.Errorf("%s = %#v, want %#v", k, g, w)
		}
	}
}

const endHarnessPrelude = `'use strict';
let now = 1000000;
Date.now = () => now;
const timers = new Map(); let nextTimer = 1;
// The page's polls re-arm themselves; here the scenarios drive every poll.
function setTimeout(fn, ms) { if (fn === pollQueue || fn === pollDetail) return 0; const id = nextTimer++; timers.set(id, { at: now + (ms || 0), fn }); return id; }
function clearTimeout(id) { timers.delete(id); }
function advance(ms) {
  const end = now + ms;
  for (;;) {
    let next = null;
    for (const [id, t] of timers) if (t.at <= end && (!next || t.at < next[1].at)) next = [id, t];
    if (!next) break;
    timers.delete(next[0]); now = next[1].at; next[1].fn();
  }
  now = end;
}
let toasts = [];
function toast(msg, o = {}) { toasts.push((o.err ? '! ' : '') + msg); }
const inputEl = { value: '' };
function $(id) { if (id === 'input') return inputEl; throw new Error('unexpected $(' + id + ')'); }
const document = { hidden: false };
let token = 'tok', inside = true;
// The API: the queue answers with queuePayload (or throws queueError); a
// session detail throws detailError (or answers {}).
let queuePayload = null, queueError = null, detailError = null, queuePolls = 0;
// endAnswer answers POST /api/remote/end: the value returned, or (with
// endThrows) the error thrown. endBodies records each POST's body.
let endAnswer = null, endThrows = false, endBodies = [];
async function api(path, body) {
  if (path === '/api/remote/queue') { queuePolls++; if (queueError) throw queueError; return queuePayload; }
  if (path === '/api/remote/end') { endBodies.push(body); if (endThrows) throw endAnswer; return endAnswer; }
  if (detailError) throw detailError;
  return {};
}
function handleApiFailure() { S.online = false; }
function renderMeters() {} function setSignedOut() {} function forgetStale() {} function render() {} function renderDetail() {}
function pageError(e) { throw e; }
// The conductor's own moves are tested in webconductor_test.mjs; here the
// view only changes through goView, by the page's own vanish handling.
function awaitNewTick() {} function conductTick() {}
// confirmSheet records each sheet opened; a scenario confirms one by calling its go.
let sheets = [];
function confirmSheet(title, body, label, go) { sheets.push({ title, body, label, go }); }
let S;
function reset() {
  S = { sessions: [], queue: [], replies: [], headless: [], conduct: true,
    cond: WebConductor.create(), view: WebConductor.LOBBY, get current() { return this.view === WebConductor.LOBBY ? null : this.view; },
    detail: null, detailError: '', detailAt: 0, screenTall: false, online: true, endPending: new Map(), endStamps: new Map(), queueAt: now };
  toasts = []; inputEl.value = ''; timers.clear(); queuePayload = null; queueError = null; detailError = null;
  queuePolls = 0; endAnswer = null; endThrows = false; endBodies = []; sheets = [];
}
const flush = () => new Promise(r => setImmediate(r));
// poll runs the page's pollQueue against sessions and headless.
async function poll(sessions, headless) {
  queuePayload = { sessions, queue: [], headless: headless || [] };
  await pollQueue(); await flush();
}
function take() { const t = toasts; toasts = []; return t; }
const sess = (name, o) => Object.assign({ name, state: 'Idle', waiting: true, closing: '' }, o || {});
// every2s polls list() every 2s until now is until ms past t0.
async function every2s(t0, until, list) {
  while (now - t0 < until) { advance(2000); await poll(list()); }
}
`

const endHarnessScenarios = `
(async () => {
  const out = {};

  // (a)
  reset();
  watchEnd('a', '1000', 0n, '');
  await poll([sess('a', { end_result: { at: '999', verdict: 'refused', reason: 'an older one' } })]);
  await poll([sess('a', { end_result: { at: '1000', verdict: 'refused', reason: 'the folder trust prompt is open' } })]);
  out.a = take();

  // (b)
  reset();
  const p = { at: '', since: 5000n, prevAt: '7000' };
  // A stamp BigInt cannot read is no match, and is logged (to a stub here,
  // since node's stderr would land in this harness's JSON output).
  const warned = [];
  const warn0 = console.warn;
  console.warn = (msg, at) => warned.push(msg + ' ' + at);
  out['b.match'] = ['5000', '6000', '4999', '7000', 'junk'].map(at => endVerdictMatches(p, { at }));
  console.warn = warn0;
  out['b.warned'] = warned;
  watchEnd('b', '', 5000n, '7000');
  await poll([sess('b', { end_result: { at: '7000', verdict: 'refused', reason: 'the old one' } })]);
  await poll([sess('b', { end_result: { at: '4000', verdict: 'refused', reason: 'too early' } })]);
  await poll([sess('b', { end_result: { at: '8000', verdict: 'refused', reason: 'refused' } })]);
  out.b = take();

  // (c) off screen, then on screen; nothing more once the timers run out.
  reset();
  watchEnd('c', '1', 0n, '');
  await poll([sess('c')]);
  await poll([]);
  await poll([]);
  advance(300000);
  out.c = take();
  reset();
  S.view = 'c2';
  watchEnd('c2', '1', 0n, '');
  await poll([sess('c2')]);
  await poll([]);
  await poll([]);
  advance(300000);
  out.c2 = take();
  out['c.n'] = S.endPending.size;

  // (d)
  reset();
  watchEnd('d', '1', 0n, '');
  await poll([sess('d')]);
  await poll([], ['d']);
  advance(300000);
  out.d = take();

  // (e) The detail path: gone while S.headless is from the previous poll.
  reset();
  await poll([sess('e')]);
  S.view = 'e';
  watchEnd('e', '1', 0n, '');
  detailError = { code: 'gone', message: 'gone' };
  queuePayload = { sessions: [], queue: [], headless: ['e'] };
  await pollDetail(); await flush(); await flush();
  advance(300000);
  out.e = take();

  reset();
  await poll([sess('e')]);
  S.view = 'e';
  inputEl.value = 'keep me';
  watchEnd('e', '1', 0n, '');
  detailError = { code: 'gone', message: 'gone' };
  queuePayload = { sessions: [], queue: [], headless: ['e'] };
  await pollDetail(); await flush(); await flush();
  advance(300000);
  out['e.draft'] = take();
  out['e.draftKept'] = inputEl.value;

  // Vanished at +24s, the last poll at +20s: the backstop at +25s must not
  // judge from the list that poll left (which still shows it).
  reset();
  S.view = 'e3';
  watchEnd('e3', '1', 0n, '');
  advance(20000);
  await poll([sess('e3')]);
  advance(4000);
  queueError = { code: 'offline', message: 'offline' };
  detailError = { code: 'gone', message: 'gone' };
  await pollDetail(); await flush(); await flush();
  queueError = null; S.online = true;
  advance(2000);
  await poll([]);
  advance(300000);
  out['e.unjudged'] = take();

  // (f)
  reset();
  watchEnd('f', '1', 0n, '');
  const f = [];
  await poll([sess('f', { closing: 'exiting' })]); f.push(take());
  await poll([sess('f')]); f.push(take());
  await poll([sess('f')]); f.push(take());
  out.f = f;
  // The same, the verdict listed one poll after exiting ended.
  reset();
  watchEnd('f', '1', 0n, '');
  const fv = [];
  await poll([sess('f', { closing: 'exiting' })]); fv.push(take());
  await poll([sess('f')]); fv.push(take());
  await poll([sess('f', { end_result: { at: '1', verdict: 'failed', reason: "claude didn't exit" } })]); fv.push(take());
  out['f.verdict'] = fv;

  // A dropped write finds the pending end's session gone (sessionVanished),
  // then the queue poll no longer lists it.
  reset();
  await poll([sess('x')]);
  S.view = 'x';
  watchEnd('x', '1', 0n, '');
  advance(1);
  sessionVanished('x', true);
  await poll([]);
  advance(300000);
  out['vanished.dropped'] = take();

  // renderEndBtn against a fake button whose classList records toggles.
  const fakeBtn = () => {
    const cls = new Set();
    return { cls, textContent: '', title: '', classList: { toggle(c, on) { if (on) cls.add(c); else cls.delete(c); } } };
  };
  out.endBtn = [sess('b1', { closing: 'ready' }), sess('b2', { state: 'Error', waiting: false }),
    sess('b3', { state: 'Thinking', waiting: false }),
    // Ready, but a dialog is open over the prompt: not End, so Force end.
    sess('b4', { closing: 'ready', state: 'Awaiting', waiting: true, dialog: true }),
    sess('b5', { closing: 'exiting' })].map(s => {
    const b = fakeBtn();
    renderEndBtn(b, s);
    return { hidden: b.cls.has('hidden'), danger: b.cls.has('danger'), text: b.textContent, title: b.title };
  });

  // (g) No poll ever comes back after the tap. Nothing more is said up to
  // END_GIVEUP_MS - 1; the give-up comes at the next recheck, within
  // END_RECHECK_MS after END_GIVEUP_MS.
  reset();
  watchEnd('g', '1', 0n, '');
  const g = [];
  advance(END_FOLLOWUP_MS); g.push(take());
  advance(END_GIVEUP_MS - END_FOLLOWUP_MS - 1); g.push(take());
  advance(END_RECHECK_MS + 1); g.push(take());
  out.g = g;
  out['g.left'] = S.endPending.size;

  // Item 3: a verdict that lands while the sheet is open is excluded; the
  // mode is the one at the confirm.
  reset();
  S.sessions = [sess('cf', { closing: 'ready', end_result: { at: '500', verdict: 'refused', reason: 'x' } })];
  const r1 = endAtConfirm('cf', 'end');
  out['confirm.prevAt'] = r1.prevAt; out['confirm.force'] = r1.force;
  S.sessions = [sess('cf1', { closing: 'ready' })];
  out['confirm.toEnd'] = endAtConfirm('cf1', 'force');
  S.sessions = [sess('cf2', { state: 'Error', waiting: false })];
  take(); endAtConfirm('cf2', 'end'); out['confirm.toForce'] = take();
  S.sessions = [sess('cf3', { state: 'Thinking', waiting: false })];
  endAtConfirm('cf3', 'force'); out['confirm.busy'] = take();
  S.sessions = [];
  endAtConfirm('ghost', 'end'); out['confirm.gone'] = take();

  // The plain backstop: the session stays listed on fresh polls, with no
  // verdict and never exiting.
  reset();
  let t0 = now;
  watchEnd('h', '1', 0n, '');
  await poll([sess('h')]);
  await every2s(t0, 26000, () => [sess('h')]);
  out.plain = take();
  out['plain.n'] = S.endPending.size;

  // Exiting from +2s on: silent at +26s and +40s, once by +44s.
  reset();
  t0 = now;
  watchEnd('x', '1', 0n, '');
  const ex = [];
  const exiting = () => [sess('x', { closing: 'exiting' })];
  await every2s(t0, 26000, exiting); ex.push(take());
  await every2s(t0, 40000, exiting); ex.push(take());
  await every2s(t0, 44000, exiting); ex.push(take());
  out.exiting = ex;

  // A second tap at +10s replaces the first; the verdict listed after it
  // answers the first ('1').
  reset();
  t0 = now;
  const listedR = () => [sess('r', { end_result: { at: '1', verdict: 'refused', reason: 'the first' } })];
  watchEnd('r', '1', 0n, '');
  await every2s(t0, 10000, () => [sess('r')]);
  watchEnd('r', '2', 0n, '');
  const rt = [];
  await every2s(t0, 26000, listedR); rt.push(take());
  await every2s(t0, 36000, listedR); rt.push(take());
  out.retap = rt;

  // Ended with a draft on screen, not headless.
  reset();
  await poll([sess('c3')]);
  S.view = 'c3';
  inputEl.value = 'half a reply';
  watchEnd('c3', '1', 0n, '');
  await poll([]);
  advance(300000);
  out.draftEnded = take();

  // endUnavailable, through endAtConfirm.
  reset();
  S.sessions = [sess('u1', { closing: 'exiting' }), sess('u2', { state: 'Starting', waiting: false }),
    sess('u3', { state: 'Tool:Bash', waiting: false }), sess('u4', { state: 'Mystery', waiting: false }),
    sess('u5', { state: '', waiting: false })];
  for (const n of ['u1', 'u2', 'u3', 'u4', 'u5']) endAtConfirm(n, 'force');
  out.unavail = take();

  // No poll comes back until +25s, when the lobby answers without it.
  reset();
  watchEnd('l', '1', 0n, '');
  advance(END_FOLLOWUP_MS);
  await poll([]);
  advance(300000);
  out.recover = take();

  // sendEnd, answered with a stamp.
  reset();
  S.sessions = [sess('s1', { closing: 'ready' })];
  endAnswer = { at: '42' };
  await sendEnd('s1', 'end'); await flush();
  out['send.ok'] = { at: S.endPending.get('s1').at, toasts: take(), stamps: S.endStamps.get('s1') };
  // The answer lost: followed up by the confirm's time, less the skew.
  reset();
  S.sessions = [sess('s2', { closing: 'ready' })];
  endAnswer = { code: 'unconfirmed', message: 'maybe written' }; endThrows = true;
  const floor = BigInt(now - END_CLOCK_SKEW_MS) * 1000000n;
  await sendEnd('s2', 'end'); await flush();
  const p2 = S.endPending.get('s2');
  out['send.unconfirmed'] = { at: p2.at, since: p2.since === floor ? 'floor' : String(p2.since), toasts: take(), polled: queuePolls > 0 };
  // Refused: nothing pending, the server's sentence, and the queue re-read.
  reset();
  S.sessions = [sess('s3', { closing: 'ready' })];
  endAnswer = { code: 'busy', message: 's3 is busy; wait' }; endThrows = true;
  await sendEnd('s3', 'end'); await flush();
  out['send.busy'] = { pending: S.endPending.has('s3'), toasts: take(), polled: queuePolls > 0 };

  // Earlier stamps: request '1000' was answered; a second request's answer
  // was lost, and the first's verdict lands after the second confirm.
  reset();
  watchEnd('k', '1000', 900n, '');
  watchEnd('k', '', 900n, '');
  const pk = S.endPending.get('k');
  out['stamps.match'] = [endVerdictMatches(pk, { at: '1000' }), endVerdictMatches(pk, { at: '1100' })];
  const ks = [];
  await poll([sess('k', { end_result: { at: '1000', verdict: 'refused', reason: 'first' } })]); ks.push(take());
  await poll([sess('k', { end_result: { at: '1100', verdict: 'refused', reason: 'second' } })]); ks.push(take());
  // A third, also unanswered, confirmed before '1100' was listed: '1100'
  // was reported for the second, so it is not the third's.
  watchEnd('k', '', 900n, '');
  await poll([sess('k', { end_result: { at: '1100', verdict: 'refused', reason: 'second' } })]); ks.push(take());
  ks.push(S.endPending.size);
  out.stamps = ks;

  // The backstop at +25s finds the last poll from +20s: it asks for a
  // fresh poll, which finds the session gone.
  reset();
  watchEnd('fr', '1', 0n, '');
  await poll([sess('fr')]);
  advance(20000);
  await poll([sess('fr')]);
  queuePayload = { sessions: [], queue: [], headless: [] };
  advance(5000); await flush(); await flush();
  advance(300000);
  out['fresh.gone'] = take();
  // The same, but the fresh poll still lists it: once, after the wait.
  reset();
  watchEnd('fs', '1', 0n, '');
  await poll([sess('fs')]);
  advance(20000);
  await poll([sess('fs')]);
  const fs = [];
  advance(5000); await flush(); await flush(); fs.push(take());
  advance(END_FRESH_MS); fs.push(take());
  advance(300000);
  out['fresh.stays'] = fs;

  // The happy path: exiting, exiting, then gone. Ended once, nothing after.
  reset();
  watchEnd('z', '1', 0n, '');
  await poll([sess('z', { closing: 'exiting' })]);
  await poll([sess('z', { closing: 'exiting' })]);
  await poll([]);
  advance(300000);
  out.happy = { toasts: take(), pending: S.endPending.size };
  // The same on screen: sessionVanished adds no "ended" of its own, and no
  // "did not end" follows.
  reset();
  S.view = 'z';
  watchEnd('z', '1', 0n, '');
  await poll([sess('z', { closing: 'exiting' })]);
  await poll([sess('z', { closing: 'exiting' })]);
  await poll([]);
  advance(300000);
  out['happy.onScreen'] = { toasts: take(), pending: S.endPending.size, current: S.current };

  // What sendEnd posts: a sheet tapped as force on a session now ready
  // sends the gentler end; a real force sends force.
  reset();
  S.sessions = [sess('fz', { closing: 'ready' })];
  endAnswer = { at: '7' };
  await sendEnd('fz', 'force'); await flush();
  S.sessions = [sess('fy', { state: 'Error', waiting: false })];
  await sendEnd('fy', 'force'); await flush();
  out['send.bodies'] = endBodies;

  // sendEnd refused as gone, on screen: the page's own nothing-sent toast
  // (once), nothing pending, and the queue re-read.
  reset();
  S.sessions = [sess('gn', { closing: 'ready' })];
  S.view = 'gn';
  endAnswer = { code: 'gone', status: 404, message: 'no session named "gn"' }; endThrows = true;
  await sendEnd('gn', 'end'); await flush();
  out['send.gone'] = { pending: S.endPending.has('gn'), toasts: take(), polled: queuePolls > 0 };
  // Off screen: the server's sentence instead.
  reset();
  S.sessions = [sess('gn', { closing: 'ready' })];
  endAnswer = { code: 'gone', status: 404, message: 'no session named "gn"' }; endThrows = true;
  await sendEnd('gn', 'end'); await flush();
  out['send.goneOff'] = { pending: S.endPending.has('gn'), toasts: take(), polled: queuePolls > 0 };
  // A global failure: handleWriteFailure hands it to handleApiFailure (the
  // banner, offline here), with no toast and nothing pending.
  reset();
  S.sessions = [sess('of', { closing: 'ready' })];
  endAnswer = { code: 'offline', message: 'offline' }; endThrows = true;
  await sendEnd('of', 'end'); await flush();
  out['send.offline'] = { pending: S.endPending.has('of'), toasts: take(), online: S.online };

  // The End button's tap (onEndTap).
  const sheetOut = () => sheets.map(s => ({ title: s.title, body: s.body, label: s.label }));
  reset();
  S.sessions = [sess('t1', { closing: 'ready' })];
  onEndTap(S.sessions[0]);
  out['tap.ready'] = { sheets: sheetOut(), toasts: take() };
  reset();
  S.sessions = [sess('t2', { state: 'Error', waiting: false })];
  endAnswer = { at: '9' };
  onEndTap(S.sessions[0]);
  const forceSheets = sheetOut();
  // Confirming it reaches sendEnd as force: an end tap on this session
  // would send nothing (endAtConfirm), so a force body proves the mode.
  await sheets[0].go(); await flush();
  out['tap.force'] = { sheets: forceSheets, bodies: endBodies, pending: S.endPending.has('t2') };
  reset();
  S.sessions = [sess('t3', { state: 'Thinking', waiting: false })];
  onEndTap(S.sessions[0]);
  await flush();
  out['tap.busy'] = { sheets: sheetOut(), toasts: take(), polled: queuePolls > 0 };

  // A pending end on a session that is not on screen: the poll that no
  // longer lists it says ended once, leaving the session on screen alone.
  reset();
  S.view = 'q';
  watchEnd('p', '1', 0n, '');
  await poll([sess('q')]);
  advance(300000);
  out.offScreen = { toasts: take(), current: S.current, pending: S.endPending.size };

  process.stdout.write(JSON.stringify(out));
})().catch(e => { console.error(e && e.stack || e); process.exit(1); });
`
