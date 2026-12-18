package main

import (
	"sort"
	"strings"
	"unicode"
)

// The switcher is a command palette: whatever the user types narrows one list
// that holds both sessions and actions, the way Cmd+K does in most apps. The
// keys that used to be commands (n, N, j, k, digits, /) are query text now,
// so the actions they ran are rows the query finds instead: `n` turns up
// "New session" at the top. This file is the matching and the actions; the
// keys and drawing stay in switchertui.go.

// Fuzzy-match weights. Every matched rune scores swFuzzyHit; one that starts a
// word (or follows a lower-to-upper case change) adds swFuzzyWordStart, more
// at the very start of the text; one right after the previous match adds
// swFuzzyRun. So "nse" prefers "New session" (two word starts and a run)
// over the same letters scattered inside one word.
const (
	swFuzzyHit       = 1
	swFuzzyWordStart = 8
	swFuzzyTextStart = 4
	swFuzzyRun       = 6
)

// swFuzzyScore matches pattern against text as a case-insensitive
// subsequence, ignoring whitespace in the pattern, and scores the best
// alignment, not just the leftmost one: "sw" in "s-w swap" scores the run in
// "swap". ok=false when pattern is not a subsequence of text. An empty
// pattern matches everything with score 0.
func swFuzzyScore(pattern, text string) (score int, ok bool) {
	var p []rune
	for _, r := range pattern {
		if !unicode.IsSpace(r) {
			p = append(p, unicode.ToLower(r))
		}
	}
	if len(p) == 0 {
		return 0, true
	}
	t := []rune(text)
	if len(p) > len(t) {
		return 0, false
	}
	lower := make([]rune, len(t))
	for i, r := range t {
		lower[i] = unicode.ToLower(r)
	}
	// best[j] is the best score of the pattern so far with its last rune
	// matched at text position j; none where it cannot be.
	const none = -1 << 30
	best := make([]int, len(t))
	next := make([]int, len(t))
	for j := range best {
		best[j] = none
		if lower[j] == p[0] {
			best[j] = swFuzzyHit + swFuzzyBonus(t, j)
		}
	}
	for i := 1; i < len(p); i++ {
		// before is the best of best[0..j-2]: an earlier match with a gap.
		before := none
		for j := range t {
			next[j] = none
			if j >= 2 && best[j-2] > before {
				before = best[j-2]
			}
			if lower[j] != p[i] {
				continue
			}
			prev := before
			if j >= 1 && best[j-1] != none && best[j-1]+swFuzzyRun > prev {
				prev = best[j-1] + swFuzzyRun
			}
			if prev == none {
				continue
			}
			next[j] = prev + swFuzzyHit + swFuzzyBonus(t, j)
		}
		best, next = next, best
	}
	score = none
	for _, s := range best {
		score = max(score, s)
	}
	return score, score != none
}

// swFuzzyBonus is what matching at t[j] is worth beyond the hit itself.
func swFuzzyBonus(t []rune, j int) int {
	if j == 0 {
		return swFuzzyWordStart + swFuzzyTextStart
	}
	prev, cur := t[j-1], t[j]
	if !unicode.IsLetter(prev) && !unicode.IsDigit(prev) {
		return swFuzzyWordStart
	}
	if unicode.IsLower(prev) && unicode.IsUpper(cur) {
		return swFuzzyWordStart
	}
	return 0
}

// Session scores. A fuzzy name match is worth swNameBase plus its fuzzy
// score; a topic or last-prompt substring swTextScore, below any name match,
// so a session called what you typed outranks one that only mentions it. A
// PR number outranks everything: "311" means that PR, not a name with a 3
// and two 1s in it.
const (
	swNameBase     = 10
	swTextScore    = 5
	swPRExactScore = 1000
	swPRPrefixScr  = 900
	// swActionKeyScore is an action whose key was typed (switcherAction.keys):
	// ahead of any name match, so a session starting with x cannot take `x`
	// from End. One more letter and it is a search again.
	swActionKeyScore = 500
)

// switcherSessionScore scores s against query; -1 for no match.
func switcherSessionScore(s swSession, query string) int {
	switch swFindPRRank(s.PRNumber, query) {
	case 0:
		return swPRExactScore
	case 1:
		return swPRPrefixScr
	case 3: // a bare "#": every session with a PR, none ahead of another
		return swTextScore
	}
	if f, ok := swFuzzyScore(query, s.Name); ok {
		return swNameBase + f
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q != "" && (strings.Contains(strings.ToLower(s.Topic), q) || strings.Contains(strings.ToLower(s.Prompt), q)) {
		return swTextScore
	}
	return -1
}

// switcherFilter keeps the sessions query matches, best first, the
// last-attached order standing among equals (rows come in that order). An
// empty query returns rows unchanged.
func switcherFilter(rows []swSession, query string) []swSession {
	if query == "" {
		return rows
	}
	type scored struct {
		s     swSession
		score int
	}
	var hits []scored
	for _, r := range rows {
		if sc := switcherSessionScore(r, query); sc >= 0 {
			hits = append(hits, scored{r, sc})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	out := make([]swSession, len(hits))
	for i, h := range hits {
		out[i] = h.s
	}
	return out
}

// switcherActionKind is what an action row does when chosen.
type switcherActionKind int

const (
	swActBack switcherActionKind = iota
	swActNew
	swActNewAccounts
	swActReopen
	swActSwitchboard
	swActConduct
	// swActEmit emits the event its arg names (switcherevents.go).
	swActEmit
	// swActStay arms the stay on the session its arg names, or cancels it
	// when the arm is already waiting (stayarm.go).
	swActStay
	// swActNext asks the lobby to move the client on to the next waiting
	// session (newRequestNext).
	swActNext
	// swActRestart asks the lobby to restart every head (newRequestRestart).
	swActRestart
)

// switcherAction is one action row: the label it shows and the words the
// query is matched against (the label among them, unless the label names
// something the query would rather find as itself: see actions).
type switcherAction struct {
	kind  switcherActionKind
	label string
	match []string
	// arg is what the action acts on, for the kinds that take one: the
	// event an Emit row emits.
	arg string
	// hint is drawn faint after the label: who an emit releases.
	hint string
	// keys are the letters that run this action in the lobby or the head.
	// A query that is exactly one of them selects the action, so the keys
	// the user already knows work here too. Case counts, as it does there:
	// d defers, D edits the blocker.
	keys string
}

// actions lists what the palette can do from here, in the order equal
// matches are shown. Back is offered only when there is a session to go back
// to. The conduct toggle is offered only while a lobby is live to apply it,
// and says which way it will flip from the mode that lobby published.
func (m switcherModel) actions() []switcherAction {
	var out []switcherAction
	if t := m.backTarget(); t != "" {
		// Matched on its verb, not on the target's name: typing a name
		// already finds that session's own row.
		out = append(out, switcherAction{kind: swActBack, label: "Back to " + t,
			match: []string{"Back to previous session", "return"}})
	}
	out = append(out,
		switcherAction{kind: swActNew, label: "New session", keys: "n", match: []string{"New session", "create", "project"}},
		switcherAction{kind: swActNewAccounts, label: "New session — choose account", keys: "N", match: []string{"New session — choose account", "account"}},
		switcherAction{kind: swActReopen, label: "Reopen a closed session", keys: "u", match: []string{"Reopen a closed session", "restore", "undo"}},
		switcherAction{kind: swActSwitchboard, label: "Open switchboard", match: []string{"Open switchboard", "switchboard", "lobby", "board", "home"}},
	)
	if s, ok := m.currentSession(); ok {
		out = append(out, m.currentActions(s)...)
	}
	out = append(out, m.wakeActions()...)
	if m.lobbyLive() {
		// Not matched on its whole label: "new session" would find it as
		// readily as New session itself.
		out = append(out, switcherAction{kind: swActNext, label: "Next waiting session",
			match: []string{"Next waiting", "skip", "waiting"}})
		out = append(out, switcherAction{kind: swActRestart, label: "Restart all heads",
			match: []string{"Restart all heads", "reload", "heads"}})
	}
	if mode, ok := parseConductValue(m.conduct, m.now()); ok {
		label := "Resume conducting"
		if conductOn(mode) {
			label = "Pause conducting"
		}
		out = append(out, switcherAction{kind: swActConduct, label: label, match: []string{label, "conduct", "standby", "pause", "resume"}})
	}
	return out
}

// lobbyLive reports whether a lobby published a fresh heartbeat, so a
// request only it carries out has someone to carry it out.
func (m switcherModel) lobbyLive() bool {
	_, ok := parseConductValue(m.conduct, m.now())
	return ok
}

// currentSession is the session the client is on, when it is a listed
// ondeck session: never the lobby, which is not a row.
func (m switcherModel) currentSession() (swSession, bool) {
	return m.session(m.cur)
}

// stayAction is the stay toggle for s: armLabel while nothing is armed,
// "Cancel stay" while an arm waits for its prompt.
func (m switcherModel) stayAction(s swSession, armLabel string) switcherAction {
	if m.stayArmed[s.HeadPane] {
		return switcherAction{kind: swActStay, label: "Cancel stay", arg: s.Name,
			match: []string{"Cancel stay", "unstay", "#stay"}}
	}
	return switcherAction{kind: swActStay, label: armLabel, arg: s.Name,
		match: []string{armLabel, "#stay", "hold", "keep"}}
}

// switcherActionScore is a's best fuzzy score over its match words, on the
// name scale so actions and sessions compare; -1 for no match. Typing
// exactly one of a's keys beats any name.
func switcherActionScore(a switcherAction, query string) int {
	if len(query) == 1 && strings.Contains(a.keys, query) {
		return swActionKeyScore
	}
	best := -1
	for _, w := range a.match {
		if f, ok := swFuzzyScore(query, w); ok {
			best = max(best, swNameBase+f)
		}
	}
	return best
}

// switcherItem is one selectable row: a session, or an action when isAction.
type switcherItem struct {
	sess     swSession
	act      switcherAction
	isAction bool
	score    int
}

// title is the row's identity as the user reads it: a session's name or an
// action's label.
func (it switcherItem) title() string {
	if it.isAction {
		return it.act.label
	}
	return it.sess.Name
}

// key identifies the row across refreshes, so the cursor can follow it.
func (it switcherItem) key() string {
	if it.isAction {
		return "a:" + it.act.label
	}
	return "s:" + it.sess.Name
}

// items is the visible list: with no query, the sessions alone in
// last-attached order; with one, the matching sessions and then the matching
// actions, each group best first.
func (m switcherModel) items() []switcherItem {
	if m.panel != "" {
		return m.panelItems()
	}
	var out []switcherItem
	for _, s := range m.rows() {
		sc := 0
		if m.query != "" {
			sc = switcherSessionScore(s, m.query)
		}
		out = append(out, switcherItem{sess: s, score: sc})
	}
	if m.query == "" {
		return out
	}
	var acts []switcherItem
	for _, a := range m.actions() {
		if sc := switcherActionScore(a, m.query); sc >= 0 {
			acts = append(acts, switcherItem{act: a, isAction: true, score: sc})
		}
	}
	acts = append(acts, switcherEventItems(m.query, m.events)...)
	sort.SliceStable(acts, func(i, j int) bool { return acts[i].score > acts[j].score })
	return append(out, acts...)
}

// panelItems is the → panel's list: the panel session's actions, all of
// them in order with no query, else the matches best first.
func (m switcherModel) panelItems() []switcherItem {
	s, ok := m.session(m.panel)
	if !ok {
		return nil
	}
	var out []switcherItem
	for _, a := range m.sessionActions(s) {
		sc := 0
		if m.query != "" {
			if sc = switcherActionScore(a, m.query); sc < 0 {
				continue
			}
		}
		out = append(out, switcherItem{act: a, isAction: true, score: sc})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	return out
}

// switcherBest is where the cursor goes after the query changes: the
// highest-scoring row, the earliest among equals (so a session beats an
// action it ties with), skipping the current session, where Enter does
// nothing. 0 when nothing else is listed.
func switcherBest(items []switcherItem, current string) int {
	best, bestScore := -1, 0
	for i, it := range items {
		if !it.isAction && it.sess.Name == current {
			continue
		}
		if best < 0 || it.score > bestScore {
			best, bestScore = i, it.score
		}
	}
	return max(best, 0)
}

// switcherPrefixKeys turns tmux's prefix and prefix2 options into the key
// strings bubbletea reports for them, so the popup can recognise the chord
// Cmd+S sends (prefix, then S) when it arrives inside the popup, where tmux
// passes it through. Only forms that map cleanly are kept: C-x, M-x and a
// single character; "None", empty and anything else are dropped.
func switcherPrefixKeys(prefixes ...string) []string {
	var out []string
	for _, p := range prefixes {
		switch {
		case p == "" || p == "None":
		case p == "C-Space" || p == "C-@":
			out = append(out, "ctrl+@")
		case strings.HasPrefix(p, "C-") && len([]rune(p)) == 3:
			out = append(out, "ctrl+"+strings.ToLower(p[2:]))
		case strings.HasPrefix(p, "M-") && len([]rune(p)) == 3:
			out = append(out, "alt+"+p[2:])
		case len([]rune(p)) == 1:
			out = append(out, p)
		}
	}
	return out
}

// switcherGlobalsFormat is appended to the last-attached listing so the
// popup learns the lobby's published conduct mode and the tmux prefix with no
// extra tmux call: global options expand the same on every session's line.
const switcherGlobalsFormat = "\t#{" + conductOption + "}\t#{prefix}\t#{prefix2}"

// parseSwitcherGlobals reads the globals from the first line of the
// last-attached listing: name, last-attached, conduct value, prefix,
// prefix2. Empty when the listing is.
func parseSwitcherGlobals(out string) (conduct string, prefixKeys []string) {
	line, _, _ := strings.Cut(out, "\n")
	f := strings.Split(line, "\t")
	if len(f) < 5 {
		return "", nil
	}
	return f[2], switcherPrefixKeys(f[3], f[4])
}
