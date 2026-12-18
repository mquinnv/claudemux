package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The switcher popup's `n`: open the lobby's new-session picker.
//
// The picker lives in the lobby (swnewpicker.go), with the accounts, meters
// and project list it needs, so the popup does not grow a second one. It
// leaves a request here, moves its client to the lobby and closes; the lobby
// applies the request on its next poll, the way it applies a head's space
// (conductRequestOption).
const newRequestOption = "@claudemux_new_request"

// The request's verbs: `n` opens the picker on the project list, `N` on the
// account list, as the same keys do in the lobby.
const (
	newRequestVerb         = "new"
	newRequestAccountsVerb = "new-accounts"
)

// newRequestValue is "<verb> <unix-nanos>". Like conductRequestValue the
// value is also the lobby's already-applied marker, so it is unique per press.
func newRequestValue(accountsFirst bool, now time.Time) string {
	verb := newRequestVerb
	if accountsFirst {
		verb = newRequestAccountsVerb
	}
	return fmt.Sprintf("%s %d", verb, now.UnixNano())
}

// parseNewRequest decodes a published request against now, returning the raw
// value as the dedup token. ok=false for absent, malformed, an unknown verb,
// or a request older than conductStaleAfter: a press is live for a few polls,
// and a lobby starting up never fires one left over from before it existed.
func parseNewRequest(v string, now time.Time) (tok string, accountsFirst, ok bool) {
	fields := strings.Fields(v)
	if len(fields) != 2 {
		return "", false, false
	}
	switch fields[0] {
	case newRequestVerb:
	case newRequestAccountsVerb:
		accountsFirst = true
	default:
		return "", false, false
	}
	ns, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return "", false, false
	}
	if now.Sub(time.Unix(0, ns)) >= conductStaleAfter {
		return "", false, false
	}
	return v, accountsFirst, true
}

// switcherNewSession is the popup's `n`/`N`: publish the request, then move
// client to the lobby, where the picker opens. The request goes first, so any
// poll that sees the client arrive also sees why it came.
func switcherNewSession(client string, accountsFirst bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	if _, err := swTmux(ctx, "set-option", "-g", newRequestOption, newRequestValue(accountsFirst, time.Now())); err != nil {
		return switcherExecErr(err)
	}
	_, err := swTmux(ctx, "switch-client", "-c", client, "-t", "="+swLobbySession)
	return switcherExecErr(err)
}

// openRequestedPicker answers a popup's request. Another picker, or a launch
// already in flight, wins: the request is dropped, as a second `n` in the
// lobby would be. Lighter modals (help, find, the defer prompt, the restore
// picker) are closed, since the user has just asked for something else.
func (m *swModel) openRequestedPicker(accountsFirst bool, now time.Time) {
	if m.creating || m.createBusy || m.reopen != nil {
		return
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
	m.openNewPicker(accountsFirst, now)
}
