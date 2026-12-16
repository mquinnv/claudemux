# Undo close session — design

Approved 2026-12-16.

## Intent

An "undo close" for the switchboard, like a browser's reopen-closed-tab:
one key lists the most recently closed sessions from every project, and
enter brings one back. Started as a request for a resume picker; Michael
narrowed it to this — simple, one key, no project scoping.

## Goals

- `u` in the lobby opens a list of recently closed sessions, all projects,
  newest first. Row: session name, project, topic, how long ago it closed.
  `j`/`k` move, enter reopens, esc cancels. Newest is highlighted on open,
  so `u` `enter` is an instant undo.
- Reopen restores the conversation with the same tmux name, account,
  defer mark and parent link.

## Non-goals

- No conversation browser over arbitrary transcripts on disk.
- No project picker, no filter, no capital-key variant.
- No restoring a worktree/branch that the wrap-up removed.
- No phone/web remote UI in this change.

## Approaches

1. **Archive the heartbeat record on deliberate close** (picked). The head
   already deletes its heartbeat record when a session is ended on purpose
   (`tui.go`, claudeGoneMsg path). Move it to a closed pile instead, stamp
   the close time; reopen reuses reboot restore's launcher call. Smallest
   change, reuses `restoreArgs` / `swRestoreOneCmd`.
2. Transcript-scanning resume picker over `~/.claude*/projects`. Rejected:
   more than wanted, and loses name/account/defer/parent.
3. Reuse sleep records as hidden sleepers. Rejected: sleepers are a
   visible lobby concept with their own wake semantics; mixing them muddles
   both.

## Design

- **What counts as closed:** sessions ended deliberately via `x`/`X` (from
  the lobby, the head or the phone — all go through the head's teardown).
  Sleep and reboot casualties keep their own paths.
- **Storage:** `~/.claude/claudemux/closed/`, one JSON per close: the
  `sessionRecord` plus `closed_at`. The teardown path writes it where it
  currently calls `removeSessionRecord`; a failed kill (`killFailedMsg`)
  removes the closed entry again, since the session is still alive.
- **Reopen:** `claudemux -d -W -N <name> -r <id> [-C cwd] [-a account] --
  <launch_dir>` (restoreArgs), then defer/parent relink as restore does.
  If the name is taken by a live session, drop `-N`'s exact-name demand and
  let the launcher pick a suffixed name. On success the closed entry is
  deleted. A session id already live elsewhere is not offered.
- **Worktree gone:** if the transcript's project dir corresponds to a
  directory that no longer exists (wrap-up removed the worktree), copy the
  transcript `.jsonl` into the launch dir's Claude project folder (under
  the session's account config dir) and resume from the launch dir. The
  conversation comes back in the main checkout; the branch does not.
- **Retention:** prune entries older than 7 days (same as heartbeats).
  List shows the 20 newest.
- **Help/footer:** add `u` to the lobby help.

## Left to the builder

- Exact list rendering (reuse the new-picker / restore-strip look).
- How the topic is shown when the record has none (fall back to project).
- Test shape, following existing swrestore/sleep tests.
