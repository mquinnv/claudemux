package main

import (
	"reflect"
	"testing"
	"time"
)

func TestParseDeferMarkEvent(t *testing.T) {
	m := parseDeferMark("1\t@beejax-roll\t\t\t\tbeejax-roll\t1700000000000")
	if want := (deferEvent{Name: "beejax-roll", Since: "1700000000000"}); m.Event != want {
		t.Errorf("Event = %+v, want %+v", m.Event, want)
	}
	if !m.Event.set() {
		t.Error("event not set")
	}
	if old := parseDeferMark("1\twhy\ts2\t200\t1"); old.Event != (deferEvent{}) {
		t.Errorf("old 5-field line gave Event %+v", old.Event)
	}
	if (deferEvent{Name: "Bad", Since: "1"}).set() || (deferEvent{Name: "ok", Since: "0"}).set() || (deferEvent{Name: "ok"}).set() {
		t.Error("invalid events must not be set")
	}
}

// argsHas reports whether argv contains the consecutive words.
func argsHas(argv []string, words ...string) bool {
	for i := 0; i+len(words) <= len(argv); i++ {
		if reflect.DeepEqual(argv[i:i+len(words)], words) {
			return true
		}
	}
	return false
}

func TestDeferEventArgsOneChain(t *testing.T) {
	a := deferEventArgs("%1", deferOnValue, "@beejax-roll", deferEvent{Name: "beejax-roll", Since: "1700000000000"})
	for _, w := range [][]string{
		{"set-option", "-t", "%1", deferOption, deferOnValue},
		{"set-option", "-t", "%1", deferReasonOption, "@beejax-roll"},
		{"set-option", "-t", "%1", deferEventOption, "beejax-roll"},
		{"set-option", "-t", "%1", deferEventSinceOption, "1700000000000"},
		{"set-option", "-t", "%1", "-u", deferOnOption},
		{"set-option", "-t", "%1", "-u", deferOnCreatedOption},
		{"set-option", "-t", "%1", "-u", deferOnSeenOption},
	} {
		if !argsHas(a, w...) {
			t.Errorf("argv %q lacks %q", a, w)
		}
	}
	if a[0] != "set-option" {
		t.Errorf("argv starts %q", a[0])
	}
}

func TestClearUnsetsEvent(t *testing.T) {
	a := deferArgs("%1", false, "")
	for _, o := range []string{deferEventOption, deferEventSinceOption} {
		if !argsHas(a, "set-option", "-t", "%1", "-u", o) {
			t.Errorf("clear lacks -u %s: %q", o, a)
		}
	}
}

func TestLinkedSetUnsetsEvent(t *testing.T) {
	a := deferLinkedArgs("%1", deferOnValue, "r", deferLink{On: "s2", Created: "200"})
	for _, o := range []string{deferEventOption, deferEventSinceOption} {
		if !argsHas(a, "set-option", "-t", "%1", "-u", o) {
			t.Errorf("linked set lacks -u %s: %q", o, a)
		}
	}
}

func TestEventReason(t *testing.T) {
	for _, c := range [][3]string{
		{"beejax-roll", "", "@beejax-roll"},
		{"beejax-roll", "clean flags", "@beejax-roll clean flags"},
		{"beejax-roll", "@beejax-roll", "@beejax-roll"},
		{"beejax-roll", "  \t", "@beejax-roll"},
	} {
		if got := eventReason(c[0], c[1]); got != c[2] {
			t.Errorf("eventReason(%q,%q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestEventInText(t *testing.T) {
	for _, c := range []struct {
		in   string
		name string
		ok   bool
	}{
		{"@beejax-roll", "beejax-roll", true},
		{"@beejax-roll clean up", "beejax-roll", true},
		{"beejax-roll", "", false},
		{"@", "", false},
		{"@Bad", "", false},
		{"email me@x", "", false},
	} {
		name, ok := eventInText(c.in)
		if name != c.name || ok != c.ok {
			t.Errorf("eventInText(%q) = %q,%v want %q,%v", c.in, name, ok, c.name, c.ok)
		}
	}
}

func TestSinceNow(t *testing.T) {
	if got := sinceNow(timeFromMilli(1700000000123)); got != "1700000000123" {
		t.Errorf("sinceNow = %q", got)
	}
}

func timeFromMilli(ms int64) time.Time { return time.UnixMilli(ms) }
