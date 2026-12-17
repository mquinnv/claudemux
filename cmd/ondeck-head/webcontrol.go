package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Control by sign-in. The people in web.control_users may use the phone
// remote's API with no token, once they have signed in through Cloudflare
// Access. Their address comes from the verified Access token: webGuard puts
// it in the request context, and nothing else does. No handler reads an
// address from a header.
//
// A browser attaches a login to any request, even one another site starts.
// So a request let in by sign-in must also show it came from our own page:
// it carries X-Ondeck-Remote: 1, which another site cannot add without a
// CORS preflight that nothing here answers.

// remotePageHeader is the header the remote page adds to every API call.
const remotePageHeader = "X-Ondeck-Remote"

// accessIdentityKey is the context key for the signed-in address.
type accessIdentityKey struct{}

// withAccessIdentity returns r carrying email. Only webGuard calls it, after
// verifying the token, and only for a request that came through Cloudflare.
func withAccessIdentity(r *http.Request, email string) *http.Request {
	if email == "" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), accessIdentityKey{}, email))
}

// accessIdentity is the signed-in address, or "" when there is none.
func accessIdentity(r *http.Request) string {
	s, _ := r.Context().Value(accessIdentityKey{}).(string)
	return s
}

// asciiLower lowers A-Z only. Unicode case folding would match addresses
// that are not the same, such as a Kelvin sign for a k. Config entries are
// ASCII, so any address with other characters never matches.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// controlUserSet is web.control_users trimmed and lowered, for lookups.
func controlUserSet(users []string) map[string]bool {
	if len(users) == 0 {
		return nil
	}
	set := make(map[string]bool, len(users))
	for _, u := range users {
		set[asciiLower(strings.TrimSpace(u))] = true
	}
	return set
}

// validateControlUsers checks web.control_users: it needs web.control and
// web.cloudflare_access, and each entry must be one plain address.
func (w WebConfig) validateControlUsers() error {
	if len(w.ControlUsers) == 0 {
		return nil
	}
	if !w.Control {
		return errors.New("web.control_users needs web.control: true")
	}
	if w.CloudflareAccess == (CloudflareAccessConfig{}) {
		return errors.New("web.control_users needs web.cloudflare_access: people are known by their Access sign-in")
	}
	for i, u := range w.ControlUsers {
		if err := checkControlUser(strings.TrimSpace(u)); err != nil {
			return fmt.Errorf("web.control_users[%d] is %q: %v", i, u, err)
		}
	}
	return nil
}

// checkControlUser refuses anything but a plain ASCII address with a
// dotted domain: no names, no quotes, no wildcards, no bare domains.
func checkControlUser(a string) error {
	const want = "give a full email address, like you@example.com"
	if a == "" {
		return errors.New(want)
	}
	for i := 0; i < len(a); i++ {
		c := a[i]
		switch {
		case c >= 0x80:
			return errors.New("use ASCII letters only; " + want)
		case c <= ' ' || c == 0x7f:
			return errors.New("no spaces or control characters; " + want)
		case c == '*':
			return errors.New("wildcards are not allowed; " + want)
		case strings.IndexByte(`"(),:;<>[\]`, c) >= 0:
			return errors.New(want)
		}
	}
	local, domain, ok := strings.Cut(a, "@")
	if !ok || strings.Contains(domain, "@") {
		return errors.New(want)
	}
	if local == "" {
		return errors.New("a bare domain is not allowed; " + want)
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return errors.New(want)
	}
	for _, l := range labels {
		if l == "" {
			return errors.New(want)
		}
	}
	return nil
}

// admit decides one API request. It returns 0 to let it through, or the
// status, code and message to refuse it with. The message names only the
// person's own address, never the list.
func (r *webRemote) admit(req *http.Request) (int, string, string) {
	if r.authorized(req) {
		return 0, "", ""
	}
	email := accessIdentity(req)
	if len(r.controlUsers) == 0 || email == "" {
		return http.StatusUnauthorized, "token", "missing or wrong remote token"
	}
	if !r.controlUsers[asciiLower(email)] {
		if r.refusals.allow(email, "not_allowed") {
			teardownLogf("remote: refused %s %s: %q is signed in but not in web.control_users", req.Method, req.URL.Path, email)
		}
		return http.StatusForbidden, "not_allowed", "You are signed in as " + email + ", which may not control sessions here. Ask the owner to add you, or enter the remote token."
	}
	if !fromRemotePage(req, r.accessHost) {
		if r.refusals.allow(email, "origin") {
			teardownLogf("remote: refused %s %s for %q: not from the remote page (Origin %q, Sec-Fetch-Site %q)",
				req.Method, req.URL.Path, email, req.Header.Get("Origin"), req.Header.Get("Sec-Fetch-Site"))
		}
		return http.StatusForbidden, "origin", "This request did not come from the remote page."
	}
	return 0, "", ""
}

// fromRemotePage says whether req came from our own page: it carries the
// page header; its Sec-Fetch-Site, if any, is same-origin; and its Origin,
// if any, is https://<hostname>.
func fromRemotePage(req *http.Request, hostname string) bool {
	if v := req.Header.Values(remotePageHeader); len(v) != 1 || v[0] != "1" {
		return false
	}
	if v := req.Header.Values("Sec-Fetch-Site"); len(v) > 0 && (len(v) != 1 || v[0] != "same-origin") {
		return false
	}
	if v := req.Header.Values("Origin"); len(v) > 0 && (len(v) != 1 || v[0] != "https://"+asciiLower(hostname)) {
		return false
	}
	return true
}

// refusalLogMax bounds refusalLog's map.
const refusalLogMax = 256

// refusalLog lets a refusal be logged once per address and reason per
// minute, so a page that keeps polling does not fill the log. The zero
// value is ready to use.
type refusalLog struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time // time.Now; tests replace it
}

// allow says whether to log this refusal now, and records it if so.
func (l *refusalLog) allow(email, reason string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	key := asciiLower(email) + " " + reason
	if t, ok := l.last[key]; ok && now.Sub(t) < time.Minute {
		return false
	}
	if l.last == nil {
		l.last = make(map[string]time.Time)
	}
	if _, ok := l.last[key]; !ok && len(l.last) >= refusalLogMax {
		for k, t := range l.last {
			if now.Sub(t) >= time.Minute {
				delete(l.last, k)
			}
		}
		if len(l.last) >= refusalLogMax {
			return false
		}
	}
	l.last[key] = now
	return true
}
