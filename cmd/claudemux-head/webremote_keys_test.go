package main

import (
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
