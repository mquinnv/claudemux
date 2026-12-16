# Rename to ondeck, and the scoreboard arrival card

Status: name, card and setting approved 2026-12-16. The compatibility rules
below are the builder's calls.

## Why

More than a dozen unrelated projects are called claudemux. "ondeck" says what
the tool does: it shows who is up and who is next.

## Rename: what changes

Names a person types or reads change. Each old name keeps working.

| Thing | New | Old, still accepted |
|---|---|---|
| Launcher | `ondeck` | `claudemux` (symlink) |
| Head binary | `ondeck-head` | `claudemux-head` (symlink) |
| Config directory | `~/.config/ondeck` | `~/.config/claudemux` |
| Project file | `.project.yml` | `.claudemux.yml`, which wins when a directory has both |
| Documented env vars | `ONDECK_*` | `CLAUDEMUX_*` |
| Handoff skill | `ondeck-handoff` | removed when it is our own copy |
| Go module, command directory | `github.com/mquinnv/ondeck`, `cmd/ondeck-head` | none |
| Release tarballs | `ondeck_<version>_<os>_<arch>.tar.gz` | none |

**Nothing on disk is moved or copied.** The new location is used when it exists,
otherwise the old one when that exists, otherwise the new one. `env` in the
config directory can be a 1Password-mounted pipe, which cannot be moved.

**The project file goes back to `.project.yml`** (user decision, 2026-12-16,
reversing c11e129). The name carries no brand, so it never needs renaming again,
and every released version already reads it. `.claudemux.yml` is deprecated but
still read first, because some projects keep local settings in it beside a
committed `.project.yml`. There is no `.ondeck.yml`.

## Rename: what stays

- tmux options (`@claudemux_*`), the state directory `~/.claude/claudemux`, the
  hook copy `~/.claude/hooks/claudemux-head`, and `CLAUDEMUX_WORKTREE_PENDING`.
  Nobody types them, and old and new heads share them during an upgrade.
- Go identifiers, and dated documents under `docs/superpowers`.

`CLAUDEMUX_OP_ENV` is read by scripts in other repos, so the launcher sets both
it and `ONDECK_OP_ENV`.

Code that recognises our panes by process name accepts both head names.

## Scoreboard

```
╭──────────────────────────────────╮
│  NOW UP    acme-api              │
│  ON DECK   mobile-app   +2 more  │
╰──────────────────────────────────╯
▌ backfill account regions
opus 5 · 38% context
```

- NOW UP is the session just arrived at, in its project color. ON DECK is the
  next session in the conductor's queue, never the one just arrived at; `+N more`
  counts those after it and is left out at zero. An empty queue reads
  `ON DECK   no one waiting`, dimmed.
- The topic and model lines are the ones today's card has.
- The terminal popup and the desktop remote show the same card, and keep today's
  two-second hold and dismiss-on-key behaviour.

```yaml
conductor:
  banner: scoreboard   # scoreboard (default), train, or none
```

Any other value is a config error naming the three choices. `none` shows no card
on either surface. `train` is today's card, reading "escorted by ondeck".
