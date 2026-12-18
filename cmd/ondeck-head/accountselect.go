package main

import (
	"sort"
	"time"
)

// acctMeter is what account ranking knows about one account: its state
// (unknown / free / maxed) and its pressure, the larger of its five-hour and
// weekly used percent (swWindowPct, so a spent window counts as 0).
type acctMeter struct {
	State    acctMeterState
	Pressure int
}

// acctMeterOf folds rate-limit facts into an acctMeter.
func acctMeterOf(rl RateLimits, ok bool, now time.Time) acctMeter {
	// A window with no reset time decodes as time.Unix(0, 0); that is
	// missing data, not a reset, so its percentage stands.
	pct := func(w Window) int {
		if w.ResetsAt.Unix() <= 0 {
			return w.UsedPercent
		}
		return swWindowPct(w, now)
	}
	p := pct(rl.FiveHour)
	if w := pct(rl.SevenDay); w > p {
		p = w
	}
	return acctMeter{State: acctStateOf(rl, ok, now), Pressure: p}
}

// leastUsedAccount is the account with the most usage headroom: known and
// not maxed (lowest pressure first), then unknown, then maxed. Ties go to
// the default account, then to the sorted name. Among maxed accounts the
// same pressure-then-tie rule applies. With nothing known it is the default,
// and in single-account mode it is always the default.
func leastUsedAccount(cc ClaudeConfig, meter func(name string) acctMeter) string {
	def := cc.Default()
	if !cc.Multi() {
		return def
	}
	names := cc.Names()
	sort.Strings(names)
	rank := func(m acctMeter) int {
		switch m.State {
		case acctFree:
			return 0
		case acctUnknown:
			return 1
		}
		return 2
	}
	best, bestM := "", acctMeter{}
	for _, n := range names {
		m := meter(n)
		if best == "" {
			best, bestM = n, m
			continue
		}
		rn, rb := rank(m), rank(bestM)
		better := rn < rb
		if rn == rb {
			switch {
			case m.Pressure < bestM.Pressure:
				better = true
			case m.Pressure == bestM.Pressure && n == def:
				better = true
			}
		}
		if better {
			best, bestM = n, m
		}
	}
	if best == "" {
		return def
	}
	return best
}
