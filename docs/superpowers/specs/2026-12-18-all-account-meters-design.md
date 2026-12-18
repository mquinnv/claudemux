# Every account's meter, kept fresh — design

## Why
With `select: least_used` the user moves work off an exhausted account, and
that account then has no live session. Two things follow today:

1. The lobby (and web page) draws a meter row only for accounts with a live
   session, so the exhausted account's bar disappears exactly when it matters.
2. An account's `rate-limits-<acct>.json` is written only by the statusline of
   a session on that account. With no session it goes stale: on 2026-12-18 A
   read 98% (cached 08:17) while the live figure was 100%. `account resolve`,
   the pickers and the lobby all read that stale file.

## Goals
- Multi-account mode: a meter row for every configured account, default first,
  live session or not. Single mode is unchanged.
- An idle account's rate-limits cache is refreshed from the usage probe the
  lobby already runs (one Claude Code spawn per account per `usageTTL`, no
  inference).

## Non-goals
- Moving running sessions between accounts.
- Changing the head (per-session) meters.

## Approaches
- **Backfill the cache file from the probe (chosen).** Every reader
  (lobby, web, `account resolve`, pickers) sees the fresh number with no new
  plumbing.
- In-memory only in the lobby: rejected — `account resolve` runs in its own
  process and would stay stale.
- A new fetch of the usage endpoint outside Claude Code: rejected — needs the
  OAuth credential, which only Claude Code holds.

## Design
1. `parseUsageResponse` also reads the overall windows: 5h from `limits[]`
   kind `session`, weekly from kind `weekly_all` (`percent_precise` when present,
   else `percent`; `resets_at` RFC3339). Fallback to the named
   `rate_limits.five_hour` / `rate_limits.seven_day` objects (`utilization`,
   `resets_at`). Absent means no data for that window. Observed live: the
   5h window is absent (null) when not running; `weekly_all` is present.
2. After a successful, available probe, `refreshUsageCache` backfills the
   account's rate-limits cache, but only when that cache is missing or its
   `updated_at` is at least `usageTTL` old (so a live session's statusline,
   which writes every few seconds, always wins). The write carries
   `source: "usage-probe"`, `updated_at: now`; an absent 5h window is written
   as 0% with `resets_at: 0` (what the statusline writes for an idle window);
   if the weekly window is absent nothing is written.
3. The probe is told which rate-limits cache belongs to its account
   (`usageCmd`/`refreshUsageCache` gain that path; heads pass their own).
4. `swMeterAccounts` in multi mode returns every configured account
   (default first, then sorted). Usage probes and credit reads follow the
   rows, so idle accounts get probed.
5. In multi mode the lobby may probe an account whose rate-limits cache is
   missing/unreadable (its row already shows "meters unavailable"); the
   backfill then makes the row real. Single mode keeps the `rateOK` gate.

## Left to the builder
Test structure; whether the backfill reuses `writeRateLimitsCache`.
