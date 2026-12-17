package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseGitHubOrigin(t *testing.T) {
	cases := []struct {
		in, owner, repo string
		ok              bool
	}{
		{"git@github.com:mquinnv/menuops.git\n", "mquinnv", "menuops", true},
		{"https://github.com/mquinnv/claudemux", "mquinnv", "claudemux", true},
		{"https://github.com/ameriglide/beejax.git/", "ameriglide", "beejax", true},
		{"ssh://git@github.com/phenixcrm/clean.git", "phenixcrm", "clean", true},
		{"git@gitlab.com:mquinnv/x.git", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		o, r, ok := parseGitHubOrigin(c.in)
		if o != c.owner || r != c.repo || ok != c.ok {
			t.Errorf("parseGitHubOrigin(%q) = %q, %q, %v; want %q, %q, %v", c.in, o, r, ok, c.owner, c.repo, c.ok)
		}
	}
}

// fakePrivacy wires a webPrivacy to canned sessions, origins and answers.
func fakePrivacy(orgs []string, paths, origins map[string]string, private map[string]bool, fail map[string]bool) (*webPrivacy, *int) {
	calls := 0
	p := newWebPrivacy(orgs)
	p.listSessions = func(context.Context) (map[string]string, error) { return paths, nil }
	p.originOf = func(_ context.Context, dir string) (string, error) { return origins[dir], nil }
	p.isPrivate = func(_ context.Context, owner, repo string) (bool, error) {
		calls++
		k := owner + "/" + repo
		if fail[k] {
			return true, errors.New("rate limited")
		}
		return private[k], nil
	}
	return p, &calls
}

func names(ss []swSession) string {
	var n []string
	for _, s := range ss {
		n = append(n, s.Name)
	}
	return strings.Join(n, ",")
}

func TestWebPrivacyHidesOnlyPrivateReposOfListedOrgs(t *testing.T) {
	p, _ := fakePrivacy([]string{"MQuinnV"},
		map[string]string{"menu": "/m", "mux": "/c", "work": "/w", "loose": "/l", "down": "/d"},
		map[string]string{
			"/m": "git@github.com:mquinnv/menuops.git",
			"/c": "git@github.com:mquinnv/claudemux.git",
			"/w": "git@github.com:ameriglide/beejax.git", // private, but not a listed org
			"/l": "",                                     // not a git checkout
			"/d": "git@github.com:mquinnv/down.git",
		},
		map[string]bool{"mquinnv/menuops": true, "ameriglide/beejax": true},
		map[string]bool{"mquinnv/down": true},
	)
	fleet := []swSession{{Name: "menu"}, {Name: "mux"}, {Name: "work"}, {Name: "loose"}, {Name: "down"}, {Name: "new"}}

	// Before any pass every session is unresolved, so nothing shows.
	if got := names(p.visible(fleet)); got != "" {
		t.Fatalf("before a pass visible = %q, want none (fail closed)", got)
	}
	p.pass()
	// down's lookup failed → hidden; new was never listed → hidden.
	if got, want := names(p.visible(fleet)), "mux,work,loose"; got != want {
		t.Fatalf("visible = %q, want %q", got, want)
	}
}

func TestWebPrivacyCachesAnswers(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	p, calls := fakePrivacy([]string{"mquinnv"},
		map[string]string{"a": "/m", "b": "/m"},
		map[string]string{"/m": "git@github.com:mquinnv/menuops.git"},
		map[string]bool{"mquinnv/menuops": true}, nil)
	p.now = func() time.Time { return now }
	p.pass()
	p.pass()
	if *calls != 1 {
		t.Fatalf("lookups = %d, want 1 within the TTL", *calls)
	}
	now = now.Add(webVisTTL + time.Second)
	p.pass()
	if *calls != 2 {
		t.Fatalf("lookups = %d, want 2 after the TTL", *calls)
	}
}

func TestWebPrivacyFailedLookupIsNotCached(t *testing.T) {
	p, calls := fakePrivacy([]string{"mquinnv"},
		map[string]string{"a": "/m"},
		map[string]string{"/m": "git@github.com:mquinnv/menuops.git"},
		nil, map[string]bool{"mquinnv/menuops": true})
	p.pass()
	p.pass()
	if *calls != 2 {
		t.Fatalf("lookups = %d, want a retry on every pass after a failure", *calls)
	}
}

func TestWebPrivacyInactiveIsNoOp(t *testing.T) {
	fleet := []swSession{{Name: "x"}}
	var nilP *webPrivacy
	if got := names(nilP.visible(fleet)); got != "x" {
		t.Fatalf("nil privacy visible = %q", got)
	}
	if got := names(newWebPrivacy(nil).visible(fleet)); got != "x" {
		t.Fatalf("no-org privacy visible = %q", got)
	}
}

func TestWebFleetPublishFiltersBeforeHeadline(t *testing.T) {
	p, _ := fakePrivacy([]string{"mquinnv"},
		map[string]string{"secret": "/m", "open": "/c"},
		map[string]string{"/m": "git@github.com:mquinnv/menuops.git", "/c": "git@github.com:mquinnv/claudemux.git"},
		map[string]bool{"mquinnv/menuops": true}, nil)
	p.pass()
	f := newWebFleet()
	f.privacy = p
	f.publish(swSnapshot{Sessions: []swSession{{Name: "secret", Context: -1}, {Name: "open", Context: -1}}}, RateLimits{}, false, nil, time.Now())
	if got := names(f.sessions()); got != "open" {
		t.Fatalf("headline sessions = %q, want only open", got)
	}
	if v := f.view(); v.Counts.Sessions != 1 || len(v.Sessions) != 1 || v.Sessions[0].Name != "open" {
		t.Fatalf("view = %+v, want only open", v)
	}
}

// A hidden parent must not leave its child indented under the row above it,
// and an orphan tag must never name a session the filter has not cleared.
func TestWebPrivacyFamiliesFailClosed(t *testing.T) {
	paths := map[string]string{"secret": "/m"}
	for _, n := range []string{"open", "kid", "grandkid", "lost", "orphan2", "orphan3"} {
		paths[n] = "/c"
	}
	p, _ := fakePrivacy([]string{"mquinnv"}, paths,
		map[string]string{"/m": "git@github.com:mquinnv/menuops.git", "/c": "git@github.com:mquinnv/claudemux.git"},
		map[string]bool{"mquinnv/menuops": true}, nil)
	p.pass()
	fleet := swArrangeFamilies([]swSession{
		fam("open", 1, "", 0),
		fam("secret", 2, "", 0),
		fam("kid", 3, "secret", 2),
		fam("grandkid", 4, "kid", 3),
		fam("lost", 5, "gone-private", 9), // parent never seen by the filter
		fam("orphan2", 6, "secret", 1),    // parent's name reused, and hidden
		fam("orphan3", 7, "open", 99),     // parent's name reused, but cleared
	})
	got := p.visible(fleet)
	if want := "open,kid,grandkid,lost,orphan2,orphan3"; names(got) != want {
		t.Fatalf("visible = %q, want %q", names(got), want)
	}
	by := map[string]swSession{}
	for _, s := range got {
		by[s.Name] = s
	}
	if by["kid"].Depth != 0 || by["grandkid"].Depth != 1 {
		t.Errorf("depths kid=%d grandkid=%d, want 0 and 1 (re-rooted below the hidden parent)", by["kid"].Depth, by["grandkid"].Depth)
	}
	for _, n := range []string{"kid", "grandkid", "lost", "orphan2"} {
		if by[n].From != "" {
			t.Errorf("%s From = %q, want blank (names no cleared session)", n, by[n].From)
		}
	}
	if by["orphan3"].From != "open" {
		t.Errorf("orphan3 From = %q, want open (a cleared session)", by["orphan3"].From)
	}
	// The input is the lobby's own slice and must be left alone.
	if fleet[2].Depth != 1 || fleet[3].Depth != 2 {
		t.Errorf("visible mutated its input: %+v", fleet)
	}
}

func TestRenderWebPageTitle(t *testing.T) {
	if got := string(renderWebPage("")); !strings.Contains(got, "<h1>ondeck fleet</h1>") {
		t.Fatal("default title missing")
	}
	got := string(renderWebPage(`What <Michael> is Working On`))
	for _, want := range []string{
		"<title>What &lt;Michael&gt; is Working On</title>",
		"<h1>What &lt;Michael&gt; is Working On</h1>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered page lacks %q", want)
		}
	}
}

func TestWebViewMeterAndModelFields(t *testing.T) {
	now := time.Unix(2_000_000, 0)
	rl := RateLimits{}
	rl.FiveHour.UsedPercent = 90
	rl.FiveHour.ResetsAt = now.Add(4 * time.Hour) // 20% elapsed, 90% used → red
	rl.SevenDay.UsedPercent = 10
	rl.SevenDay.ResetsAt = now.Add(24 * time.Hour) // 6/7 elapsed, 10% used → green
	snap := swSnapshot{Sessions: []swSession{{Name: "a", Context: 90, Model: "claude-opus-5-5"}}}
	v := buildWebFleetView(snap, rl, true, nil, now, webHeadline{})
	if v.Budget.FiveHour.Color != thresholdColor(100) {
		t.Errorf("5h color = %q, want red", v.Budget.FiveHour.Color)
	}
	if v.Budget.Weekly.Color != thresholdColor(0) {
		t.Errorf("week color = %q, want green", v.Budget.Weekly.Color)
	}
	s := v.Sessions[0]
	if s.CtxColor != thresholdColor(90) {
		t.Errorf("ctx color = %q, want red", s.CtxColor)
	}
	if s.Model != "opus 5.5" {
		t.Errorf("model = %q, want %q", s.Model, "opus 5.5")
	}
}

// TestWebPrivacyHidesWhenGitCannotAnswer: with the real gitOrigin, only git
// saying "not a repository" or "no such remote" shows a session as having no
// origin. Any other failure (a missing directory, a bare repository git will
// not open, no git at all) hides it, since a listed owner's private repository
// may be behind it.
func TestWebPrivacyHidesWhenGitCannotAnswer(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	plain := filepath.Join(root, "plain")
	noRemote := filepath.Join(root, "noremote")
	bare := filepath.Join(root, "bare.git")
	for _, args := range [][]string{{"init", "-q", noRemote}, {"init", "-q", "--bare", bare}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	p := newWebPrivacy([]string{"someorg"})
	p.isPrivate = func(context.Context, string, string) (bool, error) { return true, nil }
	ctx := context.Background()
	for dir, want := range map[string]bool{
		plain:                          false,
		noRemote:                       false,
		bare:                           true,
		filepath.Join(root, "missing"): true,
		"":                             true,
	} {
		if got := p.hide(ctx, dir); got != want {
			t.Errorf("hide(%q) = %v, want %v", dir, got, want)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if !p.hide(ctx, noRemote) {
		t.Error("with no git on PATH, hide = false, want true")
	}
}

// A damaged repository (an empty .git/HEAD) draws the same "not a git
// repository" as a plain directory. A .git entry in the directory or above
// it means a repository is there, so its session is hidden.
func TestWebPrivacyHidesADamagedRepository(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	p := newWebPrivacy([]string{"someorg"})
	p.isPrivate = func(context.Context, string, string) (bool, error) { return true, nil }
	for _, dir := range []string{repo, sub} {
		if !p.hide(context.Background(), dir) {
			t.Errorf("hide(%s) = false for a damaged repository", dir)
		}
	}
}
