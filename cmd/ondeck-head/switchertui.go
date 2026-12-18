package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// switcherRefresh is both the listing cadence and the hold-heartbeat cadence;
// it must stay well under switcherHoldTTL.
const switcherRefresh = time.Second

// switcherModel is the popup's bubbletea model: a list of sessions to jump to,
// with the lobby's conductor held off by a heartbeat option while it lives.
type switcherModel struct {
	client string
	all    []swSession // ordered rows, unfiltered
	last   map[string]int64
	cur    string // session the client is on now
	sel    int    // index into rows()
	loaded bool

	filter    string
	filtering bool
	errLine   string // last failed switch; cleared by the next key
	pollErr   string // last failed listing; cleared by the next good one

	width, height int

	now      func() time.Time
	switchFn func(client, target string) error
	// newFn is `n`/`N`: ask the lobby for its new-session picker and go
	// there (switcherNewSession).
	newFn func(client string, accountsFirst bool) error
	// backFn is ⌫: go back to the previous session, telling the lobby which
	// session is being left so its conductor does not snooze it
	// (switcherBack).
	backFn func(client, left, target string) error
}

type switcherSnapMsg struct {
	sessions []swSession
	last     map[string]int64
	current  string
	err      error
}

type switcherTickMsg struct{}

func newSwitcherModel(client string, fn func(client, target string) error) switcherModel {
	if fn == nil {
		fn = switcherSwitch
	}
	return switcherModel{client: client, now: time.Now, switchFn: fn, newFn: switcherNewSession, backFn: switcherBack, last: map[string]int64{}}
}

// rows is the filtered, visible list.
func (m switcherModel) rows() []swSession { return switcherFilter(m.all, m.filter) }

// applySnapshot installs a fresh listing, keeping the highlighted row by name.
// The first snapshot places the cursor via switcherStartIndex.
func (m switcherModel) applySnapshot(sessions []swSession, last map[string]int64, current string) (switcherModel, tea.Cmd) {
	prev := m.selectedName()
	m.all = switcherOrder(sessions, last, current)
	m.last, m.cur = last, current
	if !m.loaded {
		m.sel = switcherStartIndex(m.rows(), current)
	} else {
		m = m.reselect(prev)
	}
	m.loaded = true
	m.pollErr = ""
	return m, nil
}

// backTarget is where ⌫ goes: the session the client was on before this
// one, which is the first row after the current one in last-attached order
// (the lobby is never a row). It reads the unfiltered list, so a filter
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

// selectedName is the highlighted row's session, or "" when none is.
func (m switcherModel) selectedName() string {
	if vis := m.rows(); m.sel >= 0 && m.sel < len(vis) {
		return vis[m.sel].Name
	}
	return ""
}

// reselect points the cursor at the row named prev after the visible rows
// changed (refresh or filter edit). If that row is gone it falls back to the
// first row that is not the current session, since Enter there is a no-op.
func (m switcherModel) reselect(prev string) switcherModel {
	vis := m.rows()
	fallback := -1
	for i, r := range vis {
		if r.Name == prev && prev != "" {
			m.sel = i
			return m
		}
		if fallback < 0 && r.Name != m.cur {
			fallback = i
		}
	}
	m.sel = max(fallback, 0)
	return m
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
		return m.applySnapshot(msg.sessions, msg.last, msg.current)
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m switcherModel) move(d int) switcherModel {
	if n := len(m.rows()); n > 0 {
		m.sel = ((m.sel+d)%n + n) % n
	}
	return m
}

// choose switches to visible row i. Success quits the popup; failure keeps it
// open with the error shown. An out-of-range i is a no-op.
func (m switcherModel) choose(i int) (switcherModel, tea.Cmd) {
	vis := m.rows()
	if i < 0 || i >= len(vis) || vis[i].Name == m.cur {
		return m, nil
	}
	if err := m.switchFn(m.client, vis[i].Name); err != nil {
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
	m.errLine = "" // a failed switch is old news once the user acts again
	if m.filtering {
		prev := m.selectedName()
		switch k.Type {
		case tea.KeyEsc:
			m.filter, m.filtering = "", false
			m = m.reselect(prev)
		case tea.KeyEnter:
			return m.choose(m.sel)
		case tea.KeyBackspace:
			if r := []rune(m.filter); len(r) > 0 {
				m.filter = string(r[:len(r)-1])
			}
			m = m.reselect(prev)
		case tea.KeyUp, tea.KeyShiftTab:
			m = m.move(-1)
		case tea.KeyDown, tea.KeyTab:
			m = m.move(1)
		case tea.KeyRunes, tea.KeySpace:
			if !k.Alt {
				m.filter += string(k.Runes)
				m = m.reselect(prev)
			} else if s == "alt+S" {
				m = m.move(1)
			}
		}
		return m, nil
	}
	switch s {
	case "esc", "q":
		return m, tea.Quit
	case "enter":
		return m.choose(m.sel)
	case "j", "down", "tab", "alt+S":
		m = m.move(1)
	case "k", "up", "shift+tab":
		m = m.move(-1)
	case "/":
		m.filtering = true
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		return m.choose(int(s[0] - '1'))
	case "n", "N":
		if err := m.newFn(m.client, s == "N"); err != nil {
			m.errLine = err.Error()
			return m, nil
		}
		return m, tea.Quit
	case "backspace", "delete":
		// The Mac's delete key sends backspace; forward-delete is the same
		// gesture on keyboards that have one. While filtering, the branch
		// above owns backspace and it edits the filter.
		target := m.backTarget()
		if target == "" {
			return m, nil
		}
		if err := m.backFn(m.client, m.cur, target); err != nil {
			m.errLine = err.Error()
			return m, nil
		}
		return m, tea.Quit
	}
	return m, nil
}

var swFaint = lipgloss.NewStyle().Faint(true)

// switcherHeader is the popup's first line.
const switcherHeader = "Switch session — enter go · / filter · n new · esc cancel"

// header is the popup's first line as drawn: switcherHeader, then where ⌫
// goes when it goes anywhere, so the key says what it will do before it is
// pressed.
func (m switcherModel) header() string {
	if t := m.backTarget(); t != "" {
		return switcherHeader + " · ⌫ back to " + t
	}
	return switcherHeader
}

func (m switcherModel) View() string {
	w := m.width
	if w <= 0 {
		w = 80
	}
	head := []string{swFaint.Render(ansi.Truncate(m.header(), w, "…"))}
	if m.filtering || m.filter != "" {
		head = append(head, ansi.Truncate("/"+m.filter, w, "…"))
	}
	vis := m.rows()
	switch {
	case !m.loaded:
		head = append(head, "loading…")
	case !switcherHasOther(vis, m.cur):
		head = append(head, "no other sessions")
	}
	var tail []string
	for _, e := range []string{m.pollErr, m.errLine} {
		if e != "" {
			tail = append(tail, ansi.Truncate("error: "+e, w, "…"))
		}
	}
	// bubbletea keeps only the last height lines of a taller view, which
	// would cut the header and possibly the selection: show a window of rows
	// that holds the selected one.
	first, last := 0, len(vis)
	if m.height > 0 {
		budget := max(m.height-len(head)-len(tail), 1)
		if last > budget {
			first = max(m.sel-budget+1, 0)
			last = first + budget
		}
	}
	now := m.now()
	cols := m.columns(now, w)
	lines := head
	for i := first; i < last; i++ {
		lines = append(lines, m.renderRow(i, vis[i], i == m.sel, now, w, cols))
	}
	lines = append(lines, tail...)
	return strings.Join(lines, "\n")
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
			return swHighlightRow(line, w)
		}
		return line
	}
	text = ansi.Truncate(text, w-1, "…")
	line := bar + text
	if here {
		line = bar + swFaint.Render(text)
	}
	if selected {
		return swHighlightRow(line, w)
	}
	return line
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
// each session's last-attached time.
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
	lastOut, err := swTmux(ctx, "list-sessions", "-F", "#{session_name}\t#{session_last_attached}")
	if err != nil {
		return switcherSnapMsg{err: err}
	}
	msg := switcherSnapshotFrom(sessOut, paneOut, clientOut, client, time.Now())
	msg.last = parseLastAttached(lastOut)
	return msg
}

// switcherSnapshotFrom builds the popup's rows from the lobby's listings,
// with each PR's status as of now from the shared cache. A
// popup job has no TMUX_PANE, so buildSwSnapshot cannot spot the lobby by its
// pane; drop it by name instead, or it would lead the list (Cmd+S visits it
// constantly, so it is nearly always the most recently attached).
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
	open := fs.Bool("open", false, "size and open the popup that runs the switcher (the M-S binding's entry point)")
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
	if _, err := tea.NewProgram(newSwitcherModel(*client, nil)).Run(); err != nil {
		fmt.Fprintf(stderr, "ondeck-head switcher: %v\n", err)
		return 1
	}
	return 0
}
