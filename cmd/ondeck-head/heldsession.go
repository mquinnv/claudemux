package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// A project directory under ~/.claude/projects is shared by every session
// launched in that checkout, so "the newest transcript in the dir" is often
// another session's. Seen 2026-12-17: acme-portal and
// acme-portal-2 shared one. The first ended slowly, and while its
// claude was on its way out its head adopted the second's transcript, then
// showed that session's topic and state, wrote its id into its own session
// record, and would have resumed it on `c`.
//
// claudeGoneFrom's guard did not stop it because it never said "gone": the
// claude pane was still listed, only no longer running claude (or the tmux
// read failed), and a listed lastPane is never gone. followTarget reads that
// as "a claude is starting, or tmux did not answer", which is what its MRU
// fallback is for, and the fallback took the newest transcript with no
// question of whose it was. What follows keeps it from taking one that is
// someone else's, and keeps `c` and the launcher's -r (restore, wake,
// reopen) from resuming a conversation another live session is running.

// fallbackGuard is what followTargetWith's MRU fallback must respect.
// exiting: this session's /exit is in flight, so its claude is leaving and
// nothing in the dir is a new claude of its own; the fallback is off. held:
// the session ids other panes and sessions have claimed (heldByOthersFn),
// read only when the fallback would otherwise rotate.
type fallbackGuard struct {
	exiting bool
	held    func() map[string]bool
}

// heldByOthersFn returns a func that lists, once and only when called, the
// session ids claimed by anything but this session: the pane map of every
// pane not in own (this session's panes) written since the tmux server
// started, and every session record not named ownSession. Live or not: a
// dead session's conversation is no more this head's than a live one's, and
// the answer needs no pane listing, so a failed read does not open the
// fallback up. A map from before the server (a reboot) is not a claim: no
// pane of this server wrote it, and with hooks off it kept a restored
// session from adopting its own transcript. A transcript nobody has claimed (this
// session's own new one on a setup without the hook) is still adoptable.
func heldByOthersFn(panesDir, recordDir string, own map[string]bool, ownSession string) func() map[string]bool {
	return func() map[string]bool {
		ids := map[string]bool{}
		if panesDir != "" {
			if entries, err := os.ReadDir(panesDir); err == nil {
				start := tmuxServerStart()
				for _, e := range entries {
					num, ok := strings.CutSuffix(e.Name(), ".json")
					if !ok || e.IsDir() {
						continue
					}
					pane := "%" + num
					if own[pane] {
						continue
					}
					if m, ok := paneRecordSince(panesDir, pane, start); ok {
						ids[m.SessionID] = true
					}
				}
			}
		}
		for _, r := range readSessionRecords(recordDir) {
			if ownSession != "" && r.Rec.SessionName == ownSession {
				continue
			}
			ids[r.Rec.SessionID] = true
		}
		return ids
	}
}

// ownPanes is the set of panes that are this session's: the head, its
// claude pane, and every pane the session's listing shows.
func ownPanes(listing string, panes ...string) map[string]bool {
	own := map[string]bool{}
	for _, p := range panes {
		if p != "" {
			own[p] = true
		}
	}
	for _, line := range strings.Split(listing, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			own[f[0]] = true
		}
	}
	return own
}

// holderListFormat is list-panes -a's row for holderIn: pane, session, dead,
// command, and the server's start time, tab-separated (session names may
// hold spaces).
const holderListFormat = "#{pane_id}\t#{session_name}\t#{pane_dead}\t#{pane_current_command}\t#{start_time}"

// holderIn names the live tmux session, other than the one selfPane is in,
// whose claude is on conversation sessionID, or "". listing is
// holderListFormat over every pane on the server. Two kinds of evidence:
//
//   - the pane map of a live pane running claude (or node, a shimmed claude)
//     names it, if the map was written since the server started
//     (paneRecordSince). Pane ids start again from %0 in a new server, so
//     after a reboot a restored session's pane can sit on a map file another
//     conversation left, and every restore of that conversation was refused;
//   - the session record of a session with such a pane names it, unless one
//     of that session's claude panes has a current map: the record keeps the
//     id it was written with, and after /clear it still names the
//     conversation the session has left. The record covers a claude that is
//     momentarily not the pane's foreground, and a pane whose map is missing.
//
// A session without a live claude holds nothing, whatever its record says: a
// head left behind with no claude (the incident's) must not lock its
// conversation away from the session really running it. With selfPane ""
// (the launcher, before its session exists) every session counts.
func holderIn(listing, panesDir, recordDir, sessionID, selfPane string) string {
	if sessionID == "" {
		return ""
	}
	type row struct{ pane, session, dead, cmd string }
	var rows []row
	var start time.Time
	own := map[string]bool{}
	for _, line := range strings.Split(listing, "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 4 || f[0] == "" {
			continue
		}
		r := row{f[0], f[1], f[2], f[3]}
		rows = append(rows, r)
		if selfPane != "" && r.pane == selfPane {
			own[r.session] = true
		}
		if len(f) > 4 && start.IsZero() {
			if secs, err := strconv.ParseInt(strings.TrimSpace(f[4]), 10, 64); err == nil && secs > 0 {
				start = time.Unix(secs, 0)
			}
		}
	}
	withClaude := map[string]bool{}
	mapped := map[string]bool{}
	for _, r := range rows {
		if own[r.session] || r.dead != "0" || (r.cmd != "claude" && r.cmd != "node") {
			continue
		}
		withClaude[r.session] = true
		if m, ok := paneRecordSince(panesDir, r.pane, start); ok {
			mapped[r.session] = true
			if m.SessionID == sessionID {
				return r.session
			}
		}
	}
	for _, rec := range readSessionRecords(recordDir) {
		name := rec.Rec.SessionName
		if rec.Rec.SessionID == sessionID && withClaude[name] && !mapped[name] {
			return name
		}
	}
	return ""
}

// liveHolderFn is liveHolder, a variable so tests can answer for tmux.
var liveHolderFn = liveHolder

// liveHolder asks tmux for every pane and answers holderIn. An error means
// tmux did not answer and nothing can be said; a server that is not running
// has no sessions, so nothing is held.
func liveHolder(sessionID, selfPane string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	// LC_ALL=C pins the language of the stderr read below. -u, because a tmux
	// client outside tmux in a locale that is not UTF-8 (C is not) prints
	// the format's tabs as "_", and then no row parsed and nothing was ever
	// held. The launcher asks from a plain terminal, so that is not rare.
	cmd := exec.CommandContext(ctx, "tmux", "-u", "list-panes", "-a", "-F", holderListFormat)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && (bytes.Contains(exit.Stderr, []byte("no server running")) ||
			bytes.Contains(exit.Stderr, []byte("error connecting to"))) {
			return "", nil
		}
		return "", err
	}
	return holderIn(string(out), paneMapDir(), heartbeatDirFn(), sessionID, selfPane), nil
}

// runSessionHeld is `ondeck-head session held <session-id>`: the launcher
// asks it before a -r launch. It prints the holding session's name and exits
// 0 when another live session's claude is on that conversation, exits 1 when
// none is, 2 on a usage error, and 3 when tmux did not answer.
func runSessionHeld(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "usage: ondeck-head session held <session-id>")
		return 2
	}
	holder, err := liveHolderFn(args[0], "")
	if err != nil {
		fmt.Fprintf(stderr, "ondeck-head: tmux did not answer: %v\n", err)
		return 3
	}
	if holder == "" {
		return 1
	}
	fmt.Fprintln(stdout, holder)
	return 0
}
