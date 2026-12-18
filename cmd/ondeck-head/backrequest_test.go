package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseBackRequest(t *testing.T) {
	now := time.Unix(1_754_700_000, 0)
	cases := []struct {
		name     string
		value    string
		wantOK   bool
		wantLeft string
	}{
		{"round trip", backRequestValue("api", now), true, "api"},
		{"just made", backRequestValue("web-2", now.Add(-time.Second)), true, "web-2"},
		{"empty", "", false, ""},
		{"no time", "api", false, ""},
		{"no name", " 1754700000000000000", false, ""},
		{"bad time", "api soon", false, ""},
		{"stale", backRequestValue("api", now.Add(-conductStaleAfter)), false, ""},
	}
	for _, c := range cases {
		tok, left, ok := parseBackRequest(c.value, now)
		if ok != c.wantOK || left != c.wantLeft {
			t.Errorf("%s: parseBackRequest(%q) = ok %v left %q, want %v %q", c.name, c.value, ok, left, c.wantOK, c.wantLeft)
		}
		if ok && tok != c.value {
			t.Errorf("%s: token %q, want the raw value", c.name, tok)
		}
	}
	if backRequestValue("api", now) == backRequestValue("api", now.Add(time.Nanosecond)) {
		t.Error("two presses must make two tokens")
	}
}

func TestParseLobbyPollBackRequest(t *testing.T) {
	p := parseLobbyPoll("R\t\nH\t\nN\t\nB\tapi 5\nB\tapi 5\nZ\n")
	if p.backReq != "api 5" {
		t.Errorf("backReq = %q, want %q", p.backReq, "api 5")
	}
	args := strings.Join(lobbyPollArgs("", "beat"), " ")
	if !strings.Contains(args, lobbyTagBack+"#{"+backRequestOption+"}") {
		t.Errorf("poll does not read the back request: %s", args)
	}
	// The back request is a global, read ahead of the listings like the
	// others, so a failed listing still carries it.
	if i, j := strings.Index(args, backRequestOption), strings.Index(args, lobbyTagSession); i < 0 || i > j {
		t.Errorf("back request must be read before the listings: %s", args)
	}
}

// The popup's ⌫ lands on the poll as a note to the conductor, once per press,
// even on a poll whose listing failed.
func TestSwModelNotesBackRequest(t *testing.T) {
	now := time.Now()
	m := swTestModel()
	req := backRequestValue("api", now)
	next, _ := m.Update(swSnapshotMsg{at: now, backReq: req, err: errors.New("tmux is wedged")})
	m = next.(swModel)
	if m.cond.backFrom != "api" || !m.cond.backAt.Equal(now) {
		t.Fatalf("backFrom %q at %v, want api at %v", m.cond.backFrom, m.cond.backAt, now)
	}
	// Re-read of the same press: not noted again.
	m.cond.backFrom = ""
	next, _ = m.Update(swSnapshotMsg{at: now.Add(time.Second), backReq: req, err: errors.New("still wedged")})
	if got := next.(swModel).cond.backFrom; got != "" {
		t.Errorf("an already-noted request must not be noted again, backFrom = %q", got)
	}
	// A stale one is never noted.
	m = swTestModel()
	next, _ = m.Update(swSnapshotMsg{at: now, backReq: backRequestValue("api", now.Add(-time.Minute)), err: errors.New("x")})
	if got := next.(swModel).cond.backFrom; got != "" {
		t.Errorf("a stale request must not be noted, backFrom = %q", got)
	}
}
