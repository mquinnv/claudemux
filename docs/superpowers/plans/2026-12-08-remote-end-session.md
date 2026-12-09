# Remote End Session Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task.

> **Note (as shipped):** the shipped values differ from this plan in places. A request's max age is 20s (`endRequestMaxAge`), not 60s. Force is refused while the session is still starting (including the folder-trust prompt). Both verbs go through a screen-checked `/exit` send (`remoteExitCmd`), and `end` is allowed only from Idle (`remoteEndAllowed`). The page's force offer uses `forceRests`: a state in `FORCE_RESTING`, or one starting `Background:` or `Unsure:`. The head publishes its verdict back on `@claudemux_end_result` (refused, or failed after a commit), and the page reports it by the request stamp `POST /api/remote/end` returns. Also:
>
> - The no-pane refusal is `409 nohead`, not `nopane`. There is also a `409 unknownstate` for a state the head would not publish.
> - There is no ClaudePane fallback. A session with no head pane is refused, because nothing would read the request.
> - The head judges the request after the recompute and the gate checks in the `dataMsg` step, not right after `deferMark` is applied.
> - The page's follow-up timers differ from Task 4: a 25s follow-up (`END_FOLLOWUP_MS`), 40s once exiting shows (`END_EXITING_FOLLOWUP_MS`), a give-up at 120s (`END_GIVEUP_MS`), and a 10s clock-skew allowance (`END_CLOCK_SKEW_MS`). A session that leaves the list while its end is pending is reported as ended (unless it is listed as headless; see below).
> - Force is also refused while the wrap-up is starting: its keys have been sent but its turn is not yet visible (`teardownSent` with `teardownSubmitted` still false), so `/exit` would land in a wrap-up about to run.
> - `endRequestArgs` also unsets `@claudemux_end_result` in the same tmux call that writes the request, so a verdict an older request left is never read as the new one's.
> - The head's consuming unset (`endRequestClearArgs`) takes the value it consumed and unsets `@claudemux_end_request` only while the option still holds that value (`if-shell -F`), so a newer request written since the poll survives it.
> - The server returns `409 busy` for `end` as well as `force`, when the session is not at rest (`remoteEndAllowed`).
> - A pending end whose session leaves the list is reported as "ended", unless the session lost its head (it is listed as headless): then the page says it "lost its status pane; check tmux", since the tmux session and claude may still be there.
> - The server's force busy gate is `publishedStateKind` + `remoteForceAllowed` (the head's own gate), not `isWaiting`: it also admits Error, Background and Unsure, and refuses Starting.
> - The head's force gate is `remoteStartingReason` + `remoteForceAllowed` (not `teardownTurnEnded`), the same allow-list the server uses.
> - "All the head's safety behaviour is reused unchanged" no longer holds. The remote exit path gained a screen and prompt-state check before typing (`remoteExitCmd`; vim normal, an editor setting that cannot be read (vim mode assumed, no INSERT footer), unrecognised, multi-line draft refused) and a recapture before the Enter that sends it only when the box holds exactly `/exit` (`promptBoxText`) and claude's command menu, if drawn, highlights `/exit` (`promptMenuOK`), a cancel signal checked before the Escape, before typing `/exit` and before the Enter (`endExitCancel`), and gen tagging of every send and of the kill's failure (`teardownGen`), so a late answer from a cancelled attempt is not read as the current one's.
> - A tmux timeout while the server writes the request answers `504 unconfirmed`, since the write may have landed; the page shows that it couldn't confirm the request and watches for the head's verdict, instead of treating it as a refusal.
> - A request that arrives while the session is already exiting is refused as "already exiting" under its own stamp, rather than ignored without a verdict.
> - The follow-up toast wording differs from Task 4: `<name> did not end; check its status pane.` when no verdict arrived, and `<name> did not end: <reason>.` when the head published one. Success is announced by the queue poll's `settleEndPending` (through `endedToast`), not by `sessionVanished`: that only marks the pending end vanished, since it can run on the detail poll's "gone" before a queue poll says whether the session ended or lost its head.
>
> Where this plan and the code disagree, the code (`endreq.go`, `webremote.go`, `webremote.html`) is the authority.

**Goal:** Let the phone remote (`/remote`) end a finished session: an **End session** tap once a wrap-up is `ready` (the second `x`), and a **Force end…** (the `X X` ladder) for any session resting at its prompt, including one stuck at `closing · blocked`.

**Architecture:** The lobby never kills anything. The remote writes a session-scoped request mark `@claudemux_end_request` = `"<verb> <unix-nanos>"` (`verb` ∈ `end`, `force`) on the session. The shared tmux snapshot poll (`tmuxsnap.go`) already reads each head's own pane row every ~1s; it gains this field. The head acts on a *new* request (edge on the value, younger than 60s, newer than the head's own start), unsets the mark, and enters its existing `teardownExiting` path (`/exit`, wait, kill-session; abort-and-stay-alive on timeout). All the head's safety behaviour is reused unchanged.

**Tech Stack:** Go (bubbletea head, net/http remote), vanilla JS in `cmd/claudemux-head/webremote.html`.

All paths below are relative to `cmd/claudemux-head/` unless stated. Run tests with `go test ./cmd/claudemux-head/...` from the repo root; `go vet` must stay clean.

---

## Semantics (shared by all tasks)

- Option name: `@claudemux_end_request` (constant `endRequestOption`), **session-scoped** (`set-option -t <pane>` like the defer mark; never `-g`).
- Value: `"<verb> <unix-nanos>"`, same shape as `conductRequestValue` in `conductpub.go`. Parser returns `(verb string, at time.Time, ok bool)`; anything else is `ok=false`.
- Head acceptance rules, evaluated on the poll that delivers the value:
  1. Value non-empty, parses, and differs from the last value this head handled (`m.endRequestSeen`).
  2. `at` is within 60s of now (`endRequestMaxAge`) and not before the head process started (`m.startedAt` or equivalent; add a field if none exists) — a leftover mark from before a restart must never kill.
  3. Regardless of whether it is acted on, record it in `m.endRequestSeen` and unset the option (`set-option -u -t <selfPane> @claudemux_end_request`) so it is consumed exactly once.
  4. `m.selfPane != ""` and `m.teardown != teardownExiting`.
  5. `end`: only from `teardownReady`. Behaves exactly as the `teardownReady` branch of `teardownKey` (`tui.go` ~3311).
  6. `force`: only when `teardownTurnEnded(m.state.Kind)` (Thinking/Tool/Compacting refuse; a session resting on a question — e.g. a blocked wrap-up asking about unpushed work — is allowed, that is the main use case). From any phase other than Exiting: clear the teardown fields the way `teardownDirectKey`'s idle arm does, then do its commit (`teardownExiting`, `/exit`). Log `direct-commit (remote)`.
  7. A refused request sets `m.teardownNote` to a short reason (`"remote end refused: not ready"`, `"remote end refused: claude is busy"`) with the usual TTL and logs via `teardownLogf`.
- Remote: `POST /api/remote/end` body `{name, force bool}` → `200 {ok:true}` after writing the mark; `404 gone` unknown session; `409 nopane`; `409 exiting` when the session's `closing` is `exiting`; `409 notready` when `!force` and closing != `ready`; `409 busy` when `force` and the session is not resting (use the same `waiting`/state notion the queue view already computes for the session). `502 tmux` on write failure. Same token/tailnet guard, `writeMu`, and client-gone check as `handleDefer` (`webremote.go` ~1372).

---

### Task 1: Request value + snapshot field

**Files:** new `endreq.go`, new `endreq_test.go`; modify `tmuxsnap.go`, `tmuxsnap_test.go`.

- [x] Write failing tests in `endreq_test.go`: `endRequestValue("force", t)` round-trips through `parseEndRequest`; garbage (`""`, `"force"`, `"kill 123"`, `"end abc"`) → `ok=false`; `endRequestArgs(pane, verb, t)` = `["set-option","-t",pane,"@claudemux_end_request","<verb> <nanos>"]`; `endRequestClearArgs(pane)` = `["set-option","-t",pane,"-u","@claudemux_end_request"]`; both refuse empty pane (return `nil,false` like `closingArgs`).
- [x] Implement in `endreq.go` (`endRequestOption`, verbs `endVerbEnd`/`endVerbForce`, `endRequestMaxAge = 60*time.Second`, value/parse/args funcs). Doc comments in the repo's style: say why, not what.
- [x] Add the field to `snapPaneFormat()` **before** `#{pane_current_path}` (path must stay last), update the `SplitN` count (12 → 13) and the row comment, store as `snapPane.endReq string`, bump `snapshotFormatVersion` to `"3"`. Update `tmuxsnap_test.go` fixtures; add a case asserting `endReq` parses and a path containing tabs still survives.
- [x] Thread it into the head's poll: where `tui.go` ~1292 sets `msg.deferMark` from `hp.mark`, also set `msg.endRequest = hp.endReq` (add field to the poll result struct ~1309, valid only when the self row was found, like `deferMarkOK`).
- [x] `go test ./cmd/claudemux-head/... && go vet ./cmd/claudemux-head/...`; commit `feat(head): read a session end request from the shared poll`.

### Task 2: Head acts on the request

**Files:** modify `tui.go` (model fields, dataMsg handling), new tests in `teardown_test.go` (or `endreq_test.go`).

- [x] Failing table tests driving `model.handleEndRequest(raw string, now time.Time) (model, tea.Cmd)` (pure-ish; returns the cmds to run): covers every rule 1–7 above — stale (>60s), pre-start, repeated value ignored, `end` from ready → `teardownExiting`, `end` from idle → refused note, `force` from idle/sent+blocked/direct/ready → `teardownExiting`, `force` while `StateThinking`/`StateTool` → refused, `force` while exiting → no-op, empty selfPane → no-op, and that every non-empty new value yields the clear cmd. Check `m.teardown`, `m.teardownNote`, `m.endRequestSeen`; assert a cmd is returned when expected (the repo tests cmds by non-nil / by inspecting arg builders — follow existing `teardown_test.go` patterns).
- [x] Implement `handleEndRequest`; call it from the `dataMsg` case after `deferMark` is applied (only when the self row was found), batching its cmds with the tick's others. Reuse `teardownSendCmd(m.selfPane, m.paneDir, "/exit")` and the existing exiting bookkeeping (`teardownExitPane=""`, `teardownAt=now`). Add the clear-option cmd using the existing tmux write helper used by `closingpub.go`/`deferpub.go` (bounded by `teardownTmuxTimeout`).
- [x] Make sure `closingPublishValue` naturally publishes `exiting` afterwards (no change expected) so the page sees it.
- [x] Tests + vet; commit `feat(head): end or force-end a session on a remote request`.

### Task 3: `POST /api/remote/end`

**Files:** modify `webremote.go` (route list ~380, handler next to `handleDefer`); tests in `webremote_test.go` (follow existing handleDefer tests and the fake `remoteTmux`).

- [x] Failing tests: unknown name → 404 `gone`; no pane → 409 `nopane`; closing `exiting` → 409; `end` with closing `""`/`blocked` → 409 `notready`; `end` with `ready` → 200 and fake tmux got `endRequestArgs(headPane,"end",…)` (target HeadPane, falling back to ClaudePane, like defer); `force` with a busy session → 409 `busy`; `force` resting (idle prompt, or `blocked`) → 200 with verb `force`; control characters/unknown JSON fields handled as `decodeRemote` already does; tmux error → 502.
- [x] Implement `remoteEndReq{Name string; Force bool}` and `handleEnd`; log `remote: end(force=%v) for %s` via `teardownLogf`. The time comes from an injectable clock if the struct has one; otherwise `time.Now()`.
- [x] Tests + vet; commit `feat(remote): POST /api/remote/end`.

### Task 4: Page button

**Files:** modify `webremote.html`; extend whatever HTML/JS assertions exist in `webremote_test.go` / `webremote_preview_test.go` (e.g. element ids present).

- [x] Add `<button class="act hidden" id="endBtn">` after `doneBtn` in `#actions`. Visibility in the same render spot as `doneBtn` (~1700): hidden when `s.closing === 'exiting'`; label **End session** when `s.closing === 'ready'`; label **Force end…** when the session is resting (`s.waiting && !s.dialog`, or `s.closing === 'blocked'` / `'direct'`); hidden otherwise. Style the force variant with `--close`/`--bad` colour so it reads as destructive.
- [x] Click: `confirmSheet`. End: title `End <name>?`, body `The wrap-up finished. Exits claude and closes the tmux session.`, go label `End session`. Force: title `Force end <name>?`, body `Skips the wrap-up check: exits claude and closes the tmux session as it stands. Uncommitted or unpushed work in its worktree stays on disk.`, go label `Force end`. On go: `api('/api/remote/end', {name, force})`, toast `Ending <name>…`, `pollQueue()`. Errors: map `notready`/`busy`/`exiting` codes to a plain toast with the server message; reuse `isGlobalFailure` handling like the defer button.
- [x] Not-gone follow-up: remember `{name, at}`; if after 25s the session is still in the queue and its `closing` is not `exiting`, toast `<name> did not end. Its status pane says why.` (err). The existing `sessionVanished` path already handles success.
- [x] Keyboard: if the page has a shortcut map (`helpBtn` / `?`), do NOT add a single-key binding for this (destructive).
- [x] Tests + vet; commit `feat(remote): End session and Force end buttons`.

### Task 5: Docs

- [x] README: in the remote section and near the closing-sessions paragraph (~287), document the two buttons and that the head performs the exit/kill (abort leaves the session alive). One short paragraph; match the README's voice.
- [x] Commit `docs: remote end session`.

### Final

- [x] Full `go test ./... && go vet ./...` from repo root.
- [x] Whole-branch review, then push and open a **draft** PR.
