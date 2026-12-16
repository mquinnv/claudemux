package main

import (
	"regexp"
	"strings"
	"testing"
)

// keysOf returns the keys bound in one of the remote's key maps.
func keysOf(t *testing.T, name string) map[string]bool {
	t.Helper()
	src := string(webRemoteRawHTML)
	start := strings.Index(src, "const "+name+" = [")
	if start < 0 {
		t.Fatalf("webremote.html has no %s", name)
	}
	body := src[start:]
	body = body[:strings.Index(body, "\n];")]
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  \[\[([^\]]*)\]`).FindAllStringSubmatch(body, -1) {
		for _, k := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(m[1], -1) {
			out[k[1]] = true
		}
	}
	return out
}

// The help lists CHORD_HELP under both views. A line in it that says a bare
// key always works must name a key both views handle.
func TestRemoteHelpClaimsNoUnboundKey(t *testing.T) {
	src := string(webRemoteRawHTML)
	start := strings.Index(src, "const CHORD_HELP = [")
	if start < 0 {
		t.Fatal("webremote.html has no CHORD_HELP")
	}
	block := src[start:]
	block = block[:strings.Index(block, "\n];")]
	claims := regexp.MustCompile(`\b(\w) always\b`).FindAllStringSubmatch(block, -1)
	board, session := keysOf(t, "SWITCHBOARD_KEYS"), keysOf(t, "SESSION_KEYS")
	if !board["n"] || session["n"] {
		t.Fatalf("test premise changed: n bound on board=%v session=%v", board["n"], session["n"])
	}
	for _, c := range claims {
		if !board[c[1]] || !session[c[1]] {
			t.Errorf("help says %q always works, but not both views bind it (board=%v session=%v)", c[1], board[c[1]], session[c[1]])
		}
	}
}
