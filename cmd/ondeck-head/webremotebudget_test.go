package main

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

// The remote's header draws the same budget meters as the status page, so
// the queue payload carries them: the default account's budget and, with
// several accounts, a row per account that draws one.
func TestRemoteQueueCarriesBudget(t *testing.T) {
	rl := RateLimits{}
	rl.FiveHour.UsedPercent = 12
	rl.FiveHour.ResetsAt = rt0.Add(2 * time.Hour)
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

// The queue's budgets carry the lobby's burn gauge, computed by the same
// functions as the terminal's meter row (burnPctPerHour, burnFillPct,
// burnColor), for the default account and for each account row. Facts with
// no samples send no burn.
func TestRemoteQueueCarriesBurn(t *testing.T) {
	rl := RateLimits{}
	rl.FiveHour.UsedPercent = 40
	sessions := swSnapshot{Sessions: []swSession{{Name: "a", State: "Idle", Since: rt0, Context: -1}}}
	// 10 points over the last five minutes: 120%/h, past the gauge's max.
	hot := []pctSample{{at: rt0.Add(-6 * time.Minute), pct: 30}, {at: rt0.Add(-time.Minute), pct: 40}}
	// 1 point over five minutes: 12%/h, under the warn line.
	calm := []pctSample{{at: rt0.Add(-6 * time.Minute), pct: 39}, {at: rt0.Add(-time.Minute), pct: 40}}

	fleet := newWebFleet()
	fleet.setSamples(hot)
	fleet.publish(sessions, rl, true, nil, rt0,
		webAccountFacts{Name: "work", Color: "#ff4d4d", RL: rl, RLOK: true, Samples: calm},
		webAccountFacts{Name: "nosamples", Color: "#00ff00", RL: rl, RLOK: true})
	_, _, h := newTestRemote(t, fleet, nil)
	var v struct {
		Budget   *webBudget `json:"budget"`
		Accounts []struct {
			Name string   `json:"name"`
			Burn *webBurn `json:"burn"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(remoteDo(t, h, "GET", "/api/remote/queue", testRemoteToken, nil).Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	want := func(samples []pctSample) webBurn {
		p := burnPctPerHour(samples, rt0)
		return webBurn{PerHour: int(math.RoundToEven(p)), FillPct: burnFillPct(p), Color: burnColor(p)}
	}
	if v.Budget == nil || v.Budget.Burn == nil || *v.Budget.Burn != want(hot) {
		t.Errorf("default burn = %+v, want %+v", v.Budget, want(hot))
	}
	if v.Budget != nil && v.Budget.Burn != nil && (v.Budget.Burn.PerHour != 120 || v.Budget.Burn.FillPct != 100 || v.Budget.Burn.Color != thresholdColor(85)) {
		t.Errorf("hot burn = %+v, want 120%%/h, full, red", *v.Budget.Burn)
	}
	if len(v.Accounts) != 2 {
		t.Fatalf("accounts = %+v", v.Accounts)
	}
	if b := v.Accounts[0].Burn; b == nil || *b != want(calm) || b.PerHour != 12 {
		t.Errorf("work burn = %+v, want %+v", b, want(calm))
	}
	if b := v.Accounts[1].Burn; b != nil {
		t.Errorf("an account with no samples sent burn %+v", b)
	}

	// The status page never has the samples: no burn there.
	fv := fleet.view()
	if fv.Budget != nil && fv.Budget.Burn != nil {
		t.Errorf("status page budget carries burn %+v", fv.Budget.Burn)
	}
}

// The switchboard's preview polls the session with preview=1: the screen,
// as the terminal's preview captures it, and never the summary model's
// drafting or the next stop's prefetch.
func TestRemoteSessionPreviewNeverDrafts(t *testing.T) {
	s := idleSession()
	next := swSession{Name: "b", State: "Idle", Since: rt0.Add(time.Minute), ClaudePane: "%2", Context: -1}
	gen := &fakeSuggester{out: []remoteSuggestion{{Label: "run tests", Text: "run the tests"}}}
	r, ft, h := newTestRemote(t, testFleet(s, next), gen)
	ft.screens["%1"] = idleScreen("")
	ft.screens["%2"] = idleScreen("")

	v := decodeSessionView(t, remoteDo(t, h, "GET", "/api/remote/session?name=a&preview=1", testRemoteToken, nil))
	if !strings.Contains(v.Screen, "Tests pass") || v.ScreenError != "" {
		t.Fatalf("preview detail = %+v", v)
	}
	if v.Suggestions.Status != suggestStatusOff {
		t.Errorf("preview suggestions = %+v, want off", v.Suggestions)
	}
	time.Sleep(50 * time.Millisecond)
	if gen.count() != 0 {
		t.Errorf("preview started %d suggestion calls, want 0", gen.count())
	}
	// Nothing was started for either: both still need their first call.
	if !r.suggest.needsCall(s) {
		t.Error("preview started drafting for a")
	}
	if !r.suggest.needsCall(next) {
		t.Error("preview prefetched b")
	}
}
