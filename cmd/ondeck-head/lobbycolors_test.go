package main

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// ansi256RGB is the fixed RGB of an ANSI 256 color from 16 up.
func ansi256RGB(n int) [3]float64 {
	if n >= 232 {
		v := float64(8 + 10*(n-232))
		return [3]float64{v, v, v}
	}
	n -= 16
	lv := []float64{0, 95, 135, 175, 215, 255}
	return [3]float64{lv[n/36], lv[n/6%6], lv[n%6]}
}

// colorRGB reads a "#rrggbb" or an ANSI 256 color string.
func colorRGB(t *testing.T, s string) [3]float64 {
	t.Helper()
	if strings.HasPrefix(s, "#") && len(s) == 7 {
		var out [3]float64
		for i := range out {
			v, err := strconv.ParseUint(s[1+2*i:3+2*i], 16, 8)
			if err != nil {
				t.Fatalf("bad color %q", s)
			}
			out[i] = float64(v)
		}
		return out
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 16 || n > 255 {
		t.Fatalf("bad color %q", s)
	}
	return ansi256RGB(n)
}

func relLuminance(c [3]float64) float64 {
	var l [3]float64
	for i, v := range c {
		v /= 255
		if v <= 0.03928 {
			l[i] = v / 12.92
		} else {
			l[i] = math.Pow((v+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*l[0] + 0.7152*l[1] + 0.0722*l[2]
}

// contrast is the WCAG contrast ratio of two colors.
func contrast(a, b [3]float64) float64 {
	la, lb := relLuminance(a), relLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// fgDarkLight returns a style's foreground as its dark and light values. A
// plain color is both.
func fgDarkLight(t *testing.T, st lipgloss.Style) (dark, light string) {
	t.Helper()
	switch c := st.GetForeground().(type) {
	case lipgloss.AdaptiveColor:
		return c.Dark, c.Light
	case lipgloss.Color:
		return string(c), string(c)
	}
	t.Fatalf("foreground is neither Color nor AdaptiveColor: %T", st.GetForeground())
	return
}

// Every foreground-only style the lobby draws on the terminal's own
// background: the dark value is what it has always been, the light value
// reads on white.
func TestLobbyForegroundsReadOnLightTerminal(t *testing.T) {
	cases := []struct {
		name string
		st   lipgloss.Style
		dark string
	}{
		{"swWaitStyle", swWaitStyle, "214"},
		{"swBusyStyle", swBusyStyle, "39"},
		{"swUnknownStyle", swUnknownStyle, "241"},
		{"swPRStyle", swPRStyle, "71"},
		{"swStatusConductStyle", swStatusConductStyle, "35"},
		{"swStatusStandbyStyle", swStatusStandbyStyle, "214"},
		{"conductChipStyle", conductChipStyle, "#04B575"},
		{"stayChipStyle", stayChipStyle, "214"},
		{"swCloseStyle", swCloseStyle, "204"},
		{"swDeferStyle", swDeferStyle, "45"},
		{"swPreviewBorderStyle", swPreviewBorderStyle, "241"},
		{"prOpenStyle", prOpenStyle, "71"},
		{"prDraftStyle", prDraftStyle, "245"},
		{"prMergedStyle", prMergedStyle, "141"},
		{"prClosedStyle", prClosedStyle, "167"},
		{"prPassStyle", prPassStyle, "71"},
		{"prPendingStyle", prPendingStyle, "178"},
		{"prFailStyle", prFailStyle, "167"},
	}
	white := [3]float64{255, 255, 255}
	for _, c := range cases {
		dark, light := fgDarkLight(t, c.st)
		if dark != c.dark {
			t.Errorf("%s: dark value is %q, want %q (dark terminals must not change)", c.name, dark, c.dark)
		}
		if r := contrast(colorRGB(t, light), white); r < 4.5 {
			t.Errorf("%s: light value %q has contrast %.2f against white, want at least 4.5", c.name, light, r)
		}
	}
}

// The arrival card's default accent is a foreground on the terminal's own
// background too. A project's own color is the user's and stays as it is.
func TestBannerDefaultAccentReadsOnLightTerminal(t *testing.T) {
	var def lipgloss.TerminalColor = swBannerAccent("")
	c, ok := def.(lipgloss.AdaptiveColor)
	if !ok {
		t.Fatalf("default accent is %T, want lipgloss.AdaptiveColor", def)
	}
	if c.Dark != "39" {
		t.Errorf("dark accent %q, want 39", c.Dark)
	}
	if r := contrast(colorRGB(t, c.Light), [3]float64{255, 255, 255}); r < 4.5 {
		t.Errorf("light accent %q has contrast %.2f, want at least 4.5", c.Light, r)
	}
	if got := swBannerAccent("b34dff"); got != lipgloss.Color("#b34dff") {
		t.Errorf("a project's own color changed: %v", got)
	}
}

// The lobby's PR colors are the web pages' light PR colors, one meaning one
// color on every surface.
func TestLobbyPRColorsMatchWebLight(t *testing.T) {
	re := func(name string) string {
		m := regexp.MustCompile(`--` + name + `:\s*(#[0-9a-fA-F]{6})`).FindSubmatch(webPageRawHTML)
		if m == nil {
			t.Fatalf("webpage.html has no --%s", name)
		}
		return strings.ToLower(string(m[1]))
	}
	for _, c := range []struct {
		name string
		st   lipgloss.Style
		css  string
	}{
		{"prOpenStyle", prOpenStyle, "pr"},
		{"prPassStyle", prPassStyle, "pr"},
		{"swPRStyle", swPRStyle, "pr"},
		{"prDraftStyle", prDraftStyle, "pr-draft"},
		{"prMergedStyle", prMergedStyle, "pr-merged"},
		{"prClosedStyle", prClosedStyle, "pr-closed"},
		{"prFailStyle", prFailStyle, "pr-closed"},
		{"prPendingStyle", prPendingStyle, "pr-pending"},
		{"swDeferStyle", swDeferStyle, "defer"},
		{"swCloseStyle", swCloseStyle, "close"},
	} {
		_, light := fgDarkLight(t, c.st)
		if strings.ToLower(light) != re(c.css) {
			t.Errorf("%s: light %q, web page --%s is %s", c.name, light, c.css, re(c.css))
		}
	}
}

// The selected row sits on swSelRowBG. This does not fail: it records the
// contrast of each lobby foreground on the light bar so a regression shows.
func TestLobbyForegroundsOnSelectedRowLightReport(t *testing.T) {
	bg := colorRGB(t, swSelRowBG.Light)
	for name, st := range map[string]lipgloss.Style{
		"swWaitStyle": swWaitStyle, "swBusyStyle": swBusyStyle, "swDeferStyle": swDeferStyle,
		"swCloseStyle": swCloseStyle, "swPRStyle": swPRStyle, "prDraftStyle": prDraftStyle,
	} {
		_, light := fgDarkLight(t, st)
		t.Logf("%s on selected row: %.2f", name, contrast(colorRGB(t, light), bg))
	}
}
