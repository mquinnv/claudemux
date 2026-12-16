package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
)

// ondeck was called claudemux. Every old name keeps working, and nothing on
// disk is moved: the old names here are read when the new ones are absent.

const (
	headName       = "ondeck-head"
	legacyHeadName = "claudemux-head"
	launcherName   = "ondeck"
	legacyLauncher = "claudemux"
)

// envCompat reads ONDECK_<suffix>, or CLAUDEMUX_<suffix> when that is empty.
func envCompat(suffix string) string {
	if v := os.Getenv("ONDECK_" + suffix); v != "" {
		return v
	}
	return os.Getenv("CLAUDEMUX_" + suffix)
}

// isHeadCommand reports whether a pane's command is the head. A lobby or a
// session started by the old binary runs claudemux-head.
func isHeadCommand(name string) bool {
	return name == headName || name == legacyHeadName
}

// launcherCommand is the launcher to run: ondeck, or claudemux when only the
// old name is on PATH.
func launcherCommand() string {
	if _, err := exec.LookPath(launcherName); err != nil {
		if _, err := exec.LookPath(legacyLauncher); err == nil {
			return legacyLauncher
		}
	}
	return launcherName
}

// legacyHandoffSkill is the skill directory we shipped before the rename.
const legacyHandoffSkill = "claudemux-handoff"

// shippedHandoffSums are the SHA-256 sums of every claudemux-handoff
// SKILL.md in this repo's history. An installed copy with one of these is
// ours to remove; anything else was edited by someone and stays.
var shippedHandoffSums = map[string]bool{
	"02a5141e4431ed07d0085bb60db873abd70be3511a058dc12c97eaf06e6645b4": true,
	"160c2b87b593a936f4160fd20ef9c53179c7dbae5303d8d00437dd38403e6ff3": true,
	"2d3a391873070cbe4c03546368f8ba91b9f10dc58f12ef6905836acfb3a1a727": true,
	"33a7834b19c4a9a78ed2fcce814e95701ac83b3a8b7722fc159c7940c78f5116": true,
	"3f2b7f0a7b17132150f405f8824c434e4ea775f6444ed99bd52ac64ff190d7c8": true,
	"5046364cf5aab85fb7d19f387431076db3c9f5d7669a7e51a7ea90afc91e2f3a": true,
	"7d28c99064a96ad763b5faa02cb40d9f6d6175fe87d25d3a4a4450d843d8d1f9": true,
	"7fa7f027ad47213c667bd1b89fd4d938463841a0e8854170ad717fcdaaef68ee": true,
	"8b26397c7946f521c7e42eca58ba0c8eef3cc5567cdb67200b41845ab5c5052e": true,
	"c3cfaefd884a4539664cb08a90ab3ed898689d946aef0d8892fcbdced02859da": true,
	"e43b79dee19266f0af49984ac6d936908a3f9c577f3b7ac5b416e73bcae6a03c": true,
}

// shippedOldHandoffSkill reports whether b is a SKILL.md we shipped.
func shippedOldHandoffSkill(b []byte) bool {
	sum := sha256.Sum256(b)
	return shippedHandoffSums[hex.EncodeToString(sum[:])]
}
