package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// gitWaitDelay is how long a cancelled git gets to clean up after SIGTERM
// before exec escalates to SIGKILL.
const gitWaitDelay = 1 * time.Second

// gitCmd builds a read-only `git -C dir args...` for the head's background
// probes. Every git call in this binary goes through it, because the head polls
// git in the user's own checkouts on a short deadline and must never leave
// anything behind there.
//
// --no-optional-locks: `git status` otherwise takes .git/index.lock to write a
// refreshed index back. A probe killed mid-refresh left that lock on disk, and
// since status still exits 0 when it skips the optional write, nothing noticed
// until the user's next real write failed with "index.lock exists".
//
// The project directory may be a repository someone else wrote, .git and all
// (an unpacked archive, a download). Its config can name commands that git
// runs on its own, so every call also carries gitSafetyArgs; `git status`,
// which is the one command here that reads file content, goes through
// gitStatusCmd for the rest.
//
// Cancel sends SIGTERM rather than exec's default SIGKILL, so a timed-out git
// that does hold a lockfile can remove it on the way out; WaitDelay still
// bounds the wait if it ignores the signal.
func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	full := append([]string{"--no-optional-locks"}, gitSafetyArgs...)
	full = append(full, "-C", dir)
	cmd := exec.CommandContext(ctx, "git", append(full, args...)...)
	cmd.Cancel = func() error {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = gitWaitDelay
	cmd.Env = append(os.Environ(), gitSafetyEnv...)
	return cmd
}

// gitSafetyArgs turn off what a repository's own config could make the head's
// git commands run. Command-line config outranks every config file, includes
// too, and reaches the git processes git starts itself.
//
//   - core.fsmonitor: status and anything that reads the index run it.
//   - safe.bareRepository=explicit: a bare repository lying inside a project
//     is not picked up by walking up from a directory in it, so its config is
//     never read at all.
//   - core.hooksPath: none of the commands here should run a hook; this makes
//     sure none can (post-index-change, reference-transaction).
//
// bin/ondeck has the same list in its project_git() function, and
// gitSafetyEnv too. Keep them in step.
var gitSafetyArgs = []string{
	"-c", "core.fsmonitor=false",
	"-c", "safe.bareRepository=explicit",
	"-c", "core.hooksPath=" + os.DevNull,
}

// gitSafetyEnv stop git from fetching. A repository that says it is a partial
// clone (extensions.partialClone) fetches any object it lacks from its
// promisor remote the moment a command reads it, and a local or ssh remote
// runs remote.<name>.uploadpack, a command the repository's own config names.
// Status, rev-parse and rev-list all read objects. No ondeck git call needs
// the network or any other repository, so both switches are absolute:
//
//   - GIT_NO_LAZY_FETCH: no fetch on a missing object (git 2.44 and later).
//   - GIT_ALLOW_PROTOCOL=none: no transport at all, so an older git that
//     ignores the first still cannot reach the remote or run its command.
//
// GIT_NO_LAZY_FETCH has no config form, and GIT_ALLOW_PROTOCOL outranks every
// protocol.*.allow a config file sets, so both go in the environment.
var gitSafetyEnv = []string{"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none"}

// gitStatusCmd is `git status --porcelain` for a directory that may be
// hostile. On top of gitSafetyArgs:
//
//   - Filter drivers. Status hashes a file whose stat no longer matches the
//     index, and runs the file's clean or process filter to do it. Attributes
//     come from the working tree and .git/info/attributes and the drivers from
//     the repository's config, so both are the repository's to choose. Driver
//     names are free text, so there is no one option that turns them off:
//     repoFilterOverrides reads the names first and empties each one.
//
//   - Submodules. Status runs a `git status` inside each submodule, with that
//     submodule's own config and attributes, which the overrides above do not
//     cover. --ignore-submodules=dirty keeps the check that a submodule's
//     commit moved and drops the look inside it.
//
//   - git-lfs extensions. See errRepoLFSExtension.
//
// It fails if the driver names cannot be read, or the repository defines a
// git-lfs extension: a caller must then treat status as unknown.
func gitStatusCmd(ctx context.Context, dir string) (*exec.Cmd, error) {
	env, err := repoFilterOverrides(ctx, dir)
	if err != nil {
		return nil, err
	}
	cmd := gitCmd(ctx, dir, "status", "--porcelain", "--ignore-submodules=dirty")
	if len(env) > 0 {
		cmd.Env = append(cmd.Environ(), env...)
	}
	return cmd, nil
}

// trustedConfigScopes are the config files that are the user's own. A filter
// driver defined only there (git-lfs, usually) keeps working.
var trustedConfigScopes = map[string]bool{"system": true, "global": true, "command": true}

// errRepoLFSExtension: the repository's own config defines a git-lfs
// extension. git-lfs, the user's trusted global filter, reads its extensions
// from every git config file and runs each one's clean command while cleaning
// a file, so status in that repository would run the repository's command.
// Emptying the keys would leave git-lfs running an empty command with
// results nobody has checked; refusing makes status unknown, which every
// caller already treats as a failed probe. (.lfsconfig cannot define
// extensions: git-lfs reads only a fixed list of keys from it.)
var errRepoLFSExtension = errors.New("repository config defines a git-lfs extension")

// repoFilterOverrides returns GIT_CONFIG_COUNT/KEY/VALUE entries that empty
// every filter driver the repository's own config defines (local, worktree or
// anything included from them). The environment form takes any key, where -c
// would split a driver name that contains "=". Entries already in the
// environment are kept; ours are numbered after them. A repository that
// defines a git-lfs extension is refused outright (errRepoLFSExtension).
func repoFilterOverrides(ctx context.Context, dir string) ([]string, error) {
	out, err := gitCmd(ctx, dir, "config", "-z", "--show-scope", "--name-only",
		"--get-regexp", `^(filter|lfs)\.`).Output()
	if err != nil {
		var exit *exec.ExitError
		// 1 is "nothing matched".
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) > 0 {
			return nil, err
		}
		return nil, nil
	}
	fields := bytes.Split(bytes.TrimSuffix(out, []byte{0}), []byte{0})
	if len(fields)%2 != 0 {
		return nil, errors.New("git config: odd -z output")
	}
	var names []string
	for i := 0; i < len(fields); i += 2 {
		scope, key := string(fields[i]), string(fields[i+1])
		if trustedConfigScopes[scope] {
			continue
		}
		// git keeps a quoted subsection's case (`[lfs "Extension.x"]` is
		// lfs.Extension.x.clean), and git-lfs still reads it as an extension.
		if strings.HasPrefix(strings.ToLower(key), "lfs.extension.") {
			return nil, errRepoLFSExtension
		}
		rest, ok := strings.CutPrefix(key, "filter.")
		dot := strings.LastIndexByte(rest, '.')
		if !ok || dot <= 0 {
			continue
		}
		if name := rest[:dot]; !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	base := 0
	if n, err := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT")); err == nil && n > 0 {
		base = n
	}
	var env []string
	i := base
	for _, name := range names {
		for _, v := range [][2]string{{"clean", ""}, {"smudge", ""}, {"process", ""}, {"required", "false"}} {
			n := strconv.Itoa(i)
			env = append(env, "GIT_CONFIG_KEY_"+n+"=filter."+name+"."+v[0], "GIT_CONFIG_VALUE_"+n+"="+v[1])
			i++
		}
	}
	return append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(i)), nil
}
