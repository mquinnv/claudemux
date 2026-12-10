package main

import "testing"

// The published prefix round-trips: what statePublishValue writes,
// publishedStateKind and publishedBlocked both read back.
func TestBlockedPublishPrefixRoundTrip(t *testing.T) {
	value := statePublishValue(State{Kind: StateBlocked, ToolName: "account"})
	if kind, ok := publishedStateKind(value); !ok || kind != StateBlocked {
		t.Errorf("publishedStateKind(%q) = %v, %v; want StateBlocked", value, kind, ok)
	}
	if reason, ok := publishedBlocked(value); !ok || reason != "account" {
		t.Errorf("publishedBlocked(%q) = %q, %v; want account", value, reason, ok)
	}
}

// A quietDialog prints as its name, so a log line or a test failure says
// which dialog it means.
func TestQuietDialogString(t *testing.T) {
	for d, want := range map[quietDialog]string{
		quietNoDialog:         "none",
		quietPermissionDialog: "permission",
		quietAccountDialog:    "account",
		quietDialog(9):        "quietDialog(9)",
	} {
		if got := d.String(); got != want {
			t.Errorf("quietDialog(%d).String() = %q, want %q", int(d), got, want)
		}
	}
}
