package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A sleeping session has no tmux session to list. It is decided from its
// record's launch directory, so it is resolved (shown or hidden) and no
// longer sends every publish into a fresh pass.
func TestWebPrivacyDecidesSleepersFromTheirRecord(t *testing.T) {
	p, _ := fakePrivacy([]string{"acme"},
		map[string]string{"live": "/l"},
		map[string]string{"/l": "git@github.com:acme/open.git", "/s": "git@github.com:acme/secret.git", "/o": "git@github.com:acme/open.git"},
		map[string]bool{"acme/secret": true}, nil)
	p.listSleepers = func() map[string]string {
		return map[string]string{"napping": "/s", "dozing": "/o", "lost": "", "moved": "/gone"}
	}
	p.dirExists = func(dir string) bool { return dir != "/gone" }
	p.pass()
	fleet := []swSession{{Name: "live"}, {Name: "napping", Sleeping: true}, {Name: "dozing", Sleeping: true},
		{Name: "lost", Sleeping: true}, {Name: "moved", Sleeping: true}}
	if got := names(p.visible(fleet)); got != "live,dozing" {
		t.Errorf("visible = %q, want live,dozing (the private sleeper, and the ones with no directory or a gone one, hidden)", got)
	}
	select {
	case <-p.kick:
		t.Error("a fleet of resolved sessions poked the resolver")
	default:
	}
}

// A live session wins over a sleep record of the same name.
func TestWebPrivacyLiveSessionWinsOverASleepRecord(t *testing.T) {
	p, _ := fakePrivacy([]string{"acme"},
		map[string]string{"x": "/o"},
		map[string]string{"/o": "git@github.com:acme/open.git", "/s": "git@github.com:acme/secret.git"},
		map[string]bool{"acme/secret": true}, nil)
	p.listSleepers = func() map[string]string { return map[string]string{"x": "/s"} }
	p.pass()
	if got := names(p.visible([]swSession{{Name: "x"}})); got != "x" {
		t.Errorf("visible = %q, want x", got)
	}
}

// Pokes from publishes are collapsed: one pass per webVisKickGap at most.
func TestWebPrivacyPokesAreRateLimited(t *testing.T) {
	var passes atomic.Int32
	p, _ := fakePrivacy([]string{"acme"}, map[string]string{}, nil, nil, nil)
	p.listSessions = func(context.Context) (map[string]string, error) {
		passes.Add(1)
		return map[string]string{}, nil
	}
	p.kickGap = time.Hour
	p.start()
	defer p.stop()
	deadline := time.Now().Add(2 * time.Second)
	for passes.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		p.visible([]swSession{{Name: "unknown"}})
		time.Sleep(5 * time.Millisecond)
	}
	if n := passes.Load(); n != 1 {
		t.Errorf("%d passes, want 1: pokes inside the gap must wait", n)
	}
}
