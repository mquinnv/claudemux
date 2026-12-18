package main

import (
	"os/exec"
	"strings"
	"testing"
)

// bind_switcher_keys owns prefix S (Cmd+S) for the switcher: it binds the key
// when it is free, takes it over from the old ondeck binding (a jump to the
// switchboard) or an older switcher binding of ours, and leaves a binding the
// user made alone. M-S follows the same rule and stays an alias.
func TestBindSwitcherKeys(t *testing.T) {
	r := newLaunchRig(t)
	r.tmux("-f", "/dev/null", "new-session", "-d", "-s", "keys", "sleep 600")
	bind := func(t *testing.T) {
		t.Helper()
		script := `eval "$(sed -n '/^bind_switcher_keys()/,/^}/p' "$1")"; bind_switcher_keys "$2"`
		cmd := exec.Command("bash", "-c", script, "bash", launcherPath, "/opt/on deck/ondeck-head")
		cmd.Env = r.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bind_switcher_keys: %v: %s", err, out)
		}
	}
	binding := func(table, key string) string {
		for _, line := range strings.Split(r.tmux("list-keys", "-T", table), "\n") {
			f := strings.Fields(line)
			// bind-key [-r] -T table key command…
			for i := 0; i+2 < len(f); i++ {
				if f[i] == "-T" && f[i+1] == table && f[i+2] == key {
					return strings.Join(f[i+3:], " ")
				}
			}
		}
		return ""
	}
	const ours = "switcher --open"
	for _, c := range []struct {
		name     string
		existing []string // a bind-key argv, nil for unbound
		wantOurs bool
	}{
		{"unbound", nil, true},
		{"old ondeck switchboard jump", []string{"bind-key", "S", "switch-client", "-t", "=switchboard"}, true},
		{"already ours", []string{"bind-key", "S", "run-shell", "-b", "/old/ondeck-head switcher --open --client=x"}, true},
		{"the user's own", []string{"bind-key", "S", "display-message", "mine"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			exec.Command(r.tmuxBin, "-S", r.sock, "unbind-key", "-T", "prefix", "S").Run()
			exec.Command(r.tmuxBin, "-S", r.sock, "unbind-key", "-n", "M-S").Run()
			if c.existing != nil {
				r.tmux(c.existing...)
			}
			bind(t)
			got := binding("prefix", "S")
			if c.wantOurs != strings.Contains(got, ours) {
				t.Errorf("prefix S = %q, want ours %v", got, c.wantOurs)
			}
			if !c.wantOurs && !strings.Contains(got, "mine") {
				t.Errorf("the user's binding was replaced: %q", got)
			}
			if ms := binding("root", "M-S"); !strings.Contains(ms, ours) {
				t.Errorf("M-S = %q, want the switcher alias", ms)
			}
			if c.wantOurs && got != binding("root", "M-S") {
				t.Errorf("prefix S %q and M-S %q differ", got, binding("root", "M-S"))
			}
		})
	}
	// A user's own M-S is left alone too.
	exec.Command(r.tmuxBin, "-S", r.sock, "unbind-key", "-n", "M-S").Run()
	r.tmux("bind-key", "-n", "M-S", "display-message", "mine")
	bind(t)
	if ms := binding("root", "M-S"); !strings.Contains(ms, "mine") {
		t.Errorf("the user's M-S was replaced: %q", ms)
	}
}
