package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// Cloudflare Access sign-in for the web server. A request that came through
// a Cloudflare Tunnel must carry a token Access signed for this application,
// or webGuard refuses it. Without the config block every such request is
// refused.

// CloudflareAccessConfig is web.cloudflare_access. Hostname is the tunnel's
// public hostname, Team the Access team name (as in
// https://<team>.cloudflareaccess.com), and Aud the Access application's
// AUD tag. All three or none.
type CloudflareAccessConfig struct {
	Hostname string `yaml:"hostname"`
	Team     string `yaml:"team"`
	Aud      string `yaml:"aud"`
}

// validate names the first missing or malformed key. An empty block is fine.
func (c CloudflareAccessConfig) validate() error {
	if c == (CloudflareAccessConfig{}) {
		return nil
	}
	for _, k := range []struct{ name, val string }{{"hostname", c.Hostname}, {"team", c.Team}, {"aud", c.Aud}} {
		if strings.TrimSpace(k.val) == "" {
			return fmt.Errorf("web.cloudflare_access.%s is missing: hostname, team and aud go together", k.name)
		}
		if strings.TrimSpace(k.val) != k.val {
			return fmt.Errorf("web.cloudflare_access.%s is %q: remove the spaces around it", k.name, k.val)
		}
	}
	if strings.ContainsAny(c.Team, "./") {
		return fmt.Errorf("web.cloudflare_access.team is %q: give the team name only, like \"my-team\" for https://my-team.cloudflareaccess.com", c.Team)
	}
	if strings.ContainsAny(c.Hostname, "/:") {
		return fmt.Errorf("web.cloudflare_access.hostname is %q: give the hostname only, like \"fleet.example.com\"", c.Hostname)
	}
	return nil
}

// accessKeyTimeout bounds one fetch of the team's signing keys.
const accessKeyTimeout = 5 * time.Second

// accessVerifyTimeout bounds one verify, so a key server that hangs still
// gets a refusal back within 5 seconds.
const accessVerifyTimeout = 4500 * time.Millisecond

// accessJWTHeader carries the token Access adds to each request it lets through.
const accessJWTHeader = "Cf-Access-Jwt-Assertion"

// accessVerifier checks Access tokens against the team's published keys. The
// key set caches keys and refetches when it sees an unknown key id, so a key
// rotation needs no restart.
type accessVerifier struct {
	hostname string
	issuer   string
	verifier *oidc.IDTokenVerifier
	timeout  time.Duration
}

// newAccessVerifier returns nil for an empty block. issuer "" means the
// team's Access domain; tests pass their own key server's URL.
func newAccessVerifier(c CloudflareAccessConfig, issuer string) *accessVerifier {
	if c == (CloudflareAccessConfig{}) {
		return nil
	}
	if issuer == "" {
		issuer = "https://" + c.Team + ".cloudflareaccess.com"
	}
	// The key set keeps this context for every later fetch, so it must not
	// be a request's. go-oidc reads its HTTP client from it.
	ctx := oidc.ClientContext(context.Background(), &http.Client{Timeout: accessKeyTimeout})
	keys := oidc.NewRemoteKeySet(ctx, issuer+"/cdn-cgi/access/certs")
	return &accessVerifier{
		hostname: c.Hostname,
		issuer:   issuer,
		timeout:  accessVerifyTimeout,
		verifier: oidc.NewVerifier(issuer, keys, &oidc.Config{
			ClientID:             c.Aud,
			SupportedSigningAlgs: []string{oidc.RS256},
		}),
	}
}

// verify checks the token's signature, issuer, audience and expiry, and
// returns its email claim. A token with no email, such as a service token,
// gives "". Any failure, including keys that cannot be fetched, is an error.
func (v *accessVerifier) verify(ctx context.Context, token string) (string, error) {
	if v == nil {
		return "", errors.New("web.cloudflare_access is not set")
	}
	if token == "" {
		return "", errors.New("no " + accessJWTHeader + " header")
	}
	ctx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()
	idt, err := v.verifier.Verify(ctx, token)
	if err != nil {
		return "", err
	}
	var claims struct {
		Email string `json:"email"`
	}
	if err := idt.Claims(&claims); err != nil {
		return "", err
	}
	return claims.Email, nil
}

// cameThroughCloudflare says whether the request arrived by the tunnel: its
// Host is the configured hostname, or it carries a header Cloudflare adds.
// The headers catch a tunnel that rewrites Host to localhost.
func cameThroughCloudflare(r *http.Request, v *accessVerifier) bool {
	for _, h := range []string{accessJWTHeader, "Cf-Connecting-Ip", "Cf-Ray"} {
		if len(r.Header.Values(h)) > 0 {
			return true
		}
	}
	if v == nil {
		return false
	}
	return webNormalHost(r.Host) == webNormalHost(v.hostname)
}

// switchboardWebAllow is the guard's allow list: the Tailscale lookup's
// result (empty when it fails) plus the Access verifier, which does not
// depend on Tailscale.
func switchboardWebAllow(cfg Config, status func() (webAllow, error)) webAllow {
	allow, err := status()
	if err != nil {
		teardownLogf("web: tailscale MagicDNS status unavailable, host check falls back to IP/localhost only: %v", err)
		allow = webAllow{}
	}
	allow.Access = newAccessVerifier(cfg.Web.CloudflareAccess, "")
	return allow
}
