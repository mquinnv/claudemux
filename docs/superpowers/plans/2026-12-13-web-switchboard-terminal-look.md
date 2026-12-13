# Terminal-style wide web remote: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the wide (≥1200px) web remote look and key like the iTerm
switchboard. It keeps the suggestion buttons and gets its own conductor,
which follows the lobby's rules in both layouts.

**Architecture:** On the server, add the row facts the terminal draws, plus
three small POST endpoints, to the existing `/api/remote/*` API. On the
page, port the lobby's conductor (`swconductor.go`) into a pure JS file,
`webconductor.js`. It is spliced into the one-page `webremote.html` at
package init and unit-tested with `node --test` through a Go test. Then
re-skin the wide layout into two views (switchboard, session) and replace
the wide key handler with the terminal's key maps.

**Tech Stack:** Go 1.x (`cmd/claudemux-head`), vanilla JS/CSS in one
embedded HTML page (no build step), Node (only to run the conductor tests;
the test skips when `node` is absent).

**Spec:** `docs/superpowers/specs/2026-12-12-web-switchboard-terminal-look-design.md`

## Global Constraints

- The phone layout (<1200px) keeps its look and buttons. Only its conductor
  rules change (Task 5).
- The browser's conductor is independent: no call may move a tmux client or
  touch `@claudemux_conducting` / the lobby's standby.
- `s` never sends text to Claude. The web's old `s` = skip is removed.
- Keep every existing send-path safety: episode checks on send/key, the
  undo window, the force-end confirm, draft holding, answered holds, and
  the gone/vanished handling. This is a re-skin plus a key map plus the
  conductor rules, not a rewrite of the send path.
- One static page, inline script, no build step. The CSP
  (`webContentSecurityPolicy`) must not be loosened.
- Commits end with:
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` and
  `Claude-Session: https://claude.ai/code/session_01LdaUrLs3BNYZfozYvpj4zk`.
- Run `gofmt -l cmd/claudemux-head` (must print nothing) and
  `go test ./cmd/claudemux-head/` before every commit.

## Review Focus

1. **A draft in the reply box during conducting.** The conductor must never
   move the view while the composer holds text. Pinned by
   `draft freezes the conductor` (Task 5).
2. **The session in view vanishes** (closed, renamed) while escorting or
   paused. The view must go to the switchboard without sending anything,
   and the conductor must not wedge in escorting on a ghost. Pinned by
   `escortee gone moves on` (Task 4) and `vanished current goes to lobby`
   (Task 5).
3. **An answer whose state publish lags.** After a reply, the session still
   reads `waiting` for a poll or two. The answered hold must count as a
   hand-back, so the view doesn't stall on it or bounce back to it. Pinned
   by `answered hold reads as hand-back` (Task 5).
4. **Keys typed into the reply box or find box.** No view key may fire from
   inside an input except ⌘/Ctrl chords and Esc, which leaves the box.
   Pinned in Task 8's browser check list.
5. **Window resize across 1200px mid-conduct.** The conductor state must
   carry over, because both layouts share one conductor. Pinned in Task 9's
   check list.

---

### Task 1: Row facts on the queue API

**Files:**
- Modify: `cmd/claudemux-head/webremote.go` (`remoteSession` ~l.443-515,
  `toRemoteSession` ~l.540)
- Modify: `cmd/claudemux-head/switchboardtui.go` (`swDetailLine` l.1835)
- Test: `cmd/claudemux-head/webremote_test.go`,
  `cmd/claudemux-head/switchboardtui_test.go`

**Interfaces:**
- Produces (JSON on every `remoteSession`, consumed by Tasks 4-8):
  `priority bool`, `account string,omitempty`, `stay bool`,
  `booting bool`, `since_unix int64` (Since as unix seconds, 0 when unset:
  the conductor's episode key), `depth int`, `tree_prefix string`,
  `detail_prefix string`, `family_group int`, `family_color string`,
  `badge string` + `badge_kind string` (the TUI's right-hand tag:
  `FIRST`/`WAIT`/`CONFIRM`/`SLEEP`/…; kind is one of
  `first|defer|close|sleep`), `detail []remoteDetailPart`.
- Produces (Go): `type swDetailPart struct{ Text, Kind string }` and
  `func swDetailParts(sess swSession, reasonInline bool) []swDetailPart`
  in `switchboardtui.go`. `swDetailLine` becomes a styled join of
  `swDetailParts`, so the terminal and the web cannot drift. Kinds: one per
  style `swDetailLine` uses today (`from`, `closing`, `blocker`, `text`,
  plus any others found there). `remoteDetailPart` is
  `{T string "json:\"t\""; K string "json:\"k\""}`.

- [ ] **Step 1: Write the failing tests**
  - `TestSwDetailLineMatchesParts`: for a table of sessions (orphan with
    `From`, closing `ready`, deferred with blocker, plain topic+summary+
    prompt), `ansi.Strip(swDetailLine(s, false))` equals the plain join of
    `swDetailParts(s, false)` texts with the same separators.
  - `TestRemoteSessionRowFacts`: `toRemoteSession` on a session with
    `Priority: true, Account: "work", Stay: true, State: "Starting",
    Depth: 1, TreePrefix: "└ "` gives `priority`, `account == "work"`,
    `stay`, `booting`, `depth == 1`, `tree_prefix == "└ "`, and
    `since_unix == Since.Unix()`. A priority session's `badge == "FIRST"`,
    `badge_kind == "first"`. A deferred one gives `"WAIT"`/`"defer"`.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'TestSwDetailLineMatchesParts|TestRemoteSessionRowFacts'`.
  Expected: FAIL (undefined `swDetailParts`, missing fields).
- [ ] **Step 3: Implement.** Add `swDetailParts` and rewrite `swDetailLine`
  over it. Add the fields and fill them in `toRemoteSession`. For the
  badge, reuse the functions the TUI row calls (`closingpub.go` close
  badge, `deferpub.go` defer badge, priority, sleep) and refactor them into
  a `(label, kind)` helper if they only return styled strings.
- [ ] **Step 4: Run** the two tests plus the full package. Expected: PASS.
- [ ] **Step 5: Commit** `feat(remote): ship the switchboard's row facts on the queue API`.

### Task 2: Priority, forget-sleeper and restart endpoints; help text fix

**Files:**
- Modify: `cmd/claudemux-head/webremote.go` (route list ~l.398-407)
- Create: `cmd/claudemux-head/remoteheadkeys.go`
- Modify: `cmd/claudemux-head/headhelp.go` (`switchboardShortcuts`)
- Test: `cmd/claudemux-head/remoteheadkeys_test.go`

**Interfaces:**
- Produces (HTTP, consumed by Task 8). All take JSON and reply with the
  existing `remoteError`/`remoteJSON` shapes:
  - `POST /api/remote/priority {name string, on bool}`: writes
    `priorityArgs(swDeferTarget(sess), on)` with the defer writes' deadline.
    Refuses a sleeper (`409`, code `sleeping`) and an unknown name (`404`,
    code `gone`).
  - `POST /api/remote/forget {name string}`: only for a sleeper (`409`,
    code `awake` otherwise). Removes its record with
    `removeSleepRecord(sleepDirFn(), name)`. If the lobby's `sleepers` map
    does not reload from disk on its next poll, route the forget through the
    same path `handleWake` uses to reach the lobby; read `sleepremote.go`
    first.
  - `POST /api/remote/restart {name string, episode string, fresh bool}`:
    the head's `c` then `c` (resume) or `n` (fresh), sent as two
    `send-keys` to `sess.HeadPane` (pattern: `swFleetRestartArgs`).
    Refuses a session with no `HeadPane` (`409`, code `headless`), a
    sleeper, and a stale episode (`409`, code `stale`, as `handleKey` does).
- Produces (help): `switchboardShortcuts` entry `p Toggle preview` becomes
  two entries, `v Toggle preview` and `p First (front of the queue)`.

- [ ] **Step 1: Write the failing tests** (`remoteheadkeys_test.go`, using the
  fake fleet/tmux runner the existing `webremote_test.go` handler tests use):
  - `TestRemotePriorityWritesOption`: `on:true` issues `set-option -t
    <target> @claudemux_priority 1`. `on:false` issues `-u`. A sleeper gets
    409 `sleeping`.
  - `TestRemoteForgetOnlySleepers`: an awake name gets 409 `awake`. A
    sleeper's record file is gone afterwards.
  - `TestRemoteRestartSendsHeadKeys`: `fresh:false` sends `c` then `c` to
    the head pane, `fresh:true` sends `c` then `n`. No head pane gives 409
    `headless`, and a wrong episode gives 409 `stale`.
  - `TestSwitchboardHelpNamesVAndP`: `switchboardShortcuts` contains
    `v Toggle preview` and an entry starting `p First`, and no entry
    `p Toggle preview`.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'TestRemotePriority|TestRemoteForget|TestRemoteRestart|TestSwitchboardHelp'`. Expected: FAIL.
- [ ] **Step 3: Implement** the three handlers in `remoteheadkeys.go`, holding
  `r.writeMu` around the checks as `handleDefer` does, and register them
  with `api(...)`. Fix the help entries.
- [ ] **Step 4: Run** the tests and the full package. Expected: PASS.
- [ ] **Step 5: Commit** `feat(remote): priority, forget and restart endpoints; fix switchboard help`.

### Task 3: Splice a JS file into the page, with a node test harness

**Files:**
- Create: `cmd/claudemux-head/webconductor.js` (stub for now)
- Create: `cmd/claudemux-head/webconductor_test.mjs`
- Create: `cmd/claudemux-head/webconductor_test.go`
- Modify: `cmd/claudemux-head/webremote.go` (the `//go:embed webremote.html` var, l.44)
- Modify: `cmd/claudemux-head/webremote.html` (marker line in the main script)

**Interfaces:**
- Produces: the page contains `/*@@WEBCONDUCTOR@@*/` once, inside the main
  `<script>` before first use. At package init, the served `webRemoteHTML`
  is the embedded raw HTML with that marker replaced by `webconductor.js`
  (both `//go:embed`). `webconductor.js` defines
  `const WebConductor = (() => { …; return {…}; })();` and ends with
  `if (typeof module !== 'undefined') module.exports = WebConductor;`.
- Produces: `TestWebConductorJS` runs
  `node --test cmd/claudemux-head/webconductor_test.mjs`. It calls
  `t.Skip` when `exec.LookPath("node")` fails, and fails with node's output
  otherwise.

- [ ] **Step 1: Write the failing tests**
  - `TestWebRemoteHTMLHasConductor`: the served `webRemoteHTML` contains
    `const WebConductor` and does not contain `@@WEBCONDUCTOR@@`.
  - `webconductor_test.mjs`: one test, `exports a create function`:
    `typeof require('./webconductor.js').create === 'function'` (load it
    with `createRequire`).
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'TestWebRemoteHTMLHasConductor|TestWebConductorJS'`. Expected: FAIL.
- [ ] **Step 3: Implement** the splice and a stub `create()` returning `{}`.
- [ ] **Step 4: Run** the tests. Expected: PASS. Open `/remote` against a live
  lobby: the console shows no errors.
- [ ] **Step 5: Commit** `build(remote): splice webconductor.js into the page with node tests`.

### Task 4: Port the lobby's conductor to `webconductor.js`

**Files:**
- Modify: `cmd/claudemux-head/webconductor.js`
- Modify: `cmd/claudemux-head/webconductor_test.mjs`

**Interfaces:**
- Consumes: the Task 1 fields (`waiting`, `deferred`, `booting`, `stay`,
  `since_unix`) and the queue API's `queue` (already in the lobby's order).
- Produces:
  - `WebConductor.LOBBY`: the sentinel string `'\u0000lobby'` for "the
    switchboard view".
  - `WebConductor.SNOOZE_TTL_MS = 600000` (= `swSnoozeTTL`).
  - `WebConductor.create() -> c`: `{phase:'parked'|'escorting'|'paused',
    escortee:'', snoozed: Map<name,{since,at}>, pausedCur:'',
    pausedCurWaiting:false, pausedHandedBack:false,
    pausedCurDeferred:false}`.
  - `WebConductor.step(c, snap, view, nowMs) -> string|null`: mutates `c`
    and returns the view to show (a session name or `LOBBY`), or `null` for
    "stay". `snap = {sessions:[{name, waiting, deferred, booting, stay,
    since_unix}], queue:[name…]}`. `view` is what the page shows now.
  - `WebConductor.queue(c, snap, nowMs) -> [name…]`: `snap.queue` minus
    snoozed episodes (same `since` and younger than the TTL), with
    `releaseSnoozes` applied.
  - `WebConductor.statusLine(c, snap, nowMs) -> string`: the same strings
    as `conductor.statusLine` (`conducting · N waiting · N snoozed · N
    closing · N deferred`, `escorting → X · …`, `paused — you navigated
    away; finish there or return here to resume`, `holding — only session
    in the fleet`, `staying on X (#stay) · …`). Count `closing`/`deferred`
    from `snap.sessions` as Go does: `closing` non-empty; deferred and
    (`waiting` or `sleeping`).

Port `step`, `pruneSnoozes`, `releaseSnoozes`, `soleSession`, `stayingIn`,
`holdingSole` and the paused observation branch by branch from
`swconductor.go` l.105-457. `resolveClient` and `clientChanged` have no
browser counterpart: there is always exactly one "client", the page. The
lobby's `cur` is `view`, `s.Lobby` is `LOBBY`, and "issue switch-client to
T" is "return T".

- [ ] **Step 1: Write the failing tests** (`webconductor_test.mjs`). Each one
  mirrors a Go case in `swconductor_test.go` where one exists; find it and
  use the same scenario.
  - `parked dispatches the queue head`: parked, view LOBBY, queue [a,b]
    gives `'a'`, phase `escorting`.
  - `hand-back moves on`: escorting a, a stops waiting, queue [b], view a:
    gives `'b'`.
  - `walk-away snoozes`: escorting a (waiting), view LOBBY gives `null`,
    phase parked, a snoozed. The next step, with queue [a,b], gives `'b'`.
  - `esc skip with nothing else waiting releases`: as above with queue [a]
    only. The second step gives `'a'` (releaseSnoozes).
  - `defer here moves on`: escorting a, a becomes deferred gives the next
    session or LOBBY.
  - `sole session holds`: one session a, escorting a, a stops waiting:
    gives `null`, and `statusLine` starts `holding`.
  - `starting holds`: escorting a, a `booting` gives `null`.
  - `stay holds`: escorting a, a `stay` and not waiting gives `null`.
  - `manual open then hand-back resumes`: paused on a (view a, a waiting).
    The next tick, a not waiting, queue [b]: gives `'b'`.
  - `manual open of busy session never latches`: paused on busy a, a stays
    busy, b waits: gives `null`.
  - `fresh defer while paused moves on`: paused on a (not deferred), then
    deferred: gives the queue head or LOBBY.
  - `walked into deferred session stays`: paused on an already-deferred a:
    gives `null` across ticks.
  - `escortee gone moves on`: escorting a, a absent from sessions: gives
    the queue head or LOBBY.
  - `snooze expires`: a snooze older than `SNOOZE_TTL_MS` no longer filters.
  - `new episode unsnoozes`: a changed `since_unix` re-queues a.
- [ ] **Step 2: Run** `node --test cmd/claudemux-head/webconductor_test.mjs`. Expected: FAIL.
- [ ] **Step 3: Implement** the port.
- [ ] **Step 4: Run** the node tests and `go test ./cmd/claudemux-head/ -run TestWebConductorJS`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(remote): port the lobby conductor to the browser`.

### Task 5: Drive the page (both layouts) with `WebConductor`

**Files:**
- Modify: `cmd/claudemux-head/webremote.html` (`pickCurrent` ~l.705-740 and
  its callers, the `S` state ~l.595, `#conductBtn` ~l.1083 and l.2855,
  `sessionVanished`, the Skip and Back-to-queue buttons)
- Modify: `cmd/claudemux-head/webconductor_test.mjs`

**Interfaces:**
- Consumes: Task 4's `WebConductor`.
- Produces (page state, used by Tasks 6-8):
  - `S.view`: a session name or `WebConductor.LOBBY`. It replaces
    `S.current` as "what is shown". Keep `S.current` as the derived name
    (`null` on LOBBY) so the send path is unchanged.
  - `S.cond = WebConductor.create()` and `S.conduct` (true = CONDUCTING,
    false = standby; the default stays true).
  - `goView(v)`: the one way any user action changes the view. Clicks, `enter`,
    `j/k`, `esc`, `p` (parent), Back to queue and Skip all call it. It
    never calls `step`.
  - `conductTick()`: called after each queue poll. It returns at once when
    `!S.conduct` or when the composer holds a draft. Otherwise it builds
    `snap` from `S.sessions`/`S.queue`, with `waiting` forced false for
    any session whose answered hold is live (`answeredHeld`), runs
    `step(S.cond, snap, S.view, Date.now())`, and applies a non-null result
    with `goView` (marked as conductor-driven, so no toast).
- Remove: `S.pinned`, `S.skipped`, `isHeld`'s skip half, and `pickCurrent`.
  The answered hold stays. `S.awaitNew` now ends by calling `goView(name)`
  (a manual open).
- Phone: Skip and Back to queue both become `goView(LOBBY)`. On the phone,
  LOBBY is the existing empty/"all caught up" state; when sessions wait the
  conductor takes the view straight on.

- [ ] **Step 1: Write the failing tests.** These are pure helpers, so put them
  in `webconductor.js` and test them in node:
  - `WebConductor.snapFor(sessions, queue, answeredHeld) -> snap`.
    Test `answered hold reads as hand-back`: a waiting session in the
    answered set comes out `waiting:false` and leaves the queue.
  - `WebConductor.shouldTick({conduct, draft}) -> bool`.
    Test `draft freezes the conductor`: `{conduct:true, draft:'x'}` gives
    false, `{conduct:true, draft:'  '}` gives true, and
    `{conduct:false, draft:''}` gives false.
- [ ] **Step 2: Run** the node tests. Expected: FAIL.
- [ ] **Step 3: Implement** the helpers, then rewire the page as above.
  `sessionVanished` on the shown session now does `goView(LOBBY)` and keeps
  its draft/nothing-sent toasts. Test `vanished current goes to lobby`: add
  a node test for a small pure `WebConductor.afterVanish(view, name) ->
  view` helper (LOBBY when `name === view`, else `view`), and call it from
  `sessionVanished`.
- [ ] **Step 4: Run** the node and Go tests. Then, against a live lobby on a
  phone-width window (≤430px) and a wide one: answer a waiting session and
  the next one comes up; Skip goes to the next one; with one waiting
  session, Skip comes back to it; deferring the shown session moves on;
  half-typing a reply freezes the view.
- [ ] **Step 5: Commit** `feat(remote): conduct with the lobby's rules in both layouts`.

### Task 6: Wide switchboard view, styled like the terminal

**Files:**
- Modify: `cmd/claudemux-head/webremote.html` (wide `@media (min-width:
  1200px)` block ~l.397-475, the sidebar render ~l.1955-2060, the header
  markup ~l.480-500)

**Interfaces:**
- Consumes: the Task 1 fields, `S.view`, `S.conduct`,
  `WebConductor.statusLine`.
- Produces: `renderSwitchboard()`, drawn when `WIDE.matches && S.view ===
  LOBBY`. `S.sel` (the selected row's name) is what Task 8's keys act on.
  `S.previewOn` (default true) shows or hides the preview box.

What it draws, top to bottom, all monospace on a dark background, using
the TUI's colors (read the lipgloss styles in `switchboardtui.go` ~l.180-330
and copy the hex values into CSS custom properties `--sw-*`):
1. The title `claudemux switchboard`, then the mode badge: `CONDUCTING`
   (green) or `STANDBY` (orange), as `swModeBadge`.
2. One meter row per account from `budget`/`accounts`: name, `5h`, bar,
   `N%→time`, `burn`, burn bar, `N%/h`, `wk`, bar, `N%→day`. Use the same
   fields the current header meters use.
3. The session rows in API order. Line 1 is `tree_prefix`, emoji, name,
   `#PR` + check glyph, account, topic (bold), state emoji + state, elapsed
   since `since`, the context bar + `%`, model (dim), and the badge. Line 2
   is `detail_prefix` + the `detail` parts, each coloured by its `k`. The
   left family bar uses `family_color`. Divider rules
   (`— closing ———`, `— deferred ———`) go where `family_group` changes, as
   `swDividerAt`. The selected row is highlighted as in the TUI. Clicking a
   row selects it, and a double-click opens it (`goView`).
4. The preview box (when `S.previewOn`): a bordered box titled with the
   selected session's name, showing its screen. It reuses the session
   endpoint polling and screen rendering the current wide screen panel
   uses, at that panel's cadence.
5. The status line: `WebConductor.statusLine(...)` in standby/green tint,
   or `standby · N waiting — space to conduct` when `!S.conduct`.
6. The key footer: `? keys · space conduct/standby · j/k select · enter
   jump · esc back · v preview · n new · d defer · D blocker · p first ·
   / find · s sleep · R reload`.

The old card sidebar and `#conductBtn` are hidden in wide mode. The header
`+`/Conduct buttons are replaced by the footer keys; keep the clickable `?`.

- [ ] **Step 1: Write the failing test.** `TestWebRemoteWideHasSwitchboard`
  (Go, string checks on `webRemoteHTML`): it contains `renderSwitchboard`,
  `claudemux switchboard`, and the exact footer string above.
- [ ] **Step 2: Run** it. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the Go tests. Run the demo fleet (`scripts/demo`; see
  commit 6044ee3) and open `/remote` at 1440×900. Compare it side by side
  with `docs/screenshots/lobby.png`: same rows, order, dividers, badges
  and tints.
- [ ] **Step 5: Commit** `feat(remote): terminal-style switchboard view on wide screens`.

### Task 7: Wide session view, styled like a session head

**Files:**
- Modify: `cmd/claudemux-head/webremote.html` (the wide session panel: the
  `.sess-*` card, screen, suggestions, quick replies, context excerpt,
  action row, composer)

**Interfaces:**
- Consumes: `S.view` (a name), the session endpoint's data, Task 1 fields.
- Produces: `renderSessionView()`, drawn when `WIDE.matches && S.view !==
  LOBBY`. It keeps every existing element ID the send path and the Task 8
  keys use (`input`, `deferBtn`, `sleepBtn`, `escBtn`, the `.opt[data-key]`
  options, the suggestion `[data-key]` buttons).

Layout, top to bottom, in the same monospace dark style:
1. A head line like the session head (`tui.go`'s View): state + elapsed,
   `← parent` when `parent`, `#PR` + checks, branch if the API has it
   (omit if not), context bar + %, model, account, then the topic · summary
   line.
2. The context excerpt block (2026-12-04 design), if present.
3. The live screen as the main body.
4. The dialog options (`1–9`), suggestion buttons numbered for `1–9` after
   the options, and quick replies.
5. The composer. The action row (Defer, Sleep, /done, Force end) stays as
   clickable buttons, restyled as terminal key chips (`d defer`, `s sleep`,
   `x wrap up`, `X close`).
6. A footer: `? keys · space conduct/standby · esc skip · tab reply · 1-9
   choose · j/k next/prev · d defer · D blocker · s sleep · p parent ·
   x wrap up · X close · c restart`.

- [ ] **Step 1: Write the failing test.** `TestWebRemoteWideHasSessionView`:
  `webRemoteHTML` contains `renderSessionView` and the exact footer string
  above.
- [ ] **Step 2: Run** it. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the Go tests. On the demo fleet at 1440×900, open a
  waiting session with a permission dialog and one Idle session with
  suggestions. Both read like the lobby's preview box plus buttons, and a
  reply sends.
- [ ] **Step 5: Commit** `feat(remote): terminal-style session view on wide screens`.

### Task 7b: The train arrival card for conductor moves

**Files:**
- Modify: `cmd/claudemux-head/webremote.html`
- Modify: `cmd/claudemux-head/webconductor.js`, `cmd/claudemux-head/webconductor_test.mjs`
- Test: `cmd/claudemux-head/webremote_test.go`

**Interfaces:**
- Consumes: Task 5's conductor-driven `goView` (it already knows a move
  came from `conductTick`), Task 1 fields (`color`, `topic`, `model`,
  `context_pct`).
- Produces: `WebConductor.wantsBanner(target) -> bool` (true for a
  session name, false for `LOBBY` or empty, as `swWantsBanner`).
  `showArrival(session)` in the page, and the constant `ARRIVAL_HOLD_MS =
  2000` (= `swBannerHold`).

The card: a centered overlay in the terminal style. The locomotive lines
are exactly `swBannerTrain` from `banner.go`, with the first three (smoke)
lines faint. Under them come the caption lines as `renderBannerCard` draws
them: `▌ <topic>` (gutter and bold topic in the project colour, default
`#00afff` for 256-colour 39), then `<name> · escorted by claudemux` (name
in the project colour, suffix faint), then `model · N% context` (faint,
each part dropped when unknown). It shows only on conductor-driven arrivals
where `wantsBanner(target)`, and hides after `ARRIVAL_HOLD_MS` or on the
first keydown, pointerdown or touch. That first keydown is captured, with
`preventDefault` and `stopPropagation`, so it does not reach `onShortcut` or
the composer. A new arrival replaces a card that is still showing. The
session view's head line shows `CONDUCTING → <name>` (green, like the mode
badge) while `S.conduct` is on and the view was conductor-driven. It shows
nothing after a manual open.

- [ ] **Step 1: Write the failing tests**
  - node `wantsBanner`: `wantsBanner('a') === true`,
    `wantsBanner(LOBBY) === false`, `wantsBanner('') === false`.
  - Go `TestWebRemoteArrivalCardUsesBannerTrain`: every line of
    `swBannerTrain`, HTML-escaped, appears in `webRemoteHTML`, along with
    `escorted by claudemux` and `ARRIVAL_HOLD_MS = 2000`. This keeps the art
    from drifting from the terminal's.
- [ ] **Step 2: Run** both. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the tests. Then, on the demo fleet, wide and phone width:
  answering a session shows the card for the next one, and pressing `1`
  while the card is up only dismisses it. A manual `enter` shows no card,
  and the head-line badge appears only after a conductor move.
- [ ] **Step 5: Commit** `feat(remote): the train announces every conductor move`.

### Task 8: The terminal's keys, one map per view, and the help overlay

**Files:**
- Modify: `cmd/claudemux-head/webremote.html` (`onShortcut` ~l.2945-3014,
  `HELP` ~l.2908, the sidebar filter ~l.2876-2906)

**Interfaces:**
- Consumes: `goView`, `S.sel`, `S.previewOn`, `S.conduct`, the Task 2
  endpoints, the existing buttons (whose handlers keep the undo/confirm
  paths).
- Produces: `SWITCHBOARD_KEYS` and `SESSION_KEYS`, each a list of `[keys[],
  what, fn]`. `onShortcut` dispatches through the one for the current
  view, and `showHelp()` renders the one for the current view.

Switchboard view (`S.view === LOBBY`):
`space` toggles `S.conduct` (turning it on runs `conductTick()` at once) ·
`j`/`↓` and `k`/`↑` move `S.sel` · `enter` opens `S.sel` (on a sleeper:
wake first via the existing wake path, then `goView` once it is listed) ·
`esc` goes to the last session shown (`S.lastView`), if it still exists ·
`v` toggles `S.previewOn` · `p` toggles FIRST on `S.sel` (`POST priority`,
flipping the row at once as the lobby does) · `/` focuses find (rename the
sidebar filter to a find bar over the rows: name or `#PR`, Enter opens the
first match, Esc clears) · `n` opens the New sheet · `N` opens it on the
account list · `d` defers/undefers `S.sel` with the existing prompts · `D`
edits the blocker · `s`: sleep `S.sel`, or on a sleeper wake + undefer
(`undeferSleeper`) · `S`: sleep with a blocker, or on a sleeper
`editSleeperBlocker` · `X` twice within 3s forgets a sleeper
(`POST forget`; the first press toasts `X again to forget <name>`) · `?`
shows help · `R` reloads the page.

Session view: `space` toggles conduct, as above · `esc` dismisses an
open dialog if there is one (existing `escBtn` rule), otherwise
`goView(LOBBY)` (the conductor reads this as a walk-away: skip) · `tab`
focuses the reply box (Esc inside it blurs) · `1–9` choose, as today ·
`j`/`k` open the next/previous row in switchboard order · `d`/`D` as the
Defer button / blocker edit · `s`/`S` sleep / sleep with a blocker (on a
sleeper: undefer / edit blocker) · `p` opens the `parent` if any · `x`:
when `endMode(s) === 'end'`, the End path; otherwise the `/done` button · `X`
twice within 3s takes the Force end path (it keeps its confirm) · `c`
opens an inline prompt in the head line, `c resume · n fresh · esc
cancel`, then `POST restart` · `?` help · `o` opens the PR (kept from
today).

The ⌘F/⌘K and ⌘N chords keep working. No view key fires while focus is in
an input, textarea or contenteditable, except Esc.

- [ ] **Step 1: Write the failing test.** `TestWebRemoteKeyMapsMirrorTerminal`
  (Go, string checks): `webRemoteHTML` defines `SWITCHBOARD_KEYS` and
  `SESSION_KEYS`. Every key letter in the Task 6 and Task 7 footers
  appears in the matching map. The old `'Skip to the next waiting session'`
  help text is gone.
- [ ] **Step 2: Run** it. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Browser check** on the demo fleet, wide. Press each key in
  both views and confirm it matches the lobby. Also check that typing
  `s`, `d`, `j` and space in the reply box and in the find box only types,
  and that Esc leaves the box.
- [ ] **Step 5: Commit** `feat(remote): the switchboard's keys in the browser`.

### Task 9: End-to-end check, screenshot, README

**Files:**
- Modify: `docs/screenshots/remote-desktop.png`
- Modify: `README.md` (the "Answer from your phone" paragraph)

- [ ] **Step 1:** Install from this worktree (`go install ./cmd/claudemux-head`;
  binwatch restarts the lobby) and open `/remote` on the real fleet. Walk a
  full conduct cycle: it lands on the oldest waiter; answering moves on; esc
  skips; space switches to standby (the view stays, the badge says STANDBY);
  space again resumes; nothing waiting shows the switchboard.
- [ ] **Step 2:** Mid-conduct, resize the window across 1200px both ways. The
  session in view, the CONDUCTING state and any snoozes carry over.
- [ ] **Step 3:** Check that the iTerm lobby never moved during steps 1-2
  and its badge never changed.
- [ ] **Step 4:** Refresh `remote-desktop.png` with the scripted demo fleet
  (1440×900 or the size of the existing shot), and update the README
  sentence to say the desktop remote is the switchboard in a browser with
  the same keys.
- [ ] **Step 5: Commit** `docs: desktop remote screenshot and README for the terminal-style view`.
