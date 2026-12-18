# Switcher ⌫: back to the previous session

## Problem

The conductor moves you on the moment you hand a session back. Sometimes you
forgot `#stay`, or a thought arrives just as the switch happens. Getting back
today is Cmd+Shift+S, Enter (the popup opens on the previous session) — but
doing so reads to the conductor as a walk-away: the session it had just
brought you to (B) is snoozed for 10 minutes and loses its place in line.

## Behaviour

- **⌫ (backspace, which is the Mac "delete" key) and forward-delete in the
  switcher popup** go straight back to the previous session: the first
  non-current row in last-attached order (the lobby is already excluded from
  the popup's rows). The filter does not affect the target. With no other
  session it is a no-op. The header names the target: `⌫ back to <name>`.
  While filtering, ⌫ keeps editing the filter, as today.
- **Going back does not snooze the session left.** The popup publishes a back
  request naming the session it is leaving, *before* switching, so any lobby
  poll that sees the client move also sees why. The conductor, on its
  walk-away branch, skips the snooze when the escortee is the session named by
  a fresh back request. B keeps its normal place in the queue (priority `p`
  first, then closing tier, then oldest Since) — no reordering, no pin.
- **Back on A, nothing new is needed**: the conductor is paused on A; A is
  busy, so it is not carried away until A waits and is handed back again
  (the existing paused hand-back latch). Lock this in with a test.
- **Lobby**: backspace/delete in the lobby's normal mode does what `esc`
  does (switch-client -l). No snooze issue there — the conductor is parked.

## Implementation

1. `cmd/ondeck-head/backrequest.go` (mirror `newrequest.go`):
   - `const backRequestOption = "@claudemux_back_request"`
   - `backRequestValue(left string, now time.Time) string` → `"<left> <unix-nanos>"`
     (session names have no spaces; still split on the LAST space).
   - `parseBackRequest(v string, now time.Time) (tok, left string, ok bool)`:
     not ok for empty/malformed/older than `conductStaleAfter`.
   - `switcherBack(client, left, target string) error`: set-option -g the
     request, then switch-client `-c client -t =target`.
2. Popup (`switchertui.go`):
   - `backTarget()`: first session in `m.all` (unfiltered, ordered) whose name
     ≠ `m.cur`; "" if none.
   - `backFn func(client, left, target string) error` on the model,
     defaulting to `switcherBack` (injectable for tests like `newFn`).
   - Non-filtering keys `"backspace"`, `"delete"`: if target != "", call
     backFn(client, m.cur, target); error → errLine; success → tea.Quit.
   - Header: append ` · ⌫ back to <target>` when there is one (rendered
     inside the existing faint, truncated header line).
3. Lobby poll (`lobbypoll.go`): add `lobbyTagBack` listing of
   `#{@claudemux_back_request}`, a `backReq` field, parse like `newReq`.
   Thread it through the poll msg the same way `newReq` is.
4. Lobby tick (`switchboardtui.go`, next to the `parseNewRequest` block,
   before the conductor steps): on a new token (dedup like `m.newReq`), call
   `m.cond.noteBack(left, msg.at)`.
5. Conductor (`swconductor.go`):
   - fields `backFrom string`, `backAt time.Time`; `noteBack(left, at)`.
   - In `swEscorting` walk-away branch: skip the snooze when
     `c.backFrom == c.escortee && now.Sub(c.backAt) < conductStaleAfter`.
     Clear `backFrom` there either way.
6. Lobby keys: `"backspace"`, `"delete"` in normal mode → same as `"esc"`.
   Check the lobby's find/defer/etc. modal inputs still get backspace
   (they are handled before the normal-mode switch).
7. Help text / README: mention ⌫ in the switcher section and the lobby `?`
   help where `esc` is described.

## Tests

- `parseBackRequest`: round-trip, malformed, stale.
- Popup: ⌫ calls backFn with (client, cur, previous) and quits; with cursor
  moved elsewhere still targets previous; with a filter typed but not
  filtering, still targets previous; while filtering, ⌫ edits filter and does
  not call backFn; no other session → no-op; backFn error → errLine shown.
  Header shows `⌫ back to X`.
- Conductor: escorting B, client moves to A with noteBack(B) fresh → B not
  snoozed, phase paused; B stays queue[0] when the user later hands A back
  (hand-back latch path) and when they return to the lobby. Stale noteBack
  (> conductStaleAfter) → snoozed as before. Plain walk-away still snoozes.
- Conductor: paused on busy A after back → no action until A waits and is
  handed back.
- Lobby poll parse picks up the back tag.
