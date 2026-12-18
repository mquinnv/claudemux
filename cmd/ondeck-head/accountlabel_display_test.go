package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// labelled is swDeployAccounts with ameriglide shown as A and bespoke as B.
func labelled(t *testing.T) ClaudeConfig {
	cfg := swDeployAccounts(t)
	a, b := cfg.Accounts["ameriglide"], cfg.Accounts["bespoke"]
	a.Label, b.Label = "A", "B"
	cfg.Accounts["ameriglide"], cfg.Accounts["bespoke"] = a, b
	return cfg
}

func TestHeadBadgeShowsLabel(t *testing.T) {
	now := time.Now()
	m := model{width: 120, rateOK: true, account: "bespoke", accountLabel: "B", accountColor: "#4d79ff",
		rateLimits: RateLimits{FiveHour: Window{UsedPercent: 20, ResetsAt: now.Add(5 * time.Hour)}}}
	plain := ansi.Strip(renderMetersLine(m, now))
	if !strings.Contains(plain, " B ctx") || strings.Contains(plain, "bespoke") {
		t.Errorf("meters line = %q, want the label B and not bespoke", plain)
	}
	cfg, _ := multiCfg(t)
	t.Setenv("CLAUDEMUX_RATE_LIMITS_PATH", "")
	bs := cfg.Claude.Accounts["bespoke"]
	bs.Label = "B"
	cfg.Claude.Accounts["bespoke"] = bs
	nm := newModel(cfg, filepath.Join(t.TempDir(), "x.jsonl"), "s", false)
	if nm.account != "bespoke" || nm.accountLabel != "B" {
		t.Errorf("account %q label %q, want bespoke / B", nm.account, nm.accountLabel)
	}
}

func TestLobbyShowsLabels(t *testing.T) {
	cfg := labelled(t)
	m := newSwModelFor("", cfg)
	m.width, m.height = 140, 40
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), snap: swAcctSnap("ameriglide", "bespoke"),
		rl:    map[string]RateLimits{"bespoke": swRL(40, 50)},
		rlErr: map[string]error{"ameriglide": errors.New("no such file")}})
	m = next.(swModel)
	meters := ansi.Strip(swMetersLine(m, time.Now()))
	if strings.Contains(meters, "ameriglide") || strings.Contains(meters, "bespoke") {
		t.Errorf("meters = %q, want labels only", meters)
	}
	lines := strings.Split(meters, "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], " A ") || !strings.HasPrefix(lines[1], " B ") {
		t.Errorf("meters = %q, want rows led by A and B", lines)
	}
	view := ansi.Strip(m.View())
	if strings.Contains(view, "ameriglide") || strings.Contains(view, "bespoke") {
		t.Errorf("view shows an account name:\n%s", view)
	}
	// The web facts carry the label; the name stays the key.
	for _, f := range m.webAccounts() {
		if f.Label != cfg.Label(f.Name) || f.Label == f.Name {
			t.Errorf("facts %+v: label wrong", f)
		}
	}
}

func TestLobbyPickerShowsLabels(t *testing.T) {
	cc := labelled(t)
	m := swPickModel(t, cc)
	if got := ansi.Strip(m.accountChoiceText("bespoke", time.Now())); !strings.HasPrefix(got, "B") || strings.Contains(got, "bespoke") {
		t.Errorf("choice text = %q, want B", got)
	}
}

func TestWebViewsCarryLabels(t *testing.T) {
	cfg := labelled(t)
	m := newSwModelFor("", cfg)
	m.width, m.height = 140, 40
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), snap: swAcctSnap("bespoke"),
		rl: map[string]RateLimits{"bespoke": swRL(40, 50), "ameriglide": swRL(10, 10)}})
	m = next.(swModel)
	v := buildWebFleetView(m.webSnapshot(), m.rateLimits, m.rateOK, m.modelWindows, time.Now(), webHeadline{}, m.webAccounts()...)
	if v.Sessions[0].Account != "bespoke" || v.Sessions[0].AccountLabel != "B" {
		t.Errorf("session account %q label %q, want bespoke / B", v.Sessions[0].Account, v.Sessions[0].AccountLabel)
	}
	var bespoke webAccountView
	for _, a := range v.Accounts {
		if a.Name == "bespoke" {
			bespoke = a
		}
	}
	if bespoke.Label != "B" {
		t.Errorf("accounts = %+v, want bespoke labelled B", v.Accounts)
	}
}

func TestRemoteAccountChoicesLabel(t *testing.T) {
	cc := labelled(t)
	accts, _, _ := remoteAccountChoices(cc, nil, time.Now())
	var got string
	for _, a := range accts {
		if a.Name == "bespoke" {
			got = a.Label
		}
	}
	if got != "B" {
		t.Errorf("bespoke label = %q, want B", got)
	}
}

func TestPagesShowLabelKeepName(t *testing.T) {
	if !strings.Contains(string(webRemoteHTML), "a.label || a.name") {
		t.Error("webremote.html does not draw a.label || a.name")
	}
	if !strings.Contains(string(webRemoteHTML), "newAccount = a.name") && !strings.Contains(string(webRemoteHTML), "choice(a.name,") {
		t.Error("webremote.html must keep sending the name")
	}
	page, err := os.ReadFile("webpage.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), "a.label || a.name") || !strings.Contains(string(page), "s.account_label || s.account") {
		t.Error("webpage.html does not draw labels")
	}
}

func TestAccountListShowsLabel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if err := os.MkdirAll(filepath.Join(xdg, "claudemux"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "claude:\n  default_account: ameriglide\n  accounts:\n    ameriglide:\n      config_dir: /a\n      label: A\n    bespoke:\n      label: B\n    plain:\n      config_dir: /p\n"
	if err := os.WriteFile(filepath.Join(xdg, "claudemux", "config.yml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := runAccountList(&out, &errb); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	s := out.String()
	if !strings.Contains(s, "bespoke (B)") || !strings.Contains(s, "ameriglide (A)") {
		t.Errorf("list = %q, want name (label)", s)
	}
	if strings.Contains(s, "plain (") {
		t.Errorf("list = %q: an unlabelled account must print bare", s)
	}
}

func TestWebFleetOmitsLabelEqualToName(t *testing.T) {
	cfg := labelled(t)
	m := newSwModelFor("", cfg)
	m.width, m.height = 140, 40
	next, _ := m.Update(swSnapshotMsg{at: time.Now(), snap: swAcctSnap("bespoke"),
		rl: map[string]RateLimits{"bespoke": swRL(40, 50), "ameriglide": swRL(10, 10)}})
	m = next.(swModel)
	facts := m.webAccounts()
	for i := range facts {
		facts[i].Label = facts[i].Name
	}
	v := buildWebFleetView(m.webSnapshot(), m.rateLimits, m.rateOK, m.modelWindows, time.Now(), webHeadline{}, facts...)
	if v.Sessions[0].AccountLabel != "" {
		t.Errorf("session label = %q, want omitted when equal to name", v.Sessions[0].AccountLabel)
	}
	for _, a := range v.Accounts {
		if a.Label != "" {
			t.Errorf("account %s label = %q, want omitted", a.Name, a.Label)
		}
	}
}
