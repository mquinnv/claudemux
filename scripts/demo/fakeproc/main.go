// Command fakeproc stands in for a process the claudemux demo fleet needs to
// see in a tmux pane without running the real thing. tmux reports a pane's
// program by its executable's base name, so the demo builds this binary twice:
// as "claude" (prints a pre-rendered Claude Code screen, then idles), as
// "claudemux-head" (idles, so the lobby counts the session as a claudemux one
// while the demo script publishes its state by hand) and as "zsh" (a shell
// pane's screen). It never reads input and never touches the network.
//
// The screen file is rendered after tmux has laid the panes out, so the
// size is known; until it appears this waits for it (up to a minute).
package main

import (
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) > 1 {
		var b []byte
		var err error
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
			if b, err = os.ReadFile(os.Args[1]); err == nil || time.Now().After(deadline) {
				break
			}
		}
		if err == nil {
			// Hide the cursor so the capture shows only the screen itself.
			os.Stdout.WriteString("\x1b[?25l\x1b[H\x1b[2J")
			os.Stdout.Write(b)
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	<-sig
}
