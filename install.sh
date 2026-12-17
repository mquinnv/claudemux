#!/bin/sh
# ondeck installer.
#   curl -fsSL https://raw.githubusercontent.com/mquinnv/ondeck/main/install.sh | sh
#
# Env (the old names, CLAUDEMUX_PREFIX and CLAUDEMUX_VERSION, still work):
#   ONDECK_PREFIX        install dir (default ~/.local/bin)
#   ONDECK_VERSION       version to install (default: latest release)
#   ONDECK_DOWNLOAD_URL  where the release files are (default: the GitHub
#                        release for that version); for mirrors and tests
set -eu

REPO="mquinnv/ondeck"
PREFIX="${ONDECK_PREFIX:-${CLAUDEMUX_PREFIX:-$HOME/.local/bin}}"

die() { echo "ondeck: $*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "$1 is required but not installed"; }

need curl
need tar
need uname

os="$(uname -s)"
case "$os" in
  Darwin) os=darwin ;;
  Linux)  os=linux ;;
  *)      die "unsupported OS: $os (ondeck needs tmux and bash; Windows is not supported)" ;;
esac

arch="$(uname -m)"
case "$arch" in
  arm64|aarch64) arch=arm64 ;;
  x86_64|amd64)  arch=amd64 ;;
  *)             die "unsupported architecture: $arch" ;;
esac

version="${ONDECK_VERSION:-${CLAUDEMUX_VERSION:-}}"
if [ -z "$version" ]; then
  version="$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" \
    | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)"
  [ -n "$version" ] || die "could not determine the latest release"
fi
v="${version#v}"
version="v$v" # every tag starts with v; accept 1.6.0 as well as v1.6.0

tarball="ondeck_${v}_${os}_${arch}.tar.gz"
base="${ONDECK_DOWNLOAD_URL:-https://github.com/$REPO/releases/download/$version}"

tmp="$(mktemp -d)"
# shellcheck disable=SC2064  # $tmp must expand NOW, not at trap time
trap "rm -rf '$tmp'" EXIT INT TERM

curl -fsSL "$base/SHA256SUMS"  -o "$tmp/SHA256SUMS" || die "could not fetch SHA256SUMS for $version"

# sum_for FILE prints FILE's sum from SHA256SUMS. The release workflow writes
# bare filenames; a leading ./ is tolerated in case it was generated with one.
sum_for() {
  sed -n "s#^\([a-f0-9]\{64\}\)  \(\./\)\{0,1\}$1\$#\1#p" "$tmp/SHA256SUMS"
}

expected="$(sum_for "$tarball")"
if [ -z "$expected" ] && [ -n "$(sum_for "claudemux_${v}_${os}_${arch}.tar.gz")" ]; then
  # A release from before the rename. Its files are named claudemux_*, and
  # only that release's own installer lays them out. Nothing is changed yet.
  echo "ondeck: $version is from before the rename to ondeck, so this installer" >&2
  echo "    cannot install it. Install it with that release's own installer:" >&2
  echo >&2
  echo "    curl -fsSL https://raw.githubusercontent.com/$REPO/$version/install.sh | CLAUDEMUX_PREFIX=\"$PREFIX\" CLAUDEMUX_VERSION=$version sh" >&2
  echo >&2
  echo "    That makes claudemux and claudemux-head real files again. ondeck and" >&2
  echo "    ondeck-head in $PREFIX stay; remove them to keep only the old release." >&2
  exit 1
fi
[ -n "$expected" ] || die "$tarball is not listed in SHA256SUMS for $version"

echo "ondeck: downloading $tarball ($version)"
curl -fsSL "$base/$tarball"    -o "$tmp/$tarball" || die "download failed: $base/$tarball"

# Verify before unpacking. An installer piped from the network into a shell that
# skips this is a supply-chain hole.

if command -v shasum >/dev/null 2>&1; then
  actual="$(shasum -a 256 "$tmp/$tarball" | cut -d' ' -f1)"
elif command -v sha256sum >/dev/null 2>&1; then
  actual="$(sha256sum "$tmp/$tarball" | cut -d' ' -f1)"
else
  die "need shasum or sha256sum to verify the download"
fi

[ "$actual" = "$expected" ] || die "checksum MISMATCH for $tarball
  expected $expected
  actual   $actual
Refusing to install."

echo "ondeck: checksum OK"

mkdir -p "$PREFIX"
tar -xzf "$tmp/$tarball" -C "$tmp"

# All four files stay siblings: ondeck finds project-color-resolve.sh and
# ondeck-tab-color by looking next to itself. The Claude Code hooks are
# ondeck-head subcommands.
for f in ondeck-head ondeck ondeck-tab-color project-color-resolve.sh; do
  install -m 0755 "$tmp/$f" "$PREFIX/$f"
done

# The old names become links to the new files. claudemux-head must be one: a
# head started under that name watches that file and restarts itself when it
# changes, so the link moves every running head onto ondeck-head.
#
# A file already at an old name is replaced only when it is ours. The launcher
# says so in its header. The head has no header, and its `version` prints
# only a number, so it is recognised as a Mach-O or ELF binary with the Go
# module path built into it: github.com/mquinnv/claudemux, or
# github.com/mquinnv/ondeck, which also matches ondeck/v2. The binary check
# keeps a script that only mentions the module path, such as someone's own
# wrapper, from counting.
is_binary() {
  case "$(od -An -tx1 -N4 "$1" 2>/dev/null | tr -d ' \n')" in
    7f454c46) return 0 ;;                            # ELF
    feedface|feedfacf|cefaedfe|cffaedfe) return 0 ;; # Mach-O, 32 and 64 bit
    cafebabe) return 0 ;;                            # Mach-O universal
    *) return 1 ;;
  esac
}

is_ours() {
  case "$1" in
    claudemux)
      [ "$(sed -n 2p "$2" 2>/dev/null)" = "# Launch tmux sessions with a Claude Code environment." ] &&
        sed -n 3p "$2" 2>/dev/null | grep -Eq '^# Usage: (claudemux|ondeck) ' ;;
    claudemux-head)
      is_binary "$2" && LC_ALL=C grep -aqF -e 'github.com/mquinnv/claudemux' -e 'github.com/mquinnv/ondeck' "$2" 2>/dev/null ;;
    *) return 1 ;;
  esac
}

link_old_name() {
  old="$1" new="$2" dest="$PREFIX/$1"
  if [ -L "$dest" ] && [ "$(readlink "$dest")" = "$new" ]; then
    return 0
  fi
  if { [ -e "$dest" ] || [ -L "$dest" ]; } && ! is_ours "$old" "$dest"; then
    echo "ondeck: left $dest alone: it is not a claudemux or ondeck file." >&2
    echo "    Move it away and run this again to make $old a link to $new." >&2
    return 0
  fi
  # A link of ours that pointed elsewhere, such as into a source checkout, gets
  # a line: its owner may not expect it to move.
  if [ -L "$dest" ]; then
    echo "ondeck: $dest pointed to $(readlink "$dest"); it now points to $new."
  fi
  # Make the link beside the file and rename it into place, so a running head
  # never sees the old name missing.
  rm -f "$dest.ondeck-new"
  ln -s "$new" "$dest.ondeck-new"
  mv -f "$dest.ondeck-new" "$dest"
}
link_old_name claudemux ondeck
link_old_name claudemux-head ondeck-head

echo "ondeck: installed to $PREFIX"

# Register the Claude Code hooks so nobody hand-edits settings.json. This also
# claims the `statusLine` slot of ~/.claude/settings.json for ondeck's own
# statusline command, which is what feeds the 5h/wk account meters. The slot is
# claimed only when it is empty, already ours, or abtop's shim; any other
# statusline you set is left alone and reported, and the meters simply stay
# blank. See "The statusline command and the account meters" in the README.
echo "ondeck: registering hooks and claiming the statusLine slot in ~/.claude/settings.json"
"$PREFIX/ondeck-head" hook ensure || echo "ondeck: could not register the hook automatically" >&2

# Offer to put $PREFIX on PATH. Only when it isn't already, and only
# interactively: a `curl | sh` install has the SCRIPT on stdin, so a bare `read`
# would consume the script rather than the user — the prompt and the reply both
# go through /dev/tty, the real terminal. With no tty (CI) or a shell we don't
# know how to edit, we never mutate anything; we just print the line.
manual="export PATH=\"$PREFIX:\$PATH\""
case ":$PATH:" in
  *":$PREFIX:"*) already_on_path=1 ;;
  *)             already_on_path=0 ;;
esac

if [ "$already_on_path" -eq 0 ]; then
  # rc file + line syntax per shell. fish has its own idempotent path builtin.
  case "$(basename "${SHELL:-}")" in
    zsh)  path_rc="$HOME/.zshrc";                  path_line="$manual" ;;
    bash) path_rc="$HOME/.bashrc";                 path_line="$manual" ;;
    fish) path_rc="$HOME/.config/fish/config.fish"; path_line="fish_add_path $PREFIX" ;;
    *)    path_rc="" ;;
  esac

  # Open /dev/tty rather than test that it exists: with no controlling terminal
  # (CI, an agent, setsid) the node is there but opening it fails, and under
  # `set -e` that would abort the install after the files are already in place.
  if [ -n "$path_rc" ] && { : >/dev/tty; } 2>/dev/null; then
    printf 'ondeck: %s is not on your PATH. Add it to %s now? [y/N] ' "$PREFIX" "$path_rc" > /dev/tty
    read -r answer < /dev/tty || answer=""
    case "$answer" in
      y|Y|yes|YES)
        mkdir -p "$(dirname "$path_rc")"
        if [ -f "$path_rc" ] && grep -qF "$PREFIX" "$path_rc" 2>/dev/null; then
          echo "ondeck: $path_rc already references $PREFIX — leaving it as is."
        else
          printf '\n# Added by the ondeck installer\n%s\n' "$path_line" >> "$path_rc"
          echo "ondeck: added $PREFIX to $path_rc"
        fi
        echo "ondeck: restart your shell (or run \`$manual\`) to pick it up."
        ;;
      *)
        echo "ondeck: skipped. Add it yourself with:"
        echo "    $manual"
        ;;
    esac
  else
    # Non-interactive, or an unrecognized shell: never edit a file unasked.
    echo "ondeck: $PREFIX is not on your PATH. Add it with:"
    echo "    $manual"
  fi
fi

# This installer is intentionally standalone (it does not use or require brew).
# But if brew IS here, the formula is the better-managed option — it handles
# tmux/git and `brew upgrade` — so point the user at it without switching to it.
if command -v brew >/dev/null 2>&1; then
  echo "ondeck: Homebrew detected — for managed upgrades and automatic"
  echo "    tmux/git, you may prefer:  brew install mquinnv/tap/ondeck"
fi

echo "ondeck: done. Run: ondeck <project-dir>"
