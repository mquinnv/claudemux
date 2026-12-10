# Sleep: a defer that also shuts the session down

Date: 2026-12-09

## Intent

A deferred session can wait days on its blocker: a person, a vendor, CI on
another repo. While it waits it keeps a tmux session, a claude process, its
MCP servers and a head polling every few seconds. Many long defers make the
fleet heavy and the lobby long.

Sleep is a defer that also ends the session's processes. The conversation,
the blocker, the link and the worktree are kept. The session is started again
(woken) the next time anyone goes to it.

## Goals

- `s` puts a session to sleep, asking for the blocker the way `d` does (the
  same prompt, with Tab completing session names to make a link).
- A sleeping session stays in the lobby as a row, grouped with the deferred
  ones and badged `SLEEP`, and the conductor never picks it.
- Switching to a sleeping session (enter in the lobby) wakes it: it is
  relaunched on the same conversation and comes back **still deferred**, with
  its blocker and link, then the client switches to it.
- `s` on a sleeping session asks what unblocked it (the `◆ unblocked:`
  prompt), wakes it, waits until claude is at an empty prompt, types the
  note, and clears the defer. This is exactly `d`'s undefer, with a wake
  in front.
- `S` edits a sleeping session's blocker in place, without waking it. On a
  session that is awake, `S` is `s` with the prompt pre-filled from any
  current defer blocker (as `D` is to `d`).
- A sleeping session linked to a blocker session wakes on its own when the
  lobby sees that blocker finish, and is nudged the way a deferred session is
  today.
- Sleep survives lobby restarts and reboots: a sleeping session is still
  asleep afterwards, and is not offered by reboot restore.

## Non-goals

- The glasses. They walk the conduct queue, and a sleeping session is never
  in the queue, so they need no change.
- Waking on anything except a switch from the lobby, `s`, or a linked
  blocker finishing. `tmux switch-client` to a name that no longer exists
  just fails, as it does today.
- Keeping shell panes or scrollback. The relaunch builds the configured
  layout again from scratch.

## Anti-goals

- Killing a session that is not idle at its prompt (mid-turn, on a
  dialog, or with background work running). Sleep is refused with a note instead. The user can `d` it, or
  wait.
- A sleeping session that reads as "gone" to the sessions deferred on it.
  Their heads would clear their defers and nudge them about a blocker that
  has only been put to sleep.
- A sleep record and a live session under the same name both showing as
  rows.
- Losing the blocker or the link when a wake fails. The sleep record is
  deleted only after the relaunch succeeds.

## Keys

| Surface | Key | Awake session | Sleeping session |
|---|---|---|---|
| lobby | `s` | blocker prompt, then sleep | unblocked prompt, then wake + note + undefer |
| lobby | `S` | prompt pre-filled with defer blocker, then sleep | edit blocker in the record |
| lobby | enter | switch (unchanged) | wake (still deferred), then switch |
| head | `s` | blocker prompt, then send the client to the lobby and sleep | — (a head is never asleep) |
| head | `S` | pre-filled prompt, then sleep | — |
| head | `u` | force a summary refresh (moved from `s`) | — |
| web remote | Sleep button | reason sheet, then sleep | — |
| web remote | Wake button | — | wake (still deferred) and open it |
| web remote | Undefer button | — | note sheet, then wake + note + undefer |
| web remote | Edit blocker | — | reason sheet pre-filled, rewrites the record |

The head's summary refresh moves from `s` to `u`, so that `s` means sleep
everywhere. The head's help, the lobby's help and the README change with it.
`s` inside the reboot-restore strip stays "select". That strip takes keys
first only while it is showing, as it does today.

## Design

### Where a sleeping session lives

`~/.claude/claudemux/sleeping/<safe-name>.json`, one file per sleeping
session, written atomically like the heartbeat records
(`sessionRecordFile`'s naming and `writeSessionRecord`'s temp file + rename).
It is a separate directory from `sessions/`, so the 7-day prune and the
reboot-restore scan never see it.

The file is a `sleepRecord`: the session's `sessionRecord` (name, launch dir,
session id, claude cwd, topic, account, parent, defer fields) plus:

- `slept_at`: unix seconds, which the row shows as its age.
- `created`: the slept session's `#{session_created}`. Waiters link to a
  blocker by name plus creation stamp, and this is how they recognise the
  sleeper as their blocker (below).
- `defer_on_created`, `defer_on_seen`: the sleeper's own link, complete. A
  heartbeat record keeps only the name, but here the blocker is usually
  still alive, so the stamp is still good.
- The display fields the lobby row needs and can no longer read from tmux:
  `color`, `emoji`, `model`, `summary`, `context`.

The JSON is an on-disk interface, like `sessionRecord`: add fields, never
rename them.

### Going to sleep

1. **Gate.** Only a session whose published state is exactly `Idle` can
   sleep. Every other state is mid-turn, on a prompt or dialog that belongs
   to a turn, still starting, or has background work (`Background:N`,
   `Unsure:N`). `sleepRefusal(state)` returns the note shown in its place:
   "busy: let it finish, or d it" or "still starting".
2. **Build the record.** The surface that sleeps the session builds the
   record itself, so a lobby or the phone needs nothing from the head. The
   heartbeat record (`sessions/<name>.json`) supplies the launch dir, cwd,
   account and parent. The session id comes from the claude pane's pane map
   (`readPaneRecord`), because the heartbeat can be up to 30 s stale across
   a `/clear`, with the heartbeat's id as the fallback. The topic, summary,
   model, color, emoji, context, creation stamp and defer link come from the
   lobby's row (`swSession`). The head fills the same fields from its own
   model.
3. **Write the record, then kill.** `sleepCmd(rec, pane)` writes the sleep
   record, removes the heartbeat record, and runs `killSessionCmd(pane)`.
   That moves every attached client to the lobby (falling back to `-l`)
   before the session goes. If the write fails, nothing is killed and the
   error is reported.

The head's heartbeat may land once more between the remove and the kill.
Reboot restore therefore skips any lost record whose name has a sleep record
(`selectLost` takes the set of sleeping names), so a sleeper is never offered
as lost.

If the kill fails, the record and the live session coexist. The lobby
resolves that (below), so nothing is lost and nothing shows twice.

### The lobby row

The lobby's snapshot read also lists `sleeping/`. Each record becomes an
`swSession` with `Sleeping: true` and `Deferred: true` (with `DeferWait` when
the record says so), so every existing rule about deferred rows applies
unchanged: the deferred group, the conductor's exclusion, and the status line
count. The badge is `SLEEP` in place of `DEFER`/`WAIT`, in the defer cyan,
and the row's state column shows `asleep <age>`. The preview box shows the
record's summary and blocker, because there is no pane to capture.

A record whose name is also a live tmux session is not shown. When the live
session's claude has the record's session id, the record is stale (a sleep
whose kill failed, or a wake whose delete failed), and the lobby deletes it.
When the ids differ, the name has been reused: the record stays hidden and the
status line says `<name>: asleep under a name now in use`. Waking it is
refused until the name is free.

### Waking

`wakeCmd(rec)` reuses reboot restore's relaunch: `restoreArgs` turns the
record into `claudemux -d -W -N <name> -r <id> [-C cwd] [-a acct] -- <dir>`.
Then, in order:

1. Put the defer mark back with `deferLinkedArgs`. The link's creation stamp
   is the blocker's live one when the blocker is still running. If the
   blocker is asleep, or gone, the defer comes back plain.
2. Relink every session whose defer points at the sleeper (see the next
   section) to the woken session's new `session_created`.
3. Delete the sleep record.
4. Then, depending on what woke it:
   - **enter:** switch the client to it.
   - **`s` with a note:** hold the note in the lobby (`pendingWake[name]`).
     On each poll, once the session shows and `undeferBlocked` is empty,
     fire `undeferCmd`. After 2 minutes, give up and show `undeferNotSent`.
     The session is still deferred, so the note is never lost silently.
   - **linked blocker finished:** nudge with `deferNudgeText`, the same way
     as above.

A failed relaunch reports the launcher's last stderr line (`swLastLine`) and
leaves the record as it was.

### Sessions waiting on a sleeper

A live session deferred with a link to a session that is now asleep must keep
holding. `judgeBlocker` gains an input: the set of `(name, created)` pairs
read from `sleeping/`. A link that matches one of them returns `blockerHold`.
A sleeping blocker has not finished; it has paused.

After a wake, the woken session has a new creation stamp. Step 2 of waking
rewrites `@claudemux_defer_on_created` on every live session whose link names
the sleeper's old stamp, and on every sleep record linked to it, and unsets
their seen flag. This is the same move `deferRelinkArgs` makes after a
reboot.

### A sleeper whose blocker finishes

A sleeping session's head is gone, so the lobby takes over its blocker watch.
Each poll, for each sleep record with a link, the lobby runs the same
`judgeBlocker` + `deferWatch` grace machine the head runs, using the fleet rows
it already has. When the blocker is seen working, the lobby writes
`defer_on_seen` into the record, because the grace machine's memory has to
survive a lobby restart the way the head's tmux option does. When the verdict
is stopped or gone, the session is woken and nudged (`watchClearNudge`), or
just woken and undeferred when the nudge is off. A blocker that is itself
asleep holds.

This only happens while a lobby is running. With no lobby, the sleeper stays
asleep until one starts. That is acceptable: a sleeper costs nothing, and it
is the lobby's row that shows it is waiting.

### The web status page and the phone remote

Both are built from the lobby's snapshot (`webFleet.publish`), so sleeping
rows reach them once the lobby lists them. `webFleetSession` gains
`sleeping` and `slept_at`, and the session groups put sleepers in Deferred.

- **Status page (`webpage.html`):** a `SLEEP` pill in place of `DEFER`, and
  `asleep <age>` in the state column. It is read-only, like the rest of the
  page.
- **Phone remote (`webremote.html`):** a sleeping row opens a session view
  that has no pane. It shows the record's summary, blocker and last prompt,
  and in place of the composer it shows three actions: **Wake**, **Undefer**
  (opens the note sheet, a copy of `reasonSheet` titled "What unblocked
  it?") and **Edit blocker** (`reasonSheet` pre-filled). On an awake session,
  a **Sleep** button sits beside Defer and opens `reasonSheet` titled "Sleep
  <name>". The `s`/`S` keyboard shortcuts on a wide screen match the lobby.
- **API:** `POST /api/remote/sleep {name, reason}` sleeps the session.
  `POST /api/remote/wake {name, note?}` wakes it, and with a note also
  undefers it through the lobby's `pendingWake` path, so the phone gets the
  same "typed only into an empty prompt" guarantee. `POST /api/remote/defer`
  on a sleeping name with `on: true` rewrites the record's blocker. Every
  endpoint takes `writeMu` and runs the same checks as `handleDefer`: no
  control runes, at most `remoteDeferReasonMaxRunes`, and the busy gate for
  sleep (409 `busy`). The busy refusal is shown in the sheet's error line.
  A wake reports the launcher's failure as 502 with its last stderr line.

### Reboot restore

Restore never reads `sleeping/` as lost sessions; its only change is the
sleeping-names exclusion above. Restore can recreate a
session under a sleeper's name only if the user started a live session with
that name before the reboot, and the name-collision rule above covers that
case.

## Testing

- Unit tests: the sleep-record round trip; turning a record into an
  `swSession` row; the stale-vs-reused rule for a record whose name is live;
  `judgeBlocker` holding for a sleeping blocker; the relink argv after a wake;
  the gate refusing a busy session; the pending-wake note firing only once
  `undeferBlocked` is empty, and timing out at 2 minutes.
- Key handling for `s`/`S`/enter on awake and sleeping rows in the lobby, and
  `s`/`S`/`u` in the head, in the style of the existing `d`/`D` tests.
- Web: handler tests for sleep, wake (with and without a note), and a defer
  edit on a sleeping name, in `webremote_test.go`'s style; the fleet view
  carrying `sleeping`; the page's JS rendering a sleeping row (the existing
  HTML tests' approach).
- Manual: sleep and wake a session from the phone remote; check the status
  page's pill.
- Manual: sleep a throwaway session from the lobby and from its head; wake
  it with enter and with `s`; sleep A, deferred and linked to B; finish B and
  watch A wake and get nudged; restart the lobby while A sleeps.
