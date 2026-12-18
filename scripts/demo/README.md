# Demo fleet and screenshots

These scripts run ondeck's real lobby, session head, web status page and
remote against an invented fleet, then screenshot them into
`docs/screenshots/`. Regenerate everything with one command:

```sh
ONDECK_DEMO_PLAYWRIGHT=/path/to/node_modules/playwright scripts/demo/all.sh
```

`all.sh` runs `down`, `up`, `shoot`, `down` twice: once dark, then once light. The light
run writes `<name>-light.png` beside each `<name>.png`. The steps also run on their own
(`up.sh`, `shoot.sh`, `down.sh`), and `SHOTS=lobby,remote scripts/demo/shoot.sh`
retakes only some shots. Set `ONDECK_DEMO_THEME=light` for both `up.sh` and
`shoot.sh` to do the light set by hand.

Needs Go, tmux, git, node and Playwright with its Chromium. Playwright is
looked up in the repo's `node_modules`, then at `ONDECK_DEMO_PLAYWRIGHT`.
Nothing is installed. Each `ONDECK_DEMO_*` setting is also read under its old
name, `CLAUDEMUX_DEMO_*`.

## What is real and what is not

- **Real:** `ondeck-head` built from this checkout runs the switchboard
  (lobby), its web server, the phone remote, and the `billing-service` session's
  head. That head reads a fabricated transcript, the way it reads a live one.
  Defers go through `ondeck-head defer`, and account folders through
  `ondeck-head account setup`.
- **Stand-ins:** the other sessions' heads and every `claude` and shell pane run
  `fakeproc`, a tiny binary built under the names tmux looks for. The `claude`
  panes print a pre-rendered Claude Code screen (`screens.mjs`, modelled on the
  captured fixtures in `cmd/ondeck-head/testdata`). Those sessions' state is
  published as the tmux options a head would set.
- **Seeded files:** per-account rate-limit caches (`work` maxed, `personal` not),
  the shared PR-status cache, a sleep record, closed-session records, and git repos under `~/Projects`.
- **Model output:** summaries, the fleet headline and suggested replies come from
  `stub-anthropic.mjs`, a 127.0.0.1-only stand-in for the Messages API. It answers
  from the canned replies in `fleet.mjs`. No API key is used and nothing is billed.

All names, projects, PRs and accounts live in `fleet.mjs`.

## Isolation

- Everything lives in `/private/tmp/ondeck-demo` (`/tmp/ondeck-demo` off
  macOS; override with `ONDECK_DEMO_ROOT`). `down` deletes only a directory
  that carries the demo's marker file.
- Every process runs with a clean environment (`env.mjs`): `HOME` and
  `XDG_CONFIG_HOME` inside the demo dir, its own tmux server
  (`-L ondeck-demo` under a private `TMUX_TMPDIR`), and a `PATH` of shims,
  the demo binaries and `/usr/bin:/bin` only.
- The shims replace `claude`, `gh`, `security`, `tailscale`, `op`, `zoxide` and
  the launcher, under both names. They refuse to run, except that `gh pr view` answers
  from the demo's PR table. No real login, GitHub, keychain or tailnet is
  reachable.
- The web server binds `127.0.0.1:47474` and the stub `127.0.0.1:47475`
  (`ONDECK_DEMO_WEB_PORT`, `ONDECK_DEMO_STUB_PORT`).

## Shots

| File | What it shows |
|---|---|
| `lobby.png` | The switchboard: fleet, account meters, preview |
| `lobby-compact.png` | The same lobby packed to one line a session (`c`) |
| `session-head.png` | A session window: head, `claude`, shell |
| `new-session-picker.png` | `n` in the lobby with the default account maxed |
| `reopen-picker.png` | `u` in the lobby: recently closed sessions |
| `switcher.png` | The switcher popup, through a real client attached from a second tmux server |
| `web-status.png` | The read-only status page |
| `remote-desktop.png` | The remote in a desktop browser, on an idle session |
| `remote-phone.png` | The phone remote on a permission prompt |
| `web-new-session.png` | The remote's new-session picker |
| `arrival.png` | The arrival card: a client that comes to the lobby is carried to the head of the queue, and the scoreboard popup names where it landed and who is on deck. Attached from a second tmux server, like the switcher. The stand-in head draws nothing, so the shot starts below it |
