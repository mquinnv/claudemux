package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Control by sign-in: web.control_users, the identity webGuard takes from a
// verified Access token, and the remote API's allow rule.

func TestLoadConfigControlUsers(t *testing.T) {
	access := "  cloudflare_access:\n    hostname: fleet.example.com\n    team: my-team\n    aud: abc123\n"
	writeConfig(t, "web:\n  control: true\n  control_users: [\" You@Example.com \", other@example.com]\n"+access)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("a good list: %v", err)
	}
	if len(cfg.Web.ControlUsers) != 2 {
		t.Fatalf("ControlUsers = %q", cfg.Web.ControlUsers)
	}

	// Each needs the other two settings, and the error names the missing one.
	writeConfig(t, "web:\n  control_users: [you@example.com]\n"+access)
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "web.control") || !strings.Contains(err.Error(), "web.control_users") {
		t.Errorf("without web.control: err = %v, want one naming web.control", err)
	}
	writeConfig(t, "web:\n  control: true\n  control_users: [you@example.com]\n")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "web.cloudflare_access") {
		t.Errorf("without cloudflare_access: err = %v, want one naming web.cloudflare_access", err)
	}

	for _, bad := range []string{
		"example.com",           // bare domain
		"@example.com",          // bare domain
		"*@example.com",         // wildcard
		"you@*.example.com",     // wildcard
		"you@example",           // no dot in the domain
		"you@@example.com",      // two @
		"a@b@example.com",       // two @
		"you @example.com",      // inner space
		"You <you@example.com>", // a name, not a plain address
		"yöu@example.com",       // not ASCII
		"\u212Aate@example.com", // Kelvin sign, which Unicode folds to k
		"you@example.com.",      // trailing dot
		"you@.example.com",      // empty label
		"",                      // empty
		"   ",                   // blank
		"you@example..com",      // empty label
		"\"you\"@example.com",   // quoted local part
		"you@exa\tmple.com",     // control character
	} {
		cfg := defaultConfig()
		cfg.Web.Control = true
		cfg.Web.CloudflareAccess = accessTestConfig()
		cfg.Web.ControlUsers = []string{bad}
		err := cfg.validate()
		if err == nil || !strings.Contains(err.Error(), "web.control_users") {
			t.Errorf("entry %q: err = %v, want one naming web.control_users", bad, err)
		}
	}
}

// identityProbe records what the guard put in the request's context.
func identityProbe(got *string, reached *bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*reached = true
		*got = accessIdentity(r)
	})
}

func TestWebGuardSetsIdentity(t *testing.T) {
	key := newAccessTestKey(t, "k1")
	srv := newAccessKeyServer(t, key)
	allow := webAllow{Access: newAccessVerifier(accessTestConfig(), srv.URL)}
	tok := func(email string) string {
		c := accessClaims(srv.URL)
		if email == "" {
			delete(c, "email")
		} else {
			c["email"] = email
		}
		return signAccessToken(t, key, c)
	}
	for _, c := range []struct {
		name, host string
		hdr        map[string]string
		reach      bool
		want       string
	}{
		{"signed in", accessTestHost, map[string]string{accessJWTHeader: tok("you@example.com")}, true, "you@example.com"},
		{"service token has no email", accessTestHost, map[string]string{accessJWTHeader: tok("")}, true, ""},
		{"forged email header on the tailnet", "localhost:7474", map[string]string{"Cf-Access-Authenticated-User-Email": "you@example.com"}, true, ""},
		{"forged email header beside a real token", accessTestHost, map[string]string{accessJWTHeader: tok("other@example.com"), "Cf-Access-Authenticated-User-Email": "you@example.com"}, true, "other@example.com"},
		{"bad token never reaches a handler", accessTestHost, map[string]string{accessJWTHeader: unsignedAccessToken(accessClaims(srv.URL))}, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got string
			var reached bool
			req := httptest.NewRequest("GET", "/x", nil)
			req.RemoteAddr = "127.0.0.1:5555"
			req.Host = c.host
			for k, v := range c.hdr {
				req.Header.Set(k, v)
			}
			webGuard(identityProbe(&got, &reached), allow).ServeHTTP(httptest.NewRecorder(), req)
			if reached != c.reach || got != c.want {
				t.Fatalf("reached %v identity %q, want %v %q", reached, got, c.reach, c.want)
			}
		})
	}
	// Nothing but the guard sets it: a bare request has none.
	if got := accessIdentity(httptest.NewRequest("GET", "/", nil)); got != "" {
		t.Errorf("identity without the guard = %q", got)
	}
}

// controlTest is a lobby with the phone remote on, behind Access, with
// control_users set to users.
type controlTest struct {
	t      *testing.T
	h      http.Handler
	ft     *fakeRemoteTmux
	sign   func(email string) string
	srvURL string
}

func newControlTest(t *testing.T, users []string, token string, tokenErr error) *controlTest {
	t.Helper()
	key := newAccessTestKey(t, "k1")
	srv := newAccessKeyServer(t, key)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	s := idleSession()
	fleet := testFleet(s)
	cfg := defaultConfig()
	cfg.Web.Control = true
	cfg.Web.CloudflareAccess = accessTestConfig()
	cfg.Web.ControlUsers = users
	r := newWebRemote(fleet, cfg, token, nil)
	ft := &fakeRemoteTmux{screens: map[string]string{"%1": idleScreen("")}}
	r.tmux = ft
	r.vimMode, r.vimAssumed = false, false
	r.vimFresh = func() bool { return true }
	r.sleep = ft.sleep
	r.transcript = nil
	allow := webAllow{Suffix: "example.ts.net", Access: newAccessVerifier(cfg.Web.CloudflareAccess, srv.URL)}
	h := webHandlerWith(fleet, allow, nil, func(mux *http.ServeMux) { r.register(mux, tokenErr) })
	return &controlTest{t: t, h: h, ft: ft, srvURL: srv.URL, sign: func(email string) string {
		c := accessClaims(srv.URL)
		if email == "" {
			delete(c, "email")
		} else {
			c["email"] = email
		}
		return signAccessToken(t, key, c)
	}}
}

// ctReq describes one request. email "" means no Access token; tailnet
// sends it straight to the lobby, not through Cloudflare.
type ctReq struct {
	method, path string
	email        string
	noEmail      bool // a signed token with no email claim
	tailnet      bool
	page         string // X-Ondeck-Remote; "-" for none
	site, origin string
	bearer       string
	hdr          map[string]string
}

func (ct *controlTest) do(q ctReq) *httptest.ResponseRecorder {
	ct.t.Helper()
	if q.method == "" {
		q.method = "GET"
	}
	if q.path == "" {
		q.path = "/api/remote/queue"
	}
	body := ""
	if q.method == "POST" {
		b, _ := json.Marshal(remoteDeferReq{Name: "a", On: true, Reason: "x"})
		body = string(b)
	}
	req := httptest.NewRequest(q.method, q.path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = accessTestHost
	if q.tailnet {
		req.RemoteAddr = "100.100.1.2:5555"
		req.Host = "my-mac.example.ts.net"
	} else if q.noEmail {
		req.Header.Set(accessJWTHeader, ct.sign(""))
	} else if q.email != "" {
		req.Header.Set(accessJWTHeader, ct.sign(q.email))
	}
	switch q.page {
	case "":
		req.Header.Set("X-Ondeck-Remote", "1")
	case "-":
	default:
		req.Header.Set("X-Ondeck-Remote", q.page)
	}
	if q.site != "" {
		req.Header.Set("Sec-Fetch-Site", q.site)
	}
	if q.origin != "" {
		req.Header.Set("Origin", q.origin)
	}
	if q.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+q.bearer)
	}
	if q.method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range q.hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	ct.h.ServeHTTP(rec, req)
	return rec
}

func noCORS(t *testing.T, name string, rec *httptest.ResponseRecorder) {
	t.Helper()
	for k := range rec.Header() {
		if strings.HasPrefix(strings.ToLower(k), "access-control-") {
			t.Errorf("%s: answer carries %s", name, k)
		}
	}
}

func TestRemoteControlBySignIn(t *testing.T) {
	ct := newControlTest(t, []string{" You@Example.com ", "kate@example.com"}, testRemoteToken, nil)
	const wrong = "wrong-token-wrong-token"
	for _, c := range []struct {
		name string
		q    ctReq
		want int
		code string
	}{
		{"listed", ctReq{email: "you@example.com"}, 200, ""},
		{"listed, write", ctReq{method: "POST", path: "/api/remote/defer", email: "you@example.com"}, 200, ""},
		{"case difference", ctReq{email: "YOU@example.COM"}, 200, ""},
		{"Kelvin sign does not fold to k", ctReq{email: "\u212Aate@example.com"}, 403, "not_allowed"},
		{"kate", ctReq{email: "kate@example.com"}, 200, ""},
		{"unlisted", ctReq{email: "other@example.com"}, 403, "not_allowed"},
		{"unlisted, write", ctReq{method: "POST", path: "/api/remote/defer", email: "other@example.com"}, 403, "not_allowed"},
		{"no email claim", ctReq{noEmail: true}, 401, "token"},
		{"forged email header, no token", ctReq{hdr: map[string]string{"Cf-Access-Authenticated-User-Email": "you@example.com"}, tailnet: true}, 401, "token"},
		{"forged email header beside an unlisted token", ctReq{email: "other@example.com", hdr: map[string]string{"Cf-Access-Authenticated-User-Email": "you@example.com"}}, 403, "not_allowed"},
		{"identity without the page header", ctReq{email: "you@example.com", page: "-"}, 403, "origin"},
		{"identity without the page header, write", ctReq{method: "POST", path: "/api/remote/defer", email: "you@example.com", page: "-"}, 403, "origin"},
		{"page header with another value", ctReq{email: "you@example.com", page: "0"}, 403, "origin"},
		{"foreign Origin", ctReq{email: "you@example.com", origin: "https://evil.example.net"}, 403, "origin"},
		{"null Origin", ctReq{email: "you@example.com", origin: "null"}, 403, "origin"},
		{"http Origin", ctReq{email: "you@example.com", origin: "http://fleet.example.com"}, 403, "origin"},
		{"our Origin", ctReq{email: "you@example.com", origin: "https://fleet.example.com", site: "same-origin"}, 200, ""},
		{"cross-site", ctReq{email: "you@example.com", site: "cross-site"}, 403, "origin"},
		{"same-site", ctReq{email: "you@example.com", site: "same-site"}, 403, "origin"},
		{"cross-site write", ctReq{method: "POST", path: "/api/remote/defer", email: "you@example.com", site: "cross-site", origin: "https://fleet.example.com"}, 403, "origin"},
		{"direct tailnet request with no login", ctReq{tailnet: true}, 401, "token"},
		{"right token on the tailnet", ctReq{tailnet: true, bearer: testRemoteToken, page: "-"}, 200, ""},
		{"right token beside an unlisted identity", ctReq{email: "other@example.com", bearer: testRemoteToken}, 200, ""},
		{"right token beside a listed identity, no page header", ctReq{email: "you@example.com", bearer: testRemoteToken, page: "-"}, 200, ""},
		{"wrong token beside a listed identity", ctReq{email: "you@example.com", bearer: wrong}, 200, ""},
		{"wrong token beside an unlisted identity", ctReq{email: "other@example.com", bearer: wrong}, 403, "not_allowed"},
		{"wrong token with no identity", ctReq{tailnet: true, bearer: wrong}, 401, "token"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := ct.do(c.q)
			noCORS(t, c.name, rec)
			if rec.Code != c.want || remoteCode(t, rec) != c.code {
				t.Fatalf("got %d %s, want %d %q", rec.Code, rec.Body, c.want, c.code)
			}
		})
	}
}

// The refusal names the signed-in address and never the list.
func TestRemoteNotAllowedNamesOnlyYou(t *testing.T) {
	ct := newControlTest(t, []string{"you@example.com", "boss@example.com"}, testRemoteToken, nil)
	rec := ct.do(ctReq{email: "Other@Example.com"})
	var e remoteErrorBody
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if e.Code != "not_allowed" || !strings.Contains(e.Message, "Other@Example.com") {
		t.Fatalf("got %d %+v, want not_allowed naming Other@Example.com", rec.Code, e)
	}
	for _, listed := range []string{"you@example.com", "boss@example.com"} {
		if strings.Contains(rec.Body.String(), listed) {
			t.Errorf("refusal names a listed address %q: %s", listed, rec.Body)
		}
	}
	if got := ct.ft.log(); len(got) != 0 {
		t.Errorf("refused requests reached tmux: %q", got)
	}
}

// With control_users set, a missing or short token only means no bearer is
// accepted; the API stays on for the people listed.
func TestRemoteControlUsersWithoutToken(t *testing.T) {
	ct := newControlTest(t, []string{"you@example.com"}, "", errors.New("no token set"))
	for _, c := range []struct {
		name string
		q    ctReq
		want int
		code string
	}{
		{"listed", ctReq{email: "you@example.com"}, 200, ""},
		{"unlisted", ctReq{email: "other@example.com"}, 403, "not_allowed"},
		{"no identity", ctReq{tailnet: true}, 401, "token"},
		{"empty bearer", ctReq{tailnet: true, bearer: " "}, 401, "token"},
	} {
		rec := ct.do(c.q)
		if rec.Code != c.want || remoteCode(t, rec) != c.code {
			t.Errorf("%s: got %d %s, want %d %q", c.name, rec.Code, rec.Body, c.want, c.code)
		}
	}
}

// Without control_users nothing changes: a signed-in person still needs the
// token, and a missing token still turns the API off.
func TestRemoteNoControlUsersUnchanged(t *testing.T) {
	ct := newControlTest(t, nil, testRemoteToken, nil)
	if rec := ct.do(ctReq{email: "you@example.com"}); rec.Code != 401 || remoteCode(t, rec) != "token" {
		t.Errorf("signed in, no list: got %d %s, want 401 token", rec.Code, rec.Body)
	}
	if rec := ct.do(ctReq{email: "you@example.com", bearer: testRemoteToken, page: "-"}); rec.Code != 200 {
		t.Errorf("signed in, no list, right token: got %d %s", rec.Code, rec.Body)
	}
	off := newControlTest(t, nil, "", errors.New("no token set"))
	if rec := off.do(ctReq{email: "you@example.com"}); rec.Code != 503 || remoteCode(t, rec) != "setup" {
		t.Errorf("no token, no list: got %d %s, want 503 setup", rec.Code, rec.Body)
	}
}

// The status page and its New session link open /remote; a listed person
// with no token gets the page, then the API.
func TestRemotePageForListedPerson(t *testing.T) {
	ct := newControlTest(t, []string{"you@example.com"}, "", errors.New("no token set"))
	rec := ct.do(ctReq{path: "/remote", email: "you@example.com", page: "-"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ondeck remote") {
		t.Fatalf("page: got %d", rec.Code)
	}
	if rec := ct.do(ctReq{path: "/api/remote/projects", email: "you@example.com", site: "same-origin"}); rec.Code != 200 {
		t.Fatalf("projects: got %d %s", rec.Code, rec.Body)
	}
}

// A preflight is never answered with CORS headers.
func TestRemoteNoPreflight(t *testing.T) {
	ct := newControlTest(t, []string{"you@example.com"}, testRemoteToken, nil)
	rec := ct.do(ctReq{method: "OPTIONS", email: "you@example.com", origin: "https://evil.example.net",
		hdr: map[string]string{"Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "x-ondeck-remote"}})
	noCORS(t, "preflight", rec)
	if rec.Code < 400 {
		t.Errorf("preflight: got %d, want a refusal", rec.Code)
	}
}
