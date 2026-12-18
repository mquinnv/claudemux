package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// version is stamped by the release workflow's -ldflags. "dev" for local builds.
var version = "dev"

// knownSubcommands lists every non-flag first argument main() dispatches. It
// must be kept in step with the dispatch chain at the top of main — a
// subcommand added there but not here becomes a usage error, which
// TestKnownSubcommandsAreAccepted is what catches.
var knownSubcommands = []string{"version", "config", "boot", "hook", "switchboard", "onboard", "banner", "switcher", "project", "statusline", "defer", "emit", "events"}

// unknownSubcommand reports a first argument that reads as a subcommand — a
// bare word, not a flag — that this binary does not implement. Anything
// starting with "-" belongs to flag.Parse(), and no argument at all is the
// session head's normal invocation.
func unknownSubcommand(args []string) (string, bool) {
	if len(args) < 2 {
		return "", false
	}
	arg := args[1]
	if arg == "" || strings.HasPrefix(arg, "-") {
		return "", false
	}
	for _, known := range knownSubcommands {
		if arg == known {
			return "", false
		}
	}
	return arg, true
}

// extraCommands are subcommands that only some builds have: a build tag adds
// them in an init (modelcompare_cmd.go). Empty in a release build.
var extraCommands = map[string]func(args []string) int{}

func main() {
	if len(os.Args) > 1 {
		if run, ok := extraCommands[os.Args[1]]; ok {
			os.Exit(run(os.Args[2:]))
		}
	}

	// Subcommand dispatch must precede flag.Parse(): `config` is a bare first
	// arg, not a flag, and flag.Parse() would stop at it and silently ignore the
	// rest. bin/ondeck depends on this path.
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		os.Exit(0)
	}

	if len(os.Args) > 1 && os.Args[1] == "config" {
		if len(os.Args) > 2 && os.Args[2] == "get" {
			os.Exit(runConfigGet(os.Args[3:], os.Stdout, os.Stderr))
		}
		if len(os.Args) > 2 && os.Args[2] == "set" {
			os.Exit(runConfigSet(os.Args[3:], os.Stdout, os.Stderr))
		}
		fmt.Fprintln(os.Stderr, "usage: ondeck-head config get <dotted.path> | ondeck-head config set <dotted.path> <value>")
		os.Exit(2)
	}

	// `project find` is how bin/ondeck's resolve_dir searches the user's
	// configured launch.project_dirs: `--exact` before zoxide, the full
	// exact/prefix/substring search after zoxide misses. Dispatched here for the same reason
	// `config` is — the launcher calls it as a bare first argument.
	if len(os.Args) > 1 && os.Args[1] == "account" {
		os.Exit(runAccount(os.Args[2:], os.Stdout, os.Stderr))
	}

	if len(os.Args) > 1 && os.Args[1] == "project" {
		if len(os.Args) > 2 && os.Args[2] == "find" {
			os.Exit(runProjectFind(os.Args[3:], os.Stdout, os.Stderr))
		}
		// `project check` and `project approve` gate the .project.yml keys
		// that run commands or read secrets (projectapprove.go).
		if len(os.Args) > 2 && os.Args[2] == "check" {
			os.Exit(runProjectCheck(os.Args[3:], os.Stdin, os.Stdout, os.Stderr, stdioIsTerminal()))
		}
		if len(os.Args) > 2 && os.Args[2] == "approve" {
			os.Exit(runProjectApprove(os.Args[3:], os.Stdin, os.Stdout, os.Stderr, stdioIsTerminal()))
		}
		fmt.Fprintln(os.Stderr, "usage: ondeck-head project find [--exact] <query> | project check [--ask] <dir> | project approve <dir>...")
		os.Exit(2)
	}

	// `session model` is how bin/ondeck restores a resumed session's model.
	if len(os.Args) > 1 && os.Args[1] == "session" {
		if len(os.Args) > 2 && os.Args[2] == "model" {
			os.Exit(runSessionModel(os.Args[3:], os.Stdout, os.Stderr))
		}
		// `session held` is how bin/ondeck refuses a -r launch of a
		// conversation another live session is running (heldsession.go).
		if len(os.Args) > 2 && os.Args[2] == "held" {
			os.Exit(runSessionHeld(os.Args[3:], os.Stdout, os.Stderr))
		}
		fmt.Fprintln(os.Stderr, "usage: ondeck-head session model [--config-dir DIR] <session-id> | session held <session-id>")
		os.Exit(2)
	}

	// `boot` holds a pane and then execs its trailing command, so it must be
	// dispatched before flag.Parse() for the same reason `config` is: the
	// command after `--` is not this binary's to parse.
	if len(os.Args) > 1 && os.Args[1] == "boot" {
		os.Exit(runBoot(os.Args[2:], os.Stderr))
	}

	// `hook ensure` installs the hooks; `hook <name>` is one of the Claude
	// Code hooks themselves (hookrun.go), which settings.json runs with the
	// event payload on stdin.
	if len(os.Args) > 1 && os.Args[1] == "hook" {
		os.Exit(runHookCommand(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}

	// `statusline` is registered in the statusLine slot of ~/.claude/settings.json
	// and invoked by Claude Code on every render with the session payload on
	// stdin. Dispatched here, before flag.Parse(), for the same reason every
	// other subcommand is.
	if len(os.Args) > 1 && os.Args[1] == "statusline" {
		os.Exit(runStatusline(os.Stdin))
	}

	if len(os.Args) > 1 && os.Args[1] == "switchboard" {
		os.Exit(runSwitchboard(os.Stderr))
	}

	// `onboard` is the layout picker, run by bin/ondeck on a session's
	// first launch and by `ondeck setup` any time after. Dispatched
	// before flag.Parse() alongside every other subcommand here.
	if len(os.Args) > 1 && os.Args[1] == "onboard" {
		os.Exit(runOnboard(os.Stderr))
	}

	// `banner` runs inside the switchboard's display-popup (see banner.go).
	if len(os.Args) > 1 && os.Args[1] == "banner" {
		os.Exit(runBanner(os.Args[2:], os.Stdout, os.Stderr))
	}

	// `switcher` is the Cmd+Shift+S session-picker popup (see switchertui.go).
	if len(os.Args) > 1 && os.Args[1] == "switcher" {
		os.Exit(runSwitcher(os.Args[2:], os.Stderr))
	}

	// `defer` is run by agents (the handoff skill) to mark their own session
	// as waiting on another one.
	if len(os.Args) > 1 && os.Args[1] == "defer" {
		os.Exit(runDefer(os.Args[2:], os.Stdout, os.Stderr, os.Getenv, execTmux, time.Now, eventLogPath()))
	}

	// `emit` announces a named event (releasing sessions deferred on it) and
	// `events` lists them with their waiters.
	if len(os.Args) > 1 && os.Args[1] == "emit" {
		os.Exit(runEmit(os.Args[2:], os.Stdout, os.Stderr, eventLogPath(), time.Now, execTmux, sleepRecordDir()))
	}
	if len(os.Args) > 1 && os.Args[1] == "events" {
		os.Exit(runEvents(os.Stdout, os.Stderr, eventLogPath(), execTmux, sleepRecordDir(), time.Now()))
	}

	// Everything past this point is the session head. A first argument that
	// looks like a subcommand but reached here is one this binary does not
	// have, and flag.Parse() would SILENTLY IGNORE it and draw the head
	// anyway. That is how a stale install presents itself: bin/ondeck is a
	// symlink into the repo, so the launcher is always current while this
	// binary is whatever was last `go install`ed — and `ondeck-head
	// onboard` answered by painting a session head on the user's terminal
	// reads as "ondeck is broken", not "the head binary is old".
	if sub, ok := unknownSubcommand(os.Args); ok {
		fmt.Fprintf(os.Stderr, "ondeck-head: unknown subcommand %q (known: %s)\n",
			sub, strings.Join(knownSubcommands, ", "))
		fmt.Fprintln(os.Stderr, "if you expected this to work, this binary is older than bin/ondeck — reinstall it")
		os.Exit(2)
	}

	sessionFlag := flag.String("session", "", "Use a specific session ID instead of auto-detecting")
	flag.Parse()

	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error getting working directory: %v\n", err)
		os.Exit(1)
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error getting home directory: %v\n", err)
		os.Exit(1)
	}

	claudeProjectsDir := filepath.Join(homeDir, ".claude", "projects")

	encodedPath := encodeProjectPath(cwd)

	// Follow the most-recently-active session unless the user pinned one with
	// --session. Without this, a long-lived monitor stays frozen on whatever
	// file was newest at launch and goes stale when the session rotates.
	followActive := *sessionFlag == ""

	var sessionID, jsonlPath string
	if launchWaits(followActive, os.Getenv("TMUX_PANE")) {
		// Inside tmux the sibling claude pane is a fresh session, and the
		// project dir's newest transcript is the previous one — see
		// launchWaits. Wait for the pane map to bind us instead.
		jsonlPath = waitingTranscript(filepath.Join(claudeProjectsDir, encodedPath))
	} else if sessionID, err = resolveSession(claudeProjectsDir, cwd, *sessionFlag); err != nil {
		// No transcript yet. On a brand-new project this is a startup race,
		// not an error: ondeck launches this head and the claude pane in
		// the same second, and Claude Code creates its .jsonl only after it
		// finishes booting. Exiting here killed the head pane on every fresh
		// project (dead pane, status 1). Start waiting instead — sessionID ""
		// puts the model in waiting mode and the follow-active rotation
		// adopts the first transcript that appears. Only auto-detection can
		// fail (an explicit --session resolves unconditionally), so waiting
		// mode always has follow enabled and cannot wait forever on a pin.
		jsonlPath = waitingTranscript(filepath.Join(claudeProjectsDir, encodedPath))
		sessionID = ""
	} else {
		jsonlPath = filepath.Join(claudeProjectsDir, encodedPath, sessionID+".jsonl")
	}

	cfg, err := loadConfig()
	if err != nil {
		// A config file that exists but does not parse is fatal: running on
		// defaults would silently discard what the user configured.
		fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
		os.Exit(1)
	}

	m := newModel(cfg, jsonlPath, sessionID, followActive)
	// The launch record a previous head left on this pane, and the pane that
	// carries claude's command, read before the first poll: a head
	// re-executed next to a claude pane that already closed needs the record
	// to know a claude was here (claudeGoneFrom) and which session `c`
	// should resume; one next to a claude pane that is running something
	// else for the moment needs the pane, so it is not called gone. See
	// seedLaunchState.
	m = startupLaunchState(m)
	p := tea.NewProgram(m, statusProgramOptions()...)

	final, err := p.Run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// `R` asks for a re-exec. It happens HERE, not in Update, so the terminal
	// is already restored when the replacement starts — see restartSelf.
	// restartSelf only returns if the exec failed, and it has already said
	// why; exiting non-zero then keeps the pane open (remain-on-exit=failed)
	// so the message is readable instead of vanishing with the pane.
	if fm, ok := final.(model); ok && fm.restart {
		restartSelf(os.Stderr)
		os.Exit(1)
	}
}

// statusFPS is the frame rate the head and the lobby render at. Bubbletea's
// default is 60; a status pane changes a few times a second at most, and a
// fleet of heads each ticking a 60 Hz renderer costs CPU for nothing. The
// switcher popup, which is typed into, keeps the default.
const statusFPS = 10

// statusProgramOptions are the program options of the head and the lobby.
func statusProgramOptions() []tea.ProgramOption {
	return []tea.ProgramOption{tea.WithAltScreen(), tea.WithFPS(statusFPS)}
}
