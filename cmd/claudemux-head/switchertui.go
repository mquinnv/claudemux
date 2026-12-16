package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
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
	errLine   string

	width, height int

	now      func() time.Time
	switchFn func(client, target string) error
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
	return switcherModel{client: client, now: time.Now, switchFn: fn, last: map[string]int64{}}
}

// rows is the filtered, visible list.
func (m switcherModel) rows() []swSession { return switcherFilter(m.all, m.filter) }

// applySnapshot installs a fresh listing, keeping the highlighted row by name.
// The first snapshot places the cursor via switcherStartIndex.
func (m switcherModel) applySnapshot(sessions []swSession, last map[string]int64, current string) (switcherModel, tea.Cmd) {
	prev := ""
	if vis := m.rows(); m.loaded && m.sel >= 0 && m.sel < len(vis) {
		prev = vis[m.sel].Name
	}
	m.all = switcherOrder(sessions, last, current)
	m.last, m.cur = last, current
	vis := m.rows()
	switch {
	case !m.loaded:
		m.sel = switcherStartIndex(vis, current)
	default:
		m.sel = 0
		for i, r := range vis {
			if r.Name == prev {
				m.sel = i
				break
			}
		}
	}
	m.loaded = true
	return m, nil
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
			return m, nil // keep the previous list; try again next tick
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
	if m.filtering {
		switch k.Type {
		case tea.KeyEsc:
			m.filter, m.filtering, m.sel = "", false, 0
		case tea.KeyEnter:
			return m.choose(m.sel)
		case tea.KeyBackspace:
			if r := []rune(m.filter); len(r) > 0 {
				m.filter = string(r[:len(r)-1])
			}
			m.sel = 0
		case tea.KeyUp, tea.KeyShiftTab:
			m = m.move(-1)
		case tea.KeyDown, tea.KeyTab:
			m = m.move(1)
		case tea.KeyRunes, tea.KeySpace:
			if !k.Alt {
				m.filter += string(k.Runes)
				m.sel = 0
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
	}
	return m, nil
}

var swFaint = lipgloss.NewStyle().Faint(true)

func (m switcherModel) View() string {
	w := m.width
	if w <= 0 {
		w = 80
	}
	var b strings.Builder
	b.WriteString(swFaint.Render(ansi.Truncate("Switch session — enter go · / filter · esc cancel", w, "…")))
	b.WriteString("\n")
	if m.filtering || m.filter != "" {
		b.WriteString(ansi.Truncate("/"+m.filter, w, "…") + "\n")
	}
	vis := m.rows()
	others := 0
	for _, r := range vis {
		if r.Name != m.cur {
			others++
		}
	}
	if others == 0 {
		b.WriteString("no other sessions\n")
	}
	now := m.now()
	for i, s := range vis {
		b.WriteString(m.renderRow(i, s, i == m.sel, now, w) + "\n")
	}
	if m.errLine != "" {
		b.WriteString(ansi.Truncate("error: "+m.errLine, w, "…") + "\n")
	}
	return b.String()
}

func (m switcherModel) renderRow(i int, s swSession, selected bool, now time.Time, w int) string {
	num := "  "
	if i < 9 {
		num = fmt.Sprintf("%d ", i+1)
	}
	state := swStateText(s.State)
	switch {
	case s.Deferred && s.DeferWait:
		state += " WAIT"
	case s.Deferred:
		state += " DEFER"
	}
	age := ""
	if !s.Since.IsZero() {
		age = " " + formatDuration(now.Sub(s.Since))
	}
	detail := s.Topic
	if detail == "" {
		detail = s.Prompt
	}
	here := s.Name == m.cur
	name := s.Name
	if here {
		name += " (here)"
	}
	// Plain-text prefix first so truncation by display width is exact; the bar
	// is styled separately because it carries the project color.
	text := num + emojiCell(s.Emoji) + " " + name + "  " + state + age
	if detail != "" {
		text += "  " + detail
	}
	text = ansi.Truncate(text, w-1, "…")
	bar := swNameStyle(s.Color, false).Render("▌")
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := swTmux(ctx, "switch-client", "-c", client, "-t", "="+target)
	return err
}

// switcherStamp refreshes the heartbeat the lobby's conductor reads.
func switcherStamp(ctx context.Context, client string, now time.Time) {
	_, _ = swTmux(ctx, "set-option", "-g", switcherOption, switcherHoldValue(client, now))
}

func switcherUnstamp() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = swTmux(ctx, "set-option", "-gu", switcherOption)
}

// switcherPollCmd stamps the hold and lists the fleet, the same three tmux
// listings the lobby's swPollCmd builds its snapshot from, plus last-attached.
func switcherPollCmd(client string, now func() time.Time) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		switcherStamp(ctx, client, now())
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
		snap := buildSwSnapshot(sessOut, paneOut, clientOut, os.Getenv("TMUX_PANE"))
		return switcherSnapMsg{sessions: snap.Sessions, last: parseLastAttached(lastOut), current: snap.Clients[client]}
	}
}

// runSwitcher is the `switcher` subcommand, run inside tmux display-popup.
func runSwitcher(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("switcher", flag.ContinueOnError)
	fs.SetOutput(stderr)
	client := fs.String("client", "", "tmux client to switch (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *client == "" {
		fmt.Fprintln(stderr, "claudemux-head switcher: --client NAME is required")
		return 2
	}
	// Always release the conductor, however the program ends.
	defer switcherUnstamp()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	switcherStamp(ctx, *client, time.Now())
	cancel()
	if _, err := tea.NewProgram(newSwitcherModel(*client, nil)).Run(); err != nil {
		fmt.Fprintf(stderr, "claudemux-head switcher: %v\n", err)
		return 1
	}
	return 0
}
