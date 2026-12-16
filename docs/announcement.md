<!--
Before posting, check:
- The link works: the GitHub repo is still mquinnv/claudemux until it is renamed to
  mquinnv/ondeck at release.
- The numbers, which are from `git log` on 2026-12-16: first commit 2026-07-14, 853
  commits, 658 with a Claude Co-Authored-By line, 37 specs and 42 plans in
  docs/superpowers, 30 of the 42 plans asking for the failing test first, and about 90
  commits that fix review findings (76 are titled "address PR review findings", "apply
  selected review suggestions" or "address scoped review findings"). They will have
  moved by the time you post.
- That the review rounds were all run by separate Claude agents (pr-loop and the
  subagent-driven reviews). The commit messages say "review findings", not who reviewed.
- The [square brackets]: fill them in or cut them.
- Post with the arrival screenshot (docs/screenshots/arrival.png) if the subreddit
  allows an image.
- The word limit (350) counts everything from the title down. It is 343 words now.
-->

# ondeck for Claude Code (it was claudemux): your terminal goes to the next session that needs you

Most tools for running many Claude Code sessions show you a list, and you go and look.
The popular ones I checked notify you or give you a key to press. ondeck moves your
terminal for you. When a session needs you, you land in it. Answer, and you land in the
next one, in a fixed order: sessions you marked first, then ones finishing up, then the
longest waiting. Move yourself and it stops until you are back in the lobby.

Each session is a tmux workspace with Claude, a shell and a status bar. One lobby
watches them all.

- Defer takes a blocked session out of the queue. Link it to another session and it
  clears itself when that one is done, nudges Claude, and wakes the session if it was
  asleep.
- The terminal, a phone, a desktop browser and Even G2 glasses walk the same queue,
  served by the lobby over your tailnet, with no relay.

When to use something else: for a few sessions, Claude Code's own agent view may be
enough. ondeck needs tmux on macOS, Linux or WSL2, it only runs Claude, and there is no
native phone app or push notification.

How Claude helped: I built it with Claude Code, and I pretty much never run Claude Code
outside it anymore. The first commit was July 14. There have been 853 commits since, and
Claude is co-author on 658 of them. Bigger features started as a design written with
Claude (37 specs and 42 plans are in the repo), then a plan carried out task by task.
Most plans have Claude write the failing test first, and separate Claude agents review
the work: about 90 commits fix what those reviews found. My part was [what you did
yourself, in a sentence].

It is free and open source (MIT). The optional one-line summaries call the Anthropic API
with your own key, so those bill your account.

https://github.com/mquinnv/ondeck
