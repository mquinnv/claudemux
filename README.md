# ondeck

Most tools for running many Claude Code sessions show you a list, and you go and look.
ondeck takes you there. When a session needs you, your terminal moves to it. Answer,
and it moves to the next.

Each session runs in its own tmux workspace: Claude, a shell, and a status bar above
them. One lobby watches them all and keeps the queue. It needs tmux and Claude Code,
on macOS, Linux or Windows through WSL2. [Install](#install) also covers the shell
installer and building from source.

```bash
brew install mquinnv/tap/ondeck     # or see Install below
ondeck ~/src/my-project             # a session for one project
ondeck                              # the lobby
```

**Is it safe to try?** It runs on your machine and starts the `claude` you already use,
with your own login. Nothing listens on the network until you set `web.listen`. A
project's own `.project.yml` cannot run a command or read a secret until you
[approve it](#project-approval). The paid extras, one-line summaries and suggested
replies, use your `ANTHROPIC_API_KEY` if one is set (see [Billing](#billing)). For the
full list, see [What leaves your machine](#what-leaves-your-machine).

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/lobby-light.png">
  <img src="docs/screenshots/lobby.png" alt="The switchboard: every session's state, PR, account and context on one screen">
</picture>

### Why this one

The popular tools I checked notify you or give you a key to press. ondeck moves your
terminal for you, in a fixed order: marked sessions first, then ones finishing up,
then the longest waiting. Move yourself and it stops until you return to the lobby.

- **Hand work to another repo.** When a session finds work that belongs in a different
  project, Claude opens a new session there, under that repo's own `CLAUDE.md` and hooks,
  and sends it a written brief. With nothing else to do, the first session steps out of
  your queue, and picks up again when the second one reports back.
  [More](#hand-work-across-repos).
- **Defer** does the same for anything else a session is stuck on: a review, a build, a
  person. Link it to another session and it clears itself when that one is done, nudges
  Claude to check the result, and wakes the session if it was asleep.
  [More](#deferring-sleeping-and-closing-sessions).
- **The terminal, a phone, a desktop browser and Even G2 glasses** walk the same queue,
  served from your own machine over Tailscale. The phone and browser also work through a
  Cloudflare Tunnel, behind a Cloudflare Access sign-in.
  [Phone and browser](#answering-from-your-phone), [glasses](#glasses-remote),
  [ways in](#reaching-it-tailscale-and-what-else-works).
- **A read-only status page** lets coworkers see what every session is working on,
  without being able to touch any of them. [More](#sharing-the-fleet-on-the-tailnet).
- **Work and personal Claude accounts** run side by side, with 5-hour and weekly meters
  for each. When your default account is at its limit, the new-session picker starts on
  one that still has room. [More](#multiple-claude-accounts).
- **New sessions start on the model you set.** Claude Code keeps your last `/model` pick
  for every later session, so one forgotten `/model fable` can burn your week.
  `launch.model` pins every new session back to your usual one.
  [More](#configuration).
- **1Password built in.** Name a 1Password Environment in a project's config and its
  secrets load into the session when it starts, with no `.env` file on disk.
  [More](#1password).

For a few sessions and no setup, Claude Code's own agent view may be enough. For agents
besides Claude, native Windows, or a phone app with push notifications, other tools
fit better.

### See every session at a glance

The switchboard lists the whole fleet: what each session is doing (working, idle,
asking a question, stopped on a permission prompt), how long it has been that way,
its context use, model, account and pull request with CI and review status. Sessions
that one session handed off to another are drawn as a family under it, and the box at
the bottom previews the selected session's screen.

### The conductor brings you to whoever needs you next

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/arrival-light.png">
  <img src="docs/screenshots/arrival.png" alt="The arrival card over a session the conductor just brought you to: the session now up, the one on deck, its topic, model and context">
</picture>

Leave the lobby conducting and it carries your terminal to the next session waiting on
input, and on again once you answer. Each arrival shows a card for two seconds: the session you landed in, the one on deck
after it, and what it is working on.

### Jump anywhere, and undo a close

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/switcher-light.png">
  <img src="docs/screenshots/switcher.png" alt="The session switcher popup over a session, most recently used first">
</picture>

**Cmd+S** opens a switcher over whatever you're doing, most recently used first,
each session with its pull request and CI status as in the lobby. It is a command palette:
type to narrow it to sessions by name, topic or PR number and to actions such as
**New session**, **Reopen a closed session** or **Open switchboard**, then `Enter`. `Space`
takes you to the lobby, and `⌫` (delete) goes straight
back to the session you were just on, for the thought that arrives as the conductor moves you on;
the session it moved you to keeps its place in line. The conductor holds still while it is open.
In the lobby, `/` finds a session by name or PR number, `c` packs the list to one line a
session, and `u` lists the sessions you
closed in the last 7 days and reopens one on the same conversation.

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/reopen-picker-light.png">
  <img src="docs/screenshots/reopen-picker.png" alt="The lobby's list of recently closed sessions">
</picture>

### Every session has a status bar

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/session-head-light.png">
  <img src="docs/screenshots/session-head.png" alt="A session: the head above Claude and a shell">
</picture>

Above each `claude` pane, the head shows the state and how long it has run, the
handoff parent, the session's PR, the branch, context and rate-limit meters, and a
one-line summary of the topic and what is happening now, written by Haiku from the
transcript.

### Hand work across repos

You are in one repo and the bug turns out to live in another. Ask Claude to hand it off,
or let it decide to: the bundled `ondeck-handoff` skill opens a session in the other repo
and sends it a brief with the goal, the evidence, the limits and what to report back. That
session runs with its own `CLAUDE.md`, hooks and worktree, which a subagent would not.

When the first session has nothing else to do, it leaves your queue with a `WAIT` badge.
The second one reports to it directly, and it carries on from there. If no report comes,
ondeck notices that the second session stopped or closed, and tells the first to go and
look. The lobby draws them as one family, and handoffs can chain.
[How it works](#the-handoff-skill).

### Blocked work stays out of the way, then comes back

Defer a session (`d`) and the conductor never takes you there. Link the defer to
another session and it clears itself once that session is done, typing a short nudge
into Claude (if it is idle at an empty prompt) to go and check the result. Sleep a
deferred session (`s`) to shut its tmux session down entirely: it keeps a row in the
lobby, and comes back on the same conversation when you wake it, or on its own once
the session it is waiting on finishes.

### A reboot doesn't lose your sessions

Each session keeps a small record of itself. After a crash or an OS update, the first
lobby you open offers to bring back everything that was running, each on its own
conversation, directory and account.

### Answer from your phone, or your glasses

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/remote-desktop-light.png">
  <img src="docs/screenshots/remote-desktop.png" alt="The remote on a desktop browser: the switchboard's session view, with the live screen, suggested replies and the same keys">
</picture>

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/remote-phone-light.png">
  <img src="docs/screenshots/remote-phone.png" alt="The phone remote answering a permission prompt" width="300" align="right">
</picture>

The lobby can serve a remote over your tailnet
([other ways in](#reaching-it-tailscale-and-what-else-works)): the same waiting queue,
a live view of each session's screen, answer buttons for questions and permission prompts, and
suggested replies drafted by Haiku. It is laid out for a phone held in one hand. On a desktop browser it shows
the switchboard itself, with the same keys as the terminal, and announces each conductor
move with the same arrival card. A companion app for Even G2 glasses walks the same
queue with a ring tap. Teammates can get a read-only status page instead, which cannot
type into anything.

<br clear="right">

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/web-status-light.png">
  <img src="docs/screenshots/web-status.png" alt="The read-only status page a teammate sees">
</picture>

### Several Claude accounts, one fleet

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/new-session-picker-light.png">
  <img src="docs/screenshots/new-session-picker.png" alt="The new-session picker starting on the account that still has headroom">
</picture>

Pin each session to an account (say work and personal), or have each new session take the account with the most headroom (see `select` under [Multiple Claude accounts](#multiple-claude-accounts)); see 5-hour and weekly meters
for every account in the lobby, and start new sessions from the lobby with `n` or from the remote's New picker, whose
Account row offers the same choice. When the default account is at its limit, either
picker starts on one that is not.

### Light and dark

The lobby and the switcher follow your terminal's theme, including when the system
changes it while they are running. The status page and the remote follow the browser,
with a toggle for auto, light or dark. The screenshots on this page follow your GitHub
theme. They show an invented demo fleet, made by [`scripts/demo`](scripts/demo/README.md).
This is the lobby in each:

| Light | Dark |
|---|---|
| ![The switchboard on a light terminal](docs/screenshots/lobby-light.png) | ![The switchboard on a dark terminal](docs/screenshots/lobby.png) |

## What it is

A tmux workspace for [Claude Code](https://claude.com/claude-code) sessions. Two pieces
that ship together:

- **`ondeck`** — the launcher. Point it at a project and it builds a tmux session for
  it: `claude`, a shell, and a status pane above them.
- **`ondeck-head`** — that status pane. It tails the session's JSONL transcript and
  renders a compact bar showing session state (idle / working / waiting on you), token
  and rate-limit meters, the session's first and most recent prompt, and an
  LLM-generated one-line summary of what the session is doing right now.

You run `ondeck`; `ondeck-head` is what it draws.

## The pane model

`ondeck some-project` creates a tmux session laid out like this:

```
┌────────────────────────────────────────┐
│ ondeck-head                   (5 rows) │
├─────────────────────────────┬──────────┤
│                             │          │
│ claude                      │  shell   │
│                             │  (30%)   │
└─────────────────────────────┴──────────┘
```

`ondeck-head` gets a fixed-height pane across the FULL width of the top (it re-pins
itself on every resize), `claude` runs below it, and a shell takes the right 30%
of the remaining width, spanning that remaining height — it sits beside `claude`, not
beside the head.

That 30% is the default, not a fixed quantity: `launch.shell_size` resizes the shell pane
and `launch.shell_command` gives it something to run instead of a bare prompt — both
settable per project. See **Sizing the shell pane** and **Running something in the shell
pane** below.

The head's height is not a setting of its own — it is however many rows its **context
rows** need. Four are always there (state line, meters, and the `topic`/`now` pair);
`head.show_last` adds the newest prompt below them and ships **on**, `head.show_first`
adds the session's opening prompt at the bottom and ships **off**. So a default session
gets 5 rows, and turning `show_first` on gets you 6 — the row and the line to draw it in
arrive together, with nothing to keep in step by hand. See **Configuration** below.

The head and `claude` panes **run their program directly** — they are not shells with a
command typed into them, so a new session never shows a prompt or an echoed command. Two
consequences: exiting `claude` closes its pane instead of dropping you at a prompt (the
shell pane is there for that), and a pane whose program *fails* is kept on screen with its
error rather than vanishing.

In a project with an `op_env`, the `claude` pane shows a waiting screen until the
secrets are loaded; see [1Password](#1password).

### Layouts

The arrangement above — `shell-right` — is the default of four layouts. Pick one with
`ondeck setup`, an interactive picker that shows all four as diagrams and writes the
choice to `launch.layout` in `config.yml`:

- **`shell-right`** (default) — head across the top, `claude` below it, shell to the right.
- **`no-shell`** — head across the top, `claude` below it, no shell pane at all.
- **`shell-bottom`** — head across the top, `claude` in the middle, shell full-width at
  the bottom.
- **`head-bottom`** — `claude` and the shell side by side on top, head full-width at the
  bottom.

The first time you launch `ondeck` — bare, or pointed at a directory — with no
layout chosen yet, `setup` runs automatically before the session opens. Cancelling it
(or a save failure) isn't fatal: the launch continues on `shell-right`, and you can run
`ondeck setup` again whenever you want to change it.

### Sizing the shell pane

`launch.shell_size` in `config.yml` sets how much of the split the shell pane takes —
`"40%"` of the space being divided, or `"80"` for an absolute count of columns or rows.
Unset means the layout's own default: 30% beside `claude`, 20% below it.

One setting, because there is one thing being sized. It's a *width* in `shell-right` and
`head-bottom` and a *height* in `shell-bottom` — the layout already decides which
dimension "how big is the shell pane" means, so a second key would always leave one of
the two inert. `no-shell` ignores it.

A project overrides it with `shell_size:` in its `.project.yml`. A value that isn't a
positive count with an optional `%` is rejected: in `config.yml` at startup, by name, the
way every other bad key is; in a project file — which never passes through that check —
it's ignored, and the next source down applies, so one project's typo can't throw away
your global setting.

### Running something in the shell pane

`launch.shell_command` gives the shell pane a command to run at launch instead of coming
up at a bare prompt — a dashboard, a log tail, a watcher. It's a command *line*, so flags,
quoting and substitutions are yours to write:

```yaml
launch:
  shell_size: 40%
  shell_command: gh-hud
```

Set it per project with `shell_command:` in `.project.yml`, which is where a
project-scoped invocation belongs:

```yaml
shell_command: gh-hud --repo mquinnv/ondeck
```

**The pane is still your shell.** The command runs, and when it exits — you quit it, it
finishes, it was never installed — you're left at a normal prompt in the project
directory, with whatever the command printed above it. Ctrl-C quits the command, not the
pane; the pane closes when you exit that shell, exactly as a shell pane always has.
Nothing is typed into a prompt to make this happen, so there's no echoed command to watch
scroll past at launch.

The command is parsed by `sh`, not by your login shell, so write it in POSIX syntax even
if you live in fish. In a project with an `op_env`, it starts after the 1Password
unlock, alongside `claude`, so that it has the secrets in its environment.

A `shell_command` in `.project.yml` runs only once you have approved it for that
project (see [Project approval](#project-approval)). Your own `launch.shell_command` in
`config.yml` never asks.

## The switchboard

Run `ondeck` with no arguments to open a **switchboard** (`ondeck switch` does the
same thing, explicitly): a full-screen lobby session that watches
every ondeck session and automatically carries your tmux client to whichever one
is waiting on input — Claude's turn ended, or it asked you a question — sessions you've
put first (`p`, see below) ahead of everything, then sessions about to close (ready to
tear down, then a wrap-up waiting on an answer), then oldest first,
skipping any session you've deferred (see **Deferring a session** below).
Answer, and it moves you to the next waiting session; when nothing waits, you're
returned to the lobby — unless the session you're in is the only one there is, in
which case you stay put. A lobby whose entire fleet is the session you were just
carried out of has nothing to show you, so the conductor holds instead. The moment
a second session starts waiting, it collects you as usual.

It never fights you for the client: switch away manually and it pauses until you
come back to the lobby. A session you deliberately walk away from isn't re-queued
until it starts waiting again for a new reason.

Sending a prompt is what hands a session back and frees the conductor to carry you
on. Commands Claude Code answers by itself — `/clear`, `/model`, `/context`,
`/status` and the like — are not that: they leave the session waiting on you, so
you stay where you are. Clearing a session to start fresh in it doesn't eject you
from it, even though `/clear` starts a new session id and the pane reads `Starting`
for a beat while the new transcript appears — the conductor holds through that too.

**Staying for one prompt: `#stay`.** Put `#stay` anywhere in a prompt and sending it does *not* free the conductor to carry you on: you stay in the
session while Claude works that turn, and when the turn ends you're still there,
waiting on yourself as usual. It's one-shot — the next prompt you send without the
marker hands the session back normally. The marker counts only as a whole word
(any case: `#stay`, `#Stay`, `#STAY`) outside code, so a markdown heading
(`# Stay`), `#stayed`, a URL fragment (`page#stay`), a backtick-quoted
`` `#stay` `` or a `#stay` inside a fenced code block (a pasted log) never
trigger it. Claude sees the marker too (Claude Code lets nothing rewrite a prompt)
and reads it as the tag it is. (Avoid starting a prompt with it: some Claude Code
versions take a prompt that starts with `#` as a memory note rather than a
prompt.) While such a turn runs, the
lobby's status line reads `staying on <session> (#stay)` and the session's status
pane shows `⏸ #stay` in place of `⏵ conduct`. Deferring the session still carries
you out, and walking away yourself still counts as walking away. To stay put across
many prompts, switch the conductor to standby (`Space`) instead.

Answering one of Claude's questions with **Chat about this** works the same way
without the marker: Claude picks the turn back up to ask what you want to discuss,
and that turn is a `#stay` turn, so you aren't carried off just as you asked to talk.
Your next prompt hands the session back as usual.

So does running a shell command with `!`. You typed `!gh pr list` to look at
something, and Claude replies to the output, so the session does go busy for a
moment — but that turn is a `#stay` turn too, and you're still there to read what
the command printed. Again, your next prompt hands the session back.

Every escorted arrival is announced: a small popup names the session you just
landed in and the one on deck after it, with what it's working on and which model
is driving at what context. It closes after two seconds or on your first keypress,
so a switch is never a silent teleport.

```
╭──────────────────────────────────╮
│  NOW UP    acme-api              │
│  ON DECK   mobile-app   +2 more  │
╰──────────────────────────────────╯
▌ backfill account regions
opus 5 · 38% context
```

ON DECK is the next session in the conductor's queue, and `+2 more` counts the
ones after it. With no one else waiting it reads `no one waiting`. The session
name and topic wear the project's color, so you recognize where you've landed
before you've read a word of it. Facts the session hasn't published yet are left
out rather than shown blank. Manual jumps (`Enter` on the lobby) skip the card —
you chose where you were going.

`conductor.banner: train` brings back the older card, a locomotive pulling in
over the topic, `acme-api · escorted by ondeck` and the stats line.
`conductor.banner: none` shows no card at all.

The iTerm2 tab color follows you as you're carried between sessions — each
session paints its project color, and sessions without one (the lobby included)
reset the tab to the terminal default.

To **skip** a session you don't want to answer right now, jump back to the lobby:
**Cmd+S** then `Space` (the switcher's way to the switchboard; typing `switchboard`
and `Enter` does the same). The skipped session is
snoozed and the conductor carries you to the next waiting one. A snooze only
says "someone else first": the moment every session is busy, deferred, or
snoozed, all snoozes are released and the conductor carries you back through
the skipped sessions in the usual order. To stay out of a session, defer it.

**Cmd+S** opens a session switcher popup over whatever you're doing, listing every
session most-recently-used first, with its pull request beside its name in the lobby's
glyphs and colours (`#311 ✓`; the number alone until a head has cached its status). The popup is sized to fit the list and centered, drawn in
your terminal's own colors, light or dark. `ondeck switch` binds it to `prefix + S`, which
is what Cmd+S sends (see [Keyboard shortcuts](#keyboard-shortcuts-in-your-terminal)), and to
`M-S` (Alt+Shift+S) as well; either key is left alone if you've bound it yourself, and a
binding from an older version, including the old `prefix + S` jump to the lobby, is updated.

The popup works like Cmd+K in other apps: every key you type goes into a search, from the
first one. With nothing typed it lists the sessions; once you type, it shows the matching
**Sessions** (by name, fuzzily, so `bjxp` finds `beejax-platform`; by topic or last prompt;
or by PR number, `311` or `#311`) and then the matching **Actions**, with the best match
highlighted:

| Action | Finds it | Does |
|---|---|---|
| Back to *previous* | `back`, `return` | what `⌫` does on an empty search, below |
| New session | `n`, `new` | the lobby's new-session picker, as its `n` |
| New session — choose account | `N`, `account` | the same picker on the account list, as `N` |
| Reopen a closed session | `u`, `reopen`, `undo` | the lobby's reopen picker, as its `u` |
| Open switchboard | `switchboard`, `lobby` | the lobby, as `Space` |
| Pause / Resume conducting | `conduct`, `pause` | flips the conductor, as `Space` in the lobby (offered while the lobby runs) |
| Next waiting session | `next`, `skip` | skips this session (snoozed, as a walk-away) straight to the next one the conductor would pick, or the lobby when no one waits, without stopping at the lobby |
| Restart all heads | `Ctrl+R`, `restart`, `heads` | the lobby's `Ctrl+R` |
| Emit @*event* | `emit`, `event`, `@` | `ondeck emit event`, listing every known event (waited-on first) with who it releases; `@name` for a name no one knows yet offers `Emit @name (new)` |
| Stay here for the next prompt / Cancel stay | `stay`, `#stay` | the next prompt you send here counts as `#stay`, as if you had typed it; the head's chip reads `⏸ #stay next` until then. One-shot, and forgotten after 30 minutes unused |
| Defer / Undefer this session… | `d`, `defer` | opens the lobby's defer prompt for this session, as its `d` |
| Sleep this session… | `s`, `sleep` | opens the lobby's sleep prompt, as its `s` (`S`, for a deferred session, edits its blocker too) |
| Edit this session's blocker… | `D`, `blocker` | the lobby's `D`, offered on a deferred session |
| This session: first in line / not first | `p`, `first` | the lobby's `p` |
| Wrap up this session | `x`, `done`, `wrap` | the status pane's first `x`: the head types the wrap-up, or says on its chip why not |
| End this session | `x`, `end`, `quit` | the final `x`, offered only once the wrap-up is ready to close and claude is at rest |
| Wake *sleeper*… | `wake`, the name | the lobby's wake prompt for a sleeping session |

The single letters are the lobby's and status pane's own keys. Typed alone they select that
action, here and in the `→` list below, ahead of any session name; type a second letter and it is
a search again. `Ctrl+R` runs at once, as it does in the lobby.

The lobby actions (prompts, next, restart, conduct) are offered only while a lobby is running
to carry them out; the prompts take you to the lobby with that session selected and its prompt
open.

`→` on a session row (the highlighted one shows a faint `→`) opens that session's own actions in
place, filtered by typing like the main list; `←` or `Esc` goes back with your search as it was:
**First in line** / **Not first** (the lobby's `p`), **Defer…** / **Undefer…** and **Edit blocker…**
(`d`, `D`), **Stay for its next prompt** / **Cancel stay**, **Sleep…** and **Sleep, edit
blocker…** (`s`, `S`), **Wrap up (/done)** and, when the wrap-up is ready, **End session** (the
status pane's `x`, decided by that session's head), and for a session with a pull request **Open PR
in browser** and **Copy PR link** (macOS).

While a deferred session is highlighted, or an action on a deferred or sleeping one, its blocker
shows under the list (`blocked on: …`).

`Enter` runs the highlighted row, `↑`/`↓` (or `Ctrl+P`/`Ctrl+N`, `Tab`/`Shift+Tab`) move,
`Alt+1`–`Alt+9` jump straight to a session row, and pressing Cmd+S again moves down. `Esc`
clears the search, and a second `Esc` closes the popup. `Space` on an empty search takes you to
the lobby, the way to skip a session. `⌫` (the Mac's delete key, or forward-delete) on a popup
you haven't typed in goes straight back to the previous session, whatever the highlight, and
the header names it (`⌫ back to acme-api`); once you've typed, it only edits the search.
Going back this way is not a walk-away: the session the conductor had just brought you to
is not snoozed, and keeps its normal place in line for when you hand the other one back. In the
lobby, `⌫` does what `Esc` does. A deferred session's `DEFER` (or a
handoff's `WAIT`) is drawn in the lobby's defer colour. While the popup is open the lobby's conductor holds still, so
it won't carry you off to another session mid-pick.

**Reopening a closed session**: press `u` in the lobby. A box like the switcher's lists the
sessions you closed in the last 7 days, newest first; `Enter` (or `1`–`9`) reopens one,
resuming its conversation in its project, and `Esc` backs out.

### The lobby's rows and keys

Under the title, the lobby shows the same account budget meters as the head:
the 5-hour and weekly rate-limit gauges with their reset times (and an
"empty in X" projection when usage is climbing), so you can see the account's
headroom without jumping into a session.

Each weekly bar (the account's and any per-model one) carries a pace tick, `│`: the share of
the week an even split per day allows by the end of today. Usage left of the tick is inside
today's allowance; past it, today is borrowing from the days still to come. Days run midnight
to midnight local time, the week's partial first and last days get a matching part of a day,
and a Saturday or Sunday counts for half a weekday. The web pages draw the same tick.

Each session gets two lines: state, timer, a context-usage meter, and its
live Haiku-generated topic on the first, and a dimmer second line underneath
with the running summary and last prompt (`summary · prompt`, either half
omitted if empty, the whole line omitted if both are).

Each session's **name is tinted with its project color** — the same `color:` that
paints its tmux status bar and terminal tab — so a fleet spanning several projects
sorts itself visually without you reading a single name. Only the name is tinted:
the state, timer, context and model columns keep their own meanings in color.
Sessions whose project declares no color render plain, and the selected row's
highlight always wins over the tint. Heads started before this existed publish no
color and render plain too, so a mixed-version fleet degrades one row at a time.

Below the fleet list, a bordered box previews the selected session's `claude`
pane — the same thing `tmux choose-tree -Zs` does for the session under the
cursor, so you can see what's actually happening before you jump to it. It
follows the selection (`j`/`k` refreshes it immediately, not just on the next
poll) and is read-only — nothing about previewing a session touches it. On a
pane too short to show both the box and the fleet, the box is dropped and the
lobby renders exactly as it would with no preview at all. The box also closes
on its own whenever the fleet grows too long to fit beside it, because seeing
every session matters more than seeing one. `v` reopens it, and it stays open
until the fleet fits again. After that, the next time the fleet outgrows the
box, it closes again.

Press `n` to start a **new session** without leaving the lobby: a project
picker opens, listing the same projects the phone remote's New picker does
(everything under `launch.project_dirs`, labelled with its folder). Typing
filters it (case-insensitive, name-prefix matches first), `↑`/`↓` or
`Ctrl+P`/`Ctrl+N` move the highlight, and `Enter` runs the equivalent of
`ondeck -n` on the highlighted project. If nothing listed matches what you
typed, `Enter` hands the text to the launcher instead — a project directory,
zoxide query, or project name, the same thing you'd pass to `ondeck` on
the command line. A leading `~` expands here even though no shell is
involved. The new session joins the list and you're switched straight to it;
`Esc` cancels.

With more than one Claude account configured, the picker also shows an
**account line**: "project default" (no `-a`, so the project's
`claude_account` or `claude.default_account` applies) or a chosen account,
with its colour badge and current 5h/weekly usage. `Tab` cycles forward
through project default and each account, `Shift+Tab` backwards, and the
launch passes `-a <account>`. When the default account is maxed out (its 5h or
weekly window at 100% and not yet reset), the picker starts on the first other
account that isn't, and says "(default maxed)". `N` opens the same picker on
the account list first: pick one with `↑`/`↓` and `Enter`, then choose the
project. While the prompt is open (or
the launch is in flight) the conductor holds off dispatching you, so being
carried away mid-keystroke isn't a thing. Under the hood this uses
`ondeck -d`, which creates the session and prints its name instead of
attaching.

`Space` also works from any session's status pane — see *Toggling conduct mode*
below — so you can stop the conductor without coming back here first.

Keys in the lobby: `Space` toggles conducting/standby, `j`/`k` select, `Enter`
jumps to a session (and pauses conducting), `d` defers the selected
row. On a deferred row it asks why the session is unblocked instead. `D` edits that row's blocker, `p` puts the selected session first (see
below), `v` hides or shows the preview box, `c` switches between
the compact list and the full one, `Esc` (or `⌫`)
returns to the session you came from (tmux's per-client last session), `n`
starts a new session (`N` picks its account first), `u` reopens a recently closed one,
`/` finds a session by name or PR number, `R` restarts the lobby in place (to pick up
a new binary), `Ctrl+R` restarts every session's status pane and then the lobby, `?`
lists every key, `q` quits.

`s` puts the selected session to sleep: it asks for the blocker as `d` does,
defers the session, then shuts its tmux session down (only while Claude is idle;
otherwise the prompt stays open and says why). `S` does the same with the blocker
pre-filled. A sleeping session keeps a `SLEEP` row. On that row, `Enter` wakes it
(relaunched on the same conversation, still deferred) and then jumps to it; `s`
asks what unblocked it, wakes it, and once its prompt is ready sends the note and
clears the defer (an empty line wakes it and clears the defer silently); `S` edits
its blocker without waking it; `X` twice (within five seconds) forgets it, deleting
its sleep record, for a sleeper that can no longer wake (its launch directory is
gone, say). Sessions deferred on a sleeper keep waiting, and follow it when it
wakes. When a sleeper's blocker finishes, the lobby wakes it on its own; if that
wake fails to launch, the lobby stops retrying it until you wake it by hand.

`p` marks the selected session **first**: whenever it is waiting, the conductor
takes you there before any other waiting session, including ones about to close.
The row wears a `FIRST` badge. The mark stays through every turn until you press
`p` on the row again. It only changes the order: a first session that is busy,
deferred, or one you just walked away from is still skipped. It lives on the tmux
session as `@claudemux_priority`, so it survives lobby and head restarts, and the
phone remote's queue follows it too.

`/` opens a find prompt on the status line. As you type, the selection jumps to
the session whose name matches best (a prefix first, then the start of a later
word, then any substring, then the letters in order, so `wbp` finds `webapp`),
or whose PR number matches (`412` or `#412` exactly, `#41` as a prefix; a bare
`#` matches every session with a PR), and rows that don't match dim. `↑`/`↓` (or `Tab`) step through the matches,
`Enter` jumps to the selected one, and `Esc` puts the cursor back where it was.
The conductor holds off while the prompt is open.

A session that owns a pull request shows its number (`#123`) right after its
name. The head collects the PRs named by the `pr-link` records Claude Code
writes to the transcript, but Claude Code writes one for any PR a `gh` command
in the session prints the URL of (`gh pr edit` on someone else's PR included),
so a link alone is not ownership: the head asks `gh` for each linked PR's head
branch and shows the newest PR whose head branch is the branch the session is
on. A coordinator on the default branch that only labelled or queued a PR
shows nothing. The PR is published as `@claudemux_pr`; the web status page
links it to GitHub.

A fleet longer than the pane scrolls: the list follows the selection, and a
`↑ N more · ↓ N more` line says how many sessions are off screen in each
direction. Hiding the preview with `v` gives its rows to the list. The compact
list (`c`) gives every session one line, leaving out the summary, prompt and
blocker line under it, and the lobby remembers which list you chose.

### Keyboard shortcuts in your terminal

tmux only sees what your terminal sends, so **Cmd+S** needs a one-time mapping on macOS,
where `⌘` never reaches the terminal program. Map it to send your tmux prefix followed by
`S` (`\x02S` for the default `C-b` prefix; use `\x01S` for `C-a`), which tmux reads as
`prefix + S`, the switcher:

| Terminal | Cmd+S (switcher) |
|---|---|
| iTerm2 | Settings → Keys → Key Bindings → `+` → `⌘S` → **Send Hex Codes** `0x02 0x53` |
| Ghostty | `keybind = super+s=text:\x02S` |
| WezTerm | `{ key = 's', mods = 'CMD', action = wezterm.action.SendString '\x02S' }` |
| kitty | `map cmd+s send_text all \x02S` |

If you mapped **Cmd+Shift+S** for an older version, you can drop that mapping: it still opens
the switcher (as `M-S`), but Cmd+S does everything it did, and Cmd+S then `Space` is the way
to the lobby.

On **Linux and Windows** (WSL) there is no `⌘` to map, and none is needed: `prefix + S` opens
the switcher, and most terminals (GNOME Terminal, Konsole, Windows Terminal, and the Linux
builds of the ones above) already send `Esc S` for **Alt+Shift+S**, which tmux reads as `M-S`,
so that opens it in one chord as-is. If your terminal binds Alt+Shift+S to something of its
own, unbind it there.
On macOS, Option+Shift+S works the same way when the terminal treats Option as Meta
(iTerm2: Profiles → Keys → Left Option key → Esc+).

### Deferring, sleeping and closing sessions

**Deferring a session** is different from a snooze: it says this session is waiting on
something — a review, a build, another person, or another session — and the conductor
should never carry you into it. Press `d` on the selected row in the
lobby, or `d` from inside the session's own status pane, to defer or un-defer it. Deferring
first asks what the session is blocked on: type the blocker and press `Enter` (an
empty one still defers), or `Esc` to back out without deferring. `Tab` in that prompt
completes the name of another session (repeated `Tab` cycles the matches, `Shift+Tab`
goes back; on an empty line it starts with this session's handoff children). A blocker
that is exactly another session's name *links* the defer to that session, and the
prompt shows `↳ links` before you press `Enter` so you can tell; anything else is a
free-text blocker, as before. Pressing `d` on a
deferred session asks why it is unblocked instead: type what changed and press `Enter`,
and ondeck sends Claude `Blocker cleared (was: <blocker>): <what you typed>` and then
clears the defer, so the session knows its wait is over. `Enter` on an empty line clears
the defer without telling the session, and `Esc` leaves it deferred. The explanation is
only ever typed into an empty prompt. While the session is on a permission prompt, on a
question, or still starting, `Enter` does nothing and the prompt says why; and if Claude's
input turns out to hold a draft, nothing is sent, the session stays deferred, and a note
says so. To change the blocker
without clearing the defer, press `D` instead — the same prompt, pre-filled with
what's recorded now, on the selected row or on your own session; `Enter` saves the
edit and `Esc` leaves it as it was. A deferred session is out of the queue
entirely — if it's the only thing waiting, you stay on the lobby rather than
being dispatched to it — but it stays a keystroke away: `Enter` on its
row goes there whenever you want, and it never stops being visible.

Deferring the session you're *in* also ends your stay there. The conductor reads
the mark the way it reads a hand-back: it carries you to the next waiting
session on the spot, or back to the lobby when nothing else waits — including
when the deferred session is the only one in the fleet, where it would normally
leave you put. The same goes for a session you walked into yourself, as long as
the defer is one you press while you're there; jumping into an already-deferred
session to unblock it never gets you carried straight back out. (In standby, or
with no lobby running, nothing moves you — there's no conductor to do it.)

A deferred row gets a ` DEFER ` badge in the lobby, with the blocker
leading the row's second line; deferred rows sort to the bottom of the fleet list under
a `─ deferred ─` rule, so the sessions you can still be carried into stay together at
the top. The session's own status pane shows a
`◆ defer: <blocker>` chip on its top line. A free-text defer never clears itself — the
blocker is yours to resolve, not ondeck's to guess at — so it stays set until you
press `d` again.

A **linked** defer clears itself once its blocker is out of the way: the blocking session
has closed, or it has been seen working since you linked it and now sits waiting on a
human without being deferred itself. (A blocker that is still deferred keeps the mark, so a
chain of handoffs unwinds from the far end.) The status pane then waits 20 seconds,
because the peer's own reply usually arrives first; if the blocker goes back to work in
that time, nothing happens, and if this session starts a turn of its own, the mark just
clears. (A session that was already mid-turn when the blocker stopped waits the full 20
seconds and is never prompted — it may well be handling the reply.) Otherwise the mark
clears at the end of the grace period and the status pane types a short prompt into the
`claude` pane, naming the blocker and the reason you recorded and telling the agent to
check for its report and continue. It only types when the session is idle at
an empty prompt (with Claude Code's vim mode on, only in insert mode) and
`defer.auto_nudge` is on; with a draft in the input, an open question, or the nudge turned
off, the mark clears and nothing is typed, so the session reads as waiting and the
conductor brings you to it. Either way the status pane shows `◆ <name> finished` or
`◆ <name> closed` until the session's next turn, so an idle session that left defer on its
own explains why.

When the ondeck-handoff skill hands work to another session and has nothing to do until
it reports, it defers its own session the same way, but marks it `wait` and links it to the
peer (`ondeck-head defer --wait-on <session> --reason <text>`; `--clear` takes it off
again): the row's badge reads ` WAIT ` and the chip `◆ wait: <blocker>`. The agent clears
the mark itself when the peer replies, and if that reply never arrives the link releases
it as above.

An agent can also defer its session on something that is not a session:
`ondeck-head defer --reason "portal resize at 9 PM ET"` sets the same `wait` mark with no
link. Like a free-text defer it never clears itself, not even when the session starts a
turn: the agent runs `ondeck-head defer --clear` when the wait is over, or you press `d`.
It replaces an earlier `--wait-on`, and like every form of the command it leaves a defer
you set yourself alone. Deferring does not stop Claude, so a timer the agent holds still
fires. Putting the session to sleep (`s`) does stop Claude, and no timer fires while it is
asleep.

**Closing sessions** get a list of their own too. A session whose teardown is in flight
— you typed `/done` in it, pressed `x` or `X` in its status pane, or it is sitting at
`⏻ press x to tear down` — moves under a `─ closing ─` rule, between the working fleet
and the deferred rows, with a badge that says where the teardown stands — ` /DONE `
while the wrap-up is still working, ` CONFIRM ` (orange) while it is stopped on a question for you,
` BLOCKED ` if it ended with the gate shut, ` READY ` when one more `x` tears it down
(` KILL? ` for an armed `X`, ` EXITING ` on the way out) — and the teardown's phase leading its
second line (`⏻ wrapping up…`, `⏻ wrap-up needs an answer`, `⏻ wrap-up blocked`, `⏻ press x to tear down`, …). The
status line counts them (`· 2 closing`). The mark also moves a waiting closing row to the
front of the conductor's queue — `READY` and direct teardowns first, then a wrap-up
waiting on an answer (`CONFIRM`), then everyone else oldest first — since each is a row
off the list; snooze and defer still keep it out. Cancelling
the teardown (`esc`) puts the row back in the fleet. A session that is both closing
and deferred is listed as closing. The phone remote can finish a closing session too (see
**Answering from your phone**).

The lobby is a dispatch point: whenever you're parked there and something waits,
you get carried to it. To sit and watch the fleet instead, press `Space` — it
toggles **standby**, which keeps the states live but never dispatches, until you
press `Space` again.

### Custom events

A session can also wait on something that happens outside ondeck: a deploy, a
release, a nightly job. Name the event, defer on it, and have whatever makes it
happen announce it. A name starts with a lowercase letter or a digit, goes on
with lowercase letters, digits, `.`, `_` and `-`, and is at most 64 characters.
The first use creates it. There is nothing to register.

- **Wait on it.** In the `d` or `s` prompt, type `@beejax-roll` (`Tab` completes
  names ondeck already knows). An agent does the same with
  `ondeck-head defer --on-event beejax-roll --reason "<goal>"`. The first defer on
  a name nobody has emitted yet prints `new event @beejax-roll: run "ondeck emit
  beejax-roll" when it happens`, so you know what to wire up.
- **Announce it.** `ondeck emit beejax-roll --note "rolled 3f9a1c2e"` records
  the event in `~/.claude/claudemux/events.log`. The note is optional free text.
- **See what is known.** `ondeck events` lists each event, when it last fired,
  and the sessions waiting on it.

An emit releases every session waiting on that name, the way a finished blocker
does: the mark clears after the same 20-second grace, the session is nudged
(unless `defer.auto_nudge` is off), and a sleeping one is woken. Any emit made
after the defer counts, including one made while ondeck was not running: the
next time the session's head (or, for a sleeping session, the lobby) looks, it
sees the emit is newer than the defer and releases it. Events are local to one
machine.

For example, a session that has to clean up after the next `beejax-platform`
roll defers on `@beejax-roll`, and the roll runbook ends with
`ondeck emit beejax-roll --note "rolled <sha8>"`. When the roll finishes, the
session gets its prompt and can clean up.

### After a reboot

Every session head keeps a small record of its session in
`~/.claude/claudemux/sessions/`, refreshed every 30 seconds. When the machine
reboots — an OS update, a crash — or the tmux server dies, the first switchboard
you open finds the sessions that were running at the time and offers them back:

    ⏻ 7 sessions were running before the reboot (Sep 18 13:52) · r restore all · s select · x dismiss

`r` brings them all back, `s` opens a checklist (space toggles, enter restores),
`x` dismisses. Each restored session gets its old name, its project's usual
layout, and claude resumed on the same conversation (`claude --resume`), started
in the directory it was last working in — a worktree, if it had entered one. Its
project's `/color` (if any) is applied at launch exactly as on any ondeck
launch — that's a Claude Code color, local to its own UI, separate from the
tmux/iTerm tinting under **Appearance: project colors** below.

ondeck sends nothing to a restored session: it comes back exactly as claude
left it. Sessions that were mid-turn when the machine went down are only marked
`⚡ interrupted` in the checklist, for you to check on — Claude Code itself may
pick the interrupted turn back up on its own when it resumes.

The offer is made once per boot: whatever you choose, the records move to
`sessions/restored-<time>/`. Sessions you ended with the head's teardown are
never offered, and neither are sessions you closed well before the reboot —
only the ones that stopped together, within ten minutes of the last.

Restore uses four launcher options (see
**Configuration** for the rest of the flags):

- `-N name` — reuse the tmux session name instead of the directory basename;
  fails rather than attach if a session by that name already exists, since
  restore must never merge into another session.
- `-r session-id` — resume this claude conversation (`claude --resume`).
- `-a account` — launch on this Claude account (see **Multiple Claude accounts**).
- `-C dir` — start the claude pane in this directory instead of the launch
  dir. Ignored if the directory no longer exists (a worktree since
  removed) — claude starts in the launch dir instead.

### Sharing the fleet on the tailnet

With `web.listen` set, the lobby also serves a **web status page**: a read-only
view of the same fleet, for teammates who want to see what you're working on
without asking. Set it once in `config.yml`:

```yaml
web:
  listen: tailscale:7474
```

and the lobby's title row shows the URL it bound — `http://100.101.102.103:7474/`,
or the node's MagicDNS name on that port. Teammates can also just type the
bare node name — `http://my-mac:7474/` — since MagicDNS makes the
suffix a search domain; the guard accepts only this node's own short name as
a bare host, not any other single-label name. The page leads with a one-sentence
**headline** for the whole fleet (Haiku, same key and `summary.enabled` switch
as the per-session summaries; the header shows plain counts until the first one
lands), then the account's 5-hour and weekly gauges, colored exactly as the
lobby's meters are, then a compact table with one row per session: name in the
project color with the project's `description:` under it, the action emoji and
state, time in it, context %, model, and topic with the running summary (or last
prompt) under it. Sessions being torn down sit in a separate rose panel below,
with how far each teardown has got, and deferred sessions in a cyan panel under
that, with the blocker each is waiting on (a sleeping session wears a `SLEEP`
pill there and says how long it has been asleep). It refreshes itself every three seconds and dims
with "lobby not reachable" when the lobby is gone.

Two more `web:` keys shape what teammates see:

```yaml
web:
  listen: tailscale:7474
  title: What Alex is working on      # heading and tab title (default "ondeck fleet")
  hide_private_orgs: [acme-corp]       # keep these owners' PRIVATE repos off the page
```

`hide_private_orgs` leaves a session off the page — rows, counts and the
headline alike — when its directory's `origin` is a private GitHub repo owned by
one of the listed owners. That owner's public repos, and everyone else's repos,
still show. Privacy is asked of GitHub's API anonymously, where a private repo
answers exactly like a missing one, so no token is needed; answers are cached
for an hour. It fails closed: a session stays hidden until its repo has been
confirmed public, and a lookup that errors hides it and tries again.

The page is up exactly when the lobby is; closing the lobby closes it. It does
no authentication: reachability is the tailnet's job, which is why the
`tailscale` keyword exists — it binds the Tailscale interface only, so nothing
off the tailnet can reach it. `web.listen: ":7474"` would bind every interface,
including whatever Wi-Fi the laptop is on; don't. The page is plain HTTP over
the tailnet's WireGuard tunnel, and never acts on a session — nothing on it can
defer, jump, or type. The phone remote below is different: it can defer, sleep, wake, type
and press keys, including Esc, which interrupts a turn. It cannot jump. Because
it acts on sessions, it is off by default and needs a token or a listed sign-in
on top of the tailnet.

The lobby also refuses, with a 403, whatever address it is bound to:

- a connection from outside loopback and the tailnet's address ranges;
- a connection that came in on any interface other than loopback or this machine's
  tailnet address (a LAN interface on a `:7474` bind, say);
- a Host it doesn't recognize. It accepts `localhost`, this machine's tailnet name, its
  bare short name, and an IP address only when that address is this machine's own
  (loopback, its tailnet address, or the address it is bound to). A hostile page that
  rebinds its own DNS to the node's address is refused here.

These checks look at the connection and the Host. A raw TCP forward to the port
(`ssh -R`, `ngrok tcp`, a raw TCP funnel) arrives from loopback, and its client
chooses the Host, so it gets past all of them. Don't forward the port that way.

The headline is a billable call on your key, gated the way the per-session
summary is: it only fires when a session's state, topic, summary or blocker
changes, and never more often than `web.headline_interval` (default `2m`). Timers
and context percentages ticking never trigger it. The raw prompt line is shown
on the page but never sent to the model. A call that fails keeps the previous
headline on the page, marked as out of date until the next one succeeds.

If the address can't be bound — the port is taken, or `tailscale ip -4` has
nothing to say because tailscale is down — the lobby starts anyway and puts the
reason in its title row where the URL would be. Fix it and restart the lobby
(`R`).

### Reaching it: Tailscale, and what else works

The server is built for a private network. The status page has no login, and it shows
your prompts, so the network has to decide who gets in. The phone and glasses remotes
also need a token or a listed sign-in, but neither covers the status page on the same port.

**Tailscale (recommended).** Nothing is exposed to the internet, and it works from
anywhere your phone has a connection.

1. Install [Tailscale](https://tailscale.com/download) on the machine that runs the lobby
   and on your phone, signed in to the same tailnet. With MagicDNS on, you can use the
   node's name instead of its IP.
2. Set `web.listen: tailscale:7474` and restart the lobby (`R`). Its title row shows the URL.
3. Open that URL on the phone, or `/remote` on it once you have set up
   **Answering from your phone**.

Everyone your tailnet's access rules let reach that port can read the status page. On a
shared tailnet, limit the port in those rules if that is too many people.
[Headscale](https://headscale.net) works the same way.

For HTTPS, bind loopback and let `tailscale serve` hold the certificate (it needs
MagicDNS and HTTPS certificates enabled on the tailnet):

```sh
# config.yml has web.listen: 127.0.0.1:7474
tailscale serve --bg 7474      # https://<node>.<tailnet>.ts.net/
```

> [!CAUTION]
> Don't use `tailscale funnel` for this port: Funnel is open to the internet, and the
> status page has no login. ondeck refuses requests that Tailscale marks as coming
> through Funnel, but a raw TCP funnel (`--tcp` or `--tls-terminated-tcp`) carries no mark
> and would get through.

**SSH.** With `web.listen: 127.0.0.1:7474`, `ssh -L 7474:127.0.0.1:7474 <host>` puts the
page on `http://localhost:7474/` of the machine you connect from. No Tailscale needed.

**Cloudflare Tunnel with Access.** ondeck checks the Access sign-in itself, so a
mistake in the Cloudflare setup gives a 403, not the page:

1. Bind loopback (`web.listen: 127.0.0.1:7474`) and create a Cloudflare Tunnel with a
   public hostname that points to `http://localhost:7474`.
2. In Cloudflare Zero Trust, add a self-hosted Access application for that hostname, with
   a policy that lets in only you (or your team).
3. Copy the application's AUD tag from its overview page.
4. Add the block and restart the lobby (`R`). The title row shows the public URL too.

```yaml
web:
  listen: 127.0.0.1:7474
  cloudflare_access:
    hostname: fleet.example.com   # the tunnel's public hostname
    team: my-team                 # from https://my-team.cloudflareaccess.com
    aud: <application AUD tag>
```

Every request that comes through Cloudflare must carry a valid Access token for that
application, or it gets a 403. That includes other Cloudflare setups, such as a tunnel
that rewrites the Host header: they now get a 403 until you add the block. To drive
sessions from the phone remote with no token, list yourself in `web.control_users` (see
[Answering from your phone](#answering-from-your-phone)). The glasses app can't sign in, so
it can't use the tunnel. Cloudflare decrypts the traffic, your prompts and screens
included.

ondeck checks the Access token's signature, application and expiry. It cannot see a
sign-out or a revoked session, so a token works as a credential until it expires. Keep the
Access application's session duration short.

**ngrok and other public HTTP tunnels** are refused out of the box: their
hostname isn't one ondeck recognizes, so every request gets a 403. Rewriting the Host
header (`--host-header=rewrite` in ngrok) gets past that check, and then the status page is
public to anyone who finds the URL. Only do it with a login in front of the tunnel. With
ngrok, a traffic policy can require a Google sign-in from your address:

```yaml
# policy.yml
on_http_request:
  - actions:
      - type: oauth
        config:
          provider: google
  - expressions:
      - "!(actions.ngrok.oauth.identity.email in ['you@example.com'])"
    actions:
      - type: deny
```

```sh
# config.yml has web.listen: 127.0.0.1:7474
ngrok http 7474 --host-header=rewrite --traffic-policy-file policy.yml
```

ngrok decrypts the traffic, your prompts and screens included, and the glasses app
can't get through a sign-in page. Don't use basic auth for
that login: the remotes need the `Authorization` header for their own token.

**Other VPNs and the LAN** don't work directly: connections are accepted only from
loopback and Tailscale's address ranges (`100.64.0.0/10` and `fd7a:115c:a1e0::/48`), and
only on loopback or this machine's tailnet address, whatever `web.listen` binds. Use the
SSH forward there.

### Glasses remote

With `remote.enabled`, the same web server also answers for a pair of Even G2
glasses and their R1 ring: the glasses show the next session that is waiting on
you, and a tap on the ring answers it — no keyboard, no voice. The app is in
[`glasses/`](glasses/README.md), which covers packing and installing it.

```yaml
web:
  listen: tailscale:7474
remote:
  enabled: true
```

The token goes in the env file `summary.api_key_file` points at (or the process
environment), as `ONDECK_REMOTE_TOKEN`, at least 16 bytes (`openssl rand -hex 16`
makes one). The `/remote/` routes answer only when all three are set:
`remote.enabled`, `web.listen` and the token. The lobby's status line says which is
missing, that the token is too short, or that the env file did not answer (a
locked 1Password). The glasses work over Tailscale only. Unlike the status page, these
routes act on sessions, so every request needs the token as a bearer header on
top of the tailnet guard. Like the page, they are up exactly while the lobby is
open, and the lobby reads the config at start: set it, then restart the lobby.
A token the lobby could not read at start is not final: it re-reads in the
background (after 5s, 15s, 30s, then every minute) and both remotes come up on
their own once it arrives. Changing a token that was already read still takes
a restart.

The glasses walk the same queue the conductor does. What each kind of wait
offers:

- **A question** (`AskUserQuestion`, one question, single choice): its options.
  Multi-select and multi-question dialogs say `answer at the desk`.
- **A permission prompt** for Bash, Edit or Write (titled `Bash command`,
  `Edit file`, `Create file`): the dialog's own rows. Anything broader than a
  plain `Yes` or `No` — "always allow", "switch to auto mode" — takes a second
  tap, and so does the plain `Yes` unless the title, the file name and the
  whole command or diff fit in the glasses' three body lines (a three-line
  command does not) and the whole prompt is short. The glasses show the
  title, the file name (Edit, Write), the command or diff, then Claude's
  description. Any other permission dialog, and one where a row
  has been Tab-amended into a text field, says `answer at the desk`.
- **A plan approval**: the rows that start with `Yes`; approving with the first
  row (auto mode, on accounts that have it) takes a second tap. Plan approvals
  count as waiting everywhere now, the conductor included.
- **An idle session**: the fixed `remote.replies` first, then up to three
  suggested replies written by `summary.model` from the session's last message
  (the end of that message is what the glasses show). Suggestions arrive a
  moment after the session does, below the fixed replies, so they never move
  the row you are on.

Once a reply or key has gone out, the session shows `sent` with nothing to
press until its state moves on, so a second tap cannot send it twice. A
session whose pane cannot be read shows `cannot read pane` with only defer
and skip.

Every wait also offers **defer** (a plain lobby defer with the text
`deferred from glasses`: no link, and no automatic nudge) and **skip**
(someone else first, as in the conductor). Double-tap switches to a list of
every session, and a tap there opens one; an opened session stays on the
glasses until you answer it, defer it or skip it, and then they go back to
the queue.

The lobby never types what the glasses send. A request names an option the lobby
itself offered, and the lobby re-reads the pane first: if the dialog on screen is
no longer the one the glasses showed — you answered at the desk, or it moved on —
nothing is sent and the glasses redraw. A dialog is answered with its one digit
key and no Enter; a reply is typed only into a provably empty prompt. Suggested
replies are filtered in code before they are offered: nothing with control
characters, nothing ending in a question mark, nothing starting with `!` or `/`,
nothing granting standing permission.

### Answering from your phone

The same server can also serve a **phone remote** at `/remote`: the
switchboard's conductor, on your phone. It walks the sessions waiting on you
in the lobby's own order (sessions marked first, then sessions about to close,
then oldest first, deferred ones never), shows one at a time, and moves to the next once you've
answered. It's laid out for a phone held in one hand, and it can be added to
the home screen.

For each waiting session it shows:

- **Suggested replies** (from the summary model, Haiku by default). These come
  from the bottom of the session's screen, with the same API key as the summaries. On a question or a
  permission prompt, they're the options to pick, by number. When the session
  is waiting at its prompt, they're the next things you'd likely type. Tap one to send it.
  You get about two seconds to undo it, since a mis-tap on a phone is easy.
  Tap ✎ on a typed suggestion to load it into the keyboard and edit it first. There's at most one
  successful call per screen: a multi-question dialog drafts again after each
  number key or Enter you press, and a failed call retries after a back-off,
  and the next session in the queue is drafted while you read this one.
  When the screen shows a draft PR, `/pr-loop` leads the replies (not in a
  dialog, not when a quick reply already is `/pr-loop`, and not while the
  last prompt sent was `/pr-loop`). A suggestion that asks for a review of
  code or a PR ("review the PR", not a passing mention like "skip the
  review") is offered as `/pr-loop` instead, with the same dialog and
  quick-reply exceptions; a review whose text mentions anywhere a plan,
  spec, design, doc(s), document, proposal, wording, copy, readme, log(s),
  output, error(s), trace(s), result(s) or a screenshot is left as written
  ("error handling" does not count as a mention of errors). The glasses apply the same draft and review rules, but always
  offer a bare `/pr-loop` and, having no last prompt to check, may offer it
  again right after a run. Their safety filter runs first, so a slash-form
  review (`/code-review`) or a `/pr-loop 3` from the model is dropped, not
  converted; only a bare `/pr-loop` gets through.
- **Quick replies**, the canned answers in `web.replies` (default
  `yes, go ahead`, `continue`, `commit and push`), shown when the session is
  waiting at its prompt (not on an open question or a busy session). Long-press one to edit it
  before sending.
- **Answer keys** when a question is open: `1`–`4`, Up/Down, Enter and Esc.
  The number keys get the same undo window; Up/Down, Enter and Esc go
  straight through.
- **The keyboard**, which is always there at the bottom, on every session.
  Return sends (Shift+Return on a hardware keyboard adds a newline), and
  multi-line text, pasted say, goes in as one paste. If a question is
  open, the remote offers to dismiss it and send your text as a normal
  prompt. If there's a draft in the session's input box, it asks before
  replacing it. It never types over one silently. Replacing clears the input
  line (Ctrl-U), so a multi-line draft may not be cleared completely; the
  remote checks that the clear worked before typing, and refuses if it
  didn't (by then Ctrl-U has run, so part of the draft may already be gone). When claude's prompt is in vim NORMAL mode with an empty box and
  claude's config says vim mode is on (not merely assumed), the remote presses
  `i` first and sends once the footer shows `-- INSERT --`; if INSERT never
  shows, or the NORMAL-mode box holds a draft, or the screen isn't one it
  recognises, the remote refuses the send instead of offering to replace. The
  `/done` button and the remote end-session (`/exit`) follow the same rule.
- **Skip**, **Defer** (anything typed, up to 200 characters, becomes the blocker) and **Esc** (shown on
  an open question, or as **Interrupt** on a busy session). Skip only
  affects the phone: the session comes back on its next waiting spell, or
  when nothing else is waiting. Defer sets the lobby's `d` mark (free text only: it never links to
  another session, and clearing it doesn't message the session), so a session you
  defer leaves both queues.
- **Sleep**, beside Defer: the lobby's `s`. It asks for the blocker (pre-filled
  with anything typed, or the current blocker), defers the session and shuts
  its tmux session down. Like the lobby, it only sleeps an idle session; a busy
  one is refused, with the reason under the blocker box. On a wide screen `S`
  opens it (`s` stays Skip).
- **A sleeping session** (`SLEEP` in the list) has no screen and no keyboard,
  since it has no pane: its view shows the summary, the blocker and the last
  prompt, with **Wake** (brings it back, still deferred, without moving the
  desk), **Undefer** (asks what unblocked it, wakes it, types your note once
  its prompt is empty, and clears the defer: the lobby's `s` on a sleeper)
  and **Edit blocker** (rewrites the recorded blocker without waking it: the
  lobby's `S`). On a wide screen `s` is Undefer and `S` Edit blocker there.
  Sending, keys and Defer's clear are refused with "asleep" until it wakes.
  These go through the lobby, which runs its own keys' code for them:
  `POST /api/remote/sleep {name, reason}` and
  `POST /api/remote/wake {name, note, undefer}`, plus
  `POST /api/remote/defer {name, on: true, reason}` on a sleeping name for
  Edit blocker. They answer 409 `busy` (sleep refused, with the lobby's
  reason), 409 `asleep` / `awake` / `waking`, 404 `gone`, 400 `note` (a
  note without `undefer`), 502 `launch` (a wake whose launcher failed, with
  its last stderr line), 504 `timeout` (the lobby did not finish: 5 seconds
  for a sleep or edit, the launcher's 30 seconds plus 10 for a wake; a wake
  carries on) and 503 `nolobby` before the lobby is up.

**On a wide screen** the same page is the switchboard instead: the lobby's rows, meters
and preview, and a session view with the live screen. The browser runs its own conductor
by the lobby's rules, and the arrival card (`conductor.banner`) announces each move.
The keys are the lobby's (`Space`, `j`/`k`, `Enter`, `d`/`D`, `s`/`S`, `p`, `v`, `/`, `n`/`N`). In a session view,
`1`–`9` choose an answer or suggestion, `Tab` focuses the message box, `Esc` dismisses an
open dialog or else skips, `j`/`k` step through the sessions, `p` opens the parent
session, `o` its pull request, `x` wraps up (again to close once ready), `X` twice closes
directly, and `c` restarts Claude. `?` lists the keys for the view you are in.

**Light and dark.** The remote and the status page follow the system's color scheme. `T`
on a wide screen, the ◐ button on a phone and the `theme:` link at the foot of the status
page step through auto, light and dark. The choice is kept in that browser and shared by
both pages. The remote's live screen uses a light palette too.

Tap **＋** to start a new session. The picker lists the projects under
`launch.project_dirs`: each root's directories, and one level further down
for a directory that isn't a git checkout itself (an org folder). Filter by
typing; Enter starts the top match. Text that isn't a listed project's
name (ignoring case) can also be started as-is (its Start row comes after any
matches), and resolves the way `ondeck <query>` does on the command line (an
ondeck command such as `setup` or `version` is refused). A root the picker
can't read is named there. With more than one Claude account configured, an
**Account** row under the filter offers "Project default" (no `-a`) or each
account, in its badge colour with its 5h/weekly usage; it starts on the same
choice as the lobby's picker, so a maxed default account preselects the first
other account that isn't, with "(default maxed)" beside it. The choice goes
with a tapped project and a typed name alike, and the lobby refuses an account
it doesn't have configured. The session is built with `ondeck -n -d`,
exactly as the lobby's new-session prompt builds it, and the remote switches
to it as soon as the fleet lists it. If you have a reply half-typed, it waits
until the composer is empty; opening another session or tapping **Back to
queue** cancels the switch. After 30 seconds it stops waiting and tells you
to find the session under **☰**. A launch that times out is reported as
possibly started (check the list), not as failed. The status page
links to the picker (**＋ New session**) when `web.control` is on.

Every reply carries the waiting spell it was meant for. If the session has
moved on by the time the request arrives (someone answered it at the desk,
say), the send is refused rather than landing on the next question, and a
second typed reply to the same question is refused (keys can still step through
a multi-question dialog). The **Esc** / **Interrupt** button and Defer don't
carry a spell (the Answer row's Esc does): they act on whatever the session is
doing now. Tap
**☰** to open any session, including busy ones, and type to it. A busy
session's state changes often, so if it changes before your send lands, the
send is refused and your text stays in the box to resend; only one follow-up
is accepted per busy spell. **Conduct** pauses and resumes the walk.

The remote can also end a session. **End session** shows once a session's `/done` wrap-up
has finished and it is `closing · ready` at its prompt; after a confirm it does what the
second `x` does in the status pane, with a fresh check of the screen first. **Force end…**
shows for any session at rest, not mid-turn and not still starting (stuck at
`closing · blocked`, errored, or with a question open), and skips the wrap-up check, like
`X X`; uncommitted or unpushed work stays on disk. It stays hidden for a session whose state
the remote doesn't recognise (end that one from its status pane). Neither kills anything
itself: the remote leaves a request on the session, and its own head picks it up within
about a second, reads the screen, presses Esc for a force end stopped on a question or
permission prompt, checks the screen again, sends `/exit`, and kills the tmux session once
claude quits. Both refuse if claude has started a turn since the button showed; End also
refuses any open dialog, and Force refuses one that opened after the state it acted on (or
that its Esc didn't close). The head may refuse the request (claude got busy, the wrap-up
isn't ready or is just starting, a startup prompt is open), or the exit may fail: there is
no claude pane, the screen couldn't be read, claude is working, a dialog is still on screen,
the prompt couldn't be checked or cleared (vim normal mode that `i` didn't leave, claude's editor setting
unreadable and no INSERT footer shown, a multi-line draft, an unrecognised or unreadable
prompt, a draft still there after clearing, or claude's command menu highlighting something
other than `/exit`), a keystroke couldn't be sent (including an Esc whose failure left the
dialog's state unknown), claude hasn't exited after 15 seconds when nothing showed that
`/exit` went in, the tmux session couldn't be
closed, or someone pressed esc at the status pane before claude quit. If the head's Esc
has answered a question or rejected a permission prompt and the end then fails or is
aborted before claude quits, the reason begins "dialog closed, then …", unless sending the
Esc itself failed; when a dialog is still showing after the Esc, or the screen couldn't be
read, it begins "Escape sent, but …" instead. An abort that lands while the head is still
typing (an esc at the status pane, a session rotation, the 15-second timeout) reaches the
page without either prefix (an esc there reads plain "cancelled at the status pane"): only
the status pane's note (and the warning log) says the Esc was sent. When a keystroke
couldn't be sent, or a prompt check refused after `/exit` was typed, and `/exit` may be left
typed in the prompt, the reason says so; after an esc before the Enter, the status pane (not
the page) warns that `/exit` may be left typed. When the Enter under `/exit` failed and
nothing showed whether it landed, the head waits for claude to exit; if the wait ends
without it, for any reason (a timeout, an esc, a rotation), the page is told
"/exit may be left typed in prompt".
After a timeout the head also checks the prompt: it clears it only if it holds exactly
`/exit`, and leaves anything else (a draft typed meanwhile) alone. The page keeps its
wording; the status pane shows whether the clear worked. Whether refused or failed, the
session is left alive and the page says it did not end, with the head's reason. If no reason
arrives (an older head, say), the page says it did not end and points at its status pane; if
the session drops off the list because its status pane died, the page says so rather than
calling it ended. Requests older than about 20 seconds, or from before the status pane
restarted, are not acted on, and the page says so when it can. A session needs its status
pane (head) to be ended this way. Both need `web.control`.

Because it types into your sessions, the remote is off unless you turn it on.
Once on, every API request must come from someone you listed, signed in, or carry
a token. The page itself loads without either. The tailnet-only guard still applies.

**Sign in (with Cloudflare Access).** Behind a
[Cloudflare Tunnel with Access](#reaching-it-tailscale-and-what-else-works), list the
people who may control sessions:

```yaml
web:
  listen: 127.0.0.1:7474
  control: true
  control_users: [you@example.com]
  cloudflare_access:
    hostname: fleet.example.com
    team: my-team
    aud: <application AUD tag>
```

Sign in through Access and open `https://fleet.example.com/remote`. There is no token
to find. The address comes from the token Access signs, never from a header. Entries
are full addresses in plain ASCII, compared without regard to case; wildcards and bare
domains are refused at startup. Someone who signs in but isn't listed can still read
the status page. On `/remote` they see the address they signed in with, and the token
box.

What you accept: whoever can pass your Access login as a listed address can type into
your sessions. With the token, they needed that too. An Access token keeps working
until it expires, even after you sign out, so keep the Access session short.

**Token.** A setup with no Access uses a shared token instead. The glasses use the
same one:

```yaml
web:
  listen: tailscale:7474
  control: true
  replies: ["yes, go ahead", continue, commit and push]   # optional
```

```sh
# in the lobby's environment, or in summary.api_key_file next to the API key
ONDECK_REMOTE_TOKEN=<16+ bytes, e.g. from openssl rand -hex 16>
```

With `control_users` set the token is optional: without it, only sign-in works.
Open `http://<node>:7474/remote#token=<token>` on the phone once. The token is
taken from the fragment (which never reaches the server), kept in the phone's
browser storage, and stripped from the address bar (your browser's history may still keep
the original link). Without a token set, and no `control_users`, the
page loads and states what's wrong (token not set, or too short). Full
details go only to the file named by `ONDECK_TEARDOWN_LOG`, which is off by
default; set it in the lobby's environment before starting the lobby.
Teammates who can see the status page can't drive anything without it. The remote shows *all* your sessions, including
any that `hide_private_orgs` keeps off the status page, and drafts replies for
them too, so their screens go to the summary model.

## Install

**Homebrew** (recommended — it installs `tmux` and `git` for you):

```bash
brew install mquinnv/tap/ondeck
```

**Shell** (no dependencies beyond `curl` and `tar`):

```bash
curl -fsSL https://raw.githubusercontent.com/mquinnv/ondeck/main/install.sh | sh
```

Installs to `~/.local/bin` (override with `ONDECK_PREFIX`). Verifies the release
checksum before installing. It also makes `claudemux` and `claudemux-head` links to the
new files; see [Coming from claudemux](#coming-from-claudemux).

**From source** (needs Go):

```bash
go install github.com/mquinnv/ondeck/v2/cmd/ondeck-head@latest
```

That puts `ondeck-head` on your `PATH` (assuming `$(go env GOPATH)/bin` is on it), but
**only the status-pane binary** — the Go module doesn't include the `ondeck` launcher
or its color resolver. Clone the repo and symlink those separately:

```bash
git clone https://github.com/mquinnv/ondeck
mkdir -p ~/.local/bin
ln -s "$PWD/ondeck/bin/ondeck"               ~/.local/bin/ondeck
ln -s "$PWD/ondeck/bin/project-color-resolve.sh" ~/.local/bin/project-color-resolve.sh
```

`~/.local/bin` must be on your `PATH` — it does not exist by default on macOS, and
isn't on `PATH` in a default shell. Add it if it isn't there:

```bash
export PATH="$HOME/.local/bin:$PATH"   # in ~/.zshrc, ~/.bashrc, or config.fish
```

**`ondeck` and `project-color-resolve.sh` must remain siblings.** `ondeck`
sources the resolver by a path relative to its own location (`dirname` of its own
resolved path), not via `PATH`. Symlinking only one of them, or symlinking them into
different directories, breaks project-color resolution silently (it just no-ops).

### Linux, and Windows via WSL2

ondeck is tmux plus bash, so there is no native Windows build — on Windows it runs
inside WSL2, which is just Linux, hosted in Windows Terminal. Release tarballs exist for
`linux_amd64` (what WSL usually is) and `linux_arm64`, and the shell installer picks the
right one.

1. **Windows only:** install WSL2 with Ubuntu (`wsl --install` from an admin
   PowerShell, then reboot) and open the Ubuntu profile in Windows Terminal. Every step
   below runs *inside* that Ubuntu shell.
2. Install the dependencies and ondeck:

   ```bash
   sudo apt-get update && sudo apt-get install -y tmux git curl
   curl -fsSL https://raw.githubusercontent.com/mquinnv/ondeck/main/install.sh | sh
   ```

3. Install Claude Code **inside Linux** too, and log in once with `claude`:

   ```bash
   curl -fsSL https://claude.ai/install.sh | bash
   ```

   A Windows-native `claude` won't do: the head reads transcripts from `~/.claude` on the
   Linux side, and the hooks are registered in the Linux `~/.claude/settings.json`.
4. Keep projects on the Linux filesystem (`~/src/…`), not under `/mnt/c/…`. git and file
   watching across that boundary are slow enough to make the head lag.

Then `ondeck ~/src/some-project` as usual. What differs from macOS:

- **Tab colors** are iTerm2 escape sequences; Windows Terminal ignores them, so tabs stay
  uncolored. Nothing else depends on them.
- **`op_env`** needs the 1Password CLI installed inside WSL, with the 1Password desktop
  app's WSL integration turned on so `op` can unlock through it.
- **The fleet page** (`web.listen: tailscale:…`) binds the Tailscale address, so it needs
  Tailscale running inside WSL itself; Tailscale on the Windows host isn't visible to it.

## Coming from claudemux

ondeck used to be called claudemux. Each old name keeps working:

| Thing | New | Old, still accepted |
|---|---|---|
| Launcher | `ondeck` | `claudemux` (symlink) |
| Head binary | `ondeck-head` | `claudemux-head` (symlink) |
| Config directory | `~/.config/ondeck` | `~/.config/claudemux` |
| Project file | `.project.yml` | `.claudemux.yml`, which wins when a directory has both |
| Documented env vars | `ONDECK_*` | `CLAUDEMUX_*` |
| Handoff skill | `ondeck-handoff` | removed when it is our own copy |
| Go module, command directory | `github.com/mquinnv/ondeck/v2`, `cmd/ondeck-head` | none |
| Release tarballs | `ondeck_<version>_<os>_<arch>.tar.gz` | none |

**Nothing on disk is moved or copied.** For the config directory, the folder that has a
`config.yml` is used, `~/.config/ondeck` first. If neither has one, the folder that
exists is used, `ondeck` first, and if neither exists, `~/.config/ondeck`. The `env`
file is found on its own: `~/.config/ondeck/env` if it is there, otherwise
`~/.config/claudemux/env`. So `~/.config/claudemux/` keeps working as it is, and you
can move `config.yml` or `env` to `~/.config/ondeck/` one at a time. If
`summary.api_key_file` names `~/.config/claudemux/env`, change it when you move `env`.
When both an `ONDECK_` and a `CLAUDEMUX_` variable are set, the `ONDECK_` one wins. The state directory
`~/.claude/claudemux`, the hook copy `~/.claude/hooks/claudemux-head` and the
`@claudemux_*` tmux options keep their names: old and new heads share them during an
upgrade.

To upgrade:

- **Homebrew:** trust the new formula first, then upgrade:

  ```bash
  brew update
  brew trust --formula mquinnv/tap/ondeck
  brew upgrade ondeck
  ```

  The tap renames the formula, so a claudemux install becomes ondeck. `claudemux` and
  `claudemux-head` stay on your `PATH` as links. Homebrew 6 and later load a formula
  from another tap only once you trust it. `brew install mquinnv/tap/claudemux`
  trusted that one formula, not the tap, so without the `brew trust` line `brew upgrade`
  skips ondeck and says nothing. `brew trust mquinnv/tap` trusts the whole tap instead.
  If `brew trust` is not a command, your Homebrew is older and checks no trust:
  `brew update && brew upgrade` is enough.
- **Shell installer:** run the `install.sh` line under [Install](#install). It installs
  `ondeck` and `ondeck-head` and makes `claudemux` and `claudemux-head` links to them.
  A file at either old name that did not come from claudemux is left alone, with a
  message.
- **From source:** install the new head, then replace the old one with a link, and put
  the launcher on your `PATH` under its new name. The link is required: `go install`
  leaves the old `claudemux-head` file in place, so a running lobby keeps the old binary
  and does not see sessions the new launcher starts.

  ```bash
  go install github.com/mquinnv/ondeck/v2/cmd/ondeck-head@latest
  ln -sf ondeck-head "$(go env GOPATH)/bin/claudemux-head"
  ln -s "$PWD/bin/ondeck" ~/.local/bin/ondeck   # from your checkout
  ```

  A `~/.local/bin/claudemux` link into your checkout keeps working: `bin/claudemux` is
  now a link to `bin/ondeck`.

Sessions that are already running carry on. A head started as `claudemux-head` watches
that file, so once it is a link to `ondeck-head` the head restarts itself on the new
binary.

The handoff skill is now `ondeck-handoff`. The next launch installs it and removes
`~/.claude/skills/claudemux-handoff/` if you never edited it. If a `CLAUDE.md` of yours
names `claudemux-handoff`, change that line to `ondeck-handoff`.

## Dependencies

Homebrew installs and pins `tmux` and `git` for you. On the other channels
they're your responsibility:

| Tool | Required by | Without it |
|---|---|---|
| `tmux` | `ondeck` | `ondeck` cannot run at all |
| `ondeck-head` on `PATH` | `ondeck` | the head pane dies at "command not found" and is left on screen saying so; an `op_env` session shows that in place of its waiting screen, then still starts `claude` once the secrets land |
| `git` | `ondeck` (1Password org inference) | `op_account` in `.project.yml` or `onepassword.default_account` still work |
| `zoxide` | `ondeck` (fuzzy directory resolution) | `ondeck <query>` resolves literal directories and `launch.project_dirs` matches, but not `z`-style frecency queries |
| `op` (1Password CLI) | `ondeck` (`op_env` injection) | sessions launch without injected secrets |
| iTerm2 | `ondeck` (tab coloring) | other terminals silently ignore the OSC escape sequences |

## The pane-map hook

`ondeck-head` follows the transcript of the `claude` process in its *sibling* pane. A
small Claude Code hook records which session lives in which tmux pane so it can do that.

**You do not need to install or configure this.** Every install channel registers it, and
`ondeck` re-checks at launch, so it is repaired automatically if it goes missing. It is
written to `~/.claude/settings.json` — existing hooks and settings are preserved, and a
backup is taken before any change.

Without the hook, `ondeck-head` falls back to picking whichever transcript in the
project directory changed most recently. That is wrong as soon as you have two Claude
Code sessions open on the same project. At launch the head does not guess at all: it
shows **Starting** until the hook binds it to the `claude` pane next to it, and only
ever falls back to a transcript written *after* it started — the previous session's
transcript in a project you have used before is never the one it is looking for.

The hooks are subcommands of `ondeck-head` — `ondeck-head hook map`, `hook
worktree` and `hook ask` — run from a copy of the binary at
`~/.claude/hooks/claudemux-head`, so they need no shell, `jq`, or other tools. `hook
ensure` (run by `install.sh` and by every `ondeck` launch) refreshes that copy after an upgrade
and migrates a `settings.json` written by older releases, which registered shell scripts
(`~/.claude/hooks/claudemux-*.sh`) instead: their entries are replaced, and the script
files themselves become one-line shims into the new commands, because Claude Code sessions
that were already running keep invoking the paths they started with.

A second hook, `ondeck-head hook worktree`, is registered the same way —
see `launch.auto_worktree` below for what it does.

A third hook, `ondeck-head hook ask`, tracks pending `AskUserQuestion` calls. Claude
Code does not write the question to the transcript until it is answered, so without this
hook a session sitting on a multiple-choice question reads as **Idle** or **Thinking** —
exactly the wrong verdict for the one session that most needs your attention. With the
hook, the head shows **Asking**, and the switchboard marks the session as waiting (dot,
highlight, auto-escort) just like an idle one.

The same hook covers permission dialogs ("Do you want to proceed?"). Those fail the other
way round: the tool call is already in the transcript, so a session waiting on your
keypress reads as **Tool: …** — busy — for as long as the dialog sits there. The hook
marks the moment a dialog is requested, and the head then checks the `claude` pane for the
dialog itself, because nothing tells it when you answer: an approved command just starts
running. While the dialog is on screen the head shows **Permission: _tool_**, and the
switchboard shows **Awaiting** and treats the session as waiting. A dialog is picked up
within a couple of seconds. Once you answer it, it clears within 3 seconds, or within 15
if the dialog was up for more than 3 minutes.

Two caveats. An Esc'd question can keep reading as **Asking** until you send the next
prompt — nothing flushes to the transcript on Esc, so there's no signal available to clear
the marker any sooner; this is inherent to what Claude Code exposes, not a bug in the
hook. And a session that was already running when this hook was first installed won't pick it
up until its next start — hooks are snapshotted at session startup, so a live session
keeps running whatever it started with. Upgrades take effect at once: the registered
command stays the same, and only the binary behind it (and the shims at the old script
paths) changes.

**Unsure** is Idle the head no longer trusts. Background work is counted from the
transcript and expires on a timer when nothing reports it finished; when that timer,
not a completion, is what emptied the count, the head shows **Unsure N** with a ❓
and publishes `Unsure:N`. The switchboard does not treat it as waiting, so the
conductor will not escort you into a session whose pane may still say "2 shells still
running". It clears on your next prompt or Claude's next turn.

`ondeck-head hook ensure` installs and repairs all three hooks together: it refreshes
the `~/.claude/hooks/claudemux-head` copy and registers `hook map`, `hook worktree` and
`hook ask` in `settings.json`.

## The handoff skill

ondeck also ships a Claude Code skill, `ondeck-handoff`, for when a session finds
work that belongs in *another* repo. A subagent is the wrong tool there: it inherits this
session's directory, hooks, `CLAUDE.md` and worktree. The skill has Claude launch a peer
session rooted in the other directory (`ondeck -n -d -w <dir>`), find it with
`ListAgents`, and hand over a self-contained brief with `SendMessage`, asking to be told
when the peer goes idle.

It is installed the same way as the hooks: `hook ensure` writes it to
`~/.claude/skills/ondeck-handoff/` on every channel, and rewrites it when an upgrade
changes it. The skill is embedded in `ondeck-head` (source:
`cmd/ondeck-head/skills/`), so it always matches the launcher flags it documents.
ondeck owns that directory, and a local edit to it is replaced on the next launch.

## The statusline command and the account meters

The `5h` and `wk` gauges in the head and the switchboard come from Claude Code itself.
Claude Code hands its **statusline command** a JSON payload on every render, and that
payload carries the account's rate-limit windows — so ondeck ships one:
`ondeck-head statusline`, run from the same `~/.claude/hooks/claudemux-head` copy
the hooks use and registered in the `statusLine` key of
`~/.claude/settings.json`. It prints nothing (whatever a statusline command prints
*becomes* your status line) and writes `~/.claude/claudemux/rate-limits.json`, which the
head panes read.

**`statusLine` is a single exclusive setting, so claiming it takes it from whoever had
it.** `ondeck-head hook ensure` therefore claims it only when it is *empty*, when it
is *already ours*, or when it is `abtop-statusline.sh` — the shim these meters used to
depend on. **Any other statusline you configured is left byte-for-byte alone**, a line
saying so is printed to stderr, and the account meters simply stay blank. Nothing here
will silently replace a status line you built.

Two consequences worth stating plainly:

- If you were using **abtop**'s statusline shim, ondeck takes the slot from it and
  `~/.claude/abtop-rate-limits.json` stops being refreshed. Running heads migrate to our
  cache on their own within a second; abtop's own TUI, if you still run it, would go
  stale. Removing that dependency is the point of the change, not a side effect — which
  is why the claim is narrowed to abtop's exact filename and announced rather than done
  quietly.
- If you keep your own statusline, everything else in ondeck works; only the account
  meters (`5h`, `wk`, and the per-model rows below) are unavailable.

`ONDECK_RATE_LIMITS_PATH` overrides the cache path for both the writer and the readers.

### Per-model weekly meters, and the `claude` process behind them

Max plans carry per-model weekly windows (a `fable` gauge, for example) that the
statusline payload does not include — Claude Code narrows it to the 5-hour and 7-day
windows before handing it over. The only place those rows exist is Claude Code's own
`get_usage` control request, so **ondeck runs a short-lived `claude` process to ask
for them**:

```
claude -p --input-format stream-json --output-format stream-json \
       --no-session-persistence --strict-mcp-config --mcp-config '{"mcpServers":{}}'
```

What that costs you, stated exactly:

- **~2.2 seconds, and it fires your `SessionStart` hooks** — the same ones any `claude`
  start fires. Suppressing them means isolating `CLAUDE_CONFIG_DIR`, which also loses the
  OAuth profile the answer depends on, so it is not an option.
- **No tokens and no inference.** No user message is ever sent; the probe that
  established this returned `total_cost_usd: 0` and an empty `model_usage`. It does not
  consume any of the limit it reports.
- **At most one spawn per 15 minutes for the whole machine**, not per pane: the answer
  goes in `~/.claude/claudemux/usage.json` behind a lock, and every other head and the
  switchboard read that file.

It also stops asking when there is nothing to be gained, and starts again by itself if
that changes:

- No account meters rendering at all (you kept your own statusline) — **no spawns**.
- `rate_limits_available: false`, i.e. that pane runs on an API key, Bedrock, or Vertex,
  or its profile lacks the scope — that pane stops asking. The verdict is about that
  pane's credentials, so it is never written to the shared cache and never affects the
  others.
- A plan with no per-model window at all — backs off to one attempt every few hours
  rather than one every 15 minutes.

`ONDECK_USAGE_CACHE_PATH` overrides the cache path, and `ONDECK_CLAUDE_BIN` points
the poller at a specific `claude` binary. If the whole thing is unavailable or broken, the
`5h` and `wk` gauges are unaffected: the per-model rows are strictly additive.

### Prepaid usage credits

When a current 5-hour, weekly, or model window reaches 100% and usage credits
are enabled, the head and terminal switchboard replace exhausted meters with
**`[⚡ USAGE CREDITS · $12.34 left · $1.80/hr]`** in bold amber, in the exhausted meter's
position. Other windows stay visible; the burn meter
and time-to-empty projection disappear while the exhausted window is covered
by credits. The balance label takes priority over the other account meters
when the pane is narrow, without moving it ahead of the other meters when
there is room. The ordinary meters return when the window resets.

This is the **prepaid credit balance**, not the remaining monthly spend
allowance. While a window is exhausted, ondeck reads Claude's usage and
prepaid-credit endpoints using the signed-in Claude profile. On macOS the
token comes from Claude Code's Keychain entry, with its credentials file as
fallback; other platforms use the credentials file. No token is logged or
written to ondeck's cache, and ondeck never refreshes or changes credentials.
The first exhausted-limit snapshot triggers a balance check immediately on
startup. Network refreshes run at most once per minute per profile and
organization. Heads and the switchboard re-read the shared cache every few
seconds so they converge on the same result. Failed reads back off for a minute;
the last successful amount stays visible as `last $12.34 (... ago; retrying)`.
With no previous balance, the label reads `balance unavailable`.

The burn figure normally estimates the net balance decrease over up to five
minutes, after at least two minutes of observations: `≈$1.80/hr`. It uses the
balance snapshots already fetched, with no additional network requests.
An observed balance increase (such as a top-up), currency change, or gap over
three minutes starts measurement again. It is an estimate: other balance
adjustments can affect it. If a usable cumulative spend-counter history is
already available, that supplies an exact counter-derived rate instead.
History is shared across heads in a separate local file, survives restarts,
and cannot be erased by older heads writing their balance cache. The rate
reads `measuring $/hr` while history builds. This covers the account balance,
rather than an individual session.

Usage metadata and prepaid balance have separate endpoints. The credit reader
asks for usage metadata at most once per 15 minutes, whether the request succeeds
or fails; the existing per-model usage reader has its own 15-minute cadence.
Missing usage metadata never blocks the balance-derived estimate or discards
a successfully fetched balance. A separate cache version also protects
these values from heads still running an older binary during an upgrade.

API-key, third-party-provider, custom-endpoint, and explicitly supplied OAuth-token
sessions do not read the local subscriber's prepaid balance. If the local Claude
profile cannot be resolved, the existing limit meters remain visible.


## Configuration

`ondeck-head` reads `config.yml` from `$XDG_CONFIG_HOME/ondeck/` (default
`~/.config/ondeck/`). If only `~/.config/claudemux/` has a `config.yml`, it reads that
one instead; see [Coming from claudemux](#coming-from-claudemux). Every key, with its
default:

```yaml
summary:
  enabled: true
  tab_title: true
  model: haiku
  min_interval: 20s
  api_key_file: ~/.config/ondeck/env

head:
  show_last: true
  show_first: false

onepassword:
  default_account: ""
  accounts: {}

# Several Claude logins; see "Multiple Claude accounts". Omit for one login.
# claude:
#   default_account: work
#   select: project          # or least_used: pick the account with most headroom
#   accounts:
#     work:
#       config_dir: ~/.claude-accounts/work
#       color: blue            # optional badge color
#       label: A               # optional display-only name
#     personal: {}             # no config_dir = ~/.claude

launch:
  auto_worktree: false
  layout: ""
  shell_size: ""
  shell_command: ""
  project_dirs: []
  model: ""

teardown:
  command: /done

defer:
  auto_nudge: true

conductor:
  banner: scoreboard   # scoreboard (default), train, or none

web:
  listen: ""
  headline_interval: 2m
  control: false
  replies: []
```

- `summary.enabled` — turn the LLM summary off entirely (see **Billing** below).
- `summary.model` — the model for summaries, the status page headline and suggested
  replies. `haiku` (the default) means the Haiku version this ondeck release was tested
  with. `sonnet` and `opus` name this release's Sonnet 5.5 and Opus 5.5; they follow
  Anthropic's documentation but have not been tried against the API. A full id such as
  `claude-haiku-5-5` pins that version. See
  **Billing** below for what each costs and what happens when Anthropic shuts a
  version down.
- `summary.api_key_file` — where the Anthropic credential is read from. A *path*, not
  the key itself: the file is read as a stream, so it can be a FIFO your secret manager
  mounts and the key never touches disk (see **Secrets** below). Point it anywhere;
  `~` expands.
  If the key can't be read at startup (a locked 1Password FIFO, say), the head
  keeps re-trying about once a minute for two hours and enables summaries as
  soon as a read succeeds.
- `summary.min_interval` — minimum time between summary calls for an *active* session.
  This is the only thing bounding what an active session costs you, so treat it as a
  spending control. `0` is legal and means *no floor* — every turn may fire a call.
  A negative value is rejected at startup (it would remove the limit, not set one).
  A summarize call that fails outright (API error, no reply) is retried on its
  own fixed 30s floor while the pane has no summary yet, independent of this
  setting. No call goes out at all while the transcript holds no prompt or
  assistant turn — a brand-new session, or a continuation's not-yet-written
  successor — since the model would only invent a label for it; the first
  real turn's events fire the first call.
- `summary.tab_title` — rename each session's tmux window (and thus the terminal
  tab) to the short Haiku `tab` label, so a row of tabs reads like a list of what
  each session is doing. Default `true`. Set `false` to keep the status-pane
  summary but leave the window/tab untouched. Independent of `summary.enabled`.
- `head.show_last` / `head.show_first` — the raw-prompt context rows the status pane
  draws under its `topic`/`now` pair, top to bottom:

  ```
  🔔 Idle 3m  sonnet-5  ⟳ summarizing         ← state line   (always)
  ctx ███░░ 34%   5h ██░ 21%   wk █░ 12%       ← meters       (always)
  topic ❯ head shows last/first prompt rows    ← topic        (always)
  now   ❯ editing cmd/ondeck-head/tui.go    ← now          (always)
  last  ❯ go test ./...                        ← head.show_last   (default on)
  first ❯ add last/first rows to the head      ← head.show_first  (default off)
  ```

  `last` is next to the summary because it is the row that keeps moving — what you
  actually typed, beside the summarizer's account of it — and `first` is at the bottom
  because past the first few turns it has stopped changing. `show_first` ships off for
  that reason; turn it on for long sessions that drift, where *what was I actually asked
  for* stops being obvious from the topic.

  **These also size the pane.** There is no separate height key: `ondeck` asks the head
  for `head.rows` at launch (4, plus one per enabled row) and pins the pane to it on every
  resize, so a row you turn on always has a line to draw in. `head.rows` is derived, not
  writable — `head: rows:` in `config.yml` is an unknown-key startup error like any other
  typo. A session already running keeps the height it launched with; the new one takes
  effect on the next `ondeck` launch, the same as `launch.layout` and
  `launch.shell_size`.

  Both are ignored while the pane is on its keyless fallback — before the first summary
  lands, or with no API key at all, the two rows under the meters already *are*
  `first`/`last`, and a toggle would only print the same prompt twice.
- `onepassword.default_account` / `onepassword.accounts` — consumed by `ondeck`, not
  by the TUI itself, to pick a 1Password account when injecting an `op_env`. Ships empty;
  see [1Password](#1password).
- `launch.layout` — consumed by `ondeck`, not the TUI. Picks the pane arrangement for
  new sessions: `shell-right` (default), `no-shell`, `shell-bottom`, or `head-bottom` —
  see **Layouts** above. Empty (never chosen) behaves as `shell-right`. Set it with
  `ondeck setup`, the interactive picker, rather than hand-editing this file.
- `launch.shell_size` — consumed by `ondeck`, not the TUI. How much of the split the
  shell pane takes: a percentage (`"40%"`) or a column/row count (`"80"`). Empty means the
  layout's default — 30% beside `claude`, 20% below it. Overridden per project with
  `shell_size:` in `.project.yml`. A value that is neither is a startup error here; in a
  project file it is ignored in favor of the next source down. See **Sizing the shell
  pane** above.
- `launch.shell_command` — consumed by `ondeck`, not the TUI. A command line the shell
  pane runs at launch instead of coming up at a bare prompt. The pane drops to a normal
  shell when the command exits, so a command that isn't installed costs an error message
  rather than the pane. Overridden per project with `shell_command:` in `.project.yml`.
  Empty (the default) is a plain shell. See **Running something in the shell pane** above.
- `launch.auto_worktree` — consumed by `ondeck`, not the TUI. When `true`, a launch
  in a git repo's main checkout **on its default branch** marks the session as wanting a
  worktree rather than creating one at launch: `ondeck` prefixes both the `claude`
  command and the head pane's command with `env CLAUDEMUX_WORKTREE_PENDING=1`. The
  worktree itself doesn't exist yet at that point — `ondeck-head hook worktree` (a
  `UserPromptSubmit` hook) tells the model to call `EnterWorktree` **immediately before
  its first change to the repo's git state** — an edit, a new file, a commit — and not
  before, with a name derived from the task: 2-5 words, lowercase, dash-separated.
  That's why worktrees are now named things like `rename-worktrees-on-topic` instead of
  `lovely-wandering-lovelace` — the model, not ondeck, is naming them, and it has the
  task in front of it. And it's why a session that only reads, investigates, or answers
  a question never gets one at all: investigation happens in the main checkout, and the
  worktree appears the moment the first edit is due, not at launch and not on the first
  prompt. (An earlier version asked for the worktree "before any other tool call", which
  produced a worktree for every session including the ones that changed nothing.) The
  hook states the rule on the first two prompts and then stops — it stays in the
  transcript, so a long investigation still carries it when the first edit comes — and
  **at most twice per session** also means declining it (or an `EnterWorktree` that refuses
  on a dirty tree) doesn't nag you for the rest of the session. The status pane's
  `⚠ no worktree` warning matches: it appears only when the **main checkout gets dirtier**
  than it was when the head started while the session is still outside a worktree — the
  one outcome the marker exists to prevent — not merely because a turn ended without one.
  Feature branches, detached HEADs, existing
  worktrees, and non-repos are left alone. Override per launch with `ondeck -w`
  (mark the session regardless of config or repo state) / `-W` (never mark), or per
  project with `worktree: true|false` in `.project.yml`. Default `false`. `-w`/`-W`
  (and the config/`.project.yml` toggles) only take effect on newly created sessions —
  `ondeck -w <existing-session>` attaches without marking it, silently ignoring
  `-w`, the same way name/color only apply at creation. Combine with `-n` to force a
  new session if you need `-w`/`-W` to take effect.
- `launch.model` — consumed by `ondeck`, not the TUI. Passed to `claude` as
  `--model <value>` on every fresh launch: an alias (`opus`, `sonnet`, `fable`) or a full
  model id. Claude Code's `/model` saves its pick as the default for every later session,
  so one `/model fable` for a hard task quietly becomes the model for the next ten easy
  ones. This pins new ondeck sessions back to a known model. The flag lasts only for
  that session, and `/model` mid-session still works. A resume (`-r`, reboot restore)
  instead gets the model the session last ran on, read from its transcript
  (`ondeck-head session model <id>`), so a session you moved to fable comes back on
  fable. A resume with no answer in its transcript yet falls back to `launch.model`.
  Empty (the default) passes nothing on a fresh launch.
- `launch.project_dirs` — consumed by `ondeck`, not the TUI. The roots to search by
  name for a launch query that is not a real directory. A directory named *exactly* the
  query wins before zoxide is consulted (zoxide matches substrings, so `pa` would
  otherwise open a more frecent `1password-…` repo over a project called `pa`); prefix
  and substring matches come after zoxide misses — the fallback that keeps
  `ondeck <name>` (and the switchboard's `n` key) from simply failing on a repo you
  have never opened from the shell. Ships empty, which leaves resolution exactly as it
  was: directory, then zoxide, then nothing.

  ```yaml
  launch:
    project_dirs:
      - ~/Projects
      - ~/work
  ```

  A leading `~` expands. Each root is searched two levels deep — `<root>/<project>` and
  `<root>/<org>/<project>`, the layout you end up with once repos are grouped by GitHub
  org — and dotted directories are skipped, so a project's own `.claude/worktrees` never
  turns up as a launch target. A directory name matches the query exactly, by prefix, or
  by substring, in that order of preference: *every* exact hit beats *every* prefix hit,
  wherever it sits. Within one of those tiers the shallower path wins, then the earlier
  root, then alphabetical — so a query always resolves to the same project, and the order
  you list your roots in is the order they win ties. Nothing is ever ambiguous enough to
  prompt you: it either launches one project or reports that nothing matched.
- `teardown.command` — the wrap-up command the status pane types into the `claude`
  pane when you press `x`, and the one it watches for when you type it there yourself
  (see **Tearing down a session** below). Default `/done`. Set it to `""` to skip that
  step, making `x` a gated exit-and-kill — with nothing left to watch for either.
- `defer.auto_nudge` — when a linked defer's blocking session stops or closes, the head
  clears the defer and, if this is on (the default), also types a prompt into the
  session's `claude` pane; set it to `false` to clear the defer without typing anything.
- `conductor.banner` — the card shown when the conductor brings you to a session:
  `scoreboard` (the default), `train`, or `none` (see **The switchboard** above).
  Any other value is a config error.
- `web.listen` — where the switchboard serves its web status page (see **Sharing
  the fleet on the tailnet** above). `""` (the default) serves nothing.
  `tailscale:7474` binds this node's Tailscale IPv4 on port 7474; any other
  `host:port` is bound as written. A value with a missing or non-numeric port is
  rejected at startup, by name.
- `web.title` — the web status page's heading and browser-tab title. Default
  `ondeck fleet`.
- `web.hide_private_orgs` — GitHub owners whose private repos' sessions are left
  off the web status page (see **Sharing the fleet on the tailnet** above).
  Default empty: every session shows.
- `web.control` — serve the phone remote at `/remote` (see **Answering from your
  phone** above). Default `false`. Also needs `web.control_users`, or
  `ONDECK_REMOTE_TOKEN` (16+ bytes; hex from `openssl rand -hex 16` is easiest) in
  the lobby's environment or `summary.api_key_file`.
- `web.control_users` — email addresses that may control sessions after signing in
  through Cloudflare Access, with no token. Full ASCII addresses, compared without
  regard to case; no wildcards or bare domains. Needs `web.control: true` and
  `web.cloudflare_access`. Default empty.
- `web.cloudflare_access` — `hostname`, `team` and `aud` for a Cloudflare Tunnel with
  Access (see **Reaching it** above). All three or none. Default empty: every request
  that comes through Cloudflare gets a 403.
- `web.replies` — the remote's quick replies, in order. Empty keeps the defaults
  (`yes, go ahead`, `continue`, `commit and push`). Up to 6, each 1–200 characters.
- `remote.enabled` — serve the token-protected `/remote/` routes for the glasses
  (see **Glasses remote** above). Default `false`. Needs `web.listen` and
  `ONDECK_REMOTE_TOKEN` (16+ bytes).
- `remote.replies` — the fixed replies offered on an idle session, each 1 to 80
  characters with no control or format characters. A list replaces the
  defaults (`Yes, go ahead`, `Continue`, `No, stop and wait for me`); `[]`
  offers none.
- `remote.suggest` — offer suggested replies on an idle session. Default `true`;
  it uses `summary.model` and the summaries' API key, and is off when
  `summary.enabled` is false or there is no key.
- `web.headline_interval` — the floor between fleet-headline calls, with
  `summary.min_interval`'s rules: it bounds what the page costs, `0` means no
  floor, negative is rejected. A call only fires when the fleet's topics,
  summaries, states or blockers actually change, so a quiet fleet costs nothing
  whatever this is set to.

**An unknown key in `config.yml` is a startup error, not a silent no-op.** A typo like
`sumary:` fails loudly at launch instead of quietly behaving as if you'd written nothing.
A missing file is fine — that's just defaults.

## Multiple Claude accounts

If you use two Claude logins (say work and personal), switching `/login` in `~/.claude`
breaks every live session, because their signed thinking blocks belong to the old login.
So ondeck pins one account to each session at launch and never changes it. Declare the
accounts in `config.yml`:

```yaml
claude:
  default_account: work
  accounts:
    work:
      config_dir: ~/.claude-accounts/work
      color: blue          # optional badge color; ondeck picks one if unset
    personal: {}           # no config_dir = the login already in ~/.claude
```

To spread sessions across the logins by remaining headroom instead of by project, set
`select: least_used` (see below). To show short names in the UI, give accounts a `label:`.

An account with no `config_dir` uses `~/.claude` and launches with `CLAUDE_CONFIG_DIR`
unset; at most one account may do that. Names match `[a-z0-9][a-z0-9_-]{0,31}`. With no
`claude:` block nothing changes: one implicit account, no badges.

The account for a launch is, highest first: `ondeck -a <account>`,
`claude_account: <name>` in the project's `.project.yml`, then
`claude.default_account`. `default_account` is required once any account is declared:
leaving it unset, or naming an account that isn't listed, is a startup error. An unknown
`-a` name is an error that names it. A project file that names an account this machine
hasn't configured is skipped (with a warning, unless there is no `claude:` block), so
a committed `claude_account` never blocks a teammate's launch. The account covers the whole tmux session (shell
pane and hooks included). Handoffs resolve the *target* project's account. With more than
one account configured, sessions show an account badge and the lobby shows a meter row for every configured account,
idle or not; an account whose meters can't be read yet shows `meters unavailable`.

### Choosing by usage: `select`

`claude.select` decides how the account is picked for a new session:

- `select: project` (the default) is the behaviour above: resume record, then `-a`, then
  the project's `claude_account`, then `default_account`.
- `select: least_used` goes resume record, then `-a`, then the account with the most
  headroom. Project `claude_account` pins are ignored. Each account's pressure is the
  higher of its 5-hour and weekly used percent (a window that has reset counts as 0).
  Accounts with known usage that aren't maxed come first (lowest pressure wins), then
  accounts with unknown usage, then maxed ones; ties and "nothing known" go to
  `default_account`. Single-account setups are unaffected. The lobby's and phone
  remote's New pickers start on the same account and note "(least used)" when it isn't
  the default.

### Labels

`label:` is an optional, display-only name shown in the head badge, the lobby, the web
pages and `account list`. `-a` accepts a label in any case (`-a b`). Labels must be
unique and can't equal another account's name. Account keys (and so session records,
cache files and project pins) are unchanged.

```yaml
claude:
  default_account: work
  select: least_used
  accounts:
    work:     { config_dir: ~/.claude-accounts/work, label: A }
    personal: { color: yellow, label: B }
```

Resuming (`-r <id>`, reboot restore) always uses the account recorded for that session;
a `-a` that contradicts the record is an error rather than a switch. A session with no
recorded account (one started before accounts were configured) runs on `~/.claude`: it
resumes there, reboot restore relaunches it there, and the lobby and web page badge it as
the `~/.claude` account.

Manage account folders with the head binary:

```bash
ondeck-head account setup <name>   # create the folder, symlink the shared parts of ~/.claude
ondeck-head account check [name]   # report missing or replaced symlinks
ondeck-head account login <name>   # throwaway claude on that account: run /login, then /exit
ondeck-head account list           # accounts and their folders
```

`setup` links what describes you or the machine (settings, `CLAUDE.md`, skills, plugins,
`projects/`, history) and leaves the login (`.claude.json`, keychain item) per account.
When the account has no `.claude.json` yet, `setup` seeds one from `~/.claude.json`
without its login and account keys (`oauthAccount`, `userID`, subscription, org and
API-key state), so onboarding and project trust carry over; an existing one is never
touched. **Run `ondeck-head account login <name>` once before launching detached
sessions on a new account**, or they stop at the login screen. Your user-level MCP servers from the `~/.claude` account are synced into the others at
launch. **MCP logins are per account — run `/mcp` once in each.** The lobby also warns at
startup when an account folder needs repair.

## `.project.yml`

`ondeck` reads an optional `.project.yml` from the root of the project directory you
launch it in. See [`.project.yml.example`](.project.yml.example) for the full format:

```yaml
color: blue          # tmux status-bar / iTerm2 tab color
name: my-project      # titlebar and lobby label (Claude's session name is the tmux name)
emoji: 🧵             # this project's badge (optional)
description: Terminal multiplexer for a fleet of Claude sessions  # one line, shown on the web page (optional)
worktree: true        # opt this project in/out of the auto-worktree marker (optional)
shell_size: 40%       # how big this project's shell pane is (optional)
shell_command: gh-hud --repo mquinnv/ondeck  # run it in that pane (optional)
op_env: abcdefghijklmnopqrstuvwxyz  # 1Password Environment ID (optional)
op_account: my.1password.com        # 1Password account for op_env (optional)
claude_account: work                # Claude account for this project (optional)
```

`shell_size` and `shell_command` override `launch.shell_size` / `launch.shell_command`
from `config.yml`, which is what makes a project-scoped invocation — a dashboard pointed
at *this* repo — a property of the repo rather than of your global config.

`shell_command`, `op_env` and `op_account` take effect only once you approve them; see
[Project approval](#project-approval).

**`.project.yml` is gitignored by this repo on purpose, and `op_env` should not be
committed** — it's an identifier that points at your secrets. Copy the example instead
of tracking the real file:

```bash
cp .project.yml.example .project.yml
```

**`.claudemux.yml` is deprecated.** It still works and wins when a directory has both,
because some projects keep local settings in it beside a committed `.project.yml`. To
move off it, rename it to `.project.yml`; every version reads that name. When the two sit
at different depths, the nearer file wins regardless of name, so a subdirectory that
carries its own config is never overruled from above.

## Project approval

Three keys in a project's `.project.yml` (or `.claudemux.yml`) run a command or read
secrets: `shell_command`, `op_env` and `op_account`. A repository you clone can ship
that file, so since 2.0.1 ondeck uses those three only after you approve their exact
values for that project. The other keys (`color`, `name`, `emoji` and so on) need
nothing.

- **A launch from a terminal** (`ondeck DIR`) shows each value, with control characters
  made visible, says what it does, and asks `[y/N]`. Yes is remembered. No launches
  without them.
- **Every other launch** never asks: the lobby's `n`, the remote's New, handoffs, reboot
  restore, wake and reopen. It launches without them, and the shell pane shows one line
  naming the command that approves them. With no shell pane, the line appears over the
  `claude` pane.
- **`ondeck approve [DIR...]`** shows the values and asks, for each directory named, or
  the current one. It needs a terminal.

An approval covers those exact values: change, add or remove one and ondeck asks again.
It covers the text of the command, not what the command runs. If you approve
`shell_command: ./dev.sh`, the project's `dev.sh` runs at every launch, whatever the
repository later puts in it: a pull or a branch switch can change it without a new
question. Approve a script in a repository you do not control only as far as you
trust its next commit.
A repository's main checkout and its worktrees share one approval. A subdirectory with
its own project file gets its own. Approvals are kept in
`~/.claude/claudemux/approved-projects.json`. `launch.shell_command` in your own
`config.yml` is yours, and never asks.

## 1Password

A project can load a 1Password Environment into its session: `claude`, the shell and
everything started in them get its variables, and no `.env` file touches the disk. Name it
in the project's `.project.yml`:

```yaml
op_env: <Environment id>
op_account: my.1password.com   # optional
```

then approve it once, with `ondeck approve DIR` or by answering `y` at a terminal launch
(see [Project approval](#project-approval)). Until then the session starts without it.

The account `op` reads from is the first of these that is set:

1. `op_account` in the project file;
2. `onepassword.accounts.<org>` in `config.yml`, where `<org>` is the GitHub owner of the
   project's `origin` remote;
3. `onepassword.default_account`;
4. `op`'s own default.

```yaml
onepassword:
  default_account: my.1password.com
  accounts:
    acme: acme.1password.com
```

The session opens at once. The `claude` pane shows a waiting screen while you approve
1Password's prompt, then `claude` starts with the variables. Once approved, the read
takes about a second on `op` 2.42 or later. Any key skips the wait and starts `claude`
without them. If the read fails, `claude` starts without them and says so. It is one
authorization per session: panes started later inherit the variables, and `claude`
never calls `op` itself. The shell pane gets them too, unless you have already started
something in it, and a `shell_command` starts once they are loaded. No value is ever put
on a command line.

The session also gets `ONDECK_OP_ENV` set to the Environment's id (and
`CLAUDEMUX_OP_ENV`, the old name). A project whose scripts wrap commands in
`op run --environment <id> -- …` can check it to skip `op`, and its per-call prompt, when
that Environment is already loaded:

```sh
[ "$ONDECK_OP_ENV" = "<id>" ] && exec "$@"
exec op run --environment "<id>" -- "$@"
```

It needs the 1Password CLI, `op` (on WSL, see
[Linux, and Windows via WSL2](#linux-and-windows-via-wsl2)). The API key for summaries can
come from 1Password too: see [Secrets and secret managers](#secrets-and-secret-managers).

## Appearance: light and dark

There is nothing to set. The lobby asks tmux for its client's theme (`#{client_theme}`) on
every poll, so it follows a system that switches at sunset without a restart. The switcher
popup and the conductor's arrival card read it when they open. Where tmux can't tell (an
older tmux, or a terminal that doesn't report it), ondeck goes by the terminal's
background as it was at startup. For the web pages, see **Answering from your phone**.

## Appearance: project colors

The `color:` field in `.project.yml` drives two things at once, so a session is
visually identifiable at a glance:

- **The tmux status bar and active-pane border** for the session are tinted to that
  color (the foreground auto-picks black or white for contrast).
- **The terminal tab**, via iTerm2's tab-color escape sequence, is tinted to match — so
  the tab in your terminal and the session inside it share a color.

`color:` accepts a named color (`red blue green yellow purple orange pink cyan`) or a
`#rrggbb` hex value. With no `color:`, ondeck leaves tmux and the tab at their
defaults.

The tab coloring is **iTerm2-specific**. Other terminals silently ignore the escape
sequence — you still get the tmux status-bar color, just not the tab tint. Nothing
breaks; the color simply doesn't appear on the tab.

### Project emoji

`emoji:` in `.project.yml` gives a project a badge. It leads the tmux window name (and
so the window list and the terminal titlebar, as `crm · 🧵 crm bundling`), sits in the
status pane's state line beside the project's `name:`, and gets its own column in the
switchboard ahead of the session name (the switchboard's topic column drops it, so it
shows once).

It must be a single emoji (one grapheme, so `👨‍💻` and `🇺🇸` are fine) no more than two
cells wide, and one that is an emoji by default. Glyphs that are text characters turned
into emoji by an invisible variation selector — `🛠️ ⚙️ ⚠️ 🎛️ 🍽️ ✏️` and the like — are
rejected: tmux counts them two cells wide while iTerm2 draws them in one, so everything
after one on a line lands a column off, and the switchboard rows jitter as tmux repaints
them. Pick the emoji-by-default neighbour instead (`🔨` rather than `🛠️`, `🍴` rather
than `🍽️`). Anything rejected — two emoji, a word, an empty value, a variation-selector
glyph — is ignored and the project simply has no badge, the same leniency a mistyped
`color:` gets. Like the color, it is read once when the session starts.

### Action emoji

The state that used to be a colored dot is now an emoji, beside its word — in the status
pane's state line and in the switchboard's state column:

| | | | |
|---|---|---|---|
| 🔔 Idle | 🧠 Thinking | 🔧 Tool | 🙋 Asking |
| 🛑 Awaiting | ❌ Error | 🧹 Compacting | 🔄 Working (background) |
| ❓ Unsure | ⏳ Starting | | |

The switchboard's state word is orange for a session waiting on you and grey for one
you have snoozed. Deferred sessions wear the ` DEFER ` badge. The row's leftmost cell is
the family bar: a `▌` in the launching session's color runs down the left edge of every
session in a handoff family (a session and the sessions it launched, drawn as a tree
below it), and is blank beside a session on its own. The tree glyphs sit ahead of the
project emoji, so a child steps right at the row's left edge. The web status page draws
the same family bar as a colored left edge. These are built in — not configurable per
project.

Every emoji is padded to a fixed two-cell slot by measuring it, not by assuming its
width, so a narrow glyph cannot knock the switchboard's columns out of line. The badge
column and the emoji in the state column make each switchboard row six cells wider than
before emoji.

### Tab titles

The status pane's summarizer also produces a short 2–4 word label for the
session, and ondeck renames the tmux window to it. As the session's focus
settles, the label goes from the launch default to something like `crm
bundling`. Because it is the tmux window name, it also appears as the window
label in the tmux status bar.

The terminal's tab and titlebar show that label behind the project it belongs
to — `crm · crm bundling` — so a window announces its project from the moment it
opens, before any label has landed, and two sessions that settle on the same
topic stay tellable apart. The project is the `.project.yml` `name:` when one
is declared and the session name otherwise, the same pair the `r` reset uses
below. Only the titlebar carries the prefix: the tmux status bar keeps showing
the bare label, since the session name already sits a column to its left.

This needs no tmux configuration — ondeck sets `set-titles` itself. It applies
only inside tmux, and only while summaries are on; turn it off with
`summary.tab_title: false`. Outside tmux there is nothing to rename.

**Worktree names.** When the head *observes* a session move from outside a worktree
into one — the signature of `ondeck-head hook worktree` having just created one — the
tab takes that worktree's name, dashes rendered as spaces, ahead of any Haiku label. It
holds until the summarizer's topic replaces an already-established one, at which point
Haiku's label takes over the tab for good. A session already sitting in a worktree when
the head started never counted as a transition, so it skips straight to Haiku's label.

**Pinning the tab.** Click the status pane and press `r` to put the tab back the
way it launched: the window name returns to the project's `name:` (or the
session name), and the tmux status bar, active pane border, and iTerm2 tab color
are repainted from `color:`. The tab then stays put — summaries keep running,
but they stop renaming the window — and the status pane shows `⬚ pinned`. Press
`r` again to hand control back; the current label is re-applied straight away.

Sessions cloned with `-n` share one `.project.yml`, so `webapp-2` restores to
`Webapp 2` rather than colliding with `webapp`'s `Webapp`.

**Refreshing the summary.** Summaries normally land on their own, when a turn
ends, and no more often than `summary.min_interval`. Click the status pane and
press `u` to run one now — the interval is skipped, because a refresh you asked
for should not quietly do nothing just because an edge fired seconds ago. While
the call is out the pane shows `⟳ summarizing`; an armed teardown takes that
slot back, since it is the one that needs an answer. `u` does nothing when there
is no API key, and a second press while a call is in flight is ignored rather
than billed twice. A pinned tab stays pinned: the summary and topic refresh, the
window name does not.

**Toggling conduct mode.** While the conductor is live, the status pane shows a
`⏵ conduct` chip — a standing notice that you may be carried elsewhere when this
session finishes. Click the pane and press `Space` to turn conducting off (and
again to turn it back on), exactly as `Space` does in the lobby: the head hands
the request to the lobby, which flips the mode for the whole fleet. The chip
answers the keypress immediately and settles on what the lobby actually did
within a couple of seconds. With no lobby running there is nothing to conduct,
so the chip is absent and `Space` does nothing. While a `#stay`-marked prompt
(see **Staying for one prompt** above) is running, the chip reads `⏸ #stay`
instead — this turn will not carry you away — which is also how you can tell the
marker was recognized.

**Deferring from the status pane.** Press `d` to defer this session, or on a deferred
one to ask why it is unblocked — the same mark the lobby's `d` sets on the
selected row (see **Deferring a session** above). Either way the prompt takes the
chip's place on the top line, `s` does the same but also puts the session to sleep (defers it, then shuts its tmux session down, only while Claude is idle; `S` pre-fills the blocker), and `D` re-opens the blocker prompt pre-filled to edit the blocker without
clearing the defer; the pane then shows a `◆ defer: <blocker>` chip while it's
set, and the mark persists on the tmux session itself, so it survives a head
restart and is visible to the lobby with no head running at all. With a lobby
conducting, the mark also carries you out of here — on to the next waiting
session, or back to the lobby.

**Restarting the status pane.** Press `R` (capital) to restart it in place. The
process re-execs the `ondeck-head` binary as it stands on disk right now, so
this is how you pick up a rebuild or an edited `config.yml` without touching the
session — the pane keeps its size and position, and `claude` is never disturbed.
The lobby does the same thing on its own, with no key to press, whenever the
binary on disk changes underneath it; the conductor's escort, snoozes, and
paused-session state survive that restart via a short-lived handoff file at
`~/.claude/claudemux/conductor-handoff.json`, read once on startup and ignored
if it's older than 30s.

**Keyboard cheatsheet.** Press `?` in the head or switchboard to show its own
keyboard shortcuts. Entries pack across the full width, so a wide four-row head
shows the whole cheatsheet. If the pane is too small, use `↑`/`↓` or `j`/`k` to scroll, `Page Up`/
`Page Down` to page, and `Home`/`End` to jump. Press `?`, `Esc`, or `q` to
close the cheatsheet and return to the head. Session-action keys are inactive
while help is open; `Ctrl+C` still quits. The switchboard pauses conducting
while its cheatsheet is open.

`q` and `ctrl+c` quit instead (`esc` only cancels an armed close; it never quits), and quitting **closes the pane**: the head
is the pane's program, and a clean exit is not the failure that
`remain-on-exit` keeps a pane open for. Nothing else is harmed — `claude` and
the shell pane carry on — but the only way back is a new session, which is what
`R` exists to avoid. An armed teardown does not survive a restart; it disarms,
the same as it does across any other head restart.

**Restarting `claude`.** Press `c` to restart the `claude` pane itself — for a
`claude` that has hung, crashed, or needs to pick up a new build or an edited
settings file. The first press arms: the status pane shows
`↻ restart claude? c resume · n new`. Then:

- `c` again resumes the session the pane is following — `claude --resume <id>` —
  so the conversation carries on where it left off. If another live session has that
  conversation open, it refuses and names that session.
- `n` starts a new session in the same pane instead.
- `esc` cancels.

Either way the pane is respawned with the exact command `ondeck` launched it
with, so the permission mode, project name, color and worktree marker all come
back as they were. This is a kill, not a polite exit: the running `claude` is
terminated on the spot, which is the only thing that works on a hung one. Nothing
that had reached the transcript is lost, and a `claude` that already exited (its
pane held on screen with the error) is restarted in place the same way.

Whenever a `claude` that was running has no live pane any more — it crashed and
its dead pane is still on screen, or it exited cleanly and tmux closed the pane
(ondeck has tmux keep only panes whose program failed) — the status pane
says `no claude pane — c to restart`. It does not say this while a freshly
launched `claude` is still starting up. `c` respawns a dead pane in place; if tmux removed the pane, it
puts a new `claude` pane back where the old one was (beside the shell, or above
or below the status pane, as the layout had it). The new `claude` starts in the
directory it was last working in (when resuming, the one whose project holds
the session's transcript) while that still exists, otherwise the directory
the session was opened in (the one `ondeck` resolved it to, not the shell's
current directory). It resumes the session the status pane follows,
or the session recorded when the status pane follows none and no `claude` is
running. The status pane
keeps a copy of the launch command on its own pane, and a status pane that
follows its session (the default, not one pinned with `--session`) adds that
directory and the session id once it has seen a live `claude` with a
transcript, so this works even after the status pane itself was restarted. If
tmux does not answer when `c` is pressed, nothing is recreated and the status
pane says `tmux not answering`. Once it has seen its `claude` go (the
`no claude pane` chip is up), the status pane keeps showing that session,
rather than picking up whichever other session in the same project wrote last.

The status pane follows along on its own — it rebinds to the resumed or new
session as soon as `claude` announces it. While a session has no transcript yet
(`c` right after launch) there is nothing to resume, so the chip offers only
`n new`. `c` does nothing while a teardown is in flight, and `x`/`X` do nothing
while a restart is armed; outside tmux `c` does nothing at all.

**Opening a shell.** Press `t` to split a shell off the right of the `claude`
pane and move the focus into it — the `shell-right` layout's pane, on demand: for
a `no-shell` session, a shell you closed, or a second one. It starts in `claude`'s
current directory (a worktree it entered mid-session included) and is as wide as
the launch shell would be — the project's `shell_size`, else `launch.shell_size`,
else 30%. It is a plain shell; `shell_command` is not run in it. Outside tmux `t`
does nothing.

**Handoff breadcrumbs.** A session another Claude session launched (see
[The handoff skill](#the-handoff-skill)) shows the whole chain in place of its
project badge — `🛒 storefront › 🚢 storefront-deploy` — and `p` switches you to the
parent, one step up. Each step is the project's emoji and `name:`, falling back
to the session name; a chain deeper than two keeps the root and the parent and
elides the middle. A link holds only while the parent is still running and is
the same session that launched this one (the lobby's family rule), so once a
parent closes the breadcrumb ends there and `p` does nothing.

### Tearing down a session

When the work is finished, click the status pane and press `x`. It runs the whole
wrap-up in order:

1. The first press types `teardown.command` (`/done` by default) into the `claude`
   pane and submits it. Answer whatever it asks exactly as you would have by hand.
   The status pane shows `⏻ wrapping up…`.

   You can also just **type the wrap-up command in the `claude` pane yourself** — the
   status pane notices and arms the same watch, showing `⏻ watching your wrap-up…`.
   Nothing is re-typed, so the wrap-up runs once; the rest of the sequence is identical,
   and step 3 still needs a real key press. This is what stops a hand-typed `/done` from
   ending with the session sitting in a deleted worktree, and stops the `x` you would have
   pressed afterwards from running the whole wrap-up a second time.

   It matches the command's own name, so `/done`, `/my-plugin:done` and any other
   plugin-qualified spelling all count (Claude Code rewrites slash commands, so the
   transcript rarely holds the bare form). `/done-something` and `/undone` are different
   commands and are ignored. Typing it arms the watch in **every** session, worktree or
   not — what differs between the two is the evidence the ready gate demands before it
   will offer the second press (see step 2).
2. Once the wrap-up has actually reached `claude` and the turn has ended, the pane checks
   whether it's safe to offer the kill, and what "safe" means depends on the session:
   - **Working in a worktree**: the session's worktree must be gone. If the wrap-up
     bailed — uncommitted work, unpushed commits, you declined — the worktree is still
     there, so the gate never opens and the pane says `⏻ worktree still present` instead.
   - **Not in a worktree**: there's no worktree deletion to check, so the gate instead
     holds the wrap-up to its own success bar — a clean tree and nothing unpushed. A
     dirty or unpushed tree blocks with the reason named right in the chip:
     `⏻ blocked (dirty tree)`, `⏻ blocked (unpushed)`, `⏻ blocked (no upstream)`.

   Either way, once the gate opens the pane shows `⏻ press x to tear down`. `esc`
   dismisses a blocked or ready teardown the same as any other in-progress one (see
   below). A ready gate is also re-checked against anything typed afterwards: if you
   keep working past the point it opened, the next prompt that isn't the wrap-up command
   itself drops the teardown back to idle instead of trusting evidence that may no longer
   be true — the pane says `⏻ session resumed`.
3. The second press — `x` at the `⏻ press x to tear down` chip — sends `/exit`, shows
   `⏻ exiting claude…` while it waits for `claude` to actually be gone, and then kills
   the tmux session. If `claude` takes more than 15 seconds to quit, the chip reads
   `⏻ still closing: waiting for claude to exit · esc cancels`, and the session still
   closes once it does. `esc`, or a new prompt in the session, calls that off. A
   `claude` started in the shell pane meanwhile is never killed: the close waits for it.

Whatever the status pane types — the wrap-up command in step 1, `/exit` in step 3 — it
clears the `claude` prompt first (a `ctrl+u`, which is a no-op on an empty line). A
keypress that lands a beat before focus reaches the status pane goes into the `claude`
input instead, and without the clear it would have been submitted as `x/exit` — a prompt
to the model, not a command. The same goes for a half-typed draft left in the prompt.
With Claude Code's vim mode on and the prompt in NORMAL mode, typing would run the text as
vim commands (`/exit` would end up submitting a stray `t`), so the status pane presses `i`
first when the box is empty and waits for `-- INSERT --`; a NORMAL box holding a draft is
refused with `prompt is in vim normal mode; press i in claude and try again`.

The worktree the gate watches is the one **the session's working directory is in** — the
cwd from its transcript. `ondeck -w` (or `launch.auto_worktree`, or `worktree: true`
in `.project.yml`) only marks the session as wanting one; it's the model, prompted by
`ondeck-head hook worktree`, that actually calls `EnterWorktree` and moves the
session's cwd there, typically during its first response. The gate reads that cwd
regardless of when the move happened, so it holds just as well for a worktree entered
mid-session as it would have for one that existed at launch. That is not where the
status pane itself was started, so the check holds for the common case of a
session that ends up working in a worktree.

It follows the cwd, though, not the work. A session whose cwd stays in the main checkout
while it drives a worktree by explicit path (`git -C <worktree> …`) gets **no** worktree
verification — the gate falls back to the non-worktree bar (clean tree, nothing
unpushed) against the main checkout, even though the status line may show a worktree
chip for it. The chip tracks where the commands are going; the gate tracks where the
session is sitting.

`esc` cancels a teardown in progress, and every chip it can still cancel ends in
`· esc cancels` to say so — including the one a typed `/done` arms on its own,
which you never pressed a key to start. **It does not undo anything** — by then the
wrap-up command has already run; cancelling only stops the status pane from driving
the rest.

Nothing here is silent. Every abort names its reason on the status line —
`⏻ wrap-up didn't submit` (the command never reached `claude`),
`⏻ claude didn't exit` (it was still running after 15 seconds and nothing showed that
`/exit` had gone in, so the session was left alive), `⏻ no claude pane`, `⏻ session rotated` (the pane re-bound to a different
session mid-teardown, so what was armed no longer applies), `⏻ session resumed` (new
work landed after the ready gate opened, so it was withdrawn rather than trusted).

Outside tmux `x` does nothing at all: there is no pane to type into and no session to
kill.

**Tearing down without a wrap-up.** Press `X` (capital) twice. The first press arms —
`⏻ kill session? press X` — and the second sends `/exit`, waits for `claude` to be
gone, and kills the tmux session. Nothing is typed into the `claude` pane, no wrap-up
runs, and no gate has to open.

This is the escape hatch for when the gated ladder can't get its evidence. The `x`
ladder only offers the kill once it can *prove* the wrap-up succeeded, and that proof
is destroyed by things that have nothing to do with whether the work is finished: a
transcript rotation mid-wrap-up withdraws the watch, a `/done` that tidies up but
leaves the branch unpushed never opens the gate, and a session with no worktree and no
upstream can't open it at all. Re-running a wrap-up that has already run, to coax a
chip out of the status pane, is the wrong fix — `X` says "I've decided this session is
finished" and needs nothing but the two presses.

The two ladders never cross. `X` does nothing while an `x` teardown is in flight, and
`x` does nothing while `X` is armed, so the key that skips wrap-ups can never commit
one that's still running. `esc` cancels either, and an `X` arm is withdrawn the moment
any new prompt lands in the session — including the wrap-up command itself, which is
exactly when a one-keystroke kill should stop being armed. Outside tmux `X` does
nothing, same as `x`.

## tmux notes

**ondeck needs no `~/.tmux.conf`.** It sets everything it depends on per session at
launch — the status-bar style, the split layout, and a `window-resized` hook that
re-pins the `ondeck-head` pane to exactly `head.rows` rows on every resize (including
on attach). That hook exists specifically to cope with tmux's default `window-size latest`
behavior, which otherwise redistributes pane heights when a client attaches and would
shrink the head pane, clipping its bottom rows. So the tool works out of the
box regardless of your tmux configuration; it doesn't read, require, or recommend any
particular settings.

The one hard requirement is that `tmux` is installed and on `PATH` (Homebrew installs it
for you; see [Dependencies](#dependencies)).

## What leaves your machine

ondeck has no server of its own and sends no telemetry. This is everything it sends, and
each only when that feature is in use:

- **The Anthropic API, with your API key** (see [Billing](#billing)). A summary sends the
  session's first prompt and reply, its recent prompts and Claude's replies (each cut
  short), and the names of the tools used, not their input or output. The headline sends
  each session's name, state, topic, summary and blocker. Suggested replies send the
  bottom of the session's screen (phone and browser) or Claude's last message (glasses).
  With `ANTHROPIC_BASE_URL` set, this goes to that gateway instead.
- **Anthropic, with your Claude login.** For the per-model weekly meters, ondeck starts
  `claude` for a moment, which talks to Anthropic as it always does (no message, no
  tokens). While a usage window is at 100%, it reads your prepaid credit balance with
  Claude Code's own sign-in.
- **GitHub.** `gh pr view`, with your `gh` login, for the CI and review status of PRs a
  session linked. With `web.hide_private_orgs`, one anonymous request per repository to
  ask whether it is private.
- **1Password**, through your `op`, for an approved `op_env`.
- **Cloudflare**, with `web.cloudflare_access`: its public signing keys, to check
  sign-ins.
- **Your own web page**, to whoever can reach `web.listen`. The status page shows
  prompts, topics and summaries, and the remote shows each session's screen. See
  [Reaching it](#reaching-it-tailscale-and-what-else-works).

## Billing

Four things in ondeck are **calls to the Anthropic API, made with your own
`ANTHROPIC_API_KEY` and billed to your account**. Nothing else ondeck does is billed:
the `claude` process behind the per-model weekly meters sends no message and runs no
inference (it does cost ~2.2s and one firing of your `SessionStart` hooks per poll; see
**The statusline command and the account meters**).

| Call | When it runs | How often, at most | How to turn it off |
|---|---|---|---|
| Session summaries (the `topic`/`now` rows and the tab title) | while a session is working | one per session per `summary.min_interval` (default 20s); none while it is idle | `summary.enabled: false` |
| Status page headline | while someone has had the page open in the last 5 minutes and a session's state, topic, summary or blocker changed | one per `web.headline_interval` (default 2m) | leave `web.listen` empty, or `summary.enabled: false` |
| Suggested replies, phone remote | when a session waits on you and the remote is open | one successful call per screen; a failure waits 30s to 10m before the next try | leave `web.control` off, or `summary.enabled: false` |
| Suggested replies, glasses | when a session waits on you | one per waiting spell | `remote.suggest: false`, or `summary.enabled: false` |

`summary.enabled: false` turns all of them off at once. With no API key at all they are
off too: the status pane shows the raw first and last prompts instead, and nothing is
billed. **If you already have `ANTHROPIC_API_KEY` exported in your shell for other
tools, ondeck picks it up and starts billing you without a separate opt-in.** Set
`summary.enabled: false` if you don't want that.

### What it costs

All four use `summary.model`. The default, Claude Haiku 5.5, costs **$0.10 per million
input tokens and $0.50 per million output tokens** for prompts up to 100K tokens (every
ondeck prompt is far shorter). Checked 2026-12-17; see Anthropic's
[pricing page](https://platform.claude.com/docs/en/about-claude/pricing) for current
prices. Claude Haiku 4.5, the default before ondeck 2.0.1, costs $1 and $5.

### Which model: `haiku`, or a pinned version

```yaml
summary:
  model: haiku               # the default
```

`haiku` means the Haiku version this ondeck release was tested with (Claude Haiku 5.5 in
2.0.1). It moves up when you install an ondeck release that was tested with a newer
one. It also moves by itself in one case: if Anthropic shuts that version down, ondeck
asks the API for the newest Haiku your key can use and switches to it, so summaries keep
working. It never moves to Sonnet or Opus. `sonnet` and `opus` work the same way, at
their own prices, but were built from Anthropic's documentation and not yet tried
against the API.

```yaml
summary:
  model: claude-haiku-5-5    # pinned
```

A full model id is used exactly as written and never changes by itself, not even at a
shutdown. When Anthropic shuts that version down, summaries stop, and the status pane
and the phone remote show a notice naming the model and the fix (`summary.model:
haiku`). A config that names `claude-haiku-4-5` keeps Haiku 4.5 until you change it.

Behind a gateway (`ANTHROPIC_BASE_URL`), `haiku` still means `claude-haiku-5-5`, and a
gateway that does not serve that model refuses every call. After two refused calls in a
row the status pane shows the error the gateway gave. Set `summary.model` to a model id
the gateway serves.

To see how two models compare on your own sessions before you switch, run
`scripts/compare-summary-models` from a checkout (it needs Go). It sends parts of your
20 most recent sessions through both, shows the answers side by side with tokens, cost
and speed, and asks before it spends anything.

## Secrets and secret managers

Two keys are recognized: `ANTHROPIC_API_KEY` and `ANTHROPIC_BASE_URL` (the latter for
users behind an Anthropic-compatible gateway). They are read from a plain `KEY=value`
env file, **separate from `config.yml`**, at the path `summary.api_key_file` names
(default `~/.config/ondeck/env`).

**Why a second file, rather than a key in `config.yml`?** Because the secret is read as a
byte *stream*, which lets it be a FIFO your secret manager mounts — so the key never
lands on disk. Secret managers serve dotenv, not YAML; an API key written as a YAML
scalar would have to be a real file in plaintext. `config.yml` therefore *names* the
secret's source instead of containing it.

Precedence, highest first:

1. The **process environment** — always wins. This is what makes `op run` work with no
   file at all.
2. `ONDECK_ENV`, if set — overrides the configured path *outright*; nothing else is
   consulted.
3. `summary.api_key_file` from `config.yml` (default `~/.config/ondeck/env`).

Three ways to provide the key:

**1. Plain file** — the baseline:

```bash
mkdir -p ~/.config/ondeck
cat > ~/.config/ondeck/env <<'EOF'
ANTHROPIC_API_KEY=sk-ant-...
EOF
chmod 0600 ~/.config/ondeck/env
```

One `KEY=value` per line, `#` comments allowed, no quoting.

**2. `op run`** — no file at all, since the process environment beats the file:

```bash
op run -- ondeck-head
```

**3. Mounted FIFO** (e.g. a 1Password Environment) — mount the Environment so it serves
its contents as a named pipe. `ondeck-head` reads the file as a byte stream, not as a
regular file, so the key never has to land on disk in plaintext.

If your secret manager already mounts the pipe somewhere else, point at it rather than
moving the mount:

```yaml
summary:
  api_key_file: ~/.config/some-other-place/env
```

Two behaviors are expected with a FIFO-backed env file and are not bugs:

- **Contention is expected.** A FIFO serves one reader at a time. If several
  `ondeck-head` panes start at once, they race on the open and the losers see an empty
  pipe. `ondeck-head` retries with backoff (50ms, 150ms, 400ms) and the losers succeed
  milliseconds later.
- **A locked agent degrades, it does not hang.** Opening a FIFO with no writer on the
  other end blocks forever. `ondeck-head` times out after 2 seconds and runs *without*
  summaries rather than freezing the TUI. The retries above do **not** multiply that
  wait: a read that times out means there is no writer at all, which retrying cannot
  fix, so it stops immediately. Only an empty-but-prompt read — real contention — is
  retried. Worst case is one 2-second timeout, not four.

## License

MIT — see [LICENSE](LICENSE).
