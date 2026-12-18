package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// switcherRefresh is both the listing cadence and the hold-heartbeat cadence;
// it must stay well under switcherHoldTTL.
const switcherRefresh = time.Second

// switcherModel is the popup's bubbletea model: a command palette over the
// fleet's sessions and a few actions (switcherpalette.go), with the lobby's
// conductor held off by a heartbeat option while it lives.
type switcherModel struct {
	client string
	all    []swSession // ordered sessions, unfiltered
	last   map[string]int64
	cur    string // session the client is on now
	sel    int    // index into items()
	loaded bool

	// query is what the user has typed. typed is whether they have typed
	// anything since the popup opened: ⌫ on an empty query goes back only
	// on a fresh popup, so holding ⌫ to clear a query never overruns into
	// leaving the session.
	query string
	typed bool
	// conduct is the lobby's published conduct value (conductOption), for
	// the conduct action's label.
	conduct string
	// events are the known events and their waiters, for the Emit rows
	// (switcherevents.go); read on the poll, never at open.
	events []swEvent
	// stayArmed holds the head panes with a stay armed and waiting
	// (readStayArmed), for the stay actions' labels.
	stayArmed map[string]bool
	// sleepers are the sleeping sessions' names, for the Wake rows.
	sleepers []string
	// sleeperBlockers are those sessions' recorded blockers, by name.
	sleeperBlockers map[string]string
	// clipboard is whether Copy PR link can work here (switcherHasClipboard).
	clipboard bool

	// panel is the session whose → action list is showing, "" for the
	// main list. The main list's query, whether anything was typed and the
	// highlighted row are kept aside while it shows, and restored by ← or
	// esc.
	panel      string
	savedQuery string
	savedTyped bool
	savedKey   string
	// prefixKeys are tmux's prefix keys as bubbletea names them
	// (switcherPrefixKeys). Cmd+S sends prefix then S, and inside a popup
	// tmux passes both through: prefixPending is set by the prefix, and the
	// S that follows moves down instead of being typed.
	prefixKeys    []string
	prefixPending bool

	errLine string // last failed switch or action; cleared by the next key
	pollErr string // last failed listing; cleared by the next good one

	width, height int

	now func() time.Time
	// switchFn moves the client to a session; "Open switchboard" and Space
	// use it with the lobby's name.
	switchFn func(client, target string) error
	// newFn is the New session actions: ask the lobby for its new-session
	// picker and go there (switcherNewSession).
	newFn func(client string, accountsFirst bool) error
	// backFn is ⌫ and the Back action: go back to the previous session,
	// telling the lobby which session is being left so its conductor does
	// not snooze it (switcherBack).
	backFn func(client, left, target string) error
	// reopenFn is "Reopen a closed session": the lobby's `u` picker
	// (switcherReopen).
	reopenFn func(client string) error
	// conductFn is the conduct toggle: the request a head's space sends
	// (switcherRequestConduct).
	conductFn func() error
	// emitFn is an Emit row: emit the named event (switcherEmit).
	emitFn func(name string) error
	// stayFn arms (arm) or cancels the stay on the session whose status
	// pane is pane (switcherStayArm).
	stayFn func(pane, session string, arm bool) error
	// nextFn is "Next waiting session": the request the lobby carries out
	// (switcherNext).
	nextFn func(client string) error
	// restartFn is "Restart all heads" (switcherRestartHeads).
	restartFn func() error
	// The per-session actions' doers (switcherpanel.go): the priority mark,
	// a lobby prompt for a session, an end request to its head, and the PR
	// link opened or copied.
	priorityFn func(target string, on bool) error
	promptFn   func(client string, kind newRequestKind, session string) error
	endFn      func(pane string, verb endVerb) error
	openFn     func(url string) error
	copyFn     func(text string) error
}

type switcherSnapMsg struct {
	sessions []swSession
	last     map[string]int64
	current  string
	// conduct and prefixKeys ride on the last-attached listing
	// (switcherGlobalsFormat).
	conduct    string
	prefixKeys []string
	events     []swEvent
	stayArmed  map[string]bool
	sleepers   []string
	// sleeperBlockers: see switcherModel.
	sleeperBlockers map[string]string
	err             error
}

type switcherTickMsg struct{}

func newSwitcherModel(client string, fn func(client, target string) error) switcherModel {
	if fn == nil {
		fn = switcherSwitch
	}
	return switcherModel{client: client, now: time.Now, switchFn: fn, newFn: switcherNewSession,
		backFn: switcherBack, reopenFn: switcherReopen, conductFn: switcherRequestConduct, emitFn: switcherEmit,
		stayFn: switcherStayArm, nextFn: switcherNext, restartFn: switcherRestartHeads,
		priorityFn: switcherSetPriority, promptFn: switcherSessionPrompt, endFn: switcherEndRequest,
		openFn: switcherOpenURL, copyFn: switcherCopy, last: map[string]int64{}}
}

// rows is the visible sessions: all of them with no query, else the matches
// best first (switcherFilter). They lead items(), at the same indices.
func (m switcherModel) rows() []swSession { return switcherFilter(m.all, m.query) }

// applyMsg installs a successful listing: the sessions and the globals that
// ride with it. A listing that could not read the prefix keeps the one the
// popup was started with.
func (m switcherModel) applyMsg(msg switcherSnapMsg) (switcherModel, tea.Cmd) {
	m.conduct = msg.conduct
	m.events = msg.events
	m.stayArmed = msg.stayArmed
	m.sleepers, m.sleeperBlockers = msg.sleepers, msg.sleeperBlockers
	if msg.prefixKeys != nil {
		m.prefixKeys = msg.prefixKeys
	}
	return m.applySnapshot(msg.sessions, msg.last, msg.current)
}

// applySnapshot installs a fresh listing, keeping the highlighted row. The
// first snapshot places the cursor via switcherStartIndex.
func (m switcherModel) applySnapshot(sessions []swSession, last map[string]int64, current string) (switcherModel, tea.Cmd) {
	prev := m.selectedKey()
	m.all = switcherOrder(sessions, last, current)
	m.last, m.cur = last, current
	if _, ok := m.session(m.panel); m.panel != "" && !ok {
		// The panel's session is gone: back to the main list.
		m = m.closePanel()
		prev = m.savedKey
	}
	if !m.loaded {
		m = m.home()
	} else {
		m = m.reselect(prev)
	}
	m.loaded = true
	m.pollErr = ""
	return m, nil
}

// home is where the cursor rests for the current query: with none, on the
// previous session (alt-tab style, switcherStartIndex); with one, on the
// best match (switcherBest).
func (m switcherModel) home() switcherModel {
	if m.panel != "" {
		m.sel = switcherBest(m.items(), "")
		return m
	}
	if m.query == "" {
		m.sel = switcherStartIndex(m.rows(), m.cur)
	} else {
		m.sel = switcherBest(m.items(), m.cur)
	}
	return m
}

// backTarget is where ⌫ goes: the session the client was on before this
// one, which is the first row after the current one in last-attached order
// (the lobby is never a row). It reads the unfiltered list, so a query
// narrows what the user sees but never where "back" is. "" when there is no
// other session.
func (m switcherModel) backTarget() string {
	for _, s := range m.all {
		if s.Name != m.cur {
			return s.Name
		}
	}
	return ""
}

// session is the listed session called name.
func (m switcherModel) session(name string) (swSession, bool) {
	for _, s := range m.all {
		if s.Name == name {
			return s, true
		}
	}
	return swSession{}, false
}

// selectedItem is the highlighted row; ok=false when none is.
func (m switcherModel) selectedItem() (switcherItem, bool) {
	if items := m.items(); m.sel >= 0 && m.sel < len(items) {
		return items[m.sel], true
	}
	return switcherItem{}, false
}

// selectedKey is the highlighted row's key, or "" when none is.
func (m switcherModel) selectedKey() string {
	if it, ok := m.selectedItem(); ok {
		return it.key()
	}
	return ""
}

// reselect points the cursor at the row keyed prev after a refresh changed
// the rows. If that row is gone it falls back to home.
func (m switcherModel) reselect(prev string) switcherModel {
	if prev != "" {
		for i, it := range m.items() {
			if it.key() == prev {
				m.sel = i
				return m
			}
		}
	}
	return m.home()
}

// setQuery replaces the query and puts the cursor on its best match: a
// palette's top hit is what Enter should run.
func (m switcherModel) setQuery(q string) switcherModel {
	m.query, m.typed = q, true
	return m.home()
}

func (m switcherModel) Init() tea.Cmd {
	return tea.Batch(switcherPollCmd(m.client, m.now), switcherTickCmd())
}

func switcherTickCmd() tea.Cmd {
	return tea.Tick(switcherRefresh, func(time.Time) tea.Msg { return switcherTickMsg{} })
}

func (m switcherModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case switcherTickMsg:
		return m, tea.Batch(switcherPollCmd(m.client, m.now), switcherTickCmd())
	case switcherSnapMsg:
		if msg.err != nil {
			// Keep the previous list and try again next tick, but say why
			// the list is stale (or, before the first, missing).
			m.pollErr = msg.err.Error()
			return m, nil
		}
		return m.applyMsg(msg)
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m switcherModel) move(d int) switcherModel {
	if n := len(m.items()); n > 0 {
		m.sel = ((m.sel+d)%n + n) % n
	}
	return m
}

// choose runs visible row i: a session is switched to, an action run.
// Success quits the popup; failure keeps it open with the error shown. An
// out-of-range i, or the current session, is a no-op.
func (m switcherModel) choose(i int) (switcherModel, tea.Cmd) {
	items := m.items()
	if i < 0 || i >= len(items) {
		return m, nil
	}
	if it := items[i]; it.isAction {
		return m.run(it.act)
	}
	if items[i].sess.Name == m.cur {
		return m, nil
	}
	return m.done(m.switchFn(m.client, items[i].sess.Name))
}

// run performs an action. Back with nowhere to go is a no-op.
func (m switcherModel) run(a switcherAction) (switcherModel, tea.Cmd) {
	switch kind := a.kind; kind {
	case swActBack:
		target := m.backTarget()
		if target == "" {
			return m, nil
		}
		return m.done(m.backFn(m.client, m.cur, target))
	case swActNew, swActNewAccounts:
		return m.done(m.newFn(m.client, kind == swActNewAccounts))
	case swActReopen:
		return m.done(m.reopenFn(m.client))
	case swActSwitchboard:
		// A walk-away, as Cmd+S was before the switcher took it over: the
		// conductor snoozes the session left. Not a back request.
		return m.done(m.switchFn(m.client, swLobbySession))
	case swActConduct:
		return m.done(m.conductFn())
	case swActEmit:
		return m.done(m.emitFn(a.arg))
	default:
		if kind >= swActPriority {
			return m.done(m.runSessionAction(a))
		}
	case swActRestart:
		return m.done(m.restartFn())
	case swActNext:
		return m.done(m.nextFn(m.client))
	case swActStay:
		s, ok := m.session(a.arg)
		if !ok {
			return m, nil
		}
		return m.done(m.stayFn(s.HeadPane, s.Name, !m.stayArmed[s.HeadPane]))
	}
	return m, nil
}

// openPanel shows the → action list for session, keeping the main list's
// query and highlighted row aside.
func (m switcherModel) openPanel(session string) switcherModel {
	m.savedQuery, m.savedTyped, m.savedKey = m.query, m.typed, m.selectedKey()
	m.panel, m.query = session, ""
	return m.home()
}

// closePanel returns to the main list as it was.
func (m switcherModel) closePanel() switcherModel {
	m.panel = ""
	m.query, m.typed = m.savedQuery, m.savedTyped
	return m.reselect(m.savedKey)
}

// done closes the popup after a step that worked, and keeps it open with the
// error shown after one that did not.
func (m switcherModel) done(err error) (switcherModel, tea.Cmd) {
	if err != nil {
		m.errLine = err.Error()
		return m, nil
	}
	return m, tea.Quit
}

func (m switcherModel) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if s == "ctrl+c" {
		return m, tea.Quit
	}
	m.errLine = "" // a failed step is old news once the user acts again
	if m.prefixPending {
		// The second half of Cmd+S: S moves down, as M-S does. Anything else
		// after a prefix was meant for tmux, which a popup does not reach,
		// so it is dropped rather than typed.
		m.prefixPending = false
		if k.Type == tea.KeyRunes && !k.Alt && s == "S" {
			m = m.move(1)
		}
		return m, nil
	}
	if slices.Contains(m.prefixKeys, s) {
		m.prefixPending = true
		return m, nil
	}
	if m.panel != "" {
		switch k.Type {
		case tea.KeyLeft, tea.KeyEsc:
			return m.closePanel(), nil
		case tea.KeyBackspace, tea.KeyDelete:
			if m.query == "" {
				return m.closePanel(), nil
			}
		case tea.KeySpace:
			if m.query == "" {
				return m, nil
			}
		case tea.KeyRight:
			return m, nil
		case tea.KeyRunes:
			if k.Alt && s != "alt+S" {
				return m, nil // no session rows to jump to
			}
		}
	}
	switch k.Type {
	case tea.KeyRight:
		if it, ok := m.selectedItem(); ok && !it.isAction {
			m = m.openPanel(it.sess.Name)
		}
	case tea.KeyEsc:
		if m.query != "" {
			return m.setQuery(""), nil
		}
		return m, tea.Quit
	case tea.KeyEnter:
		return m.choose(m.sel)
	case tea.KeyCtrlR:
		// The lobby's ctrl+r. A chord is never query text, so it runs
		// rather than selecting; with no lobby there is no one to ask.
		if m.lobbyLive() {
			return m.run(switcherAction{kind: swActRestart})
		}
	case tea.KeyUp, tea.KeyShiftTab, tea.KeyCtrlP:
		m = m.move(-1)
	case tea.KeyDown, tea.KeyTab, tea.KeyCtrlN:
		m = m.move(1)
	case tea.KeyBackspace, tea.KeyDelete:
		// The Mac's delete key sends backspace; forward-delete is the same
		// gesture on keyboards that have one. On a fresh popup it goes back;
		// once anything was typed it only edits, and deleting past empty
		// does nothing.
		if m.query == "" && !m.typed {
			return m.run(switcherAction{kind: swActBack})
		}
		if r := []rune(m.query); len(r) > 0 {
			m = m.setQuery(string(r[:len(r)-1]))
		}
	case tea.KeySpace:
		// Cmd+S then Space is the way to the switchboard, so Space on an
		// empty query goes there; a query never starts with a space, and
		// within one it is a literal.
		if m.query == "" {
			return m.run(switcherAction{kind: swActSwitchboard})
		}
		m = m.setQuery(m.query + " ")
	case tea.KeyRunes:
		if !k.Alt {
			m = m.setQuery(m.query + string(k.Runes))
			break
		}
		// alt+S is M-S, the switcher's own key on Linux: down, as Cmd+S
		// (prefix S) is here. Alt+1…9 run session row 1–9; bare digits are
		// query text, since a PR number starts with one.
		if s == "alt+S" {
			m = m.move(1)
		} else if r := k.Runes; len(r) == 1 && r[0] >= '1' && r[0] <= '9' {
			if i := int(r[0] - '1'); i < len(m.rows()) {
				return m.choose(i)
			}
		}
	}
	return m, nil
}

var swFaint = lipgloss.NewStyle().Faint(true)

// switcherHeader is the popup's first line, up to the back hint.
const switcherHeader = "Switch — type to search sessions & actions · ␣ switchboard"

// header is the popup's first line as drawn: switcherHeader, then where ⌫
// goes when it goes anywhere, so the key says what it will do before it is
// pressed, then esc.
func (m switcherModel) header() string {
	if m.panel != "" {
		return m.panel + " — actions · type to filter · ← back · esc"
	}
	h := switcherHeader
	if t := m.backTarget(); t != "" {
		h += " · ⌫ back to " + t
	}
	return h + " · esc"
}

func (m switcherModel) View() string {
	w := m.width
	if w <= 0 {
		w = 80
	}
	head := []string{swFaint.Render(ansi.Truncate(m.header(), w, "…"))}
	if m.query != "" {
		head = append(head, ansi.Truncate("› "+m.query, w, "…"))
	}
	items := m.items()
	switch {
	case !m.loaded:
		head = append(head, "loading…")
	case m.query != "" && len(items) == 0:
		head = append(head, "no matches")
	case m.panel != "" && len(items) == 0:
		head = append(head, "no actions")
	case m.panel == "" && m.query == "" && !switcherHasOther(m.rows(), m.cur):
		head = append(head, "no other sessions")
	}
	var tail []string
	for _, e := range []string{m.pollErr, m.errLine} {
		if e != "" {
			tail = append(tail, ansi.Truncate("error: "+e, w, "…"))
		}
	}
	now := m.now()
	cols := m.columns(now, w)
	// With a query the rows come in two groups, each under a faint label;
	// a group with no rows has no label.
	var body []string
	selLine := 0
	for i, it := range items {
		if m.panel == "" && m.query != "" && (i == 0 || it.isAction != items[i-1].isAction) {
			label := "Sessions"
			if it.isAction {
				label = "Actions"
			}
			body = append(body, swFaint.Render(label))
		}
		if i == m.sel {
			selLine = len(body)
		}
		if it.isAction {
			body = append(body, m.renderAction(it.act, i == m.sel, w))
		} else {
			body = append(body, m.renderRow(i, it.sess, i == m.sel, now, w, cols))
		}
	}
	// bubbletea keeps only the last height lines of a taller view, which
	// would cut the header and possibly the selection: show a window of
	// lines that holds the selected one.
	first, last := 0, len(body)
	// The blocker area gives way in a popup too short to list a few rows
	// beside it.
	blocker := m.blockerArea(w)
	if m.height > 0 && m.height-len(head)-len(tail)-len(blocker) < 3 {
		blocker = nil
	}
	tail = append(blocker, tail...)
	if m.height > 0 {
		budget := max(m.height-len(head)-len(tail), 1)
		if last > budget {
			first = max(selLine-budget+1, 0)
			last = first + budget
		}
	}
	lines := append(head, body[first:last]...)
	lines = append(lines, tail...)
	return strings.Join(lines, "\n")
}

// renderAction draws an action row, its label lined up with the session
// names above it.
func (m switcherModel) renderAction(a switcherAction, selected bool, w int) string {
	// bar, digit column, emoji cell, space: as a session row's lead.
	text := " " + "  " + swPad("›", emojiCellW) + " " + a.label
	if a.hint != "" {
		text += "  " + swFaint.Render(a.hint)
	}
	line := ansi.Truncate(text, w, "…")
	if selected {
		return swHighlightRow(line, w)
	}
	return line
}

// switcherHasOther reports whether rows hold any session but current.
func switcherHasOther(rows []swSession, current string) bool {
	for _, r := range rows {
		if r.Name != current {
			return true
		}
	}
	return false
}

// switcherCols is the layout one render's rows share. prW is the PR column's
// width, 0 when it is not drawn; nameW is the width names pad to so the
// column lines up, used only with it.
type switcherCols struct{ nameW, prW int }

// switcherName is a row's name as drawn, "(here)" on the current session.
func (m switcherModel) switcherName(s swSession) string {
	if s.Name == m.cur {
		return s.Name + " (here)"
	}
	return s.Name
}

// switcherStateAge is a row's state cell: the lobby's state text, the defer
// mark, and how long it has been in that state.
func switcherStateAge(s swSession, now time.Time) string {
	return switcherStateCell(s, now, false)
}

// switcherStateCell is switcherStateAge with the defer mark optionally
// coloured; the width is the same either way.
func switcherStateCell(s swSession, now time.Time, colorDefer bool) string {
	state := swStateText(s.State)
	if mark := switcherDeferMark(s); mark != "" {
		if colorDefer {
			mark = swDeferStyle.Render(mark)
		}
		state += " " + mark
	}
	if !s.Since.IsZero() {
		state += " " + formatDuration(now.Sub(s.Since))
	}
	return state
}

// switcherDeferMark is the defer word a row's state cell carries, "" for none.
func switcherDeferMark(s swSession) string {
	switch {
	case s.Deferred && s.DeferWait:
		return "WAIT"
	case s.Deferred:
		return "DEFER"
	}
	return ""
}

// columns lays out the PR column for a w-wide popup: after the name, as in
// the lobby, and as wide as the widest PR cell (swPRCellText). It is
// fleet-wide, over every session and not just the filtered ones, so the
// column does not shift while the user types. It takes no room when no
// session has a PR, and it is dropped whole, not cut, when with it the
// longest name and state would no longer fit: those say which session a row
// is, the PR only helps.
func (m switcherModel) columns(now time.Time, w int) switcherCols {
	var c switcherCols
	stateW := 0
	for _, s := range m.all {
		c.prW = max(c.prW, lipgloss.Width(swPRCellText(s)))
		c.nameW = max(c.nameW, lipgloss.Width(m.switcherName(s)))
		stateW = max(stateW, lipgloss.Width(switcherStateAge(s, now)))
	}
	// bar, digit and space, emoji, space, name, PR column, gap, state
	if c.prW == 0 || 1+2+emojiCellW+1+c.nameW+1+c.prW+2+stateW > w {
		return switcherCols{}
	}
	return c
}

func (m switcherModel) renderRow(i int, s swSession, selected bool, now time.Time, w int, cols switcherCols) string {
	num := "  "
	if i < 9 {
		num = fmt.Sprintf("%d ", i+1)
	}
	detail := s.Topic
	if detail == "" {
		detail = s.Prompt
	}
	here := s.Name == m.cur
	name := m.switcherName(s)
	// Plain-text prefix first so truncation by display width is exact; the bar
	// is styled separately because it carries the project color.
	lead := num + emojiCell(s.Emoji) + " "
	// The defer mark takes the lobby's defer colour, so a parked row stands
	// out here as it does there. The current row stays plain: it is dimmed
	// whole, and a styled span would end the dimming early.
	rest := "  " + switcherStateCell(s, now, !here)
	if detail != "" {
		rest += "  " + detail
	}
	text := lead + name + rest
	bar := swNameStyle(s.Color, false).Render("▌")
	if cols.prW > 0 {
		// The PR cell keeps its colours, so the dimmed current row is
		// dimmed around it; ansi.Truncate keeps the styles it cuts through.
		pre, post := lead+swPad(name, cols.nameW)+" ", rest
		if here {
			pre, post = swFaint.Render(pre), swFaint.Render(post)
		}
		line := bar + ansi.Truncate(pre+swPRCell(s, cols.prW)+post, w-1, "…")
		if selected {
			return swHighlightRow(switcherArrowHint(line, w), w)
		}
		return line
	}
	text = ansi.Truncate(text, w-1, "…")
	line := bar + text
	if here {
		line = bar + swFaint.Render(text)
	}
	if selected {
		return swHighlightRow(switcherArrowHint(line, w), w)
	}
	return line
}

// switcherArrowHint ends a highlighted session row with a faint → at the
// right edge, the sign that → opens its actions. The row is cut to make
// room when it would reach the arrow.
func switcherArrowHint(line string, w int) string {
	if w < 4 {
		return line
	}
	if lipgloss.Width(line) > w-3 {
		line = ansi.Truncate(line, w-3, "…")
	}
	return line + strings.Repeat(" ", w-2-lipgloss.Width(line)) + swFaint.Render("→")
}

// switcherSwitch moves the popup's client to the named session. The "="
// prefix makes tmux match the name exactly rather than by prefix.
func switcherSwitch(client, target string) error {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	_, err := swTmux(ctx, "switch-client", "-c", client, "-t", "="+target)
	return switcherExecErr(err)
}

// switcherExecErr puts tmux's own explanation (its stderr, on one line) in
// front of a bare "exit status 1"; other errors pass through unchanged.
func switcherExecErr(err error) error {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return err
	}
	msg := strings.Join(strings.Fields(string(ee.Stderr)), " ")
	if msg == "" {
		return err
	}
	return fmt.Errorf("%s (%w)", msg, err)
}

// switcherRequestConduct is the conduct action: the same request a head's
// space leaves (conductRequestOption), which the lobby applies on its next
// poll. The lobby owns the mode; the popup only asks for a flip.
func switcherRequestConduct() error {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	_, err := swTmux(ctx, conductRequestArgs(time.Now())...)
	return switcherExecErr(err)
}

// switcherStamp refreshes the heartbeat the lobby's conductor reads.
func switcherStamp(ctx context.Context, client string, now time.Time) {
	_, _ = swTmux(ctx, "set-option", "-g", switcherOption, switcherHoldValue(client, now))
}

func switcherUnstamp() {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	_, _ = swTmux(ctx, "set-option", "-gu", switcherOption)
}

// switcherPollCmd stamps the hold and lists the fleet, the same three tmux
// listings the lobby's swPollCmd builds its snapshot from, plus last-attached.
func switcherPollCmd(client string, now func() time.Time) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
		defer cancel()
		switcherStamp(ctx, client, now())
		return switcherFetch(ctx, client)
	}
}

// switcherFetch lists the fleet for client: the lobby's three listings plus
// each session's last-attached time and the globals (switcherGlobalsFormat).
func switcherFetch(ctx context.Context, client string) switcherSnapMsg {
	sessOut, err := swTmux(ctx, "list-sessions", "-F", swSessionListFormat)
	if err != nil {
		return switcherSnapMsg{err: err}
	}
	paneOut, err := swTmux(ctx, "list-panes", "-a", "-F",
		"#{session_name}\t#{pane_id}\t#{pane_current_command}\t#{window_name}")
	if err != nil {
		return switcherSnapMsg{err: err}
	}
	clientOut, err := swTmux(ctx, "list-clients", "-F",
		"#{client_name}\t#{client_session}\t#{client_last_session}")
	if err != nil {
		return switcherSnapMsg{err: err}
	}
	lastOut, err := swTmux(ctx, "list-sessions", "-F", "#{session_name}\t#{session_last_attached}"+switcherGlobalsFormat+switcherDeferFormat)
	if err != nil {
		return switcherSnapMsg{err: err}
	}
	msg := switcherSnapshotFrom(sessOut, paneOut, clientOut, client, time.Now())
	msg.last = parseLastAttached(lastOut)
	msg.conduct, msg.prefixKeys = parseSwitcherGlobals(lastOut)
	// A log that cannot be read lists only the waited-on events.
	logged, _ := readEventLog(eventLogPath())
	recs := readSleepRecords(sleepRecordDir())
	msg.events = switcherEventsFrom(lastOut, recs, logged)
	msg.stayArmed = readStayArmed(stayArmDirFn(), time.Now())
	msg.sleepers = switcherSleepersFrom(recs, msg.sessions)
	msg.sleeperBlockers = switcherSleeperBlockers(recs)
	return msg
}

// switcherSnapshotFrom builds the popup's rows from the lobby's listings,
// with each PR's status as of now from the shared cache. A
// popup job has no TMUX_PANE, so buildSwSnapshot cannot spot the lobby by its
// pane; drop it by name instead, or it would lead the list (the conductor
// returns there constantly, so it is nearly always the most recently
// attached). It is an action instead: "Open switchboard", or Space.
func switcherSnapshotFrom(sessOut, paneOut, clientOut, client string, now time.Time) switcherSnapMsg {
	snap := buildSwSnapshot(sessOut, paneOut, clientOut, "")
	rows := make([]swSession, 0, len(snap.Sessions))
	for _, s := range snap.Sessions {
		if s.Name != swLobbySession {
			rows = append(rows, s)
		}
	}
	// The PR statuses the heads cache: file reads, never gh, so the popup
	// still opens at once. One not cached yet shows its number only.
	attachPRStatuses(rows, now)
	return switcherSnapMsg{sessions: rows, current: snap.Clients[client]}
}

// runSwitcher is the `switcher` subcommand, run inside tmux display-popup.
func runSwitcher(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("switcher", flag.ContinueOnError)
	fs.SetOutput(stderr)
	client := fs.String("client", "", "tmux client to switch (required)")
	theme := fs.String("theme", "", "tmux #{client_theme}: light, dark, or empty when unknown")
	open := fs.Bool("open", false, "size and open the popup that runs the switcher (the prefix S and M-S bindings' entry point)")
	prefix := fs.String("prefix", "", "space-separated key names of tmux's prefix keys, as the opener read them (switcherPrefixKeys)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *client == "" {
		fmt.Fprintln(stderr, "ondeck-head switcher: --client NAME is required")
		return 2
	}
	if *open {
		return runSwitcherOpen(*client, *theme, stderr)
	}
	switcherApplyTheme(*theme)
	// Always release the conductor, however the program ends.
	defer switcherUnstamp()
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	switcherStamp(ctx, *client, time.Now())
	cancel()
	m := newSwitcherModel(*client, nil)
	// The opener already read the prefix, so Cmd+S works inside the popup
	// before its own first listing lands.
	m.prefixKeys = strings.Fields(*prefix)
	m.clipboard = switcherHasClipboard()
	if _, err := tea.NewProgram(m).Run(); err != nil {
		fmt.Fprintf(stderr, "ondeck-head switcher: %v\n", err)
		return 1
	}
	return 0
}
