# Switcher palette: more actions

Follows `2026-12-18-switcher-command-palette.md` (same branch). All approved by
Michael 2026-12-18. Build in this order; each task is its own commit(s) with
tests.

## 1. Emit an event

Events (`ondeck emit <name>`, `ondeck events`; see emitcmd.go, eventlog.go)
release sessions deferred on `@name`.

- Typing `emit`, `event`, or a query starting with `@` lists one action per
  known event: `Emit @name` with a faint suffix naming who it releases
  (`releases beejax, remix`) or `no one waiting`. Known = `eventWaiters` ∪
  names in the event log; waited-on events rank first, then by name.
- A query `@foo` where `foo` is a `validEventName` and not known also offers
  `Emit @foo (new)`.
- Enter emits exactly as `ondeck emit name` does (same code path — factor it
  out if needed; no note) and closes. Errors show in the popup's error line.
- The waiter listing must not slow the popup open: read it on the popup's
  poll (it already lists sessions; add `#{@...defer event option}` to a
  listing, read sleep records), not in `--open`.

## 2. Stay on this session

The original problem: forgetting `#stay`. Action `Stay here for the next
prompt` (keywords stay, #stay, hold, keep) on the session the client is on.

- Arms a one-shot mark on that session: the next turn the human starts there
  counts as a `#stay` turn exactly as if the prompt carried `#stay` — the
  conductor holds (stayingIn), the lobby status line and head chip show the
  stay as they do for `#stay`.
- One-shot: consumed by that turn; the following prompt is unmarked unless it
  carries `#stay` itself. Arming twice is the same as once. Expires if unused
  after a generous TTL (e.g. 30 min) so a forgotten arm does not surprise later.
- Show the armed state before the prompt: the head's chip (conductChipFor)
  should read e.g. `⏸ #stay next` while armed and not yet consumed; the palette
  action label becomes `Cancel stay` (disarms) when already armed.
- Race constraint (see staymark.go's stayMarkerOption comment): the stay
  verdict must reach the lobby no later than the busy state it applies to, or
  the conductor escorts the user away first. Simplest safe design: a session
  option (e.g. `@claudemux_stay_next` = unix-nanos when armed) read by the
  HEAD, which folds it into turnStays for the first prompt newer than the arm
  time and publishes it with the state in the same invocation as today, then
  clears the option. Choose the design; justify the race in a comment; test it.
- Not offered when the current session is the lobby / not an ondeck session.

## 3. Next waiting session

Action `Next waiting session` (keywords next, skip, waiting): go straight to
what the conductor would pick next, skipping the current session — semantics
identical to Space-then-conductor (current session snoozed as a walk-away),
but without the lobby hop. Implement as a request to the lobby (like the
other requests) so the conductor itself picks queue[0] and escorts; if the
queue is empty, the client lands on the lobby (same as Space). Label shows the
target when the popup can compute it cheaply, else plain.

## 4. Restart all heads

Action `Restart all heads` (keywords restart, reload, heads) = the lobby's
`ctrl+r`, via a request to the lobby. Not offered without a fresh lobby
heartbeat.

## 5. Actions on the highlighted session (→ / Tab-free)

Tab/Shift+Tab currently move the cursor; keep that. `→` on a session row opens
that session's action list in place (Raycast-style); `←` or Esc returns to the
main list with the query restored. The sub-list is itself filterable by typing.
Actions (each mirrors an existing lobby/head key; reuse its code path through
a lobby request where the lobby owns it):

| Action | Mirrors |
|---|---|
| First in line / Not first | lobby `p` |
| Defer… / Undefer… | lobby/head `d` — opens the defer prompt: switch the client to the lobby with that session selected and its defer prompt open (request), since the prompt lives there |
| Sleep / Wake | lobby `s` |
| Wrap up (x) | head `x` — via the head that owns it (a request the head reads, or the lobby forwarding); if impractical in this pass, leave it out and say so |
| Open PR in browser | `gh pr view --web` / `open <url>` for the session's PR (only when it has one) |
| Copy PR link | `pbcopy` (macOS) / leave out where unavailable |

- "Defer this session…" from the approved list = this panel on the current
  session; additionally expose it at top level as `Defer this session…` so it
  is one query away.
- The main list's rows show a faint `→` hint on the highlighted session row.

## Docs & tests

README switcher section: list the actions and `→`. Tests for every action's
matching, label variants, and the fn/request it fires (injectable fns, as
newFn/backFn). Lobby tests for each new request kind (dedup, staleness,
guards). Head tests for the stay arm (consumed once, TTL, published with the
state).
