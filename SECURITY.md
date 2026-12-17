# Security

## Reporting a problem

Please report security problems privately, through GitHub:
[open a private report](https://github.com/mquinnv/ondeck/security/advisories/new)
(the repository's Security tab, then "Report a vulnerability"). Do not put the
details in a public issue. If GitHub does not offer you that form, open an issue that
says only that you have a security report, and you will be told where to send it.

Say what you found, which version, and how to see it happen. You will get an answer
in the report. A fix ships in a new release, with notes in `docs/releases/` that say
what to do.

## Supported versions

Fixes go into the newest release only. Upgrade with
`brew update && brew upgrade ondeck`, or run the shell installer again.

## What ondeck trusts

- Your own `config.yml` and env file.
- A project's `.project.yml` only for settings that run nothing. The keys that run a
  command or read secrets (`shell_command`, `op_env`, `op_account`) need your approval first: see
  [Project approval](README.md#project-approval).
- The web server only on loopback and your tailnet, with a token or a Cloudflare Access
  sign-in for anything that acts on a session: see
  [Reaching it](README.md#reaching-it-tailscale-and-what-else-works).

What ondeck sends off your machine is listed in
[What leaves your machine](README.md#what-leaves-your-machine).
