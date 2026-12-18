package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The switchboard's HTTP surface: one embedded page and one JSON route,
// both GET-only and read-only, served from a webFleet (webfleet.go). The
// lobby is a TUI, so nothing here may write to stdout or stderr — the
// server's own logger is discarded and diagnostics go to teardownLogf.

//go:embed webpage.html
var webPageRawHTML []byte

// webPageHTML is the served page: the embedded HTML with webtheme.js
// spliced into its <head> (webtheme.go).
var webPageHTML = spliceWebTheme(webPageRawHTML)

const (
	webReadHeaderTimeout = 5 * time.Second
	webWriteTimeout      = 10 * time.Second
	// webReadTimeout bounds reading a whole request, body included (bodies
	// are small, webRemoteBodyMax). Nothing streams: the handlers that
	// outlast the timeouts (wake, New) extend only their write deadline,
	// and net/http lifts the read deadline once a body has been read, so
	// it never cancels a held request's context.
	webReadTimeout = 10 * time.Second
	// webIdleTimeout closes a keep-alive connection nobody is using.
	webIdleTimeout    = 60 * time.Second
	webShutdownBudget = time.Second

	// webContentSecurityPolicy locks the pages (status and remote) and the
	// remote's API responses to their own origin: no
	// external scripts, styles or images (data: URIs excepted for the
	// gauges), matching the spec's "no external requests" rule.
	// frame-ancestors 'none' (with webFrameOptions for older browsers) keeps
	// other sites from framing the pages: a framed /remote would already hold
	// its token (localStorage) and could be clickjacked into typing.
	webContentSecurityPolicy = "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'"
	webFrameOptions          = "DENY"
)

// webHandler is webHandlerWith with no extra routes.
func webHandler(f *webFleet, allow webAllow, remote *remoteHub) http.Handler {
	return webHandlerWith(f, allow, remote, nil)
}

// webHandlerWith routes the page and /api/fleet, the glasses' /remote/
// routes, and any extra routes (the phone remote, webremote.go), all on one
// mux behind the same guard. Method patterns make the mux answer 405 for a
// POST to a known path and 404 for everything else; "/{$}" matches the root
// only, so "/index.html" is not quietly the page. allow is the tailnet's
// MagicDNS suffix and this node's own short name (weblisten.go); see
// webGuard. remote is the glasses' hub (remoteroutes.go); nil leaves /remote/
// unrouted, so every path under it is a plain 404. The phone's exact
// "GET /remote" is a different pattern from the glasses' "/remote/" subtree,
// so the two never shadow each other.
func webHandlerWith(f *webFleet, allow webAllow, remote *remoteHub, extra func(*http.ServeMux)) http.Handler {
	page := renderWebPage(f.title)
	mux := http.NewServeMux()
	if extra != nil {
		extra(mux)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		f.noteViewed(time.Now())
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", webContentSecurityPolicy)
		w.Header().Set("X-Frame-Options", webFrameOptions)
		_, _ = w.Write(page)
	})
	mux.HandleFunc("GET /api/fleet", func(w http.ResponseWriter, r *http.Request) {
		f.noteViewed(time.Now())
		// Headers go on before the marshal so an error response still
		// carries Cache-Control: no-store; http.Error overwrites
		// Content-Type itself, which is fine.
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		body, err := json.Marshal(f.view())
		if err != nil {
			teardownLogf("web: encoding fleet: %v", err)
			http.Error(w, "encoding fleet failed", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
	})
	if remote != nil {
		mux.Handle("/remote/", remoteHandler(remote))
	}
	return webRecover(webGuard(mux, allow))
}

// renderWebPage puts the configured title into the embedded page's <title>
// and heading, escaped, once at startup — so the page never flashes the
// default before a poll lands.
func renderWebPage(title string) []byte {
	if title == "" || title == defaultWebTitle {
		return webPageHTML
	}
	esc := html.EscapeString(title)
	s := strings.Replace(string(webPageHTML), "<title>"+defaultWebTitle+"</title>", "<title>"+esc+"</title>", 1)
	s = strings.Replace(s, "<h1>"+defaultWebTitle+"</h1>", "<h1>"+esc+"</h1>", 1)
	return []byte(s)
}

// webTailscaleCGNAT and webTailscaleULA are the two address ranges Tailscale
// (and this tailnet's Headscale control server) assigns node addresses
// from. A RemoteAddr outside both, and outside loopback, is refused before
// it ever reaches the mux.
var (
	webTailscaleCGNAT = mustParseCIDR("100.64.0.0/10")
	webTailscaleULA   = mustParseCIDR("fd7a:115c:a1e0::/48")
)

func mustParseCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// webFunnelHeader is set by tailscaled on requests its HTTP proxy received
// through Funnel (tailscale serve strips any copy a client sends). Funnel is
// open to the internet, yet its requests pass the other two checks: they come
// from loopback, under this node's own MagicDNS name. A raw TCP funnel
// (tailscale funnel --tcp) carries no marker and cannot be recognised here.
const webFunnelHeader = "Tailscale-Funnel-Request"

// webLocalRefusal and webHostRefusal are the guard's answers to a
// connection that came in on the wrong interface and to a Host it does not
// know; each says what to use instead.
const (
	webLocalRefusal = "forbidden: this page answers on loopback and the tailnet only; open it by this machine's tailnet name or address, or set web.listen to tailscale:PORT or 127.0.0.1:PORT"
	webHostRefusal  = "forbidden: unrecognised host; open the page as localhost, by this machine's tailnet name, or by its tailnet address"
)

// webGuard is the tailnet-only gate the design promises ("reachable on the
// tailnet only"): it is the only thing standing between a hostile page's
// DNS-rebinding request (or a stray port-forward) and /api/fleet, which
// carries raw prompts. It runs whatever address the server is bound to —
// LAN exposure is a spec non-goal, not something the guard assumes away.
// The checks run in order: source address, local address, Funnel,
// Cloudflare, Host. The local address matters on a wildcard bind, where a
// LAN interface accepts connections too: a LAN peer whose address happens to
// fall in the Tailscale range would pass the source check alone. A
// request that came through Cloudflare needs a valid Access token and then
// skips the Host check, since its Host is the tunnel's. Any other request
// needs a recognised Host. Only the Cloudflare path sets an identity: the
// verified token's email, in the request context.
func webGuard(next http.Handler, allow webAllow) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !webAllowedRemote(r.RemoteAddr) {
			teardownLogf("web: refused %s %s: remote %q is not on the tailnet", r.Method, r.URL.Path, r.RemoteAddr)
			http.Error(w, "forbidden: not on the tailnet", http.StatusForbidden)
			return
		}
		local := webLocalIP(r)
		if local != nil && !webAllowedLocal(local, allow) {
			teardownLogf("web: refused %s %s: it came in on %s, which is neither loopback nor this machine's tailnet address", r.Method, r.URL.Path, local)
			http.Error(w, webLocalRefusal, http.StatusForbidden)
			return
		}
		if len(r.Header.Values(webFunnelHeader)) > 0 {
			teardownLogf("web: refused %s %s: it came through Tailscale Funnel, which is public", r.Method, r.URL.Path)
			http.Error(w, "forbidden: Tailscale Funnel is public; use tailscale serve", http.StatusForbidden)
			return
		}
		if cameThroughCloudflare(r, allow.Access) {
			email, err := allow.Access.verify(r.Context(), r.Header.Get(accessJWTHeader))
			if err != nil {
				teardownLogf("web: refused %s %s: it came through Cloudflare without a valid Access token: %v", r.Method, r.URL.Path, err)
				http.Error(w, "forbidden: sign in through Cloudflare Access (web.cloudflare_access in config.yml)", http.StatusForbidden)
				return
			}
			// The only place a request gets an identity (webcontrol.go).
			next.ServeHTTP(w, withAccessIdentity(r, email))
			return
		}
		if !webAllowedHost(r.Host, allow, local) {
			teardownLogf("web: refused %s %s: host %q not recognised", r.Method, r.URL.Path, r.Host)
			http.Error(w, webHostRefusal, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// webAllowedRemote parses the connection's source IP out of RemoteAddr
// ("ip:port", possibly "[v6]:port") and allows loopback and the two
// Tailscale ranges only. A RemoteAddr that fails to parse (should not
// happen — net/http always sets it from the accepted connection) is
// refused, not let through.
func webAllowedRemote(remoteAddr string) bool {
	ip := webAddrIP(remoteAddr)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || webTailscaleCGNAT.Contains(ip) || webTailscaleULA.Contains(ip)
}

// webLocalIP is the address of this machine the request's connection came
// in on, from the context net/http fills for every connection; nil when
// there is none (a handler test's httptest request).
func webLocalIP(r *http.Request) net.IP {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || a == nil {
		return nil
	}
	if t, ok := a.(*net.TCPAddr); ok {
		return t.IP
	}
	return webAddrIP(a.String())
}

// webAllowedLocal says whether a connection that came in on local may go on:
// loopback, or one of this node's tailnet addresses. When the tailnet lookup
// failed (no TailnetIPs) any address in the Tailscale ranges stands in for
// them, so a node without the CLI keeps working.
func webAllowedLocal(local net.IP, allow webAllow) bool {
	if local.IsLoopback() {
		return true
	}
	if len(allow.TailnetIPs) == 0 {
		return webTailscaleCGNAT.Contains(local) || webTailscaleULA.Contains(local)
	}
	return webIPIn(local, allow.TailnetIPs)
}

func webIPIn(ip net.IP, set []net.IP) bool {
	for _, s := range set {
		if s.Equal(ip) {
			return true
		}
	}
	return false
}

// webAllowedIPHost says whether an IP-literal Host names this machine:
// loopback, one of its tailnet addresses, the bound address, or the address
// the connection came in on (local, already vetted by webAllowedLocal; nil
// when unknown). Any other address, a LAN or public one or another tailnet
// node's, is refused.
func webAllowedIPHost(ip net.IP, allow webAllow, local net.IP) bool {
	if ip.IsUnspecified() {
		return false
	}
	if ip.IsLoopback() || webIPIn(ip, allow.TailnetIPs) {
		return true
	}
	if allow.Bound != nil && allow.Bound.Equal(ip) {
		return true
	}
	return local != nil && local.Equal(ip)
}

// webAllowedHost checks the request's Host header: "localhost" always
// passes, an IP literal passes when webAllowedIPHost says it names this
// machine; a name passes when it equals, or ends with,
// "." + allow.Suffix (case-insensitive, a trailing dot on the request host
// tolerated); and a single-label host (no dots) passes when it equals
// allow.ShortName — the bare node name a teammate types because the
// tailnet's MagicDNS suffix is a DNS search domain. No other single-label
// name passes. An empty allow.Suffix or allow.ShortName (no tailscale, or
// a plain 127.0.0.1 bind) means that form of match never succeeds — the
// design's explicitly acceptable fallback.
func webAllowedHost(host string, allow webAllow, local net.IP) bool {
	h := webNormalHost(host)
	if h == "" {
		return false
	}
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return webAllowedIPHost(ip, allow, local)
	}
	if !strings.Contains(h, ".") && allow.ShortName != "" && h == allow.ShortName {
		return true
	}
	suffix := strings.ToLower(strings.Trim(allow.Suffix, "."))
	if suffix == "" {
		return false
	}
	return h == suffix || strings.HasSuffix(h, "."+suffix)
}

// webNormalHost is a Host value without its port, in lower case, with a
// trailing dot dropped.
func webNormalHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(webHostWithoutPort(host), "."))
}

// webHostWithoutPort strips a ":port" from a Host or RemoteAddr value,
// including the brackets around an IPv6 literal that carries no port (Go's
// net.SplitHostPort only strips brackets when a port is present).
func webHostWithoutPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}

// webAddrIP parses the IP out of a RemoteAddr; nil when it does not parse.
func webAddrIP(remoteAddr string) net.IP {
	return net.ParseIP(webHostWithoutPort(remoteAddr))
}

// webRecover keeps a handler panic on its own connection. net/http already
// recovers per request, but it logs the trace to the server's ErrorLog,
// which is discarded here — so the recover is explicit and the log is ours.
func webRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				teardownLogf("web: panic serving %s %s: %v", r.Method, r.URL.Path, p)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type webServer struct {
	srv      *http.Server
	bound    string
	stopOnce sync.Once
}

// startWebServer binds addr and serves h in the background. The bind is
// synchronous so the caller learns about a taken port or a bad address
// right here, before the TUI starts.
func startWebServer(addr string, h http.Handler) (*webServer, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: webReadHeaderTimeout,
		ReadTimeout:       webReadTimeout,
		WriteTimeout:      webWriteTimeout,
		IdleTimeout:       webIdleTimeout,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			teardownLogf("web: Serve: %v", err)
		}
	}()
	return &webServer{srv: srv, bound: ln.Addr().String()}, nil
}

// addr is the address actually bound (a ":0" port resolved).
func (s *webServer) addr() string {
	if s == nil {
		return ""
	}
	return s.bound
}

// stop closes the listener, giving in-flight responses a short budget.
// Nil-safe and idempotent: the quit path defers it and the restart path
// calls it before exec, and both may run.
func (s *webServer) stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), webShutdownBudget)
		defer cancel()
		if err := s.srv.Shutdown(ctx); err != nil {
			_ = s.srv.Close()
		}
	})
}

// swWeb is everything the lobby owns for the page: the holder its polls
// publish to, the worker it pokes, and the server. Built once in
// runSwitchboard, stopped on every exit path.
type swWeb struct {
	fleet  *webFleet
	worker *webHeadlineWorker
	server *webServer
	// remote is the glasses' hub, nil unless remote.enabled. It serves
	// nothing until secret holds a usable token; remoteStatus says why not.
	remote *remoteHub
	// secret is the token both remotes share, nil when neither is on. It
	// may still be retrying a read that failed at start (remotesecret.go).
	secret *remoteSecret
	// phone is the phone remote, nil unless web.control; the lobby
	// installs its sleep and wake paths on it (setLobbyFns).
	phone *webRemote
}

// startSwitchboardWeb reads web.listen and stands the page up. nil, nil
// means the page is off. An error means the page could not start — the
// lobby shows it and runs on without one. statusAllow resolves the
// tailnet's MagicDNS suffix and this node's own short name for webGuard's
// host check (weblisten.go); its own failure is not fatal to the page —
// the guard just falls back to IP literals and localhost, same as a node
// with no tailscale at all. remote.enabled adds the glasses' routes, which
// answer once ONDECK_REMOTE_TOKEN is read and at least remoteTokenMinLen
// bytes; until then the page runs and remoteStatus says why the remote
// does not.
func startSwitchboardWeb(cfg Config, tailscaleIP func() (string, error), statusAllow func() (webAllow, error)) (*swWeb, error) {
	l, on, err := parseWebListen(cfg.Web.Listen)
	if err == nil && !on && cfg.Remote.Enabled {
		return nil, errors.New("remote.enabled needs web.listen")
	}
	if err != nil || !on {
		return nil, err
	}
	addr, err := resolveWebListen(l, tailscaleIP)
	if err != nil {
		return nil, err
	}
	allow := switchboardWebAllow(cfg, statusAllow)
	allow.Bound = webBoundIP(addr)
	fleet := newWebFleet()
	if t := strings.TrimSpace(cfg.Web.Title); t != "" {
		fleet.title = t
	}
	fleet.privacy = newWebPrivacy(cfg.Web.HidePrivateOrgs)
	sum := newSummarizer(cfg.Summary)
	var secret *remoteSecret
	if cfg.Remote.Enabled || cfg.Web.Control {
		// One read serves both remotes: they use the same key.
		secret = loadRemoteSecret(cfg)
	}
	var hub *remoteHub
	if cfg.Remote.Enabled {
		hub = newRemoteHubWith(fleet, cfg.Remote, secret, sum)
	}
	var extra func(*http.ServeMux)
	var phone *webRemote
	if cfg.Web.Control {
		// A nil *Summarizer must stay a nil interface, or the remote would
		// think suggestions are on and call through a nil client.
		var gen remoteSuggester
		if sum != nil {
			gen = sum
		}
		phone = newWebRemote(fleet, cfg, "", gen)
		phone.secret = secret
		extra = func(mux *http.ServeMux) { phone.register(mux, nil) }
	}
	server, err := startWebServer(addr, webHandlerWith(fleet, allow, hub, extra))
	if err != nil {
		secret.stop()
		return nil, err
	}
	fleet.privacy.start()
	worker := startHeadlineWorker(fleet, sum, cfg.Web.HeadlineInterval.Duration)
	return &swWeb{fleet: fleet, worker: worker, server: server, remote: hub, secret: secret, phone: phone}, nil
}

func (w *swWeb) addr() string {
	if w == nil {
		return ""
	}
	return w.server.addr()
}

func (w *swWeb) stop() {
	if w == nil {
		return
	}
	w.server.stop()
	w.worker.stop()
	w.fleet.privacy.stop()
	w.secret.stop()
}

// remoteStatus is the lobby status line's note on the glasses' remote: why
// it is not answering although remote.enabled asked for it, or "". The phone
// remote's problems go to the log and its own page, not here. Nil-safe.
func (w *swWeb) remoteStatus() string {
	if w == nil || w.remote == nil {
		return ""
	}
	if p := w.secret.problem(); p != nil {
		return "remote: " + p.Brief()
	}
	return ""
}
