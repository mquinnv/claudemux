package main

import (
	"slices"
	"testing"
	"time"
)

// The head's d/s/S can name a sleeping session as its blocker, linked to the
// sleeper's stamp, as the lobby can.
func TestHeadDeferScopeIncludesSleepers(t *testing.T) {
	m := model{sessionName: "me", fleetOK: true,
		fleet: []fleetRow{
			{Name: "me", Created: "1", State: "Idle"},
			{Name: "ci", Created: "77", State: "Idle"},
			{Name: "lobby", Created: "2"}, // no state: not a blocker
		},
		asleep: sleepingSet{"nap": "100", "ci": "55", "me": "9"},
	}
	self, rows := m.deferScope()
	if self != "me" {
		t.Fatalf("self = %q", self)
	}
	if _, link, _ := deferSubmit("nap", self, rows, time.Now()); link != (deferLink{On: "nap", Created: "100"}) {
		t.Errorf("link to a sleeper = %+v, want nap@100", link)
	}
	// A live name wins over a record that has it (a hidden collision).
	if _, link, _ := deferSubmit("ci", self, rows, time.Now()); link != (deferLink{On: "ci", Created: "77"}) {
		t.Errorf("link to ci = %+v, want the live ci@77", link)
	}
	if c := deferCandidates(self, rows, nil); !slices.Contains(c, "nap") || slices.Contains(c, "lobby") {
		t.Errorf("candidates = %v, want nap and no lobby", c)
	}
	n := 0
	for _, r := range rows {
		if r.Name == "ci" || r.Name == "me" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("rows = %+v, want one ci and one me", rows)
	}
}
