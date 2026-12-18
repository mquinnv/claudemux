package main

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strings"
	"sync"
	"time"
)

// The web status page's data. The lobby's Update publishes every snapshot
// here; the HTTP handlers (webserver.go) and the headline worker
// (webheadline.go) read it. Nothing in this file touches tmux or bubbletea:
// the holder is the one seam between the TUI's goroutine and the server's.
// Design: docs/superpowers/specs/2026-09-25-switchboard-web-status-page-design.md.

// webHeadline is the fleet's LLM-written one-liner. Fingerprint is
// webFingerprint of the sessions it was written from, so a view can tell a
// current headline from one the fleet has moved past.
type webHeadline struct {
	Text        string
	At          time.Time
	Fingerprint string
}

type webFleet struct {
	mu       sync.RWMutex
	snap     swSnapshot
	raw      []swSession // the snapshot's sessions before the privacy filter; the token-gated remotes only (glasses and phone)
	rl       RateLimits
	rlOK     bool
	windows  []ModelWindow
	accounts []webAccountFacts
	// samples are the default account's five-hour samples (setSamples),
	// for the remote's burn gauge; nil until the lobby sets them.
	samples  []pctSample
	taken    time.Time
	headline webHeadline
	// viewedAt is when the page or its API was last requested; the headline
	// is only written while someone looked within headlineViewWindow.
	// wakeHeadline is the headline worker's poke, called on the first request
	// after a quiet spell. Both are under mu.
	viewedAt     time.Time
	wakeHeadline func()

	// title is the page's heading (web.title); privacy drops sessions the
	// page must not show (web.hide_private_orgs). Both are set once at
	// construction and never change.
	title   string
	privacy *webPrivacy
}

func newWebFleet() *webFleet { return &webFleet{title: defaultWebTitle} }

// webAccountFacts is one account for the page (multi mode only): the
// account, its badge colour as "#rrggbb", and its own budget facts. A
// BadgeOnly account only colours session badges and draws no meter row (its
// RL and RLOK may still be set; the New picker reads them).
type webAccountFacts struct {
	Name      string
	Label     string // display label (ClaudeConfig.Label); Name stays the key
	Color     string
	RL        RateLimits
	RLOK      bool
	Windows   []ModelWindow
	BadgeOnly bool
	// Samples are the account's five-hour samples, which the burn gauge is
	// read from (burnPctPerHour). nil means not known: no burn is sent.
	Samples []pctSample
}

// publish replaces the fleet facts. Only the lobby's Update calls it. rl,
// rlOK and windows are the default account's, the page's legacy budget;
// accounts is the per-account rows, none in single mode.
func (w *webFleet) publish(snap swSnapshot, rl RateLimits, rlOK bool, windows []ModelWindow, taken time.Time, accounts ...webAccountFacts) {
	// Filtered here, before anything reads it, so hidden sessions reach
	// neither the page, its counts, nor the headline model's prompt. snap is
	// a copy; reassigning its slice leaves the lobby's own untouched.
	raw := append([]swSession(nil), snap.Sessions...)
	snap.Sessions = w.privacy.visible(snap.Sessions)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.raw = raw
	w.snap = snap
	w.rl = rl
	w.rlOK = rlOK
	w.windows = append([]ModelWindow(nil), windows...)
	w.accounts = nil
	for _, a := range accounts {
		a.Windows = append([]ModelWindow(nil), a.Windows...)
		if a.Samples != nil {
			// A copy: the lobby trims its slice in place.
			a.Samples = append([]pctSample{}, a.Samples...)
		}
		w.accounts = append(w.accounts, a)
	}
	w.taken = taken
}

// setSamples records the default account's five-hour samples for the burn
// gauge, copied (the lobby trims its slice in place). The lobby calls it
// with publish, from the same Update.
func (w *webFleet) setSamples(samples []pctSample) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.samples = append([]pctSample{}, samples...)
}

// setHeadline replaces the headline. Only the headline worker calls it.
func (w *webFleet) setHeadline(h webHeadline) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.headline = h
}

// sessions is a copy of the current fleet, for the headline worker.
func (w *webFleet) sessions() []swSession {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return append([]swSession(nil), w.snap.Sessions...)
}

// rawSessions is a copy of the current fleet before the privacy filter. The
// token-protected remote is the owner's own view and needs every session;
// nothing on the public page may call this.
func (w *webFleet) rawSessions() []swSession {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return append([]swSession(nil), w.raw...)
}

// headless is a copy of the snapshot's sessions that have no head pane
// (swSnapshot.Headless). Like rawSessions it is for the token-gated remote
// only: it is not privacy filtered.
func (w *webFleet) headless() []string {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return append([]string(nil), w.snap.Headless...)
}

// accountFacts is a copy of the published per-account facts (none in single
// mode, or before the lobby's first publish), for the remote's New picker.
// Windows is shared with the holder's copy, which publish never mutates.
func (w *webFleet) accountFacts() []webAccountFacts {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return append([]webAccountFacts(nil), w.accounts...)
}

// view is the JSON shape of the current facts, built under the read lock so
// a request never sees a half-published snapshot.
func (w *webFleet) view() webFleetView {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return buildWebFleetView(w.snap, w.rl, w.rlOK, w.windows, w.taken, w.headline, w.accounts...)
}

// The wire shape of GET /api/fleet. Times are RFC 3339 strings, "" (and
// omitted) when unknown, so the page never has to special-case a zero time.
type webFleetView struct {
	TakenAt  string           `json:"taken_at"`
	Headline *webHeadlineView `json:"headline,omitempty"`
	Counts   webCounts        `json:"counts"`
	Budget   *webBudget       `json:"budget,omitempty"`
	// Accounts is one meter row per shown account, present only when more
	// than one account is configured. Budget stays alongside it (the default
	// account's), so a page that predates accounts keeps working.
	Accounts []webAccountView `json:"accounts,omitempty"`
	Sessions []webSession     `json:"sessions"`
}

// webAccountView is one account's row: its badge and, when its rate-limit
// cache is readable, the same budget fields as the legacy top-level budget.
type webAccountView struct {
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	Color string `json:"color"`
	*webBudget
}

type webHeadlineView struct {
	Text  string `json:"text"`
	At    string `json:"at"`
	Stale bool   `json:"stale"`
}

type webCounts struct {
	Sessions int `json:"sessions"`
	Waiting  int `json:"waiting"`
	Deferred int `json:"deferred"`
	Closing  int `json:"closing"`
}

// Color is the terminal's gauge color for the window (paceColor), so the
// page's bars band green/yellow/red exactly as the lobby's meters do.
type webWindow struct {
	UsedPct  int    `json:"used_pct"`
	ResetsAt string `json:"resets_at,omitempty"`
	Color    string `json:"color"`
	// PacePct is the weekly window's pace tick (weekPacePct), nil when the
	// window has none (and always for the 5h window).
	PacePct *float64 `json:"pace_pct,omitempty"`
	// Off marks a window the account does not have (the 5h one today): the
	// object stays so pages that list accounts by it keep them, and the page
	// draws "off" in place of the bar.
	Off bool `json:"off,omitempty"`
}

type webModelWindow struct {
	Name     string   `json:"name"`
	UsedPct  int      `json:"used_pct"`
	ResetsAt string   `json:"resets_at,omitempty"`
	Color    string   `json:"color"`
	PacePct  *float64 `json:"pace_pct,omitempty"`
}

type webBudget struct {
	FiveHour webWindow        `json:"five_hour"`
	Weekly   webWindow        `json:"weekly"`
	Models   []webModelWindow `json:"models,omitempty"`
	// Burn is the lobby's spike gauge (burn, bar, N%/h), omitted where the
	// five-hour samples are not known (the status page).
	Burn *webBurn `json:"burn,omitempty"`
}

// webBurn is the burn gauge: the last minutes' pace in percent of the
// five-hour window per hour (burnPctPerHour, rounded as the lobby prints
// it), the bar's fill (burnFillPct) and its colour (burnColor).
type webBurn struct {
	PerHour int     `json:"per_hour"`
	FillPct float64 `json:"fill_pct"`
	Color   string  `json:"color"`
}

type webSession struct {
	Name        string `json:"name"`
	Color       string `json:"color,omitempty"`
	Emoji       string `json:"emoji,omitempty"`
	Description string `json:"description,omitempty"`
	State       string `json:"state"`
	StateEmoji  string `json:"state_emoji,omitempty"`
	StateRaw    string `json:"state_raw"`
	Waiting     bool   `json:"waiting"`
	Since       string `json:"since,omitempty"`
	ContextPct  *int   `json:"context_pct,omitempty"`
	CtxColor    string `json:"context_color,omitempty"`
	Model       string `json:"model,omitempty"`
	// Account / AccountColor are the session's account badge, omitted in
	// single mode and for a session that publishes no known account.
	Account      string `json:"account,omitempty"`
	AccountColor string `json:"account_color,omitempty"`
	AccountLabel string `json:"account_label,omitempty"`
	// PR is the session's active pull request as "#N" and PRURL its GitHub
	// page, both omitted when the session has linked none.
	PR    string `json:"pr,omitempty"`
	PRURL string `json:"pr_url,omitempty"`
	// PRState is the PR's state from the heads' shared cache ("open",
	// "draft", "merged", "closed"), omitted while unknown; PRChecks its
	// checks rollup ("pass", "pending", "fail"), only for an open or draft
	// PR, as the lobby row shows it.
	PRState     string `json:"pr_state,omitempty"`
	PRChecks    string `json:"pr_checks,omitempty"`
	Topic       string `json:"topic,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	Deferred    bool   `json:"deferred"`
	DeferWait   bool   `json:"defer_wait,omitempty"`
	DeferReason string `json:"defer_reason,omitempty"`
	// Sleeping marks a session put to sleep (a sleep record, no tmux
	// session behind it); SleptAt is when, RFC 3339. Always Deferred too.
	Sleeping bool   `json:"sleeping,omitempty"`
	SleptAt  string `json:"slept_at,omitempty"`
	// Closing is the head's teardown phase (closingPublishValue), omitted when
	// the session is not closing; ClosingLabel is that phase as the page
	// prints it.
	Closing      string `json:"closing,omitempty"`
	ClosingLabel string `json:"closing_label,omitempty"`
	// Depth, Group and From carry the handoff family (swArrangeFamilies):
	// nesting level, the list the row is drawn in ("active", "closing" or
	// "deferred" - a deferred child of an active family stays "active"), and
	// the orphan tag naming a parent that is no longer running.
	Depth int    `json:"depth"`
	Group string `json:"group"`
	From  string `json:"from,omitempty"`
}

// defaultWebTitle is the page heading when web.title is unset.
const defaultWebTitle = "ondeck fleet"

// webModelName is the model as the lobby's rows print it ("opus 5.5"), ""
// when unknown rather than shortModel's em-dash placeholder.
func webModelName(m string) string {
	if m == "" {
		return ""
	}
	return shortModel(m)
}

// webGroupName is the list a row is drawn in, as the page's JS names it.
func webGroupName(g swGroup) string {
	switch g {
	case swGroupClosing:
		return "closing"
	case swGroupDeferred:
		return "deferred"
	}
	return "active"
}

func webTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// webSleptAt is a sleep record's slept_at (Unix seconds) as webTime writes
// it; "" when unset.
func webSleptAt(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return webTime(time.Unix(unix, 0).UTC())
}

// webStateWord is the state as the page prints it: the published value, or
// "unknown" for a head that has not published yet — the same word the lobby
// row uses (swStateText), minus its emoji cell.
func webStateWord(raw string) string {
	if raw == "" {
		return "unknown"
	}
	return raw
}

func buildWebFleetView(snap swSnapshot, rl RateLimits, rlOK bool, windows []ModelWindow, taken time.Time, h webHeadline, accounts ...webAccountFacts) webFleetView {
	v := webFleetView{TakenAt: webTime(taken), Sessions: []webSession{}}
	now := taken
	if now.IsZero() {
		now = time.Now()
	}
	acctColor, acctLabel := map[string]string{}, map[string]string{}
	for _, a := range accounts {
		acctColor[a.Name], acctLabel[a.Name] = a.Color, a.Label
	}
	v.Budget, v.Accounts = webBudgetViews(rl, rlOK, windows, nil, now, accounts)
	for _, s := range snap.Sessions {
		ws := webSession{
			Name:        s.Name,
			Emoji:       s.Emoji,
			Description: s.Description,
			State:       webStateWord(s.State),
			StateRaw:    s.State,
			Waiting:     isWaiting(s.State),
			Since:       webTime(s.Since),
			Model:       webModelName(s.Model),
			PR:          swPRText(s),
			PRURL:       prURL(s.PRRepo, s.PRNumber),
			PRState:     prStateWord(s.PRStatus, s.PRStatusKnown && s.PRNumber > 0),
			Topic:       s.Topic,
			Summary:     s.Summary,
			Prompt:      s.Prompt,
			Deferred:    s.Deferred,
			DeferWait:   s.DeferWait,
			Closing:     s.Closing,
			Depth:       s.Depth,
			Group:       webGroupName(s.FamilyGroup),
			From:        s.From,
			// The lobby's wording without its ⏻ glyph: the page's closing
			// section already carries one in its heading.
			ClosingLabel: strings.TrimPrefix(swClosingText(s.Closing, s.State), "⏻ "),
		}
		if swPRChecks(s) != "" {
			ws.PRChecks = s.PRStatus.Checks
		}
		if isHex6(s.Color) {
			ws.Color = "#" + s.Color
		}
		if c, ok := acctColor[s.Account]; ok && s.Account != "" {
			ws.Account, ws.AccountColor = s.Account, c
			if l := acctLabel[s.Account]; l != s.Account {
				ws.AccountLabel = l
			}
		}
		// The lobby row's action symbol (bell, brain, wrench...), unpadded.
		if k, ok := publishedStateKind(s.State); ok {
			ws.StateEmoji = strings.TrimSpace(stateEmoji(k))
		}
		if s.Context >= 0 {
			pct := s.Context
			ws.ContextPct = &pct
			ws.CtxColor = thresholdColor(float64(pct))
		}
		if s.Deferred {
			ws.DeferReason = sanitizeDeferReason(s.DeferReason)
		}
		if s.Sleeping {
			ws.Sleeping, ws.SleptAt, ws.State = true, webSleptAt(s.SleptAt), "asleep"
		}
		v.Sessions = append(v.Sessions, ws)
		v.Counts.Sessions++
		if ws.Waiting {
			v.Counts.Waiting++
		}
		// One list each, as the lobby groups them (swGroupOf): a session that
		// is both closing and deferred is counted where it is shown.
		switch swGroupOf(s) {
		case swGroupClosing:
			v.Counts.Closing++
		case swGroupDeferred:
			v.Counts.Deferred++
		}
	}
	if h.Text != "" {
		v.Headline = &webHeadlineView{
			Text:  h.Text,
			At:    webTime(h.At),
			Stale: h.Fingerprint != webFingerprint(snap.Sessions),
		}
	}
	return v
}

// webBudgetViews is the meters both pages draw: the default account's budget
// (nil while its rate-limit cache is unreadable) and one row per account
// that draws one, none in single mode.
//
// samples are the default account's five-hour samples (nil: no burn).
func webBudgetViews(rl RateLimits, rlOK bool, windows []ModelWindow, samples []pctSample, now time.Time, accounts []webAccountFacts) (*webBudget, []webAccountView) {
	var rows []webAccountView
	for _, a := range accounts {
		if a.BadgeOnly {
			continue
		}
		av := webAccountView{Name: a.Name, Color: a.Color}
		if a.Label != a.Name {
			av.Label = a.Label
		}
		if a.RLOK {
			av.webBudget = webBudgetFor(a.RL, a.Windows, a.Samples, now)
		}
		rows = append(rows, av)
	}
	var budget *webBudget
	if rlOK {
		budget = webBudgetFor(rl, windows, samples, now)
	}
	return budget, rows
}

// budgetView is the current meters, for the remote's header. They are the
// owner's own budget facts and carry nothing about any session, so the
// privacy filter has no say in them.
func (w *webFleet) budgetView() (*webBudget, []webAccountView) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	now := w.taken
	if now.IsZero() {
		now = time.Now()
	}
	return webBudgetViews(w.rl, w.rlOK, w.windows, w.samples, now, w.accounts)
}

// webBudgetFor is one account's budget facts as the page draws them. The
// burn gauge is filled only when samples is non-nil, from the same
// functions the lobby's meter row uses (creditGauges), so the two cannot
// drift.
func webBudgetFor(rl RateLimits, windows []ModelWindow, samples []pctSample, now time.Time) *webBudget {
	fh := webWindow{UsedPct: rl.FiveHour.UsedPercent, ResetsAt: webTime(rl.FiveHour.ResetsAt),
		Color: paceColor(rl.FiveHour.UsedPercent, rl.FiveHour.ResetsAt, fiveHourWindow, now)}
	if fiveHourOff(rl) {
		fh = webWindow{Off: true}
	}
	b := &webBudget{
		FiveHour: fh,
		Weekly: webWindow{UsedPct: rl.SevenDay.UsedPercent, ResetsAt: webTime(rl.SevenDay.ResetsAt),
			Color: paceColor(rl.SevenDay.UsedPercent, rl.SevenDay.ResetsAt, weekWindow, now), PacePct: webPacePct(rl.SevenDay.ResetsAt, now)},
	}
	for _, mw := range windows {
		b.Models = append(b.Models, webModelWindow{Name: mw.Name, UsedPct: mw.UsedPercent, ResetsAt: webTime(mw.ResetsAt),
			Color: paceColor(mw.UsedPercent, mw.ResetsAt, weekWindow, now), PacePct: webPacePct(mw.ResetsAt, now)})
	}
	if samples != nil {
		perHour := burnPctPerHour(samples, now)
		// %.0f, as the lobby prints it (round half to even).
		b.Burn = &webBurn{PerHour: int(math.RoundToEven(perHour)), FillPct: burnFillPct(perHour), Color: burnColor(perHour)}
	}
	return b
}

// webFingerprint hashes what the headline is written from — the facts that
// describe what the fleet is DOING. Timers, context percentages and the raw
// prompt are left out on purpose: they move constantly, and each move must
// not look like a reason for another billable call. For the same reason a
// closing session contributes the fact that it is closing and not its phase,
// which steps through several values on the way out.
func webFingerprint(sessions []swSession) string {
	var b strings.Builder
	for _, s := range sessions {
		reason := ""
		if s.Deferred {
			reason = "deferred:" + sanitizeDeferReason(s.DeferReason)
		}
		closing := ""
		if s.Closing != "" {
			closing = "closing"
		}
		b.WriteString(strings.Join([]string{s.Name, webStateWord(s.State), s.Topic, s.Summary, reason, closing}, "\x1f"))
		b.WriteString("\x1e")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// headlineViewWindow is how long after the page or its API was last requested
// the headline is still kept current. A headline costs a model call, and the
// lobby publishes every few seconds whether or not anyone is looking.
const headlineViewWindow = 5 * time.Minute

// noteViewed records a request for the page or its API. The first one after a
// quiet spell wakes the headline worker, so the headline catches up at once
// rather than at the next publish.
func (w *webFleet) noteViewed(now time.Time) {
	w.mu.Lock()
	quiet := w.viewedAt.IsZero() || now.Sub(w.viewedAt) >= headlineViewWindow
	w.viewedAt = now
	wake := w.wakeHeadline
	w.mu.Unlock()
	if quiet && wake != nil {
		wake()
	}
}

// viewedRecently reports whether the page or its API was requested within
// headlineViewWindow of now.
func (w *webFleet) viewedRecently(now time.Time) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return !w.viewedAt.IsZero() && now.Sub(w.viewedAt) < headlineViewWindow
}

// setHeadlineWake sets the call noteViewed makes after a quiet spell.
func (w *webFleet) setHeadlineWake(wake func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wakeHeadline = wake
}
