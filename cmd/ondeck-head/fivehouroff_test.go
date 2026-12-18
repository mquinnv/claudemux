package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func offRL(now time.Time, week int) RateLimits {
	return RateLimits{
		FiveHour: Window{UsedPercent: 0, ResetsAt: time.Unix(0, 0)},
		SevenDay: Window{UsedPercent: week, ResetsAt: now.Add(3 * 24 * time.Hour)},
	}
}

func plainParts(gs gaugeSet) []string {
	out := make([]string, len(gs.parts))
	for i, p := range gs.parts {
		out[i] = ansi.Strip(p)
	}
	return out
}

func TestRateGaugesFiveHourOffCollapsed(t *testing.T) {
	now := time.Now()
	samples := []pctSample{{at: now.Add(-10 * time.Minute), pct: 10}, {at: now, pct: 20}}
	parts := plainParts(rateGauges(offRL(now, 12), nil, samples, now, defaultBarW))
	if len(parts) == 0 || parts[0] != "5h off" {
		t.Fatalf("parts = %q, want first 5h off", parts)
	}
	all := strings.Join(parts, " ")
	if strings.Contains(all, "burn") || strings.Contains(all, "7:00p") || strings.Contains(all, "empty in") {
		t.Fatalf("collapsed off parts = %q", parts)
	}
	if !strings.Contains(all, "wk") {
		t.Fatalf("wk missing: %q", parts)
	}
}

func TestRateGaugesFiveHourOffPadded(t *testing.T) {
	now := time.Now()
	rl := offRL(now, 12)
	padded := plainParts(rateGaugesMode(rl, nil, nil, now, defaultBarW, fiveHourOffPadded))
	on := plainParts(rateGaugesMode(swRL(20, 12), nil, nil, now, defaultBarW, fiveHourOn))
	if len(padded) != len(on) {
		t.Fatalf("padded has %d segments, on has %d", len(padded), len(on))
	}
	if !strings.Contains(padded[0], "off") || strings.Contains(padded[0], "%→") {
		t.Errorf("5h segment = %q", padded[0])
	}
	if !strings.Contains(padded[1], "—") || strings.Contains(padded[1], "%/h") {
		t.Errorf("burn segment = %q", padded[1])
	}
}

func TestSwMetersLineMixedFiveHourAligned(t *testing.T) {
	cfg := swTwoAccounts(t)
	m := newSwModelFor("", cfg)
	m.width, m.height = 140, 40
	now := time.Now()
	next, _ := m.Update(swSnapshotMsg{at: now, snap: swAcctSnap("bespoke", "ameriglide"),
		rl: map[string]RateLimits{"ameriglide": swRL(41, 31), "bespoke": offRL(now, 82)}})
	m = next.(swModel)
	lines := strings.Split(ansi.Strip(swMetersLine(m, now)), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	if !strings.Contains(lines[1], "off") || !strings.Contains(lines[1], "—") {
		t.Errorf("off row = %q", lines[1])
	}
	col := func(l string) int { return len([]rune(l[:strings.Index(l, "wk")])) }
	i0, i1 := col(lines[0]), col(lines[1])
	if i0 < 0 || i0 != i1 {
		t.Errorf("wk columns differ (%d vs %d):\n%q\n%q", i0, i1, lines[0], lines[1])
	}
}

func TestSwMetersLineAllOffCollapsed(t *testing.T) {
	cfg := swTwoAccounts(t)
	m := newSwModelFor("", cfg)
	m.width, m.height = 140, 40
	now := time.Now()
	next, _ := m.Update(swSnapshotMsg{at: now, snap: swAcctSnap("bespoke", "ameriglide"),
		rl: map[string]RateLimits{"ameriglide": offRL(now, 31), "bespoke": offRL(now, 82)}})
	m = next.(swModel)
	for _, l := range strings.Split(ansi.Strip(swMetersLine(m, now)), "\n") {
		if !strings.Contains(l, "5h off") || strings.Contains(l, "burn") {
			t.Errorf("row = %q", l)
		}
	}
}

func TestCreditGaugesFiveHourOffExhaustedWeek(t *testing.T) {
	now := time.Now()
	amount := 500.0
	rl := offRL(now, 100)
	credits := PrepaidCredits{Enabled: true, Amount: &amount, Currency: "USD", FetchedAt: now}
	for _, mode := range []fiveHourMode{fiveHourOffCollapsed, fiveHourOffPadded} {
		gs := creditGaugesMode(rl, nil, nil, now, defaultBarW, credits, mode)
		s := strings.Join(plainParts(gs), " ")
		if !strings.Contains(s, "$5.00") {
			t.Errorf("mode %d: credit missing: %q", mode, s)
		}
		if strings.Contains(s, "wk ") {
			t.Errorf("mode %d: exhausted wk still drawn: %q", mode, s)
		}
	}
}

func TestWebBudgetFiveHourOff(t *testing.T) {
	now := time.Now()
	b, _ := json.Marshal(webBudgetFor(offRL(now, 12), nil, nil, now))
	var raw struct {
		FiveHour map[string]any `json:"five_hour"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.FiveHour == nil || raw.FiveHour["off"] != true {
		t.Fatalf("five_hour = %v, want present with off:true (%s)", raw.FiveHour, b)
	}
	b, _ = json.Marshal(webBudgetFor(swRL(20, 12), nil, nil, now))
	if strings.Contains(string(b), `"off"`) {
		t.Errorf("on window carries off: %s", b)
	}
}

func TestFiveHourOffCollapsedDropsOffFirstWhenNarrow(t *testing.T) {
	now := time.Now()
	rl := offRL(now, 12)
	build := func(barW int) gaugeSet {
		return creditGaugesMode(rl, nil, nil, now, barW, PrepaidCredits{}, fiveHourOffCollapsed)
	}
	full := ansi.Strip(fitGaugeLine(build, 200))
	if !strings.Contains(full, "5h off") || !strings.Contains(full, "wk") {
		t.Fatalf("wide = %q", full)
	}
	wkOnly := ansi.Strip(selectedGauges(build(defaultBarW), []int{1}))
	narrow := ansi.Strip(fitGaugeLine(build, lipgloss.Width(wkOnly)))
	if strings.Contains(narrow, "5h off") || !strings.Contains(narrow, "wk") {
		t.Fatalf("narrow = %q, want wk kept and 5h off dropped", narrow)
	}
}

func TestFiveHourOffPlaceholdersDoNotCountAsBars(t *testing.T) {
	now := time.Now()
	rl := offRL(now, 12)
	gs := creditGaugesMode(rl, nil, nil, now, defaultBarW, PrepaidCredits{}, fiveHourOffCollapsed)
	if n := keptBarCount(gs, []int{0, 1}); n != 1 {
		t.Errorf("collapsed bar count = %d, want 1", n)
	}
	gs = creditGaugesMode(rl, nil, nil, now, defaultBarW, PrepaidCredits{}, fiveHourOffPadded)
	if n := keptBarCount(gs, []int{0, 1, 2}); n != 1 {
		t.Errorf("padded bar count = %d, want 1", n)
	}
}
