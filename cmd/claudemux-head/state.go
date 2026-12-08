package main

import (
	"strconv"
	"strings"
	"time"
)

type StateKind int

const (
	StateIdle StateKind = iota
	StateThinking
	StateTool
	StateAwaiting
	StateError
	StateCompacting
	// StateBackground: the main thread's turn ended, but work it launched —
	// an async agent, a run_in_background shell — is still running. Distinct
	// from Idle because Idle means "waiting on the human", and this session
	// is not.
	StateBackground
	// StateAsking: an AskUserQuestion is on screen, blocked on the human.
	// This can NEVER be derived from the transcript: Claude Code flushes the
	// assistant tool_use event only when the question is answered, so while
	// one is pending the transcript just ends at the preceding thinking/text
	// event and classifyState honestly reads Idle or Thinking. The signal
	// comes from the marker the ask hook writes at PreToolUse —
	// see askOverride.
	StateAsking
	// StateWaiting: the head is bound to a project with no transcript yet — a
	// brand-new project whose claude pane is still booting. Not derivable
	// from events (there are none); set by recomputeFromEvents while the
	// model has no session (see waitingTranscript). Distinct from Idle so the
	// conductor doesn't escort a human into a session that can't take input
	// yet, and so the pane says "Starting" instead of a misleading "Idle".
	StateWaiting
	// StateUnsure: the main thread's turn ended and the head stopped
	// counting background work because a liveness cap gave up on it — not
	// because the work was seen to finish. It is Idle with an asterisk: the
	// transcript says the turn ended, but the pane may well still read
	// "2 shells still running". Distinct from Idle so isWaiting does not
	// match it and the conductor does not escort a human into it; distinct
	// from Background because nothing is known to be running. Clears on the
	// next conversation event (see bgTracker.expired).
	StateUnsure
	// StateBlocked: Claude Code is stopped on a dialog that takes no typed
	// text and whose Esc exits Claude Code — today only the account-mismatch
	// dialog (see blocked.go), which ToolName names as the reason. Waiting on
	// the human like Awaiting, but nothing may be typed into it for them:
	// they have to choose on the dialog itself. (The folder trust dialog is
	// not this state: it is published as Awaiting — see trust.go.)
	StateBlocked
)

type State struct {
	Kind     StateKind
	ToolName string // populated for StateTool / StateAwaiting; the reason for StateBlocked
	Since    time.Time
	BgCount  int // outstanding background tasks (StateBackground) or tasks given up on (StateUnsure)

	// Anchored: Since came from an event timestamp (or a launch time), not a
	// now-fallback. Only an anchored Since is a real episode boundary the
	// publisher may key change-detection on; an unanchored one differs every
	// poll by construction.
	Anchored bool
}

func classifyState(events []Event, bgCount int, bgOldest time.Time, bgUnsure int, now time.Time) State {
	if len(events) == 0 {
		return State{Kind: StateIdle, Since: now}
	}

	// Build set of tool_use IDs that have been resolved.
	resolved := map[string]bool{}
	for _, e := range events {
		for _, tr := range e.ToolResults {
			resolved[tr.ToolUseID] = true
		}
	}

	// Find the most recent unresolved tool_use, if any. We used to flip
	// to "Awaiting" after 15s, on the theory that a long-stuck tool_use
	// meant Claude was blocked on user permission. In practice many
	// legitimate tools (Agent, long Bash, WebFetch) run multi-minutes,
	// and the false-positive rate made the signal useless. Just report
	// Tool with the elapsed duration and let the human read the clock.
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		for _, tu := range e.ToolUses {
			if resolved[tu.ID] {
				continue
			}
			since := parseTimestamp(e.Timestamp)
			anchored := !since.IsZero()
			if !anchored {
				since = now
			}
			return State{Kind: StateTool, ToolName: tu.Name, Since: since, Anchored: anchored}
		}
	}

	// No unresolved tool_use. Last *conversation* event determines state.
	// Claude Code interleaves bookkeeping events (attachment, last-prompt,
	// file-history-snapshot, queue-operation, system) with real
	// user/assistant turns; only the latter describe conversational state.
	last, ok := lastConversationEvent(events)
	if !ok {
		// No user/assistant event at all — e.g. a fork stub holding only
		// bookkeeping records ("ai-title", "agent-name"). Still route
		// through bgOverride: the tracker may know about work this session
		// launched even though its transcript has no conversation turn yet.
		return bgOverride(State{Kind: StateIdle, Since: now}, bgCount, bgOldest, bgUnsure)
	}
	switch last.Type {
	case "assistant":
		since := parseTimestamp(last.Timestamp)
		anchored := !since.IsZero()
		if !anchored {
			since = now
		}
		if last.UserText != "" {
			idle := State{Kind: StateIdle, Since: since, Anchored: anchored}
			return bgOverride(idle, bgCount, bgOldest, bgUnsure)
		}
		return State{Kind: StateThinking, Since: since, Anchored: anchored}
	case "user":
		// User turn (real prompt or tool_result with no new assistant yet) →
		// Claude is about to think.
		since := parseTimestamp(last.Timestamp)
		anchored := !since.IsZero()
		if !anchored {
			since = now
		}
		if clientOnlyCommand(last.UserText) {
			// …unless the turn is a command the harness answers by itself,
			// which no assistant turn ever follows. Reading that as Thinking
			// was wrong in both directions: the conductor saw the session
			// hand itself back and escorted the human out of a session they
			// had just cleared to keep working in, and the session then sat
			// at not-waiting — invisible to the queue, mislabelled in the
			// pane — until the next real prompt, which for `/clear` is
			// however long it takes to decide what to type.
			return bgOverride(State{Kind: StateIdle, Since: since, Anchored: anchored}, bgCount, bgOldest, bgUnsure)
		}
		return State{Kind: StateThinking, Since: since, Anchored: anchored}
	}
	return bgOverride(State{Kind: StateIdle, Since: now}, bgCount, bgOldest, bgUnsure)
}

// clientOnlyCommands are the slash commands Claude Code handles entirely in
// the client: they print, open a picker, or reset the transcript, and no
// assistant turn ever answers them. Membership means exactly one thing —
// "this turn leaves the session waiting on the human" — so a command that
// does real work must stay out, however cheap it looks: `/compact` and
// `/init` drive the model, and every skill command (`/done`, `/loop`,
// `/code-review`) is a prompt with a slash in front of it. Getting one
// wrong in that direction is the expensive mistake: the pane would read
// Idle and the conductor would escort a human into a session that is
// actually working.
//
// Commands are matched on their name only, so the ones that take an
// argument (`/model opus`, `/color purple`) are recognized as themselves.
var clientOnlyCommands = map[string]bool{
	"/clear": true, "/model": true, "/status": true, "/context": true,
	"/cost": true, "/config": true, "/color": true, "/help": true,
	"/doctor": true, "/release-notes": true, "/vim": true,
	"/terminal-setup": true, "/login": true, "/exit": true,
	"/mcp": true, "/permissions": true, "/hooks": true, "/agents": true,
	"/plugin": true, "/memory": true, "/theme": true,
}

// clientOnlyCommand reports whether text is an invocation of one. text is
// the event's UserText, which parseEvent has already rewritten from Claude
// Code's <command-name> expansion back to the friendly `/name args` form —
// see cleanCommandText.
func clientOnlyCommand(text string) bool {
	text = strings.TrimSpace(text)
	if localCommandOutput(text) {
		return true
	}
	if !strings.HasPrefix(text, "/") {
		return false
	}
	name := text
	if i := strings.IndexAny(text, " \t"); i >= 0 {
		name = text[:i]
	}
	return clientOnlyCommands[name]
}

// localCommandOutput reports whether text is the harness's own reply to a
// local command. Some commands (`/mcp` in 2.1.296–2.1.322) are written as
// two user records — the command, then its output wrapped in
// <local-command-stdout> or <local-command-stderr> — so the reply, not the
// command, is the trailing event. Only the harness writes those tags, and
// only for commands it ran itself, so the reply means the same thing as a
// listed command whether or not that command made the list.
func localCommandOutput(text string) bool {
	return strings.HasPrefix(text, "<local-command-stdout>") ||
		strings.HasPrefix(text, "<local-command-stderr>")
}

// bgOverride upgrades an Idle verdict when the session has work outstanding
// (Background) or when the tracker gave up on work by expiry rather than
// seeing it finish (Unsure). Only Idle is overridden: an unresolved
// foreground tool_use is the more specific truth and already classifies
// correctly, and Thinking is not-waiting either way. Live work wins over
// doubt — while anything is still counting, Background is the fact.
func bgOverride(s State, count int, oldest time.Time, unsure int) State {
	if s.Kind != StateIdle {
		return s
	}
	if count > 0 {
		since, anchored := oldest, true
		if since.IsZero() {
			since, anchored = s.Since, s.Anchored
		}
		return State{Kind: StateBackground, Since: since, BgCount: count, Anchored: anchored}
	}
	if unsure > 0 {
		// Since stays the Stop's timestamp: the doubt began when the turn
		// ended, and the lobby's age column should say how long the human
		// has been unsure-of, not when the cap fired.
		return State{Kind: StateUnsure, Since: s.Since, BgCount: unsure, Anchored: s.Anchored}
	}
	return s
}

// askOverride upgrades s to Asking when the ask-marker says an
// AskUserQuestion is pending and the transcript has produced nothing newer.
// markerTime is the marker file's mtime (zero when there is no marker).
//
// The freshness comparison against the newest conversation event is what
// makes a leftover marker harmless: an answered question flushes its
// tool_result with a newer timestamp, and an Esc'd one flushes the
// interrupted turn — either way the transcript overtakes the marker and the
// override stops applying, even if the hook's cleanup never ran.
//
// Only the not-actively-working verdicts are overridden. An unresolved
// foreground tool_use (StateTool) means the marker is stale by construction —
// a question can't be pending while another tool runs — and Error/Compacting
// are more specific truths.
func askOverride(s State, events []Event, markerTime time.Time) State {
	if markerTime.IsZero() {
		return s
	}
	switch s.Kind {
	case StateIdle, StateThinking, StateBackground, StateUnsure:
	default:
		return s
	}
	if last, ok := lastConversationEvent(events); ok {
		if t := parseTimestamp(last.Timestamp); !t.IsZero() && t.After(markerTime) {
			return s
		}
	}
	return State{Kind: StateAsking, Since: markerTime}
}

// lastConversationEvent returns the newest user or assistant event,
// skipping bookkeeping types — and compaction summaries, which are
// bookkeeping in a user record's clothing. The turn before one tells the
// truth: across every compaction in this machine's transcripts (2026-10-22),
// an idle or manual compaction follows an ended assistant turn (Idle), and an
// auto-compaction mid-turn follows a tool_result (Thinking, until the
// assistant turn that resumes the work).
func lastConversationEvent(events []Event) (Event, bool) {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].IsCompactSummary {
			continue
		}
		t := events[i].Type
		if t == "user" || t == "assistant" {
			return events[i], true
		}
	}
	return Event{}, false
}

func parseTimestamp(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func parseTimestampOr(s string, fallback time.Time) time.Time {
	t := parseTimestamp(s)
	if t.IsZero() {
		return fallback
	}
	return t
}

func (s State) Label() string {
	switch s.Kind {
	case StateIdle:
		return "Idle"
	case StateThinking:
		return "Thinking"
	case StateTool:
		return "Tool: " + s.ToolName
	case StateAwaiting:
		if s.ToolName == "" {
			return "Permission"
		}
		return "Permission: " + s.ToolName
	case StateError:
		return "Error"
	case StateCompacting:
		return "Compacting"
	case StateBackground:
		return "Working " + strconv.Itoa(s.BgCount)
	case StateUnsure:
		return "Unsure " + strconv.Itoa(s.BgCount)
	case StateAsking:
		return "Asking"
	case StateWaiting:
		return "Starting"
	case StateBlocked:
		return "Blocked: " + s.ToolName
	}
	return "Unknown"
}
