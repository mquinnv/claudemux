package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// End requests: the phone remote (a different process from every head) asks a
// session to wind itself down by writing one session-scoped tmux option, which
// the head reads through the shared snapshot poll like its defer mark. The
// remote cannot do the teardown itself: only the head knows whether claude is
// resting, whether unpushed work is being asked about, and how to /exit
// cleanly, so the request carries intent and the head decides.
//
// Session-scoped (set with -t, never -g), unlike the fleet-wide conduct
// request: the target is one session, and a global option would be read by
// every head at once.
const endRequestOption = "@claudemux_end_request"

// The two verbs. end is the polite path and only acts once the head's own
// teardown has reached ready; force commits straight to /exit from a resting
// session, which is how a blocked wrap-up asking about unpushed work gets
// overridden from the phone.
const (
	endVerbEnd   = "end"
	endVerbForce = "force"
)

// endRequestMaxAge bounds how long a written request stays live. The head
// polls about once a second, so anything older is a request nobody is waiting
// on — most importantly a leftover from before a head restart, which must never
// end a session the user has since resumed.
const endRequestMaxAge = 60 * time.Second

// endRequestValue is "<verb> <unix-nanos>". Nanoseconds because the value is
// also the head's already-handled marker: two taps inside one second must not
// collapse into one token and swallow the second.
func endRequestValue(verb string, now time.Time) string {
	return fmt.Sprintf("%s %d", verb, now.UnixNano())
}

// parseEndRequest decodes a published value. ok=false for absent, malformed or
// an unknown verb: a request this head cannot name must not be guessed at, and
// this one ends sessions, so an unknown verb is dropped rather than acted on.
func parseEndRequest(v string) (verb string, at time.Time, ok bool) {
	fields := strings.Fields(v)
	if len(fields) != 2 || (fields[0] != endVerbEnd && fields[0] != endVerbForce) {
		return "", time.Time{}, false
	}
	ns, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	return fields[0], time.Unix(0, ns), true
}

// endRequestArgs is the tmux argv writing a request to selfPane's session.
// ok=false without a pane: a target-less set-option would land on whatever
// session tmux guesses, and this one ends sessions.
func endRequestArgs(pane, verb string, now time.Time) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	return []string{"set-option", "-t", pane, endRequestOption, endRequestValue(verb, now)}, true
}

// endRequestClearArgs is the tmux argv consuming a request, so a handled (or
// refused) one is not re-read on the next poll or after a head restart.
func endRequestClearArgs(pane string) ([]string, bool) {
	if pane == "" {
		return nil, false
	}
	return []string{"set-option", "-t", pane, "-u", endRequestOption}, true
}
