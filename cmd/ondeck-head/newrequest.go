package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The switcher popup's lobby requests: open the lobby's new-session picker
// (the palette's "New session" actions) or its reopen picker ("Reopen a
// closed session").
//
// The pickers live in the lobby (swnewpicker.go, swreopenpicker.go), with the
// accounts, meters, project list and closed records they need, so the popup
// does not grow second copies. It leaves a request here, moves its client to
// the lobby and closes; the lobby applies the request on its next poll, the
// way it applies a head's space (conductRequestOption).
const newRequestOption = "@claudemux_new_request"

// newRequestKind is what a request asks the lobby to do.
type newRequestKind int

const (
	// newRequestProjects opens the new-session picker on the project list,
	// as the lobby's `n` does.
	newRequestProjects newRequestKind = iota
	// newRequestAccounts opens it on the account list, as `N` does.
	newRequestAccounts
	// newRequestReopen opens the reopen picker, as `u` does.
	newRequestReopen
	// newRequestNext sends the client its arg names on to the conductor's
	// next waiting session, as leaving for the lobby would, without the
	// stop there (applyNextRequest).
	newRequestNext
	// newRequestRestart restarts every head, then the lobby, as ctrl+r does.
	newRequestRestart
	// The prompts the lobby keeps for one session, the one the arg names,
	// opened with that session selected: `d` (defer, or undefer when it
	// is deferred), `D` (edit its blocker), `s` (sleep, or wake a
	// sleeper) and `S` (sleep with its blocker, or edit a sleeper's).
	newRequestDefer
	newRequestDeferEdit
	newRequestSleep
	newRequestSleepEdit
)

// The request's verbs, one per kind. One option carries them all: a press is
// one request, and the newest press is the one the user means.
const (
	newRequestVerb         = "new"
	newRequestAccountsVerb = "new-accounts"
	newRequestReopenVerb   = "reopen"
	newRequestNextVerb     = "next"
	newRequestRestartVerb  = "restart"
	newRequestDeferVerb    = "defer"
	newRequestDeferEdVerb  = "defer-edit"
	newRequestSleepVerb    = "sleep"
	newRequestSleepEdVerb  = "sleep-edit"
)

// newRequestVerbs maps each kind to its verb; parseNewRequest reads it
// backwards.
var newRequestVerbs = map[newRequestKind]string{
	newRequestProjects:  newRequestVerb,
	newRequestAccounts:  newRequestAccountsVerb,
	newRequestReopen:    newRequestReopenVerb,
	newRequestNext:      newRequestNextVerb,
	newRequestRestart:   newRequestRestartVerb,
	newRequestDefer:     newRequestDeferVerb,
	newRequestDeferEdit: newRequestDeferEdVerb,
	newRequestSleep:     newRequestSleepVerb,
	newRequestSleepEdit: newRequestSleepEdVerb,
}

func (k newRequestKind) verb() string { return newRequestVerbs[k] }

// takesArg reports whether k's request names something: the client to move
// on (next), or the session a prompt is for.
func (k newRequestKind) takesArg() bool {
	return k == newRequestNext || k.forSession()
}

// forSession reports whether k opens a prompt for the session its arg names.
func (k newRequestKind) forSession() bool {
	switch k {
	case newRequestDefer, newRequestDeferEdit, newRequestSleep, newRequestSleepEdit:
		return true
	}
	return false
}

// lobbyRequest is a parsed request: what to do, and to what.
type lobbyRequest struct {
	kind newRequestKind
	arg  string
}

// newRequestValue is "<verb> <unix-nanos>" for a kind that takes no arg.
// Like conductRequestValue the value is also the lobby's already-applied
// marker, so it is unique per press.
func newRequestValue(kind newRequestKind, now time.Time) string {
	return fmt.Sprintf("%s %d", kind.verb(), now.UnixNano())
}

// newRequestValueFor is "<verb> <arg> <unix-nanos>" for a kind that takes
// one. The arg is a client or session name, neither of which holds a space.
func newRequestValueFor(kind newRequestKind, arg string, now time.Time) string {
	return fmt.Sprintf("%s %s %d", kind.verb(), arg, now.UnixNano())
}

// parseNewRequest decodes a published request against now, returning the raw
// value as the dedup token. ok=false for absent, malformed, an unknown verb,
// an arg missing or where none belongs, or a request older than
// conductStaleAfter: a press is live for a few polls, and a lobby starting up
// never fires one left over from before it existed.
func parseNewRequest(v string, now time.Time) (tok string, req lobbyRequest, ok bool) {
	fields := strings.Fields(v)
	if len(fields) != 2 && len(fields) != 3 {
		return "", lobbyRequest{}, false
	}
	found := false
	for k, verb := range newRequestVerbs {
		if verb == fields[0] {
			req.kind, found = k, true
		}
	}
	if !found || req.kind.takesArg() != (len(fields) == 3) {
		return "", lobbyRequest{}, false
	}
	if len(fields) == 3 {
		req.arg = fields[1]
	}
	ns, err := strconv.ParseInt(fields[len(fields)-1], 10, 64)
	if err != nil {
		return "", lobbyRequest{}, false
	}
	if now.Sub(time.Unix(0, ns)) >= conductStaleAfter {
		return "", lobbyRequest{}, false
	}
	return v, req, true
}

// switcherPublishRequest leaves a request for the lobby without moving the
// client: the kinds the lobby carries out itself (next).
func switcherPublishRequest(value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	_, err := swTmux(ctx, "set-option", "-g", newRequestOption, value)
	return switcherExecErr(err)
}

// switcherRestartHeads is the palette's "Restart all heads": the lobby's
// ctrl+r, which only the lobby can run (it sweeps the heads it lists and
// then restarts itself).
func switcherRestartHeads() error {
	return switcherPublishRequest(newRequestValue(newRequestRestart, time.Now()))
}

// switcherSessionPrompt is the palette's Defer…, Edit blocker…, Sleep… and
// Wake… on session: the lobby opens its own prompt for it (newRequestDefer
// and kin) and the client goes there to answer it.
func switcherSessionPrompt(client string, kind newRequestKind, session string) error {
	return switcherLobbyRequestValue(client, newRequestValueFor(kind, session, time.Now()))
}

// switcherNext is the palette's "Next waiting session": the lobby moves
// client on (applyNextRequest), so the popup only asks.
func switcherNext(client string) error {
	return switcherPublishRequest(newRequestValueFor(newRequestNext, client, time.Now()))
}

// switcherLobbyRequest publishes the request, then moves client to the lobby,
// where the picker opens. The request goes first, so any poll that sees the
// client arrive also sees why it came.
func switcherLobbyRequest(client string, kind newRequestKind) error {
	return switcherLobbyRequestValue(client, newRequestValue(kind, time.Now()))
}

// switcherLobbyRequestValue is switcherLobbyRequest for a value already
// built.
func switcherLobbyRequestValue(client, value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	if _, err := swTmux(ctx, "set-option", "-g", newRequestOption, value); err != nil {
		return switcherExecErr(err)
	}
	_, err := swTmux(ctx, "switch-client", "-c", client, "-t", "="+swLobbySession)
	return switcherExecErr(err)
}

// switcherNewSession is the palette's "New session" (accountsFirst=false) and
// "New session — choose account" (true).
func switcherNewSession(client string, accountsFirst bool) error {
	kind := newRequestProjects
	if accountsFirst {
		kind = newRequestAccounts
	}
	return switcherLobbyRequest(client, kind)
}

// switcherReopen is the palette's "Reopen a closed session".
func switcherReopen(client string) error { return switcherLobbyRequest(client, newRequestReopen) }

// applyLobbyRequest answers a popup's request of any kind.
func (m *swModel) applyLobbyRequest(req lobbyRequest, now time.Time) {
	switch req.kind {
	case newRequestReopen:
		m.openRequestedReopen(now)
	case newRequestDefer, newRequestDeferEdit, newRequestSleep, newRequestSleepEdit:
		m.openRequestedPrompt(req)
	case newRequestRestart:
		// Also on the fresh snapshot: the sweep restarts the heads it lists.
		m.restartReq = true
	case newRequestNext:
		// Carried out where the conductor steps, on the fresh snapshot
		// (applyNextRequest), not here on the previous one.
		m.nextReq = req.arg
	default:
		m.openRequestedPicker(req.kind == newRequestAccounts, now)
	}
}

// openRequestedReopen answers a reopen request under the same rules as
// openRequestedPicker, whose guards are a superset of `u`'s (a launch in
// flight): another picker or a launch wins, lighter modals are closed.
func (m *swModel) openRequestedReopen(now time.Time) {
	if !m.closeForRequest() {
		return
	}
	m.openReopenPicker(now)
}

// openRequestedPicker answers a popup's request. Another picker, or a launch
// already in flight, wins: the request is dropped, as a second `n` in the
// lobby would be. Lighter modals (help, find, the defer prompt, the restore
// picker) are closed, since the user has just asked for something else.
func (m *swModel) openRequestedPicker(accountsFirst bool, now time.Time) {
	if !m.closeForRequest() {
		return
	}
	m.openNewPicker(accountsFirst, now)
}

// openRequestedPrompt answers a defer or sleep request: the session it names
// is selected and its prompt opened, as the key would on that row, under the
// same rules as openRequestedPicker. A session no longer listed, or a defer
// asked of a sleeper (which has no tmux session to mark), is dropped.
func (m *swModel) openRequestedPrompt(req lobbyRequest) {
	i := -1
	for j, s := range m.snap.Sessions {
		if s.Name == req.arg {
			i = j
		}
	}
	if i < 0 {
		return
	}
	sess := m.snap.Sessions[i]
	if sess.Sleeping && (req.kind == newRequestDefer || req.kind == newRequestDeferEdit) {
		return
	}
	if !m.closeForRequest() {
		return
	}
	switch req.kind {
	case newRequestDefer:
		m.openDeferPrompt(sess)
	case newRequestDeferEdit:
		m.openDeferEdit(sess)
	case newRequestSleep, newRequestSleepEdit:
		m.openSleepPrompt(sess, req.kind == newRequestSleepEdit)
	}
	m.sel = i
	m.followSelection()
}

// closeForRequest makes room for a requested picker: false, leaving
// everything as it is, when another picker is open or a launch is in flight;
// otherwise it closes the lighter modals and reports true.
func (m *swModel) closeForRequest() bool {
	if m.creating || m.createBusy || m.reopen != nil {
		return false
	}
	m.helpVisible = false
	if m.finding {
		m.endFind()
	}
	if m.deferring {
		m.closeDeferPrompt()
	}
	if m.restore != nil {
		m.restore.picking = false
	}
	return true
}
