package main

import (
	"encoding/json"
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
	m := regexp.MustCompile(`(?m)^(async )?function ` + regexp.QuoteMeta(name) + `\(`).FindStringIndex(page)
	if m == nil {
		t.Fatalf("function %s not found in the page", name)
	}
	start := m[0]
	open := strings.IndexByte(page[start:], '{')
	if open < 0 {
		t.Fatalf("function %s has no body", name)
	}
	depth := 0
	for i := start + open; i < len(page); i++ {
		switch c := page[i]; c {
		case '\'', '"', '`':
			for i++; i < len(page) && page[i] != c; i++ {
				if page[i] == '\\' {
					i++
				}
			}
		case '/':
			if i+1 < len(page) && page[i+1] == '/' {
				i += strings.IndexByte(page[i:], '\n')
			} else if i+1 < len(page) && page[i+1] == '*' {
				i += strings.Index(page[i:], "*/") + 1
			}
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return page[start : i+1]
			}
		}
	}
	t.Fatalf("function %s never closes", name)
	return ""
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
		t.Skip("node not installed")
	}
	page := string(webRemoteHTML)
	var src strings.Builder
	src.WriteString(endHarnessPrelude)
	for _, name := range []string{
		"END_FOLLOWUP_MS", "END_EXITING_FOLLOWUP_MS", "END_STALE_MS", "END_RECHECK_MS", "END_GIVEUP_MS",
		"END_CLOCK_SKEW_MS", "FORCE_RESTING", "forceRests", "byName", "endNote", "isGlobalFailure",
		"queueTimer", // also declares detailTimer, detailSeq and queueSeq
	} {
		src.WriteString(jsLine(t, page, name) + "\n")
	}
	for _, name := range []string{
		"endMode", "sessionVanished", "pollQueue", "pollDetail", "endUnavailable", "endAtConfirm",
		"watchEnd", "endVerdictMatches", "armEndFollowup", "endFailed", "endedToast", "settleEndPending",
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
		"b.match": []any{true, true, false, false, false},
		"b":       list("! b did not end: refused."),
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
		// (g) A stale queue warns once and gives up END_GIVEUP_MS after the tap.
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
let token = 'tok';
// The API: the queue answers with queuePayload (or throws queueError); a
// session detail throws detailError (or answers {}).
let queuePayload = null, queueError = null, detailError = null;
async function api(path) {
  if (path === '/api/remote/queue') { if (queueError) throw queueError; return queuePayload; }
  if (detailError) throw detailError;
  return {};
}
function handleApiFailure() { S.online = false; }
function renderMeters() {} function forgetStale() {} function render() {} function renderDetail() {}
function pageError(e) { throw e; }
function pickCurrent() { return S.current && byName(S.current) ? S.current : null; }
let S;
function reset() {
  S = { sessions: [], queue: [], replies: [], headless: [], current: null, pinned: null, conduct: true,
    detail: null, detailError: '', detailAt: 0, screenTall: false, online: true, endPending: new Map(), queueAt: now };
  toasts = []; inputEl.value = ''; timers.clear(); queuePayload = null; queueError = null; detailError = null;
}
const flush = () => new Promise(r => setImmediate(r));
// poll runs the page's pollQueue against sessions and headless.
async function poll(sessions, headless) {
  queuePayload = { sessions, queue: [], headless: headless || [] };
  await pollQueue(); await flush();
}
function take() { const t = toasts; toasts = []; return t; }
const sess = (name, o) => Object.assign({ name, state: 'Idle', waiting: true, closing: '' }, o || {});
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
  out['b.match'] = ['5000', '6000', '4999', '7000', 'junk'].map(at => endVerdictMatches(p, { at }));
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
  S.current = 'c2';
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
  S.current = 'e';
  watchEnd('e', '1', 0n, '');
  detailError = { code: 'gone', message: 'gone' };
  queuePayload = { sessions: [], queue: [], headless: ['e'] };
  await pollDetail(); await flush(); await flush();
  advance(300000);
  out.e = take();

  reset();
  await poll([sess('e')]);
  S.current = 'e';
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
  S.current = 'e3';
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

  // (g) No poll ever comes back after the tap.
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

  process.stdout.write(JSON.stringify(out));
})().catch(e => { console.error(e && e.stack || e); process.exit(1); });
`
