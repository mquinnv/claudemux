package main

import (
	"strings"
	"testing"
)

// The remote page with control by sign-in: it asks the lobby before it
// asks for a token, sends X-Ondeck-Remote on every call, and falls back to
// sign-in when a saved token is refused. These drive the page's real api,
// failure handlers, probeSetup and pollQueue against a scripted lobby.

const signInHarness = `
const out = {};
let token = '', inside = false, checking = false;
const saved = { k: '' };
const store = { del(k) { saved[k] = ''; } };
const TOKEN_KEY = 'k';
const els = { signedout: { hidden: true } };
const $ = id => els[id];
const toast = () => {};
// views records what each render showed: 'in', 'checking' or 'box'.
let views = [];
const render = () => { views.push(inside ? 'in' : checking ? 'checking' : 'box'); };
let setups = 0;
const renderSetup = () => { setups++; };
const sessionVanished = () => false;
const pollDetail = () => {};
let S;
const byName = () => null;
const applyPriorityHolds = () => {}, renderMeters = () => {}, forgetStale = () => {};
const settleEndPending = () => {}, awaitNewTick = () => {}, conductTick = () => {};
let opened = 0;
const openPendingNewSheet = () => { opened++; };
let queueSeq = 0, queueTimer = null;
const realSetTimeout = setTimeout;
globalThis.setTimeout = () => 0;
const pageError = e => { throw e; };
const document = { hidden: false };
console.error = () => {};
// lobby answers one call from its headers: a function of
// (bearer, pageHeader) returning a response.
let lobby = null, calls = [];
globalThis.fetch = (path, opts) => {
  const h = (opts && opts.headers) || {};
  const bearer = (h['Authorization'] || '').replace(/^Bearer /, '');
  calls.push({ path, bearer, page: h['X-Ondeck-Remote'] || '' });
  return Promise.resolve(lobby(bearer, h['X-Ondeck-Remote'] || ''));
};
const json = (status, body) => ({ type: 'basic', ok: status < 300, status, json: async () => body });
const ok = () => json(200, { sessions: [], queue: [] });
const noToken = () => json(401, { code: 'token', message: 'missing or wrong remote token' });
const notAllowed = () => json(403, { code: 'not_allowed', message: 'You are signed in as Other@example.com, which may not control sessions here.' });
const originRefused = () => json(403, { code: 'origin', message: 'This request did not come from the remote page.' });
const redirected = () => ({ type: 'opaqueredirect', ok: false, status: 0, json: () => Promise.reject(new Error('no body')) });
const flush = async () => { for (let i = 0; i < 20; i++) await new Promise(r => realSetTimeout(r, 0)); };
function reset(tok) {
  token = tok; saved.k = tok; inside = !!tok; checking = false;
  S = { online: true, apiError: '', setupError: '', sessions: [], queue: [], replies: [], headless: [], budget: null, accounts: [], current: null };
  views = []; calls = []; setups = 0; opened = 0; els.signedout.hidden = true;
}
// start runs the page's opening move: poll with a token, else ask.
async function start() { if (inside) pollQueue(); else probeSetup(); await flush(); }
@@SRC@@
(async () => {
  // A listed person with no token: in, with no token box ever shown.
  reset(''); lobby = (b, p) => p === '1' ? ok() : noToken();
  await start();
  out.listed = { inside, box: views.includes('box'), bearerSent: calls.some(c => c.bearer), allPage: calls.every(c => c.page === '1'), opened };

  // An unlisted person: the token box, saying who they are.
  reset(''); lobby = () => notAllowed();
  await start();
  out.unlisted = { inside, last: views[views.length - 1], msg: S.setupError };

  // No identity at all: the token box with nothing to say.
  reset(''); lobby = () => noToken();
  await start();
  out.anon = { inside, last: views[views.length - 1], msg: S.setupError };

  // A stale saved token, listed person: dropped, then in by sign-in.
  reset('stale'); lobby = (b) => b ? noToken() : ok();
  await start();
  out.stale = { inside, token, saved: saved.k, box: views.includes('box'), last: views[views.length - 1] };

  // A stale saved token and no sign-in: the box, saying the token failed.
  reset('stale'); lobby = () => noToken();
  await start();
  out.staleAnon = { inside, token, last: views[views.length - 1], msg: S.setupError };

  // A stale saved token, unlisted: the box, naming them.
  reset('stale'); lobby = (b) => b ? notAllowed() : notAllowed();
  await start();
  out.staleUnlisted = { inside, token, last: views[views.length - 1], msg: S.setupError };

  // A good token works as before, and still sends the page header.
  reset('good'); lobby = (b) => b === 'good' ? ok() : noToken();
  await start();
  out.good = { inside, token, box: views.includes('box'), bearer: calls[0].bearer, page: calls[0].page };

  // An expired login while asking: the signed-out notice, no token box.
  reset(''); lobby = () => redirected();
  await start();
  out.signedOut = { shown: !els.signedout.hidden, box: views.includes('box') };

  // A request refused as not from the page, while asking: the server's
  // message, not the "remote control is off" text.
  reset(''); lobby = () => originRefused();
  await start();
  out.originProbe = { inside, msg: S.setupError };

  // The same refusal on a poll after getting in.
  reset(''); let polls = 0; lobby = () => polls++ === 0 ? ok() : originRefused();
  await start(); pollQueue(); await flush();
  out.originPoll = { inside, msg: S.apiError };

  console.log(JSON.stringify(out));
})();
`

func TestWebRemotePageSignIn(t *testing.T) {
	page := string(webRemoteHTML)
	src := string(webConductorJS) + "\n" + pageSlice(t, page, "class ApiError", "// ---------- conduction") + "\n" +
		pageSlice(t, page, "const OFF_MSG", "$('signedoutReload')") + "\n" +
		jsFunction(t, page, "pollQueue")
	got := runPageHarness(t, strings.Replace(signInHarness, "@@SRC@@", src, 1))
	msg := "You are signed in as Other@example.com, which may not control sessions here."
	originMsg := "This request did not come from the remote page."
	wantHarness(t, got, map[string]any{
		"listed":        map[string]any{"inside": true, "box": false, "bearerSent": false, "allPage": true, "opened": float64(1)},
		"unlisted":      map[string]any{"inside": false, "last": "box", "msg": msg},
		"anon":          map[string]any{"inside": false, "last": "box", "msg": ""},
		"stale":         map[string]any{"inside": true, "token": "", "saved": "", "box": false, "last": "in"},
		"staleAnon":     map[string]any{"inside": false, "token": "", "last": "box", "msg": "That token was refused."},
		"staleUnlisted": map[string]any{"inside": false, "token": "", "last": "box", "msg": "That token was refused. " + msg},
		"good":          map[string]any{"inside": true, "token": "good", "box": false, "bearer": "good", "page": "1"},
		"signedOut":     map[string]any{"shown": true, "box": false},
		"originProbe":   map[string]any{"inside": false, "msg": originMsg},
		"originPoll":    map[string]any{"inside": true, "msg": originMsg},
	})
}

// The refusal is put on the page as text, never as HTML.
func TestWebRemoteSetupErrorIsText(t *testing.T) {
	src := jsFunction(t, string(webRemoteHTML), "renderSetup")
	if strings.Contains(src, "innerHTML") || strings.Contains(src, "insertAdjacentHTML") {
		t.Fatal("renderSetup must insert text, not HTML")
	}
	if !strings.Contains(src, "el('p', null, S.setupError)") {
		t.Fatal("renderSetup must show S.setupError through el(), which sets textContent")
	}
}
