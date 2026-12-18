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

// newRequestKind is what a request asks the lobby to open.
type newRequestKind int

const (
	// newRequestProjects opens the new-session picker on the project list,
	// as the lobby's `n` does.
	newRequestProjects newRequestKind = iota
	// newRequestAccounts opens it on the account list, as `N` does.
	newRequestAccounts
	// newRequestReopen opens the reopen picker, as `u` does.
	newRequestReopen
)

// The request's verbs, one per kind. One option carries all three: a press is
// one request, and the newest press is the one the user means.
const (
	newRequestVerb         = "new"
	newRequestAccountsVerb = "new-accounts"
	newRequestReopenVerb   = "reopen"
)

func (k newRequestKind) verb() string {
	switch k {
	case newRequestAccounts:
		return newRequestAccountsVerb
	case newRequestReopen:
		return newRequestReopenVerb
	}
	return newRequestVerb
}

// newRequestValue is "<verb> <unix-nanos>". Like conductRequestValue the
// value is also the lobby's already-applied marker, so it is unique per press.
func newRequestValue(kind newRequestKind, now time.Time) string {
	return fmt.Sprintf("%s %d", kind.verb(), now.UnixNano())
}

// parseNewRequest decodes a published request against now, returning the raw
// value as the dedup token. ok=false for absent, malformed, an unknown verb,
// or a request older than conductStaleAfter: a press is live for a few polls,
// and a lobby starting up never fires one left over from before it existed.
func parseNewRequest(v string, now time.Time) (tok string, kind newRequestKind, ok bool) {
	fields := strings.Fields(v)
	if len(fields) != 2 {
		return "", 0, false
	}
	switch fields[0] {
	case newRequestVerb:
		kind = newRequestProjects
	case newRequestAccountsVerb:
		kind = newRequestAccounts
	case newRequestReopenVerb:
		kind = newRequestReopen
	default:
		return "", 0, false
	}
	ns, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return "", 0, false
	}
	if now.Sub(time.Unix(0, ns)) >= conductStaleAfter {
		return "", 0, false
	}
	return v, kind, true
}

// switcherLobbyRequest publishes the request, then moves client to the lobby,
// where the picker opens. The request goes first, so any poll that sees the
// client arrive also sees why it came.
func switcherLobbyRequest(client string, kind newRequestKind) error {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	if _, err := swTmux(ctx, "set-option", "-g", newRequestOption, newRequestValue(kind, time.Now())); err != nil {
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
func (m *swModel) applyLobbyRequest(kind newRequestKind, now time.Time) {
	switch kind {
	case newRequestReopen:
		m.openRequestedReopen(now)
	default:
		m.openRequestedPicker(kind == newRequestAccounts, now)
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
