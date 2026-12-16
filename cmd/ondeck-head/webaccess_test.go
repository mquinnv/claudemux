package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// accessTestKey is an RSA key with the key id Cloudflare would publish it under.
type accessTestKey struct {
	kid string
	key *rsa.PrivateKey
}

func newAccessTestKey(t *testing.T, kid string) accessTestKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return accessTestKey{kid: kid, key: k}
}

// accessKeyServer serves a JWKS at /cdn-cgi/access/certs, like a team's
// Cloudflare Access domain. Keys can be added, and the server can be made to
// fail, while it runs.
type accessKeyServer struct {
	*httptest.Server
	mu   sync.Mutex
	keys []accessTestKey
	down atomic.Bool
}

func newAccessKeyServer(t *testing.T, keys ...accessTestKey) *accessKeyServer {
	t.Helper()
	s := &accessKeyServer{keys: keys}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cdn-cgi/access/certs" || s.down.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		var set struct {
			Keys []map[string]string `json:"keys"`
		}
		for _, k := range s.keys {
			set.Keys = append(set.Keys, map[string]string{
				"kid": k.kid, "kty": "RSA", "alg": "RS256", "use": "sig",
				"n": b64url(k.key.N.Bytes()),
				"e": b64url(big.NewInt(int64(k.key.E)).Bytes()),
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(set)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *accessKeyServer) add(k accessTestKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, k)
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// signAccessToken makes an RS256 JWT with the given claims, signed by k.
func signAccessToken(t *testing.T, k accessTestKey, claims map[string]any) string {
	t.Helper()
	head, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": k.kid})
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	input := b64url(head) + "." + b64url(body)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + b64url(sig)
}

// unsignedAccessToken is the same claims with alg none and no signature.
func unsignedAccessToken(claims map[string]any) string {
	head, _ := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	body, _ := json.Marshal(claims)
	return b64url(head) + "." + b64url(body) + "."
}

const (
	accessTestHost = "fleet.example.com"
	accessTestAud  = "aud-tag-0123456789"
)

func accessClaims(issuer string) map[string]any {
	return map[string]any{
		"iss":   issuer,
		"aud":   []string{accessTestAud},
		"sub":   "user-1",
		"email": "you@example.com",
		"iat":   time.Now().Unix(),
		"exp":   time.Now().Add(time.Hour).Unix(),
	}
}

func accessTestConfig() CloudflareAccessConfig {
	return CloudflareAccessConfig{Hostname: accessTestHost, Team: "my-team", Aud: accessTestAud}
}

func TestWebGuardCloudflareAccess(t *testing.T) {
	key := newAccessTestKey(t, "k1")
	srv := newAccessKeyServer(t, key)
	v := newAccessVerifier(accessTestConfig(), srv.URL)
	with := func(mut func(map[string]any)) string {
		c := accessClaims(srv.URL)
		mut(c)
		return signAccessToken(t, key, c)
	}
	valid := with(func(map[string]any) {})
	other := newAccessTestKey(t, "k1") // same kid, different key
	rayWith := func(tok string) map[string]string {
		return map[string]string{"Cf-Ray": "8f00-IAD", "Cf-Access-Jwt-Assertion": tok}
	}

	for _, c := range []struct {
		name   string
		noConf bool
		remote string
		host   string
		hdr    map[string]string
		want   int
	}{
		{name: "valid token", host: accessTestHost, hdr: map[string]string{"Cf-Access-Jwt-Assertion": valid}, want: 200},
		{name: "host with port, case and trailing dot", host: "Fleet.Example.COM.:443", hdr: map[string]string{"Cf-Access-Jwt-Assertion": valid}, want: 200},
		{name: "missing token", host: accessTestHost, want: 403},
		{name: "garbage token", host: accessTestHost, hdr: map[string]string{"Cf-Access-Jwt-Assertion": "not.a.jwt"}, want: 403},
		{name: "expired", host: accessTestHost, hdr: map[string]string{"Cf-Access-Jwt-Assertion": with(func(c map[string]any) {
			c["exp"] = time.Now().Add(-time.Minute).Unix()
		})}, want: 403},
		{name: "wrong aud", host: accessTestHost, hdr: map[string]string{"Cf-Access-Jwt-Assertion": with(func(c map[string]any) {
			c["aud"] = []string{"some-other-app"}
		})}, want: 403},
		{name: "wrong iss", host: accessTestHost, hdr: map[string]string{"Cf-Access-Jwt-Assertion": with(func(c map[string]any) {
			c["iss"] = "https://other-team.cloudflareaccess.com"
		})}, want: 403},
		{name: "signed by another key", host: accessTestHost, hdr: map[string]string{"Cf-Access-Jwt-Assertion": signAccessToken(t, other, accessClaims(srv.URL))}, want: 403},
		{name: "alg none", host: accessTestHost, hdr: map[string]string{"Cf-Access-Jwt-Assertion": unsignedAccessToken(accessClaims(srv.URL))}, want: 403},
		{name: "rewritten host, garbage token", host: "localhost:7474", hdr: rayWith("not.a.jwt"), want: 403},
		{name: "rewritten host, expired", host: "localhost:7474", hdr: rayWith(with(func(c map[string]any) {
			c["exp"] = time.Now().Add(-time.Minute).Unix()
		})), want: 403},
		{name: "rewritten host, wrong aud", host: "localhost:7474", hdr: rayWith(with(func(c map[string]any) {
			c["aud"] = []string{"some-other-app"}
		})), want: 403},
		{name: "rewritten host, wrong iss", host: "localhost:7474", hdr: rayWith(with(func(c map[string]any) {
			c["iss"] = "https://other-team.cloudflareaccess.com"
		})), want: 403},
		{name: "rewritten host, signed by another key", host: "localhost:7474", hdr: rayWith(signAccessToken(t, other, accessClaims(srv.URL))), want: 403},
		{name: "rewritten host, alg none", host: "localhost:7474", hdr: rayWith(unsignedAccessToken(accessClaims(srv.URL))), want: 403},
		{name: "rewritten host, Cf-Ray, no token", host: "localhost:7474", hdr: map[string]string{"Cf-Ray": "8f00-IAD"}, want: 403},
		{name: "rewritten host, Cf-Connecting-Ip, no token", host: "localhost:7474", hdr: map[string]string{"Cf-Connecting-Ip": "203.0.113.9"}, want: 403},
		{name: "rewritten host, Cf-Ray, valid token", host: "localhost:7474", hdr: map[string]string{"Cf-Ray": "8f00-IAD", "Cf-Access-Jwt-Assertion": valid}, want: 200},
		{name: "Cf-Ray with no config block", noConf: true, host: "localhost:7474", hdr: map[string]string{"Cf-Ray": "8f00-IAD"}, want: 403},
		{name: "token with no config block", noConf: true, host: "localhost:7474", hdr: map[string]string{"Cf-Access-Jwt-Assertion": valid}, want: 403},
		{name: "LAN source with a valid token", remote: "192.168.1.20:5555", host: accessTestHost, hdr: map[string]string{"Cf-Access-Jwt-Assertion": valid}, want: 403},
		{name: "Funnel marker with a valid token", host: accessTestHost, hdr: map[string]string{"Cf-Access-Jwt-Assertion": valid, "Tailscale-Funnel-Request": "?1"}, want: 403},
		{name: "plain loopback is unchanged", host: "localhost:7474", want: 200},
		{name: "tailnet name is unchanged", remote: "100.100.1.2:5555", host: "my-mac.example.ts.net", want: 200},
		{name: "unknown host is still refused", host: "evil.example.net", want: 403},
	} {
		t.Run(c.name, func(t *testing.T) {
			allow := webAllow{Suffix: "example.ts.net", ShortName: "my-mac", Access: v}
			if c.noConf {
				allow.Access = nil
			}
			f := newWebFleet()
			f.publish(webTestSnapshot(), RateLimits{}, false, nil, time.Now())
			req := httptest.NewRequest("GET", "/api/fleet", nil)
			req.RemoteAddr = "127.0.0.1:5555"
			if c.remote != "" {
				req.RemoteAddr = c.remote
			}
			req.Host = c.host
			for k, val := range c.hdr {
				req.Header.Set(k, val)
			}
			rec := httptest.NewRecorder()
			webHandler(f, allow, nil).ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, c.want, rec.Body)
			}
			if c.want == 403 && !strings.HasPrefix(rec.Body.String(), "forbidden:") {
				t.Errorf("a refusal must be the guard's, got body %q", rec.Body)
			}
		})
	}
}

// A Cloudflare refusal names the setting, so someone who had a Host rewrite
// knows what to add.
func TestWebGuardCloudflareAccessBody(t *testing.T) {
	want := "forbidden: sign in through Cloudflare Access (web.cloudflare_access in config.yml)"
	for _, c := range []struct {
		name, host, ray string
		allow           webAllow
	}{
		{"hostname, no token", accessTestHost, "", webAllow{Access: newAccessVerifier(accessTestConfig(), "")}},
		{"Cf-Ray, no config block", "localhost", "8f00-IAD", webAllow{}},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "127.0.0.1:5555"
		req.Host = c.host
		if c.ray != "" {
			req.Header.Set("Cf-Ray", c.ray)
		}
		rec := httptest.NewRecorder()
		webHandler(newWebFleet(), c.allow, nil).ServeHTTP(rec, req)
		if rec.Code != 403 || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: got %d %q, want 403 %q", c.name, rec.Code, rec.Body, want)
		}
	}
}

func TestAccessVerifierKeys(t *testing.T) {
	t.Run("key server down, then up", func(t *testing.T) {
		k1 := newAccessTestKey(t, "k1")
		srv := newAccessKeyServer(t, k1)
		v := newAccessVerifier(accessTestConfig(), srv.URL)
		tok := signAccessToken(t, k1, accessClaims(srv.URL))
		srv.down.Store(true)
		start := time.Now()
		if _, err := v.verify(context.Background(), tok); err == nil {
			t.Fatal("verify succeeded with the key server down")
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("verify took %s with the key server down, want under 5s", d)
		}
		srv.down.Store(false)
		if _, err := v.verify(context.Background(), tok); err != nil {
			t.Fatalf("verify once the key server is up: %v", err)
		}
	})

	t.Run("key added after the first verification", func(t *testing.T) {
		k1 := newAccessTestKey(t, "k1")
		srv := newAccessKeyServer(t, k1)
		v := newAccessVerifier(accessTestConfig(), srv.URL)
		if _, err := v.verify(context.Background(), signAccessToken(t, k1, accessClaims(srv.URL))); err != nil {
			t.Fatalf("first verify: %v", err)
		}
		k2 := newAccessTestKey(t, "k2")
		srv.add(k2)
		if _, err := v.verify(context.Background(), signAccessToken(t, k2, accessClaims(srv.URL))); err != nil {
			t.Fatalf("verify with the rotated key: %v", err)
		}
	})

	// A key server that accepts the connection and never answers must
	// still give a refusal within the deadline.
	t.Run("key server hangs", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(srv.Close)
		t.Cleanup(func() { close(release) }) // runs before srv.Close
		v := newAccessVerifier(accessTestConfig(), srv.URL)
		if v.timeout != accessVerifyTimeout || v.timeout >= 5*time.Second {
			t.Fatalf("default timeout = %s, want accessVerifyTimeout, under 5s", v.timeout)
		}
		v.timeout = 200 * time.Millisecond
		k := newAccessTestKey(t, "k1")
		start := time.Now()
		if _, err := v.verify(context.Background(), signAccessToken(t, k, accessClaims(srv.URL))); err == nil {
			t.Fatal("verify succeeded with a hanging key server")
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("verify took %s with a hanging key server, want about the 200ms deadline", d)
		}
	})
}

func TestNewAccessVerifier(t *testing.T) {
	if v := newAccessVerifier(CloudflareAccessConfig{}, ""); v != nil {
		t.Error("an empty block must give a nil verifier")
	}
	v := newAccessVerifier(accessTestConfig(), "")
	if v == nil {
		t.Fatal("a full block must give a verifier")
	}
	if v.issuer != "https://my-team.cloudflareaccess.com" {
		t.Errorf("issuer = %q, want the team's Access domain", v.issuer)
	}
}

// startSwitchboardWeb replaces webAllow with the Tailscale lookup's result,
// or an empty one when it fails; the access check must survive both.
func TestSwitchboardWebAllowKeepsAccess(t *testing.T) {
	cfg := defaultConfig()
	cfg.Web.CloudflareAccess = accessTestConfig()
	ok := func() (webAllow, error) { return webAllow{Suffix: "example.ts.net"}, nil }
	fail := func() (webAllow, error) { return webAllow{}, errors.New("tailscale is down") }
	for name, status := range map[string]func() (webAllow, error){"lookup ok": ok, "lookup fails": fail} {
		if a := switchboardWebAllow(cfg, status); a.Access == nil {
			t.Errorf("%s: Access is nil, want the configured verifier", name)
		}
	}
	if a := switchboardWebAllow(cfg, ok); a.Suffix != "example.ts.net" {
		t.Errorf("Suffix = %q, want the lookup's", a.Suffix)
	}
}

func TestCameThroughCloudflare(t *testing.T) {
	v := newAccessVerifier(accessTestConfig(), "")
	for _, c := range []struct {
		name, host, hdr string
		v               *accessVerifier
		want            bool
	}{
		{"hostname", "fleet.example.com", "", v, true},
		{"hostname, other case and port", "FLEET.example.com:8443", "", v, true},
		{"other host", "localhost:7474", "", v, false},
		{"Cf-Ray", "localhost", "Cf-Ray", v, true},
		{"Cf-Connecting-Ip", "localhost", "Cf-Connecting-Ip", v, true},
		{"Cf-Access-Jwt-Assertion", "localhost", "Cf-Access-Jwt-Assertion", v, true},
		{"nil verifier, header", "localhost", "Cf-Ray", nil, true},
		{"nil verifier, no header", "fleet.example.com", "", nil, false},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Host = c.host
		if c.hdr != "" {
			req.Header.Set(c.hdr, "x")
		}
		if got := cameThroughCloudflare(req, c.v); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
