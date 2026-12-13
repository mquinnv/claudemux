package main

import (
	"os/exec"
	"strings"
	"testing"
)

func TestWebRemoteHTMLHasConductor(t *testing.T) {
	page := string(webRemoteHTML)
	if !strings.Contains(page, "const WebConductor") {
		t.Fatal("served page lacks const WebConductor")
	}
	if strings.Contains(page, "@@WEBCONDUCTOR@@") {
		t.Fatal("served page still has the splice marker")
	}
}

// TestWebRemoteScriptParses runs node --check over the spliced main script.
func TestWebRemoteScriptParses(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	page := string(webRemoteHTML)
	start := strings.Index(page, "<script>\n(() => {")
	end := strings.LastIndex(page, "</script>")
	if start < 0 || end < start {
		t.Fatal("main script not found")
	}
	script := page[start+len("<script>") : end]
	cmd := exec.Command(node, "--check", "--input-type=commonjs", "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("spliced script does not parse: %v\n%s", err, out)
	}
}

func TestWebConductorJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "--test", "webconductor_test.mjs").CombinedOutput(); err != nil {
		t.Fatalf("node tests failed: %v\n%s", err, out)
	}
}
