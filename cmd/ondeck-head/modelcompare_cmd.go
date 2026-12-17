//go:build modelcompare

package main

import "os"

// Only a build with the modelcompare tag has the comparison command; the
// released binary does not (see modelcompare.go and
// scripts/compare-summary-models).
func init() {
	extraCommands["compare-models"] = func(args []string) int {
		return runModelCompare(args, os.Stdin, os.Stdout, os.Stderr)
	}
}
