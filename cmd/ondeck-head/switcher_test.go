package main

import (
	"reflect"
	"testing"
	"time"
)

func swNames(rows []swSession) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Name)
	}
	return out
}

func namedSessions(names ...string) []swSession {
	out := make([]swSession, 0, len(names))
	for _, n := range names {
		out = append(out, swSession{Name: n})
	}
	return out
}

func TestSwitcherHoldFresh(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	v := switcherHoldValue("c1", now)
	if !switcherHoldFresh(v, now) {
		t.Errorf("hold should be fresh at its own timestamp")
	}
	if !switcherHoldFresh(v, now.Add(2999*time.Millisecond)) {
		t.Errorf("hold should be fresh just under the TTL")
	}
	if switcherHoldFresh(v, now.Add(3*time.Second)) {
		t.Errorf("hold should be stale at the TTL")
	}
	for _, bad := range []string{"", "garbage", "c1\tabc"} {
		if switcherHoldFresh(bad, now) {
			t.Errorf("%q must not count as fresh", bad)
		}
	}
	if !switcherHoldFresh(v, now.Add(-5*time.Second)) {
		t.Errorf("a timestamp slightly in the future counts as fresh")
	}
}

func TestParseLastAttached(t *testing.T) {
	// Fields after the second (the switcher's globals) are ignored.
	got := parseLastAttached("a\t100\nb\t\nc\t0\nd\t300\tconducting 5\tC-b\n")
	want := map[string]int64{"a": 100, "d": 300}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSwitcherOrder(t *testing.T) {
	in := namedSessions("x", "y", "z", "w")
	got := switcherOrder(in, map[string]int64{"x": 100, "y": 300, "z": 200}, "z")
	if want := []string{"z", "y", "x", "w"}; !reflect.DeepEqual(swNames(got), want) {
		t.Errorf("order = %v, want %v", swNames(got), want)
	}
	if want := []string{"x", "y", "z", "w"}; !reflect.DeepEqual(swNames(in), want) {
		t.Errorf("input mutated: %v", swNames(in))
	}
}

func TestSwitcherOrderNeverAttachedByName(t *testing.T) {
	got := switcherOrder(namedSessions("b", "a"), nil, "")
	if want := []string{"a", "b"}; !reflect.DeepEqual(swNames(got), want) {
		t.Errorf("order = %v, want %v", swNames(got), want)
	}
}

func TestSwitcherStartIndex(t *testing.T) {
	cases := []struct {
		rows    []swSession
		current string
		want    int
	}{
		{namedSessions("z", "y"), "z", 1},
		{namedSessions("z"), "z", 0},
		{namedSessions("y", "x"), "z", 0},
		{nil, "z", 0},
	}
	for _, c := range cases {
		if got := switcherStartIndex(c.rows, c.current); got != c.want {
			t.Errorf("startIndex(%v,%q) = %d, want %d", swNames(c.rows), c.current, got, c.want)
		}
	}
}

func TestSwitcherFilter(t *testing.T) {
	rows := []swSession{
		{Name: "Alpha"},
		{Name: "b", Topic: "Fix Login"},
		{Name: "c", Prompt: "deploy the THING"},
	}
	for q, want := range map[string][]string{
		"alp":     {"Alpha"},
		"login":   {"b"},
		"thing":   {"c"},
		"":        {"Alpha", "b", "c"},
		"nomatch": {},
	} {
		got := switcherFilter(rows, q)
		if len(got) != len(want) {
			t.Errorf("filter %q = %v, want %v", q, swNames(got), want)
			continue
		}
		for i := range want {
			if got[i].Name != want[i] {
				t.Errorf("filter %q = %v, want %v", q, swNames(got), want)
			}
		}
	}
}
