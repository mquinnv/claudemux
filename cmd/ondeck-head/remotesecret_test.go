package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// scriptedRead is a token read whose answer the test changes, counting calls.
type scriptedRead struct {
	mu    sync.Mutex
	tok   string
	how   envLookup
	calls int
}

func (s *scriptedRead) set(tok string, how envLookup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tok, s.how = tok, how
}

func (s *scriptedRead) read() (string, envLookup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.tok, s.how
}

func (s *scriptedRead) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// waitForSecret polls cond for up to two seconds.
func waitForSecret(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// The lobby started while 1Password was locked: the first read times out,
// the status says so rather than "not set", and the token is picked up by
// the background re-read once 1Password answers, with no restart.
func TestRemoteSecretRecoversFromLockedEnvFile(t *testing.T) {
	r := &scriptedRead{how: envUnreadable}
	s := startRemoteSecret(r.read, "/x/env", []time.Duration{time.Millisecond})
	defer s.stop()

	p := s.problem()
	if p == nil || s.token() != "" {
		t.Fatalf("locked start: token=%q problem=%v", s.token(), p)
	}
	if !strings.Contains(p.Brief(), "1Password locked") || strings.Contains(p.Brief(), "not set") {
		t.Errorf("locked start brief = %q, want the locked wording, not \"not set\"", p.Brief())
	}
	if strings.Contains(p.Public(), "/x/env") {
		t.Errorf("public reason leaks the path: %q", p.Public())
	}

	r.set(remoteTestToken, envFound)
	waitForSecret(t, "the token to arrive", func() bool { return s.token() == remoteTestToken })
	if s.problem() != nil {
		t.Errorf("problem after recovery = %v", s.problem())
	}
	// Once found it stops re-reading.
	n := r.count()
	time.Sleep(20 * time.Millisecond)
	if r.count() != n {
		t.Errorf("kept reading after the token arrived: %d -> %d calls", n, r.count())
	}
}

// A token that is really absent still says "not set", and keeps being
// looked for (the user may add it) until stop.
func TestRemoteSecretAbsentKeepsLookingUntilStopped(t *testing.T) {
	r := &scriptedRead{how: envAbsent}
	s := startRemoteSecret(r.read, "", []time.Duration{time.Millisecond})
	if got := s.problem().Brief(); got != remoteTokenKey+" is not set" {
		t.Errorf("brief = %q", got)
	}
	waitForSecret(t, "a re-read", func() bool { return r.count() >= 3 })
	s.stop()
	n := r.count()
	time.Sleep(20 * time.Millisecond)
	if r.count() != n {
		t.Errorf("read after stop: %d -> %d", n, r.count())
	}
	s.stop() // idempotent
}

// A token read at start costs no goroutine and needs no stop, but stop is
// still safe.
func TestRemoteSecretFoundAtStart(t *testing.T) {
	r := &scriptedRead{tok: remoteTestToken, how: envFound}
	s := startRemoteSecret(r.read, "", []time.Duration{time.Millisecond})
	if s.token() != remoteTestToken || s.problem() != nil {
		t.Fatalf("token=%q problem=%v", s.token(), s.problem())
	}
	s.stop()
	if r.count() != 1 {
		t.Errorf("reads = %d, want 1", r.count())
	}
	var nilSecret *remoteSecret
	nilSecret.stop()
	if nilSecret.token() != "" || nilSecret.problem() != nil {
		t.Error("nil secret is not empty")
	}
}

// envFileLookup tells a writerless FIFO (a locked 1Password) from a file
// that was read and lacks the key.
func TestEnvFileLookupUnreadableVsAbsent(t *testing.T) {
	defer envFileTimeoutForTest(50 * time.Millisecond)()

	fifo := filepath.Join(t.TempDir(), "env-fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONDECK_ENV", fifo)
	if v, how := envFileLookup("", remoteTokenKey); v != "" || how != envUnreadable {
		t.Errorf("writerless FIFO: %q %v, want unreadable", v, how)
	}

	t.Setenv("ONDECK_ENV", writeEnvFile(t, "OTHER=1\n"))
	if v, how := envFileLookup("", remoteTokenKey); v != "" || how != envAbsent {
		t.Errorf("file without key: %q %v, want absent", v, how)
	}

	t.Setenv("ONDECK_ENV", writeEnvFile(t, legacyRemoteTokenKey+"=legacy-value\n"))
	if v, how := envFileLookup("", remoteTokenKey, legacyRemoteTokenKey); v != "legacy-value" || how != envFound {
		t.Errorf("legacy key: %q %v", v, how)
	}

	t.Setenv("ONDECK_ENV", filepath.Join(t.TempDir(), "missing"))
	if _, how := envFileLookup("", remoteTokenKey); how != envAbsent {
		t.Errorf("no file: %v, want absent", how)
	}
}

// The glasses' routes come up by themselves when a slow token arrives.
func TestRemoteHubServesOnceSecretArrives(t *testing.T) {
	r := &scriptedRead{how: envUnreadable}
	s := startRemoteSecret(r.read, "", []time.Duration{time.Millisecond})
	defer s.stop()
	hub := newRemoteHubWith(testFleet(idleSession()), RemoteConfig{Enabled: true}, s, nil)
	h := remoteHandler(hub)
	get := func(auth string) int {
		req := httptest.NewRequest("GET", "/remote/next", nil)
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := get(remoteTestToken); code != http.StatusNotFound {
		t.Errorf("before the token: %d, want 404", code)
	}
	r.set(remoteTestToken, envFound)
	waitForSecret(t, "the token", func() bool { return s.token() != "" })
	if code := get(""); code != http.StatusUnauthorized {
		t.Errorf("no auth: %d, want 401", code)
	}
	if code := get("wrong-token-0123456789"); code != http.StatusUnauthorized {
		t.Errorf("wrong auth: %d, want 401", code)
	}
	if code := get(remoteTestToken); code != http.StatusOK {
		t.Errorf("right auth: %d, want 200", code)
	}
}

// The phone remote answers the setup 503 with the live reason, then works
// once the token arrives, without a restart.
func TestWebRemoteSetupClearsOnceSecretArrives(t *testing.T) {
	r := &scriptedRead{how: envUnreadable}
	s := startRemoteSecret(r.read, "", []time.Duration{time.Millisecond})
	defer s.stop()
	wr, _, h := newTestRemoteWith(t, testFleet(idleSession()), nil, "", nil)
	wr.secret = s

	rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "1Password locked") {
		t.Errorf("before the token: %d %s", rec.Code, rec.Body.String())
	}
	r.set(testRemoteToken, envFound)
	waitForSecret(t, "the token", func() bool { return s.token() != "" })
	if rec := remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil); rec.Code != http.StatusOK {
		t.Errorf("after the token: %d %s", rec.Code, rec.Body.String())
	}
}
