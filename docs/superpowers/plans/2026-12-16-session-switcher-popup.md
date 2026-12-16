# Session Switcher Popup Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Cmd+Shift+S (tmux `M-S`) opens a popup listing live claudemux sessions, most recently used first; Enter switches the client there, and the lobby's conductor never moves the client while the popup is open.

**Architecture:** A new `claudemux-head switcher` subcommand (bubbletea, in `cmd/claudemux-head/switcher*.go`) builds its list with the lobby's own `buildSwSnapshot` plus one `list-sessions` call for `session_last_attached`. While open it heartbeats a global tmux option `@claudemux_switcher`; the lobby reads that option on its poll and skips `cond.step` while it is fresh. `bin/claudemux` binds root `M-S` to open the popup.

**Tech Stack:** Go, bubbletea/lipgloss (already in go.mod), tmux 3.8, bash launcher.

**Spec:** `docs/superpowers/specs/2026-12-16-session-switcher-popup-design.md`

## Global Constraints

- Work only in this worktree: `/Users/michael/Projects/claudemux/.claude/worktrees/session-switcher-popup`. Never call EnterWorktree; never `cd` to the main checkout.
- Option name: `@claudemux_switcher`; value `<client_name>\t<unix seconds>`; stale after **3s**.
- Key: root-table `M-S`, bound only if not already bound (same grep-guard pattern as `prefix+S` in `bin/claudemux` `open_switchboard`).
- Cmd+S / `prefix+S` behavior unchanged.
- Never send keys to any pane; the only tmux mutations are `switch-client` and set/unset of `@claudemux_switcher`.
- Run `go test ./cmd/claudemux-head/...` and `go vet ./cmd/claudemux-head/...` before every commit.
- Commit messages end with:
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` and `Claude-Session: https://claude.ai/code/session_016sp4ELv2Kbz9s8Z8yRrLNj`

## Review Focus

1. Popup killed (Esc spam, `C-c`, tmux kills popup) without unsetting the option → lobby must resume conducting within 3s (staleness, not cleanup, is the guarantee).
2. Session vanishes between list and Enter → switch fails; popup shows a one-line error and stays open, never exits silently with the client unmoved and no explanation.
3. Only one session besides the current one, or zero → start index clamps; zero sessions shows "no other sessions" and Enter is a no-op.
4. Session never attached (`session_last_attached` empty/0) → sorts after all attached ones, by name.
5. Filter matching nothing → cursor index stays valid (no panic on Enter/j/k).

---

### Task 1: Pure core — ordering, filtering, hold encoding

**Files:**
- Create: `cmd/claudemux-head/switcher.go`
- Test: `cmd/claudemux-head/switcher_test.go`

**Interfaces:**
- Produces:
  - `const switcherOption = "@claudemux_switcher"`
  - `const switcherHoldTTL = 3 * time.Second`
  - `func switcherHoldValue(client string, now time.Time) string` → `client + "\t" + strconv.FormatInt(now.Unix(), 10)`
  - `func switcherHoldFresh(v string, now time.Time) bool` — false for "", malformed, or `now - ts >= switcherHoldTTL`; true otherwise (a ts slightly in the future counts as fresh).
  - `func parseLastAttached(out string) map[string]int64` — parses `name\tunix` lines; empty/0/unparseable values are omitted.
  - `func switcherOrder(sessions []swSession, last map[string]int64, current string) []swSession` — current session first (if present), then the rest by `last` desc, never-attached after attached, ties/never-attached by name asc. Does not mutate input.
  - `func switcherStartIndex(rows []swSession, current string) int` — 1 if rows[0].Name == current and len(rows) > 1; else 0.
  - `func switcherFilter(rows []swSession, query string) []swSession` — case-insensitive substring over `Name`, `Topic`, `Prompt`; empty query returns rows unchanged.

- [ ] **Step 1: Write failing tests** in `switcher_test.go`:
  - `TestSwitcherHoldFresh`: value from `switcherHoldValue("c1", t)` is fresh at `t`, `t+2999ms`; not fresh at `t+3s`; `""`, `"garbage"`, `"c1\tabc"` not fresh.
  - `TestParseLastAttached`: `"a\t100\nb\t\nc\t0\nd\t300\n"` → `{a:100, d:300}`.
  - `TestSwitcherOrder`: sessions `[x,y,z,w]`, last `{x:100,y:300,z:200}`, current `"z"` → names `[z,y,x,w]`; input slice order unchanged afterward.
  - `TestSwitcherOrderNeverAttachedByName`: no `last` entries, current `""`, sessions `[b,a]` → `[a,b]`.
  - `TestSwitcherStartIndex`: `[z,y]`/"z" → 1; `[z]`/"z" → 0; `[y,x]`/"z" → 0; empty → 0.
  - `TestSwitcherFilter`: matches on Name, Topic, Prompt case-insensitively; `""` returns all; non-matching returns empty (len 0, not nil-panic).

- [ ] **Step 2: Run** `go test ./cmd/claudemux-head/ -run 'Switcher|ParseLastAttached'` — expect FAIL (undefined).
- [ ] **Step 3: Implement** the signatures above in `switcher.go`.
- [ ] **Step 4: Run** the same tests — expect PASS; then full `go test ./cmd/claudemux-head/...`.
- [ ] **Step 5: Commit** `feat(switcher): ordering, filter and conductor-hold encoding`

### Task 2: Lobby honors the hold

**Files:**
- Modify: `cmd/claudemux-head/switchboardtui.go` (`swSnapshotMsg` ~L149, `swModel` ~L335–520, `swPollCmd` ~L937, conductor gate ~L1342)
- Test: `cmd/claudemux-head/switcher_hold_test.go`

**Interfaces:**
- Consumes: `switcherOption`, `switcherHoldFresh` (Task 1).
- Produces: `swSnapshotMsg.switcherHold string`; `swModel.switcherHold string`; `func (m swModel) switcherHeld(now time.Time) bool { return switcherHoldFresh(m.switcherHold, now) }`; `func readSwitcherOption(ctx context.Context) string` (same shape as `readConductRequestOption`: `tmux show-option -gqv @claudemux_switcher`).

- [ ] **Step 1: Write failing test** `TestLobbyConductorSitsOutSwitcherHold`: build a model the way existing conductor tests in `switchboard_test.go` do (find a test that feeds an `swSnapshotMsg` with a waiting session and a lobby client and asserts a switch command is produced — reuse its fixture). Feed the same msg with `switcherHold: switcherHoldValue(client, now)` → assert no conductor switch and `m.cond.phase` still `swParked`. Feed again with a hold value 4s old → assert the switch happens.
- [ ] **Step 2: Run** it — expect FAIL.
- [ ] **Step 3: Implement**: read the option in `swPollCmd` next to `conductReq` (before listings, so it lands even on a failed listing); copy to `m.switcherHold` on every snapshot msg (including error msgs); add `!m.switcherHeld(now)` to the conductor gate and a clause to the comment block above it ("and the switcher popup: the user is choosing where to go").
- [ ] **Step 4: Run** test, then full package tests — PASS.
- [ ] **Step 5: Commit** `feat(lobby): conductor sits out while the switcher popup is open`

### Task 3: The switcher TUI and subcommand

**Files:**
- Create: `cmd/claudemux-head/switchertui.go`
- Modify: `cmd/claudemux-head/main.go` (dispatch next to `banner`; add `"switcher"` to `knownSubcommands`)
- Test: `cmd/claudemux-head/switchertui_test.go`

**Interfaces:**
- Consumes: Task 1 functions; `buildSwSnapshot`, `swSessionListFormat`, `swTmux`, `swNameStyle`, `swStateText`, `formatDuration`, `swHighlightRow`, `swCell` (existing).
- Produces: `func runSwitcher(args []string, stderr io.Writer) int` (flag `--client NAME`, required; exit 2 without it); model type `switcherModel` with `func (m switcherModel) View() string`.

Behavior (from the spec):
- On start and every 1s: list sessions (`swTmux` list-sessions with `swSessionListFormat`, list-panes and list-clients exactly as `swPollCmd` does, `selfPane` = `$TMUX_PANE` or ""), plus `list-sessions -F '#{session_name}\t#{session_last_attached}'`; current session = `snap.Clients[client]`. Rows = `switcherOrder(snap.Sessions, last, current)`; the lobby session is already excluded by `buildSwSnapshot`; sleepers are never in `Sessions`. Keep the selected row by name across refreshes; initial cursor `switcherStartIndex`.
- Heartbeat: on start and every 1s `tmux set-option -g @claudemux_switcher <switcherHoldValue(client, now)>`; on every exit path `tmux set-option -gu @claudemux_switcher`.
- Keys: `j`/`down`/`alt+S` (and `tab`) next, wrapping; `k`/`up`/`shift+tab` prev, wrapping; `enter` switch; `esc`/`q`/`ctrl+c` quit; `/` enters filter mode (typed runes append, backspace deletes, esc clears filter and leaves filter mode, enter switches to the highlighted row); `1`–`9` (outside filter mode) switch to that visible row.
- Switch: `tmux switch-client -c <client> -t =<name>`; on success quit; on error set an error line in the view and stay open.
- Row: `▌` bar in project color (`swNameStyle(sess.Color,false)`), emoji, name, `swStateText(state)` (append ` DEFER`/` WAIT` when Deferred/DeferWait), age `formatDuration(now-Since)` when Since non-zero, then Topic if set else Prompt, truncated to width; current row suffixed ` (here)` and faint; selected row via `swHighlightRow`. Row number `1`–`9` at left. Header: `Switch session — enter go · / filter · esc cancel`. Empty list: `no other sessions`.

- [ ] **Step 1: Write failing tests** (drive the model with fixed snapshots, no tmux; inject a `now` func and a `switchFn func(client, target string) error` on the model):
  - `TestSwitcherKeysWrapAndAltS`: 3 rows, start 1; `alt+S` ×2 → index 0 (wrapped); `k` → 2.
  - `TestSwitcherEnterSwitches`: enter calls switchFn with `(client, rows[sel].Name)` and returns `tea.Quit`.
  - `TestSwitcherSwitchErrorStaysOpen`: switchFn returns error → no quit, `View()` contains the error text.
  - `TestSwitcherDigitSwitches`: `2` switches to visible row 2.
  - `TestSwitcherFilterKeepsCursorValid`: `/`, type `zzz` (no match), enter → switchFn not called, no panic.
  - `TestSwitcherSelectionSurvivesRefresh`: select `y`, feed a refresh with reordered rows → selection still `y`.
  - `TestSwitcherViewRow`: view of one row contains name, state word, age, topic and `(here)` on the current row.
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement** `switchertui.go` and wire `main.go`.
- [ ] **Step 4: Run** tests + full package — PASS. `go build ./cmd/claudemux-head` succeeds.
- [ ] **Step 5: Commit** `feat(switcher): claudemux-head switcher popup`

### Task 4: Key binding and docs

**Files:**
- Modify: `bin/claudemux` (`open_switchboard`, after the `prefix+S` block)
- Modify: `README.md` (next to the Cmd+S / prefix+S docs)

- [ ] **Step 1:** In `open_switchboard`, if `tmux list-keys -T root` has no `^bind-key( -r)? -T root M-S( |$)` line, run:
  `tmux bind-key -n M-S run-shell -b "tmux display-popup -c '#{client_name}' -E -w 80% -h 60% -T ' sessions ' '$head_bin switcher --client #{client_name}'"`
  (run-shell expands `#{client_name}`; display-popup inside run-shell has no implicit client, hence `-c`). Comment why, in the style of the `prefix+S` block.
- [ ] **Step 2:** README: document Cmd+Shift+S, the one-time iTerm mapping (Settings → Keys → Key Bindings → `⌘⇧S` → Send Escape Sequence → `S`), the popup keys, and that the conductor holds while it is open.
- [ ] **Step 3: Verify** `bash -n bin/claudemux`; `shellcheck bin/claudemux` shows no new warnings vs `main`.
- [ ] **Step 4: Commit** `feat(launcher): bind M-S to the session switcher popup`

### Task 5: Live check (Michael, after install)

- [ ] Install happens from main after merge (memory: local install is dev-linked). Then: map Cmd+Shift+S in iTerm, press it from a session, confirm MRU order, that `tmux show-option -gqv @claudemux_switcher` is set while open and empty after, and that Esc leaves the client where it was. Not run by a subagent: it pops over the user's live screen.
