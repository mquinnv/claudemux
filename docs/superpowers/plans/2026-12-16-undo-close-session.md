# Undo Close Session Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `u` in the switchboard lists recently closed sessions (all projects, newest first) and enter reopens one, resuming its conversation.

**Architecture:** On a deliberate close the head moves its heartbeat record into `~/.claude/claudemux/closed/` (stamped `closed_at`) instead of deleting it. The lobby reads that dir into a picker and reopens through the launcher with reboot restore's argv (`restoreArgs`), then re-applies the defer mark and parent/defer links against live sessions.

**Tech Stack:** Go, bubbletea, tmux, the `bin/claudemux` launcher.

**Spec:** `docs/superpowers/specs/2026-12-16-undo-close-session-design.md`

All paths below are relative to `cmd/claudemux-head/`. Run tests with `go test ./cmd/claudemux-head/ -run <Name>` from the worktree root; full suite `go test ./...`.

## Global Constraints

- Key: `u` in the lobby. No capital variant, no filter, no project step.
- Only deliberate closes (the head's `x`/`X` teardown) are recorded. Sleep and reboot paths unchanged.
- Storage: `~/.claude/claudemux/closed/`, one JSON per close (a `sessionRecord` with `closed_at`).
- Retention 7 days (`sessionRecordMaxAge`); the list shows the 20 newest.
- `sessionRecord` JSON is an on-disk interface: add fields, never rename.
- A closed entry whose session id is live now is not offered.
- Name taken by a live session → launch without `-N`, with `-n`, so the launcher picks a fresh name (never attach).

## Review Focus

- **Kill failed after the close was recorded** — the session still runs; its entry must not be offered (live-id exclusion; test in Task 4).
- **Name reused since the close** — reopen must start a new session, not attach to or fail on the live one (test in Task 3).
- **Worktree removed by wrap-up** — transcript copied into the launch dir's project folder and resumed from the launch dir; a missing source transcript is an error shown in the status line, not a silent fresh session (tests in Task 3).
- **Nothing closed** — `u` shows "nothing closed in the last 7 days"; enter does nothing; esc closes (test in Task 4).
- **`u` pressed while a launch is in flight** (`createBusy`) — no picker opens (test in Task 4).

---

### Task 1: Closed-record store

**Files:**
- Create: `closedrecord.go`, `closedrecord_test.go`
- Modify: `sessionrecord.go` (add field)

**Interfaces:**
- Produces:
  - `sessionRecord.ClosedAt int64 \`json:"closed_at,omitempty"\``
  - `var closedDirFn = closedRecordDir`; `func closedRecordDir() string` → `~/.claude/claudemux/closed` ("" when home unresolvable)
  - `const closedListMax = 20`
  - `func closeSessionRecord(hbDir, closedDir, name string, now time.Time) error` — reads `sessionRecordFile(hbDir, name)`, sets `ClosedAt = now.Unix()`, writes it with `writeSessionRecord(closedDir, rec)`, then `removeSessionRecord(hbDir, name)`. If the heartbeat record is missing/unparseable, just remove (return nil). If the closed write fails, still remove the heartbeat (a close must never be offered back after reboot) and return the error.
  - `func readClosedRecords(dir string, now time.Time) []loadedRecord` — prunes via `pruneSessionRecords(dir, now, sessionRecordMaxAge)`, then `readSessionRecords(dir)`, sorted by `ClosedAt` descending (ties: name ascending), capped at `closedListMax`.
  - `func removeClosedRecord(path string)` — delete, ignore not-exist, `warnLogf` otherwise.

- [ ] **Step 1: Write failing tests** in `closedrecord_test.go`:
  - `TestCloseSessionRecordMovesAndStamps`: write record `{SessionName:"a", SessionID:"id-a", LaunchDir:"/x"}` to hbDir; `closeSessionRecord(hb, closed, "a", time.Unix(1000,0))` → hb file gone; `readSessionRecords(closed)` has one with `ClosedAt==1000`, `SessionID=="id-a"`.
  - `TestCloseSessionRecordMissingHeartbeat`: no record → returns nil, closed dir empty.
  - `TestReadClosedRecordsOrderCapPrune`: 25 records with ClosedAt 1..25 → 20 returned, first ClosedAt 25; a file with mtime 8 days old is removed from disk.
- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'CloseSessionRecord|ReadClosedRecords'` — expect FAIL (undefined).
- [ ] **Step 3: Implement** the interfaces above.
- [ ] **Step 4: Run** the same — expect PASS.
- [ ] **Step 5: Commit** `feat(closed): keep a record of deliberately closed sessions`.

### Task 2: Head moves the record on close

**Files:**
- Modify: `tui.go` (the `claudeGoneMsg` branch, currently `removeSessionRecord(sessionRecordDir(), m.recordName)` before the kill, ~line 2822). Leave the rename-path `removeSessionRecord` (~line 2778) alone.
- Test: the existing teardown test file that covers this branch (find with `grep -ln claudeGoneMsg *_test.go`).

**Interfaces:**
- Consumes: `closeSessionRecord`, `closedDirFn` (Task 1); use `heartbeatDirFn()` for the heartbeat dir so tests can redirect both.

- [ ] **Step 1: Write failing test** `TestTeardownCloseArchivesRecord`: drive the model into `teardownExiting` as the neighbouring tests do, with `heartbeatDirFn`/`closedDirFn` pointed at temp dirs holding a record for `m.recordName`; deliver `claudeGoneMsg{gone:true, gen:m.teardownGen}` → heartbeat file gone, closed dir has the record with non-zero `ClosedAt`.
- [ ] **Step 2: Run** it — expect FAIL (closed dir empty).
- [ ] **Step 3: Replace** the call with `closeSessionRecord(heartbeatDirFn(), closedDirFn(), m.recordName, time.Now())`, logging an error with `warnLogf`. Update the adjacent comment ("Ended on purpose: kept in closed/ for undo, never offered by reboot restore").
- [ ] **Step 4: Run** it and `go test ./cmd/claudemux-head/` — expect PASS.
- [ ] **Step 5: Commit** `feat(head): move a closed session's record to closed/`.

### Task 3: Reopen mechanics

**Files:**
- Create: `swreopen.go`, `swreopen_test.go`
- Modify: `switchboardtui.go` — factor the body of `launchSession` into `func runLauncher(ctx context.Context, args []string) (string, error)`; `launchSession` becomes `runLauncher(ctx, launchArgs(query, account))`. Behaviour unchanged.

**Interfaces:**
- Consumes: `restoreArgs`, `lostSession`, `deferValueArgs`, `deferOnValue`/`deferWaitValue`, `parentOption`, `parentCreatedOption`, `deferOnOption`, `deferOnCreatedOption`, `claudeProjectDirName`, `ClaudeConfig.ConfigDir`, `ClaudeConfig.HomeAccount`, `removeClosedRecord`.
- Produces:
  - `func reopenArgs(rec sessionRecord, cfg ClaudeConfig, liveNames map[string]bool, exists func(string) bool) ([]string, error)` — `restoreArgs(lostSession{loadedRecord: loadedRecord{Rec: rec}}, cfg, exists)`; when `liveNames[rec.SessionName]`, replace the `"-N", name` pair with `"-n"`.
  - `func transcriptPath(cfg ClaudeConfig, account, cwd, id string) (string, error)` — `<configDir or ~/.claude>/projects/<claudeProjectDirName(cwd)>/<id>.jsonl`; account "" in multi mode resolves via `HomeAccount` as `restoreArgs` does.
  - `func ensureResumable(rec sessionRecord, cfg ClaudeConfig, exists func(string) bool) error` — no-op when `rec.ClaudeCwd == ""`, equals `LaunchDir`, or `exists(rec.ClaudeCwd)`. Otherwise copy the transcript from the `ClaudeCwd` project folder to the `LaunchDir` one (mkdir as needed; skip if the destination exists). Source missing → `errors.New("transcript not found")`.
  - `type swReopenMsg struct{ name string; path string; err error }`
  - `func swReopenCmd(l loadedRecord, cfg ClaudeConfig, liveNames map[string]bool) tea.Cmd` — `ensureResumable`, `reopenArgs`, `runLauncher` (30s, `swLaunchTimeout`); on success: if `Deferred`, set the mark on `<new name>:` with `deferValueArgs`; then one `tmux list-sessions -F '#{session_name}\t#{session_created}'` and, when `Parent` / `DeferOn` is live, the same two `set-option` pairs `relinkArgs`/`deferRelinkArgs` emit (best-effort); `removeClosedRecord(l.Path)`. Return `swReopenMsg{name, path, err}`. Use a package var `swReopenLaunch = runLauncher` so tests stub the launch.

- [ ] **Step 1: Write failing tests:**
  - `TestReopenArgsFreeName`: rec `{SessionName:"api", SessionID:"<valid uuid>", LaunchDir:"/p"}`, exists always true → `[-d -W -N api -r <id> -- /p]`.
  - `TestReopenArgsNameTaken`: same with `liveNames{"api":true}` → `[-d -W -n -r <id> -- /p]`.
  - `TestEnsureResumableCopiesWhenWorktreeGone`: temp HOME-free config with one account whose `config_dir` is a temp dir; transcript at `projects/<enc(/p/.claude/worktrees/w)>/<id>.jsonl`; `ClaudeCwd` = that worktree (not existing) → file now also at `projects/<enc(/p)>/<id>.jsonl`, same bytes.
  - `TestEnsureResumableMissingTranscript` → error "transcript not found".
  - `TestSwReopenCmdRemovesRecordOnSuccess`: stub `swReopenLaunch` to return "api"; closed record file in temp dir → msg.err nil, msg.name "api", file gone. Stubbed failure → file kept, err set.
- [ ] **Step 2: Run** `-run 'ReopenArgs|EnsureResumable|SwReopenCmd'` — expect FAIL.
- [ ] **Step 3: Implement** the interfaces and the `runLauncher` factor-out.
- [ ] **Step 4: Run** those plus `-run 'Launch|NewPick'` — expect PASS.
- [ ] **Step 5: Commit** `feat(lobby): reopen a closed session through the launcher`.

### Task 4: The `u` picker in the lobby

**Files:**
- Create: `swreopenpicker.go`, `swreopenpicker_test.go`
- Modify: `switchboardtui.go` (model field, key dispatch, View, gates, `swReopenMsg` handling), `headhelp.go` (`switchboardShortcuts`).

**Interfaces:**
- Consumes: `readClosedRecords`, `closedDirFn`, `swReopenCmd`, `swReopenMsg`, `liveSessionIDs`, `paneMapDir`.
- Produces: `swModel.reopen *swReopenPicker` (nil = closed); `type swReopenPicker struct{ recs []loadedRecord; cursor int }`; `func (m *swModel) openReopenPicker(now time.Time)`; `func (m swModel) reopenKey(msg tea.KeyMsg) (swModel, tea.Cmd)`; `func swReopenLines(p *swReopenPicker, now time.Time, width int) []string`.

Behaviour:
- `u` (in the main key switch, beside `n`): if `!m.createBusy`, open. Open reads `readClosedRecords(closedDirFn(), now)` and drops entries whose `SessionID` is in `liveSessionIDs(paneMapDir(), <ClaudePane of every snapshot session>, 0)`. Cursor 0.
- Keys while open (dispatch right after the `m.creating` check): `j`/`down`, `k`/`up` move (clamped); `enter` on a row → close picker, `m.createBusy = true`, return `swReopenCmd(rec, m.claude, <live names from snapshot>)`; `esc`/`u`/`q` close; `ctrl+c` quits.
- Render (in `View`, like the `m.creating` block, taking the list area): header `reopen a closed session?  j/k move · enter reopen · esc back`; each row `▸ `/`  ` + name + `  ` + project (`filepath.Base(LaunchDir)`) + `  ` + topic (omitted when empty) + `  ` + age (`closed 5m ago`, reuse the lobby's existing relative-time helper if one exists, else `time.Since` rounded to m/h/d). Empty list: `nothing closed in the last 7 days`. Clip lines to width.
- `swReopenMsg`: `createBusy=false`; error → `m.createErr = "reopen <name>: " + err`; success → same jump as `swCreateMsg` (`swSwitchCmd(m.cond.client, msg.name, nil)` when a client is known).
- Gates: add `m.reopen != nil` wherever `m.creating` holds the conductor/auto-restart/preview (`shouldAutoRestart` ~line 839, the poll gate ~line 1344).
- Help: add `"u Reopen a closed session"` after the `N` entry.

- [ ] **Step 1: Write failing tests** (temp `closedDirFn`, model built as `swnewpicker_test.go` does):
  - `TestReopenPickerListsNewestFirst`: two records ClosedAt 10, 20 → `u` opens, row 0 is the ClosedAt-20 one.
  - `TestReopenPickerHidesLiveSession`: a record whose SessionID matches a live pane-map entry is not listed.
  - `TestReopenPickerEmpty`: no records → view contains `nothing closed in the last 7 days`; enter returns nil cmd; esc sets `m.reopen == nil`.
  - `TestReopenPickerBusyIgnored`: `m.createBusy = true`, `u` → `m.reopen == nil`.
  - `TestReopenPickerEnterLaunches`: stub `swReopenLaunch`; enter → picker closed, `createBusy` true, running the cmd yields `swReopenMsg{name:...}`.
  - `TestAutoRestartHeldWhileReopenOpen`: `shouldAutoRestart` false with `m.reopen` set.
- [ ] **Step 2: Run** `-run 'ReopenPicker|AutoRestartHeldWhileReopen'` — expect FAIL.
- [ ] **Step 3: Implement** per the behaviour above.
- [ ] **Step 4: Run** those, then `go test ./...` and `go vet ./...` — expect PASS.
- [ ] **Step 5: Commit** `feat(lobby): u lists recently closed sessions to reopen`.

### Task 5: Live check

- [ ] **Step 1:** `go install ./cmd/claudemux-head` from the worktree is NOT done here (local install is dev-linked to the main checkout; install happens after merge per the /done procedure). Instead build: `go build ./...` — expect success.
- [ ] **Step 2:** Report to the originating session for the manual check after merge: close a scratch session with `x`, press `u` in the lobby, confirm it lists and reopens into the same conversation.
