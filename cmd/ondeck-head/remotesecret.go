package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// remoteSecret is the remote token both remotes check: the glasses' /remote/
// routes and the phone's /api/remote/*. It is read once at lobby start, as it
// always was, but a failed read is no longer final. The env file is usually a
// FIFO that 1Password serves, so a lobby that starts while 1Password is locked,
// or while a dozen restarted heads all open the FIFO at once, used to see no
// token and run without a remote until its next restart, while the status line
// claimed the token was "not set". Now a background loop re-reads until it
// gets a usable token, and the error it reports says which failure it was.
//
// A token, once read, is kept for the life of the process: rotating it still
// takes a lobby restart, as before.
type remoteSecret struct {
	mu  sync.Mutex
	tok string
	err *remoteTokenError

	stopOnce sync.Once
	stopc    chan struct{}
	done     chan struct{}
}

// remoteSecretRetryDelays are the waits between background re-reads after a
// failed one; the last repeats until a token arrives. Each read of a locked
// FIFO costs up to envFileTimeout, so these are long enough to be idle.
var remoteSecretRetryDelays = []time.Duration{
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

// fixedRemoteSecret is a secret that never re-reads: tok if it is long
// enough, else the reason it is not. Tests and the constructors that take a
// token string use it.
func fixedRemoteSecret(tok string) *remoteSecret {
	s := &remoteSecret{}
	s.set(checkRemoteToken(tok, envFound, ""))
	return s
}

// loadRemoteSecret reads the token now and, if that fails, keeps re-reading
// in the background until a read succeeds or stop is called.
func loadRemoteSecret(cfg Config) *remoteSecret {
	read := func() (string, envLookup) {
		return secretLookup(cfg.Summary.APIKeyFile, remoteTokenKey, legacyRemoteTokenKey)
	}
	return startRemoteSecret(read, cfg.Summary.APIKeyFile, remoteSecretRetryDelays)
}

// startRemoteSecret is loadRemoteSecret with the read and delays injectable.
func startRemoteSecret(read func() (string, envLookup), keyFile string, delays []time.Duration) *remoteSecret {
	s := &remoteSecret{stopc: make(chan struct{}), done: make(chan struct{})}
	tok, how := read()
	s.set(checkRemoteToken(tok, how, keyFile))
	if s.token() != "" {
		close(s.done)
		return s
	}
	teardownLogf("remote: %v; retrying in the background", s.problem())
	go func() {
		defer close(s.done)
		for i := 0; ; i++ {
			d := delays[min(i, len(delays)-1)]
			select {
			case <-s.stopc:
				return
			case <-time.After(d):
			}
			tok, how := read()
			prev := s.problem()
			s.set(checkRemoteToken(tok, how, keyFile))
			if s.token() != "" {
				teardownLogf("remote: %s read; the remote is on", remoteTokenKey)
				return
			}
			if now := s.problem(); prev == nil || now.detail != prev.detail {
				teardownLogf("remote: %v; still retrying", now)
			}
		}
	}()
	return s
}

func (s *remoteSecret) set(tok string, err *remoteTokenError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tok, s.err = tok, err
}

// token is the usable token, or "" while there is none. Nil-safe.
func (s *remoteSecret) token() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tok
}

// problem is why there is no usable token yet, or nil once there is one.
// Nil-safe: a nil secret has no problem to report because nothing asked for
// a remote.
func (s *remoteSecret) problem() *remoteTokenError {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// stop ends the background re-reads and waits for them. Nil-safe and
// idempotent.
func (s *remoteSecret) stop() {
	if s == nil || s.stopc == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stopc) })
	<-s.done
}

// checkRemoteToken turns a lookup into a usable token or the reason there is
// none. The public wording stays free of paths: it reaches unauthenticated
// callers in the phone remote's setup 503.
func checkRemoteToken(tok string, how envLookup, keyFile string) (string, *remoteTokenError) {
	tok = strings.TrimSpace(tok)
	if tok != "" {
		if err := remoteTokenTooShort(tok); err != nil {
			return "", err
		}
		return tok, nil
	}
	where := "the environment"
	if keyFile != "" {
		where = "the environment or " + keyFile
	}
	if how == envUnreadable {
		return "", &remoteTokenError{
			detail: fmt.Sprintf("could not read %s: %s did not answer within %s (is 1Password locked?)", remoteTokenKey, keyFile, envFileTimeout),
			public: "couldn't read " + remoteTokenKey + " yet (is 1Password locked?); retrying",
			brief:  "couldn't read " + remoteTokenKey + " (1Password locked?); retrying",
		}
	}
	return "", &remoteTokenError{
		detail: fmt.Sprintf("%s was not found in %s", remoteTokenKey, where),
		public: remoteTokenKey + " is not set (looked in the environment and the summary key file)",
		brief:  remoteTokenKey + " is not set",
	}
}

// secretLookup is configValue that also says why it found nothing.
func secretLookup(keyFile string, keys ...string) (string, envLookup) {
	for _, key := range keys {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v, envFound
		}
	}
	v, how := envFileLookup(keyFile, keys...)
	return strings.TrimSpace(v), how
}
