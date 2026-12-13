# Wide web remote that looks and drives like the terminal switchboard

Date: 2026-12-12 · Status: draft for approval (builder check done)

## Intent

The wide (desktop, ≥1200px) web remote today is its own design: a card
sidebar, a large screen panel, and suggestion buttons below
(`docs/screenshots/remote-desktop.png`). Michael wants it to be the iTerm
switchboard in a browser (`docs/screenshots/lobby.png`): same look, same
keys. Two things come from the web remote and stay: Haiku's suggestion
buttons, and conducting through the queue from the browser.

Why: one mental model across terminal and browser. A key you already know
from iTerm does the same thing in the browser.

## Goals

- **Look:** a dark, monospace, terminal-styled page that matches the
  switchboard. That covers the title line with the CONDUCTING/standby badge,
  the per-account 5h/burn/week meter rows, the session rows, and the
  `closing` / `deferred` divider rules. Each row has two lines: emoji, name,
  PR + check mark, account, topic, state emoji + state, elapsed time,
  context bar + %, model, and a FIRST/WAIT/CONFIRM/SLEEP tag on the first
  line, and the detail line under it. Family rows are indented with the tree
  glyphs and the left family bar. Below the rows sits the preview box with
  the selected session's screen, and at the bottom the status line
  (`conducting · N waiting · N closing · N deferred`) and the key footer.
  Session colors and state colors match the TUI's.
- **Two views, like the terminal:**
  - *Switchboard view:* the list above.
  - *Session view:* what Enter or the conductor "jumps" to. It has a head
    line styled like the session head (state, time, parent, PR, branch,
    context, the topic/summary line), then the live screen as the main body,
    then the suggestion buttons and quick replies, then the reply box. In
    other words, the current web session panel re-skinned in the same
    terminal style.
    The context excerpt (2026-12-04-remote-context-excerpt-design.md,
    "since your last message") stays in the session view, restyled.
- **Keys mirror the terminal exactly.** The browser adds keys only where
  the terminal has nothing to copy.
  - Switchboard view (from `switchboardShortcuts` and the TUI's key
    handling): `space` conduct/standby · `j/k/↑↓` select · `enter` open
    the selected session (waking a sleeper first, as the lobby does) ·
    `esc` back to the last session · `v` show/hide preview · `p` toggle
    FIRST · `/` find by name or PR # · `n` new · `N` new, account first ·
    `d` defer / undefer with a reason · `D` edit blocker · `s` sleep, or on
    a sleeper wake+undefer · `S` sleep and edit the blocker, or on a sleeper
    edit its blocker · `X` forget a sleeper (press twice) · `?` keys ·
    `R` reload the page. `^R` (reload all heads) and `q` are left out.
  - Session view (from `headShortcuts`): `space` conduct/standby ·
    `s`/`S` sleep · `d`/`D` defer/blocker · `p` go to the parent session ·
    `x` wrap up (`/done`), then `x` again when ready closes it ·
    `X` direct close (press twice; the remote's force end) · `c` restart
    Claude (c resume / n fresh / Esc cancel) · `?` keys. Browser-only
    additions: `1–9` choose a dialog option or a suggestion button ·
    `esc` skip / back to the switchboard (see below) · `tab` focus the reply box (Esc
    leaves it) · `j/k` next/previous session (kept from today's web).
    The head's `t` (shell), `r` (pin tab), `u` (refresh summary) and `R`
    are left out; `u` could be added later if the API grows a refresh.
- **Conducting follows the lobby's rules (option A, chosen by Michael;
  "iterm rules are better").** The browser has its own conductor,
  independent of the lobby's, so the iTerm client never moves because of the
  browser. Space toggles it between CONDUCTING and standby, shown in the same
  badge. Its *rules* are the lobby's (`swconductor.go`), ported to the page's
  JS, replacing today's `pickCurrent` pinning:
  - queue order is the lobby's (FIRST, then closing, then oldest), as the
    queue API already ships it;
  - a session opened by hand (enter, click) is watched like the lobby's
    manual jump: once it is answered and handed back to Claude, conducting
    resumes and moves on (no permanent pin);
  - `d` on the session in view moves on;
  - a sole session in the fleet holds rather than bouncing to the list;
  - Starting and `#stay` turns are holds, not hand-backs;
  - snoozes (skips) are released the way the lobby's `releaseSnoozes` does;
  - a draft in the reply box still holds the screen, as today;
  - when nothing is waiting, the switchboard view shows.
  This applies to **both** layouts: one conductor in the page. The phone
  keeps its look and buttons; its Skip and Back-to-queue buttons map to the
  same snooze/leave semantics.
- **Every conductor move is announced with the train, as in iTerm**
  (Michael, 2026-12-13: "the conducting needs to be more obvious. we've got
  the train in CLI land, but on the web it has just been switching"). When
  the conductor (not the user) takes the view to a session, a centered
  arrival card overlays the page. It shows the same locomotive art as
  `swBannerTrain` (`banner.go`), the topic with the project-colour `▌`
  gutter, `<name> · escorted by claudemux`, and `model · N% context`, as
  `renderBannerCard` does. It holds for 2s (`swBannerHold`) or until the
  first key or click. Like the tmux popup, that first key only dismisses
  the card and does nothing else, so a digit pressed in surprise can't
  answer a session you didn't know you had landed on. No card for manual
  opens or for the return to the switchboard (`swWantsBanner`). It works
  in both layouts; on the phone a tap dismisses it. Also, while
  conducting, the session view's head line carries a persistent
  `CONDUCTING → <name>` badge, so it is always clear who put you there.
- **`esc` in the session view is skip, as in iTerm (2a).** It snoozes the
  waiting episode in view; if conducting, the conductor goes straight to the
  next waiting session, and the switchboard shows only when nothing else is
  waiting. In standby, `esc` just returns to the switchboard view. To look
  at the list while sessions wait, press `space` (standby) first.
- **Fix the switchboard's stale help line:** `switchboardShortcuts` says
  `p Toggle preview`; the code has `p` = FIRST and `v` = preview. Make the
  help say `v Toggle preview · p First (front of the queue)`.

## Non-goals

- The phone layout (<1200px) keeps its current design and keys.
- No shared conduct state with the lobby (option B was rejected).
- No browser shell (`t`), tab pinning (`r`), or fleet-wide head restart (`^R`).
- No change to the read-only teammate status page.

## Anti-goals

- Must not make the iTerm client move, or flip the lobby's standby.
- Must not lose the safety behaviour the web remote has built up: the
  episode checks on send/key, the undo window, the confirms on force end,
  draft holding, the answered/skip holds, the gone/vanished handling.
  This is a re-skin plus key map, not a rewrite of the send path.
- `s` must never send anything to Claude: it is sleep, as in iTerm. Today's
  web `s` = skip goes away (in the terminal you skip by going back to the
  lobby: `esc`).

## Constraints

- One static page, `cmd/claudemux-head/webremote.html` (~3000 lines,
  vanilla JS, no build step), served by `webremote.go`. Keep it that way.
- The queue API (`GET /api/remote/queue`) already carries the lobby's queue
  order (priority included, via `conductQueue`/`waitingQueue`), budgets,
  accounts and per-session fields. Missing for the terminal rows and keys:
  - per-session `priority` (FIRST) and `account` fields;
  - a POST to toggle priority (`priorityArgs` / `@claudemux_priority`);
  - a POST to forget a sleeper (the lobby's `X`);
  - session-view `c` (restart Claude) and `x` wrap-up: the head already
    implements both. Sending the head pane the key (as `^R` sends `R`) is
    likely the cheapest route; the builder decides. `x`'s first press can
    map to the existing `/done` path if that is equivalent.
- The detail line under each row should be the same text the TUI draws
  (`swDetailLine`: blocker, closing reason, topic · summary · prompt).
  It is better computed server-side and shipped as a field, so the two
  cannot drift.
- Colors come from the TUI's lipgloss styles. The page needs both a dark
  theme and a light theme; the terminal look is dark-first. A light variant
  that keeps the monospace layout is acceptable.

## Approaches considered

1. **Re-skin the existing wide layout in place (chosen).** Keep the page's
   state, polling, conductor and send code. Replace the wide CSS and the
   wide render paths (sidebar → full-width switchboard rows; session panel →
   session view), and swap `onShortcut` for two key maps, one per view.
   Lowest risk to the hardened send/undo/hold logic. The one deliberate
   logic change is the conductor's rules (ported from `swconductor.go`).
2. **Render the TUI itself in the browser** (ship the bubbletea View output
   as ANSI and draw it with a terminal emulator). It would look identical,
   but the suggestion buttons, clicks and the reply box would have to be
   bolted onto a canvas, and the lobby's model is per-terminal, not per
   browser. Rejected.
3. **A separate new page for wide.** Clean slate, but it duplicates the
   conductor, holds and send safety that took many review rounds to harden.
   Rejected.

## Left to the builder

- The exact CSS (font stack, cell metrics) for the terminal look.
- Whether the preview box polls the same session endpoint as the session
  view (likely yes, at the existing detail cadence).
- How `c`'s sub-prompt (resume/fresh/cancel) is presented: a small inline
  prompt in the head line is closest to the terminal.
- Mouse support: rows clickable (open), suggestion buttons clickable, as
  today.
- Tests: Go tests for the new API fields and endpoints. For the page,
  extend whatever JS checks exist; otherwise verify in a browser against a
  live lobby, and refresh `docs/screenshots/remote-desktop.png` using the
  scripted demo fleet (commit 6044ee3).
