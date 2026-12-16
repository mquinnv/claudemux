# Cloudflare Access sign-in for the web server

Status: draft, awaiting approval.

## Why

The status page has no login and shows prompts; the network decides who can
read it. Someone without Tailscale has no safe way in: a Cloudflare Tunnel is
refused by the Host check, and the usual workaround (rewriting Host) makes the
page public unless the user also sets up Access correctly, which the lobby
cannot see. The lobby should check the sign-in itself.

## Goals

- A Cloudflare Tunnel hostname works only for requests signed in through Access.
- Any mistake (Access off, wrong app, expired token) gives a 403, never the page.
- Nothing changes for Tailscale, SSH or loopback users.

Not goals: running `cloudflared` or configuring Cloudflare for the user, other
tunnel providers, per-user permissions, the glasses app (it cannot sign in).

## Approaches

1. **Verify Access's signed token in the lobby (chosen).** Fails closed, and
   needs no trust in the tunnel's configuration.
2. Document Access and a Host rewrite only. No code, but the page is public
   whenever Access is off, and nothing warns the user.
3. A login of our own on the status page. Works with any tunnel, but means
   owning passwords, sessions and rate limiting.

## Design

```yaml
web:
  listen: 127.0.0.1:7474
  cloudflare_access:
    hostname: fleet.example.com   # the tunnel's public hostname
    team: my-team                 # https://my-team.cloudflareaccess.com
    aud: <application AUD tag>
```

All three keys are required together; a partial block is a config error that
names the missing key.

In `webGuard`, after the source-address check:

- The request's Host is `hostname`, or it carries any `Cf-Access-Jwt-Assertion`,
  `Cf-Connecting-Ip` or `Cf-Ray` header: it came through Cloudflare. It needs a
  valid `Cf-Access-Jwt-Assertion`, or it gets a 403. Checking the headers too
  means a tunnel that rewrites Host to localhost is held to the same rule. This
  also applies with no `cloudflare_access` block, where it always refuses.
- Anything else: today's checks, unchanged.

A valid token is signed RS256 by a key from
`https://<team>.cloudflareaccess.com/cdn-cgi/access/certs`, with that team as
`iss`, `aud` containing the configured tag, and not expired. Verification uses
`github.com/coreos/go-oidc/v3`, the library in Cloudflare's own Go example; it
caches keys and refetches on an unknown key id, so rotation needs no restart. If
the keys can't be fetched, the request is refused.

The phone remote's token is still required on top. It travels in
`Authorization`, which Access does not use. When the Access session expires, the
pages' polling fails on a cross-origin redirect to the login; they should say
"sign in again" with a reload button instead of "lobby not reachable".

The lobby's title row shows `https://<hostname>/` beside the local URL.

## Behaviour change

Someone already running a Cloudflare Tunnel with a Host rewrite will start
getting 403s until they add the block. That is intended; the 403 says so and
names the setting.

## Testing

Guard tests with a local key server: valid, missing, expired, wrong `aud`, wrong
`iss`, wrong key, `alg: none`, unreachable keys, rotated key, rewritten Host with
Cloudflare headers, and unchanged results for every existing case. One manual
check through a real tunnel before release.

## Documentation

README "Reaching it" gets the setup steps in place of the current Cloudflare
sentence.
