package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// The arrival card's harness: a tiny DOM that records what showArrival builds,
// the page's real showArrival and conductTick, and the real conductor.
const arrivalCardPrelude = `
function node(tag) {
  return {
    tag, className: '', children: [], style: {}, _text: '',
    classes: new Set(),
    classList: null,
    set textContent(v) { this._text = String(v); this.children = []; },
    get textContent() { return this._text + this.children.map(c => c.textContent).join(''); },
    set innerHTML(v) { throw new Error('innerHTML is not allowed for names'); },
    append(...kids) { this.children.push(...kids); },
  };
}
function mk(tag) {
  const n = node(tag);
  n.classList = {
    add: c => n.classes.add(c), remove: c => n.classes.delete(c),
    contains: c => n.classes.has(c) || n.className.split(' ').includes(c),
    toggle: (c, on) => { if (on) n.classes.add(c); else n.classes.delete(c); },
  };
  return n;
}
const els = { arrival: mk('div'), arrivalCard: mk('div'), arrivalTrain: mk('pre'), arrivalBoard: mk('div'), arrivalCap: mk('div') };
els.arrival.classes.add('hidden');
const $ = id => els[id];
function el(tag, cls, text) { const e = mk(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; }
function text(n) { return n.textContent; }
function find(n, cls) { const out = []; (function w(x) { if (x.className.split(' ').includes(cls)) out.push(x); x.children.forEach(w); })(n); return out; }
const sessions = {
  a: { name: 'a', color: '#aa00ff', topic: 'backfill <b>regions</b>', model: 'claude-opus-5', context_pct: 38 },
};
const byName = n => sessions[n] || null;
const S = { banner: 'scoreboard', sessions: [], queue: [] };
const ARRIVAL_DEFAULT_ACCENT = '#00afff';
const setTimeout = () => 0, clearTimeout = () => {};
let arrivalTimer = null;
const out = {};
`

func arrivalSrc(t *testing.T, tail string) string {
	t.Helper()
	page := string(webRemoteHTML)
	return string(webConductorJS) + "\n" + arrivalCardPrelude + "\n" +
		jsLine(t, page, "ARRIVAL_HOLD_MS") + "\n" +
		jsFunction(t, page, "hideArrival") + "\n" + jsFunction(t, page, "showArrival") + "\n" + tail
}

// The scoreboard says what the terminal's card says: NOW UP, ON DECK, the
// count, and the dimmed "no one waiting". A name is text, never markup.
func TestWebRemoteScoreboardCard(t *testing.T) {
	src := arrivalSrc(t, `
sessions['a<b>x</b>'] = Object.assign({}, sessions.a, { name: 'a<b>x</b>' });
showArrival('a<b>x</b>', { next: 'mobile-app', more: 2 });
out.shown = !els.arrival.classes.has('hidden');
out.board = text(els.arrivalBoard);
out.trainHidden = els.arrivalTrain.classes.has('hidden');
out.boardHidden = els.arrivalBoard.classes.has('hidden');
out.cap = text(els.arrivalCap);
out.moreDim = find(els.arrivalBoard, 'ar-more').map(text);
out.nowColor = find(els.arrivalBoard, 'ar-now')[0].style.color;
showArrival('a<b>x</b>', { next: 'mobile-app', more: 0 });
out.noMore = text(els.arrivalBoard);
showArrival('a<b>x</b>', { next: '', more: 0 });
out.empty = text(els.arrivalBoard);
out.emptyDim = find(els.arrivalBoard, 'ar-dim').map(text).includes('no one waiting');
console.log(JSON.stringify(out));
`)
	got := runPageHarness(t, src)
	wantHarness(t, got, map[string]any{
		"shown":       true,
		"board":       "NOW UP" + "a<b>x</b>" + "ON DECK" + "mobile-app" + "+2 more",
		"trainHidden": true, "boardHidden": false,
		"cap":      "▌ backfill <b>regions</b>opus 5 · 38% context",
		"moreDim":  []any{"+2 more"},
		"noMore":   "NOW UP" + "a<b>x</b>" + "ON DECK" + "mobile-app",
		"empty":    "NOW UP" + "a<b>x</b>" + "ON DECK" + "no one waiting",
		"emptyDim": true, "nowColor": "#aa00ff",
	})
}

// The train card is today's markup, now escorted by ondeck, and shows no box.
func TestWebRemoteTrainCard(t *testing.T) {
	src := arrivalSrc(t, `
S.banner = 'train';
showArrival('a', { next: 'b', more: 3 });
out.trainHidden = els.arrivalTrain.classes.has('hidden');
out.boardHidden = els.arrivalBoard.classes.has('hidden');
out.cap = text(els.arrivalCap);
console.log(JSON.stringify(out));
`)
	wantHarness(t, runPageHarness(t, src), map[string]any{
		"trainHidden": false, "boardHidden": true,
		"cap": "▌ backfill <b>regions</b>a · escorted by ondeckopus 5 · 38% context",
	})
	if strings.Contains(string(webRemoteHTML), "escorted by claudemux") {
		t.Error("the web train still says escorted by claudemux")
	}
}

// conductTick feeds the card the browser's own queue: no answered-and-held
// session, no snoozed one, never the session arrived at. banner none shows no
// card at all.
func TestWebRemoteConductTickDeck(t *testing.T) {
	page := string(webRemoteHTML)
	src := string(webConductorJS) + "\n" + jsFunction(t, page, "conductTick") + `
const LOBBY = WebConductor.LOBBY;
const w = (name, since) => ({ name, waiting: true, deferred: false, booting: false, stay: false, since_unix: since, episode: 'e' + name });
const els = { input: { value: '' } };
const $ = id => els[id];
const toast = () => {};
let held = new Set();
const answeredHeld = s => held.has(s.name);
const shows = [];
const showArrival = (name, deck) => shows.push({ name, deck });
const goView = v => { S.view = v; };
const now = Date.now() / 1000;
function fresh(banner) {
  shows.length = 0; held = new Set();
  const ss = ['a', 'b', 'c', 'd', 'e'].map((n, i) => w(n, 100 + i));
  return { conduct: true, cond: WebConductor.create(), view: LOBBY, banner, sessions: ss, queue: ss.map(s => s.name) };
}
var S;
const out = {};
S = fresh('scoreboard');
S.cond.snoozed.set('c', { since: 102, at: Date.now() });
held.add('d');
conductTick();
out.first = shows[0];
S = fresh('none'); conductTick(); out.noneShows = shows.length;
S = fresh('train'); conductTick(); out.trainShows = shows.length;
console.log(JSON.stringify(out));
`
	got := runPageHarness(t, src)
	want := map[string]any{"name": "a", "deck": map[string]any{"next": "b", "more": float64(1)}}
	// a is the target; b and e wait behind it; c is snoozed and d is held.
	if b, _ := json.Marshal(got["first"]); string(b) != `{"deck":{"more":1,"next":"b"},"name":"a"}` {
		t.Errorf("first card = %s, want %v", b, want)
	}
	wantHarness(t, got, map[string]any{"noneShows": float64(0), "trainShows": float64(1)})
}

// The polled payload carries conductor.banner; the page reads it.
func TestWebRemoteQueueCarriesBanner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for _, want := range []string{bannerScoreboard, bannerTrain, bannerNone} {
		cfg := defaultConfig()
		cfg.Conductor.Banner = want
		r := newWebRemote(testFleet(idleSession()), cfg, testRemoteToken, nil)
		if got := r.queueView().Banner; got != want {
			t.Errorf("banner = %q, want %q", got, want)
		}
	}
	if !strings.Contains(string(webRemoteHTML), "WebConductor.bannerStyle(q.banner)") {
		t.Error("the page does not read banner from the queue payload")
	}
}
