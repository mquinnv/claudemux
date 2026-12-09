package main

import (
	"encoding/json"
	"testing"
	"time"
)

// The remote's header draws the same budget meters as the status page, so
// the queue payload carries them: the default account's budget and, with
// several accounts, a row per account that draws one.
func TestRemoteQueueCarriesBudget(t *testing.T) {
	rl := RateLimits{}
	rl.FiveHour.UsedPercent = 12
	rl.SevenDay.UsedPercent = 34
	rl.SevenDay.ResetsAt = rt0.Add(48 * time.Hour)
	sessions := swSnapshot{Sessions: []swSession{{Name: "a", State: "Idle", Since: rt0, Context: -1}}}

	queue := func(t *testing.T, fleet *webFleet) []byte {
		t.Helper()
		_, _, h := newTestRemote(t, fleet, nil)
		return remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil).Body.Bytes()
	}

	t.Run("no rate limits, no budget", func(t *testing.T) {
		fleet := newWebFleet()
		fleet.publish(sessions, RateLimits{}, false, nil, rt0)
		var raw map[string]any
		if err := json.Unmarshal(queue(t, fleet), &raw); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"budget", "accounts"} {
			if _, ok := raw[k]; ok {
				t.Errorf("queue carries %q with no rate limits published", k)
			}
		}
	})

	t.Run("single account", func(t *testing.T) {
		fleet := newWebFleet()
		fleet.publish(sessions, rl, true, []ModelWindow{{Name: "Fable", UsedPercent: 56, ResetsAt: rt0.Add(time.Hour)}}, rt0)
		var v remoteQueueView
		if err := json.Unmarshal(queue(t, fleet), &v); err != nil {
			t.Fatal(err)
		}
		if v.Budget == nil {
			t.Fatal("no budget in the queue payload")
		}
		if v.Budget.FiveHour.UsedPct != 12 || v.Budget.Weekly.UsedPct != 34 {
			t.Errorf("budget = %+v", v.Budget)
		}
		if len(v.Budget.Models) != 1 || v.Budget.Models[0].Name != "Fable" || v.Budget.Models[0].UsedPct != 56 {
			t.Errorf("models = %+v", v.Budget.Models)
		}
		if v.Budget.Weekly.Color == "" {
			t.Error("weekly window has no gauge color")
		}
		if len(v.Accounts) != 0 {
			t.Errorf("accounts = %+v, want none in single mode", v.Accounts)
		}
	})

	t.Run("several accounts", func(t *testing.T) {
		fleet := newWebFleet()
		fleet.publish(sessions, rl, true, nil, rt0,
			webAccountFacts{Name: "work", Color: "#ff4d4d", RL: rl, RLOK: true},
			webAccountFacts{Name: "unread", Color: "#00ff00"},
			webAccountFacts{Name: "badge", Color: "#0000ff", RL: rl, RLOK: true, BadgeOnly: true})
		// webAccountView embeds *webBudget, which encoding/json can write
		// but not read back, so the rows are decoded into the wire shape.
		var v struct {
			Accounts []struct {
				Name   string     `json:"name"`
				Color  string     `json:"color"`
				Weekly *webWindow `json:"weekly"`
			} `json:"accounts"`
		}
		if err := json.Unmarshal(queue(t, fleet), &v); err != nil {
			t.Fatal(err)
		}
		if len(v.Accounts) != 2 {
			t.Fatalf("accounts = %+v, want work and unread (badge-only draws no row)", v.Accounts)
		}
		if a := v.Accounts[0]; a.Name != "work" || a.Color != "#ff4d4d" || a.Weekly == nil || a.Weekly.UsedPct != 34 {
			t.Errorf("work = %+v", a)
		}
		if a := v.Accounts[1]; a.Name != "unread" || a.Weekly != nil {
			t.Errorf("unread = %+v, want a row with no budget", a)
		}
	})
}
