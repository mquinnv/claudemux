# Switcher as a command palette, on Cmd+S

## Goal

The session switcher becomes a Cmd+K-style palette and takes over Cmd+S.
Typing narrows a list that holds both sessions and actions. The switchboard is
reached with Cmd+S then Space, or by typing its action.

## Behaviour

### Keys

- **Cmd+S opens the switcher.** Cmd+S already sends `prefix S` (README
  mapping), so only the tmux binding changes: `prefix S` runs
  `ondeck-head switcher --open …` instead of `switch-client -t =switchboard`.
  No terminal remap.
- **Cmd+Shift+S is dropped from the docs** (the macOS terminal-mapping column
  goes). The tmux `M-S` binding stays as an alias for the same popup: it costs
  nothing, and on Linux/WSL Alt+Shift+S is the one-chord way in.
- **Type-to-filter from the first key.** No `/` mode. Printable keys
  (including `/`, `#`, digits, letters, `j`, `k`, `n`, `q`) go into the query.
- **Space** as the first key with an empty query = go to the switchboard
  (same as today's Cmd+S: a walk-away, the conductor snoozes the session left
  — do NOT send a back request). Space with a non-empty query is a literal
  space in the query.
- **⌫**: with an empty query AND nothing typed since the popup opened = back
  (existing `switcherBack`, unchanged). Otherwise it edits the query (deleting
  past empty does nothing). Forward-delete: same rule.
- **Enter** runs the highlighted row (session: switch; action: run it).
- **↑/↓, Ctrl+P/Ctrl+N, Shift+Tab/Tab** move. **Esc** closes (if the query is
  non-empty, Esc first clears it; a second Esc closes). **Ctrl+C** closes.
- **Alt+1…Alt+9** jump to visible session row 1–9 (replaces bare digits, which
  are now query text — `311` must still find PR #311).
- **Cmd+S again inside the popup moves down.** Inside a popup tmux does not
  interpret the prefix, so the popup receives the prefix byte then `S`. The
  switcher learns the prefix at start (`tmux show-options -gv prefix`, e.g.
  `C-a` → bubbletea `ctrl+a`; also `prefix2` if set) and treats
  prefix-then-`S` as "move down". The prefix key alone is swallowed (never
  typed into the query); prefix followed by anything else is ignored. `alt+S`
  (M-S) also moves down, as today.
- Removed: bare `j`/`k`, `q`, `n`/`N`, `1`–`9`, `/` as commands.

### Rows

- **Empty query:** sessions only, ordered as today (current first, then
  last-attached), cursor on the previous session. Header line, faint:
  `Switch — type to search sessions & actions · ␣ switchboard · ⌫ back to <prev> · esc`
  (the `⌫ back to` part only when there is a previous session; truncate to width).
- **Non-empty query:** two groups, each with a faint one-line label:
  `Sessions` then `Actions`. A group with no matches is omitted. Cursor goes
  to the best-scoring row overall (ties → sessions).
- **Session matching:** fuzzy (subsequence, case-insensitive) on the name;
  plain substring on topic and last prompt; PR number via `swFindPRRank` as
  today. Score: name fuzzy score (word-start and consecutive bonuses) beats
  topic/prompt substring; within equal score, keep last-attached order.
- **Action matching:** fuzzy on the label and a few keywords per action.
- `no other sessions` / `loading…` / error lines as today.

### Actions (first version)

| Label | Keywords | Does |
|---|---|---|
| `Back to <prev>` | back, return, previous | `switcherBack` (only listed when there is a prev) |
| `New session` | new, create, project | today's `n` (`switcherNewSession(client,false)`) |
| `New session — choose account` | new, account | today's `N` |
| `Reopen a closed session` | reopen, restore, closed, undo | new request verb → lobby opens its reopen picker (`openReopenPicker`), client moved to the lobby |
| `Open switchboard` | switchboard, lobby, board, home | switch client to `=switchboard` (walk-away, like Space) |
| `Pause conducting` / `Resume conducting` | conduct, standby, pause, resume | publish `conductRequestValue` (the head's space path) and close; label reflects current mode read from `@claudemux_conducting` (see conductpub.go for the published mode) |

Reopen: extend `newrequest.go` with a third verb (e.g. `reopen`), parsed by
`parseNewRequest` (or a sibling) and applied in the lobby where the new-request
is applied today: call `openReopenPicker` (respecting the same guards as `u`).

### Popup sizing

`switcherPopupSize` is computed at open and tmux cannot resize a popup, so the
height must hold the tallest list typing can produce: header + max(sessions,
sessions-less-one + actions + 2 group labels) + query slack, capped as today.
Width must fit the action labels too.

### tmux binding (bin/ondeck, `open_switchboard`)

- `prefix S`: today it is bound only when unbound. Change to: bind when
  unbound OR when the existing binding is ondeck's old one
  (`switch-client -t '=switchboard'` / `=switchboard`) OR already ours
  (`switcher --open`). Leave a user's own binding alone. Bind it to the same
  run-shell line as M-S.
- `M-S`: unchanged logic (alias).
- Update the long comments accordingly.

### Type-ahead gap — measure, don't guess

Keys pressed between the binding firing and the popup appearing go to the pane
underneath (Claude's prompt). Measure the time `switcher --open` spends before
it calls `display-popup` (listing + sizing) against the live tmux — read-only
listing commands only; do NOT open a popup on the user's client. Report the
numbers. If it is over ~60 ms, report back rather than inventing a mitigation.

## Docs

README: switcher sections (lines ~93 and ~411), the keyboard-shortcuts section
(~558: Cmd+S now opens the switcher; drop the Cmd+Shift+S column/instructions
for macOS; keep the Linux Alt+Shift+S note), the lobby skip description
(Cmd+S then Space now). Lobby `?` help if it mentions Cmd+S/Cmd+Shift+S.

## Tests

- Fuzzy matcher: subsequence, word-start ranking (`nse` → "New session",
  `bjxp` → `beejax-platform` above `beejax`), case-insensitive, no match.
- Query keys: letters/digits/`/`/`#` append; `311` finds PR 311; Space first
  → switchboard fn called, Space later appends; ⌫ on fresh empty → backFn;
  ⌫ after typing then clearing → no backFn; Esc clears then closes;
  Ctrl+N/P, Tab, arrows move across groups; Alt+digit jumps; prefix-then-S
  moves down and types nothing; lone prefix types nothing.
- Groups: labels shown only with a query; empty group omitted; cursor on best
  match; ties prefer sessions; `n` puts New session on top; `swi` finds Open
  switchboard.
- Each action calls its fn with the right args (injectable fns like `newFn`).
- Conduct action label follows the published mode.
- Reopen request: value/parse round-trip; lobby applies it once
  (dedup), respecting `u`'s guards.
- Popup sizing holds the action rows.
- bin/ondeck: if launcher tests cover bindings (launcher*_test.go), add cases:
  old ondeck `prefix S` binding is replaced; a user binding is kept.
