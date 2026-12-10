# Sleep (a defer that shuts the session down) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `s` sleeps a session: it is deferred, its record goes to disk, and its tmux session is killed. Going to it (lobby enter, `s`, a linked blocker finishing, the phone remote) wakes it on the same conversation.

**Architecture:** A sleeping session is a JSON file in `~/.claude/claudemux/sleeping/`. The lobby merges these files into its snapshot as deferred rows with `Sleeping: true`, so the conductor, the grouping and the web fleet treat them like deferred rows without further change. Waking reuses reboot restore's relaunch (`restoreArgs`), then puts the defer back. The lobby owns waking and the watch on a sleeper's linked blocker, and the phone remote reaches it through `p.Send`, the way the glasses' defer already does.

**Tech Stack:** Go (bubbletea, lipgloss), tmux, plain HTML/JS for the web pages.

**Spec:** `docs/superpowers/specs/2026-12-09-sleep-deferred-sessions-design.md`

All code is in `cmd/claudemux-head/`. Run the tests with `go test ./cmd/claudemux-head/ -run <Name>`, and the full suite with `go test ./...`.

## Global Constraints

- Sleep is allowed only when the published state is exactly `Idle`. Otherwise the note is `busy: let it finish, or d it`, or `still starting` when the state is `Starting`.
- Sleep records live in `~/.claude/claudemux/sleeping/<safe-name>.json`. Name them with `sessionRecordFile`, and write them atomically with a temp file plus rename. JSON keys may be added, never renamed.
- The badge text is ` SLEEP `, in `swBadgeDeferStyle`. The row's state column reads `asleep <formatDuration(age)>`.
- Keys: the head's summary refresh moves from `s` to `u`. `s`/`S` mean sleep in the lobby and in the head. `s` inside the reboot-restore strip still means "select".
- A woken session comes back deferred, with the same mark value (`1` or `wait`), the same reason and, when the blocker is live, the same link.
- The pending-wake note times out after `2*time.Minute` with `undeferNotSent`.
- The sleep record is deleted only after a relaunch succeeds.
- Web limits: a reason or note may be at most `remoteDeferReasonMaxRunes` and may contain no control runes. A busy session gets 409 with code `busy`, a launcher failure 502 with code `launch`, and an unknown name 404 with code `gone`.
- Copy the comment style already used in this package: the comments explain why.

## Review Focus

1. **A sleeper's name reused by a live session.** The record stays hidden, the status line says `<name>: asleep under a name now in use`, and waking it is refused. Task 3 tests this.
2. **The kill failed after the record was written.** The live session and the record both exist with the same session id. The lobby shows one row and deletes the record. Task 3 tests this.
3. **A waiter linked to a blocker that went to sleep.** It must not clear its defer or nudge itself. When the blocker wakes, the waiter is relinked to the blocker's new creation stamp. Tasks 4 and 5 test this.
4. **`s`-wake with a note while the woken session is still `Starting`.** The note waits. It is typed once, into an empty prompt, and the defer clears only after that. Task 5 tests this.
5. **The lobby restarts while a sleeper's blocker is working.** The seen flag is persisted in the record, so a blocker that stops later still wakes the sleeper. Task 6 tests this.

---

### Task 1: Sleep records on disk

**Files:**
- Create: `sleeprecord.go`, `sleeprecord_test.go`
- Modify: `lostsessions.go` (`selectLost` exclusion), `swrestore.go` (pass the sleeping names), `lostsessions_test.go`

**Interfaces:**
- Produces:
  - `type sleepRecord struct { sessionRecord; SleptAt int64 "slept_at"; Created int64 "created"; DeferOnCreated string "defer_on_created,omitempty"; DeferOnSeen bool "defer_on_seen,omitempty"; Color, Emoji, Model, Summary string (omitempty); Context int "context" }`. The embedded `sessionRecord` keeps its own JSON keys inline.
  - `func sleepRecordDir() string` returns `~/.claude/claudemux/sleeping`, or `""` when there is no home directory.
  - `func writeSleepRecord(dir string, r sleepRecord) error`
  - `func readSleepRecords(dir string) []sleepRecord` skips files it cannot parse and records with no name or id.
  - `func removeSleepRecord(dir, name string)`
  - `func sleepingNames(recs []sleepRecord) map[string]bool`
  - `func sleepRefusal(state string) string` returns `""` only for `"Idle"`.
  - `selectLost(recs, cutoff, liveNames, liveIDs, sleeping map[string]bool)` gains the last parameter. A lost record whose name is in `sleeping` is archived with its cluster and never offered.

- [ ] **Step 1: Write the failing tests:** `TestSleepRecordRoundTrip`, `TestReadSleepRecordsSkipsJunk`, `TestSleepRefusal`, `TestSelectLostSkipsSleeping`.
  - The round trip writes into a temp dir and reads the record back unchanged, including `DeferOnCreated: "1733700000"` and `DeferOnSeen: true`.
  - `sleepRefusal`: `"Idle"` gives `""`; `"Starting"` gives `"still starting"`; `"Thinking"`, `"Awaiting"`, `"Asking"`, `"Background:2"`, `"Unsure:1"` and `"Blocked:account"` each give `"busy: let it finish, or d it"`.
  - In `TestSelectLostSkipsSleeping`, a lost record named `a` with `sleeping={"a":true}` is not in `lost`, but its path is in `cluster`.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'SleepRecord|SleepRefusal|SelectLostSkipsSleeping'`. Expected: FAIL to compile.
- [ ] **Step 3: Implement** these in `sleeprecord.go`, reusing `sessionRecordFile` and the temp-file-plus-rename pattern. Update `selectLost` and its callers. `swRestoreScanCmd` passes `sleepingNames(readSleepRecords(sleepRecordDir()))`, and the existing tests pass `nil`.
- [ ] **Step 4: Run** the same command, then `go test ./cmd/claudemux-head/`. Expected: PASS.
- [ ] **Step 5: Commit** with the message `feat(sleep): sleep records on disk; restore skips sleepers`.

### Task 2: Putting a session to sleep (shared action and the head's keys)

**Files:**
- Create: `sleepaction.go`, `sleepaction_test.go`
- Modify: `tui.go` (keys `s`/`S`/`u`, the prompt), `headhelp.go`, `tui_test.go`

**Interfaces:**
- Consumes: Task 1's record API, `sleepRefusal`; the existing `killSessionCmd(pane)`, `readPaneRecord(paneMapDir(), pane)`, `removeSessionRecord`, `deferSubmit(input, self, rows) (reason string, link deferLink)`.
- Produces:
  - `func sleepRecordFor(hb sessionRecord, sess swSession, paneSessionID string, reason string, link deferLink, wait bool, now time.Time) sleepRecord`. It copies the heartbeat. `paneSessionID` wins over `hb.SessionID` when it is non-empty. It sets `Deferred=true`, `DeferWait=wait`, `DeferReason=sanitizeDeferReason(reason)`, `DeferOn=link.On`, `DeferOnCreated=link.Created`, `Created=sess.Created`, and the display fields from `sess`. `SessionName` is `sess.Name`.
  - `func sleepCmd(rec sleepRecord, pane string) tea.Cmd`. It writes the record, then removes the heartbeat record, then runs `killSessionCmd(pane)()`. On a write error it returns `sleepFailedMsg{name, err}` and kills nothing. On success it returns `sleptMsg{name}`, which is only seen when the caller survives the kill, i.e. the lobby.
  - `func sleepSessionCmd(sess swSession, reason string, link deferLink, wait bool) tea.Cmd` is the lobby's and the phone's entry point. It reads the heartbeat with `readSessionRecords`, matching by `SessionName`, and the pane map for `sess.ClaudePane`. It returns `sleepFailedMsg` when no heartbeat with a session id exists: `no session record yet, try again in 30s`.
  - In the head, `s` opens the blocker prompt in sleep mode (`m.deferSleeping = true`), with the same Tab completion as `d`. Enter runs the `sleepRefusal(statePublishValue(m.state))` gate. On refusal the prompt stays open and the chip shows the note. Otherwise it builds the record from the head's own model and runs `sleepCmd(rec, m.selfPane)`. `S` is `s` pre-filled from `m.deferMark.Reason`, keeping a `wait` mark when one is set. `u` takes the old `s` body (the summary refresh). The prompt text is `deferPromptText` with the label `◆ sleep: ` in place of `◆ blocker: `: add a `label` parameter, or a `sleepPromptText` wrapper.
- [ ] **Step 1: Write the failing tests.**
  - `TestSleepRecordForPrefersPaneID`: the pane id `"new"` beats the heartbeat's `"old"`.
  - `TestSleepRecordForCarriesLink`.
  - `TestSleepCmdWriteFailureKillsNothing`: give `sleepCmd` an unwritable dir. To make that testable, use a package variable `sleepKill = killSessionCmd`, swapped in tests, and assert it is not called.
  - In `tui_test.go`: `TestHeadUKeyRefreshesSummary`, the old `s` test retargeted to `u`; `TestHeadSOpensSleepPrompt`; `TestHeadSleepRefusedWhenBusy`, where the state is `Thinking` and enter leaves the prompt open with the busy note; `TestHeadCapitalSPrefillsBlocker`.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'SleepRecordFor|SleepCmd|HeadUKey|HeadSOpens|HeadSleep|HeadCapitalS'`. Expected: FAIL.
- [ ] **Step 3: Implement** this. Update `headhelp.go`: replace `"s Refresh summary"` with `"u Refresh summary"`, and add `"s Sleep (defer + shut down)"` and `"S Sleep, edit blocker"`. Also update the README's head key table wherever `s` is listed: `grep -n '`s`' README.md`.
- [ ] **Step 4: Run** the tests. Expected: PASS. Then run the whole package.
- [ ] **Step 5: Commit** with the message `feat(sleep): s/S sleep from the head; summary refresh moves to u`.

### Task 3: Sleepers as lobby rows

**Files:**
- Modify: `switchboard.go` (`swSession.Sleeping`, `SleptAt`), `switchboardtui.go` (poll reads the dir, row render, preview, status line), `deferpub.go` (`swDeferBadgeText`)
- Create: `sleeprows.go`, `sleeprows_test.go`

**Interfaces:**
- Consumes: Task 1.
- Produces:
  - `swSession` gains `Sleeping bool` and `SleptAt int64`.
  - `func sleeperSession(r sleepRecord) swSession` sets `Name`, `Deferred=true`, `DeferWait`, `DeferReason`, `Topic`, `Summary`, `Model`, `Color`, `Emoji`, `Context`, `Account`, `Created`, `Parent`, `Project=projectOfPath(r.LaunchDir)`, `Sleeping=true` and `SleptAt`. `State` is `""`, and `ClaudePane`/`HeadPane` are `""`.
  - `func mergeSleepers(snap swSnapshot, recs []sleepRecord, liveIDs map[string]string) (out swSnapshot, stale []string, collisions []string)`. `liveIDs` maps a live session name to its claude session id, from the pane map. A record whose name is live and whose id matches goes into `stale`, for the caller to delete. One whose name is live with a different or unknown id goes into `collisions` and is hidden. The rest are appended, then `swArrangeFamilies` runs again over the result.
  - `swSnapshotMsg` gains `sleepers []sleepRecord`. `swPollCmd` reads them and the pane-map ids alongside its tmux calls. Update merges them, deletes the stale ones with `removeSleepRecord`, and keeps `m.sleepCollisions []string` for the status line.
  - `swDeferBadgeText(wait bool)` becomes `swDeferBadgeText(sess swSession)`: ` SLEEP ` when `Sleeping`, ` WAIT ` when `DeferWait`, else ` DEFER `. The reserve still measures the widest of the three (` SLEEP ` and ` DEFER ` are equally wide).
  - On a sleeping row, the state column shows `asleep <age>`, and the preview box shows the summary and the blocker in place of a capture: `previewCmd` returns nil for an empty `ClaudePane`, and View renders the text.
- [ ] **Step 1: Write the failing tests.**
  - `TestSleeperSessionIsDeferred`: `swGroupOf` gives `swGroupDeferred`, and `waitingQueue` excludes it.
  - `TestMergeSleepersStale`.
  - `TestMergeSleepersCollision`: hidden, and named in `collisions`.
  - `TestMergeSleepersAppendsAndArranges`: a sleeper that is the child of a live parent is drawn under it.
  - `TestDeferBadgeSleep`.
  - `TestSleepingRowStateText`: `asleep 3h`, via the row-render helper the existing row tests call.
  - `TestStatusLineNamesCollision`: `x: asleep under a name now in use`.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'Sleeper|MergeSleepers|DeferBadgeSleep|SleepingRow|NamesCollision'`. Expected: FAIL.
- [ ] **Step 3: Implement** this. Every place that uses `sess.ClaudePane`/`HeadPane` for a row action must treat `Sleeping` explicitly. Audit `grep -n 'ClaudePane\|HeadPane\|swDeferTarget' switchboardtui.go swconductor.go webfleet.go`: fleet restart skips sleepers, and `p` priority is a no-op on a sleeper.
- [ ] **Step 4: Run** the tests, then the package. Expected: PASS.
- [ ] **Step 5: Commit** with the message `feat(sleep): sleeping sessions show in the lobby as SLEEP rows`.

### Task 4: Waiters hold on a sleeping blocker

**Files:**
- Modify: `deferwatch.go` (`judgeBlocker`), the head's poll that calls it (`grep -n judgeBlocker tui.go`), `deferwatch_test.go`

**Interfaces:**
- Consumes: Task 1.
- Produces:
  - `type sleepingSet map[string]string` maps a sleeper's name to its `Created`, formatted as a decimal string. Build it with `func sleepingSetOf(recs []sleepRecord) sleepingSet`.
  - `judgeBlocker(link deferLink, seen bool, rows []fleetRow, rowsOK bool, asleep sleepingSet) blockerVerdict`. When `asleep[link.On] == link.Created`, it returns `blockerHold` before the row scan. The head reads `readSleepRecords(sleepRecordDir())` in the same poll command that reads the fleet. That is a cheap directory read.
- [ ] **Step 1: Write the failing tests.**
  - `TestJudgeBlockerHoldsForSleeper`: no live row, a matching sleeping set, verdict `blockerHold`.
  - `TestJudgeBlockerSleeperStampMismatchIsGone`: the name sleeps under a different stamp, verdict `blockerGone`.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run JudgeBlocker`. Expected: FAIL.
- [ ] **Step 3: Implement** this, and update every caller. Existing tests pass `nil`.
- [ ] **Step 4: Run** the package. Expected: PASS.
- [ ] **Step 5: Commit** with the message `feat(sleep): a sleeping blocker holds its waiters`.

### Task 5: Waking and the lobby's keys

**Files:**
- Create: `sleepwake.go`, `sleepwake_test.go`
- Modify: `switchboardtui.go` (keys `s`/`S`/enter, the prompt's sleep and wake modes, `pendingWake`, help), `headhelp.go` (the lobby's help line), `switchboardtui_test.go`

**Interfaces:**
- Consumes: Tasks 1–3; `restoreArgs(lostSession{Rec: r.sessionRecord}, cfg, dirExists)`, `deferLinkedArgs`, `undeferCmd`, `undeferBlocked`, `undeferMessage`, `deferNudgeText`, `swSwitchCmd`, `swLastLine`.
- Produces:
  - `type wakeThen int` with the values `wakeSwitch`, `wakeUndefer` and `wakeNudge`.
  - `func wakeCmd(r sleepRecord, cfg ClaudeConfig, then wakeThen, note string) tea.Cmd`. It relaunches with `claudemux` and `restoreArgs`, with the same 30 s timeout as `swRestoreOneCmd`. It reads `#{session_created}` for the woken session and the live fleet in one `list-sessions`. It sets the mark with `deferLinkedArgs(name+":", value, reason, link)`, where the link is `deferLink{On: r.DeferOn, Created: r.DeferOnCreated}` only when that blocker is live with that stamp, and is empty otherwise. It runs `wakeRelinkArgs`, then `removeSleepRecord`, and returns `swWokeMsg{name, then, note, err}`. On a launch error the record is left alone and `err` is the launcher's last stderr line.
  - `func wakeRelinkArgs(name, oldCreated, newCreated string, rows []fleetRow, links map[string]deferLink) [][]string`. For each live row whose link is `{name, oldCreated}`, it emits a `set-option … deferOnCreatedOption newCreated ; set-option -u deferOnSeenOption` argv. `links` comes from the same listing, with `deferMarkFormat` fields added to it. Sleep records linked to `{name, oldCreated}` are rewritten in Go: `DeferOnCreated=newCreated`, `DeferOnSeen=false`.
  - `swModel.pendingWake map[string]pendingWake{note, blocker string, nudge bool, since time.Time}`. On `swWokeMsg` with `wakeUndefer`/`wakeNudge`, the lobby stores the note. On each `swSnapshotMsg`, it fires `undeferCmd(target, sess.ClaudePane, name, msg)` once for each pending session that is present and has an empty `undeferBlocked`, then deletes the entry. An entry older than `2*time.Minute` is dropped with `undeferNotSent` on the status line. For `wakeSwitch` it runs `swSwitchCmd(m.cond.client, name, nil)`.
  - Lobby keys:
    - `s` on an awake row: the blocker prompt in sleep mode. Enter checks the gate against `sess.State` and refuses with the note on the status line, keeping the prompt open. Otherwise it runs `sleepSessionCmd`.
    - `S` on an awake row: the same, pre-filled from `DeferReason`, keeping `DeferWait`.
    - `s` on a sleeping row: the unblocked prompt. Enter with text runs `wakeCmd(rec, m.claude, wakeUndefer, undeferMessage(was, input))`. A blank enter wakes it and clears the defer with no message, using `wakeUndefer` with `note == ""`, which then calls `setDeferCmd(target,false,"")` once the session is present.
    - `S` on a sleeping row: the blocker prompt pre-filled. Enter rewrites the record's `DeferReason` and link with `deferSubmit` and `writeSleepRecord`, and does not wake.
    - Enter on a sleeping row runs `wakeCmd(rec, cfg, wakeSwitch, "")`. A collision name refuses with the collision note.
    - The lobby keeps `m.sleepers map[string]sleepRecord` from the last poll, so the keys can find the record.
- [ ] **Step 1: Write the failing tests.**
  - `TestWakeRelinkArgsRewritesWaiters`: only rows linked to the old stamp get an argv.
  - `TestPendingWakeFiresWhenPromptReady`: a `Starting` snapshot fires nothing; an `Idle` one fires `undeferCmd` once; a third snapshot fires nothing. To observe this, use a package variable `swUndeferCmd = undeferCmd`.
  - `TestPendingWakeTimesOut`.
  - `TestLobbySOnSleepingRowOpensUnblocked`.
  - `TestLobbyCapitalSOnSleepingRowEditsRecord`: the record file is rewritten, and no wake happens.
  - `TestLobbyEnterOnSleepingRowWakes`: the command is `wakeCmd`, observed through a `swWakeCmd` variable.
  - `TestLobbySleepRefusedWhenBusy`.
  - `TestLobbyEnterOnCollisionRefuses`.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'WakeRelink|PendingWake|LobbyS|LobbyCapitalS|LobbyEnterOn|LobbySleep'`. Expected: FAIL.
- [ ] **Step 3: Implement** this. Add `"s Sleep / wake+undefer"` and `"S Sleep, edit blocker"` to the lobby help (headhelp.go:20), and the lobby keys to the README.
- [ ] **Step 4: Run** the package. Expected: PASS.
- [ ] **Step 5: Commit** with the message `feat(sleep): wake on enter and s; S edits a sleeper's blocker`.

### Task 6: The lobby watches a sleeper's linked blocker

**Files:**
- Create: `sleepwatch.go`, `sleepwatch_test.go`
- Modify: `switchboardtui.go` (calls it per snapshot)

**Interfaces:**
- Consumes: `judgeBlocker` (Task 4), `deferWatch.step` and `deferWatchInput` (`deferwatch.go`), `wakeCmd` (Task 5), and the nudge setting the head reads (`grep -n NudgeEnabled tui.go` for the config field).
- Produces:
  - `swModel.sleepWatch map[string]*deferWatch`.
  - `func sleepWatchStep(r sleepRecord, w *deferWatch, rows []fleetRow, asleep sleepingSet, now time.Time, nudge bool) (action deferWatchAction, markSeen bool)`. `OwnIdle=true` and `OwnWorking=false` always, since a sleeper is idle by definition. `Mark` is built from the record.
  - On `markSeen`, the lobby rewrites the record with `DeferOnSeen=true`, which is how the grace survives a lobby restart. On `watchClearNudge` it runs `wakeCmd(r, cfg, wakeNudge, deferNudgeText(r.DeferOn, verdict==blockerGone, r.DeferReason))`. On `watchClear` it runs `wakeCmd(r, cfg, wakeUndefer, "")`. Only one wake is in flight per name (`m.waking map[string]bool`), and that guard is shared with Task 5's keys.
- [ ] **Step 1: Write the failing tests.**
  - `TestSleepWatchMarksSeenThenWakes`: a working blocker gives `markSeen`; then, idle past `deferGrace`, the action is `watchClearNudge`.
  - `TestSleepWatchSeenSurvivesRestart`: a record with `DeferOnSeen=true` and a fresh `deferWatch`, the blocker idle past grace, gives `watchClearNudge`.
  - `TestSleepWatchSleepingBlockerHolds`.
  - `TestSleepWatchNoLinkDoesNothing`.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run SleepWatch`. Expected: FAIL.
- [ ] **Step 3: Implement** this.
- [ ] **Step 4: Run** the package. Expected: PASS.
- [ ] **Step 5: Commit** with the message `feat(sleep): a sleeper wakes when its linked blocker finishes`.

### Task 7: The web status page and the phone remote

**Files:**
- Modify: `webfleet.go`, `webpage.html`, `webremote.go`, `webremote.html`, `webserver.go` (`swWeb.phone`), `switchboardtui.go` (install the functions, handle the messages), and the tests `webfleet_test.go`, `webremote_test.go`, plus the existing HTML/JS tests (`grep -ln 'webremote.html' *_test.go`).

**Interfaces:**
- Consumes: Tasks 2, 3 and 5.
- Produces:
  - `webFleetSession` gains `Sleeping bool "sleeping,omitempty"` and `SleptAt string "slept_at,omitempty"` (RFC 3339). The phone's session view gains the same two fields.
  - `swWeb` gains `phone *webRemote`. `webRemote` gains `sleepFn func(name, reason string) error` and `wakeFn func(name, note string, undefer bool) error`, set by `setLobbyFns` after `tea.NewProgram`, the way `setDeferFn` is, through `remoteSleepVia(p.Send, remoteDeferTimeout)` and `remoteWakeVia(...)`. They carry `remoteSleepMsg{name, reason, done}` and `remoteWakeMsg{name, note, undefer, done}`. The lobby handles them with the same code paths as its keys: the gate, `sleepSessionCmd`, `wakeCmd`, `pendingWake`. A launch failure is reported on `done`.
  - `POST /api/remote/sleep {name, reason}` and `POST /api/remote/wake {name, note, undefer}` use `handleDefer`'s validation and `writeMu`. They return 409 `busy`, 404 `gone`, 502 `launch`, and 503 `nolobby` when the function is not installed. `POST /api/remote/defer` on a sleeping name with `on:true` rewrites the record's reason through `remoteSleepMsg`'s edit form, `remoteSleepMsg{edit: true}`.
  - `webpage.html`: a sleeping row shows a `SLEEP` pill, as a `.pill.sleep` class in the defer colors, and `asleep <age>`.
  - `webremote.html`: a **Sleep** button next to `deferBtn` on an awake session opens `reasonSheet` titled `Sleep <name>` with the button labelled `Sleep`. Generalise `reasonSheet(name, prefill, onGo)` to take `{title, body, goLabel}`. A sleeping session's view has no pane or composer. It shows the summary, the blocker and the last prompt, and three buttons, `Wake`, `Undefer` (a note sheet titled `What unblocked <name>?`) and `Edit blocker`. The wide-screen `s` key opens Sleep, and `S` opens Edit blocker on a sleeper.
- [ ] **Step 1: Write the failing tests.**
  - `TestWebFleetCarriesSleeping`.
  - `TestRemoteSleepBusy409`.
  - `TestRemoteSleepNoLobby503`.
  - `TestRemoteWakeWithNote`: `wakeFn` receives `undefer=true` and the note.
  - `TestRemoteWakeLaunchFail502`.
  - `TestRemoteDeferEditsSleeper`.
  - `TestRemoteSleepRejectsControlRunes`.
  - The page tests: a sleeping session renders the `SLEEP` pill, and the remote's sleeping view shows the Wake, Undefer and Edit blocker buttons with no composer. Follow the existing HTML test approach.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'WebFleetCarriesSleeping|RemoteSleep|RemoteWake|RemoteDeferEditsSleeper'` and the page tests. Expected: FAIL.
- [ ] **Step 3: Implement** this, and document the two endpoints and the buttons in the README's remote section.
- [ ] **Step 4: Run** `go test ./...`. Expected: PASS.
- [ ] **Step 5: Commit** with the message `feat(sleep): status page SLEEP pill; phone remote sleep, wake, undefer`.

### Task 8: Install and check by hand

- [ ] Run `go vet ./... && go test ./...`. Both pass.
- [ ] Hand the session back to the controller for the spec's manual checks. Installing restarts the live lobby (see memory `local-install-is-dev-linked`), so the controller does this step and the subagent does not.
