# "5h off" when an account has no 5-hour window — design

## Why
Anthropic currently sends no 5-hour window for the user's accounts (first only
ameriglide, now both): the statusline payload has no `five_hour`, and get_usage
returns `five_hour: null` with no `session` limit. ondeck stores that as
`five_hour: {used_percentage: 0, resets_at: 0}` and draws an empty bar with a
bogus "0%→7:00p" (epoch 0 in local time). The user wants that to read as
"not in play", and expects every account to be that way from now on.

## Rule
An account's 5h window is **off** when its rate-limits cache read cleanly and
`five_hour.resets_at` is 0 (Unix ≤ 0). A real window always carries a reset
time. (An unreadable/missing cache stays "meters unavailable".)

## Display (user-approved)
- **Mixed** (some shown accounts off, some not): the off row keeps its 5h and
  burn columns so the other columns still line up, but the 5h slot shows a
  dimmed `off` instead of bar/percent/reset, and the burn slot a dimmed `—`.
- **All off** (every account on that surface is off; a head has one account):
  collapse to a short `5h off` segment and drop the burn segment entirely.
  No "empty in" ETA for an off window.
- Applies to the lobby meter rows, the head's meter line, the web status page
  (webpage.html) and the phone remote (webremote.html: meters, the New picker
  line "5h 40% · wk 12%" becomes "5h off · wk 12%").
- When the window comes back, the bar returns by itself.

## Approaches
Chosen: a per-row 5h mode passed into the shared gauge builder (on / off-padded
/ off-collapsed), decided per surface from all its rows. Rejected: removing
the bar (misaligns mixed rows) and ∞ (ambiguous terminal width).

## Unchanged
least_used selection (already treats resets_at ≤ 0 as no data), credits logic
apart from index bookkeeping, single 5h-on rendering.
