package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A full answer: every part read, the heartbeat written.
func TestParseLobbyPoll(t *testing.T) {
	out := "R\treq 1\nR\treq 1\n" +
		"H\tclient 2\nH\tclient 2\n" +
		"S\talpha\tIdle\nS\tbeta\tTool\n" +
		"P\talpha\t%1\tclaude\tw\n" +
		"K\t/dev/ttys001\talpha\tbeta\n" +
		"Z\nZ\n" +
		"T\tlight\n"
	p := parseLobbyPoll(out)
	if !p.beat || !p.listed {
		t.Fatalf("beat %v listed %v, want both", p.beat, p.listed)
	}
	if p.conductReq != "req 1" || p.switcherHold != "client 2" || p.theme != "light" {
		t.Errorf("globals %q %q %q", p.conductReq, p.switcherHold, p.theme)
	}
	if p.sessOut != "alpha\tIdle\nbeta\tTool\n" || p.paneOut != "alpha\t%1\tclaude\tw\n" || p.clientOut != "/dev/ttys001\talpha\tbeta\n" {
		t.Errorf("listings %q / %q / %q", p.sessOut, p.paneOut, p.clientOut)
	}
}

// tmux stops a command list at the first command that fails. The globals
// come first and the theme last, so a failure late in the list keeps what
// was read before it.
func TestParseLobbyPollPartial(t *testing.T) {
	p := parseLobbyPoll("R\treq\nH\t\nS\talpha\tIdle\n")
	if p.listed {
		t.Error("listings without the end marker read as complete")
	}
	if !p.beat || p.conductReq != "req" {
		t.Errorf("the parts read before the failure were lost: %+v", p)
	}
	p = parseLobbyPoll("R\t\nH\t\nS\ta\nZ\n")
	if !p.listed || p.theme != "" {
		t.Errorf("a missing theme must not cost the listings: %+v", p)
	}
	if p := parseLobbyPoll(""); p.beat || p.listed {
		t.Errorf("no output read as something: %+v", p)
	}
}

// The batch against a private tmux server reads what the separate commands
// read, writes the heartbeat, and keeps the listings when the theme read
// fails.
func TestLobbyPollAgainstRealTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	sock := filepath.Join(t.TempDir(), "s")
	run := func(ctx context.Context, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "tmux", append([]string{"-S", sock}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=")
		out, err := cmd.Output()
		return string(out), err
	}
	tm := func(args ...string) string {
		t.Helper()
		out, err := run(context.Background(), args...)
		if err != nil {
			t.Fatalf("tmux %v: %v", args, err)
		}
		return out
	}
	tm("-f", "/dev/null", "new-session", "-d", "-s", "alpha", "-x", "80", "-y", "24", "sleep 600")
	t.Cleanup(func() { exec.Command("tmux", "-S", sock, "kill-server").Run() })
	tm("new-session", "-d", "-s", "beta", "sleep 600")
	tm("set-option", "-t", "beta", infoSummaryOption, "doing things")
	tm("set-option", "-g", conductRequestOption, "1754700000000000000")
	tm("set-option", "-g", switcherOption, "/dev/ttys009 1754700000")
	self := strings.TrimSpace(tm("display-message", "-p", "-t", "alpha:0.0", "#{pane_id}"))

	ctx := context.Background()
	for _, pane := range []string{self, "%999"} {
		beat := conductPublishValue("conducting", time.Unix(1_800_000_000, 0))
		out, _ := run(ctx, lobbyPollArgs(pane, beat)...)
		p := parseLobbyPoll(out)
		if !p.beat || !p.listed {
			t.Fatalf("pane %s: beat %v listed %v on:\n%s", pane, p.beat, p.listed, out)
		}
		if want := tm("list-sessions", "-F", swSessionListFormat); p.sessOut != want {
			t.Errorf("pane %s: sessions %q, want %q", pane, p.sessOut, want)
		}
		if want := tm("list-panes", "-a", "-F", swPaneListFormat); p.paneOut != want {
			t.Errorf("pane %s: panes %q, want %q", pane, p.paneOut, want)
		}
		if want := tm("list-clients", "-F", swClientListFormat); p.clientOut != want {
			t.Errorf("pane %s: clients %q, want %q", pane, p.clientOut, want)
		}
		if p.conductReq != "1754700000000000000" || p.switcherHold != "/dev/ttys009 1754700000" {
			t.Errorf("pane %s: globals %q %q", pane, p.conductReq, p.switcherHold)
		}
		if got := strings.TrimSpace(tm("show-option", "-gqv", conductOption)); got != beat {
			t.Errorf("pane %s: heartbeat %q, want %q", pane, got, beat)
		}
	}
}

// The preview is captured on the poll only while a client is on the lobby.
// The keys still capture: someone is pressing them.
func TestSwModelSnapshotSkipsPreviewWithNobodyOnTheLobby(t *testing.T) {
	m := swPreviewModel()
	snap := m.snap
	snap.Clients = map[string]string{"/dev/ttys001": "api"}
	next, _ := m.Update(swSnapshotMsg{snap: snap})
	if next.(swModel).previewInFlight {
		t.Error("a poll captured the preview with no client on the lobby")
	}
	snap.Lobby = ""
	next, _ = m.Update(swSnapshotMsg{snap: snap})
	if !next.(swModel).previewInFlight {
		t.Error("with the lobby session unknown, the poll must still capture")
	}
}

// The heartbeat written by the batch is not written again, unless the mode
// changed in between or the batch did not write it.
func TestLobbyHeartbeatOnlyWhenTheBatchMissedIt(t *testing.T) {
	if lobbyHeartbeatCmd(swSnapshotMsg{beat: true, beatMode: "conducting"}, "conducting") != nil {
		t.Error("published twice in one poll")
	}
	if lobbyHeartbeatCmd(swSnapshotMsg{beat: true, beatMode: "conducting"}, "standby") == nil {
		t.Error("a mode changed by this poll was not published")
	}
	if lobbyHeartbeatCmd(swSnapshotMsg{}, "conducting") == nil {
		t.Error("a poll whose batch did not run left no heartbeat")
	}
}
