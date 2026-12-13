package main

import (
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// runPageHarness runs src in node and decodes the JSON object it prints.
func runPageHarness(t *testing.T, src string) map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	out, err := exec.Command(node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return got
}

func wantHarness(t *testing.T, got, want map[string]any) {
	t.Helper()
	for k, v := range want {
		if !reflect.DeepEqual(got[k], v) {
			t.Errorf("%s = %#v, want %#v", k, got[k], v)
		}
	}
}

// svEscHarness drives the page's real svEsc and backToQueue, with the real
// conductor, against stub views.
const svEscHarness = `
const LOBBY = WebConductor.LOBBY;
const els = { input: { value: '' }, escBtn: { classList: { contains: () => true }, click() {} } };
const $ = id => els[id];
const sessions = {
  b: { name: 'b', waiting: true, deferred: false, since_unix: 100, episode: 'e1' },
  c: { name: 'c', waiting: true, deferred: false, since_unix: 200, episode: 'e2' },
};
const byName = n => sessions[n] || null;
const snap = { sessions: Object.values(sessions), queue: ['b', 'c'] };
let held = false; const answeredHeld = () => held;
const toast = () => {}, render = () => {}, pollQueue = () => {};
let S;
const goView = v => { S.view = v; S.current = v === LOBBY ? null : v; };
// openB is a manual open of b: the conductor pauses there.
function openB(conduct) {
  S = { conduct, cond: WebConductor.create(), current: 'b', view: 'b', awaitNew: null };
  WebConductor.settle(S.cond, snap, 'b', Date.now());
}
const out = {};
openB(true); svEsc();
out.skipSnoozed = S.cond.snoozed.has('b'); out.skipView = S.view === LOBBY;
out.skipNext = WebConductor.settle(S.cond, snap, S.view, Date.now());
openB(true); els.input.value = 'draft'; svEsc(); els.input.value = '';
out.draftSnoozed = S.cond.snoozed.has('b'); out.draftView = S.view;
openB(false); svEsc();
out.standbySnoozed = S.cond.snoozed.has('b');
openB(true); held = true; svEsc(); held = false;
out.heldSnoozed = S.cond.snoozed.has('b');
console.log(JSON.stringify(out));
`

// TestWebRemoteEscSkipsManualOpen: Esc in the wide session view is skip
// (spec 2a). After a manual open the conductor is paused, so it snoozes
// the waiting episode in view before leaving and the conductor moves on to
// the next waiter instead of bouncing straight back. A draft holds the
// session (nothing snoozed, no move); standby and an answered episode
// snooze nothing.
func TestWebRemoteEscSkipsManualOpen(t *testing.T) {
	page := string(webRemoteHTML)
	src := string(webConductorJS) + "\n" + jsFunction(t, page, "svEsc") + "\n" +
		jsFunction(t, page, "backToQueue") + "\n" + svEscHarness
	wantHarness(t, runPageHarness(t, src), map[string]any{
		"skipSnoozed": true, "skipView": true, "skipNext": "c",
		"draftSnoozed": false, "draftView": "b",
		"standbySnoozed": false, "heldSnoozed": false,
	})
}

const arrivalHarness = `
let shown = true;
const els = { arrival: { classList: { contains: c => c === 'hidden' ? !shown : false, add: c => { if (c === 'hidden') shown = false; } } } };
const $ = id => els[id];
let arrivalTimer = null;
function ev(key) { return { key, prevented: false, stopped: false, preventDefault() { this.prevented = true; }, stopPropagation() { this.stopped = true; } }; }
const out = {};
for (const k of ['Shift', 'Control', 'Alt', 'Meta']) {
  const e = ev(k); arrivalKey(e);
  out[k] = shown && !e.prevented && !e.stopped;
}
const x = ev('X'); arrivalKey(x);
out.xSwallowed = x.prevented && x.stopped; out.xHides = !shown;
shown = true;
const c = ev(); arrivalClick(c);
out.clickSwallowed = c.prevented && c.stopped; out.clickHides = !shown;
const c2 = ev(); arrivalClick(c2);
out.laterClickPasses = !c2.prevented && !c2.stopped;
const k2 = ev('j'); arrivalKey(k2);
out.laterKeyPasses = !k2.prevented && !k2.stopped;
console.log(JSON.stringify(out));
`

// TestWebRemoteArrivalGuard: a bare modifier neither dismisses the arrival
// card nor acts, so a shifted shortcut's letter is the input the card
// swallows. A pointer dismisses it on a capture-phase click that goes no
// further, so a tap never falls through to the button beneath (a touch
// browser hit-tests the click after touchend, when a card hidden on
// pointerdown would already be gone).
func TestWebRemoteArrivalGuard(t *testing.T) {
	page := string(webRemoteHTML)
	src := jsLine(t, page, "MODIFIER_KEYS") + "\n" + jsFunction(t, page, "hideArrival") + "\n" +
		jsFunction(t, page, "arrivalKey") + "\n" + jsFunction(t, page, "arrivalClick") + "\n" + arrivalHarness
	wantHarness(t, runPageHarness(t, src), map[string]any{
		"Shift": true, "Control": true, "Alt": true, "Meta": true,
		"xSwallowed": true, "xHides": true,
		"clickSwallowed": true, "clickHides": true,
		"laterClickPasses": true, "laterKeyPasses": true,
	})
	for _, w := range []string{"document.addEventListener('keydown', arrivalKey, true);", "document.addEventListener('click', arrivalClick, true);"} {
		if !strings.Contains(page, w) {
			t.Errorf("page lacks %q", w)
		}
	}
	if strings.Contains(page, "'pointerdown', 'touchstart'") {
		t.Error("the arrival card must not hide on pointerdown/touchstart (tap-through)")
	}
}

const undeferHarness = `
const calls = []; let sheetGo = null, confirmGo = null, sendResults = [];
const sessions = { a: { name: 'a', deferred: true, defer_reason: 'CI', episode: 'e1', sleeping: false } };
const byName = n => sessions[n] || null;
function reasonSheet(o, pre, go) { sheetGo = go; }
function confirmSheet(t, b, label, go) { confirmGo = go; }
async function api(path, body) {
  calls.push(path + (body.replace ? ':replace' : ''));
  const r = path === '/api/remote/send' ? sendResults.shift() : null;
  if (r) { const e = new Error(r); e.code = r; throw e; }
  return {};
}
const afterAnswer = () => {}, toast = () => {}, autosize = () => {}, pollQueue = () => {}, pollDetail = () => {};
const handleWriteFailure = () => false;
const $ = () => ({ value: '' });
async function offerReplaceAfterDismiss() {}
const tick = () => new Promise(r => setTimeout(r, 0));
async function run(note, results) {
  calls.length = 0; sheetGo = confirmGo = null; sendResults = results;
  undeferWithNote('a');
  const closed = await sheetGo(note, () => {});
  const before = calls.join(',');
  if (confirmGo) { await confirmGo(); await tick(); }
  return { closed, before, after: calls.join(',') };
}
(async () => {
  const out = {};
  out.direct = await run('CI is green', []);
  out.confirm = await run('CI is green', ['draft']);
  out.refused = await run('CI is green', ['moved']);
  out.empty = await run('', []);
  console.log(JSON.stringify(out));
})();
`

// TestWebRemoteUndeferViaReplaceClearsDefer: the d key's note clears the
// defer once the send lands, on the draft confirm's "Replace and send"
// path as on the direct one; a refused send clears nothing.
func TestWebRemoteUndeferViaReplaceClearsDefer(t *testing.T) {
	page := string(webRemoteHTML)
	// doSend's default parameter (opts = {}) is a brace jsFunction would
	// take for its body: cut it at its closing line instead.
	i := strings.Index(page, "\nasync function doSend(")
	n := strings.Index(page[i+1:], "\n}\n")
	if i < 0 || n < 0 {
		t.Fatal("doSend not found in the page")
	}
	doSend := page[i+1 : i+1+n+2]
	src := jsFunction(t, page, "undeferMessage") + "\n" + doSend + "\n" +
		jsFunction(t, page, "undeferWithNote") + "\n" + undeferHarness
	got := runPageHarness(t, src)
	row := func(closed bool, before, after string) map[string]any {
		return map[string]any{"closed": closed, "before": before, "after": after}
	}
	wantHarness(t, got, map[string]any{
		"direct":  row(true, "/api/remote/send,/api/remote/defer", "/api/remote/send,/api/remote/defer"),
		"confirm": row(true, "/api/remote/send", "/api/remote/send,/api/remote/send:replace,/api/remote/defer"),
		"refused": row(true, "/api/remote/send", "/api/remote/send"),
		"empty":   row(true, "/api/remote/defer", "/api/remote/defer"),
	})
}

const wakeHarness = `
const sessions = { z: { name: 'z', sleeping: true } };
const byName = n => sessions[n] || null;
let wakeResolve = null;
function wakeSleeper() { return new Promise(r => { wakeResolve = r; }); }
let S;
function openSession(n) { S.awaitNew = null; S.view = n; }
(async () => {
  const out = {};
  S = { sel: 'z', view: 'LOBBY', awaitNew: null };
  let p = swOpenSel();
  openSession('other');
  wakeResolve(true); await p;
  out.movedAwait = S.awaitNew; out.movedView = S.view;
  S = { sel: 'z', view: 'LOBBY', awaitNew: null };
  p = swOpenSel(); wakeResolve(true); await p;
  out.stayedAwait = S.awaitNew && S.awaitNew.name;
  console.log(JSON.stringify(out));
})();
`

// TestWebRemoteWokenSleeperYieldsToManualOpen: a session opened by hand
// while a sleeper wakes wins; the woken sleeper does not take the view
// over later.
func TestWebRemoteWokenSleeperYieldsToManualOpen(t *testing.T) {
	src := jsFunction(t, string(webRemoteHTML), "swOpenSel") + "\n" + wakeHarness
	wantHarness(t, runPageHarness(t, src), map[string]any{
		"movedAwait": nil, "movedView": "other", "stayedAwait": "z",
	})
}
