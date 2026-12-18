package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func goodClaudeConfig() ClaudeConfig {
	return ClaudeConfig{
		DefaultAccount: "ameriglide",
		Accounts: map[string]ClaudeAccount{
			"ameriglide": {ConfigDir: "~/.claude-accounts/ameriglide"},
			"bespoke":    {},
		},
	}
}

func TestClaudeConfigImplicit(t *testing.T) {
	var c ClaudeConfig
	if got := c.Names(); !reflect.DeepEqual(got, []string{"default"}) {
		t.Errorf("Names() = %v", got)
	}
	if c.Multi() {
		t.Error("Multi() = true")
	}
	if c.Default() != "default" {
		t.Errorf("Default() = %q", c.Default())
	}
	if d, err := c.ConfigDir("default"); err != nil || d != "" {
		t.Errorf("ConfigDir(default) = %q, %v", d, err)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() = %v", err)
	}
}

func TestClaudeConfigConfigDirExpandsHome(t *testing.T) {
	t.Setenv("HOME", "/h")
	d, err := goodClaudeConfig().ConfigDir("ameriglide")
	if err != nil || d != "/h/.claude-accounts/ameriglide" {
		t.Errorf("ConfigDir = %q, %v", d, err)
	}
	if d, err := goodClaudeConfig().ConfigDir("bespoke"); err != nil || d != "" {
		t.Errorf("ConfigDir(bespoke) = %q, %v", d, err)
	}
}

func TestClaudeConfigUnknownAccount(t *testing.T) {
	_, err := goodClaudeConfig().ConfigDir("nope")
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("err = %v, want one naming nope", err)
	}
}

func TestForConfigDir(t *testing.T) {
	t.Setenv("HOME", "/h")
	c := goodClaudeConfig()
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "bespoke", true},
		{"/h/.claude", "bespoke", true},
		{"/h/.claude/", "bespoke", true},
		{"/h/.claude-accounts/ameriglide/", "ameriglide", true},
		{"/elsewhere", "", false},
	}
	for _, tc := range cases {
		got, ok := c.ForConfigDir(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ForConfigDir(%q) = %q,%v want %q,%v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestForConfigDirSymlink(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	c := ClaudeConfig{DefaultAccount: "a", Accounts: map[string]ClaudeAccount{"a": {ConfigDir: real}, "b": {}}}
	if got, ok := c.ForConfigDir(link); !ok || got != "a" {
		t.Errorf("ForConfigDir(symlink) = %q,%v want a,true", got, ok)
	}
}

func TestClaudeConfigValidate(t *testing.T) {
	if err := goodClaudeConfig().Validate(); err != nil {
		t.Fatalf("good config: %v", err)
	}
	bad := map[string]ClaudeConfig{
		"missing default": {DefaultAccount: "zzz", Accounts: map[string]ClaudeAccount{"a": {}}},
		"bad name":        {DefaultAccount: "Bad Name", Accounts: map[string]ClaudeAccount{"Bad Name": {}}},
		"two without dir": {DefaultAccount: "a", Accounts: map[string]ClaudeAccount{"a": {}, "b": {}}},
		"duplicate dir": {DefaultAccount: "a", Accounts: map[string]ClaudeAccount{
			"a": {ConfigDir: "/x"}, "b": {ConfigDir: "/x/"}}},
	}
	for name, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil, want error", name)
		}
	}
}

func TestClaudeConfigSelectAndLabels(t *testing.T) {
	mk := func(sel string, a, b ClaudeAccount) ClaudeConfig {
		a.ConfigDir = "~/.claude-accounts/ameriglide"
		return ClaudeConfig{DefaultAccount: "ameriglide", Select: sel,
			Accounts: map[string]ClaudeAccount{"ameriglide": a, "bespoke": b}}
	}
	if err := mk("fastest", ClaudeAccount{}, ClaudeAccount{}).Validate(); err == nil || !strings.Contains(err.Error(), "fastest") {
		t.Errorf("bad select err = %v, want mention of fastest", err)
	}
	if err := mk("", ClaudeAccount{}, ClaudeAccount{}).Validate(); err != nil {
		t.Errorf("empty select: %v", err)
	}
	if err := mk("least_used", ClaudeAccount{}, ClaudeAccount{}).Validate(); err != nil {
		t.Errorf("least_used select: %v", err)
	}
	if err := mk("", ClaudeAccount{Label: "X"}, ClaudeAccount{Label: "x"}).Validate(); err == nil {
		t.Error("duplicate labels: want error")
	}
	if err := mk("", ClaudeAccount{Label: "bespoke"}, ClaudeAccount{}).Validate(); err == nil {
		t.Error("label equal to another account's name: want error")
	}

	cc := mk("least_used", ClaudeAccount{Label: "A"}, ClaudeAccount{Label: "B"})
	if got := cc.Label("ameriglide"); got != "A" {
		t.Errorf("Label(ameriglide) = %q, want A", got)
	}
	if got := mk("", ClaudeAccount{Label: "A"}, ClaudeAccount{}).Label("bespoke"); got != "bespoke" {
		t.Errorf("Label(bespoke) = %q, want bespoke", got)
	}
	if n, ok := cc.Lookup("b"); !ok || n != "bespoke" {
		t.Errorf("Lookup(b) = %q, %v", n, ok)
	}
	if n, ok := cc.Lookup("bespoke"); !ok || n != "bespoke" {
		t.Errorf("Lookup(bespoke) = %q, %v", n, ok)
	}
	if n, ok := cc.Lookup("zzz"); ok || n != "" {
		t.Errorf("Lookup(zzz) = %q, %v", n, ok)
	}
	if !cc.LeastUsed() {
		t.Error("multi + least_used: LeastUsed() want true")
	}
	if mk("project", ClaudeAccount{}, ClaudeAccount{}).LeastUsed() {
		t.Error("select project: LeastUsed() want false")
	}
	single := ClaudeConfig{Select: "least_used"}
	if single.LeastUsed() {
		t.Error("single-account LeastUsed() want false")
	}
	if n, ok := single.Lookup("default"); !ok || n != "default" {
		t.Errorf("single Lookup(default) = %q, %v", n, ok)
	}
	if _, ok := single.Lookup("x"); ok {
		t.Error("single Lookup(x) want false")
	}
}

func TestLookupLowercasesName(t *testing.T) {
	cc := goodClaudeConfig()
	for n := range cc.Accounts {
		if got, ok := cc.Lookup(strings.ToUpper(n)); !ok || got != n {
			t.Errorf("Lookup(%q) = %q, %v; want %q", strings.ToUpper(n), got, ok, n)
		}
	}
}

func TestValidateLabelShape(t *testing.T) {
	mk := func(l string) ClaudeConfig {
		return ClaudeConfig{DefaultAccount: "ameriglide", Accounts: map[string]ClaudeAccount{
			"ameriglide": {ConfigDir: "~/.claude-accounts/ameriglide", Label: l}, "bespoke": {}}}
	}
	for _, l := range []string{"work acct", "a\tb", strings.Repeat("x", 17), "a\x01"} {
		if err := mk(l).Validate(); err == nil {
			t.Errorf("label %q accepted, want error", l)
		}
	}
	for _, l := range []string{"", "A", strings.Repeat("x", 16)} {
		if err := mk(l).Validate(); err != nil {
			t.Errorf("label %q rejected: %v", l, err)
		}
	}
}
