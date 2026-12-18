package main

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The lobby's new-session picker (`n`, `N`). It used to be a bare text
// prompt: type a path or zoxide query, enter. Now it lists the same projects
// the phone remote's New picker does (listRemoteProjects over
// launch.project_dirs), filters them as you type, and, when more than one
// Claude account is configured, lets you choose which account the session
// runs on — the reason it exists: with the default account at its usage
// limit, the only way to start a session on another one used to be a shell.
//
// m.creating still means "the picker is open" and m.createInput is still the
// typed text (now the filter), so every gate that holds the conductor, the
// poll-driven restart and the preview off while the prompt is open keeps
// working unchanged. When the filter matches no project, enter falls back to
// the old behaviour and hands the typed text to the launcher as a query, so
// a path, a project outside the roots or a zoxide query still works.

// swNewPicker is the picker's own state; the zero value is a closed picker.
type swNewPicker struct {
	// projects is the listing, read once when the picker opens (a quick dir
	// scan, but still filesystem work that has no business in every
	// keystroke). matches indexes into it in display order for the current
	// filter; cursor indexes into matches.
	projects []remoteProject
	matches  []int
	cursor   int
	// account is the chosen account, "" for "project default": no -a flag,
	// so the launcher picks the project's claude_account or
	// claude.default_account exactly as on the command line.
	account string
	// why records, at open, why account was preselected (the default was
	// maxed, or it is the least used). It drives the note after the account.
	why preselectWhy
	// accountsFocus is `N`'s first step: the account list has the keys
	// until enter picks one. acctCursor indexes swNewPickChoices.
	accountsFocus bool
	acctCursor    int
}

// swNewPickChoices is the account cycle: "" (project default) and then every
// configured account, in ClaudeConfig.Names order.
func swNewPickChoices(cc ClaudeConfig) []string {
	return append([]string{""}, cc.Names()...)
}

// swFilterProjects returns the indexes of projects whose name contains query
// (case-insensitive), name-prefix matches first, then the rest, each run in
// listing order so the result is deterministic and grouped as the listing
// is. An empty (or blank) query matches every project, in listing order.
func swFilterProjects(projects []remoteProject, query string) []int {
	q := strings.ToLower(strings.TrimSpace(query))
	var prefix, other []int
	for i, p := range projects {
		n := strings.ToLower(p.Name)
		switch {
		case q == "" || strings.HasPrefix(n, q):
			prefix = append(prefix, i)
		case strings.Contains(n, q):
			other = append(other, i)
		}
	}
	return append(prefix, other...)
}

// swAccountMaxed reports whether an account's meters say it is at its limit
// (rateLimitsMaxed on its cached rate limits). Unknown meters (no readable
// cache) are not maxed — we cannot say, and refusing to pick an account on
// no evidence would be worse.
func swAccountMaxed(a *swAccountMeters, now time.Time) bool {
	return a != nil && rateLimitsMaxed(a.rateLimits, a.rateOK, now)
}

// rateLimitsMaxed is the maxed rule on raw rate-limit facts: the five-hour or
// the weekly window at 100% and not yet reset. It is the same per-window test
// (exhaustedWindow) the prepaid-credit gauges use to decide a budget is
// spent; per-model weekly rows are left out, since one model's cap does not
// stop a session from starting. ok false (no readable cache) is not maxed.
// The lobby (from its meters) and the phone remote (from the facts the lobby
// publishes) both decide through this, so they agree on what "maxed" means.
func rateLimitsMaxed(rl RateLimits, ok bool, now time.Time) bool {
	return ok && (exhaustedWindow(rl.FiveHour, now) || exhaustedWindow(rl.SevenDay, now))
}

// acctMeterState is what the preselect rule needs to know about one account.
type acctMeterState int

const (
	acctUnknown acctMeterState = iota // no readable rate-limit cache
	acctFree                          // meters read, not maxed
	acctMaxed                         // meters read, at a limit
)

// acctStateOf folds rate-limit facts into an acctMeterState.
func acctStateOf(rl RateLimits, ok bool, now time.Time) acctMeterState {
	switch {
	case !ok:
		return acctUnknown
	case rateLimitsMaxed(rl, ok, now):
		return acctMaxed
	}
	return acctFree
}

// preselectWhy says why a picker preselected what it did, for the note
// beside the account line.
type preselectWhy int

const (
	preselectNone         preselectWhy = iota // nothing worth a note
	preselectDefaultMaxed                     // project mode: the default is maxed
	preselectLeastUsed                        // least_used mode: not the default
)

// preselectAccount is the account a new-session picker starts on, shared by
// the lobby's picker and the phone remote's so the two can't drift.
// In least_used mode it is leastUsedAccount, with preselectLeastUsed when
// that is not the default account.
// In project mode it is normally "" (the project default). When cc's default
// account is maxed it is the first other account (in cc.Names order) known
// not to be maxed, else the first whose meters are unknown, else still "" --
// there is nothing better to offer -- with preselectDefaultMaxed for the
// "(default maxed)" note. Single-account configs never preselect: there is
// no other account to move to.
func preselectAccount(cc ClaudeConfig, meter func(name string) acctMeter) (account string, why preselectWhy) {
	if !cc.Multi() {
		return "", preselectNone
	}
	def := cc.Default()
	if cc.LeastUsed() {
		best := leastUsedAccount(cc, meter)
		if best != def {
			return best, preselectLeastUsed
		}
		return best, preselectNone
	}
	if meter(def).State != acctMaxed {
		return "", preselectNone
	}
	unknown := ""
	for _, n := range cc.Names() {
		if n == def {
			continue
		}
		switch meter(n).State {
		case acctFree:
			return n, preselectDefaultMaxed
		case acctUnknown:
			if unknown == "" {
				unknown = n
			}
		}
	}
	return unknown, preselectDefaultMaxed
}

// swPreselectAccount is preselectAccount over the lobby's own meters.
func (m *swModel) swPreselectAccount(now time.Time) (account string, why preselectWhy) {
	return preselectAccount(m.claude, func(n string) acctMeter {
		a := m.meters(n)
		if a == nil {
			return acctMeter{}
		}
		return acctMeterOf(a.rateLimits, a.rateOK, now)
	})
}

// openNewPicker opens the picker: `n` with accountsFirst false, `N` with it
// true (in single-account mode `N` is just `n`, there is nothing to choose).
// The project listing is read here, once.
func (m *swModel) openNewPicker(accountsFirst bool, now time.Time) {
	m.creating = true
	m.createInput = ""
	m.createErr = ""
	m.createErrReopen = false
	p := swNewPicker{projects: listRemoteProjects(m.projectDirs)}
	p.account, p.why = m.swPreselectAccount(now)
	if accountsFirst && m.claude.Multi() {
		p.accountsFocus = true
		// Start on the preselection, so enter alone takes the suggestion.
		for i, c := range swNewPickChoices(m.claude) {
			if c == p.account {
				p.acctCursor = i
			}
		}
	}
	p.matches = swFilterProjects(p.projects, "")
	m.newPick = p
}

// closeNewPicker leaves the picker, resetting it so the next one starts clean.
func (m *swModel) closeNewPicker() {
	m.creating = false
	m.createInput = ""
	m.newPick = swNewPicker{}
}

// refilter recomputes the matches for the current input and puts the
// highlight back on the best one: a changed filter makes the old position
// meaningless.
func (m *swModel) refilter() {
	m.newPick.matches = swFilterProjects(m.newPick.projects, m.createInput)
	m.newPick.cursor = 0
}

// cycleAccount moves the account choice by step through swNewPickChoices,
// wrapping. A no-op in single-account mode, where there is no account line.
func (m *swModel) cycleAccount(step int) {
	if !m.claude.Multi() {
		return
	}
	choices := swNewPickChoices(m.claude)
	i := 0
	for j, c := range choices {
		if c == m.newPick.account {
			i = j
		}
	}
	i = (i + step + len(choices)) % len(choices)
	m.newPick.account = choices[i]
}

// newPickKey is a key while the picker is open.
func (m swModel) newPickKey(msg tea.KeyMsg) (swModel, tea.Cmd) {
	p := &m.newPick
	key := msg.String()
	if key == "esc" || key == "ctrl+c" {
		m.closeNewPicker()
		return m, nil
	}
	if p.accountsFocus {
		n := len(swNewPickChoices(m.claude))
		switch key {
		case "up", "ctrl+p", "k", "shift+tab":
			p.acctCursor = (p.acctCursor - 1 + n) % n
		case "down", "ctrl+n", "j", "tab":
			p.acctCursor = (p.acctCursor + 1) % n
		case "enter":
			p.account = swNewPickChoices(m.claude)[p.acctCursor]
			p.accountsFocus = false
		}
		return m, nil
	}
	switch key {
	case "enter":
		target := ""
		if len(p.matches) > 0 {
			target = p.projects[p.matches[p.cursor]].Path
		} else {
			// Nothing listed matches: the old prompt's behaviour, the typed
			// text resolved by the launcher (a path, a zoxide query, a
			// project outside the roots).
			target = strings.TrimSpace(m.createInput)
		}
		account := p.account
		m.closeNewPicker()
		if target == "" {
			return m, nil
		}
		m.createBusy = true
		m.createErr = ""
		m.createErrReopen = false
		return m, swCreateCmd(target, account)
	case "up", "ctrl+p":
		if p.cursor > 0 {
			p.cursor--
		}
	case "down", "ctrl+n":
		if p.cursor < len(p.matches)-1 {
			p.cursor++
		}
	case "tab":
		m.cycleAccount(1)
	case "shift+tab":
		m.cycleAccount(-1)
	case "backspace":
		if r := []rune(m.createInput); len(r) > 0 {
			m.createInput = string(r[:len(r)-1])
			m.refilter()
		}
	default:
		// Only literal text lands in the filter — navigation chords and
		// function keys are ignored rather than typed. Space is its own key
		// type in Bubble Tea, and a zoxide query can legitimately contain
		// one, so j, k, q and space are all just text here.
		switch {
		case msg.Type == tea.KeyRunes && !msg.Alt:
			m.createInput += string(msg.Runes)
			m.refilter()
		case msg.Type == tea.KeySpace:
			m.createInput += " "
			m.refilter()
		}
	}
	return m, nil
}

// swWindowPct is a window's used percent as the picker shows it: 0 once the
// window has reset, since the cached figure then describes a spent window,
// not the one the new session would draw on.
func swWindowPct(w Window, now time.Time) int {
	if !w.ResetsAt.IsZero() && !w.ResetsAt.After(now) {
		return 0
	}
	return w.UsedPercent
}

// accountUsage is the short usage text after an account's badge: the same
// five-hour and weekly figures the meter rows draw, "maxed" when
// swAccountMaxed says so, "no meters" when its cache is unreadable.
func (m swModel) accountUsage(name string, now time.Time) string {
	a := m.meters(name)
	if a == nil || !a.rateOK {
		return "no meters"
	}
	fh := fmt.Sprintf("5h %d%%", swWindowPct(a.rateLimits.FiveHour, now))
	if fiveHourOff(a.rateLimits) {
		fh = "5h off"
	}
	s := fmt.Sprintf("%s · wk %d%%", fh, swWindowPct(a.rateLimits.SevenDay, now))
	if swAccountMaxed(a, now) {
		s += " · maxed"
	}
	return s
}

// accountChoiceText renders one account choice: "project default", or the
// account's colour badge and usage.
func (m swModel) accountChoiceText(name string, now time.Time) string {
	if name == "" {
		if m.claude.LeastUsed() {
			return "auto (least used)"
		}
		return "project default"
	}
	return accountBadge(m.claude.Label(name), accountColor(m.claude, name)) + swStatusStyle.Render(m.accountUsage(name, now))
}

// newPickAccountLine is the picker's account line, "" in single-account mode.
func (m swModel) newPickAccountLine(now time.Time) string {
	if !m.claude.Multi() {
		return ""
	}
	line := "account: " + m.accountChoiceText(m.newPick.account, now)
	switch m.newPick.why {
	case preselectDefaultMaxed:
		line += swWaitStyle.Render("  (default maxed)")
	case preselectLeastUsed:
		line += swWaitStyle.Render("  (least used)")
	}
	return line
}

// newPickRowsBudget is how many list rows the picker may draw below the
// chrome View puts around it: title, meter rows, the blank line above the
// picker, the account line, and the blank + status + footer below. An
// unknown height gets a fixed modest window.
func (m swModel) newPickRowsBudget() int {
	if m.height <= 0 {
		return 15
	}
	used := 1 + m.meterRows() + 1 + 3
	if m.claude.Multi() {
		used++
	}
	return max(1, m.height-used)
}

// swPickWindow is the [start, end) slice of n rows to draw in rows lines
// with cursor visible: the cursor centred where it can be, clamped at the
// ends. Stateless, so View needs no scroll offset kept in step with Update.
func swPickWindow(n, rows, cursor int) (start, end int) {
	if n <= rows {
		return 0, n
	}
	start = min(max(0, cursor-rows/2), n-rows)
	return start, start + rows
}

// newPickLines is the picker body View draws between the meters and the
// status line: the account line (multi-account), then the account choices
// while `N` has the focus there, else the filtered projects.
func (m swModel) newPickLines(now time.Time) []string {
	p := m.newPick
	var lines []string
	if l := m.newPickAccountLine(now); l != "" {
		lines = append(lines, l)
	}
	rows := m.newPickRowsBudget()
	cur := func(on bool) string {
		if on {
			return "▸ "
		}
		return "  "
	}
	if p.accountsFocus {
		choices := swNewPickChoices(m.claude)
		start, end := swPickWindow(len(choices), rows, p.acctCursor)
		for i := start; i < end; i++ {
			lines = append(lines, cur(i == p.acctCursor)+m.accountChoiceText(choices[i], now))
		}
		return m.clipPickLines(lines)
	}
	switch {
	case len(p.projects) == 0:
		lines = append(lines, swStatusStyle.Render("no projects under launch.project_dirs — type a path, project name or zoxide query"))
	case len(p.matches) == 0:
		lines = append(lines, swStatusStyle.Render(fmt.Sprintf("no project matches — enter launches %q as a query", strings.TrimSpace(m.createInput))))
	default:
		nameW := 0
		for _, i := range p.matches {
			nameW = max(nameW, len([]rune(p.projects[i].Name)))
		}
		nameW = min(nameW, swNameColW)
		var above, below int
		start, end := 0, len(p.matches)
		if len(p.matches) > rows {
			// One row goes to the "more" line, as the fleet list does.
			start, end = swPickWindow(len(p.matches), max(1, rows-1), p.cursor)
			above, below = start, len(p.matches)-end
		}
		for k := start; k < end; k++ {
			pr := p.projects[p.matches[k]]
			name := swPad(truncateRunes(pr.Name, nameW), nameW)
			if k == p.cursor {
				name = swTitleStyle.Render(name)
			}
			lines = append(lines, cur(k == p.cursor)+name+"  "+swStatusStyle.Render(pr.Group))
		}
		if more := swMoreText(above, below); more != "" {
			lines = append(lines, swStatusStyle.Render(more))
		}
	}
	return m.clipPickLines(lines)
}

func (m swModel) clipPickLines(lines []string) []string {
	if m.width > 0 {
		for i, l := range lines {
			lines[i] = clipLine(l, m.width)
		}
	}
	return lines
}

// newPickFooter is the footer's key legend while the picker is open.
func (m swModel) newPickFooter() string {
	if m.newPick.accountsFocus {
		return "↑↓ account · enter choose · esc cancel"
	}
	s := "type to filter · ↑↓ select · enter create"
	if m.claude.Multi() {
		s += " · tab account"
	}
	return s + " · esc cancel"
}
