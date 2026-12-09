package main

import (
	"net/http"
	"testing"
)

// The account dialog's default row exits Claude Code on Enter, and its Esc
// does the same. Neither remote's dialog parser has a row for it: these tests
// pin the screen readers that keep both from offering a numbered option or
// typing text into it. (The web remote's blocked card offers Up/Down/Enter on
// purpose; see webremote.html.)
var remoteBlockedFixtures = []string{"dialog_account.txt", "dialog_account_org.txt", "dialog_account_using.txt"}

// The glasses have no Blocked guard of their own. They are safe because the
// dialog parser reads the account dialog as no dialog, and "Blocked:account"
// is a waiting state: desk, with nothing to press. Asking and Awaiting are
// waiting states too, and the quiet watch never changes either to Blocked
// (quietOverride), so a session published as one of them with the account
// dialog on its pane gets the same detail.
func TestRemoteBlockedDetailIsDeskWithNoOptions(t *testing.T) {
	for _, name := range remoteBlockedFixtures {
		screen := readFixture(t, name)
		if k := parsePaneDialog(screen).Kind; k != dialogNone {
			t.Errorf("%s: parsePaneDialog kind = %v, want dialogNone", name, k)
		}
		for _, state := range []string{"Blocked:account", "Asking", "Awaiting"} {
			d := buildRemoteDetail(remoteInputs{
				Sess:      swSession{Name: "a", State: state, Since: rt0, ClaudePane: "%1"},
				Capture:   screen,
				CaptureE:  screen,
				LastText:  "Both agents are running.",
				Suggested: []string{"continue"},
				Replies:   []string{"yes", "no"},
			})
			if d.Kind != "desk" || d.Note != noteAtDesk {
				t.Errorf("%s %s: kind %q note %q, want desk / %q", name, state, d.Kind, d.Note, noteAtDesk)
			}
			if len(d.Options) != 0 {
				t.Errorf("%s %s: the glasses were offered %+v over the account dialog", name, state, d.Options)
			}
		}
	}
}

// Before the head detects the dialog the session still publishes Idle. The
// glasses then rely on promptEmpty refusing the screen: no reply or
// suggestion may be offered, since either would be typed into the dialog.
func TestRemoteBlockedDetailBeforeDetectionOffersNothing(t *testing.T) {
	for _, name := range remoteBlockedFixtures {
		screen := readFixture(t, name)
		d := buildRemoteDetail(remoteInputs{
			Sess:      swSession{Name: "a", State: "Idle", Since: rt0, ClaudePane: "%1"},
			Capture:   screen,
			CaptureE:  screen,
			LastText:  "Both agents are running.",
			Suggested: []string{"continue"},
			Replies:   []string{"yes", "no"},
		})
		if len(d.Options) != 0 {
			t.Errorf("%s: an Idle session showing the account dialog was offered %+v", name, d.Options)
		}
		if d.Note != noteDraft {
			t.Errorf("%s: note = %q, want %q", name, d.Note, noteDraft)
		}
	}
}

// The prompt readers must never take the account dialog for an empty input
// box, nor for a box with a draft in it (a draft is what Replace clears).
func TestRemoteBlockedPromptReadersRefuseAccountDialog(t *testing.T) {
	for _, name := range remoteBlockedFixtures {
		screen := readFixture(t, name)
		for _, vim := range []bool{false, true} {
			if promptEmpty(screen, vim) {
				t.Errorf("%s vim=%v: promptEmpty read the account dialog as an empty prompt", name, vim)
			}
			empty, code := remotePromptState(screen, vim)
			if empty || code != "unrecognized" {
				t.Errorf("%s vim=%v: remotePromptState = (%v, %q), want (false, \"unrecognized\")", name, vim, empty, code)
			}
		}
	}
}

// A send that presses no Escape looks for the account dialog only on a session
// published as Blocked; the Escape of dismiss-and-send has its own pane read
// (see TestRemoteSendEscapeRefusedOverAccountDialog). On a session published
// as Idle with the dialog on its pane, such a send (even one allowed to
// replace a draft) must stop at the unrecognised screen with nothing pressed
// or typed.
func TestRemoteBlockedSendBeforeDetectionTypesNothing(t *testing.T) {
	for _, name := range remoteBlockedFixtures {
		s := idleSession()
		_, ft, h := newTestRemote(t, testFleet(s), &fakeSuggester{})
		ft.screens["%1"] = readFixture(t, name)
		rec := remoteDo(t, h, "POST", "/api/remote/send", testRemoteToken,
			remoteSendReq{Name: "a", Episode: webRemoteEpisode(s), Text: "continue", Replace: true})
		if rec.Code != http.StatusConflict || remoteCode(t, rec) != "unrecognized" {
			t.Errorf("%s: got %d %s, want 409 unrecognized", name, rec.Code, rec.Body)
		}
		if got := ft.log(); len(got) != 0 {
			t.Errorf("%s: wrote into the account dialog: %q", name, got)
		}
	}
}
