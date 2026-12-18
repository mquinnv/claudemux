package main

import (
	"testing"
	"time"
)

func TestLeastUsedAccount(t *testing.T) {
	now := time.Now()
	cc := ClaudeConfig{Select: selectLeastUsed, DefaultAccount: "a", Accounts: map[string]ClaudeAccount{
		"a": {}, "b": {ConfigDir: "~/.claude-b"},
	}}
	pct := func(five, week int) acctMeter {
		return acctMeterOf(RateLimits{
			FiveHour: Window{UsedPercent: five, ResetsAt: now.Add(time.Hour)},
			SevenDay: Window{UsedPercent: week, ResetsAt: now.Add(48 * time.Hour)},
		}, true, now)
	}
	unknown := acctMeter{State: acctUnknown}
	spent := acctMeterOf(RateLimits{
		FiveHour: Window{UsedPercent: 95, ResetsAt: now.Add(-time.Minute)},
		SevenDay: Window{UsedPercent: 10, ResetsAt: now.Add(48 * time.Hour)},
	}, true, now)
	for _, tc := range []struct {
		name string
		a, b acctMeter
		want string
	}{
		{"b lower", pct(50, 0), pct(20, 0), "b"},
		{"a lower", pct(20, 0), pct(50, 0), "a"},
		{"tie goes to default", pct(30, 0), pct(30, 0), "a"},
		{"weekly counts", pct(10, 60), pct(30, 20), "b"},
		{"maxed default, unknown other", pct(100, 0), unknown, "b"},
		{"unknown default, known 90 other", unknown, pct(90, 0), "b"},
		{"both unknown", unknown, unknown, "a"},
		{"spent window counts as reset", pct(40, 0), spent, "b"},
		{"both maxed falls to default", pct(100, 100), pct(100, 80), "a"},
	} {
		got := leastUsedAccount(cc, func(n string) acctMeter {
			if n == "a" {
				return tc.a
			}
			return tc.b
		})
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	single := ClaudeConfig{DefaultAccount: "a", Accounts: map[string]ClaudeAccount{"a": {}}}
	if got := leastUsedAccount(single, func(string) acctMeter { return acctMeter{State: acctMaxed} }); got != "a" {
		t.Errorf("single: got %q, want a", got)
	}
}

func TestPreselectLeastUsedMode(t *testing.T) {
	cc := ClaudeConfig{Select: selectLeastUsed, DefaultAccount: "a", Accounts: map[string]ClaudeAccount{
		"a": {}, "b": {ConfigDir: "~/.claude-b"},
	}}
	free := func(p int) acctMeter { return acctMeter{State: acctFree, Pressure: p} }
	if got, why := preselectAccount(cc, func(n string) acctMeter {
		if n == "a" {
			return free(50)
		}
		return free(20)
	}); got != "b" || why != preselectLeastUsed {
		t.Errorf("a50/b20: got %q, %v", got, why)
	}
	if got, why := preselectAccount(cc, func(n string) acctMeter {
		if n == "a" {
			return free(20)
		}
		return free(50)
	}); got != "a" || why != preselectNone {
		t.Errorf("a20/b50: got %q, %v", got, why)
	}
}
