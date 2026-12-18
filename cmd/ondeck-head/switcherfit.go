package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// The switcher's popup is opened by `switcher --open`, run from the prefix S
// (Cmd+S) and M-S key bindings, rather than by the bindings themselves. tmux
// cannot resize a popup once it is open, so a fixed 80%x60% box left two or
// three short rows stranded in a corner of an empty grey rectangle. The opener lists the
// sessions first, measures the rows exactly as the popup will draw them, and
// asks for a box that fits — tmux centers it — then the popup's own switcher
// takes over the list from its first poll.

const (
	// switcherPopupMargin is what the box leaves of the client on each axis,
	// so even a fleet too big for the screen still reads as a popup.
	switcherPopupMargin = 4
	// switcherPopupHMargin is the height margin: rows are the scarcer axis,
	// and the view scrolls, so it gives up less of it.
	switcherPopupHMargin = 2
	switcherPopupMinW    = 40
	switcherPopupMinH    = 5
)

// switcherContentWidth is the widest line the popup will draw for m,
// unselected and untruncated: the header, every session row and every
// action row (shown only once the user types, but the box cannot grow then).
func switcherContentWidth(m switcherModel) int {
	const wide = 1 << 12
	w := lipgloss.Width(m.header())
	now := m.now()
	cols := m.columns(now, wide)
	for i, s := range m.rows() {
		w = max(w, lipgloss.Width(m.renderRow(i, s, false, now, wide, cols)))
	}
	for _, a := range m.actions() {
		w = max(w, lipgloss.Width(m.renderAction(a, false, wide)))
	}
	return w
}

// switcherPopupSize is the popup's -w/-h for m in a clientW x clientH client:
// the content plus the border and a little slack, capped to the client less a
// margin and floored to a usable minimum. A zero client size (unknown)
// applies the floor only.
//
// tmux cannot resize a popup, so the height holds the tallest list typing
// can produce, not the list as it opens: every session but one (a query
// matching all of them and an action too is rare, and the view scrolls)
// plus every action, under the two group labels; or every session, with no
// query, if that is taller.
func switcherPopupSize(m switcherModel, clientW, clientH int) (w, h int) {
	// border, plus two columns of slack: an age that ticks from 9:59 to
	// 10:00 while the popup is open must not cut its row short.
	w = switcherContentWidth(m) + 2 + 2
	// header, list, a line for the query, border. The list must also hold
	// what typing can show: every action under its label, plus a Sessions
	// label and one match above them. Past that the view scrolls to the
	// selection, so a big fleet does not open with the actions' worth of
	// empty rows under it.
	n := len(m.rows())
	if a := len(m.actions()); a > 0 {
		n = max(n, a+3)
	}
	h = 1 + n + 1 + 2
	if !m.loaded || !switcherHasOther(m.rows(), m.cur) {
		h++ // the "loading…" / "no other sessions" line
	}
	if clientW > 0 {
		w = min(w, clientW-switcherPopupMargin)
	}
	w = max(w, switcherPopupMinW)
	h += m.blockerRoom(w - 2) // wrapped to the width inside the border
	if clientH > 0 {
		h = min(h, clientH-switcherPopupHMargin)
	}
	return w, max(h, switcherPopupMinH)
}

// switcherPopupArgs is the tmux argv that opens the switcher's popup on
// client. -s/-S bg=terminal draw it, border included, in the terminal's own
// colors: tmux's popup-style and popup-border-style default to the theme's
// dark grey, which on a light terminal turns the whole box grey. It has to
// be `terminal`, not `default`: in a popup style, default means inherit the
// popup-style, which is that same grey. The theme
// rides along so the switcher inside can pick light or dark colors without
// asking a terminal that a popup cannot reliably reach. So do the prefix
// keys (switcherPrefixKeys), so Cmd+S pressed again inside the popup moves
// down from the first frame.
func switcherPopupArgs(self, client, theme string, prefixKeys []string, w, h int) []string {
	cmd := swShellQuote(self) + " switcher --client " + swShellQuote(client) + " --theme " + swShellQuote(theme) +
		" --prefix " + swShellQuote(strings.Join(prefixKeys, " "))
	return []string{
		"display-popup", "-c", client,
		"-s", "bg=terminal,fg=terminal",
		"-S", "bg=terminal",
		"-w", strconv.Itoa(w), "-h", strconv.Itoa(h),
		"-T", " sessions ",
		"-E", cmd,
	}
}

// switcherApplyTheme sets lipgloss's light/dark guess from tmux's
// #{client_theme}. Anything but "light" or "dark" (an older tmux, an
// undetected terminal) leaves lipgloss's own guess in place.
func switcherApplyTheme(theme string) {
	switch theme {
	case "light":
		lipgloss.SetHasDarkBackground(false)
	case "dark":
		lipgloss.SetHasDarkBackground(true)
	}
}

// parseClientSize reads `#{client_width}\t#{client_height}`; 0x0 when it
// does not parse.
func parseClientSize(out string) (w, h int) {
	ws, hs, ok := strings.Cut(strings.TrimSpace(out), "\t")
	if !ok {
		return 0, 0
	}
	w, errW := strconv.Atoi(ws)
	h, errH := strconv.Atoi(hs)
	if errW != nil || errH != nil {
		return 0, 0
	}
	return w, h
}

// runSwitcherOpen is `switcher --open`: size the popup to the fleet and open
// it on client. A failed listing still opens the popup, at the minimum size,
// so the key never silently does nothing; the switcher inside reports the
// error on its own first poll.
func runSwitcherOpen(client, theme string, stderr io.Writer) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "ondeck-head switcher: %v\n", err)
		return 1
	}
	switcherApplyTheme(theme)
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	m := newSwitcherModel(client, nil)
	if msg := switcherFetch(ctx, client); msg.err == nil {
		m, _ = m.applyMsg(msg)
	}
	var cw, ch int
	if out, err := swTmux(ctx, "display-message", "-p", "-c", client, "#{client_width}\t#{client_height}"); err == nil {
		cw, ch = parseClientSize(out)
	}
	w, h := switcherPopupSize(m, cw, ch)
	// No deadline on the popup itself: whether tmux's command client returns
	// at once or waits for the popup to close, killing it on a timer would
	// only lose the error message, never close the popup.
	if out, err := exec.Command("tmux", switcherPopupArgs(self, client, theme, m.prefixKeys, w, h)...).CombinedOutput(); err != nil {
		fmt.Fprintf(stderr, "ondeck-head switcher: display-popup: %v: %s\n", err, strings.TrimSpace(string(out)))
		return 1
	}
	return 0
}
