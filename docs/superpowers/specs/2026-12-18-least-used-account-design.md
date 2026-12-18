# Least-used account at session creation — design

Date: 2026-12-18. Size: small change.

## Why

Michael's two Claude accounts have the same owner, so any session can run on
either one. Pinning projects to the account of the company they belong to sends
most new sessions to the AmeriGlide account, which then runs out first. He then
has to relaunch sessions on the Bespoke account by hand. If each new session
went to whichever account has the most room, running out would be much less
likely. The aim is only to make it less likely: moving sessions that are
already running is out of scope.

## Goals

- A config option, `claude.select`, that picks the account with the least
  usage when a session is created.
- Today's behaviour stays the default and keeps working unchanged.
- The option is on in Michael's own config.
- A display label for each account. On Michael's machine `ameriglide` shows as
  **A** (the primary account) and `bespoke` as **B**.

## Non-goals

- Moving a running session to another account when it hits a limit (approach 3
  below). This may come later.
- Renaming account keys. Session records, tmux options, cache file names and
  `.project.yml` pins all keep the current names.

## Anti-goals

- A resumed session must never change account. That would split its
  transcript across config dirs.
- Usage data that is unknown or stale must not make the choice worse than
  today's. When in doubt, fall back to `default_account`.

## Approaches

1. **Choose in `account resolve` (chosen).** Every launch already goes through
   it: the shell, handoffs, the lobby and the phone remote. So adding the rule
   there covers them all.
2. **Change only the pickers.** The lobby and phone pickers would preselect the
   least-used account. This is wanted as well, but it is not enough on its own:
   plain `ondeck` launches and handoffs would still go to the pinned account.
   The pickers will follow approach 1's choice.
3. **Move running sessions.** Rejected for now. Claude Code cannot change
   accounts in the middle of a session, so this would mean automating the
   kill-and-resume he does by hand. It is much bigger and more fragile.

## Design

### Config

```yaml
claude:
  default_account: ameriglide
  select: least_used      # project (default) | least_used
  accounts:
    ameriglide: { config_dir: ~/.claude-accounts/ameriglide, label: A }
    bespoke:    { color: yellow, label: B }
```

- `select` is validated. An unknown value is a startup error, the same as any
  unknown key.
- `label` is optional and display-only. It defaults to the account name. Labels
  must be unique, compared case-insensitively, and must not collide with
  another account's name.

### Resolution (`resolveAccount`)

The order of precedence becomes:

1. A resumed session's recorded account. This is unchanged, and a conflicting
   `-a` is still an error.
2. `-a`. It now accepts a label as well as a name, compared case-insensitively,
   so `-a B` works. (My call.)
3. With `select: project`: the project's `claude_account`, then
   `default_account`. This is today's behaviour.
4. With `select: least_used`: project pins are ignored, and the account comes
   from `leastUsedAccount`. The source is reported as `least-used`.

`leastUsedAccount(cc, state)` works like this:

- Each account's pressure is `max(5-hour %, weekly %)`, read from its
  `rate-limits-<name>.json`. A window that has already reset counts as 0, using
  `swWindowPct`.
- Accounts whose usage is known and that are not maxed come first, then
  accounts whose usage is unknown, then maxed ones. Within the first group, the
  lowest pressure wins. On a tie, the default account wins, then the first name
  in sorted order.
- If no account's usage is known, the result is `default_account`.
- A single-account setup always returns that account.

The meter reading shared with `preselectAccount` and `acctStateOf` is factored
out so that the head, the lobby and the web remote rank accounts the same way.

### Pickers (approach 2)

In `least_used` mode, `preselectAccount` returns `leastUsedAccount`'s choice.
So the lobby's new-session picker and the phone remote start on the account
`resolve` would choose. The note "(default maxed)" becomes "(least used)" when
the preselected account differs from the default. In `project` mode the
pickers behave as they do today.

### Labels

Wherever an account name is drawn, the label is shown instead:

- the head badge (`accountBadge`)
- the lobby badges, meters and picker
- the web fleet page and the phone remote (`remoteAccount` gains `label`;
  `name` stays the value that is sent back)
- `account list`

### Michael's config

Set `select: least_used` and the two labels in `~/.config/ondeck/config.yml`.
The three `claude_account: bespoke` pins in other repos can stay: in this mode
they are ignored.

## Left to the builder

- Where the `select` and `label` checks go in `Validate`, and the wording of
  the errors.
- README and `config.yml` template docs for `select` and `label`.
- Tests: the `resolveAccount` table gains least-used cases (known/unknown/maxed
  mixes, ties, a resume overriding it, `-a` overriding it, labels with `-a`);
  `preselectAccount` gets cases for both modes.
