# Control by sign-in

Approved 2026-12-16, with one change made after a check (see Approaches).

## Why

Driving sessions from the web needs `ONDECK_REMOTE_TOKEN`, a secret you have to
find and paste into each browser. It dates from when the page had no login.
Behind Cloudflare Access the lobby already gets a signed token naming the person,
so that person should not need a second secret.

Signing in is not enough by itself: an Access policy often lets in a whole
company, and teammates may read the page but not type into sessions.

## Goal

The people named in `web.control_users` control sessions after signing in through
Cloudflare Access, with no token. Everyone else gets what they get today.

## Not doing

- Tailnet identity. See below.
- Roles, or different rights for different people.
- Removing the token. The glasses use it, and so does a setup with no Access.

## Approaches

1. **The email in the verified Access token (chosen).** Already signed, checked on
   every request, and needs no new dependency.
2. **The Tailscale user of the device, through `tailscale whois`.** This was in the
   proposal. A tailnet can register servers and shared machines under one person's
   name; the one this was checked on does, with dozens of them. Any program on
   any of those machines would be able to type into sessions. Dropped.
3. **Trust the `Cf-Access-Authenticated-User-Email` header.** Not signed, so
   anything that reaches the port could send it. Rejected.

## Config

```yaml
web:
  control: true
  control_users: [you@example.com]
  cloudflare_access:
    hostname: fleet.example.com
    team: my-team
    aud: ...
```

- Full email addresses only, compared without regard to case. No wildcards and no
  bare domains; an entry that is not a plain address is a startup error.
- `control_users` without `web.control: true` or without `cloudflare_access` is a
  startup error that names what is missing.

## Rules on the lobby

- Only webGuard sets a request's identity, after it has verified the token, and
  only on the Cloudflare path. The identity travels in the request context. No
  handler reads an email from a header.
- A token with no email, such as an Access service token, has no identity.
- An `/api/remote/` request is allowed when it carries the right bearer token, as
  today, or when its identity is in `control_users` and it came from our own page.
- "From our own page" replaces what the bearer header gave for free. A login is
  attached by the browser to any request, including one another website starts. So
  a request allowed by identity must carry `X-Ondeck-Remote: 1`, which another
  site cannot add without a CORS preflight that nothing here answers; its
  `Sec-Fetch-Site`, when present, must be `same-origin`; and its `Origin`, when
  present, must be `https://<hostname>`. This holds for reads as well as writes.
- With `control_users` set, a missing or short token no longer turns the API off.
  It only means no bearer token is accepted.
- Refusals: 401 `token` as today with no identity; 403 `not_allowed` for someone
  signed in who is not listed, naming their own address; 403 `origin` for a
  listed person's request that did not come from our page.
- The glasses' `/remote/` routes do not change.

## The page

- It sends `X-Ondeck-Remote: 1` on every API call.
- With no saved token it asks the lobby first. If the lobby says yes, it opens,
  with no token box. The token box is shown only on a 401 or on `not_allowed`,
  which also says who you are signed in as.
- A saved token that is refused falls back to the sign-in before asking.
- An expired login shows the existing "signed out" state.

## Tests

Each rule above, both ways, against real signed tokens from the test key server:
listed, unlisted, case difference, no email, forged email header, identity without
the page header, foreign Origin, `cross-site` and `same-site`, direct tailnet request
with no login, right and wrong bearer token alongside an identity, and no token set.

## What you accept

Whoever can pass your Access login can type into your sessions. With the token,
they needed that too. Use a short Access session if that matters to you.
