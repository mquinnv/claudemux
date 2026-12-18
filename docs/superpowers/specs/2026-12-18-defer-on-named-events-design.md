# Defer on a named event

Date: 2026-12-18

## Intent

A defer can wait on another ondeck session (`--wait-on`), which releases by
itself when that session is out of the way, or on free text, which never
releases by itself. Some waits are on a recurring thing the user does
themselves. The first case is a beejax-platform image roll: a beejax session
has finished its change and needs to clean up once the change is in
production. Today that session sits deferred on free text until Michael
remembers it.

A named event fills this gap. A session defers on `@beejax-roll`. The roll
runbook ends with `ondeck emit beejax-roll`. ondeck then releases every session
waiting on that event and nudges it, the same way a finished blocker session
does today.

## Goals

- Defer on a named event: `ondeck-head defer --on-event <name> [--reason ...]`
  for agents, and `@<name>` in the lobby's `d`/`s` blocker prompt.
- `ondeck emit <name> [--note <text>]` announces the event. Every session
  waiting on that name is released: the mark is cleared and the agent is
  nudged with "`<name>` happened", plus the note when there is one. A
  sleeping session is woken first, as a linked blocker wakes it today.
- The next emit releases the session: any emit of that name newer than the
  defer.
- Events are free-form. Using a new name creates it. Nothing is registered or
  configured.
- It is obvious to any ondeck user that they can make their own events (see
  Discoverability).

## Non-goals

- Announcing from another machine, from CI, or over the network.
- Watching Buildkite, GitHub or anything else for events.
- Sharing events between different people's ondecks.
- Matching an event to a particular commit or image.

## Anti-goals

- An emit made before the defer was set releases the defer.
- An emit is lost because the lobby or the head was not running at the time.
- A free-text blocker is mistaken for an event. Only a leading `@` in the
  prompt, or `--on-event` on the command line, makes an event.
- The nudge submits or destroys text the user had typed. The existing nudge
  rules apply unchanged.

## Approaches

1. **Local command, local event log (chosen).** `ondeck emit` appends to a file
   in ondeck's state dir. The head's defer watcher reads the file. Michael is
   the only person who runs rolls, and he runs them from this Mac, so nothing
   has to cross a network.
2. **Shared store (GitHub Deployment) that every ondeck polls.** Survives the
   Mac being off and reaches teammates. Not needed while one person runs
   rolls. Possible later as a second source for the same event names.
3. **HTTP endpoint on the switchboard.** The emitter needs the tailnet, and an
   emit is lost when the lobby is down. Rejected.

Michael picked the local command. Rolls are "the next roll we run ourselves",
and the roll runbook announces them.

## Design

### The event log

- `ondeck emit <name> [--note <text>]` appends one line to an append-only log in
  ondeck's state dir. The line holds the name, the time and the note.
- A valid name is lowercase letters, digits, `.`, `_` and `-`. Anything else is
  rejected with usage.
- Appends are atomic, with one write per line under the size where `O_APPEND`
  is atomic. The note is truncated to fit.
- Readers only ever need the latest emit time per name. Compaction is the
  builder's call.
- `ondeck` (the launcher) forwards `emit` and `events` to the head binary, as
  it already does for other head subcommands.

### The link

- A defer on an event stores the following, beside the existing defer
  options, in the same style as the `@claudemux_defer_on*` session link:
  - `@claudemux_defer_event`: the event name
  - `@claudemux_defer_event_since`: when the defer was set
- The reason defaults to `@<name>` when none is given.
- An event defer and a session link are mutually exclusive on one session.
- Clearing a defer unsets these options on every path that clears a defer
  today.

### Release

- `deferwatch` gains a second kind of verdict. When an emit of the linked name
  is newer than `since`, the session is released through the same path a gone
  blocker session takes: clear, then nudge.
- The nudge text names the event and carries the emit's note.
- Sleeping sessions are released from the lobby's sleep watcher, as linked
  sleepers are today: wake, then nudge.
- Because the log is a file, an emit made while the lobby or a head was down
  is seen the next time either one looks.

### Display

- The badge and blocker text show `⧗ @beejax-roll` (plus any reason), so an
  event wait reads differently from free text, in the lobby, on the web
  switchboard and on the glasses detail.

### Discoverability

1. **When the event is created.** The first time a session defers on a name
   that has never been emitted, the lobby (or the `defer` command's output)
   says: `new event @<name>: run "ondeck emit <name>" when it happens`.
2. **`ondeck events`** lists every known event: names that were emitted, or
   that some defer waits on. For each it shows the last emit time and the
   sessions waiting on it. `ondeck emit` with no name prints usage and the
   same list.
3. **The blocker prompt.** The hint reads `Tab: sessions, @events`. Tab after
   `@` completes known event names.
4. **Agents.** The handoff skill, which ships in the head binary, documents
   `--on-event`. Its guidance: when the wait is on a recurring thing the user
   triggers, defer on an event, and tell the user which `ondeck emit` line to
   add to their runbook or script.
5. **README.** A short "Custom events" section, with beejax-roll as the
   example.

### Follow-up outside this repo

- Once this ships, add an "if you use ondeck: `ondeck emit beejax-roll`" step
  to the beejax-platform roll runbook. That covers both the team-store
  `deployment_runbook` memory and the repo doc.
- Separately, fix the AGENTS.md beejax section. It still says rolls run through
  GitHub Actions `image-cd.yml`, but they now run on Buildkite
  (`.buildkite/pipeline.image-cd.yml`).

## Left to the builder

- The log's exact path, format and compaction.
- How the head and lobby notice new emits: polling the file's mtime on the
  existing poll tick, or a watcher.
- The exact wording of the hint and the nudge, within the lines above.
