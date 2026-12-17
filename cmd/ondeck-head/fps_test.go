package main

import (
	"os"
	"strings"
	"testing"
)

// The head and the lobby redraw at statusFPS, not bubbletea's default 60: a
// status pane changes a few times a second at most, and a fleet of heads
// each rendering at 60 frames a second cost CPU for nothing. The switcher
// popup is typed into and keeps the default.
func TestStatusPanesRenderAtStatusFPS(t *testing.T) {
	if statusFPS < 5 || statusFPS > 15 {
		t.Errorf("statusFPS = %d, want about 10", statusFPS)
	}
	for _, f := range []string{"main.go", "switchboardtui.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), "tea.NewProgram(m, statusProgramOptions()...)") {
			t.Errorf("%s does not start its program with statusProgramOptions", f)
		}
	}
	src, err := os.ReadFile("switchertui.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "WithFPS") || strings.Contains(string(src), "statusProgramOptions") {
		t.Error("the switcher popup's frame rate was lowered")
	}
}
