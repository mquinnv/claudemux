package main

import (
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// webKeyMapBody is the source of one of the page's key maps, from its
// declaration to the closing "];" at the start of a line.
func webKeyMapBody(t *testing.T, page, name string) string {
	t.Helper()
	start := strings.Index(page, "const "+name+" = [")
	if start < 0 {
		t.Fatalf("page does not define %s", name)
	}
	end := strings.Index(page[start:], "\n];")
	if end < 0 {
		t.Fatalf("%s has no closing ];", name)
	}
	return page[start : start+end]
}

// webFooterKeys reads a footer constant ('? keys · j/k select · ...') and
// returns the event keys its entries name, as the key maps spell them.
func webFooterKeys(t *testing.T, page, name string) []string {
	t.Helper()
	m := regexp.MustCompile(`const ` + name + ` = '([^']*)'`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("page does not define %s", name)
	}
	named := map[string]string{"space": " ", "esc": "Escape", "enter": "Enter", "tab": "Tab"}
	var keys []string
	for _, entry := range strings.Split(m[1], " · ") {
		tok := strings.Fields(entry)[0]
		alts := []string{tok}
		if tok != "1-9" && strings.Contains(tok, "/") && len(tok) > 1 {
			alts = strings.Split(tok, "/")
		}
		for _, k := range alts {
			if v, ok := named[k]; ok {
				k = v
			}
			keys = append(keys, k)
		}
	}
	return keys
}

// TestWebRemoteKeyMapsMirrorTerminal: the wide page dispatches its keys
// through one map per view, and every key a view's footer advertises is in
// that view's map.
func TestWebRemoteKeyMapsMirrorTerminal(t *testing.T) {
	page := string(webRemoteHTML)
	for _, c := range []struct{ footer, keys string }{
		{"SW_FOOTER", "SWITCHBOARD_KEYS"},
		{"SV_FOOTER", "SESSION_KEYS"},
	} {
		body := webKeyMapBody(t, page, c.keys)
		for _, k := range webFooterKeys(t, page, c.footer) {
			if !strings.Contains(body, "'"+k+"'") {
				t.Errorf("%s advertises %q but %s has no such key", c.footer, k, c.keys)
			}
		}
	}
	// The terminal's own extras that no footer lists.
	for _, k := range []string{"N", "S", "X", "ArrowDown", "ArrowUp"} {
		if !strings.Contains(webKeyMapBody(t, page, "SWITCHBOARD_KEYS"), "'"+k+"'") {
			t.Errorf("SWITCHBOARD_KEYS lacks the lobby's %q", k)
		}
	}
	for _, k := range []string{"S", "o"} {
		if !strings.Contains(webKeyMapBody(t, page, "SESSION_KEYS"), "'"+k+"'") {
			t.Errorf("SESSION_KEYS lacks %q", k)
		}
	}
	for _, stale := range []string{"Skip to the next waiting session", "when pinned", "const HELP = ["} {
		if strings.Contains(page, stale) {
			t.Errorf("page still has the old help text %q", stale)
		}
	}
	if !strings.Contains(page, "SWITCHBOARD_KEYS : SESSION_KEYS") {
		t.Error("onShortcut/showHelp must pick the map for the current view")
	}
}

// keysHarness drives the page's real onShortcut in node against stub
// views: each case prints what the key reached.
const keysHarness = `
class Element {} class HTMLElement extends Element {}
const calls = [];
const hidden = () => ({ classList: { contains: c => c === 'hidden' } });
const els = { newSheet: hidden(), sheet: hidden(), confirmHost: { childNodes: [], textContent: '', querySelector: () => null } };
const $ = id => els[id];
const WIDE = { matches: true }; const token = 't', inside = true;
let sw = true; const swShown = () => sw;
const KEYS = { restart: null }; const FIND = { on: false };
const SWITCHBOARD_KEYS = [[['X'], '', () => calls.push('X')], [['j'], '', () => calls.push('j')], [['Escape'], '', () => calls.push('esc')]];
const SESSION_KEYS = [[['c'], '', () => calls.push('c')], [['s'], '', () => calls.push('s')]];
function viewKeys() { return sw ? SWITCHBOARD_KEYS : SESSION_KEYS; }
const closeFind = () => { FIND.on = false; calls.push('closeFind'); };
const restartGo = fresh => { KEYS.restart = null; calls.push(fresh ? 'fresh' : 'resume'); };
const render = () => {}, backToQueue = () => {}, openFind = () => {}, openNewSheet = () => {}, closeNewSheet = () => {};
function key(k, repeat) {
  calls.length = 0;
  onShortcut({ key: k, repeat: !!repeat, metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, isComposing: false,
    target: null, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } });
  return calls.join(',');
}
const out = {};
out.X = key('X'); out.Xrepeat = key('X', true);
out.jrepeat = key('j', true);
sw = false;
out.srepeat = key('s', true);
KEYS.restart = { name: 'a' }; out.crepeatArmed = key('c', true); out.armedStill = !!KEYS.restart;
out.cArmed = key('c');
sw = true; FIND.on = true; out.escFind = key('Escape'); out.escAfter = key('Escape');
console.log(JSON.stringify(out));
`

// TestWebRemoteKeyRepeatAndFind: a held key repeats only j/k/↓/↑, so a
// held X or c can never arm and fire; Esc closes a find left open before
// it means "back".
func TestWebRemoteKeyRepeatAndFind(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	page := string(webRemoteHTML)
	src := jsLine(t, page, "MODIFIER_KEYS") + "\n" + jsLine(t, page, "REPEAT_KEYS") + "\n" +
		jsFunction(t, page, "onShortcut") + "\n" + keysHarness
	out, err := exec.Command(node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := map[string]any{"X": "X", "Xrepeat": "", "jrepeat": "j", "srepeat": "", "crepeatArmed": "", "armedStill": true,
		"cArmed": "resume", "escFind": "closeFind", "escAfter": "esc"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

// TestWebUndeferMessageMatchesLobby: the d key's note is what the lobby
// types (deferpub.go undeferMessage).
func TestWebUndeferMessageMatchesLobby(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	cases := [][2]string{{"waiting on CI", "CI is green"}, {"", "Ana replied"}, {"x", "/done"}}
	src := jsFunction(t, string(webRemoteHTML), "undeferMessage") + "\nconsole.log(JSON.stringify(" +
		`[["waiting on CI", "CI is green"], ["", "Ana replied"], ["x", "/done"]].map(([b, t]) => undeferMessage(b, t))));`
	out, err := exec.Command(node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for i, c := range cases {
		if want := undeferMessage(c[0], c[1]); got[i] != want {
			t.Errorf("undeferMessage(%q, %q) = %q, want %q", c[0], c[1], got[i], want)
		}
	}
}

// TestWebRemoteKeyParityRulings: the switchboard's D leaves a sleeper
// alone, d asks before undeferring, and the c prompt arms only where it
// shows.
func TestWebRemoteKeyParityRulings(t *testing.T) {
	page := string(webRemoteHTML)
	sw := webKeyMapBody(t, page, "SWITCHBOARD_KEYS")
	for _, want := range []string{
		"[['D'], 'Edit blocker', () => { const s = byName(S.sel); if (!s || s.sleeping) return false;",
		"deferSession(s.name, { ask: true })",
	} {
		if !strings.Contains(sw, want) {
			t.Errorf("SWITCHBOARD_KEYS lacks %q", want)
		}
	}
	if !strings.Contains(webKeyMapBody(t, page, "SESSION_KEYS"), "deferSession(s.name, { ask: true })") {
		t.Error("SESSION_KEYS d must ask what unblocked it")
	}
	rk := jsFunction(t, page, "restartKey")
	for _, want := range []string{"S.detail.session.name !== s.name", "querySelector('.sv-prompt')", "'loading…'"} {
		if !strings.Contains(rk, want) {
			t.Errorf("restartKey lacks %q", want)
		}
	}
	if !strings.Contains(page, "addEventListener('blur', () => { if (FIND.on && !SW.findInput.value) closeFind(false); })") {
		t.Error("an empty find must close when it loses focus")
	}
}

// An event wait reads differently from free text on the web too: both pages'
// blockerGlyph says ⧗ exactly when eventInText finds an @event, and every
// place they draw a blocker asks it.
func TestWebBlockerGlyphMatchesEventInText(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	cases := []string{"@beejax-roll", "@beejax-roll clean up", "@Bad", "waiting on CI", "", "@", "@a\tb", "email@x"}
	in, _ := json.Marshal(cases)
	re := regexp.MustCompile(`function blockerGlyph\(reason, other\) \{.*\}`)
	for _, p := range []struct {
		name, page string
		calls      int
	}{{"webpage.html", string(webPageHTML), 2}, {"webremote.html", string(webRemoteHTML), 3}} {
		fn := re.FindString(p.page)
		if fn == "" {
			t.Fatalf("%s has no blockerGlyph", p.name)
		}
		if n := strings.Count(p.page, "blockerGlyph(") - 1; n != p.calls {
			t.Errorf("%s calls blockerGlyph %d times, want %d (every blocker it draws)", p.name, n, p.calls)
		}
		out, err := exec.Command(node, "-e", fn+"\nconsole.log(JSON.stringify("+string(in)+".map(r => blockerGlyph(r, 'x'))));").CombinedOutput()
		if err != nil {
			t.Fatalf("node: %v\n%s", err, out)
		}
		var got []string
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		for i, c := range cases {
			want := "x"
			if _, ok := eventInText(c); ok {
				want = "⧗"
			}
			if got[i] != want {
				t.Errorf("%s: blockerGlyph(%q) = %q, want %q", p.name, c, got[i], want)
			}
		}
	}
}
