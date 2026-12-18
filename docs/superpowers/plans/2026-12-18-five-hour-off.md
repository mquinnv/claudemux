# 5h off Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Show an absent 5-hour window as `off` (aligned when mixed, collapsed `5h off` when all accounts are off) in lobby, head, web page and phone remote.

**Architecture:** `rateGauges`/`creditGauges` (tui.go, credits.go) build the gauge parts every TUI surface fits with gaugefit.go; give them a 5h mode. The web JSON (webfleet.go) gains an off flag the two HTML pages render.

**Tech Stack:** Go, lipgloss, plain JS in embedded HTML.

**Spec:** docs/superpowers/specs/2026-12-18-five-hour-off-design.md

## Global Constraints
- Off rule: cache read OK and `FiveHour.ResetsAt.Unix() <= 0`.
- Mixed: dimmed `off` in the 5h slot, dimmed `—` in the burn slot, columns still aligned across rows.
- All off: `5h off` only; no burn segment; no ETA.
- Dim style: reuse whatever dim/faint style the meters already use (no new colours).
- Width-drop order stays sensible (gauges are dropped from the end when the line is narrow).
- No load/stress tests; `go test ./cmd/ondeck-head/` once at the end. gofmt clean.

## Review Focus
- creditGauges indexes parts positionally (i==1 burn, i==2 wk, i>=3 models) — collapsing must not shift those wrongly (exhausted-account credit display).
- Mixed lobby rows: wk/fable columns line up between an on row and an off row.
- Single-account lobby and head: all-off → collapsed.
- Web JSON: an off account must still be listed (the remote filters accounts by `a.five_hour` truthiness today — don't make off accounts vanish from pickers/meters).
- Real 5h window (resets_at in future) renders exactly as before.

---

### Task 1: 5h off across TUI and web

**Files:** tui.go (rateGauges, rateGaugeParts), credits.go (creditGauges), switchboardtui.go (swMetersLine, swAccountMetersLine), webfleet.go (webWindow/JSON), webpage.html, webremote.html, tests (tui_test.go / swmeters_test.go / a webfleet test).

**Interfaces:**
- Produces: `fiveHourOff(rl RateLimits) bool`.
- Produces: a 5h mode type (`fiveHourOn`, `fiveHourOffPadded`, `fiveHourOffCollapsed` or equivalent) threaded into rateGauges/creditGauges; callers decide the mode (lobby: collapsed only if every row with a readable cache is off; head and single-mode lobby: collapsed when off).
- Produces: JSON `five_hour.off: true` (keep `five_hour` object present so JS truthiness filters still include the account).

- [ ] Step 1: failing tests:
  - `TestRateGaugesFiveHourOffCollapsed`: rl with FiveHour {0, resets 0}, SevenDay 12% → parts start with a segment whose plain text is `5h off`; no part contains `burn`; no part contains `7:00p`.
  - `TestRateGaugesFiveHourOffPadded`: padded mode → 5h segment contains `off` and not `%→`; burn segment contains `—` and not `%/h`; segment count equals on-mode count.
  - `TestSwMetersLineMixedFiveHourAligned`: two accounts, A on (5h 41%, reset future), B off; rendered lines (ANSI-stripped) have `wk` at the same column.
  - `TestSwMetersLineAllOffCollapsed`: both off → each line contains `5h off`, neither contains `burn`.
  - `TestCreditGaugesFiveHourOffExhaustedWeek`: off + SevenDay 100% + credits enabled → no panic, wk shown as exhausted as before.
  - web: off account JSON has `"off":true` inside five_hour and is still listed.
- [ ] Step 2: run → FAIL.
- [ ] Step 3: implement; web pages: where a 5h gauge/meter is drawn, render `5h off` (dim) instead of a bar when `five_hour.off`; the picker usage text becomes `5h off · wk N%`; when all accounts in the payload are off, the web may simply drop the burn/5h bar (mirror the TUI rule as far as the page's layout has those concepts).
- [ ] Step 4: `go test ./cmd/ondeck-head/` PASS; gofmt clean.
- [ ] Step 5: commit `feat(meters): show an absent 5-hour window as off`.
