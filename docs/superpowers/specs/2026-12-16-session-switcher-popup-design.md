# Session switcher popup — design

## Why

Returning to the lobby (Cmd+S → `prefix+S`) used to give a beat to pick a
session by hand: each lobby poll ran several tmux execs and was slow enough
to press space. The shared tmux poll (PR #31, 2026-12-01) made ticks nearly
instant, so the conductor now dispatches within a second of arrival and the
user cannot intervene. There never was a deliberate hold; the old pause was
latency.

The user wants to pick a specific session on purpose, from anywhere, without
racing the conductor.

## Goals

- One key (Cmd+Shift+S) opens a popup listing sessions with enough detail to
  identify each; pick one and the client switches there.
- The conductor never moves the client while the popup is open.
- Cmd+S keeps its current meaning (skip to the lobby). Unchanged.

## Non-goals

- A hold-modifier alt-tab: terminals report no key releases.
- Changing conductor timing in the lobby.
- Waking sleeping sessions or creating sessions from the popup (the lobby
  does those).
- The web remote's conductor.

## Anti-goals

- The popup must not open a new race: a conductor move while choosing is a
  failure even if the pick then works.
- Never type into or alter the claude pane of any session.

## Approaches

1. **`claudemux-head switcher` in a `display-popup`** (chosen). A small
   bubbletea list reading the same tmux snapshot the lobby uses, so it can
   show Claude state, timing and prompt, and it can raise a hold the lobby's
   conductor honors.
2. `choose-tree` with a custom format: almost no code, but only sees tmux
   facts and cannot hold the conductor.
3. `fzf` popup from a script: new dependency, weak styling, hold needs a
   separate mechanism.

## Design

**Key.** `bin/claudemux` `open_switchboard` binds root-table `M-S` (what
iTerm sends for Cmd+Shift+S mapped to "Send Escape Sequence: S") to
`display-popup -E -w 80% -h 60% 'claudemux-head switcher'`, using the same
"only if not already bound" grep guard as `prefix+S`. README documents the
one-time iTerm mapping.

**List.** Live claudemux sessions from the shared snapshot (the lobby
excluded; sleepers excluded — my call). Ordered most recently used first by
tmux `session_last_attached`; the current session is listed first, marked,
and the cursor starts on the next row (the session you last left) — so
Cmd+Shift+S then Enter goes back. Each row: family/project color bar and
emoji, session name, state word in the lobby's colors (with DEFER/WAIT
badges), age in state, and the topic or last prompt truncated to width.

**Keys.** `j/k` and arrows move; `M-S` (Cmd+Shift+S again) moves down,
wrapping; Enter switches; Esc/`q` cancels; `/` filters by name, topic or
prompt; digits 1–9 jump-and-switch.

**Switch.** `tmux switch-client -c <popup's client> -t =<name>`. The lobby
conductor sees a manual move — the existing walk-away / paused logic applies
unchanged (escortee snoozed, conductor paused until hand-back).

**Conductor hold.** While open, the switcher sets a server option
`@claudemux_switcher` to `<client><TAB><unix-ts>` (tab-separated), refreshed every second, and
unsets it on exit. The lobby adds `!m.switcherHeld(now)` to the existing
"conductor sits out" condition (`switchboardtui.go` ~L1342); a value older
than 3s counts as absent so a killed popup cannot wedge the conductor. The
lobby reads the option through its existing poll, like the conduct request.

## Left to the builder

Exact column widths and truncation, popup size tuning, test layout (pure
row-ordering and hold-staleness tests; golden render test in the style of
`swaccounts_golden_test.go`).
