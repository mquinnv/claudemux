# Releasing ondeck

Cutting a new version touches two channels that consume one set of GitHub
Release artifacts. The order matters — publish the release **first**, because the
Homebrew formula points at release tarballs by URL, and a formula that ships
before its tarball exists fetches a 404.

Replace `X.Y.Z` throughout. The first release as ondeck has extra steps: do
"First release as ondeck" below before step 1.

## First release as ondeck (once)

The project was called claudemux. Existing users upgrade through Homebrew or
`install.sh`, and both must carry them over.

The public install line runs `install.sh` from main, and that script installs
the *latest* release. The two must match. The `install.sh` on main today looks
for `claudemux_*` files, and the new release has only `ondeck_*` files; the new
`install.sh` cannot install a `claudemux_*` release. So from the moment the
release is published until main is pushed, `curl | sh` fails. Keep that gap
to minutes by doing the steps in this order, back to back:

1. Rename the GitHub repo from `mquinnv/claudemux` to `mquinnv/ondeck`
   (Settings, General, Repository name). GitHub redirects the old repo URLs.
2. Tag the release commit on its branch, before main moves, and push only the
   tag:

   ```bash
   git tag vX.Y.Z <release-commit>
   git push origin vX.Y.Z
   ```

   The `release` workflow runs on any pushed `v*` tag, whatever branch the
   commit is on. It checks out the tagged commit and runs that commit's own
   `release.yml`, so it builds the `ondeck_*` tarballs.
3. Wait for it to publish, and check the assets as in step 1 below.
4. Straight away, push main (the release commit), then update the tap:
   - Copy `packaging/homebrew/ondeck.rb` from this repo to `Formula/ondeck.rb`,
     set the version in the four URLs, and replace each `REPLACE_AT_RELEASE`
     with its sum as in step 2 below.
   - Add `formula_renames.json` at the top of the tap:

     ```json
     {
       "claudemux": "ondeck"
     }
     ```

   - Remove `Formula/claudemux.rb` in the same commit. With the rename file,
     `brew update` moves a claudemux install to ondeck, but only once the
     user trusts the new formula. Homebrew 6 and later load a formula from
     another tap only if it is trusted, and `brew install
     mquinnv/tap/claudemux` trusted that one formula, not the tap. Without
     trust, `brew update` skips the move and `brew upgrade` skips ondeck, and
     neither says so. Users run `brew trust --formula mquinnv/tap/ondeck` (or
     `brew trust mquinnv/tap`) first; see "Tell people to upgrade".
5. Before pushing the tap, audit as in "Verify before pushing" below, with
   `ondeck` as the formula name. Then, on a real machine, with the tap
   changes overlaid on the local tap:
   - `brew install mquinnv/tap/ondeck` and `brew test mquinnv/tap/ondeck` on a
     machine without claudemux. `ondeck-head version` and
     `claudemux-head version` both print X.Y.Z.
   - On a machine with claudemux 1.6.0 from the tap that trusted only the old
     formula: installed as `brew install mquinnv/tap/claudemux` on Homebrew 6
     or later, with `brew trust --json=v1` listing `mquinnv/tap/claudemux`
     and no tap. First `brew update && brew upgrade`: expect claudemux to stay
     at 1.6.0 with no message. Then run the upgrade lines from "Tell people
     to upgrade". Expect `brew list` to show ondeck and not claudemux,
     `claudemux` and `claudemux-head` still on `PATH` as links into the ondeck
     keg, and a running lobby restarting onto the new head.
   - The same machine state, after `brew pin claudemux`. Homebrew's migrator
     moves a pinned keg to the new name and pins it there, so expect `brew
     list --pinned` to show ondeck at 1.6.0 and `claudemux` to keep working.
     `brew unpin ondeck && brew upgrade ondeck` then upgrades it.

After an upgrade through either channel, `claudemux` and `claudemux-head` are
links to `ondeck` and `ondeck-head`, and running heads restart onto the new
binary. Config and state are not moved.

### Rolling back to a release from before the rename

The new `install.sh` cannot install a `claudemux_*` release. Asked for one
(`ONDECK_VERSION=1.6.0`, with or without the `v`), it stops before changing
anything and prints the command that runs that release's own installer, with
the same prefix:

```bash
curl -fsSL https://raw.githubusercontent.com/mquinnv/ondeck/v1.6.0/install.sh | CLAUDEMUX_PREFIX="$HOME/.local/bin" CLAUDEMUX_VERSION=v1.6.0 sh
```

That replaces the `claudemux` and `claudemux-head` links with the old real
files. `ondeck` and `ondeck-head` stay in the prefix until removed by hand.
The old installer also left the `ondeck-handoff` skill and the newer hook copy
in `~/.claude/hooks` as they were. Running the new
`install.sh` again later turns the old names back into links. Checked with the
v1.6.0 installer and release, over an ondeck install and back, before the repo
rename; after it, the raw and release URLs rely on GitHub's redirects.

Homebrew has no formula for the old release once the tap is renamed. To stay
on 1.6.0, `brew pin claudemux` before `brew update`: the keg moves to the
name ondeck but keeps 1.6.0. Otherwise use the command above.

1.6.0 reads only `~/.config/claudemux`, and refuses to start on a config key
it does not know. Before going back:

- If `config.yml` or `env` was moved to `~/.config/ondeck`, move it back to
  `~/.config/claudemux` (and point `summary.api_key_file` there if it names
  the new path).
- Remove the keys 1.6.0 does not know from `config.yml`: `conductor`,
  `web.cloudflare_access` and `web.control_users`. Keep a copy to restore
  after the next upgrade.

## 1. Tag and publish the release (produces the artifacts)

```bash
git tag vX.Y.Z
git push origin vX.Y.Z
```

The `release` workflow cross-compiles `ondeck-head` for darwin/linux ×
amd64/arm64, packages each with `ondeck`, `ondeck-tab-color` and
`project-color-resolve.sh` as **siblings**, and
publishes the tarballs plus `SHA256SUMS`. Wait for it:

```bash
gh run watch
gh release view vX.Y.Z --json assets --jq '.assets[].name'   # 4 tarballs + SHA256SUMS
```

Then confirm the tarball actually contains every sibling — this is the cheapest
place to catch a `release.yml` that forgot a newly added script:

```bash
gh release download vX.Y.Z -R mquinnv/ondeck -p 'ondeck_X.Y.Z_darwin_arm64.tar.gz'
tar -tzf ondeck_X.Y.Z_darwin_arm64.tar.gz    # 4 shipped files + LICENSE + README.md
```

`install.sh` needs nothing further — it always resolves the *latest* release.
It also makes the `claudemux` and `claudemux-head` links; the tarball has only
the real files.

## 2. Homebrew formula (in mquinnv/homebrew-tap)

The formula hardcodes **all four** SHA256 sums, arch-mapped. A swapped sum
installs on your arch and fails for everyone on the other, so copy carefully.

It does **not** carry a `version` line. Homebrew scans the version out of the
release-tarball URL, and an explicit `version` is now rejected by
`brew audit --strict` as redundant. Don't add one back; bumping the four URLs
bumps the version.

```bash
gh release download vX.Y.Z -R mquinnv/ondeck -p SHA256SUMS -O -
```

Edit `Formula/ondeck.rb`: replace each `url` and `sha256`. Keep
`packaging/homebrew/ondeck.rb` in this repo in step with it, apart from the
version and sums. The mapping is:

| SHA256SUMS line          | formula block          |
|--------------------------|------------------------|
| `..._darwin_arm64.tar.gz`| `on_macos` / `on_arm`  |
| `..._darwin_amd64.tar.gz`| `on_macos` / `on_intel`|
| `..._linux_arm64.tar.gz` | `on_linux`  / `on_arm` |
| `..._linux_amd64.tar.gz` | `on_linux`  / `on_intel`|

Better than reading that table across four blocks by eye: key each sum off the
tarball filename already present in the `url` line next to it, so a transposition
is impossible rather than merely unlikely. The sums are only ever wrong when a
human moves them between blocks.

### The formula's `libexec.install` file list — check this EVERY release

The formula's `install` block has its own `libexec.install` line that names
every file it copies out of the tarball, independent of `install.sh` and
`.github/workflows/release.yml` in this repo. It is **not** generated from
those — it is a separate, hand-maintained list that must be kept in sync by
hand, every time a shipped script is added, renamed, or removed here.

As of this writing that list must name exactly these **four** files, kept as
siblings: `ondeck-head`, `ondeck`, `ondeck-tab-color`,
`project-color-resolve.sh`. `TestShippedFilesListedEverywhere` checks the
copy in `packaging/homebrew/ondeck.rb`, not the tap. The
`claudemux` and `claudemux-head` links are made by `install_symlink` and are
not in the tarball.

Skills and hooks are not on this list. Both are inside `ondeck-head` —
skills embedded (`cmd/ondeck-head/skills/`) and written out by `hook
ensure`, hooks as subcommands of the copy of the binary `hook ensure`
installs — so a new or changed skill or hook needs no packaging change in any
channel.

The two-repo split is what makes this bite: the formula lives in another repo
and cannot be updated in the same commit as `install.sh` and `release.yml`, so
it is *always* one release behind by construction, and the only thing standing
between that and a broken install is someone checking this list at bump time.
Check it at bump time.

If you added, renamed, or removed a shipped file in this release, update
**all three** places it is listed before tagging:

1. `install.sh` (this repo)
2. `.github/workflows/release.yml` (this repo)
3. `Formula/ondeck.rb`'s `libexec.install` list, in `mquinnv/homebrew-tap`
   (a separate repo — not edited from here), and its copy in
   `packaging/homebrew/ondeck.rb`

### Verify before pushing

`brew audit` takes a **formula name, not a path** — `brew audit <path>` is
disabled outright. Auditing by name reads the *tapped* copy, so overlay your
edit into the local tap first, audit there, then push:

```bash
tapdir="$(brew --repository)/Library/Taps/mquinnv/homebrew-tap"
cp Formula/ondeck.rb "$tapdir/Formula/ondeck.rb"

brew audit --strict --online mquinnv/tap/ondeck   # must exit 0
brew fetch mquinnv/tap/ondeck                     # url + sha256 resolve for THIS arch
brew info mquinnv/tap/ondeck | head -1            # prints "stable X.Y.Z"
```

`brew fetch` is the non-destructive half of an install check: it proves the URL
resolves and the sum matches without linking anything into the prefix. It only
covers the arch you're on — the other three sums are protected by keying them
off the filenames, above.

Once the audit is green, push the tap, then resync the local copy so `brew
update` isn't sitting on a dirty tree:

```bash
git -C "$tapdir" checkout -- Formula/ondeck.rb
git -C "$tapdir" pull --ff-only
```

## Sanity check both channels

```bash
brew install mquinnv/tap/ondeck
ondeck-head version                                  # prints X.Y.Z
claudemux-head version                               # the link: prints X.Y.Z

# a scratch HOME *does* isolate this one: install.sh writes to
# ${ONDECK_PREFIX:-$HOME/.local/bin}
curl -fsSL https://raw.githubusercontent.com/mquinnv/ondeck/main/install.sh | sh
```

The two halves isolate differently, so don't treat them the same. `install.sh`
is confined by `HOME`; `brew install` links into the Homebrew prefix globally
and a scratch `HOME` does nothing to contain it. On a machine where you also
run ondeck from source (`~/.local/bin`, `~/go/bin`), the Homebrew symlinks
and your dev build will shadow each other depending on `PATH` order. And if any
live session *is* running the Homebrew build, `binwatch` will notice its own
binary change underneath it and re-exec the head (see
`cmd/ondeck-head/binwatch.go`, which names a release upgrade as exactly this
case), so a verification install is not observationally free.

Do the Homebrew half somewhere you don't develop. If you can't, `brew fetch`
plus the `tar -tzf` listing in step 1 already cover what actually breaks
(bad sum, bad URL, missing sibling); skip the install and say so rather than
quietly claiming a check you didn't run.

## Release notes

Write the notes before telling anyone, in `docs/releases/X.Y.Z.md`: what
changed, what keeps working, and anything a user must do. Plain and short.
The workflow publishes with GitHub's generated notes; replace them:

```bash
gh release edit vX.Y.Z -R mquinnv/ondeck --notes-file docs/releases/X.Y.Z.md
```

For 2.0.0 the notes are already in `docs/releases/2.0.0.md`.


## Tell people to upgrade

`brew upgrade ondeck` alone compares against cached tap metadata and will
report nothing to do. The refresh is the part that matters:

```bash
brew update && brew upgrade ondeck
```

For the first release as ondeck, people who have claudemux installed must
trust the new formula, or `brew upgrade` skips it without a word:

```bash
brew update
brew trust --formula mquinnv/tap/ondeck   # or: brew trust mquinnv/tap
brew upgrade ondeck
```

`brew update` comes first so Homebrew itself is current. If the update already
ran untrusted and skipped the rename, `brew upgrade ondeck` still moves the
claudemux keg to ondeck. A Homebrew too old to have `brew trust` (before
5.1.15) checks no trust; `brew update && brew upgrade` is enough there.
