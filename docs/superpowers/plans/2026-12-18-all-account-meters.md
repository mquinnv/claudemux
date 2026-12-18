# All-account meters Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every configured account gets a lobby/web meter row, and idle accounts' rate-limit caches are refreshed from the usage probe.

**Architecture:** The existing per-account usage probe (`fetchPlanUsage` → `get_usage`) also parses the overall 5h/weekly windows and backfills `rate-limits-<acct>.json` when it is stale; the lobby stops filtering meter rows by live session.

**Tech Stack:** Go (cmd/ondeck-head), bubbletea.

**Spec:** docs/superpowers/specs/2026-12-18-all-account-meters-design.md

## Global Constraints
- Backfill only when the rate-limits cache is missing or `updated_at` is ≥ `usageTTL` (15 min) old.
- Backfill writes `source: "usage-probe"`; never writes when the probe is unavailable or carried no weekly window.
- Absent 5h window → `five_hour: {used_percentage: 0, resets_at: 0}`.
- Single-account mode behaviour unchanged (rows, gates).
- No load/stress tests; run `go test ./cmd/ondeck-head/` once per task.
- gofmt clean.

## Review Focus
- A live session's fresh cache must never be overwritten by the probe (age < usageTTL → no write).
- Probe response with `weekly_all` but no `session` (observed live) → weekly written, 5h zeroed.
- Probe response with neither (old shape) → no write, cache untouched.
- Multi lobby with no live sessions → all accounts drawn, default first.
- Missing rate-limits cache in multi lobby → probe allowed; single mode still gated.

---

### Task 1: Probe parses overall windows and backfills the rate-limits cache

**Files:**
- Modify: `cmd/ondeck-head/usage.go` (PlanUsage, parseUsageResponse, refreshUsageCache)
- Modify: `cmd/ondeck-head/tui.go` (usageCmd signature + head call sites)
- Modify: `cmd/ondeck-head/switchboardtui.go` (usageCmd call sites pass each account's `rateLimitsPath`)
- Test: `cmd/ondeck-head/usage_test.go`

**Interfaces:**
- Produces: `PlanUsage.FiveHour, PlanUsage.SevenDay *Window` (nil = absent; in-memory only, not in rawUsageCache).
- Produces: `usageCmd(cachePath, rateLimitsPath, configDir string, allowSpawn bool) tea.Cmd`; `refreshUsageCache(ctx, path, rateLimitsPath, claudeBin, configDir string, now time.Time)`.
- Produces: `backfillRateLimits(path string, u PlanUsage, now time.Time) bool` (true when written).

- [ ] Step 1: Tests in usage_test.go:
  - `TestParseUsageResponseOverallWindows`: body with limits `[{kind:"weekly_all",percent:100,percent_precise:99.6,resets_at:"2026-12-21T21:00:00+00:00"},{kind:"session",percent:40,resets_at:"2026-12-18T20:00:00+00:00"}, weekly_scoped Fable 66]` → SevenDay.Used 99.6, UsedPercent 100, ResetsAt 2026-12-21T21:00Z; FiveHour.Used 40; Models still has Fable 66.
  - `TestParseUsageResponseOverallFallbackNamed`: no session/weekly_all in limits, `rate_limits.seven_day:{utilization:11,resets_at:"2026-12-23T00:00:00+00:00"}`, `five_hour:null` → SevenDay 11, FiveHour nil.
  - `TestBackfillRateLimits`: (a) missing file → written, source "usage-probe", seven_day 100 / resets set, five_hour 0/0 when FiveHour nil; (b) file with updated_at = now-5m → not written, bytes unchanged; (c) updated_at = now-20m → written; (d) SevenDay nil → not written.
  - `TestRefreshUsageCacheBackfills`: using the existing fake-claude harness in usage_test.go, a get_usage answer with weekly_all → rate-limits file at the passed path appears; with `rateLimitsPath ""` nothing is written.
- [ ] Step 2: run `go test ./cmd/ondeck-head/ -run 'Usage|Backfill'` → FAIL.
- [ ] Step 3: implement. `backfillRateLimits`: read existing via `readRateLimits`; skip when read ok and `now.Sub(UpdatedAt) < usageTTL` (absolute age, like usageStampFresh); write `rawRateLimitsFile` with `writeJSONAtomic`. Called from refreshUsageCache after the successful available fetch (also when writeUsageCache failed), when rateLimitsPath != "". Update all usageCmd callers: heads pass `m.rateLimitsPath`, lobby passes `m.rateLimitsPath` / `a.rateLimitsPath`. Doc comments on usageCmd ("feeds the per-model rows and nothing else") updated to mention the backfill.
- [ ] Step 4: `go test ./cmd/ondeck-head/` → PASS; `gofmt -l cmd/` empty.
- [ ] Step 5: commit `feat(usage): backfill idle accounts' rate-limit caches from the usage probe`.

### Task 2: Lobby draws every account's meter row

**Files:**
- Modify: `cmd/ondeck-head/switchboardtui.go` (swMeterAccounts, swAccountMeters.usageMaySpawn / usageAllowed)
- Modify: tests `swaccounts_test.go`, `legacyaccount_test.go`, `swmeters_test.go`; README if it says rows follow live sessions.

**Interfaces:**
- Consumes: Task 1's usageCmd signature.
- Produces: `swMeterAccounts(cfg, snap)` → multi: `swDefaultFirst(cfg, cfg.Names())`; single: `[cfg.Default()]`. (snap parameter may stay for callers.)

- [ ] Step 1: Update/add tests: multi config {ameriglide default, bespoke}: empty snapshot → `[ameriglide bespoke]`; snapshot with only bespoke live → `[ameriglide bespoke]`; legacy/implicit cases updated to the same rule; single mode unchanged. New `TestSwUsageAllowedMissingCacheMulti`: multi model, account with rateOK=false → `usageAllowed` true; single-mode model with rateOK=false → false.
- [ ] Step 2: run → FAIL.
- [ ] Step 3: implement; in multi mode `usageAllowed` uses `usageMaySpawn(a.rateOK || m.claude.Multi(), a.usageQuietUntil, now)`. Update comments on swMeterAccounts, meterShown, webAccounts (badge-only now only for accounts outside the rows, i.e. none in multi) — keep webAccounts code working.
- [ ] Step 4: `go test ./cmd/ondeck-head/` → PASS; gofmt clean.
- [ ] Step 5: commit `feat(lobby): a meter row for every configured account`.
