package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// lastModel returns the model of the last real assistant message in a
// transcript, or "" when it has none. Claude Code stamps every assistant
// record with the model that produced it, so this is the model the session
// was running when it stopped, including any `/model` switch made in it.
// "<synthetic>" marks the records Claude Code writes itself (API errors,
// interruptions); no model produced those, so they are skipped.
func lastModel(r io.Reader) string {
	var model string
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var rec struct {
				Type    string `json:"type"`
				Message struct {
					Model string `json:"model"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "assistant" {
				if m := rec.Message.Model; m != "" && m != "<synthetic>" {
					model = m
				}
			}
		}
		if err != nil {
			return model
		}
	}
}

// runSessionModel implements `claudemux-head session model [--config-dir DIR]
// <session-id>`: print the model the session last ran on. bin/claudemux calls
// it on a resume, so a restored session comes back on the model it had rather
// than on Claude Code's saved default. --config-dir is the account's
// CLAUDE_CONFIG_DIR, empty for ~/.claude.
//
// Exit 0 with the model on stdout; 1, silently, when the transcript is missing
// or holds no assistant message (the launcher then passes no --model); 2 on
// usage errors.
func runSessionModel(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("session model", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configDir := fs.String("config-dir", "", "the account's CLAUDE_CONFIG_DIR; empty means ~/.claude")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: claudemux-head session model [--config-dir DIR] <session-id>")
		return 2
	}
	base := *configDir
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return 1
		}
		base = filepath.Join(home, ".claude")
	}
	path, ok := transcriptForSession(filepath.Join(base, "projects"), fs.Arg(0))
	if !ok {
		return 1
	}
	f, err := os.Open(path)
	if err != nil {
		return 1
	}
	defer f.Close()
	m := lastModel(f)
	if m == "" {
		return 1
	}
	fmt.Fprintln(stdout, m)
	return 0
}
