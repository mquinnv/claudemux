package main

import (
	"reflect"
	"testing"
	"time"
)

func TestEndRequestRoundTrip(t *testing.T) {
	at := time.Unix(1754700000, 123456789)
	for _, verb := range []string{endVerbEnd, endVerbForce} {
		v := endRequestValue(verb, at)
		gotVerb, gotAt, ok := parseEndRequest(v)
		if !ok || gotVerb != verb || !gotAt.Equal(at) {
			t.Errorf("parseEndRequest(%q) = %q, %v, %v; want %q, %v, true", v, gotVerb, gotAt, ok, verb, at)
		}
	}
	if got, want := endRequestValue("force", at), "force 1754700000123456789"; got != want {
		t.Errorf("endRequestValue = %q, want %q", got, want)
	}
}

func TestParseEndRequestRejectsGarbage(t *testing.T) {
	for _, v := range []string{"", "force", "kill 123", "end abc", "end 1 2", "end"} {
		if _, _, ok := parseEndRequest(v); ok {
			t.Errorf("parseEndRequest(%q) ok, want rejected", v)
		}
	}
}

func TestEndRequestArgs(t *testing.T) {
	at := time.Unix(1754700000, 0)
	got, ok := endRequestArgs("%7", endVerbForce, at)
	want := []string{"set-option", "-t", "%7", "@claudemux_end_request", "force 1754700000000000000"}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("endRequestArgs = %v, %v; want %v", got, ok, want)
	}
	if a, ok := endRequestArgs("", endVerbEnd, at); ok || a != nil {
		t.Errorf("endRequestArgs with no pane = %v, %v; want nil, false", a, ok)
	}
}

// The head only carries the value out of the poll; a failed read must leave it
// empty so a stale request is never replayed from a read that found no row.
func TestApplyHeadPollCarriesEndRequest(t *testing.T) {
	var msg dataMsg
	applyHeadPoll(headPoll{ok: true, endReq: "end 1754700000000000000"}, &msg)
	if msg.endRequest != "end 1754700000000000000" {
		t.Errorf("endRequest = %q", msg.endRequest)
	}
	var missed dataMsg
	applyHeadPoll(headPoll{endReq: "end 1"}, &missed)
	if missed.endRequest != "" {
		t.Errorf("endRequest = %q on a failed read, want empty", missed.endRequest)
	}
}

func TestEndRequestClearArgs(t *testing.T) {
	got, ok := endRequestClearArgs("%7")
	want := []string{"set-option", "-t", "%7", "-u", "@claudemux_end_request"}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("endRequestClearArgs = %v, %v; want %v", got, ok, want)
	}
	if a, ok := endRequestClearArgs(""); ok || a != nil {
		t.Errorf("endRequestClearArgs with no pane = %v, %v; want nil, false", a, ok)
	}
}
