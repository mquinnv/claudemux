package main

// The desk's own sends — the "/exit" that x and /done commit, and the
// wrap-up command — go through teardownSend, which typed into claude's prompt
// without asking what mode it was in. In vim NORMAL mode that is not typing:
// "/", "e" and "x" run as motions, "i" enters insert, and the rest of the
// text plus the Enter submits a stray prompt ("t", from "/exit"). The web
// remote learned to handle this (webremote.go's vimEnterInsert, and
// remoteExitSend for its /exit); this is the same rule for the desk:
//
//   - vim known from claude's config and an empty NORMAL box: press i, wait
//     for -- INSERT --, then type;
//   - vim known and the NORMAL box holds a draft: refuse — i would insert into
//     the middle of it;
//   - vim only assumed (no config parsed) or off, or the box already in
//     INSERT: type as before. Refusing on an assumption would block every desk
//     /exit for someone who is not in vim at all.

type teardownVimAction int

const (
	teardownVimNone teardownVimAction = iota
	teardownVimPressI
	teardownVimRefuse
)

func (a teardownVimAction) String() string {
	switch a {
	case teardownVimPressI:
		return "press i"
	case teardownVimRefuse:
		return "refuse"
	}
	return "none"
}

// teardownVimStep decides what the desk does about vim before typing into
// raw, a capture-pane -e of claude's pane.
func teardownVimStep(raw string, vim, assumed bool) teardownVimAction {
	if !vim || assumed {
		return teardownVimNone
	}
	if _, code := remotePromptState(raw, vim); code != "vim_normal" {
		return teardownVimNone
	}
	if vimNormalEmptyBox(raw) {
		return teardownVimPressI
	}
	return teardownVimRefuse
}

// teardownVimRefuseNote is the chip's note when the desk will not type into a
// NORMAL-mode prompt; detail is vimInsertNote's, when an i was tried.
func teardownVimRefuseNote(detail string) string {
	return "prompt is in vim normal mode" + detail + "; press i in claude and try again"
}

// teardownVimGate runs teardownVimStep against claude's pane and acts on it:
// "" when the text may be typed now (INSERT, vim off, or i pressed and INSERT
// showed), otherwise the note to refuse with. A capture that fails leaves the
// send as it always was (the caller's own unread-pane rule applies).
func teardownVimGate(pane string) string {
	// The config first: with vim off (or only assumed) there is nothing to
	// check, and the pane is not captured a second time.
	vim, assumed, _ := remoteExitVimMode()
	if !vim || assumed {
		return ""
	}
	tm := execRemoteTmux{}
	raw, err := tm.capture(pane, true, 0)
	if err != nil {
		teardownLogf("teardown: vim check capture of %s failed: %v", pane, err)
		return ""
	}
	switch teardownVimStep(raw, vim, assumed) {
	case teardownVimPressI:
		teardownLogf("teardown: prompt on %s is in vim NORMAL mode, pressing i", pane)
		_, entered, cleaned, ierr := vimEnterInsert(
			func() error { return tm.run([]string{"send-keys", "-t", pane, "i"}) },
			func() (string, error) { return tm.capture(pane, true, 0) },
			func() error { return tm.run([]string{"send-keys", "-t", pane, "BSpace"}) },
			teardownKeySleep)
		switch {
		case ierr != nil:
			warnLogf("teardown: pressing i on %s failed: %v", pane, ierr)
			return "couldn't leave vim normal mode: " + ierr.Error()
		case !entered:
			return teardownVimRefuseNote(vimInsertNote(cleaned))
		}
		return ""
	case teardownVimRefuse:
		teardownLogf("teardown: prompt on %s is in vim NORMAL mode with a draft; not typing", pane)
		return teardownVimRefuseNote("")
	}
	return ""
}
