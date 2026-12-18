package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The lobby's watch over each sleeper's linked blocker, and its cleanup of
// stale sleep records. A sleeper has no head, so nothing else watches its
// blocker. See docs/superpowers/specs/2026-12-09-sleep-deferred-sessions-design.md,
// "A sleeper whose blocker finishes".

// sleepWatchStep is the head's watchDefer for a sleep record: the same
// judgeBlocker verdict folded into the same deferWatch grace machine. A
// sleeper is idle at its prompt by definition, so OwnIdle is always true and
// OwnWorking always false. markSeen asks the caller to write DeferOnSeen into
// the record, the record being the sleeper's only copy of its defer mark.
func sleepWatchStep(r sleepRecord, w *deferWatch, rows []fleetRow, asleep sleepingSet, now time.Time, nudge bool, latest map[string]eventEntry, eventsOK bool) (action deferWatchAction, markSeen bool) {
	mark := sleepRecordMark(r)
	verdict := blockerHold
	if mark.Link.set() {
		verdict = judgeBlocker(mark.Link, mark.Seen, rows, true, asleep)
	} else if mark.Event.set() {
		verdict, _ = judgeEvent(mark.Event, latest, eventsOK)
	}
	action, _ = w.step(deferWatchInput{
		Now: now, Mark: mark, MarkOK: true, Verdict: verdict,
		OwnIdle: true, OwnWorking: false, NudgeEnabled: nudge,
	})
	return action, action == watchMarkSeen
}

// sleepRecordMark is the defer mark a sleep record stands for.
func sleepRecordMark(r sleepRecord) deferMark {
	raw := deferOnValue
	if r.DeferWait {
		raw = deferWaitValue
	}
	return deferMark{
		Raw: raw, Reason: r.DeferReason,
		Link:  deferLink{On: r.DeferOn, Created: r.DeferOnCreated},
		Seen:  r.DeferOnSeen,
		Event: deferEvent{Name: r.DeferEvent, Since: r.DeferEventSince},
	}
}

// watchSleepers runs sleepWatchStep for every shown sleeper once per
// snapshot. recs is every record the poll read, hidden ones included: a
// record hidden by a live session of its name still holds its own waiters
// until the reconcile relinks them. A sleeper whose wake is in flight is
// skipped. A wake of the watch's own that fails to launch leaves the record,
// and would fail the same way every grace (a launch dir gone stays gone), so
// that sleep is backed off (autoWakeFailed): the watch holds it until a
// manual wake or a new record of the name.
func (m *swModel) watchSleepers(now time.Time, recs []sleepRecord) tea.Cmd {
	if m.sleepWatch == nil {
		m.sleepWatch = map[string]*deferWatch{}
	}
	for name := range m.sleepWatch {
		if _, ok := m.sleepers[name]; !ok {
			delete(m.sleepWatch, name)
		}
	}
	for name := range m.autoWakeFailed {
		if _, ok := m.sleepers[name]; !ok {
			delete(m.autoWakeFailed, name)
		}
	}
	if len(m.sleepers) == 0 {
		return nil
	}
	// A restore offer (shown, picking, relaunching, or left up) lists the
	// sessions a reboot killed; the restore may bring them back on new
	// stamps (swRelinkCmd relinks the sleepers then). A sleeper whose
	// blocker is one of those and is not live yet is held, as judgeBlocker
	// holds on an unreadable listing: missing is not yet evidence of gone.
	// Every other sleeper is judged normally, so an offer the user ignores
	// parks nothing for good; dismissing it ends the hold.
	restoreHeld := m.restoreHeldBlockers()
	rows := fleetFromSnapshot(m.snap.Sessions)
	asleep := sleepingSetOf(recs)
	// An unreadable or absent log reads as ok=false: event sleepers hold.
	var latest map[string]eventEntry
	eventsOK := false
	if m.events != nil {
		latest, eventsOK = m.events.Latest()
	}
	names := make([]string, 0, len(m.sleepers))
	for name := range m.sleepers {
		names = append(names, name)
	}
	slices.Sort(names)
	var cmds []tea.Cmd
	for _, name := range names {
		if m.waking[name] {
			continue
		}
		r := m.sleepers[name]
		if restoreHeld[r.DeferOn] {
			m.sleepWatch[name] = &deferWatch{}
			continue
		}
		if slept, ok := m.autoWakeFailed[name]; ok {
			if slept == r.SleptAt {
				m.sleepWatch[name] = &deferWatch{}
				continue
			}
			delete(m.autoWakeFailed, name)
		}
		w := m.sleepWatch[name]
		if w == nil {
			w = &deferWatch{}
			m.sleepWatch[name] = w
		}
		act, markSeen := sleepWatchStep(r, w, rows, asleep, now, m.deferAutoNudge, latest, eventsOK)
		switch {
		case markSeen:
			wrote, err := markSleeperSeen(sleepDirFn(), r)
			if err != nil {
				m.undeferNote = name + " blocker seen, not saved: " + err.Error()
				continue
			}
			// Nothing written (the record moved on, or is gone): the shown
			// copy is left as the disk has it, and the next poll reads that.
			if wrote {
				r.DeferOnSeen = true
				m.sleepers[name] = r
			}
		case act == watchClearNudge && r.DeferEvent != "":
			_, emitted := judgeEvent(deferEvent{Name: r.DeferEvent, Since: r.DeferEventSince}, latest, eventsOK)
			cmds = append(cmds, m.autoWakeStart(name, wakeNudge, deferEventNudgeText(r.DeferEvent, emitted.Note, r.DeferReason)))
		case act == watchClearNudge:
			link := deferLink{On: r.DeferOn, Created: r.DeferOnCreated}
			gone := judgeBlocker(link, r.DeferOnSeen, rows, true, asleep) == blockerGone
			cmds = append(cmds, m.autoWakeStart(name, wakeNudge, deferNudgeText(r.DeferOn, gone, r.DeferReason)))
		case act == watchClear:
			cmds = append(cmds, m.autoWakeStart(name, wakeUndefer, ""))
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// restoreHeldBlockers is the names a sleeper's watch holds for: sessions the
// restore offer lists as lost that are not live in the current snapshot.
// Empty without an offer.
func (m *swModel) restoreHeldBlockers() map[string]bool {
	if m.restore == nil {
		return nil
	}
	live := map[string]bool{}
	for _, s := range m.snap.Sessions {
		if !s.Sleeping {
			live[s.Name] = true
		}
	}
	held := map[string]bool{}
	for _, l := range m.restore.lost {
		if n := l.Rec.SessionName; n != "" && !live[n] {
			held[n] = true
		}
	}
	return held
}

// markSleeperSeen sets DeferOnSeen in r's record on disk. The file is read
// again first, so an edit (`S`) or a relink written since the poll read it is
// not overwritten with the poll's copy; a record whose link has changed
// meanwhile, or that is gone (woken), is left alone. wrote says whether the
// flag was written.
func markSleeperSeen(dir string, r sleepRecord) (wrote bool, err error) {
	if dir == "" {
		return false, errors.New("no sleep record dir")
	}
	data, err := os.ReadFile(sessionRecordFile(dir, r.SessionName))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var cur sleepRecord
	if err := json.Unmarshal(data, &cur); err != nil {
		return false, err
	}
	if cur.DeferOn != r.DeferOn || cur.DeferOnCreated != r.DeferOnCreated || cur.DeferOnSeen {
		return false, nil
	}
	cur.DeferOnSeen = true
	if err := writeSleepRecord(dir, cur); err != nil {
		return false, err
	}
	return true, nil
}

// swStaleReconciledMsg reports a stale record's reconcile. kept means the
// listing failed and the record was left for the next poll; err without kept
// means it was deleted but some waiters were not relinked.
type swStaleReconciledMsg struct {
	name string
	err  error
	kept bool
}

// swStaleReconcileCmd is what the lobby calls, a variable so tests can swap
// it.
var swStaleReconcileCmd = staleReconcileCmd

// staleReconcileCmd retires a stale sleep record: one whose session is live
// again with the record's own claude (a wake whose listing failed, or a sleep
// whose kill failed). Its waiters, live and asleep, are linked to the
// record's stamp; they are moved onto the live session's stamp first, and
// only then is the record deleted. Until then the record holds them
// (judgeBlocker), where deleting it first would read as "blocker gone".
//
// A listing failure keeps the record for the next poll to retry. A live
// session with the record's own stamp never restarted, so its waiters'
// links, seen flag included, are still right and are left alone.
//
// A live session with no defer mark (a wake whose listing failed before it
// could mark, or a lobby restarted mid-wake) gets the record's mark back
// first, as the wake would have put it (recordMarkArgs); a failed write
// keeps the record for the next poll, since the record is the defer's only
// copy. The delete at the end is conditional: a record of the name written
// since (a new sleep) is left alone.
func staleReconcileCmd(r sleepRecord) tea.Cmd {
	return func() tea.Msg {
		name := r.SessionName
		done := swStaleReconciledMsg{name: name}
		rows, links, newCreated, err := wakeListing(name)
		if err != nil {
			done.err, done.kept = err, true
			return done
		}
		for _, row := range rows {
			if row.Name != name || row.Deferred {
				continue
			}
			if err := wakeTmuxRun(recordMarkArgs(r, rows)); err != nil {
				done.err, done.kept = fmt.Errorf("defer not reapplied: %w", err), true
				return done
			}
		}
		oldCreated := strconv.FormatInt(r.Created, 10)
		failed := 0
		if newCreated != oldCreated {
			for _, a := range wakeRelinkArgs(name, oldCreated, newCreated, rows, links) {
				if wakeTmuxRun(a) != nil {
					failed++
				}
			}
			failed += relinkSleepRecords(sleepDirFn(), name, oldCreated, newCreated)
		}
		// Deleted even when some relinks failed, as a wake does: those
		// waiters keep the old stamp and read their blocker as gone.
		// The handoff children too, as a wake does.
		child := relinkWakeChildren(name, oldCreated, newCreated, rows)
		removeSleepRecordIfSame(sleepDirFn(), r)
		var problems []string
		if failed > 0 {
			noun := "waiters"
			if failed == 1 {
				noun = "waiter"
			}
			problems = append(problems, fmt.Sprintf("%d %s not relinked", failed, noun))
		}
		if child != "" {
			problems = append(problems, child)
		}
		if len(problems) > 0 {
			done.err = errors.New(strings.Join(problems, "; "))
		}
		return done
	}
}

// staleReconcile starts the reconcile of each stale record not already in
// flight. It shares the wake's in-flight guard: a wake of the same name
// does this work itself.
func (m *swModel) staleReconcile(stale []string, recs []sleepRecord) tea.Cmd {
	var cmds []tea.Cmd
	for _, n := range stale {
		if m.waking[n] {
			continue
		}
		for _, r := range recs {
			if r.SessionName != n {
				continue
			}
			if m.waking == nil {
				m.waking = map[string]bool{}
			}
			m.waking[n] = true
			cmds = append(cmds, swStaleReconcileCmd(r))
			break
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// staleReconciled ends a reconcile. A failed listing is not worth a note: the
// record is kept and the next poll tries again.
func (m *swModel) staleReconciled(msg swStaleReconciledMsg) {
	delete(m.waking, msg.name)
	if msg.err != nil && !msg.kept {
		m.undeferNote = "stale sleep record " + msg.name + ": " + msg.err.Error()
	}
}
