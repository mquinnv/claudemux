package main

import (
	"bytes"
	_ "embed"
)

// webtheme.js is the web pages' colour-scheme switch (auto, light, dark).
// Both pages carry its marker in a <script> in their <head>, so the scheme
// is set before the first paint and neither flashes the wrong one.
//
//go:embed webtheme.js
var webThemeJS []byte

const webThemeMarker = "/*@@WEBTHEME@@*/"

func spliceWebTheme(page []byte) []byte {
	return bytes.Replace(page, []byte(webThemeMarker), webThemeJS, 1)
}
