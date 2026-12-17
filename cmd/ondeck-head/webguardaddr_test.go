package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// webGuardAddrRequest is a guarded GET of /api/fleet that arrived from
// remote on the connection whose local end is local ("" leaves the context
// without one, as httptest does).
func webGuardAddrRequest(t *testing.T, remote, local, host string) *http.Request {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/fleet", nil)
	req.RemoteAddr = remote
	req.Host = host
	if local != "" {
		ap, err := net.ResolveTCPAddr("tcp", local)
		if err != nil {
			t.Fatal(err)
		}
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, net.Addr(ap)))
	}
	return req
}

func webGuardAddrServe(t *testing.T, allow webAllow, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	f := newWebFleet()
	f.publish(webTestSnapshot(), RateLimits{}, false, nil, time.Now())
	rec := httptest.NewRecorder()
	webHandler(f, allow, nil).ServeHTTP(rec, req)
	return rec
}

func webTestIPs(ss ...string) []net.IP {
	var out []net.IP
	for _, s := range ss {
		out = append(out, net.ParseIP(s))
	}
	return out
}

// An IP-literal Host passes only when it is loopback, one of this node's
// tailnet addresses, the bound address, or the address the connection came
// in on. Names follow the old rules. Every setup that works today is here
// next to what is now refused.
func TestWebGuardIPLiteralHost(t *testing.T) {
	node := webTestIPs("100.64.0.15", "fd7a:115c:a1e0::f")
	cases := []struct {
		name, remote, local, host string
		allow                     webAllow
		want                      int
	}{
		// Kept working.
		{"loopback by 127.0.0.1", "127.0.0.1:5555", "127.0.0.1:7474", "127.0.0.1:7474", webAllow{}, 200},
		{"loopback by [::1]", "[::1]:5555", "[::1]:7474", "[::1]:7474", webAllow{}, 200},
		{"loopback by another 127/8 address", "127.0.0.1:5555", "127.0.0.1:7474", "127.0.0.2", webAllow{}, 200},
		{"localhost", "127.0.0.1:5555", "127.0.0.1:7474", "localhost:7474", webAllow{}, 200},
		{"tailnet name", "100.64.0.20:5555", "100.64.0.15:7474", "my-mac.example.ts.net", webAllow{Suffix: "example.ts.net", TailnetIPs: node}, 200},
		{"bare short name", "100.64.0.20:5555", "100.64.0.15:7474", "my-mac:7474", webAllow{Suffix: "example.ts.net", ShortName: "my-mac", TailnetIPs: node}, 200},
		{"glasses by this node's tailnet IPv4", "100.64.0.20:5555", "100.64.0.15:7474", "100.64.0.15:7474", webAllow{TailnetIPs: node}, 200},
		{"this node's tailnet IPv6", "[fd7a:115c:a1e0::20]:5555", "[fd7a:115c:a1e0::f]:7474", "[fd7a:115c:a1e0::f]:7474", webAllow{TailnetIPs: node}, 200},
		{"tailscale:7474 bind, status lookup failed", "100.64.0.20:5555", "100.64.0.15:7474", "100.64.0.15:7474", webAllow{Bound: net.ParseIP("100.64.0.15")}, 200},
		{"wildcard bind, status lookup failed: the address it came in on", "100.64.0.20:5555", "100.64.0.15:7474", "100.64.0.15:7474", webAllow{}, 200},
		// Now refused.
		{"another tailnet node's IP", "100.64.0.20:5555", "100.64.0.15:7474", "100.64.0.99:7474", webAllow{TailnetIPs: node}, 403},
		{"a LAN IP", "127.0.0.1:5555", "127.0.0.1:7474", "192.168.1.5:7474", webAllow{TailnetIPs: node}, 403},
		{"a public IP", "127.0.0.1:5555", "127.0.0.1:7474", "203.0.113.9", webAllow{TailnetIPs: node}, 403},
		{"a LAN IP, no connection address known", "127.0.0.1:5555", "", "192.168.1.5", webAllow{}, 403},
		{"an unspecified address", "127.0.0.1:5555", "127.0.0.1:7474", "0.0.0.0:7474", webAllow{Bound: net.IPv4zero}, 403},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := webGuardAddrServe(t, c.allow, webGuardAddrRequest(t, c.remote, c.local, c.host))
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, c.want, rec.Body)
			}
			if c.want == 403 {
				// The refusal says what to type instead.
				body := rec.Body.String()
				for _, part := range []string{"forbidden:", "localhost", "tailnet name"} {
					if !strings.Contains(body, part) {
						t.Errorf("body %q does not mention %q", body, part)
					}
				}
			}
		})
	}
}

// On a wildcard (or any other) bind a connection passes only when its local
// end is loopback or this node's tailnet address: a LAN interface is refused
// even when the peer's address falls in the Tailscale range.
func TestWebGuardLocalAddress(t *testing.T) {
	node := webTestIPs("100.64.0.15", "fd7a:115c:a1e0::f")
	cases := []struct {
		name, remote, local string
		allow               webAllow
		want                int
	}{
		// Kept working.
		{"loopback", "127.0.0.1:5555", "127.0.0.1:7474", webAllow{TailnetIPs: node}, 200},
		{"this node's tailnet IPv4", "100.64.0.20:5555", "100.64.0.15:7474", webAllow{TailnetIPs: node}, 200},
		{"this node's tailnet IPv6", "[fd7a:115c:a1e0::20]:5555", "[fd7a:115c:a1e0::f]:7474", webAllow{TailnetIPs: node}, 200},
		{"status lookup failed: any Tailscale-range address", "100.64.0.20:5555", "100.64.0.15:7474", webAllow{}, 200},
		{"no connection in the context (handler tests)", "127.0.0.1:5555", "", webAllow{TailnetIPs: node}, 200},
		// Now refused.
		{"LAN interface, CGNAT peer", "100.64.0.20:5555", "192.168.1.5:7474", webAllow{TailnetIPs: node}, 403},
		{"LAN interface, status lookup failed", "100.64.0.20:5555", "192.168.1.5:7474", webAllow{}, 403},
		{"another CGNAT interface than the tailnet's", "100.100.0.20:5555", "100.100.0.9:7474", webAllow{TailnetIPs: node}, 403},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := webGuardAddrServe(t, c.allow, webGuardAddrRequest(t, c.remote, c.local, "localhost"))
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, c.want, rec.Body)
			}
			if c.want == 403 {
				body := rec.Body.String()
				for _, part := range []string{"forbidden:", "web.listen", "tailscale:"} {
					if !strings.Contains(body, part) {
						t.Errorf("body %q does not mention %q", body, part)
					}
				}
			}
		})
	}
}

// Cloudflare Access through a tunnel on loopback still works; the same
// valid token arriving on a LAN interface does not.
func TestWebGuardLocalAddressCloudflare(t *testing.T) {
	key := newAccessTestKey(t, "k1")
	srv := newAccessKeyServer(t, key)
	allow := webAllow{Suffix: "example.ts.net", Access: newAccessVerifier(accessTestConfig(), srv.URL)}
	valid := signAccessToken(t, key, accessClaims(srv.URL))
	for _, c := range []struct {
		name, remote, local, host string
		want                      int
	}{
		{"tunnel on loopback, hostname", "127.0.0.1:5555", "127.0.0.1:7474", accessTestHost, 200},
		{"tunnel on loopback, rewritten host", "127.0.0.1:5555", "127.0.0.1:7474", "localhost:7474", 200},
		{"LAN interface", "100.64.0.20:5555", "192.168.1.5:7474", accessTestHost, 403},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := webGuardAddrRequest(t, c.remote, c.local, c.host)
			req.Header.Set("Cf-Access-Jwt-Assertion", valid)
			req.Header.Set("Cf-Ray", "8f00-IAD")
			if rec := webGuardAddrServe(t, allow, req); rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, c.want, rec.Body)
			}
		})
	}
}

// A real server on loopback: net/http puts the connection's local address
// in the context, and the setups that work today still answer.
func TestWebGuardOverARealConnection(t *testing.T) {
	cfg := defaultConfig()
	cfg.Web.Listen = "127.0.0.1:0"
	cfg.Summary.Enabled = false
	w, err := startSwitchboardWeb(cfg,
		func() (string, error) { return "", errors.New("unused") },
		func() (webAllow, error) {
			return webAllow{Suffix: "example.ts.net", ShortName: "my-mac", TailnetIPs: webTestIPs("100.64.0.15")}, nil
		})
	if err != nil || w == nil {
		t.Fatalf("got %+v, %v", w, err)
	}
	defer w.stop()
	_, port, _ := net.SplitHostPort(w.addr())
	for _, c := range []struct {
		host string
		want int
	}{
		{"127.0.0.1:" + port, 200},
		{"localhost:" + port, 200},
		{"my-mac.example.ts.net:" + port, 200},
		{"my-mac:" + port, 200},
		{"100.64.0.15:" + port, 200},
		{"192.168.1.5:" + port, 403},
		{"evil.example.com", 403},
	} {
		req, err := http.NewRequest("GET", "http://"+w.addr()+"/api/fleet", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = c.host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("Host %s: %d %s, want %d", c.host, resp.StatusCode, body, c.want)
		}
	}
}

func TestWebBoundIP(t *testing.T) {
	for _, c := range []struct {
		addr string
		want string
	}{
		{"100.64.0.15:7474", "100.64.0.15"},
		{"[fd7a:115c:a1e0::f]:7474", "fd7a:115c:a1e0::f"},
		{"127.0.0.1:7474", "127.0.0.1"},
		{"0.0.0.0:7474", ""},
		{"[::]:7474", ""},
		{":7474", ""},
		{"localhost:7474", ""},
		{"my-mac:7474", ""},
	} {
		got := webBoundIP(c.addr)
		if (got == nil) != (c.want == "") || (got != nil && !got.Equal(net.ParseIP(c.want))) {
			t.Errorf("webBoundIP(%q) = %v, want %q", c.addr, got, c.want)
		}
	}
}
