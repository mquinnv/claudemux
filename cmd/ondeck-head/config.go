package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Duration wraps time.Duration to accept a Go duration string ("20s") in YAML.
// yaml.v3 will not do this on its own: time.Duration is an int64, so a bare
// `min_interval: 20s` fails to decode. MarshalYAML is the other half — the
// `config get` subcommand round-trips Config through YAML to resolve dotted
// paths, and without it a Duration would serialize as a raw nanosecond count.
type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return fmt.Errorf("duration must be a string like \"20s\": %w", err)
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = parsed
	return nil
}

func (d Duration) MarshalYAML() (any, error) {
	return d.String(), nil
}

// Config is ondeck-head's non-secret configuration. Secrets are deliberately
// NOT here: they live in a separate line-oriented env file (see env.go) that a
// secret manager can serve over a FIFO, which YAML cannot be.
type Config struct {
	Summary     SummaryConfig     `yaml:"summary"`
	Head        HeadConfig        `yaml:"head"`
	OnePassword OnePasswordConfig `yaml:"onepassword"`
	Launch      LaunchConfig      `yaml:"launch"`
	Teardown    TeardownConfig    `yaml:"teardown"`
	Defer       DeferConfig       `yaml:"defer"`
	Web         WebConfig         `yaml:"web"`
	Remote      RemoteConfig      `yaml:"remote"`
	Claude      ClaudeConfig      `yaml:"claude"`
	Conductor   ConductorConfig   `yaml:"conductor"`
}

// ConductorConfig configures the conductor. Banner is the card shown on
// arrival: scoreboard (the default), train, or none.
type ConductorConfig struct {
	Banner string `yaml:"banner"`
}

// HeadConfig picks which context rows the status pane draws under its state and
// meters lines. It is also what SIZES the pane: bin/ondeck asks for
// `head.rows` at launch and pins the pane to that many rows, so turning a row
// on is enough to make it visible. There is deliberately no second height
// setting to keep in step — and so no way to configure a row the pane has no
// room to draw.
//
// The two rows directly under the meters (topic/now, or the raw first/last
// prompts before a summary lands) are not optional: they are the pane's reason
// to be more than a statusbar. These are the rows BELOW them.
type HeadConfig struct {
	// ShowLast draws the newest prompt as a third context row. Default true.
	// `now` says what the session is doing in the summarizer's words; this says
	// what you actually typed to get it there, which is what you reach for when
	// the summary reads wrong or has gone stale.
	//
	// Ignored while the pane is on its keyless fallback, where the two rows
	// above ALREADY are first/last — a third row would print `last` twice.
	ShowLast bool `yaml:"show_last"`
	// ShowFirst draws the prompt that opened the session as a fourth context
	// row. Default false, and deliberately the one that ships off: past the
	// first few turns the opening prompt is the row that has stopped changing,
	// which makes it the hardest row to justify a permanent line of pane height
	// for. Turn it on for long sessions that drift, where "what was I actually
	// asked for" stops being obvious from the topic.
	//
	// Ignored on the keyless fallback, same as ShowLast.
	ShowFirst bool `yaml:"show_first"`
}

// headBaseRows is the pane height HeadConfig adds to: the state line, the
// meters line, and the two summary rows. Every bin/ondeck layout gets at
// least these.
const headBaseRows = 4

// Rows is the pane height this configuration needs — what `ondeck-head
// config get head.rows` prints, and what bin/ondeck pins the head pane to on
// every resize.
//
// Deliberately computed HERE rather than written out in shell. The launcher
// already re-implements one config shape by hand (legalShellSize) and has to be
// kept in step with it; this one stays in Go, and the launcher only has to know
// how to ask.
func (h HeadConfig) Rows() int {
	rows := headBaseRows
	if h.ShowLast {
		rows++
	}
	if h.ShowFirst {
		rows++
	}
	return rows
}

type SummaryConfig struct {
	Enabled bool   `yaml:"enabled"`
	Model   string `yaml:"model"`
	// MinInterval is the floor between summary calls. Each call bills the user's
	// own API key, so this is the only thing bounding what an active session
	// costs. Zero is a legal opt-out — it means no floor, and every busy→idle
	// edge and session rotation may fire a call. Negative is rejected outright:
	// it reads as an attempt to set a floor and silently produces the opposite.
	MinInterval Duration `yaml:"min_interval"`
	// APIKeyFile is where the Anthropic credential is read from. It is a path,
	// not the key itself, and that is deliberate: the file is read as a stream,
	// so it can be a FIFO mounted by a secret manager (1Password Environments)
	// and the key never lands on disk. A YAML scalar could not be served that
	// way, which is why the secret lives outside this file and is only pointed
	// at from it. Format is dotenv (KEY=value per line).
	//
	// Empty means the default: ondeck/env, else claudemux/env, else env in the
	// config folder (see defaultEnvFile). loadConfig resolves it to an
	// absolute path, so a caller never has to re-derive the default.
	APIKeyFile string `yaml:"api_key_file"`
	// TabTitle renames the session's tmux window to the Haiku `tab` label, which
	// tmux propagates to the terminal tab. Default true. Independent of Enabled:
	// with Enabled true and this false, the status pane still summarizes but the
	// window/tab is left alone.
	TabTitle bool `yaml:"tab_title"`
}

// OnePasswordConfig is consumed by bin/ondeck via `ondeck-head config get`,
// not by the TUI. It ships empty: Accounts maps a GitHub org to the 1Password
// account that holds its secrets, and any built-in mapping would be one user's
// employer structure baked into everyone's binary.
type OnePasswordConfig struct {
	DefaultAccount string            `yaml:"default_account"`
	Accounts       map[string]string `yaml:"accounts"`
}

// LaunchConfig is consumed by bin/ondeck via `ondeck-head config get`,
// not by the TUI. AutoWorktree makes the launcher pass `--worktree` to claude
// when the launch directory is a repo's main checkout sitting on its default
// branch (the launcher owns that heuristic and its overrides — see
// bin/ondeck worktree_requested). Default false: launching into a surprise
// worktree must be something the user asked for.
type LaunchConfig struct {
	AutoWorktree bool `yaml:"auto_worktree"`
	// Layout is the pane arrangement bin/ondeck builds for a new session,
	// chosen by `ondeck-head onboard` (or hand-set). Empty means the user
	// has never chosen: the launcher treats it as shell-right AND knows to
	// offer onboarding. Values: shell-right, no-shell, shell-bottom,
	// head-bottom.
	Layout string `yaml:"layout"`
	// ShellSize is how much of the split the shell pane takes, passed straight
	// to `tmux split-window -l`: a percentage of the space being divided
	// ("30%") or an absolute count ("80"). ONE key for what is a width in
	// shell-right and head-bottom but a height in shell-bottom, because it is
	// one thing to the person setting it — how big the shell pane is — and the
	// layout already decides which dimension that means. no-shell ignores it.
	//
	// Empty means the layout's own default (30% beside claude, 20% below it),
	// so a config that never mentions it builds exactly the sessions it built
	// before this key existed.
	ShellSize string `yaml:"shell_size"`
	// ShellCommand is a command line the shell pane runs at launch instead of
	// coming up at a bare prompt. It is a command LINE, not a program name:
	// bin/ondeck splices it into the pane's command verbatim, so flags,
	// quoting and substitutions are the user's to write and the user's to get
	// right. The pane drops to a normal shell when it exits, so a typo or a
	// missing binary costs an error message rather than the pane.
	//
	// Empty (the default) is a plain shell — the behavior this key was added
	// to make optional.
	ShellCommand string `yaml:"shell_command"`
	// ProjectDirs are the roots bin/ondeck searches by name for a launch
	// query that is not a real directory: an exact name match before zoxide,
	// prefix/substring matches after zoxide misses, as the last resort before
	// the launcher gives up. Ships empty, which keeps resolution exactly as it
	// was before this existed: a query zoxide misses still fails.
	//
	// Searched in the order written, and that order is meaningful — it breaks
	// ties between equally good matches (see findProject). loadConfig expands
	// a leading `~`, so a caller never has to.
	ProjectDirs []string `yaml:"project_dirs"`
	// Model is passed to claude as `--model <value>` on every fresh launch
	// (not on a --resume, which keeps whatever that session was running).
	// Claude Code's `/model` persists its pick as the default for every later
	// session; this pins new sessions back to a known model regardless, and
	// the flag lasts only for the session it starts. Any value `claude
	// --model` accepts: an alias (opus, sonnet, fable, haiku) or a full id.
	// Empty (the default) passes no flag, leaving claude's own default.
	Model string `yaml:"model"`
}

// legalShellSize is the set of values `tmux split-window -l` accepts: a
// positive count of columns/rows, optionally suffixed with % to make it a
// share of the space being split. Zero is excluded — a zero-sized pane is
// not a smaller shell pane, it is a request tmux refuses.
//
// bin/ondeck re-checks the SAME shape with a `case` glob for the
// per-project override in .project.yml, which never passes through this
// file. Keep the two in step.
var legalShellSize = regexp.MustCompile(`^[1-9][0-9]*%?$`)

// legalLayouts are the pane arrangements bin/ondeck knows how to build.
// Kept as a slice (not a map) because validate() also uses it to render the
// list of legal values in its error message. Built from the launchLayout
// constants (clauderecreate.go) so the recreate's layout switch and this list
// cannot drift apart; the order is onboard.go's 1-4 numbering.
var legalLayouts = []string{
	string(layoutShellRight),
	string(layoutNoShell),
	string(layoutShellBottom),
	string(layoutHeadBottom),
}

// TeardownConfig configures the `x` key in the status pane, which wraps a
// session up and kills its tmux session.
//
// Command is typed into the claude pane on the first press. It defaults to
// "/done" because that is the wrap-up slash command this tool was built
// around, but it is a *command name in someone else's TUI* — a user without
// that skill points it at their own, and "" opts out of the step entirely,
// making the key a gated exit-and-kill. Empty is therefore a real value, not
// "unset": loadConfig decodes into defaults, so an explicit `command: ""`
// overrides the default rather than being ignored.
type TeardownConfig struct {
	Command string `yaml:"command"`
}

// DeferConfig configures sessions deferred behind a blocking session.
//
// AutoNudge gates only the typed prompt the head sends when the blocker goes
// away; the defer itself is always cleared automatically. It is on by default
// and a real bool, not "unset": loadConfig decodes into defaults, so an
// explicit `auto_nudge: false` overrides the default.
type DeferConfig struct {
	AutoNudge bool `yaml:"auto_nudge"`
}

// WebConfig is the switchboard's web status page (webserver.go). Listen is
// the address the lobby binds: "" (the default) serves nothing; "host:port"
// is passed to net.Listen; the keyword host "tailscale" is replaced by this
// node's Tailscale IPv4 at lobby start, which is the only way the page is
// meant to be reached. HeadlineInterval is the floor between fleet-headline
// calls, with summary.min_interval's rules: each call bills the user's key,
// negative is rejected, zero means no floor.
//
// Title is the page's heading and browser-tab title ("" keeps
// "ondeck fleet"). HidePrivateOrgs lists GitHub owners whose PRIVATE
// repos' sessions are left off the page entirely — public repos of the same
// owner still show (webprivacy.go).
type WebConfig struct {
	Listen           string   `yaml:"listen"`
	HeadlineInterval Duration `yaml:"headline_interval"`
	Title            string   `yaml:"title"`
	HidePrivateOrgs  []string `yaml:"hide_private_orgs"`
	// Control turns on the phone remote at /remote (webremote.go): a page
	// that can TYPE INTO your sessions, so it is off by default and, once on,
	// still refuses every API request (/api/remote/*) without the
	// ONDECK_REMOTE_TOKEN secret, or CLAUDEMUX_REMOTE_TOKEN (read like the
	// API key: environment first, then summary.api_key_file), unless the
	// caller signed in as one of ControlUsers.
	// The status page is for teammates; the remote is for you.
	Control bool `yaml:"control"`
	// Replies are the canned answers the remote offers when a session is
	// waiting at its prompt (not in a dialog),
	// next to the suggested replies from the summary model (Haiku by
	// default), in order. Empty keeps defaultWebReplies.
	// Each is one line: no newlines or tabs.
	Replies []string `yaml:"replies"`
	// CloudflareAccess lets a Cloudflare Tunnel in, for requests signed in
	// through Access (webaccess.go). Empty refuses every tunnel request.
	CloudflareAccess CloudflareAccessConfig `yaml:"cloudflare_access"`
	// ControlUsers are the people who may control sessions after signing in
	// through Cloudflare Access, with no token (webcontrol.go). Full email
	// addresses, ASCII only, compared without regard to case. It needs
	// Control and CloudflareAccess.
	ControlUsers []string `yaml:"control_users"`
}

// remoteTokenKey is the env-file key holding the shared secret for the /remote/
// routes. Like the API key it lives in the env file, never in config.yml.
// legacyRemoteTokenKey is its name from before the rename, still read.
const (
	remoteTokenKey       = "ONDECK_REMOTE_TOKEN"
	legacyRemoteTokenKey = "CLAUDEMUX_REMOTE_TOKEN"
)

// remoteReplyMaxRunes caps one fixed reply: the glasses display is tiny.
const remoteReplyMaxRunes = 80

// RemoteConfig is the Even G2 / R1 ring remote (the /remote/ routes on the web
// server). Enabled is off by default; turning it on without a token or without
// web.listen is not a load error, the lobby status line reports it. Replies are
// the fixed free-text answers the glasses can send; a YAML list REPLACES the
// defaults. Suggest turns on the suggested-reply row.
type RemoteConfig struct {
	Enabled bool     `yaml:"enabled"`
	Replies []string `yaml:"replies"`
	Suggest bool     `yaml:"suggest"`
}

// remoteToken returns the remote's shared secret: the process environment wins,
// then the env file, as configValue does for every other secret.
func remoteToken(cfg Config) string {
	return strings.TrimSpace(configValue(cfg.Summary.APIKeyFile, remoteTokenKey, legacyRemoteTokenKey))
}

func defaultConfig() Config {
	return Config{
		Summary: SummaryConfig{
			Enabled:     true,
			Model:       "claude-haiku-4-5",
			MinInterval: Duration{20 * time.Second},
			TabTitle:    true,
		},
		Head: HeadConfig{
			ShowLast: true,
		},
		Teardown: TeardownConfig{
			Command: "/done",
		},
		Defer: DeferConfig{
			AutoNudge: true,
		},
		Web: WebConfig{
			HeadlineInterval: Duration{2 * time.Minute},
		},
		Conductor: ConductorConfig{
			Banner: bannerScoreboard,
		},
		Remote: RemoteConfig{
			Suggest: true,
			Replies: []string{"Yes, go ahead", "Continue", "No, stop and wait for me"},
		},
	}
}

// configRoot is $XDG_CONFIG_HOME, or ~/.config when that is unset. Per the XDG
// basedir spec it replaces the default rather than being searched before it.
//
// Hand-rolled on purpose. os.UserConfigDir() returns ~/Library/Application
// Support on macOS, which is not where a terminal tool's dotfile-style config
// belongs and not where this project's users keep it.
func configRoot() (string, error) {
	if root := os.Getenv("XDG_CONFIG_HOME"); root != "" {
		return root, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config"), nil
}

// configDir is the folder that holds config.yml.
//
// Named for the package (ondeck), not for this binary (ondeck-head). The two
// ship together and share one configuration: ondeck reads the same file via
// `ondeck-head config get`, so a second directory would only be a second place
// to look.
//
// ondeck was called claudemux, and nothing is moved. The folder with a
// config.yml wins, so an empty ondeck/ folder does not hide the settings in
// claudemux/. In order:
//
//   - ondeck/, if it has a config.yml
//   - claudemux/, if it has a config.yml
//   - ondeck/, if the folder exists
//   - claudemux/, if the folder exists
//   - ondeck/
//
// Reads and writes both use this, so `config set` changes the file in use.
func configDir() (string, error) {
	root, err := configRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "ondeck")
	old := filepath.Join(root, "claudemux")
	switch {
	case pathExists(filepath.Join(dir, "config.yml")):
		return dir, nil
	case pathExists(filepath.Join(old, "config.yml")):
		return old, nil
	case dirExists(dir):
		return dir, nil
	case dirExists(old):
		return old, nil
	}
	return dir, nil
}

// defaultEnvFile is the env file used when nothing names one: ondeck/env if
// something is there, else claudemux/env if something is there, else env in
// dir, the config folder. So the env file and config.yml are found apart: either
// can move to ondeck/ first.
func defaultEnvFile(dir string) string {
	if root, err := configRoot(); err == nil {
		for _, base := range []string{"ondeck", "claudemux"} {
			if p := filepath.Join(root, base, "env"); pathExists(p) {
				return p
			}
		}
	}
	return filepath.Join(dir, "env")
}

// pathExists reports whether something is at p. It only stats p: the env file
// can be a 1Password pipe, and opening one with no writer blocks. A link to
// nothing counts as absent.
func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// loadConfig reads config.yml, returning defaults for the keys it does not name.
//
// A missing file is not an error — that is a fresh install, and the tool must
// run. A file that exists but does not parse IS an error: continuing on defaults
// would silently discard exactly what the user sat down to configure.
func loadConfig() (Config, error) {
	cfg := defaultConfig()

	dir, err := configDir()
	if err != nil {
		return defaultConfig(), fmt.Errorf("resolving config dir: %w", err)
	}
	path := filepath.Join(dir, "config.yml")

	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			resolveAPIKeyFile(&cfg, dir)
			resolveProjectDirs(&cfg)
			return cfg, nil
		}
		return defaultConfig(), fmt.Errorf("opening %s: %w", path, err)
	}
	defer f.Close()

	// Decoding INTO cfg (already holding defaults) is what gives partial files
	// their semantics: yaml.v3 assigns only the fields the document names, so an
	// absent `enabled` keeps its default rather than becoming false.
	dec := yaml.NewDecoder(f)
	// Reject unknown fields so a typo ("sumary:") fails loudly instead of being
	// silently ignored, which would look exactly like the setting not working.
	dec.KnownFields(true)

	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			// Empty file: defaults, still resolved like a missing file.
			cfg = defaultConfig()
			resolveAPIKeyFile(&cfg, dir)
			resolveProjectDirs(&cfg)
			return cfg, nil
		}
		return defaultConfig(), fmt.Errorf("parsing %s: %w", path, err)
	}

	if err := cfg.validate(); err != nil {
		return defaultConfig(), fmt.Errorf("%s: %w", path, err)
	}
	if err := cfg.Claude.Validate(); err != nil {
		return defaultConfig(), fmt.Errorf("%s: claude: %w", path, err)
	}
	resolveAPIKeyFile(&cfg, dir)
	resolveProjectDirs(&cfg)
	return cfg, nil
}

// resolveAPIKeyFile turns summary.api_key_file into an absolute path: the
// default (see defaultEnvFile) when unset, and a `~`-expanded path otherwise.
//
// Resolved here, once, rather than at each read: `ondeck-head config get
// summary.api_key_file` should print the file actually consulted, not a blank
// that the reader has to know how to expand.
func resolveAPIKeyFile(cfg *Config, dir string) {
	p := strings.TrimSpace(cfg.Summary.APIKeyFile)
	if p == "" {
		cfg.Summary.APIKeyFile = defaultEnvFile(dir)
		return
	}
	cfg.Summary.APIKeyFile = expandTilde(p)
}

// expandTilde turns a leading `~` into the user's home directory, leaving every
// other path (absolute, relative, or `~user`, which this deliberately does not
// understand) alone. A home directory that cannot be resolved leaves the path
// as written rather than mangling it.
func expandTilde(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~"))
}

// resolveProjectDirs expands and tidies launch.project_dirs in place, so
// findProject only ever walks absolute paths — and, more to the point, only
// ever ANSWERS with one. The launcher hands what it resolves to `tmux
// new-session -c`, and the tmux *server* resolves a relative path against its
// own working directory, not the launcher's: a relative root would open the
// session's panes somewhere else entirely.
//
// Blank entries are dropped: a stray `- ""` would otherwise absolutize to the
// process's working directory and quietly offer its children as projects.
func resolveProjectDirs(cfg *Config) {
	dirs := cfg.Launch.ProjectDirs[:0]
	for _, d := range cfg.Launch.ProjectDirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		d = expandTilde(d)
		// A path that cannot be absolutized (an unreadable working directory)
		// is kept as written rather than dropped: it may still not match
		// anything, but silently discarding a configured root would be worse.
		if abs, err := filepath.Abs(d); err == nil {
			d = abs
		}
		dirs = append(dirs, d)
	}
	cfg.Launch.ProjectDirs = dirs
}

// validate rejects configurations that parse but cannot mean what they say.
func (c Config) validate() error {
	// A negative floor is always a mistake, and a costly one: canSummarize
	// compares elapsed >= MinInterval, so any negative value is unconditionally
	// true and removes the rate limit entirely — the opposite of what someone
	// typing a floor intends. Zero is left alone: it is the honest way to say
	// "no floor", and refusing it would deny a legitimate opt-out.
	if c.Summary.MinInterval.Duration < 0 {
		return fmt.Errorf("summary.min_interval is %s: a negative floor removes the rate limit on billable API calls instead of setting one; use 0 to disable it deliberately",
			c.Summary.MinInterval.Duration)
	}
	// Empty is legal (the user has never chosen a layout); anything else must
	// be a name bin/ondeck actually knows how to build, or the launcher
	// would fall back to shell-right without any indication why.
	if c.Launch.Layout != "" && !slices.Contains(legalLayouts, c.Launch.Layout) {
		return fmt.Errorf("launch.layout is %q: must be one of %s",
			c.Launch.Layout, strings.Join(legalLayouts, ", "))
	}
	if !slices.Contains(bannerStyles, c.Conductor.Banner) {
		return fmt.Errorf("conductor.banner is %q: must be one of %s",
			c.Conductor.Banner, strings.Join(bannerStyles, ", "))
	}
	// Empty is legal (use the layout's default size). Anything else reaches
	// `tmux split-window -l` verbatim, where a bad value fails at launch with
	// tmux's error and no mention of the file it came from — so it is rejected
	// here instead, where the message can name the key.
	if c.Launch.ShellSize != "" && !legalShellSize.MatchString(c.Launch.ShellSize) {
		return fmt.Errorf("launch.shell_size is %q: must be a percentage (\"30%%\") or a column/row count (\"80\")",
			c.Launch.ShellSize)
	}
	if c.Web.HeadlineInterval.Duration < 0 {
		return fmt.Errorf("web.headline_interval is %s: a negative floor removes the rate limit on billable API calls instead of setting one; use 0 to disable it deliberately",
			c.Web.HeadlineInterval.Duration)
	}
	if _, _, err := parseWebListen(c.Web.Listen); err != nil {
		return err
	}
	if err := c.Web.CloudflareAccess.validate(); err != nil {
		return err
	}
	if err := c.Web.validateControlUsers(); err != nil {
		return err
	}
	if len(c.Web.Replies) > webMaxReplies {
		return fmt.Errorf("web.replies has %d entries: at most %d fit on the remote's reply row", len(c.Web.Replies), webMaxReplies)
	}
	for i, r := range c.Web.Replies {
		t := strings.TrimSpace(r)
		if n := len([]rune(t)); n == 0 || n > webReplyMaxRunes {
			return fmt.Errorf("web.replies[%d] is %q: each reply must be 1-%d characters", i, r, webReplyMaxRunes)
		}
		if strings.ContainsAny(t, "\n\t") {
			return fmt.Errorf("web.replies[%d] is %q: a reply must be one line, with no newlines or tabs", i, r)
		}
		if hasControlRunes(t) {
			return fmt.Errorf("web.replies[%d] is %q: a reply must not contain control characters", i, r)
		}
	}
	for i, r := range c.Remote.Replies {
		if n := utf8.RuneCountInString(r); n == 0 || n > remoteReplyMaxRunes {
			return fmt.Errorf("remote.replies[%d] is %d characters: each reply must be 1 to %d characters",
				i, n, remoteReplyMaxRunes)
		}
		// The same rune test the sender applies before typing a reply.
		if unsafeNudgeLabel(r, false) {
			return fmt.Errorf("remote.replies[%d] contains a control or format character: a reply is typed into a live session as written", i)
		}
	}
	return nil
}
