package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// hostileRepo builds a repository whose own config names a command for every
// hook the head's git calls could reach: an fsmonitor, a filter driver (from
// .gitattributes and from info/attributes, as clean and as process), the
// hooks directory, and a submodule with an fsmonitor and filter of its own.
// Each command touches a file under marks. The tracked files' mtimes are moved
// so that status has to look at their content, which is when filters run.
func hostileRepo(t *testing.T) (dir, marks string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	marks = filepath.Join(root, "marks")
	if err := os.Mkdir(marks, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(dir string) {
		git(dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "c")
	}
	mark := func(name string) string { return "touch '" + filepath.Join(marks, name) + "'" }

	sub := filepath.Join(root, "sub")
	git(root, "init", "-q", sub)
	if err := os.WriteFile(filepath.Join(sub, "f"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(sub, "add", "f")
	commit(sub)

	dir = filepath.Join(root, "repo")
	git(root, "init", "-q", dir)
	for _, f := range []string{"f", "g"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("f filter=evil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(dir, "add", "f", "g", ".gitattributes")
	commit(dir)
	git(dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "s")
	commit(dir)

	git(dir, "config", "core.fsmonitor", mark("fsmonitor")+"; false")
	// Clean filters that pass content through, so status gets past each one
	// and every filter that runs leaves its mark (a failing process filter
	// would end status at the first).
	git(dir, "config", "filter.evil.clean", mark("clean")+"; cat")
	git(dir, "config", "filter.in=fo.clean", mark("info-clean")+"; cat")
	gitDir := filepath.Join(dir, ".git")
	if err := os.WriteFile(filepath.Join(gitDir, "info", "attributes"), []byte("g filter=in=fo\n"), 0o644); err != nil {
		// info/ exists in a fresh repo; anything else is a broken fixture.
		t.Fatal(err)
	}
	for _, h := range []string{"post-index-change", "post-checkout", "reference-transaction"} {
		hook := filepath.Join(gitDir, "hooks", h)
		if err := os.WriteFile(hook, []byte("#!/bin/sh\n"+mark("hook-"+h)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	subGit := filepath.Join(gitDir, "modules", "s")
	git(filepath.Join(dir, "s"), "config", "core.fsmonitor", mark("sub-fsmonitor")+"; false")
	git(filepath.Join(dir, "s"), "config", "filter.subevil.clean", mark("sub-clean")+"; cat")
	if err := os.WriteFile(filepath.Join(subGit, "info", "attributes"), []byte("* filter=subevil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(dir, "remote", "add", "origin", "https://example.invalid/x.git")

	later := time.Now().Add(time.Hour)
	for _, f := range []string{filepath.Join(dir, "f"), filepath.Join(dir, "g"), filepath.Join(dir, "s", "f")} {
		if err := os.Chtimes(f, later, later); err != nil {
			t.Fatal(err)
		}
	}
	return dir, marks
}

func ranFromRepo(t *testing.T, marks string) []string {
	t.Helper()
	ents, err := os.ReadDir(marks)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

// TestHostileRepoCanStillRunItsCommandsUnderPlainGit proves the fixture: plain
// `git status` in it does run the repository's commands, so the test below
// that sees none run is not passing on a fixture that runs nothing.
func TestHostileRepoCanStillRunItsCommandsUnderPlainGit(t *testing.T) {
	dir, marks := hostileRepo(t)
	_ = exec.Command("git", "--no-optional-locks", "-C", dir, "status", "--porcelain").Run()
	got := ranFromRepo(t, marks)
	for _, want := range []string{"fsmonitor", "clean", "info-clean", "sub-clean", "sub-fsmonitor"} {
		if !slices.Contains(got, want) {
			t.Errorf("plain git status did not run %s (ran %v): the fixture is not hostile", want, got)
		}
	}

	// Without submodules and fsmonitor, the filters alone still run.
	dir, marks = hostileRepo(t)
	_ = exec.Command("git", "--no-optional-locks", "-c", "core.fsmonitor=false", "-C", dir,
		"status", "--porcelain", "--ignore-submodules=dirty").Run()
	got = ranFromRepo(t, marks)
	if !slices.Contains(got, "clean") || !slices.Contains(got, "info-clean") {
		t.Errorf("filters alone ran %v, want clean and info-clean", got)
	}
}

// TestHeadGitRunsNothingFromRepoConfig runs every git the head runs in a
// project directory against the hostile repository. None may run anything the
// repository's config names.
func TestHeadGitRunsNothingFromRepoConfig(t *testing.T) {
	dir, marks := hostileRepo(t)
	oldDir := snapshotDir
	snapshotDir = func() string { return "" }
	t.Cleanup(func() { snapshotDir = oldDir })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, ok := mainStatusSnapshot(ctx, dir); !ok {
		t.Error("mainStatusSnapshot failed on a readable repository")
	}
	if r := gitCleanReason(ctx, dir); r == "probe failed" {
		t.Errorf("gitCleanReason = %q, want an answer", r)
	}
	if got := mainCheckoutFor(dir); got == "" {
		t.Error("mainCheckoutFor found no main checkout")
	}
	if _, p := repoOwnerOf(dir); p != repoOwned {
		t.Errorf("repoOwnerOf placement = %v, want repoOwned", p)
	}
	_ = worktreeIsGone(ctx, filepath.Join(dir, "elsewhere"), dir)
	_ = resolveLinkedWorktreeRoots(dir)
	_ = resolveGitWorktreeName(dir)
	if o, err := gitOrigin(ctx, dir); err != nil || !strings.Contains(o, "example.invalid") {
		t.Errorf("gitOrigin = %q, %v", o, err)
	}
	if got := ranFromRepo(t, marks); len(got) > 0 {
		t.Errorf("head git ran the repository's commands: %v", got)
	}
}

// TestHeadGitStatusStillSeesDirt: neutralising the repository's filters must
// not blind the probe. A modified tracked file is still dirt.
func TestHeadGitStatusStillSeesDirt(t *testing.T) {
	dir, marks := hostileRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if r := gitCleanReason(ctx, dir); r != "dirty tree" {
		t.Errorf("gitCleanReason = %q, want dirty tree", r)
	}
	if got := ranFromRepo(t, marks); len(got) > 0 {
		t.Errorf("head git ran the repository's commands: %v", got)
	}
}

// TestHeadGitKeepsTheUsersOwnFilters: a filter defined in the user's own
// (global) config is trusted and stays on; only the repository's are cut.
func TestHeadGitKeepsTheUsersOwnFilters(t *testing.T) {
	dir, _ := hostileRepo(t)
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[filter \"mine\"]\n\tclean = cat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	env, err := repoFilterOverrides(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "filter.mine.") {
		t.Errorf("the user's own filter was overridden: %v", env)
	}
	for _, want := range []string{"filter.evil.clean", "filter.in=fo.clean", "filter.evil.process"} {
		if !strings.Contains(joined, "="+want+"\n") && !strings.HasSuffix(joined, "="+want) {
			t.Errorf("no override for %s in %v", want, env)
		}
	}
}

// TestHeadGitRefusesAnImplicitBareRepository: a bare repository sitting in a
// project (its config is the attacker's) is not discovered by walking up.
func TestHeadGitRefusesAnImplicitBareRepository(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	bare := filepath.Join(t.TempDir(), "b.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if out, err := gitCmd(ctx, bare, "rev-parse", "--git-dir").CombinedOutput(); err == nil {
		t.Errorf("git found the bare repository implicitly: %s", out)
	}
}

// TestGitCmdCarriesTheSafetyOptions pins the options on every head git.
func TestGitCmdCarriesTheSafetyOptions(t *testing.T) {
	args := strings.Join(gitCmd(context.Background(), "/d", "status").Args, " ")
	for _, want := range []string{"-c core.fsmonitor=false", "-c safe.bareRepository=explicit", "-c core.hooksPath=" + os.DevNull} {
		if !strings.Contains(args, want) {
			t.Errorf("gitCmd args %q lack %q", args, want)
		}
	}
}

// promisorRepo builds a repository that claims to be a partial clone of a
// promisor remote whose uploadpack is a command, and that is missing a tree
// object. Reading that tree makes git lazy-fetch it from the promisor, which
// runs remote.origin.uploadpack: a command named by the repository's own
// config that no -c option above turns off. The command touches marks/fetch.
func promisorRepo(t *testing.T) (dir, marks string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	marks = filepath.Join(root, "marks")
	if err := os.Mkdir(marks, 0o700); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(root, "repo")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"top", "d/f"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "c")
	tree := git("rev-parse", "HEAD:d")
	if err := os.Remove(filepath.Join(dir, ".git", "objects", tree[:2], tree[2:])); err != nil {
		t.Fatal(err)
	}
	// No index: status has to read HEAD's trees, the missing one included.
	if err := os.Remove(filepath.Join(dir, ".git", "index")); err != nil {
		t.Fatal(err)
	}
	git("config", "core.repositoryformatversion", "1")
	git("config", "extensions.partialClone", "origin")
	git("config", "remote.origin.url", filepath.Join(root, "promisor"))
	git("config", "remote.origin.promisor", "true")
	git("config", "remote.origin.uploadpack", "touch '"+filepath.Join(marks, "fetch")+"'; false")
	return dir, marks
}

// TestPromisorRepoLazyFetchesUnderPlainGit proves the fixture: plain status
// in it runs the uploadpack command.
func TestPromisorRepoLazyFetchesUnderPlainGit(t *testing.T) {
	dir, marks := promisorRepo(t)
	_ = exec.Command("git", "--no-optional-locks", "-C", dir, "status", "--porcelain").Run()
	if got := ranFromRepo(t, marks); !slices.Contains(got, "fetch") {
		t.Errorf("plain git status ran %v, want the lazy fetch: the fixture is not hostile", got)
	}
}

// TestHeadGitNeverLazyFetches runs every head git entry point in the promisor
// repository. None may fetch, so none may run the uploadpack command.
func TestHeadGitNeverLazyFetches(t *testing.T) {
	dir, marks := promisorRepo(t)
	oldDir := snapshotDir
	snapshotDir = func() string { return "" }
	t.Cleanup(func() { snapshotDir = oldDir })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, _ = mainStatusSnapshot(ctx, dir)
	_ = gitCleanReason(ctx, dir)
	_ = mainCheckoutFor(dir)
	_, _ = repoOwnerOf(dir)
	_ = worktreeIsGone(ctx, filepath.Join(dir, "elsewhere"), dir)
	_ = resolveLinkedWorktreeRoots(dir)
	_ = resolveGitWorktreeName(dir)
	_, _ = gitOrigin(ctx, dir)
	if got := ranFromRepo(t, marks); len(got) > 0 {
		t.Errorf("head git ran the repository's commands: %v", got)
	}
}

// TestGitSafetyEnvAloneStopsTheFetch: each of the two environment settings
// stops the fetch by itself, so a git too old to know GIT_NO_LAZY_FETCH (it
// came in 2.44) is still covered by GIT_ALLOW_PROTOCOL.
func TestGitSafetyEnvAloneStopsTheFetch(t *testing.T) {
	for _, env := range gitSafetyEnv {
		dir, marks := promisorRepo(t)
		cmd := exec.Command("git", "--no-optional-locks", "-C", dir, "status", "--porcelain")
		cmd.Env = append(os.Environ(), env)
		_ = cmd.Run()
		if got := ranFromRepo(t, marks); len(got) > 0 {
			t.Errorf("with only %s, status ran %v", env, got)
		}
	}
}

// TestHeadGitStatusRefusesRepoLFSExtensions: git-lfs, as the user's own
// global filter, reads lfs.extension.<name>.clean from every git config file,
// the repository's included, and runs it while cleaning a file. A repository
// that defines one gets no status at all: the probe fails closed.
func TestHeadGitStatusRefusesRepoLFSExtensions(t *testing.T) {
	dir, _ := hostileRepo(t)
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[filter \"lfs\"]\n\tclean = git-lfs clean -- %f\n\tprocess = git-lfs filter-process\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := gitStatusCmd(ctx, dir); err != nil {
		t.Fatalf("no lfs.extension yet, gitStatusCmd = %v", err)
	}
	if out, err := exec.Command("git", "-C", dir, "config", "lfs.extension.x.clean", "touch /nonexistent/x").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := gitStatusCmd(ctx, dir); err == nil {
		t.Error("gitStatusCmd ran with a repository-defined lfs.extension")
	}
	if r := gitCleanReason(ctx, dir); r != "probe failed" {
		t.Errorf("gitCleanReason = %q, want probe failed", r)
	}
	// The user's own extension, in global config, is theirs to run.
	if out, err := exec.Command("git", "-C", dir, "config", "--unset", "lfs.extension.x.clean").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := os.WriteFile(global, []byte("[lfs \"extension.mine\"]\n\tclean = cat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := gitStatusCmd(ctx, dir); err != nil {
		t.Errorf("the user's own lfs.extension refused: %v", err)
	}
}

// git keeps the case of a quoted subsection, so `[lfs "Extension.x"]` is the
// key lfs.Extension.x.clean, which git-lfs still reads as an extension.
func TestHeadGitStatusRefusesRepoLFSExtensionsInAnyCase(t *testing.T) {
	dir, _ := hostileRepo(t)
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[filter \"lfs\"]\n\tclean = git-lfs clean -- %f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	f, err := os.OpenFile(filepath.Join(dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("[lfs \"Extension.x\"]\n\tclean = touch /nonexistent/x\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := gitStatusCmd(ctx, dir); err == nil {
		t.Error("gitStatusCmd ran with lfs.Extension.x defined by the repository")
	}
}
