package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The armed stay: #stay for a prompt not yet typed. Forgetting #stay is the
// usual way to be escorted off a session you meant to keep talking to, and
// by the time you notice, the prompt is sent. The switcher's "Stay here for
// the next prompt" arms a one-shot mark on a session instead: the next
// prompt the human starts there counts as a #stay turn, exactly as if it had
// carried the tag (turnStays), and the one after it does not.
//
// The mark is a small file per head, not a tmux option, because of the race
// stayMarkerOption describes: the stay verdict must reach the lobby no later
// than the busy state it applies to, or the conductor escorts the user away
// first. The head publishes the stay with the state, in one tmux invocation
// (statePublishArgs), computed from one poll. That poll reads the transcript
// first (reader.Tail) and this file after it (pollData). The popup writes
// the file, by rename, before it closes, and the prompt it applies to is
// typed after that, so the prompt's transcript record is written after the
// file is in place: any poll whose tail returns that prompt reads the arm
// too, and the busy state and its stay go out together. A tmux option would
// have to come through the shared snapshot (tmuxsnap.go), which another head
// may have read up to snapshotMaxAge earlier, before the tail: a prompt sent
// within a second and a half of arming would be published busy without its
// stay.
//
// A file holds one of two records:
//
//	armed <arm-unix-nanos> <session>
//	bound <arm-unix-nanos> <prompt-unix-nanos> <session>
//
// armed waits for the first prompt newer than the arm. The head then binds
// the arm to that prompt and rewrites the file as bound, so the turn keeps
// its stay across a head restart; once a newer prompt decides the turn, the
// file is removed. An armed record unused for stayArmTTL is ignored and
// removed, so a forgotten arm does not surprise a prompt typed much later.
// The session name guards against a pane id reused by another tmux server.

// stayArmTTL is how long an unused arm lasts.
const stayArmTTL = 30 * time.Minute

// stayArm is a parsed record. armedAt is zero for none; boundAt is the
// prompt that consumed the arm, zero while it waits.
type stayArm struct {
	armedAt, boundAt time.Time
	session          string
}

// stayArmDir is ~/.claude/claudemux/stay-next, "" when the home dir can't be
// resolved.
func stayArmDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "claudemux", "stay-next")
}

// stayArmDirFn is swapped by tests.
var stayArmDirFn = stayArmDir

// stayArmPath is pane's record in dir: "%12" is "12". "" for a pane id that
// is not '%' and digits, which no head has, so nothing outside dir is named.
func stayArmPath(dir, pane string) string {
	n, ok := strings.CutPrefix(pane, "%")
	if dir == "" || !ok || n == "" {
		return ""
	}
	if _, err := strconv.ParseUint(n, 10, 64); err != nil {
		return ""
	}
	return filepath.Join(dir, n)
}

// String is the record as written.
func (a stayArm) String() string {
	if !a.boundAt.IsZero() {
		return fmt.Sprintf("bound %d %d %s", a.armedAt.UnixNano(), a.boundAt.UnixNano(), a.session)
	}
	return fmt.Sprintf("armed %d %s", a.armedAt.UnixNano(), a.session)
}

// parseStayArm reads a record; ok=false for anything malformed.
func parseStayArm(v string) (stayArm, bool) {
	f := strings.Fields(v)
	nanos := func(s string) (time.Time, bool) {
		n, err := strconv.ParseInt(s, 10, 64)
		return time.Unix(0, n), err == nil && n > 0
	}
	switch {
	case len(f) == 3 && f[0] == "armed":
		at, ok := nanos(f[1])
		return stayArm{armedAt: at, session: f[2]}, ok
	case len(f) == 4 && f[0] == "bound":
		at, ok1 := nanos(f[1])
		bound, ok2 := nanos(f[2])
		return stayArm{armedAt: at, boundAt: bound, session: f[3]}, ok1 && ok2
	}
	return stayArm{}, false
}

// readStayArm reads the record at path; a missing, unreadable or malformed
// one is no arm.
func readStayArm(path string) stayArm {
	if path == "" {
		return stayArm{}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return stayArm{}
	}
	a, _ := parseStayArm(string(b))
	return a
}

// same compares two records by what they say, not by how their times were
// made: a time read back from a file has no monotonic reading, and == on
// time.Time would call it different from the one that was written.
func (a stayArm) same(b stayArm) bool {
	return a.armedAt.Equal(b.armedAt) && a.boundAt.Equal(b.boundAt) && a.session == b.session
}

// waiting reports whether a is armed, not yet bound, and not expired.
func (a stayArm) waiting(now time.Time) bool {
	return !a.armedAt.IsZero() && a.boundAt.IsZero() && now.Sub(a.armedAt) < stayArmTTL
}

// writeStayArm writes a to path atomically (temp file + rename), so a head
// never reads half a record.
func writeStayArm(path string, a stayArm) error {
	if path == "" {
		return fmt.Errorf("no stay record path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".stay-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.WriteString(a.String() + "\n")
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}
	return werr
}

// replaceStayArm rewrites (or with next zero, removes) the record at path,
// but only while it still holds was: a newer arm the popup wrote meanwhile
// is left alone. The read-compare-write is not atomic; a re-arm landing
// inside it is lost, which costs one forgotten stay, never a wrong one.
func replaceStayArm(path string, was, next stayArm) error {
	cur, ok := parseStayArm(readStayArmRaw(path))
	if !ok || !cur.same(was) {
		return nil
	}
	if next.armedAt.IsZero() {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return writeStayArm(path, next)
}

func readStayArmRaw(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// firstPromptAfter is the time of the first genuine prompt newer than t,
// the one an arm at t applies to. Records with no timestamp are skipped.
func firstPromptAfter(events []Event, t time.Time) (time.Time, bool) {
	for _, e := range events {
		if !genuinePrompt(e) {
			continue
		}
		if at := parseTimestamp(e.Timestamp); !at.IsZero() && at.After(t) {
			return at, true
		}
	}
	return time.Time{}, false
}

// decidingPromptAt is the time of the typed prompt that decides the current
// turn, as turnStays scans for it: false when a clarify answer or a `!`
// command is newer (those decide the turn themselves) or there is none.
// A genuine prompt with no timestamp (a last-prompt record) is passed over
// for the record it repeats.
func decidingPromptAt(events []Event) (time.Time, bool) {
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.Type != "user" && e.Type != "last-prompt" {
			continue
		}
		for _, tr := range e.ToolResults {
			if tr.IsError && strings.Contains(tr.Content, clarifyResultPrefix) && askToolUse(events[:i], tr.ToolUseID) {
				return time.Time{}, false
			}
		}
		if strings.HasPrefix(e.UserText, bangInputPrefix) {
			return time.Time{}, false
		}
		if genuinePrompt(e) {
			if at := parseTimestamp(e.Timestamp); !at.IsZero() {
				return at, true
			}
		}
	}
	return time.Time{}, false
}

// settleStayArm moves an arm on against the transcript: a waiting arm binds
// to the first prompt after it; a bound one whose prompt no longer decides
// the turn, or an expired one, is done. It returns the arm to keep and
// whether the record must change (next zero: remove it). session is this
// head's tmux session, "" while unknown; a record naming another session is
// not this head's and is left alone.
func settleStayArm(a stayArm, events []Event, session string, now time.Time) (next stayArm, changed bool) {
	if a.armedAt.IsZero() || (session != "" && a.session != session) {
		return stayArm{}, false
	}
	if a.boundAt.IsZero() {
		if at, ok := firstPromptAfter(events, a.armedAt); ok {
			a.boundAt = at
			return a, true
		}
		if !a.waiting(now) {
			return stayArm{}, true
		}
		return a, false
	}
	if at, ok := decidingPromptAt(events); ok && at.After(a.boundAt) {
		return stayArm{}, true
	}
	return a, false
}

// stayArmHolds reports whether a bound arm decides the current turn: its
// prompt is the one turnStays would read.
func stayArmHolds(a stayArm, events []Event) bool {
	if a.boundAt.IsZero() {
		return false
	}
	at, ok := decidingPromptAt(events)
	return ok && at.Equal(a.boundAt)
}

// stayArmSettleCmd writes the head's verdict on the record back, only while
// the record still holds what the head read. nil when there is nothing to do.
func stayArmSettleCmd(path string, was, next stayArm) tea.Cmd {
	if path == "" {
		return nil
	}
	return func() tea.Msg {
		if err := replaceStayArm(path, was, next); err != nil {
			warnLogf("stay arm: updating %s failed: %v", path, err)
		}
		return nil
	}
}

// switcherStayArm arms (arm=true) or cancels the stay on the session whose
// head is pane: the switcher's stay actions. Cancel removes only a waiting
// arm: a bound one already belongs to its turn.
func switcherStayArm(pane, session string, arm bool) error {
	path := stayArmPath(stayArmDirFn(), pane)
	if path == "" {
		return fmt.Errorf("%s has no status pane", session)
	}
	if arm {
		return writeStayArm(path, stayArm{armedAt: time.Now(), session: session})
	}
	cur := readStayArm(path)
	if !cur.waiting(time.Now()) {
		return nil
	}
	return replaceStayArm(path, cur, stayArm{})
}

// readStayArmed lists the heads with a waiting arm, by pane id, for the
// popup's labels: one directory read per poll.
func readStayArmed(dir string, now time.Time) map[string]bool {
	out := map[string]bool{}
	if dir == "" {
		return out
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if readStayArm(filepath.Join(dir, e.Name())).waiting(now) {
			out["%"+e.Name()] = true
		}
	}
	return out
}

// settleStayArm installs the arm this poll read (when it read one) and moves
// it on against the events (settleStayArm), returning the write that records
// the change, if any.
func (m *model) settleStayArm(read stayArm, ok bool, now time.Time) tea.Cmd {
	if ok {
		m.stayArm = read
	}
	was := m.stayArm
	next, changed := settleStayArm(was, m.allEvents, m.sessionName, now)
	m.stayArm = next
	if !changed {
		return nil
	}
	return stayArmSettleCmd(stayArmPath(stayArmDirFn(), m.selfPane), was, next)
}
