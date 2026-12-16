package main

import (
	"strings"
	"testing"
)

// The pages poll same-origin APIs. Behind Cloudflare Access an expired
// session turns every poll into a redirect to a login page on another
// origin. These tests drive the pages' real fetch code against a stubbed
// fetch to check that such a redirect reads as "signed out", not as "the
// lobby is not reachable".

// pageSlice returns page between the first from and the first to after it.
func pageSlice(t *testing.T, page, from, to string) string {
	t.Helper()
	i := strings.Index(page, from)
	if i < 0 {
		t.Fatalf("page lacks %q", from)
	}
	j := strings.Index(page[i:], to)
	if j < 0 {
		t.Fatalf("page lacks %q after %q", to, from)
	}
	return page[i : i+j]
}

// remoteSignedOutHarness runs the remote's api, failure handlers, doSend and
// pollQueue against a scripted fetch. Each fetch answer comes from replies.
const remoteSignedOutHarness = `
const out = {};
let token = 't', inside = true, checking = false;
const store = { del() {} };
const TOKEN_KEY = 'k';
const els = {
  signedout: { hidden: true },
  input: { value: 'my draft' },
};
const $ = id => els[id];
const autosize = () => {};
const toasts = [];
const toast = (m) => toasts.push(m);
let renders = 0;
const render = () => { renders++; };
const renderSetup = () => {};
const sessionVanished = () => false;
const pollDetail = () => {}, afterAnswer = () => {};
const S = { online: true, apiError: '', setupError: '', sessions: [], queue: [], replies: [], headless: [], budget: null, accounts: [], current: null };
const byName = () => null;
const applyPriorityHolds = () => {}, renderMeters = () => {}, forgetStale = () => {};
const settleEndPending = () => {}, awaitNewTick = () => {}, conductTick = () => {};
let queueSeq = 0, queueTimer = null;
const origSetTimeout = setTimeout;
globalThis.setTimeout = (fn, ms) => origSetTimeout(() => {}, 0);
const pageError = e => { throw e; };
const location = { reload() { out.reloaded = (out.reloaded || 0) + 1; } };
const calls = [];
let replies = [];
globalThis.fetch = (path, opts) => {
  calls.push({ path, redirect: opts && opts.redirect, method: (opts && opts.method) || 'GET' });
  const r = replies.shift();
  if (r === 'net') return Promise.reject(new TypeError('Failed to fetch'));
  return Promise.resolve(r);
};
const redirected = { type: 'opaqueredirect', ok: false, status: 0, json: () => Promise.reject(new Error('no body')) };
const goodQueue = { type: 'basic', ok: true, status: 200, json: async () => ({ sessions: [], queue: [] }) };
const document = { hidden: false };
const console2 = console; console.error = () => {};
async function attempt(fn) { try { await fn(); return null; } catch (e) { return e; } }
` + "@@SRC@@" + `
(async () => {
  // A redirected GET is signed out, and the fetch asked not to follow it.
  replies = [redirected];
  let e = await attempt(() => api('/api/remote/queue'));
  out.getCode = e && e.code; out.getMsg = e && e.message;
  out.getRedirect = calls[0].redirect;
  // A redirected POST never reached the lobby: signed out, not unconfirmed.
  replies = [redirected];
  e = await attempt(() => api('/api/remote/send', { name: 'x', text: 'hi' }));
  out.postCode = e && e.code; out.postRedirect = calls[1].redirect;
  // An ordinary network failure keeps today's message.
  replies = ['net'];
  e = await attempt(() => api('/api/remote/queue'));
  out.netCode = e && e.code; out.netMsg = e && e.message;
  // A failed poll shows the notice; it does not say offline and never reloads.
  replies = [redirected];
  await pollQueue();
  out.shown = els.signedout.hidden === false;
  out.stillOnline = S.online;
  // The next good poll clears it.
  replies = [goodQueue];
  await pollQueue();
  out.cleared = els.signedout.hidden === true;
  // A send that hits the redirect keeps the draft and shows the notice.
  replies = [redirected];
  await doSend('x', 'e1', 'my draft', { clearInput: true });
  out.draft = els.input.value;
  out.shownBySend = els.signedout.hidden === false;
  out.sentToast = toasts.some(m => /Sent to/.test(m));
  // A plain network failure on a poll goes offline, not signed out.
  replies = [goodQueue]; await pollQueue();
  replies = ['net']; await pollQueue();
  out.offline = S.online === false; out.noNoticeOnNet = els.signedout.hidden === true;
  out.reloaded = out.reloaded || 0;
  console2.log(JSON.stringify(out));
})();
`

func TestWebRemoteSignedOut(t *testing.T) {
	page := string(webRemoteHTML)
	src := string(webConductorJS) + "\n" + pageSlice(t, page, "class ApiError", "// ---------- conduction") + "\n" +
		pageSlice(t, page, "const OFF_MSG", "// With no token yet") + "\n" +
		jsFunction(t, page, "setSignedOut") + "\n" +
		// jsFunction stops at the {} default in doSend's signature.
		pageSlice(t, page, "async function doSend(", "async function offerReplaceAfterDismiss") + "\n" +
		jsFunction(t, page, "pollQueue")
	got := runPageHarness(t, strings.Replace(remoteSignedOutHarness, "@@SRC@@", src, 1))
	wantHarness(t, got, map[string]any{
		"getCode":       "signedout",
		"getMsg":        "Signed out. Reload to sign in again.",
		"getRedirect":   "manual",
		"postCode":      "signedout",
		"postRedirect":  "manual",
		"netCode":       "offline",
		"netMsg":        "lobby not reachable",
		"shown":         true,
		"stillOnline":   true,
		"cleared":       true,
		"draft":         "my draft",
		"shownBySend":   true,
		"sentToast":     false,
		"offline":       true,
		"noNoticeOnNet": true,
		"reloaded":      float64(0),
	})
}

// The notice is a static element with a Reload button; the page reloads
// only when the button is pressed.
func TestWebRemoteSignedOutMarkup(t *testing.T) {
	page := string(webRemoteHTML)
	for _, want := range []string{`id="signedout"`, `id="signedoutReload"`, "Signed out. Reload to sign in again."} {
		if !strings.Contains(page, want) {
			t.Errorf("remote page lacks %q", want)
		}
	}
	if !strings.Contains(page, `$('signedoutReload').onclick`) {
		t.Error("the Reload button has no click handler")
	}
}

// statusSignedOutHarness runs the status page's script against a fake DOM
// and a scripted fetch.
const statusSignedOutHarness = `
const out = {};
const els = {};
function fake(id) {
  const e = { id, hidden: true, textContent: '', className: '', children: [],
    style: {}, dataset: {},
    classList: { add() {}, remove() {}, toggle() {} },
    appendChild(c) { return c; }, replaceChildren() {}, addEventListener() {},
    setAttribute() {}, querySelector() { return null; } };
  return e;
}
const bodyClasses = new Set();
const document = {
  getElementById(id) { return els[id] || (els[id] = fake(id)); },
  createElement() { return fake(''); },
  createTextNode() { return fake(''); },
  body: { classList: { add: c => bodyClasses.add(c), remove: c => bodyClasses.delete(c) } },
};
const claudemuxTheme = { pref: 'auto', cycle() {}, onChange() {} };
const location = { reload() { out.reloaded = (out.reloaded || 0) + 1; } };
const timers = [];
const setTimeout = (fn) => { timers.push(fn); };
const calls = [];
let replies = [];
const fetch = (path, opts) => {
  calls.push({ path, redirect: opts && opts.redirect, method: (opts && opts.method) || 'GET' });
  const r = replies.shift();
  if (r === 'net') return Promise.reject(new TypeError('Failed to fetch'));
  return Promise.resolve(r);
};
const redirected = { type: 'opaqueredirect', ok: false, status: 0, json: () => Promise.reject(new Error('no body')) };
const good = { type: 'basic', ok: true, status: 200, json: async () => ({ sessions: [], counts: { sessions: 0, waiting: 0 }, taken_at: new Date().toISOString() }) };
const tick = () => new Promise(r => setImmediate(r));
// The HEAD probe goes first, then the first poll.
replies = [{ ok: false, status: 404 }, redirected];
@@SRC@@
(async () => {
  await tick(); await tick(); await tick();
  const poll = calls.find(c => c.path === '/api/fleet');
  out.pollRedirect = poll && poll.redirect;
  out.shown = els.signedout.hidden === false;
  out.meta = els['headline-meta'].textContent;
  out.offlineClass = bodyClasses.has('offline');
  // The next good poll clears the notice.
  replies = [good];
  timers.shift()(); await tick(); await tick(); await tick();
  out.cleared = els.signedout.hidden === true;
  // A network failure still reads as not reachable, with no notice.
  replies = ['net'];
  timers.shift()(); await tick(); await tick(); await tick();
  out.netMeta = els['headline-meta'].textContent;
  out.netNotice = els.signedout.hidden === true;
  out.reloaded = out.reloaded || 0;
  console.log(JSON.stringify(out));
})();
`

func TestWebPageSignedOut(t *testing.T) {
	page := string(webPageHTML)
	start := strings.Index(page, "<script>\n(function () {")
	end := strings.LastIndex(page, "</script>")
	if start < 0 || end < start {
		t.Fatal("status page script not found")
	}
	src := page[start+len("<script>") : end]
	for _, want := range []string{`id="signedout"`, `id="signedoutReload"`} {
		if !strings.Contains(page, want) {
			t.Errorf("status page lacks %q", want)
		}
	}
	got := runPageHarness(t, strings.Replace(statusSignedOutHarness, "@@SRC@@", src, 1))
	wantHarness(t, got, map[string]any{
		"pollRedirect": "manual",
		"shown":        true,
		"meta":         "Signed out. Reload to sign in again.",
		"cleared":      true,
		"netMeta":      "lobby not reachable",
		"netNotice":    true,
		"reloaded":     float64(0),
	})
}

// body.offline dims the page, but the signed-out bar and its Reload button are
// the one thing that must stay at full strength. Opacity cannot be undone on a
// child, so the dimming skips the bar.
func TestWebPageSignedOutBarNotDimmed(t *testing.T) {
	page := string(webPageHTML)
	if strings.Contains(page, "body.offline { opacity") {
		t.Error("body.offline dims the whole page, signed-out bar included")
	}
	if !strings.Contains(page, "body.offline > :not(#signedout) { opacity: .55; }") {
		t.Error("the offline dimming must leave out #signedout")
	}
}
