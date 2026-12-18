package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// The phone remote: a page at /remote and a small JSON API under
// /api/remote/ that let the owner of the fleet answer their sessions from a
// phone. It shares the status page's server and its tailnet-only guard
// (webGuard), and adds two gates of its own, because unlike the status page
// it TYPES INTO SESSIONS:
//
//   - web.control must be true, or none of these routes exist;
//   - every API call must carry "Authorization: Bearer <token>", where the
//     token is ONDECK_REMOTE_TOKEN (environment, then summary.api_key_file).
//     Teammates on the tailnet can read the status page; they cannot drive.
//     The custom header also means a cross-origin page can't forge a request:
//     it would need a CORS preflight, and nothing here answers one.
//     Or the caller signed in through Cloudflare Access as one of
//     web.control_users, from our own page (webcontrol.go).
//
// "Conduction" on the phone mirrors the lobby's conductor: the queue is the
// same waitingQueue order (closing first, then oldest), and the page walks it
// one session at a time. The summary model drafts replies for the session on screen
// and prefetches drafts for the next stop in the queue, so a view can start
// up to two billed calls (this session's, and a prefetch for the next stop);
// a prefetched stop costs nothing when you reach it (webremotesuggest.go). The
// keyboard is always there too.

//go:embed webremote.html
var webRemoteRawHTML []byte

//go:embed webconductor.js
var webConductorJS []byte

// webRemoteHTML is the served page: the embedded HTML with webconductor.js
// and webtheme.js spliced in at their markers, once, at package init.
var webRemoteHTML = spliceWebTheme(spliceWebConductor(webRemoteRawHTML, webConductorJS))

const webConductorMarker = "/*@@WEBCONDUCTOR@@*/"

func spliceWebConductor(page, js []byte) []byte {
	return bytes.Replace(page, []byte(webConductorMarker), js, 1)
}

const (
	// remoteTokenMinLen refuses a token short enough to guess over a tailnet;
	// it counts bytes.
	remoteTokenMinLen = 16
	// webMaxReplies and webReplyMaxRunes bound web.replies (config.go).
	webMaxReplies    = 6
	webReplyMaxRunes = 200
	// remoteTextMaxRunes bounds what one send may type.
	remoteTextMaxRunes = 8000
	// remoteDeferReasonMaxRunes bounds a defer reason set from the phone.
	remoteDeferReasonMaxRunes = 200
	// remoteScreenLines is how much of the claude pane the page shows.
	remoteScreenLines = 120
	// webRemoteBodyMax bounds a POST body.
	webRemoteBodyMax = 64 << 10
	// remoteEscapeSettle is the pause after an Esc that closes a dialog,
	// before typing into the prompt it reveals.
	remoteEscapeSettle = 400 * time.Millisecond
)

// defaultWebReplies are the canned answers when web.replies is unset.
var defaultWebReplies = []string{"yes, go ahead", "continue", "commit and push"}

// remoteKeys is every key the API accepts (a superset of what the page's
// buttons send). Digits pick a dialog option;
// the arrows, Tab, BTab, Space and Enter move around one; Escape dismisses a
// dialog or interrupts a turn. No key in this allowlist can signal the pane's
// process (no C-c, no C-z). Typed text is a separate path (handleSend)
// that refuses control characters. handleSend additionally
// presses Escape and C-u itself.
var remoteKeys = map[string]bool{
	"1": true, "2": true, "3": true, "4": true, "5": true, "6": true, "7": true, "8": true, "9": true,
	"Enter": true, "Escape": true, "Up": true, "Down": true, "Tab": true, "BTab": true, "Space": true,
}

// remoteTmux is the slice of tmux the remote drives, an interface so the
// handlers are testable without a tmux server.
type remoteTmux interface {
	// capture returns the pane's visible text plus up to scrollback lines
	// above it; escapes keeps SGR sequences (promptEmpty needs them).
	capture(pane string, escapes bool, scrollback int) (string, error)
	// typeText types text into the pane WITHOUT submitting it.
	typeText(pane, text string) error
	// keys presses tmux key names, in order.
	keys(pane string, keys ...string) error
	// run runs an arbitrary prepared tmux argv (the defer toggle).
	run(args []string) error
}

type execRemoteTmux struct{}

func (execRemoteTmux) capture(pane string, escapes bool, scrollback int) (string, error) {
	args := []string{"capture-pane", "-p", "-J", "-t", pane}
	if escapes {
		args = append(args, "-e")
	}
	if scrollback > 0 {
		args = append(args, "-S", "-"+strconv.Itoa(scrollback))
	}
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", args...).Output()
	if err != nil {
		var stderr []byte
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = ee.Stderr
		}
		return "", tmuxError(args, err, stderr)
	}
	return string(out), nil
}

// tmuxError names the tmux subcommand that failed and carries what tmux said
// on stderr, so a failure reads "tmux send-keys: exit status 1: can't find
// pane: %12" rather than a bare exit status.
func tmuxError(args []string, err error, stderr []byte) error {
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	if msg := bytes.TrimSpace(stderr); len(msg) > 0 {
		return fmt.Errorf("tmux %s: %w: %s", name, err, msg)
	}
	return fmt.Errorf("tmux %s: %w", name, err)
}

// typeText sends a single line as literal keys (sendLiteralArgs). A
// multi-line message, or one with a tab, goes through a tmux buffer and a
// BRACKETED paste instead: typed line by line, each newline would be an Enter
// and submit the first line on its own, and a typed tab would trigger
// claude's completion rather than insert a tab.
func (t execRemoteTmux) typeText(pane, text string) error {
	if !strings.ContainsAny(text, "\n\t") {
		args, ok := sendLiteralArgs(pane, text)
		if !ok {
			return errors.New("nothing to type")
		}
		return t.run(args)
	}
	buf := fmt.Sprintf("ondeck-remote-%d", time.Now().UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	loadArgs := []string{"load-buffer", "-b", buf, "-"}
	load := exec.CommandContext(ctx, "tmux", loadArgs...)
	load.Stdin = strings.NewReader(text)
	if out, err := load.CombinedOutput(); err != nil {
		return tmuxError(loadArgs, err, out)
	}
	if err := t.run([]string{"paste-buffer", "-p", "-d", "-b", buf, "-t", pane}); err != nil {
		// -d deletes the buffer only after a successful paste: don't leave
		// the message sitting in the tmux server.
		if derr := t.run([]string{"delete-buffer", "-b", buf}); derr != nil {
			teardownLogf("remote: delete-buffer %s after a failed paste: %v", buf, derr)
		}
		return err
	}
	return nil
}

func (t execRemoteTmux) keys(pane string, keys ...string) error {
	return t.run(append([]string{"send-keys", "-t", pane}, keys...))
}

// run runs one tmux command, killed after teardownTmuxTimeout. A command
// killed for the timeout answers an error that wraps
// context.DeadlineExceeded as well as tmux's own (exec reports only the
// kill), so a caller can tell "may have landed" from a refusal.
func (execRemoteTmux) run(args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), teardownTmuxTimeout)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "tmux", args...).CombinedOutput(); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("%w (%w after %v)", tmuxError(args, err, out), cerr, teardownTmuxTimeout)
		}
		return tmuxError(args, err, out)
	}
	return nil
}

// webRemote is the remote's state: where it reads the fleet, how it drives
// tmux, and the suggestion cache.
type webRemote struct {
	fleet *webFleet
	// secret is the bearer token, shared with the glasses (remotesecret.go).
	// It may still be loading: until it arrives the API answers the setup
	// 503 (or, with web.control_users, accepts sign-in only).
	secret *remoteSecret
	// controlUsers is web.control_users, lowered (webcontrol.go); nil when
	// unset. accessHost is web.cloudflare_access.hostname, for the Origin
	// check on requests let in by sign-in.
	controlUsers map[string]bool
	accessHost   string
	// refusals limits the sign-in refusal log lines (webcontrol.go).
	refusals refusalLog
	replies  []string
	tmux     remoteTmux
	suggest  *remoteSuggestions
	vimMode  bool
	// vimAssumed: vimMode is true only because no claude config file parsed
	// (claudeVimModeDetail's parsed=false), not because editorMode says vim.
	vimAssumed bool
	// vimFresh re-reads claude's config and reports whether it positively
	// says vim mode is on (parsed, not assumed). vimMode is read once at head
	// start; claude's /vim can change it after, so the "i" is pressed only
	// if this agrees. Nil is false.
	vimFresh func() bool
	// sleep is time.Sleep, swapped out by tests.
	sleep func(time.Duration)
	// transcript is a pane's last assistant message and context excerpt,
	// zero when unknown; nil skips the read (tests).
	transcript func(pane string) remoteTranscriptView
	// writeMu serializes everything that types: two phones (or a double
	// tap) must not interleave their keystrokes in one prompt.
	writeMu sync.Mutex
	// answeredMu guards answered. It is its own lock, not writeMu, so that
	// queueView can prune the map without waiting behind a slow write.
	answeredMu sync.Mutex
	// answered maps a session name to the episode a send last landed in. A
	// second send to the same episode is refused: the session has not
	// published a new state since the first, so a second send would pile up
	// in the prompt. Keys are not covered: a multi-question dialog keeps one
	// episode across its questions, and a key may do nothing at all.
	// A record lapses after remoteAnsweredHold (see answeredEpisode).
	answered map[string]remoteAnswered
	// projectDirs are launch.project_dirs, the roots the New picker lists
	// (webnewsession.go). They are a startup snapshot: a lobby restart picks
	// up changes to launch.project_dirs.
	projectDirs []string
	// claude is the `claude:` block, a startup snapshot like projectDirs: the
	// accounts the New picker offers and a launch may name.
	claude ClaudeConfig
	// launch starts a session (launchSession; swapped out by tests).
	// newWebRemote always sets it, so it is never nil.
	launch func(ctx context.Context, query, account string) (string, error)
	// launchMu serializes the remote's own launches (see handleNew).
	launchMu sync.Mutex
	// doneCommand is teardown.command when it is a slash command, else "":
	// what the page's /done button types (empty hides the button).
	doneCommand string
	// banner is conductor.banner, sent with every queue poll.
	banner string
	// sleepFn and wakeFn are the lobby's sleep and wake paths
	// (sleepremote.go), installed by setLobbyFns once the tea.Program
	// exists; nil until then, when the endpoints answer 503 nolobby.
	// lobbyMu guards both.
	lobbyMu sync.Mutex
	sleepFn func(name, reason string, edit bool) error
	wakeFn  func(name, note string, undefer bool) error
}

// remoteTokenError is why the remote's API is off. Error is the detail for
// the log (it can name the key file); Public is a path-free reason safe to
// send to a caller who has not authenticated.
type remoteTokenError struct {
	detail string
	public string
	// brief, if set, is public cut down for the lobby status line.
	brief string
}

func (e *remoteTokenError) Error() string  { return e.detail }
func (e *remoteTokenError) Public() string { return e.public }

// Brief is the status line's wording: brief, else public.
func (e *remoteTokenError) Brief() string {
	if e.brief != "" {
		return e.brief
	}
	return e.public
}

// remoteSetupFallback is the public reason for a tokenErr that is not a
// *remoteTokenError.
const remoteSetupFallback = "the remote is not set up; details go to the file named by ONDECK_TEARDOWN_LOG, if set"

// webRemoteToken reads the secret. When it is unset or too short to trust it
// returns "" and a *remoteTokenError saying why.
func webRemoteToken(cfg Config) (string, error) {
	tok := configValue(cfg.Summary.APIKeyFile, remoteTokenKey, legacyRemoteTokenKey)
	if tok == "" {
		missing := remoteTokenKey + " is not set (looked in the environment and the summary key file)"
		if cfg.Summary.APIKeyFile != "" {
			return "", &remoteTokenError{
				detail: fmt.Sprintf("web.control is on but %s was not found in the environment or in %s", remoteTokenKey, cfg.Summary.APIKeyFile),
				public: missing,
			}
		}
		return "", &remoteTokenError{
			detail: fmt.Sprintf("web.control is on but %s was not found in the environment", remoteTokenKey),
			public: missing,
		}
	}
	if err := remoteTokenTooShort(tok); err != nil {
		return "", err
	}
	return tok, nil
}

// remoteTokenTooShort is the length rule both remotes share: nil for a token
// of at least remoteTokenMinLen bytes, else a *remoteTokenError saying so.
func remoteTokenTooShort(tok string) *remoteTokenError {
	if len(tok) >= remoteTokenMinLen {
		return nil
	}
	return &remoteTokenError{
		detail: fmt.Sprintf("%s is %d bytes: use at least %d", remoteTokenKey, len(tok), remoteTokenMinLen),
		public: fmt.Sprintf("%s is too short (%d bytes; it needs at least %d)", remoteTokenKey, len(tok), remoteTokenMinLen),
	}
}

// remoteSetupReason is the path-free reason the setup 503 carries.
func remoteSetupReason(tokenErr error) string {
	var te *remoteTokenError
	if errors.As(tokenErr, &te) && te.Public() != "" {
		return te.Public()
	}
	return remoteSetupFallback
}

func newWebRemote(fleet *webFleet, cfg Config, token string, gen remoteSuggester) *webRemote {
	replies := defaultWebReplies
	if len(cfg.Web.Replies) > 0 {
		replies = nil
		for _, r := range cfg.Web.Replies {
			replies = append(replies, strings.TrimSpace(r))
		}
	}
	home, err := os.UserHomeDir()
	vim, parsed := claudeVimModeDetail(os.Getenv, home)
	assumed := !parsed
	vim = vimModeFrom(vim, parsed)
	if err != nil {
		teardownLogf("remote: UserHomeDir failed (%v); vim mode detected as %v", err, vim)
	}
	if assumed {
		where := "home dir unknown"
		if home != "" {
			where = "home dir " + home
		}
		if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
			where = "CLAUDE_CONFIG_DIR " + dir
		}
		teardownLogf("remote: no claude settings file parsed (looked in %s); assuming vim mode, so sends are refused unless the footer shows -- INSERT --", where)
	}
	return &webRemote{
		fleet:        fleet,
		secret:       &remoteSecret{tok: token},
		controlUsers: controlUserSet(cfg.Web.ControlUsers),
		accessHost:   cfg.Web.CloudflareAccess.Hostname,
		replies:      replies,
		tmux:         execRemoteTmux{},
		suggest:      newRemoteSuggestions(gen),
		vimMode:      vim,
		vimAssumed:   assumed,
		vimFresh: func() bool {
			v, a, _ := remoteExitVimMode()
			return v && !a
		},
		sleep:      time.Sleep,
		answered:   map[string]remoteAnswered{},
		transcript: webRemoteTranscript(),

		projectDirs: slices.Clone(cfg.Launch.ProjectDirs),
		claude:      cfg.Claude,
		launch:      launchSession,
		doneCommand: remoteDoneCommand(cfg.Teardown.Command),
		banner:      cfg.Conductor.Banner,
	}
}

// remoteDoneCommand is the wrap-up command the page's /done button sends:
// teardown.command trimmed, or "" when it is opted out or not a slash
// command.
func remoteDoneCommand(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if !strings.HasPrefix(cmd, "/") {
		return ""
	}
	return cmd
}

// vimNormalMsg is the vim_normal refusal text. When vim mode is only assumed
// (no claude settings file parsed), it says so, since every send would otherwise read
// as a NORMAL-mode refusal with no hint why.
func (r *webRemote) vimNormalMsg(msg string) string {
	if r.vimAssumed {
		return "the remote assumes vim mode because claude's settings couldn't be read or parsed; " + msg
	}
	return msg
}

// register adds the remote's routes to mux. tokenErr, when set, is why the
// API cannot run: the page still loads and shows it, so a missing secret
// reads as a setup step rather than a dead link. With tokenErr nil the
// reason is asked of r.secret on each request instead, so the API comes up
// by itself once a token that was slow to read arrives.
func (r *webRemote) register(mux *http.ServeMux, tokenErr error) {
	setupReason := ""
	if tokenErr != nil && len(r.controlUsers) > 0 {
		// Sign-in still works; only the bearer token is off.
		teardownLogf("remote: no token accepted, only sign-in by web.control_users: %v", tokenErr)
		tokenErr = nil
	}
	if tokenErr != nil {
		// The detail (which can name the key file) goes to the log only:
		// the 503 below reaches callers who have not authenticated, so it
		// carries the path-free reason instead.
		teardownLogf("remote: API disabled: %v", tokenErr)
		setupReason = remoteSetupReason(tokenErr)
	}
	mux.HandleFunc("GET /remote", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", webContentSecurityPolicy)
		w.Header().Set("X-Frame-Options", webFrameOptions)
		w.Header().Set("Referrer-Policy", "no-referrer")
		_, _ = w.Write(webRemoteHTML)
	})
	api := func(pattern string, h func(http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", webContentSecurityPolicy)
			w.Header().Set("X-Frame-Options", webFrameOptions)
			if reason := r.setupReason(tokenErr, setupReason); reason != "" {
				remoteError(w, http.StatusServiceUnavailable, "setup", reason)
				return
			}
			if status, code, msg := r.admit(req); status != 0 {
				remoteError(w, status, code, msg)
				return
			}
			if req.Method == http.MethodPost && !strings.HasPrefix(req.Header.Get("Content-Type"), "application/json") {
				remoteError(w, http.StatusUnsupportedMediaType, "type", "send JSON")
				return
			}
			h(w, req)
		})
	}
	api("GET /api/remote/queue", r.handleQueue)
	api("GET /api/remote/session", r.handleSession)
	api("POST /api/remote/send", r.handleSend)
	api("POST /api/remote/key", r.handleKey)
	api("POST /api/remote/defer", r.handleDefer)
	api("POST /api/remote/end", r.handleEnd)
	api("POST /api/remote/priority", r.handlePriority)
	api("POST /api/remote/forget", r.handleForget)
	api("POST /api/remote/restart", r.handleRestart)
	api("POST /api/remote/sleep", r.handleSleep)
	api("POST /api/remote/wake", r.handleWake)
	api("GET /api/remote/projects", r.handleProjects)
	api("POST /api/remote/new", r.handleNew)
}

// setupReason is why the API is off right now, or "" when it may run: the
// fixed reason register was given, else the secret's own problem, which
// sign-in by web.control_users makes moot.
func (r *webRemote) setupReason(tokenErr error, fixed string) string {
	if tokenErr != nil {
		return fixed
	}
	if len(r.controlUsers) > 0 {
		return ""
	}
	if p := r.secret.problem(); p != nil {
		return p.Public()
	}
	return ""
}

func (r *webRemote) authorized(req *http.Request) bool {
	got, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	tok := r.secret.token()
	if !ok || tok == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(tok)) == 1
}

// remoteErrorBody is every non-2xx answer: Code is what the page branches on
// ("draft", "dialog", "moved", ...), Message what it shows.
type remoteErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func remoteError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(remoteErrorBody{Code: code, Message: msg})
}

func remoteJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	body, err := json.Marshal(v)
	if err != nil {
		teardownLogf("remote: encoding %T failed: %v", v, err)
		remoteError(w, http.StatusInternalServerError, "encode", "encoding failed")
		return
	}
	_, _ = w.Write(body)
}

// remoteSession is one session as the remote sees it.
type remoteSession struct {
	Name       string `json:"name"`
	Color      string `json:"color,omitempty"`
	Emoji      string `json:"emoji,omitempty"`
	State      string `json:"state"`
	StateEmoji string `json:"state_emoji,omitempty"`
	Waiting    bool   `json:"waiting"`
	// Dialog: a question or permission prompt is open, so the answer is a
	// keypress (an option number), not a typed prompt.
	Dialog bool `json:"dialog"`
	// Blocked is set when the session sits on a dialog nothing may type
	// into (StateBlocked), and says which in blockedWhy's words ("on Claude
	// Code's account dialog"). Such a session is Waiting and not Dialog, so
	// without this the page would take it for an idle prompt and offer a
	// composer, quick replies and the wrap-up button, all of which the
	// lobby refuses with 409 "blocked" while the dialog is on the pane.
	Blocked string `json:"blocked,omitempty"`
	// Episode identifies this waiting spell (state + since). The page echoes
	// it on every send and answer key; Defer and the Esc/Interrupt button
	// carry none (see target), and a write against an episode the session has
	// moved past is refused: an answer meant for one question must never
	// land on the next. A send to a busy (non-waiting) session is allowed on
	// purpose, to queue a follow-up; its episode then guards that working
	// state the same way, and only one follow-up is accepted per working
	// episode.
	Episode     string `json:"episode"`
	Since       string `json:"since,omitempty"`
	Topic       string `json:"topic,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	Description string `json:"description,omitempty"`
	ContextPct  *int   `json:"context_pct,omitempty"`
	Model       string `json:"model,omitempty"`
	Deferred    bool   `json:"deferred"`
	DeferReason string `json:"defer_reason,omitempty"`
	// Sleeping and SleptAt (RFC 3339) as on the status page: a sleeping
	// session has no pane, so the page shows Wake, Undefer and Edit
	// blocker in place of the screen and composer.
	Sleeping bool   `json:"sleeping,omitempty"`
	SleptAt  string `json:"slept_at,omitempty"`
	Closing  string `json:"closing,omitempty"`
	// EndResult is the head's most recent published verdict on a remote end
	// request, keyed by that request's stamp (At): present only when the head
	// refused a request or an exit it committed aborted, so it need not answer
	// the latest request. The next request's write (handleEnd) clears it. The
	// page matches its At to the stamp POST /api/remote/end returned.
	EndResult *remoteEndResult `json:"end_result,omitempty"`
	// Queue is the 1-based place in the conduct queue, 0 when not queued.
	Queue int  `json:"queue"`
	Pane  bool `json:"pane"`
	// PR is the session's active pull request as "#N", PRURL its GitHub
	// link, PRState its state from the heads' shared cache ("open",
	// "draft", "merged", "closed"; omitted while unknown) and PRChecks its
	// checks ("pass", "pending", "fail") while it is open: what the status
	// page and the lobby row show.
	PR       string `json:"pr,omitempty"`
	PRURL    string `json:"pr_url,omitempty"`
	PRState  string `json:"pr_state,omitempty"`
	PRChecks string `json:"pr_checks,omitempty"`
	// Parent names the session that launched this one when the handoff link
	// holds (swArrangeFamilies validated it: parent live, created matches);
	// From names a launcher whose link did not hold (it ended, its name now
	// belongs to a different session, or the link was cut to break a
	// cycle). Children are the sessions linked under this one, in launch
	// order. The page re-nests within each list from Parent and Children
	// without re-deriving any link.
	Parent   string   `json:"parent,omitempty"`
	From     string   `json:"from,omitempty"`
	Children []string `json:"children,omitempty"`
	// Project is the session's project (swSession.Project), for the
	// sidebar's group-by-project view; "" when unknown.
	Project string `json:"project,omitempty"`
	// The row facts below are what the terminal's switchboard row draws.
	// SinceUnix is Since in unix seconds (0 when unset): the conductor's
	// episode key. Booting is a head that has not published yet. Badges
	// are the row's right-hand tags, in the terminal's order (swBadges):
	// each a text ("FIRST", "WAIT", "CONFIRM", "SLEEP", ...) and a kind
	// first|defer|close|sleep. Detail is the second line's parts, from
	// swDetailParts.
	Priority     bool               `json:"priority"`
	Account      string             `json:"account,omitempty"`
	AccountLabel string             `json:"account_label,omitempty"`
	Stay         bool               `json:"stay"`
	Booting      bool               `json:"booting"`
	SinceUnix    int64              `json:"since_unix"`
	Depth        int                `json:"depth"`
	TreePrefix   string             `json:"tree_prefix"`
	DetailPrefix string             `json:"detail_prefix"`
	FamilyGroup  int                `json:"family_group"`
	FamilyColor  string             `json:"family_color"`
	Badges       []remoteBadge      `json:"badges"`
	Detail       []remoteDetailPart `json:"detail"`
}

// remoteDetailPart is one segment of a row's detail line (swDetailPart).
type remoteDetailPart struct {
	T string `json:"t"`
	K string `json:"k"`
}

// remoteBadge is one tag of a row's right-hand badge run: its label and kind
// (first|defer|close|sleep).
type remoteBadge struct {
	T string `json:"t"`
	K string `json:"k"`
}

// swBadges are the tags a session's row wears on the right, in the order the
// terminal draws them: FIRST for a prioritized session, then its group's
// badge (closing, else deferred/sleeping). Never nil.
func swBadges(sess swSession) []remoteBadge {
	out := []remoteBadge{}
	if sess.Priority {
		out = append(out, remoteBadge{"FIRST", "first"})
	}
	switch swGroupOf(sess) {
	case swGroupClosing:
		label, _ := swCloseBadgeLabel(sess.Closing, sess.State)
		out = append(out, remoteBadge{label, "close"})
	case swGroupDeferred:
		label, kind := swDeferBadgeLabel(sess)
		out = append(out, remoteBadge{label, kind})
	}
	return out
}

// rowAccount is the account the terminal's row shows (swModel.rowAccount):
// the resolved account in multi mode, "" in single mode.
func (r *webRemote) rowAccount(raw string) string {
	if !r.claude.Multi() {
		return ""
	}
	return r.claude.SessionAccount(raw)
}

// rowAccountLabel is the display label of an account rowAccount returned: ""
// when there is no account, or the label is the name (the page falls back to
// the name).
func (r *webRemote) rowAccountLabel(acct string) string {
	if acct == "" {
		return ""
	}
	if l := r.claude.Label(acct); l != acct {
		return l
	}
	return ""
}

// remoteChildren maps each parent to its linked children, in the arranged
// fleet's order (swArrangeFamilies emits a family's children in launch
// order).
func remoteChildren(all []swSession) map[string][]string {
	kids := map[string][]string{}
	for _, s := range all {
		if s.ParentLink != "" {
			kids[s.ParentLink] = append(kids[s.ParentLink], s.Name)
		}
	}
	return kids
}

// remoteDialog reports a published state whose screen is a picker.
func remoteDialog(state string) bool {
	return state == "Asking" || state == "Tool:AskUserQuestion" || state == "Awaiting"
}

// webRemoteEpisode is the opaque episode id for s.
func webRemoteEpisode(s swSession) string {
	return s.State + "@" + s.Since.UTC().Format(time.RFC3339Nano)
}

func toRemoteSession(s swSession, queue int) remoteSession {
	rs := remoteSession{
		Name:        s.Name,
		Emoji:       s.Emoji,
		State:       webStateWord(s.State),
		Waiting:     isWaiting(s.State),
		Dialog:      remoteDialog(s.State),
		Episode:     webRemoteEpisode(s),
		Since:       webTime(s.Since),
		Topic:       s.Topic,
		Summary:     s.Summary,
		Prompt:      s.Prompt,
		Description: s.Description,
		Model:       webModelName(s.Model),
		Deferred:    s.Deferred,
		Closing:     s.Closing,
		Queue:       queue,
		Pane:        s.ClaudePane != "",
		PR:          swPRText(s),
		PRURL:       prURL(s.PRRepo, s.PRNumber),
		PRState:     prStateWord(s.PRStatus, s.PRStatusKnown && s.PRNumber > 0),
		Parent:      s.ParentLink,
		From:        s.From,
		Project:     s.Project,

		Priority:     s.Priority,
		Stay:         s.Stay,
		Booting:      s.State == "Starting",
		Depth:        s.Depth,
		TreePrefix:   s.TreePrefix,
		DetailPrefix: s.DetailPrefix,
		FamilyGroup:  int(s.FamilyGroup),
	}
	if !s.Since.IsZero() {
		rs.SinceUnix = s.Since.Unix()
	}
	if isHex6(s.FamilyColor) {
		rs.FamilyColor = "#" + s.FamilyColor
	}
	rs.Badges = swBadges(s)
	rs.Detail = []remoteDetailPart{}
	for _, p := range swDetailParts(s, false) {
		rs.Detail = append(rs.Detail, remoteDetailPart{p.Text, p.Kind})
	}
	if swPRChecks(s) != "" {
		rs.PRChecks = s.PRStatus.Checks
	}
	if reason, blocked := publishedBlocked(s.State); blocked {
		rs.Blocked = blockedWhy(reason)
	}
	if isHex6(s.Color) {
		rs.Color = "#" + s.Color
	}
	if k, ok := publishedStateKind(s.State); ok {
		rs.StateEmoji = strings.TrimSpace(stateEmoji(k))
	}
	if s.Context >= 0 {
		pct := s.Context
		rs.ContextPct = &pct
	}
	if s.Deferred {
		rs.DeferReason = sanitizeDeferReason(s.DeferReason)
	}
	if at, verdict, reason, ok := parseEndResult(s.EndResult); ok {
		rs.EndResult = &remoteEndResult{At: at, Verdict: verdict, Reason: reason}
		forgetBadEndResult(s.Name)
	} else if s.EndResult != "" {
		if firstBadEndResult(s.Name, s.EndResult) {
			warnLogf("remote: %s has an unreadable end result %q; not shown", s.Name, s.EndResult)
		}
	} else {
		forgetBadEndResult(s.Name)
	}
	if s.Sleeping {
		rs.Sleeping, rs.SleptAt, rs.State = true, webSleptAt(s.SleptAt), "asleep"
	}
	return rs
}

// badEndResults holds, per session name, the last malformed end result
// written to the warning log (warnLogf), so a value the lobby lists on every
// poll is logged once. Keeping
// only the last value per session bounds it by the sessions that have had
// one, and a readable or empty result clears the session's entry.
var badEndResults sync.Map

// firstBadEndResult records raw as name's malformed end result and reports
// whether it differs from the one last recorded (so it should be logged).
func firstBadEndResult(name, raw string) bool {
	prev, loaded := badEndResults.Swap(name, raw)
	return !loaded || prev != raw
}

// forgetBadEndResult drops name's entry, if any. The Load first keeps the
// common case (no entry) off the map's lock.
func forgetBadEndResult(name string) {
	if _, ok := badEndResults.Load(name); ok {
		badEndResults.Delete(name)
	}
}

// remoteQueueView is GET /api/remote/queue: every session, the conduct queue
// as names in order, and the canned replies.
type remoteQueueView struct {
	Sessions []remoteSession `json:"sessions"`
	// Headless names tmux sessions left out of Sessions because they have no
	// head pane (lost, or never had one) or their listing row was unreadable;
	// either way only sessions that still have a pane (see
	// swSnapshot.Headless).
	// The page checks it before calling a pending end's vanished session
	// ended.
	Headless []string `json:"headless,omitempty"`
	Queue    []string `json:"queue"`
	Replies  []string `json:"replies"`
	Suggest  bool     `json:"suggest"`
	// Banner is conductor.banner: scoreboard, train or none. The page's own
	// conductor shows the arrival card it names.
	Banner string `json:"banner"`
	// DoneCommand is the session wrap-up command the page's /done button
	// sends (teardown.command); empty hides the button.
	DoneCommand string `json:"done_command,omitempty"`
	// Budget and Accounts are the header's meters, the same facts and shape
	// as GET /api/fleet: the default account's budget, and with several
	// accounts a row per account.
	Budget   *webBudget       `json:"budget,omitempty"`
	Accounts []webAccountView `json:"accounts,omitempty"`
}

// conductQueue is the lobby's own order (waitingQueue) with no snoozes: the
// phone keeps its own skips, since walking away from a session on the phone
// is not walking away from it at the desk.
func conductQueue(sessions []swSession) []swSession {
	return swSnapshot{Sessions: sessions}.waitingQueue(nil, time.Now())
}

func (r *webRemote) queueView() remoteQueueView {
	all := r.fleet.rawSessions()
	q := conductQueue(all)
	pos := map[string]int{}
	v := remoteQueueView{Sessions: []remoteSession{}, Queue: []string{}, Replies: r.replies, Suggest: r.suggest.enabled(), Banner: r.banner, DoneCommand: r.doneCommand}
	v.Budget, v.Accounts = r.fleet.budgetView()
	v.Headless = r.fleet.headless()
	for i, s := range q {
		pos[s.Name] = i + 1
		v.Queue = append(v.Queue, s.Name)
	}
	names := map[string]bool{}
	kids := remoteChildren(all)
	for _, s := range all {
		names[s.Name] = true
		rs := toRemoteSession(s, pos[s.Name])
		rs.Account = r.rowAccount(s.Account)
		rs.AccountLabel = r.rowAccountLabel(rs.Account)
		rs.Children = kids[s.Name]
		v.Sessions = append(v.Sessions, rs)
	}
	r.suggest.prune(names)
	r.pruneAnswered(names)
	return v
}

func (r *webRemote) handleQueue(w http.ResponseWriter, _ *http.Request) {
	remoteJSON(w, r.queueView())
}

func (r *webRemote) lookup(name string) (swSession, bool) {
	for _, s := range r.fleet.rawSessions() {
		if s.Name == name {
			return s, true
		}
	}
	return swSession{}, false
}

// remoteSessionView is GET /api/remote/session?name=: the session, the
// bottom of its claude pane, whether its prompt is empty, and the summary
// model's suggestions for the current episode.
type remoteSessionView struct {
	Session remoteSession `json:"session"`
	Screen  string        `json:"screen"`
	// ScreenColor is Screen's lines as captured, SGR escapes kept, so the
	// page can draw the pane in its own colors. Same line count as Screen.
	ScreenColor string             `json:"screen_color,omitempty"`
	PromptEmpty bool               `json:"prompt_empty"`
	Suggestions remoteSuggestState `json:"suggestions"`
	// ScreenError says why Screen is empty when the pane could not be read.
	ScreenError string `json:"screen_error,omitempty"`
	// Focus is what the session is asking, for the top of the page.
	Focus *remoteFocus `json:"focus,omitempty"`
	// Context is what happened since the last prompt, built from the
	// transcript. Absent when there is nothing to show.
	Context *remoteContextView `json:"context,omitempty"`
}

// remoteFocus is what the session wants from you, read so the page can lead
// with it instead of making you dig through the screen: an open dialog's
// question and numbered choices, or else Claude's last message.
type remoteFocus struct {
	Kind string `json:"kind"` // ask | permit | plan | dialog | message
	Text string `json:"text"`
	// Header is an ask dialog's tab line, arrows trimmed: the questions of a
	// multi-question (or multi-select) dialog and which are answered.
	Header  string           `json:"header,omitempty"`
	Options []remoteFocusRow `json:"options,omitempty"`
}

type remoteFocusRow struct {
	N     int    `json:"n"`
	Label string `json:"label"`
	Desc  string `json:"desc,omitempty"`
	// Free marks a row that means typing ("Type something", "Chat about
	// this"): the page shows no button for it.
	Free bool `json:"free,omitempty"`
}

// remoteFocusRunes caps Focus.Text; the screen below has the rest.
const remoteFocusRunes = 700

// buildRemoteFocus reads plain (escape-free) screen text for a dialog; for a
// dialog it can't read (dialogUnknown) it shows the dialog's text block
// (dialogBlockText); otherwise it falls back to lastText, the transcript's
// last assistant message. Nil when there is none of these.
func buildRemoteFocus(plain, lastText string) *remoteFocus {
	dlg := parsePaneDialog(plain)
	if dlg.Kind != dialogNone {
		f := &remoteFocus{
			Text:   headRunes(strings.TrimSpace(dlg.Prompt), remoteFocusRunes),
			Header: strings.TrimSpace(strings.Trim(dlg.Header, "←→ ")),
		}
		switch dlg.Kind {
		case dialogAsk, dialogAskComplex:
			f.Kind = "ask"
		case dialogPermit:
			f.Kind = "permit"
		case dialogPlan:
			f.Kind = "plan"
		default:
			f.Kind = "dialog"
		}
		for _, row := range dlg.Rows {
			f.Options = append(f.Options, remoteFocusRow{N: row.N, Label: row.Label, Desc: row.Desc, Free: row.FreeText})
		}
		if f.Text != "" || len(f.Options) > 0 {
			return f
		}
	}
	if dlg.Kind == dialogUnknown {
		// A dialog whose layout isn't recognised still shows what it asks:
		// its text block, so you don't have to dig through the screen. No
		// options: keys stay the bare digits.
		if t := dialogBlockText(plain); t != "" {
			// Head, not tail: the title and question sit at the top.
			return &remoteFocus{Kind: "dialog", Text: headRunes(t, remoteFocusRunes)}
		}
	}
	if t := strings.TrimSpace(lastText); t != "" {
		return &remoteFocus{Kind: "message", Text: tailRunes(t, remoteFocusRunes)}
	}
	return nil
}

// dialogBlockText is the block of a plain capture ending at its last
// non-blank line (the dialog footer) and reaching up to the nearest rule
// line with at least three non-blank lines below it, always capped at
// dialogBlockLines lines (blank ones count, skipped rules don't): with no
// such rule in reach, that is the last dialogBlockLines lines, which can
// include scrollback. Rules inside the block are dropped. "" when the
// capture is blank.
func dialogBlockText(plain string) string {
	lines := strings.Split(plain, "\n")
	end := len(lines) - 1
	for end >= 0 && strings.TrimSpace(lines[end]) == "" {
		end--
	}
	var rev []string
	nonBlank := 0
	for i := end; i >= 0 && len(rev) < dialogBlockLines; i-- {
		l := strings.TrimRight(lines[i], " \t\r")
		if isRuleLine(l) {
			if nonBlank >= 3 {
				break
			}
			continue
		}
		if strings.TrimSpace(l) != "" {
			nonBlank++
		}
		rev = append(rev, l)
	}
	out := make([]string, 0, len(rev))
	for i := len(rev) - 1; i >= 0; i-- {
		out = append(out, rev[i])
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// dialogBlockLines caps dialogBlockText.
const dialogBlockLines = 30

// remoteTranscriptView is everything the session view takes from a pane's
// transcript in one read.
type remoteTranscriptView struct {
	LastText string // newest main-chain assistant text, "" if none
	Context  remoteContextView
}

// webRemoteTranscriptEvents is how far back the web remote reads the
// transcript. Deeper than the glasses remote's remoteTranscriptEvents: the
// context excerpt anchors on the newest real prompt, and long tool-heavy
// turns often put it more than 200 events back.
const webRemoteTranscriptEvents = 800

// readRemoteTranscriptN reads the transcript at path once, seeded from its
// end, keeping its last n events. remoteTranscriptTails gives the same view
// without re-reading the file on every change.
func readRemoteTranscriptN(path string, n int) remoteTranscriptView {
	r := newEventReader(path)
	r.SeedFromEnd(n)
	events, err := r.Seeded()
	if err != nil {
		return remoteTranscriptView{}
	}
	return remoteViewOf(events)
}

// remoteViewOf is the session view of a transcript's last events.
func remoteViewOf(events []Event) remoteTranscriptView {
	v := remoteTranscriptView{Context: remoteContext(events)}
	for i := len(events) - 1; i >= 0; i-- {
		if mainChainText(events[i]) {
			v.LastText = events[i].UserText
			break
		}
	}
	return v
}

// remoteTranscriptTails keeps a reader per transcript the web remote shows, so
// a page polling a busy session costs a read of what was appended, not of the
// whole file (which runs to hundreds of megabytes). The view is what
// readRemoteTranscriptN gives over the same file.
//
//   - A transcript that shrank, or a different file now at the path, is read
//     again from the start.
//   - One nobody has asked about for remoteTailIdle is let go, as is one that
//     is gone, and at most remoteTailMax are held: the least recently used
//     goes first.
type remoteTranscriptTails struct {
	n   int // events kept per transcript
	now func() time.Time

	mu    sync.Mutex
	m     map[string]*remoteTail
	seeds int // full reads, for tests
}

type remoteTail struct {
	mu     sync.Mutex
	r      *EventReader
	fi     os.FileInfo
	events []Event
	used   time.Time // under remoteTranscriptTails.mu
}

const (
	remoteTailIdle = 10 * time.Minute
	remoteTailMax  = 16
)

func newRemoteTranscriptTails(n int) *remoteTranscriptTails {
	return &remoteTranscriptTails{n: n, now: time.Now, m: map[string]*remoteTail{}}
}

func (t *remoteTranscriptTails) view(path string) remoteTranscriptView {
	fi, err := os.Stat(path)
	now := t.now()
	t.mu.Lock()
	t.evictLocked(now)
	if err != nil {
		delete(t.m, path)
		t.mu.Unlock()
		return remoteTranscriptView{}
	}
	e, ok := t.m[path]
	if !ok {
		e = &remoteTail{}
		t.m[path] = e
		t.capLocked(path)
	}
	e.used = now
	t.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	fresh := e.r == nil || !os.SameFile(e.fi, fi) || fi.Size() < e.r.offset
	if !fresh {
		more, err := e.r.Tail()
		if err != nil {
			fresh = true
		} else if len(more) > 0 {
			e.events = append(e.events, more...)
			if len(e.events) > 2*t.n {
				e.events = slices.Clone(e.events[len(e.events)-t.n:])
			}
		}
	}
	if fresh {
		r := newEventReader(path)
		r.SeedFromEnd(t.n)
		events, err := r.Seeded()
		t.mu.Lock()
		t.seeds++
		t.mu.Unlock()
		if err != nil {
			e.r, e.events = nil, nil
			return remoteTranscriptView{}
		}
		e.r, e.events = r, events
	}
	e.fi = fi
	events := e.events
	if len(events) > t.n {
		events = events[len(events)-t.n:]
	}
	return remoteViewOf(events)
}

// evictLocked lets go of the transcripts nobody asked about lately.
func (t *remoteTranscriptTails) evictLocked(now time.Time) {
	for p, e := range t.m {
		if now.Sub(e.used) >= remoteTailIdle {
			delete(t.m, p)
		}
	}
}

// capLocked drops the least recently used transcripts other than keep while
// more than remoteTailMax are held.
func (t *remoteTranscriptTails) capLocked(keep string) {
	for len(t.m) > remoteTailMax {
		oldest, at := "", time.Time{}
		for p, e := range t.m {
			if p != keep && (oldest == "" || e.used.Before(at)) {
				oldest, at = p, e.used
			}
		}
		delete(t.m, oldest)
	}
}

func (t *remoteTranscriptTails) holds(path string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.m[path]
	return ok
}

func (t *remoteTranscriptTails) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.m)
}

// remoteTranscriptCache keeps the view per transcript, keyed by the file's
// size and mtime: a poll of an unchanged transcript costs one os.Stat.
type remoteTranscriptCache struct {
	mu   sync.Mutex
	m    map[string]remoteTranscriptEntry
	read func(path string) remoteTranscriptView
}

type remoteTranscriptEntry struct {
	size int64
	mod  time.Time
	view remoteTranscriptView
}

func (c *remoteTranscriptCache) get(path string) remoteTranscriptView {
	fi, err := os.Stat(path)
	if err != nil {
		return remoteTranscriptView{}
	}
	c.mu.Lock()
	e, ok := c.m[path]
	c.mu.Unlock()
	if ok && e.size == fi.Size() && e.mod.Equal(fi.ModTime()) {
		return e.view
	}
	view := c.read(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= remoteTextCacheMax {
		c.m = map[string]remoteTranscriptEntry{}
	}
	c.m[path] = remoteTranscriptEntry{size: fi.Size(), mod: fi.ModTime(), view: view}
	return view
}

// webRemoteTranscript finds a pane's transcript the way the glasses remote
// does and reads it, cached on the file's size and mtime, and tailed when it
// grows.
func webRemoteTranscript() func(pane string) remoteTranscriptView {
	cache := &remoteTranscriptCache{read: newRemoteTranscriptTails(webRemoteTranscriptEvents).view}
	return func(pane string) remoteTranscriptView {
		path, ok := remoteTranscriptPath(paneMapDir(), claudeProjectsPath(), pane)
		if !ok {
			return remoteTranscriptView{}
		}
		return cache.get(path)
	}
}

func (r *webRemote) handleSession(w http.ResponseWriter, req *http.Request) {
	name := req.URL.Query().Get("name")
	// preview=1 is the switchboard's preview box: the screen only, as the
	// terminal's preview captures it. It never starts the summary model's
	// drafting (or the next stop's prefetch), which a preview of every row
	// the cursor passes would otherwise bill for, and it skips the
	// transcript read the box does not show.
	preview := req.URL.Query().Get("preview") == "1"
	// One snapshot for the session, its queue position and its children.
	all := r.fleet.rawSessions()
	i := slices.IndexFunc(all, func(x swSession) bool { return x.Name == name })
	if i < 0 {
		remoteError(w, http.StatusNotFound, "gone", "no session named "+strconv.Quote(name))
		return
	}
	s := all[i]
	queue := conductQueue(all)
	pos := 0
	for i, q := range queue {
		if q.Name == s.Name {
			pos = i + 1
		}
	}
	v := remoteSessionView{Session: toRemoteSession(s, pos)}
	v.Session.Account = r.rowAccount(s.Account)
	v.Session.AccountLabel = r.rowAccountLabel(v.Session.Account)
	v.Session.Children = remoteChildren(all)[s.Name]
	if s.Sleeping {
		// No pane to capture, no transcript to read and nothing to draft
		// for: the page shows the record's facts and the wake buttons.
		v.Suggestions = remoteSuggestState{Status: suggestStatusOff}
		remoteJSON(w, v)
		return
	}
	captured := false
	question := "" // dialogQuestion of the captured screen
	if s.ClaudePane != "" {
		var tv remoteTranscriptView
		if r.transcript != nil && !preview {
			tv = r.transcript(s.ClaudePane)
			if len(tv.Context.Items) > 0 {
				v.Context = &tv.Context
			}
		}
		raw, err := r.tmux.capture(s.ClaudePane, true, remoteScreenLines)
		if err != nil {
			v.ScreenError = "can't read the screen: " + err.Error()
			teardownLogf("remote: capture %s (%s): %v", s.Name, s.ClaudePane, err)
		} else {
			captured = true
			var full string
			full, v.Screen, v.PromptEmpty = remoteScreenFrom(raw, r.vimMode)
			v.ScreenColor = remoteScreenColor(raw, v.Screen)
			v.Focus = buildRemoteFocus(full, tv.LastText)
			question = dialogQuestion(full)
		}
	}
	// suggestWaiting, not isWaiting: a Blocked session is never drafted for,
	// so one with no pane or no screen is "off" like any other blocked one,
	// not an error about replies that were never coming. The next stop's
	// prefetch (below) is not this session's drafting, so it keeps isWaiting.
	waiting := suggestWaiting(s.State)
	switch {
	case preview:
		v.Suggestions = remoteSuggestState{Status: suggestStatusOff}
	case waiting && s.ClaudePane == "":
		// Nothing to read, so nothing will ever be drafted: get would say
		// pending forever.
		v.Suggestions = remoteSuggestState{Status: suggestStatusError, Error: suggestErrNoPane}
	case waiting && !captured:
		v.Suggestions = remoteSuggestState{Status: suggestStatusError, Error: suggestErrNoScreen}
	default:
		if waiting {
			// Drafted from the unfiltered fleet on purpose: hide_private_orgs
			// screens still go to the summary model, because the remote is
			// token-gated and shows those sessions anyway.
			r.suggest.ensureScreen(s, r.replies, v.Screen, question)
		}
		if isWaiting(s.State) {
			// Conduction is a walk down the queue, so draft the next stop's
			// replies while this one is being read.
			if next, ok := remoteNextInQueue(queue, s.Name); ok {
				r.prefetch(next)
			}
		}
		v.Suggestions = r.suggest.get(s)
	}
	remoteJSON(w, v)
}

// prefetch drafts next's replies ahead of time. The capture happens here,
// before ensureScreen, so a screen that can't be read is skipped (and its
// error logged) instead of being drafted from as an empty capture; the
// session's own visit retries it. Stops already drafted cost nothing.
func (r *webRemote) prefetch(next swSession) {
	if !r.suggest.needsCall(next) {
		return
	}
	// Captured and trimmed exactly as handleSession does, so both paths
	// draft from (and sign, see screenSig) the same text: a failed prefetch
	// must not look like a changed screen the moment the session is opened.
	raw, err := r.tmux.capture(next.ClaudePane, true, remoteScreenLines)
	if err != nil {
		teardownLogf("remote: prefetch capture %s (%s): %v", next.Name, next.ClaudePane, err)
		return
	}
	full, screen, _ := remoteScreenFrom(raw, r.vimMode)
	r.suggest.ensureScreen(next, r.replies, screen, dialogQuestion(full))
}

// dialogQuestion is the question an open dialog on plain screen text asks,
// exactly as buildRemoteFocus puts it in the page's focus text; "" when no
// recognised dialog is open. Suggestions record it (the question they were
// drafted for) and keyOfferMismatch compares against it, so all three agree.
// An unrecognised dialog has no question: its focus text is the whole dialog
// block, cursor marker and typed text included, so every arrow or keystroke
// would read as a new question (a billed redraft each, and a digit tapped
// after an arrow refused as "moved").
func dialogQuestion(plain string) string {
	if k := parsePaneDialog(plain).Kind; k == dialogNone || k == dialogUnknown {
		return ""
	}
	if f := buildRemoteFocus(plain, ""); f != nil {
		return f.Text
	}
	return ""
}

// keyOfferMismatch reports why the dialog on plain screen text no longer
// offers label at row n under question; "" means it still does. The
// question is compared as dialogQuestion reads it (the page's focus text, or
// the question a suggestion was drafted for). A nil question skips the
// question check. An empty one passes only while the screen has a dialog
// with no readable question: an unrecognised dialog, or rarely a
// recognised one with an empty prompt (dialogQuestion returns "" for
// both). Once a recognised question has replaced it, the question
// comparison refuses the digit; once no dialog is on screen, it is
// refused too, as it would be typed into the prompt. An empty label skips the row check (a bare key, or a
// suggestion chip over a dialog whose rows weren't read). Questions of one
// dialog often share labels (Yes/No on every tab), so the label alone
// can't tell them apart. A free-text row is refused: pressing it opens
// typing, which no key from the page can finish.
func keyOfferMismatch(plain string, n int, label string, question *string) string {
	dlg := parsePaneDialog(plain)
	if question != nil {
		if now := dialogQuestion(plain); now != *question {
			return fmt.Sprintf("question is now %q (dialog kind %v)", now, dlg.Kind)
		}
		if *question == "" && dlg.Kind == dialogNone {
			return "the dialog is gone (no dialog on screen)"
		}
	}
	if label == "" {
		return ""
	}
	for _, row := range dlg.Rows {
		if row.N == n {
			if row.Label != label {
				return fmt.Sprintf("row %d is now %q", n, row.Label)
			}
			if row.FreeText {
				return fmt.Sprintf("row %d is free text", n)
			}
			return ""
		}
	}
	return fmt.Sprintf("no row %d (dialog kind %v, %d rows)", n, dlg.Kind, len(dlg.Rows))
}

// expectedQuestion renders a key request's question for the log: quoted,
// or "(none)" when the page sent none.
func expectedQuestion(q *string) string {
	if q == nil {
		return "(none)"
	}
	return strconv.Quote(*q)
}

// remoteScreenFrom turns a capture taken with escapes into the plain screen
// (full, which buildRemoteFocus reads) and the screen the page shows and the
// summary model drafts from (shown: full with an empty input box trimmed
// off). handleSession and prefetch both go through it, so they draft from
// and sign (screenSig) the same text.
func remoteScreenFrom(raw string, vim bool) (full, shown string, empty bool) {
	empty = promptEmpty(raw, vim)
	full = remoteScreenText(raw, remoteScreenLines)
	shown = full
	if empty {
		shown = remoteTrimPromptBox(full)
	}
	return full, shown, empty
}

// remoteNextInQueue is the queued session after name (the head of the queue
// when name is not in it), skipping sessions with no claude pane.
func remoteNextInQueue(queue []swSession, name string) (swSession, bool) {
	start := 0
	for i, q := range queue {
		if q.Name == name {
			start = i + 1
			break
		}
	}
	for _, q := range queue[start:] {
		if q.Name != name && q.ClaudePane != "" {
			return q, true
		}
	}
	return swSession{}, false
}

// remoteScreenColor is the lines of the raw capture that shown (remoteScreenFrom's
// plain screen) was made from, with escapes kept. remoteScreenText keeps lines
// one for one, and remoteTrimPromptBox only cuts from the bottom, so shown's
// line count picks them.
func remoteScreenColor(raw, shown string) string {
	if shown == "" {
		return ""
	}
	lines := previewTail(raw, remoteScreenLines)
	if n := strings.Count(shown, "\n") + 1; n < len(lines) {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// remoteScreenText drops a capture's trailing blank lines, keeps the last n,
// and strips escapes and trailing spaces from each.
func remoteScreenText(raw string, n int) string {
	lines := previewTail(raw, n)
	for i, l := range lines {
		lines[i] = strings.TrimRight(ansi.Strip(l), " ")
	}
	return strings.Join(lines, "\n")
}

// remoteTrimPromptBox cuts an EMPTY input box (and the footer under it) off
// the bottom of a screen: on a phone those rows are noise, and the page has
// its own input. Only called when promptEmpty has already recognised the
// box, so the second-to-last rule is its top edge.
func remoteTrimPromptBox(screen string) string {
	lines := strings.Split(screen, "\n")
	rules := 0
	for i := len(lines) - 1; i >= 0; i-- {
		if !isRuleLine(lines[i]) {
			continue
		}
		if rules++; rules == 2 {
			return strings.TrimRight(strings.Join(lines[:i], "\n"), "\n ")
		}
	}
	return screen
}

type remoteSendReq struct {
	Name    string `json:"name"`
	Episode string `json:"episode"`
	Text    string `json:"text"`
	// Replace sends C-u first instead of refusing to type over a draft. C-u
	// clears the current input line, so a multi-line draft may not be fully
	// cleared. When Escape dismissed a dialog first, Replace is not honoured
	// in the same request: the server answers dismissed_draft, and the page
	// re-reads the session's new episode, asks the user, and only then
	// re-sends with replace and without escape.
	Replace bool `json:"replace"`
	// Escape dismisses an open dialog first, so the text goes in as a
	// normal prompt instead. If the prompt behind the dialog holds a draft,
	// the answer is dismissed_draft (see Replace).
	Escape bool `json:"escape"`
}

type remoteKeyReq struct {
	Name    string `json:"name"`
	Episode string `json:"episode"`
	Key     string `json:"key"`
	// Label, when set with a digit, is the option the page showed for that
	// digit. A multi-question dialog keeps one episode across its
	// questions, so the episode alone can't tell question 1's "2. Large"
	// from question 2's "2. Square": the lobby re-reads the dialog and
	// refuses the key when row Key no longer says Label (see keyOfferMismatch).
	Label string `json:"label,omitempty"`
	// Question, with a digit, is the question the key answers: the one the
	// page showed above its option, or the one a suggestion chip was drafted
	// for. Questions of one dialog often share labels, so the lobby also
	// refuses the key when the dialog's question (dialogQuestion) differs.
	// It is checked even without Label (a bare key over unread rows).
	//   - nil (absent): no offer. Old pages and API clients send none, and
	//     neither does a page whose focus shows no readable question: no
	//     dialog in view, or a recognised dialog with no prompt text. The
	//     question is not checked, though every digit is still refused for
	//     a Blocked session, a blank or unreadable pane and the account
	//     dialog.
	//   - "": the screen had a dialog with no readable question (an
	//     unrecognised dialog, or rarely a recognised one with an empty
	//     prompt; dialogQuestion returns "" for both). The digit passes
	//     only while such a dialog is still on screen; once a recognised
	//     question has replaced it or no dialog is on screen, it is
	//     refused.
	//   - text: that exact question; refused when the dialog's differs.
	Question *string `json:"question,omitempty"`
}

type remoteDeferReq struct {
	Name   string `json:"name"`
	On     bool   `json:"on"`
	Reason string `json:"reason"`
}

type remoteEndReq struct {
	Name  string `json:"name"`
	Force bool   `json:"force"`
}

// remoteEndOK is POST /api/remote/end's success: At is the request's
// unix-nanos stamp as a string (a JSON number would lose precision in the
// page), matched against the session's EndResult.At. OK is always true (a
// failure answers with an error status instead); it is kept so the success
// has the same shape as remoteOK's.
type remoteEndOK struct {
	OK bool   `json:"ok"`
	At string `json:"at"`
}

// remoteEndResult is the head's published verdict on a remote end request it
// did not carry through (endResultOption): At is the request's stamp,
// Verdict "refused" or "failed", Reason a few words.
type remoteEndResult struct {
	At      string     `json:"at"`
	Verdict endVerdict `json:"verdict"`
	Reason  string     `json:"reason"`
}

type remoteOK struct {
	OK bool `json:"ok"`
}

func decodeRemote(w http.ResponseWriter, req *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, webRemoteBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		remoteError(w, http.StatusBadRequest, "body", "bad request body: "+err.Error())
		return false
	}
	return true
}

// target resolves the session a write is aimed at and checks it is still in
// the episode the page saw. An empty episode skips the check. handleSend
// always requires one; handleKey allows an empty one only for the Escape key.
// Esc/Interrupt sends none on purpose: the user wants the session stopped or
// the dialog closed, whichever it is now. A stale Esc can therefore interrupt
// a turn that started after the page last polled.
//
// When send is set (handleSend only), the write is also refused if an
// earlier send already landed in this same episode (see webRemote.answered).
// Keys rely on the plain episode check alone. The caller holds writeMu.
func (r *webRemote) target(w http.ResponseWriter, name, episode string, send bool) (swSession, bool) {
	s, ok := r.lookup(name)
	if !ok {
		r.forgetAnswered(name)
		remoteError(w, http.StatusNotFound, "gone", "no session named "+strconv.Quote(name))
		return s, false
	}
	// A sleeper has no pane: say what it is rather than "no claude pane".
	if s.Sleeping {
		remoteAsleep(w, name)
		return s, false
	}
	if s.ClaudePane == "" {
		remoteError(w, http.StatusConflict, "nopane", name+" has no claude pane")
		return s, false
	}
	if episode != "" && episode != webRemoteEpisode(s) {
		remoteError(w, http.StatusConflict, "moved", name+" has moved on since you looked: now "+webStateWord(s.State))
		return s, false
	}
	if send && episode != "" && r.answeredEpisode(name) == episode {
		remoteError(w, http.StatusConflict, "moved", "already answered; waiting for the session to move on")
		return s, false
	}
	return s, true
}

// answeredEpisode is the episode a send last landed in for name, or "".
func (r *webRemote) answeredEpisode(name string) string {
	r.answeredMu.Lock()
	defer r.answeredMu.Unlock()
	a, ok := r.answered[name]
	if !ok || time.Since(a.at) >= remoteAnsweredHold {
		return ""
	}
	return a.episode
}

// remoteAnswered is one answered record: the episode and when the send landed.
type remoteAnswered struct {
	episode string
	at      time.Time
}

// remoteAnsweredHold is how long a send's episode stays "answered". A send
// that never moves the session on (a local slash command such as /color
// writes no turn, so the published state and its since stay put) must not
// lock the session out of a second send for good. The page applies the same
// hold to its conduction (ANSWERED_HOLD_MS).
const remoteAnsweredHold = 45 * time.Second

// markAnswered records that a send landed in name's episode.
func (r *webRemote) markAnswered(name, episode string) {
	r.answeredMu.Lock()
	defer r.answeredMu.Unlock()
	if r.answered == nil {
		r.answered = map[string]remoteAnswered{}
	}
	r.answered[name] = remoteAnswered{episode: episode, at: time.Now()}
}

// forgetAnswered drops name's record.
func (r *webRemote) forgetAnswered(name string) {
	r.answeredMu.Lock()
	defer r.answeredMu.Unlock()
	delete(r.answered, name)
}

// pruneAnswered drops records for sessions that no longer exist.
func (r *webRemote) pruneAnswered(names map[string]bool) {
	r.answeredMu.Lock()
	defer r.answeredMu.Unlock()
	for name := range r.answered {
		if !names[name] {
			delete(r.answered, name)
		}
	}
}

// remotePromptState classifies a capture-pane -e of the claude pane before
// the remote types into it. empty is promptEmpty's verdict; code is "" when
// it is empty and otherwise says why not:
//   - "vim_normal": vim mode is on (or the footer names a non-INSERT mode)
//     and the input box is present but not in INSERT mode, so typed text
//     would run as vim commands;
//   - "draft": the input box holds text;
//   - "unrecognized": no input box was found (a dialog, or a layout the
//     remote doesn't know).
func remotePromptState(raw string, vim bool) (empty bool, code string) {
	if promptEmpty(raw, vim) {
		return true, ""
	}
	lines := strings.Split(strings.TrimRight(raw, "\n \t"), "\n")
	for i, l := range lines {
		lines[i] = ansi.Strip(l)
	}
	bottom, top := -1, -1
	for i := len(lines) - 1; i >= 0; i-- {
		if !isRuleLine(lines[i]) {
			continue
		}
		if bottom < 0 {
			bottom = i
			continue
		}
		top = i
		break
	}
	if top < 0 || bottom-top < 2 || promptTailLen(lines, bottom) > promptTailLines {
		return false, "unrecognized"
	}
	if !strings.HasPrefix(strings.TrimSpace(lines[top+1]), "❯") {
		return false, "unrecognized"
	}
	tail := lines[bottom+1:]
	if vimNotInsert(tail) || (vim && !strings.Contains(strings.Join(tail, "\n"), "-- INSERT --")) {
		return false, "vim_normal"
	}
	return false, "draft"
}

// Pressing "i" to leave vim NORMAL mode: the footer is read up to
// remoteInsertPolls times, remoteInsertPoll apart (about a second in all),
// for "-- INSERT --".
const (
	remoteInsertPolls = 4
	remoteInsertPoll  = 250 * time.Millisecond
)

// vimNormalEmptyBox reports whether raw (a capture-pane -e of the claude
// pane) shows an input box that is a single row holding only the "❯" (or dim
// ghost text, as promptEmpty allows) with no "-- INSERT --" footer: an empty
// box in vim NORMAL mode, where one "i" opens INSERT mode and loses nothing.
// A box holding a draft, a multi-row box or an unrecognised screen is false.
func vimNormalEmptyBox(raw string) bool {
	rawLines, top, bottom := promptBoxBounds(raw)
	if top < 0 || bottom-top != 2 {
		return false
	}
	lines := make([]string, len(rawLines))
	for i, l := range rawLines {
		lines[i] = ansi.Strip(l)
	}
	if promptTailLen(lines, bottom) > promptTailLines {
		return false
	}
	if strings.Contains(strings.Join(lines[bottom+1:], "\n"), "-- INSERT --") {
		return false
	}
	rest, ok := strings.CutPrefix(strings.TrimSpace(lines[top+1]), "❯")
	if !ok {
		return false
	}
	return strings.TrimSpace(rest) == "" || dimOnly(rawLines[top+1])
}

// vimEnterInsert presses "i" (press) and polls capture until the footer reads
// "-- INSERT --". raw is the last capture; entered says INSERT showed up. If
// it never does and the box then holds exactly "i" (the key was typed as
// text, so vim mode was off after all), backspace removes it and cleaned is
// true. A failed press, capture or backspace is err (the "i" may or may not
// have landed).
func vimEnterInsert(press func() error, capture func() (string, error), backspace func() error, sleep func(time.Duration)) (raw string, entered, cleaned bool, err error) {
	if err := press(); err != nil {
		return "", false, false, err
	}
	for i := 0; i < remoteInsertPolls; i++ {
		sleep(remoteInsertPoll)
		raw, err = capture()
		if err != nil {
			return "", false, false, err
		}
		if strings.Contains(ansi.Strip(raw), "-- INSERT --") {
			return raw, true, false, nil
		}
	}
	if text, ok := promptBoxText(raw); ok && text == "i" {
		if err := backspace(); err != nil {
			return raw, false, false, err
		}
		return raw, false, true, nil
	}
	return raw, false, false, nil
}

// vimInsertNote says what became of a pressed "i" that did not reach INSERT.
func vimInsertNote(cleaned bool) string {
	if cleaned {
		return " (pressed i, but it was typed as text; Backspace removed it)"
	}
	return " (pressed i, but INSERT mode never showed)"
}

// vimInsertable reports whether a vim_normal box may be switched to INSERT
// with "i": vim mode read from claude's config (never assumed, since then the
// "i" might be typed literally) and the box empty.
func (r *webRemote) vimInsertable(raw string) bool {
	return r.vimMode && !r.vimAssumed && vimNormalEmptyBox(raw) && r.vimFresh != nil && r.vimFresh()
}

func (r *webRemote) handleSend(w http.ResponseWriter, req *http.Request) {
	var body remoteSendReq
	if !decodeRemote(w, req, &body) {
		return
	}
	text := strings.TrimRight(strings.ReplaceAll(body.Text, "\r\n", "\n"), "\n \t")
	if strings.TrimSpace(text) == "" {
		remoteError(w, http.StatusBadRequest, "empty", "nothing to send")
		return
	}
	if len([]rune(text)) > remoteTextMaxRunes {
		remoteError(w, http.StatusBadRequest, "long", fmt.Sprintf("message is over %d characters", remoteTextMaxRunes))
		return
	}
	if hasControlRunes(text) {
		// A raw \x03 or \x1b would reach the pane through send-keys -l, and
		// "\x1b[201~" would end a bracketed paste early and run the rest as
		// keystrokes.
		remoteError(w, http.StatusBadRequest, "control", "the message contains control characters")
		return
	}
	if body.Episode == "" {
		remoteError(w, http.StatusBadRequest, "episode", "this send has no episode; reload the page")
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if err := req.Context().Err(); err != nil {
		// The phone gave up while another write held the lock: typing now
		// would land a message nobody is waiting on.
		teardownLogf("remote: send to %s dropped, client gone: %v", body.Name, err)
		return
	}
	s, ok := r.target(w, body.Name, body.Episode, true)
	if !ok {
		return
	}
	// A session published as Blocked on the account dialog is refused once
	// the pane agrees or cannot be read (below, on the capture every send
	// takes): a detection false positive must not lock the session out of
	// every send. Blocked is not a remoteDialog state, so no Escape is pressed
	// before that capture; the Escape of "dismiss and send" has its own pane
	// read (below).
	blockedReason, publishedAsBlocked := publishedBlocked(s.State)
	refuseBlocked := func(reason, why string) {
		// Not a dialog to dismiss: the account dialog's Esc exits Claude Code,
		// and it refuses typed text.
		teardownLogf("remote: send to %s refused: blocked (%s)", s.Name, why)
		remoteError(w, http.StatusConflict, "blocked", s.Name+" is "+blockedWhy(reason)+": answer it on its screen. Nothing was typed")
	}
	if publishedAsBlocked && blockedReason != blockedAccount {
		// The pane is asked about the account dialog only, so it cannot
		// overrule any other reason: the published state stands.
		refuseBlocked(blockedReason, blockedReason)
		return
	}
	pane := s.ClaudePane
	// done names what has already changed in the session, so a later failure
	// says what state it left behind ("partial") rather than a bare 502.
	done := ""
	fail := func(step string, err error) {
		teardownLogf("remote: send to %s failed at %s (after %q): %v", s.Name, step, done, err)
		if done == "" {
			remoteError(w, http.StatusBadGateway, "tmux", "tmux: "+err.Error())
			return
		}
		remoteError(w, http.StatusBadGateway, "partial", done+", then tmux failed: "+err.Error())
	}
	if remoteDialog(s.State) {
		if !body.Escape {
			remoteError(w, http.StatusConflict, "dialog", "a question is open: pick an option, or dismiss it and send this as a prompt")
			return
		}
		// The published state lags the pane (see handleKey): the question
		// this Escape means to dismiss may have been replaced by the account
		// dialog, whose Esc exits Claude Code. So the pane is read first.
		before, err := r.tmux.capture(pane, false, 0)
		if err == nil && paneBlank(before) {
			err = errPaneBlank // a blank pane does not show the dialog is absent
		}
		if err != nil {
			// Refused, unlike handleKey's bare Escape: that one is the only
			// way to interrupt a runaway turn, while a send can simply be
			// retried, so an Escape nobody could check is not worth pressing.
			teardownLogf("remote: send to %s refused: checking for the account dialog before Escape failed: %v", s.Name, err)
			remoteError(w, http.StatusBadGateway, "tmux", "couldn't read "+s.Name+"'s screen before dismissing the question, so nothing was pressed or typed: "+err.Error())
			return
		}
		if accountDialogUp(before) {
			refuseBlocked(blockedAccount, blockedAccount+", found on the pane before Escape; published "+s.State)
			return
		}
		if err := r.tmux.keys(pane, "Escape"); err != nil {
			fail("escape", err)
			return
		}
		done = "dialog dismissed"
		r.sleep(remoteEscapeSettle)
	}
	raw, err := r.tmux.capture(pane, true, 0)
	if err == nil && publishedAsBlocked && paneBlank(ansi.Strip(raw)) {
		err = errPaneBlank // a blank pane does not show the dialog is gone
	}
	if err != nil {
		if publishedAsBlocked {
			// The pane can't say otherwise, so the published state stands
			// and the send is refused as blocked. The likeliest cause is
			// that the pane is gone, so the message does not send the user
			// to answer a dialog that may no longer be there.
			teardownLogf("remote: send to %s refused: blocked (%s, capture failed: %v)", s.Name, blockedReason, err)
			remoteError(w, http.StatusConflict, "blocked", s.Name+" was "+blockedWhy(blockedReason)+" and its screen can't be read now; nothing was typed: "+err.Error())
			return
		}
		fail("capture", err)
		return
	}
	if publishedAsBlocked {
		if accountDialogUp(ansi.Strip(raw)) {
			refuseBlocked(blockedReason, blockedReason)
			return
		}
		// Published as Blocked on the account dialog with no such dialog on
		// the pane: a false positive, or a dialog answered a moment ago. The
		// prompt checks
		// below still decide whether anything is typed. (A dialog the head
		// has not noticed yet needs no branch here: it has no input box, so
		// those checks answer "unrecognized" and nothing is typed.)
		teardownLogf("remote: send to %s: published %s but no such dialog is on the pane; going on", s.Name, s.State)
	}
	empty, code := remotePromptState(raw, r.vimMode)
	insertNote := ""
	if code == "vim_normal" && r.vimInsertable(raw) {
		// Known vim mode and an empty box: one "i" is harmless, so press it
		// rather than send the person back to the terminal.
		teardownLogf("remote: send to %s: prompt in vim NORMAL mode, pressing i", s.Name)
		nraw, entered, cleaned, err := vimEnterInsert(
			func() error { return r.tmux.keys(pane, "i") },
			func() (string, error) { return r.tmux.capture(pane, true, 0) },
			func() error { return r.tmux.keys(pane, "BSpace") },
			r.sleep)
		if err != nil {
			fail("insert mode", err)
			return
		}
		if entered {
			raw = nraw
			empty, code = remotePromptState(raw, r.vimMode)
		} else {
			insertNote = vimInsertNote(cleaned)
		}
	}
	if !empty {
		if done != "" {
			// The dialog is gone, and with it the episode the page saw: let it
			// refetch and decide about the draft against the new screen.
			teardownLogf("remote: send to %s stopped: dialog dismissed, but the prompt isn't empty (%s)", s.Name, code)
			switch code {
			case "draft":
				remoteError(w, http.StatusConflict, "dismissed_draft", "dialog dismissed, but the prompt isn't empty")
			case "vim_normal":
				remoteError(w, http.StatusConflict, "vim_normal", r.vimNormalMsg("dialog dismissed, but claude's prompt is in vim NORMAL mode"+insertNote+"; nothing was typed"))
			default:
				remoteError(w, http.StatusConflict, "unrecognized", "dialog dismissed, but the remote doesn't recognise the screen now; nothing was typed")
			}
			return
		}
		switch code {
		case "draft":
			// Replace is honoured only here, where a box with text in it was
			// positively recognised.
		case "vim_normal":
			remoteError(w, http.StatusConflict, "vim_normal", r.vimNormalMsg("claude's prompt is in vim NORMAL mode"+insertNote+"; switch it to insert mode first"))
			return
		default:
			remoteError(w, http.StatusConflict, "unrecognized", "the remote doesn't recognise this screen; nothing was typed")
			return
		}
		if !body.Replace {
			remoteError(w, http.StatusConflict, "draft", "the prompt isn't empty: there is a draft in it")
			return
		}
		if err := r.tmux.keys(pane, "C-u"); err != nil {
			fail("clear", err)
			return
		}
		done = "draft cleared"
		// C-u clears one line: check the whole box is empty before typing,
		// or the message would land on what is left of the draft.
		r.sleep(teardownKeyDelay)
		raw, err = r.tmux.capture(pane, true, 0)
		if err != nil {
			fail("capture after clear", err)
			return
		}
		if empty, code := remotePromptState(raw, r.vimMode); !empty {
			teardownLogf("remote: send to %s stopped: sent C-u, but the prompt still isn't empty (%s)", s.Name, code)
			remoteError(w, http.StatusConflict, "not_cleared", "sent Ctrl-U to clear the draft, but the prompt still isn't empty (part of the draft may be gone); your message was not typed")
			return
		}
	}
	if err := r.tmux.typeText(pane, text); err != nil {
		if done == "" {
			// typeText may have written some of the text before failing, so
			// the prompt is no longer known to be untouched.
			teardownLogf("remote: send to %s failed at type: %v", s.Name, err)
			remoteError(w, http.StatusBadGateway, "partial", "typing may have partly landed ("+err.Error()+"); check the screen")
			return
		}
		teardownLogf("remote: send to %s failed at type (after %q): %v", s.Name, done, err)
		remoteError(w, http.StatusBadGateway, "partial", done+", then typing failed and may have partly landed ("+err.Error()+"); check the screen")
		return
	}
	// Let the typed text settle before the Enter that submits it.
	r.sleep(teardownKeyDelay)
	if err := r.tmux.keys(pane, "Enter"); err != nil {
		teardownLogf("remote: send to %s typed but not submitted: %v", s.Name, err)
		remoteError(w, http.StatusBadGateway, "partial", "typed but not submitted: "+err.Error())
		return
	}
	r.markAnswered(s.Name, body.Episode)
	teardownLogf("remote: sent %d chars to %s", len(text), s.Name)
	remoteJSON(w, remoteOK{OK: true})
}

func (r *webRemote) handleKey(w http.ResponseWriter, req *http.Request) {
	var body remoteKeyReq
	if !decodeRemote(w, req, &body) {
		return
	}
	if !remoteKeys[body.Key] {
		remoteError(w, http.StatusBadRequest, "key", "key "+strconv.Quote(body.Key)+" is not allowed")
		return
	}
	if body.Episode == "" && body.Key != "Escape" {
		remoteError(w, http.StatusBadRequest, "episode", "this key has no episode; reload the page")
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if err := req.Context().Err(); err != nil {
		teardownLogf("remote: key %s for %s dropped, client gone: %v", body.Key, body.Name, err)
		return
	}
	refuseBlocked := func(name, reason, why string) {
		teardownLogf("remote: key %s for %s refused: blocked (%s)", body.Key, name, reason)
		remoteError(w, http.StatusConflict, "blocked", name+" is "+blockedWhy(reason)+": "+why+", so it was not sent")
	}
	if body.Key == "Escape" {
		// On the account dialog Esc does not interrupt or dismiss: it exits
		// Claude Code. So the pane is read first, unless the session is
		// published as Blocked for another reason: the pane is asked about
		// the account dialog only, so that state stands unread. The published
		// state lags the dialog (the quiet watch waits for the transcript to
		// go still, and a failed probe leaves it unnoticed), and a
		// Blocked:account that is a detection false positive must not take
		// away the phone's only Interrupt. A blank capture is handled as a
		// failed one.
		if s, ok := r.lookup(body.Name); ok {
			reason, blocked := publishedBlocked(s.State)
			if s.ClaudePane != "" && (!blocked || reason == blockedAccount) {
				raw, err := r.tmux.capture(s.ClaudePane, false, 0)
				if err == nil && paneBlank(raw) {
					err = errPaneBlank
				}
				switch {
				case err != nil && blocked:
					// The pane can't say otherwise, so the published state
					// stands.
					teardownLogf("remote: key Escape for %s: published %s and the pane can't be read: %v", s.Name, s.State, err)
				case err != nil:
					// Deliberately not a refusal: Esc is the phone's only way
					// to interrupt a runaway turn, the dialog is rare, and a
					// tmux that cannot capture the pane will most likely fail
					// the key press below as well. (A blank capture gets here
					// on the first two grounds.)
					teardownLogf("remote: key Escape for %s: checking for the account dialog failed, sending anyway: %v", s.Name, err)
				case accountDialogUp(raw):
					if !blocked {
						reason, blocked = blockedAccount, true
					}
				case blocked:
					teardownLogf("remote: key Escape for %s: published %s but no such dialog is on the pane; going on", s.Name, s.State)
					blocked = false
				}
			}
			if blocked {
				why := "Esc there exits Claude Code"
				if reason != blockedAccount {
					why = "what Esc does there is not known"
				}
				refuseBlocked(s.Name, reason, why)
				return
			}
		}
	}
	s, ok := r.target(w, body.Name, body.Episode, false)
	if !ok {
		return
	}
	if body.Key == "Enter" {
		// Enter on the account dialog confirms its selected row, by default
		// "Exit Claude Code", so the pane is read before the key. A session
		// still published as Asking or Awaiting offers Enter while that
		// dialog may have replaced its question: there Enter is refused.
		// Published as Blocked on the account dialog, Enter is how the dialog
		// is answered from the phone, and it is sent only while the dialog is
		// on the pane: once it has been answered at the desk (or was a
		// detection false positive), the Enter would land on whatever took
		// its place, such as a draft in the prompt. Published as Blocked for
		// any other reason, the pane cannot overrule the state, and Enter is
		// refused unread.
		reason, blocked := publishedBlocked(s.State)
		if blocked && reason != blockedAccount {
			refuseBlocked(s.Name, reason, "what Enter does there is not known")
			return
		}
		raw, err := r.tmux.capture(s.ClaudePane, false, 0)
		if err == nil && paneBlank(raw) {
			err = errPaneBlank // a blank pane shows neither the dialog nor its absence
		}
		if err != nil {
			// Refused, unlike Escape above: Enter interrupts nothing, so one
			// nobody could check is not worth pressing.
			teardownLogf("remote: key Enter for %s refused: checking for the account dialog failed: %v", s.Name, err)
			remoteError(w, http.StatusBadGateway, "tmux", "couldn't read "+s.Name+"'s screen before Enter, so nothing was pressed: "+err.Error())
			return
		}
		switch up := accountDialogUp(raw); {
		case up && !blocked:
			refuseBlocked(s.Name, blockedAccount, "Enter there confirms the selected option, which may be Exit Claude Code")
			return
		case !up && blocked:
			teardownLogf("remote: key Enter for %s refused: published %s but no such dialog is on the pane", s.Name, s.State)
			remoteError(w, http.StatusConflict, "moved", "the account dialog is no longer on "+s.Name+"'s screen; nothing was pressed")
			return
		}
	}
	if len(body.Key) == 1 && body.Key[0] >= '1' && body.Key[0] <= '9' {
		// A digit is never how a blocked session is answered (the page offers
		// only arrows and Enter there), so it is refused unread.
		if reason, blocked := publishedBlocked(s.State); blocked {
			refuseBlocked(s.Name, reason, "a digit there may choose an option nobody can check")
			return
		}
		raw, err := r.tmux.capture(s.ClaudePane, true, remoteScreenLines)
		var plain string
		if err == nil {
			plain = remoteScreenText(raw, remoteScreenLines)
			if paneBlank(plain) {
				// A blank pane shows neither the dialog nor its absence:
				// handled as a failed read, as for Enter.
				err = errPaneBlank
			}
		}
		if err != nil {
			teardownLogf("remote: key %s for %s refused: reading the screen failed: %v", body.Key, s.Name, err)
			remoteError(w, http.StatusBadGateway, "tmux", "couldn't read "+s.Name+"'s screen before "+body.Key+", so nothing was pressed: "+err.Error())
			return
		}
		// The account-mismatch dialog parses as no dialog at all, so it is
		// checked for every digit: an un-offered one (a page from before
		// offers were sent, or an API client) would otherwise be pressed, and
		// an offered one refused only as "moved". A digit there may choose
		// Exit Claude Code, so it is refused as blocked.
		if accountDialogUp(plain) {
			refuseBlocked(s.Name, blockedAccount, "a digit there may choose Exit Claude Code")
			return
		}
		if body.Label != "" || body.Question != nil {
			if why := keyOfferMismatch(plain, int(body.Key[0]-'0'), body.Label, body.Question); why != "" {
				teardownLogf("remote: key %s (%q) for %s refused: %s (page expected question %s)", body.Key, body.Label, s.Name, why, expectedQuestion(body.Question))
				msg := "the question in " + s.Name + " changed; nothing was pressed. Check the options again"
				if parsePaneDialog(plain).Kind == dialogNone {
					msg = s.Name + " no longer shows that question (it may have been answered or closed); nothing was pressed"
				}
				remoteError(w, http.StatusConflict, "moved", msg)
				return
			}
		}
	}
	if err := r.tmux.keys(s.ClaudePane, body.Key); err != nil {
		teardownLogf("remote: key %s in %s failed: %v", body.Key, s.Name, err)
		remoteError(w, http.StatusBadGateway, "tmux", "tmux: "+err.Error())
		return
	}
	// A digit or Enter in an open dialog may have moved it on to its next
	// question in the same episode, so the cached chips can belong to a
	// question that is gone. An Escape in a dialog closes it, which ends the
	// episode anyway (and an Escape that interrupts a busy turn has no
	// chips). Arrows, Tab and Space leave the question in place, so the
	// chips stay and no billed call starts.
	if remoteDialog(s.State) && (body.Key == "Enter" || (len(body.Key) == 1 && body.Key[0] >= '1' && body.Key[0] <= '9')) {
		r.suggest.keyPressed(s.Name)
	}
	teardownLogf("remote: pressed %s in %s", body.Key, s.Name)
	remoteJSON(w, remoteOK{OK: true})
}

// handleEnd asks a session to end by writing its end-request mark; the remote
// never kills anything itself. The head owns the teardown and re-judges the
// request when its poll delivers it, so the checks here are advisory: they
// exist to give the phone a plain reason now instead of a silent no-op, and
// mirror what the head will accept.
//
// end is the polite path: it needs closing ready with claude idle at its
// prompt (remoteEndAllowed). force skips the wrap-up but not a running turn:
// a session at a dialog counts as resting because the head dismisses the
// dialog first, which is how a blocked wrap-up is overridden from the phone.
// The head is stricter than these checks in places, notably on the
// folder-trust prompt, which is published as Awaiting but which the head
// refuses as still starting (remoteStartingReason).
//
// The request is written through the session's head pane only: a session
// with no head has nobody to read the request, so it is refused (nohead)
// rather than written where nothing would act on it.
func (r *webRemote) handleEnd(w http.ResponseWriter, req *http.Request) {
	var body remoteEndReq
	if !decodeRemote(w, req, &body) {
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if err := req.Context().Err(); err != nil {
		// The only end path that writes nothing without a reply: warn, so a
		// phone that saw no answer can be matched to this in the log.
		warnLogf("remote: end(force=%v) for %s dropped before writing, client gone: %v", body.Force, body.Name, err)
		return
	}
	s, ok := r.lookup(body.Name)
	if !ok {
		remoteError(w, http.StatusNotFound, "gone", "no session named "+strconv.Quote(body.Name))
		return
	}
	// A pane id resolves to the session for session-scoped options and, unlike
	// a name, cannot prefix-match some other session.
	if s.HeadPane == "" {
		remoteError(w, http.StatusConflict, "nohead", s.Name+" has no status pane")
		return
	}
	if s.Closing == "exiting" {
		remoteError(w, http.StatusConflict, "exiting", s.Name+" is already exiting")
		return
	}
	// A state the head would not publish is refused by both verbs rather
	// than guessed at.
	kind, known := publishedStateKind(s.State)
	if !known {
		remoteError(w, http.StatusConflict, "unknownstate", s.Name+"'s state isn't recognised; end it from its status pane")
		return
	}
	if kind == StateBlocked {
		// Both verbs refuse it (remoteEndAllowed, remoteForceAllowed), and
		// waiting will not clear it: say what it is blocked on, not "busy".
		reason, _ := publishedBlocked(s.State)
		remoteError(w, http.StatusConflict, "blocked", s.Name+" is "+blockedWhy(reason)+": answer it on its screen. Nothing was typed")
		return
	}
	verb := endVerbEnd
	if body.Force {
		verb = endVerbForce
		// The head's own force gate (remoteForceAllowed), not isWaiting: a
		// stuck Error, Background or Unsure session is exactly what force is
		// for. Starting is refused too: its screen may be a startup dialog
		// that /exit's Enter would answer.
		if kind == StateWaiting {
			remoteError(w, http.StatusConflict, "busy", s.Name+" is still starting; wait for it to finish")
			return
		}
		if !remoteForceAllowed(kind) {
			remoteError(w, http.StatusConflict, "busy", s.Name+" is busy; wait for it to finish its turn")
			return
		}
	} else {
		if s.Closing != "ready" {
			remoteError(w, http.StatusConflict, "notready", s.Name+" has not finished its wrap-up")
			return
		}
		// The head's own end gate (remoteEndAllowed): claude at rest at its
		// prompt, no dialog open.
		if !remoteEndAllowed(kind) {
			remoteError(w, http.StatusConflict, "busy", s.Name+" is busy; wait for it to finish its turn")
			return
		}
	}
	now := time.Now()
	args, ok := endRequestArgs(s.HeadPane, verb, now)
	if !ok {
		// HeadPane is checked non-empty above, so this is a bug, not a
		// request to refuse politely: a target-less set-option would land
		// on whatever session tmux guesses.
		warnLogf("remote: end(force=%v) for %s: no request args for head pane %q", body.Force, s.Name, s.HeadPane)
		remoteError(w, http.StatusInternalServerError, "internal", "couldn't build the end request")
		return
	}
	// Grouped sessions: tmux resolves the pane to one session, so a grouped
	// twin's head may never see the request. That fails safe (no end), and
	// the head's age and startedAt checks bound any late reading of it.
	if err := r.tmux.run(args); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			// A set-option killed for taking too long may still have
			// landed, and the head would then act on it: not a refusal.
			// "unconfirmed" is the page's own code for a POST that may have
			// landed (api's lost answer), and sendEnd then watches for the
			// verdict by the tap time rather than invite a blind retry.
			warnLogf("remote: end(force=%v) for %s: writing the request to %s timed out; it may have landed: %v", body.Force, s.Name, s.HeadPane, err)
			remoteError(w, http.StatusGatewayTimeout, "unconfirmed", "Couldn’t confirm the end request reached "+s.Name+"; watching for its verdict")
			return
		}
		warnLogf("remote: end(force=%v) for %s: writing the request to %s failed: %v", body.Force, s.Name, s.HeadPane, err)
		remoteError(w, http.StatusBadGateway, "tmux", "tmux: "+err.Error())
		return
	}
	teardownLogf("remote: end(force=%v) for %s", body.Force, s.Name)
	// at is the request's stamp: the head keys any verdict it publishes back
	// (remoteSession.EndResult) by it.
	remoteJSON(w, remoteEndOK{OK: true, At: endRequestStamp(now)})
}

// handleDefer sets or clears the session's defer mark, the same defer mark
// the lobby's d sets (free text only: it never links to another session,
// and clearing it doesn't message the session): a deferred session leaves the conduct queue, here and
// at the desk.
func (r *webRemote) handleDefer(w http.ResponseWriter, req *http.Request) {
	var body remoteDeferReq
	if !decodeRemote(w, req, &body) {
		return
	}
	if hasControlRunes(body.Reason) {
		remoteError(w, http.StatusBadRequest, "control", "the reason contains control characters")
		return
	}
	if len([]rune(body.Reason)) > remoteDeferReasonMaxRunes {
		remoteError(w, http.StatusBadRequest, "long", fmt.Sprintf("the reason is over %d characters", remoteDeferReasonMaxRunes))
		return
	}
	r.writeMu.Lock()
	// Unlocked early for a sleeper, whose edit waits on the lobby.
	unlock := sync.OnceFunc(r.writeMu.Unlock)
	defer unlock()
	if err := req.Context().Err(); err != nil {
		teardownLogf("remote: defer=%v for %s dropped, client gone: %v", body.On, body.Name, err)
		return
	}
	s, ok := r.lookup(body.Name)
	if !ok {
		remoteError(w, http.StatusNotFound, "gone", "no session named "+strconv.Quote(body.Name))
		return
	}
	if s.Sleeping {
		r.deferSleeper(w, s, body, unlock)
		return
	}
	// A pane id resolves to its session for session-scoped options, and
	// unlike a name it cannot prefix-match some other session.
	target := s.HeadPane
	if target == "" {
		target = s.ClaudePane
	}
	if target == "" {
		remoteError(w, http.StatusConflict, "nopane", s.Name+" has no pane to address")
		return
	}
	if err := r.tmux.run(deferArgs(target, body.On, body.Reason)); err != nil {
		teardownLogf("remote: defer=%v for %s failed: %v", body.On, s.Name, err)
		remoteError(w, http.StatusBadGateway, "tmux", "tmux: "+err.Error())
		return
	}
	teardownLogf("remote: defer=%v for %s", body.On, s.Name)
	remoteJSON(w, remoteOK{OK: true})
}
