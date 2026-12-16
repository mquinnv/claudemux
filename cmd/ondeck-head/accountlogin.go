package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// accountLoginID is the Claude account a config dir is logged in to: the
// oauthAccount.accountUuid Claude Code records in <dir>/.claude.json, or in
// ~/.claude.json for the ~/.claude account (dir ""). "" when there is no
// file, no login, or the file does not parse.
//
// Claude Code rewrites oauthAccount from the profile endpoint on start and on
// /login, so the recorded UUID follows the token in that dir's keychain entry.
func accountLoginID(home, dir string) string {
	path := filepath.Join(home, ".claude.json")
	if dir != "" {
		path = filepath.Join(dir, ".claude.json")
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var body struct {
		Account struct {
			UUID string `json:"accountUuid"`
		} `json:"oauthAccount"`
	}
	if json.NewDecoder(f).Decode(&body) != nil {
		return ""
	}
	return strings.TrimSpace(body.Account.UUID)
}

// sharedLoginWarning names configured accounts that are logged in to the same
// Claude account, "" when every login is distinct. Such accounts draw on one
// set of limits, so the second subscription silently goes unused: the usual
// cause is /login on the wrong account to keep working past a limit. dirs maps
// every account name to its config dir ("" for ~/.claude). The text never
// carries the email: the notice row reaches whoever is looking at the lobby.
func sharedLoginWarning(home string, dirs map[string]string) string {
	byID := map[string][]string{}
	for n, d := range dirs {
		if id := accountLoginID(home, d); id != "" {
			byID[id] = append(byID[id], n)
		}
	}
	var groups []string
	for _, names := range byID {
		if len(names) < 2 {
			continue
		}
		sort.Strings(names)
		groups = append(groups, strings.Join(names, " and "))
	}
	if len(groups) == 0 {
		return ""
	}
	sort.Strings(groups)
	return fmt.Sprintf("accounts %s share one Claude login - re-login the wrong one: claudemux-head account login <name>",
		strings.Join(groups, "; "))
}
