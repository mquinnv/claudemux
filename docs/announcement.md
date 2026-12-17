<!--
Before posting, check:
- The link works (the repo was renamed on 2026-12-17).
- The numbers, from `git log` on 2026-12-16: first commit 2026-07-14, 863 commits,
  668 with a Claude Co-Authored-By line, 38 specs and 42 plans in docs/superpowers,
  and 76 commits titled "address PR review findings", "apply selected review
  suggestions" or "address scoped review findings". The post says "more than" a
  round number below each, so more commits keep it true. Recheck only if history
  is rewritten.
- That the review rounds were all run by separate Claude agents (pr-loop and the
  subagent-driven reviews). The commit messages say "review findings", not who reviewed.
- Attach lobby.png, lobby-light.png, arrival.png, remote-phone.png and web-status.png from docs/screenshots, in that order.
- It is 572 words, title included.
-->

# ondeck (free, open source): go straight to the next Claude Code session that needs you, from your terminal, phone, browser or smart glasses

Most tools for running many Claude Code sessions show you a list, and you go and look. The popular ones I checked notify you or give you a key to press. **ondeck moves your terminal for you.** When a session needs you, you land in it. Answer, and you land in the next one, in a fixed order: sessions you marked first, then ones finishing up, then the longest waiting. Move yourself and it stops until you are back in the lobby.

Each session is a tmux workspace with Claude, a shell and a status bar. One lobby watches them all.

* **Hand work to another repo.** When a session finds work that belongs in a different project, Claude opens a new session there, under that repo's own CLAUDE.md and hooks, and sends it a written brief. With nothing else to do, the first session steps out of your queue, and picks up again when the second one reports back. The lobby shows the two as one family.
* **Defer** does the same for anything else a session is stuck on: a review, a build, a person. It stays out of your way until you clear it. Link it to another session and it clears itself when that one is done, nudges Claude to check the result, and wakes the session if it was asleep.
* **The terminal, a phone, a desktop browser and Even G2 glasses** walk the same queue, served from your own machine over Tailscale. The phone and browser also work through a Cloudflare Tunnel, behind a Cloudflare Access sign-in.
* **New sessions start on the model you set.** Claude Code remembers your last `/model` pick, so one forgotten `/model fable` can burn your week. ondeck can pin every new session back to your usual one.
* **1Password built in.** Name a 1Password Environment in a project's config and its secrets load into the session when it starts, with no `.env` file on disk.
* **A read-only status page** lets coworkers see what every session is working on, without being able to touch any of them.
* **Work and personal Claude accounts** run side by side, with usage meters for each. When your default account hits its limit, new sessions from the picker start on one that still has room.

## When to use something else

For a few sessions, Claude Code's own agent view may be enough. ondeck needs tmux on macOS, Linux or WSL2, it only runs Claude, and there is no native phone app or push notification.

## How Claude helped

I built it with Claude Code, and I pretty much never run Claude Code outside it anymore. Since the first commit on July 14 there have been more than 850 commits, and Claude is co-author on more than 650. Bigger features started as a design written with Claude (more than 35 specs and 40 plans are in the repo), then a plan carried out task by task. Most plans have Claude write the failing test first, and separate Claude agents review the work: more than 75 commits fix what those reviews found. The idea was mine, and I have directed what it does as it has grown.

## Free and open source (MIT)

The optional one-line summaries call the Anthropic API with your own key, so those bill your account.

**GitHub:** [github.com/mquinnv/ondeck](https://github.com/mquinnv/ondeck)
