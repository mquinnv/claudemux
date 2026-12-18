package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The switcher popup's ⌫: back to the previous session, without snoozing
// the one being left.
//
// The conductor moves the user on the moment they hand a session back, and a
// thought that arrives a second too late (or a forgotten #stay) means going
// back by hand. Done through the popup's Enter, that reads to the conductor
// as a walk-away: the session it had just brought the user to is snoozed and
// loses its place in line, though the user never looked at it. ⌫ says what
// actually happened. It leaves a request here naming the session it is
// leaving, then switches; the lobby notes the request on its next poll, and
// the conductor's walk-away branch spares that session (conductor.noteBack).
const backRequestOption = "@claudemux_back_request"

// backRequestValue is "<left> <unix-nanos>". The timestamp makes the value
// unique per press, so it doubles as the lobby's already-noted marker, as
// newRequestValue does.
func backRequestValue(left string, now time.Time) string {
	return fmt.Sprintf("%s %d", left, now.UnixNano())
}

// parseBackRequest decodes a published request against now, returning the
// raw value as the dedup token and the session the popup left. ok=false for
// absent, malformed, or a request older than conductStaleAfter: a press is
// live for a few polls, and a lobby starting up never acts on one left over
// from before it existed. Session names carry no spaces, but the split is on
// the last space all the same, so the timestamp is always the last field.
func parseBackRequest(v string, now time.Time) (tok, left string, ok bool) {
	i := strings.LastIndexByte(v, ' ')
	if i <= 0 {
		return "", "", false
	}
	left = v[:i]
	ns, err := strconv.ParseInt(v[i+1:], 10, 64)
	if err != nil || strings.TrimSpace(left) == "" {
		return "", "", false
	}
	if now.Sub(time.Unix(0, ns)) >= conductStaleAfter {
		return "", "", false
	}
	return v, left, true
}

// switcherBack is the popup's ⌫: publish the request, then move client to
// target. The request goes first, so any poll that sees the client move also
// sees why it moved, and the conductor never reads the move as a walk-away.
func switcherBack(client, left, target string) error {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCallTimeout)
	defer cancel()
	if _, err := swTmux(ctx, "set-option", "-g", backRequestOption, backRequestValue(left, time.Now())); err != nil {
		return switcherExecErr(err)
	}
	_, err := swTmux(ctx, "switch-client", "-c", client, "-t", "="+target)
	return switcherExecErr(err)
}
