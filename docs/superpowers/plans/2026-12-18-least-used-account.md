# Least-used account selection — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add `claude.select: least_used`, which starts each new session on the account with the most usage headroom, and a display-only `label:` for each account.

**Architecture:** All the logic lives in `cmd/ondeck-head` (Go). Ranking is a pure function over each account's rate-limit cache. `resolveAccount` calls it in `least_used` mode. The lobby picker and the phone remote preselect with the same function. Labels come from one `ClaudeConfig.Label(name)` method that every place drawing an account name calls.

**Tech Stack:** Go and `gopkg.in/yaml.v3` (strict `KnownFields`); the HTML/JS in `webremote.html` / `webpage.html`.

**Spec:** `docs/superpowers/specs/2026-12-18-least-used-account-design.md`

## Global Constraints

- `select` accepts `project` (the default when empty) or `least_used`. Any other value is a `Validate` error.
- `label` is optional and display-only. It defaults to the account name. Labels must be unique (compared case-insensitively) and must not match another account's name (also case-insensitive).
- Account keys, session records, tmux `@claudemux_account` values, cache file names and the JSON `name` fields never change. Everything round-trips by name.
- Precedence: resume record > `-a` (a name, or a label in any case) > in `project` mode the project's `claude_account`, then the default; in `least_used` mode, the least-used account (Source `least-used`).
- Pressure = `max(swWindowPct(FiveHour), swWindowPct(SevenDay))`. Order: known and not maxed (lowest pressure first) > unknown > maxed. On a tie: the default account, then sorted name. No account known → the default.
- Run tests from `cmd/ondeck-head` with `go test ./...`. Don't run load or stress tests (this Mac went down to one on 2026-12-16); run one test command at a time.

## Review Focus

- A cache file that exists but whose windows have reset (`ResetsAt` in the past) must count as 0%, not as its stale percentage. Test it in Task 2.
- `-a b` / `-a B` must resolve to `bespoke` when its label is `B`; `-a bespoke` must still work. Test it in Task 3.
- A resume record must still beat `least_used` and must never move accounts. Test it in Task 3.
- In single-account mode (no `claude:` block), `least_used` must behave exactly as today: the implicit account, with no cache read. Test it in Task 3.
- A label that collides with another account's name (`a: {label: b}`, `b: {}`) must be a config error, not an ambiguous `-a`. Test it in Task 1.

---

### Task 1: Config — `select` and `label`

**Files:**
- Modify: `cmd/ondeck-head/accounts.go`
- Test: `cmd/ondeck-head/accounts_test.go` (create it if it doesn't exist; otherwise add to it)

**Interfaces:**
- Produces:
  - `ClaudeAccount.Label string \`yaml:"label"\``
  - `ClaudeConfig.Select string \`yaml:"select"\``
  - `const selectProject = "project"`, `const selectLeastUsed = "least_used"`
  - `func (c ClaudeConfig) LeastUsed() bool`: true only when `Select == selectLeastUsed` and `Multi()`.
  - `func (c ClaudeConfig) Label(name string) string`: the trimmed label, else the name.
  - `func (c ClaudeConfig) Lookup(nameOrLabel string) (string, bool)`: an exact name match first, then a case-insensitive label match. In single mode, only `implicitAccount`.

- [ ] **Step 1: Write failing tests** `TestClaudeConfigSelectAndLabels`. They cover:
  - `Validate` errors for `Select: "fastest"` (the message contains `fastest`).
  - A duplicate label (`a:{Label:"X"}, b:{Label:"x"}`).
  - A label equal to another name (`a:{Label:"b"}, b:{}`).
  - `Select: ""` and `Select: "least_used"` are both valid.
  - `Label("ameriglide") == "A"` when its label is `"A"`, and `Label("bespoke") == "bespoke"` when it has none.
  - `Lookup("b")` → `("bespoke", true)` when its label is `"B"`; `Lookup("bespoke")` → `("bespoke", true)`; `Lookup("zzz")` → `("", false)`.
  - `LeastUsed()` is false for a single-account config even with `Select: least_used`.
- [ ] **Step 2: Run** `go test -run TestClaudeConfigSelectAndLabels ./...`. Expected: it fails to compile (undefined fields).
- [ ] **Step 3: Implement** the fields, the constants and the three methods, and extend `Validate`. Also check that a full config with `select:` and `label:` loads through `loadConfig` without hitting the strict-keys rejection: add a `config_test.go` case if one exists for the `claude:` block.
- [ ] **Step 4: Run** `go test ./...`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(accounts): select mode and display labels in the claude: block`

### Task 2: Ranking — `leastUsedAccount` and the pickers' preselect

**Files:**
- Create: `cmd/ondeck-head/accountselect.go`, `cmd/ondeck-head/accountselect_test.go`
- Modify: `cmd/ondeck-head/swnewpicker.go` (`preselectAccount`, `swPreselectAccount`, the note at about line 326, the `defaultMaxed` field), `cmd/ondeck-head/webnewsession.go` (`remoteAccountChoices`, view field), `cmd/ondeck-head/webremote.html` (the note), and the existing tests `swnewpicker_test.go` and `webnewsession_test.go`

**Interfaces:**
- Consumes: `ClaudeConfig.LeastUsed()` and `Default()` from Task 1; the existing `acctStateOf`, `swWindowPct`, `RateLimits`.
- Produces:
  - `type acctMeter struct { State acctMeterState; Pressure int }`
  - `func acctMeterOf(rl RateLimits, ok bool, now time.Time) acctMeter`: pressure = max(swWindowPct 5h, 7d).
  - `func leastUsedAccount(cc ClaudeConfig, meter func(name string) acctMeter) string`: the ranking from Global Constraints. In single mode it returns `cc.Default()`.
  - `type preselectWhy int` with values `preselectNone`, `preselectDefaultMaxed`, `preselectLeastUsed`.
  - `preselectAccount(cc ClaudeConfig, meter func(name string) acctMeter) (account string, why preselectWhy)`:
    - In `project` mode: today's rule, with `why = preselectDefaultMaxed` where it returned `maxed=true`.
    - In `least_used` mode: account = `leastUsedAccount`, and `why = preselectLeastUsed` when that differs from `Default()`; otherwise `preselectNone`.
  - The picker struct field `defaultMaxed bool` becomes `why preselectWhy`. The note reads `(default maxed)` or `(least used)`.
  - Web view: keep `DefaultMaxed` (`json:"default_maxed"`) and add `LeastUsed bool \`json:"least_used,omitempty"\``. The JS shows `(least used)` when `v.least_used`.

- [ ] **Step 1: Write failing tests** `TestLeastUsedAccount` (table-driven, with accounts `a` (the default) and `b`):
  - a 50 / b 20 → b
  - a 20 / b 50 → a
  - tie 30 / 30 → a (the default)
  - a maxed / b unknown → b
  - a unknown / b known 90 (not maxed) → b
  - both unknown → a
  - b's cache 5h=95 with `ResetsAt` in the past and weekly 10, against a at 40 → b (pressure 10)
  - single-account config → its default

  Also write `TestPreselectLeastUsedMode` (the least_used config with a 50 / b 20 → `("b", preselectLeastUsed)`; a 20 / b 50 → `("a", preselectNone)`). Keep the existing project-mode preselect tests, adapted to the new return type.
- [ ] **Step 2: Run** `go test -run 'TestLeastUsedAccount|TestPreselect' ./...`. Expected: it fails to compile.
- [ ] **Step 3: Implement** in `accountselect.go`, then rewire `swPreselectAccount` (build each account's `acctMeter` from `m.meters(n)`) and `remoteAccountChoices` (from `facts`). Update the `(default maxed)` note sites and add `(least used)`. Add a `least_used` case to the existing web-view test, asserting `v.LeastUsed` and that `webremote.html` contains `(least used)`.
- [ ] **Step 4: Run** `go test ./...`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(accounts): rank accounts by usage headroom; pickers preselect it`

### Task 3: `account resolve` uses it, and `-a` takes labels

**Files:**
- Modify: `cmd/ondeck-head/accountcmd.go` (`resolveAccount`, `runAccountResolve`), `cmd/ondeck-head/accountcmd_test.go`, `bin/claudemux` (only the `-a` help comment at lines 45-49: mention labels and `select: least_used`)

**Interfaces:**
- Consumes: `Lookup`, `LeastUsed`, `leastUsedAccount`, `acctMeterOf`; the existing `rateLimitsPathFor(account, multi)` and `readRateLimits(path) (RateLimits, error)`.
- Produces: `resolveAccount(cfg, dir, flag, resumeID string, recordAccount func(string) (string, bool), projectAccount func(string) string, meter func(name string) acctMeter) (accountChoice, error)`. `meter` may be nil (it is then treated as all-unknown). Source `"least-used"`.

- [ ] **Step 1: Write failing tests.** Extend the `TestResolveAccount` table with a `meter` column (nil for existing rows) and `lu := multi` with `Select: "least_used"` plus labels `A`/`B`. The new rows:
  - least-used picks bespoke: a 60 / b 10, project `ameriglide` → `{bespoke, "", least-used}`
  - least-used keeps the default when it is freer → `{ameriglide, /a, least-used}`
  - a resume record beats least-used: record `ameriglide`, a 99 / b 0 → `{ameriglide, /a, record}`
  - the flag beats least-used: flag `ameriglide` → `{ameriglide, /a, flag}`
  - the flag by label in lower case: flag `b` → `{bespoke, "", flag}`
  - the flag by label conflicts with the record: flag `A`, record `bespoke` → error containing `bespoke`
  - project mode with labels, flag `B` → `{bespoke, "", flag}`
  - an implicit config with `Select: least_used` → `{default, "", default}`, and `meter` is never called (fail the test if it is)
- [ ] **Step 2: Run** `go test -run TestResolveAccount ./...`. Expected: it fails to compile.
- [ ] **Step 3: Implement.** Normalise `flag` through `cfg.Lookup` first: an unknown flag keeps today's "unknown claude account" error. In `least_used` mode, skip `projectAccount` entirely, so it never warns. `runAccountResolve` passes a meter that reads `rateLimitsPathFor(n, cfg.Claude.Multi())`, so a read error means unknown. It does not call `projectAccountFor` in least_used mode.
- [ ] **Step 4: Run** `go test ./...`. Expected: PASS. Also, from the worktree, run `go build -o /tmp/claude-501/s/786826855171/scratchpad/odh ./cmd/ondeck-head && /tmp/claude-501/s/786826855171/scratchpad/odh account resolve --dir ~/Projects/scala3d` against the real config. The expected output is three tab-separated fields; the source is `project` until the config is changed.
- [ ] **Step 5: Commit** `feat(accounts): least_used resolution; -a accepts labels`

### Task 4: Show labels everywhere an account name is drawn

**Files:**
- Modify:
  - `cmd/ondeck-head/tui.go` (head badge, about line 3746: the head's model needs the label; find where `m.account`/`m.accountColor` are set and add `m.accountLabel` from `loadClaudeConfig().Label(...)`)
  - `cmd/ondeck-head/switchboardtui.go` (about lines 2033 and 2404)
  - `cmd/ondeck-head/swnewpicker.go` (about line 317)
  - `cmd/ondeck-head/webnewsession.go` (`remoteAccount.Label`)
  - `cmd/ondeck-head/webfleet.go` (the account facts struct with `json:"name"` that the page's meter rows use: add `Label string \`json:"label,omitempty"\``)
  - `cmd/ondeck-head/webremote.html` (lines about 2494 and 2644, and the New sheet's account buttons: show `a.label || a.name` but keep sending `name`)
  - `cmd/ondeck-head/webpage.html` (any account-name text)
  - the `account list` output in `accountcmd.go` (print `name (label)` when the label differs)
- Test: the existing test files for each of those

**Interfaces:**
- Consumes: `ClaudeConfig.Label(name)`.
- Produces: nothing new. `accountBadge(text, hex string)` stays the same; callers pass `cc.Label(n)`.

- [ ] **Step 1: Write failing tests:**
  - A lobby render with labels `A`/`B` shows `A` in the meter badges and not `ameriglide`. Use the lobby render test helpers already in `switchboardtui_test.go`.
  - `remoteAccountChoices` returns `Label: "B"` with `Name: "bespoke"`.
  - `webremote.html` contains `a.label || a.name`.
  - The `account list` output contains `bespoke (B)`.
- [ ] **Step 2: Run** `go test ./...`. Expected: FAIL on the new assertions.
- [ ] **Step 3: Implement** the call-site changes. Matching, maps and anything sent back keep using the name.
- [ ] **Step 4: Run** `go test ./...`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(accounts): show account labels in the head, lobby and web`

### Task 5: Docs

**Files:**
- Modify: `README.md` (the `claude:` accounts section), plus any annotated example config in `packaging/` or `docs/` that documents `claude:` (`grep -rn "default_account" README.md docs packaging`).

- [ ] **Step 1:** Document `select: project | least_used` (the precedence, that pins are ignored in least_used mode, and the pressure rule in one sentence) and `label:`.
- [ ] **Step 2:** Run `go test ./...` (some tests assert README/config docs stay in step). Expected: PASS.
- [ ] **Step 3: Commit** `docs: claude.select and account labels`

(Michael's own `~/.config/ondeck/config.yml` is changed by the originating session after install. It is not part of this branch.)
