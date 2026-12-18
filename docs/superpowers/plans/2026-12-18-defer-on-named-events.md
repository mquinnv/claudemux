# Defer on Named Events Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let a session defer on a named event (`@beejax-roll`), and add an
`ondeck emit <name>` command. The command releases every session waiting on
that name and nudges it, the same way a finished blocker session does today.

**Architecture:**
- `ondeck emit` appends a line to a local event log,
  `~/.claude/claudemux/events.log`.
- A defer on an event is stored on the tmux session as two options beside the
  existing defer options: the event name, and when the defer was set.
- The head's defer watcher reads the log. So does the lobby's sleep watcher,
  for sleeping sessions. Either one turns "an emit newer than the defer" into
  a new blocker verdict, `blockerEmitted`. That verdict feeds the existing
  `deferWatch` grace machine, so the release and nudge paths stay the same.

**Tech Stack:** Go (`cmd/ondeck-head`), bubbletea, tmux user options, a bash
launcher (`bin/ondeck`).

**Spec:** `docs/superpowers/specs/2026-12-18-defer-on-named-events-design.md`

## Global Constraints

- **Event names:** `^[a-z0-9][a-z0-9._-]{0,63}$`. Anything else is rejected
  with usage, exit 2.
- **Log path:** `~/.claude/claudemux/events.log`, beside `sleeping/`.
- **Log line:** `<unix-ms>\t<name>\t<note>\n`.
  - Each line is one `write` call, with `O_APPEND|O_CREATE|O_WRONLY` and mode
    0600.
  - The whole line is at most 512 bytes. The note is run through
    `sanitizeDeferReason` (which also removes tabs and newlines), then
    truncated on a rune boundary to fit.
- **Times:** Unix milliseconds, as decimal strings in tmux options and in
  JSON. An emit releases a defer only when `At > Since`.
- **tmux options:**
  - `@claudemux_defer_event` holds the name.
  - `@claudemux_defer_event_since` holds the time the defer was set.
  - Every write that sets or clears a defer handles all defer options in one
    `;`-chained tmux invocation, as today.
  - A session has either an event or a session link (`@claudemux_defer_on*`),
    never both.
- **Reason:** an event defer's reason always starts with `@<name>`: either
  `@<name>` alone, or `@<name> <reason>`. The chip, the lobby row and the
  nudge all show it from there.
- **Nudge rules:** unchanged. The nudge is typed only into a verifiably empty
  prompt, the mark is cleared last, and the existing `defer.auto_nudge`
  config gates it.
- **Testing:**
  - Run `go test ./cmd/ondeck-head/ -run <pattern>`, then the full package
    once per task.
  - Never run load or stress tests on this Mac, and only one test run at a
    time.
- **Commits:** end every commit message with the session's `Co-Authored-By`
  and `Claude-Session` lines.

## Review Focus

1. **A defer set after the last emit.** It must hold. Only a later emit
   releases it, including an emit in the same second (hence milliseconds).
2. **Field order.** Extending `deferMarkFormat()` shifts the fixed field
   indices in `tmuxsnap.go` and `sleepwake.go`. A stale index silently breaks
   end requests and wake relinking. Task 2 pins both with tests.
3. **Editing an event defer with `D` or `S` to free text.** This must drop the
   event. Otherwise a session releases on a roll it no longer mentions.
4. **An emit while the head or lobby is down.** A heartbeat restore or a wake
   puts the event and its original `since` back, so the next look releases
   it.
5. **A missing or malformed log.** A missing log is "no events": every event
   defer holds, and nothing errors. A malformed line is skipped. A malformed
   line never counts as a match.

---

### Task 1: The event log

**Files:**
- Create: `cmd/ondeck-head/events.go`
- Test: `cmd/ondeck-head/events_test.go`

**Interfaces:**
- Produces:
  - `func eventLogPath() string`: `~/.claude/claudemux/events.log`, or `""`
    when the home dir can't be resolved.
  - `func validEventName(name string) bool`
  - `type eventEntry struct { Name string; At int64; Note string }` (`At` is
    in Unix ms)
  - `func appendEvent(path, name, note string, now time.Time) error`.
    `os.MkdirAll` creates the parent dir with mode 0700.
  - `func readEventLog(path string) (map[string]eventEntry, error)`: the
    latest entry per name. A missing file returns an empty map and nil.
  - `type eventLogReader struct{ ... }`, built with
    `func newEventLogReader(path string) *eventLogReader`
  - `func (r *eventLogReader) Latest() (latest map[string]eventEntry, ok bool)`:
    re-reads the file only when its mtime or size changed. `ok` is false on a
    read error other than "not exist".
  - `func (r *eventLogReader) Names() []string`: known names, sorted.
  - `const eventLogCompactBytes = 256 << 10`

- [ ] **Step 1: Write failing tests.**
  - `TestValidEventName`: accepts `beejax-roll`, `ci.green`, `a`, and `x_1`.
    Rejects `""`, `Beejax`, `-x`, `a b`, `@x`, `a/b`, and a 65-char name.
  - `TestAppendEventRoundTrip`: two appends of `beejax-roll` at t=1000ms and
    t=2000ms, and one of `ci` at t=1500ms. `readEventLog` gives `beejax-roll`
    at 2000 with the second note, and `ci` at 1500.
  - `TestAppendEventNoteSanitizedAndCapped`:
    - A note containing `\t` and `\n` reads back with neither.
    - A 2000-byte note produces a file line of at most 512 bytes that is
      still valid UTF-8 (`utf8.ValidString`).
  - `TestReadEventLogMissingFile`: an empty map and a nil error.
  - `TestReadEventLogSkipsMalformed`: lines with 2 fields, a non-numeric time,
    or an invalid name are skipped. A valid line after them is still read.
  - `TestAppendEventCompacts`:
    - Pre-fill the file past `eventLogCompactBytes` with repeated emits of 3
      names.
    - After one more `appendEvent`, the file holds exactly 3 lines, one per
      name.
    - Each line is that name's latest emit.
  - `TestEventLogReaderCachesUntilChange`:
    - `Latest` after an append sees the new entry.
    - Two `Latest` calls with no change in between return equal maps.
    - Assert behavior, not read counts.

- [ ] **Step 2: Run.** `go test ./cmd/ondeck-head/ -run 'Event(Log|Name)|AppendEvent'`
  Expected: FAIL (undefined).

- [ ] **Step 3: Implement `events.go`.**
  - Compaction happens inside `appendEvent`, after the write, when the file
    is at least `eventLogCompactBytes`. It rewrites the latest entry per name
    to a temp file in the same dir, then renames it over the log.
  - A lost concurrent append during compaction is acceptable: there is one
    emitter, the user. Say so in a comment.

- [ ] **Step 4: Run the tests again.** Expected: PASS.

- [ ] **Step 5: Commit.** `feat(events): local named-event log`

---

### Task 2: An event on the defer mark

**Files:**
- Modify: `cmd/ondeck-head/deferpub.go`
  - The option constants at around line 54.
  - `deferMark`, `unsetLinkArgs`, `deferMarkFormat` and `parseDeferMark`.
- Modify: `cmd/ondeck-head/tmuxsnap.go:170-182`, which holds the pane-row
  field indices.
- Modify: `cmd/ondeck-head/sleepwake.go:117-135` (`parseWakeListing`), which
  holds the field indices and the `len(f) != 11` check.
- Test: `cmd/ondeck-head/deferevent_test.go`, plus the existing
  `tmuxsnap`/`sleepwake` tests.

**Interfaces:**
- Consumes: `validEventName` (Task 1)
- Produces:
  - `const deferEventOption = "@claudemux_defer_event"`
  - `const deferEventSinceOption = "@claudemux_defer_event_since"`
  - `type deferEvent struct{ Name, Since string }`
  - `func (e deferEvent) set() bool`: true when `Name` is valid and `Since`
    parses as an int64 greater than 0.
  - `deferMark` gains the field `Event deferEvent`.
  - `deferMarkFormat()` appends `\t#{@claudemux_defer_event}\t#{@claudemux_defer_event_since}`,
    making 7 fields. `parseDeferMark` pads to 7 fields.
  - `unsetLinkArgs(target)` also unsets both event options. Every clear and
    every link-less set already appends it.
  - `deferLinkedArgs(...)` unsets the event options when it sets a session
    link.
  - `func deferEventArgs(target, value, reason string, ev deferEvent) []string`:
    sets the mark and the reason, unsets the three session-link options, and
    sets both event options, all in one chain.
  - `func eventReason(name, reason string) string`: `@name` when the
    sanitized reason is empty or already equals `@name`, otherwise
    `@name <reason>`.
  - `func eventInText(text string) (name string, ok bool)`: the sanitized
    text starts with `@`, and the run up to the first space is a
    `validEventName`.
  - `func sinceNow(now time.Time) string`: `strconv.FormatInt(now.UnixMilli(), 10)`

- [ ] **Step 1: Write failing tests.**
  - `TestParseDeferMarkEvent`: a 7-field line parses `Event{Name:"beejax-roll", Since:"1700000000000"}`.
    A 5-field line (old format) gives a zero `Event`.
  - `TestDeferEventArgsOneChain`:
    - The argv sets `@claudemux_defer`, `@claudemux_defer_reason`, and both
      event options.
    - It unsets `@claudemux_defer_on`, `@claudemux_defer_on_created` and
      `@claudemux_defer_on_seen`.
    - It is a single slice, and its separators are `";"`.
  - `TestClearUnsetsEvent`: `deferArgs(t, false, "")` contains `-u` for both
    event options.
  - `TestLinkedSetUnsetsEvent`: `deferLinkedArgs` with a set link contains
    `-u` for both event options.
  - `TestEventReason`:
    - `("beejax-roll","")` gives `@beejax-roll`.
    - `("beejax-roll","clean flags")` gives `@beejax-roll clean flags`.
    - `("beejax-roll","@beejax-roll")` gives `@beejax-roll`.
  - `TestEventInText`:
    - `@beejax-roll` and `@beejax-roll clean up` both give `beejax-roll`.
    - `beejax-roll`, `@`, `@Bad`, and `email me@x` are not ok.
  - Extend the existing snapshot-parse test in `tmuxsnap_test.go`. A pane row
    with an event-bearing mark keeps `endReq` and `path` correct, and its
    `mark.Event` is set.
  - Extend the existing `parseWakeListing` test in `sleepwake_test.go`. A row
    still reads `ParentCreated` and the link correctly with the 2 extra
    fields.

- [ ] **Step 2: Run.** `go test ./cmd/ondeck-head/ -run 'DeferEvent|DeferMark|EventIn|EventReason|Snap|WakeListing|Clear'`
  Expected: FAIL.

- [ ] **Step 3: Implement.** Update the index consumers:
  - `tmuxsnap.go`: `len(f) < 15`, `f[6:13]`, `endReq: f[13]`, `path: f[14]`.
  - `sleepwake.go`: `len(f) != 13`, `f[5:12]`, `ParentCreated: f[12]`.

  Derive the mark's width from one constant (`deferMarkFields = 7`) so the
  next extension can't skew these indices again.

- [ ] **Step 4: Run the tests, then the full package.** Expected: PASS.

- [ ] **Step 5: Commit.** `feat(defer): event fields on the defer mark`

---

### Task 3: Release on an emit (head)

**Files:**
- Modify: `cmd/ondeck-head/deferwatch.go`, which holds the verdicts,
  `deferWatch` and `step`.
- Modify: `cmd/ondeck-head/defernudge.go`, for the nudge text and the done
  chip.
- Modify: `cmd/ondeck-head/tui.go`. This covers the model fields, the
  `watchDefer` function at around line 4224, and its poll call site.
- Test: `cmd/ondeck-head/deferwatch_test.go`, `cmd/ondeck-head/defernudge_test.go`

**Interfaces:**
- Consumes: `deferMark.Event` (Task 2), and `eventLogReader` and `eventEntry`
  (Task 1).
- Produces:
  - A new verdict, `blockerEmitted`, added after `blockerGone`.
  - `func judgeEvent(ev deferEvent, latest map[string]eventEntry, ok bool) (blockerVerdict, eventEntry)`:
    returns `blockerEmitted` and the entry when
    `ok && latest[ev.Name].At > since`, and `blockerHold` otherwise.
  - In `step`, a mark counts as watchable when
    `Mark.Link.set() || Mark.Event.set()`.
    - `deferWatch` gains the field `graceEvent deferEvent`. A change of event
      abandons the grace, as a link change does now.
    - `blockerEmitted` takes the `blockerStopped`/`blockerGone` branch, with
      `gone == false`.
  - `func deferEventNudgeText(name, note, reason string) string`. Exact copy:
    `ondeck: @<name> happened` + (` (<note>)` if the note is non-empty) +
    `, so this session is no longer deferred on it` + (` (<reason>)` when the
    reason is not just `@<name>`) + `. Pick up where you left off.`
  - `func deferEventDoneChip(name string) string`: the text `◆ @<name> happened`
    in `swDeferStyle`.
  - The model (`tui.go`) gains `events *eventLogReader`, built once at
    startup from `eventLogPath()` (nil when the path is `""`).
    - `watchDefer` calls `judgeEvent` when `m.deferMark.Event.set()`.
    - On release, it uses the event nudge text and the event done chip.

- [ ] **Step 1: Write failing tests.**
  - `TestJudgeEvent`. Each case uses since = 2000:
    - No entry gives Hold.
    - An entry at 1999 gives Hold.
    - An entry at 2000 gives Hold.
    - An entry at 2001 gives Emitted, with its note.
    - `ok == false` gives Hold.
    - An entry for another name gives Hold.
  - `TestStepEventEmittedReleases`:
    - Event mark, `OwnIdle`, nudge enabled, and an Emitted verdict at t0
      gives `watchNone`.
    - At `t0+deferGrace` it gives `watchClearNudge` with `gone == false`.
  - `TestStepEventChangeAbandonsGrace`: Emitted at t0 for `a`. Then the mark's
    event becomes `b` and Emitted at `t0+deferGrace` gives `watchNone`, because
    a new grace starts.
  - `TestStepNoLinkNoEventResets`: the existing behavior is unchanged for a
    free-text defer.
  - `TestDeferEventNudgeText`:
    - `("beejax-roll","rolled 1a2b3c4d","@beejax-roll")` gives
      `ondeck: @beejax-roll happened (rolled 1a2b3c4d), so this session is no longer deferred on it. Pick up where you left off.`
    - With reason `@beejax-roll clean flags`, the text ends
      `… deferred on it (@beejax-roll clean flags). Pick up where you left off.`
  - A head-model test, next to the existing `watchDefer` tests in
    `tui_test.go` or `deferwire_test.go` (whichever holds them):
    - Build a model with an event mark and an `eventLogReader` over a temp
      log holding an emit newer than since.
    - Drive `watchDefer` across `deferGrace`.
    - The release is `watchClearNudge`, and `m.deferDoneNote` contains
      `@beejax-roll happened`.

- [ ] **Step 2: Run.** `go test ./cmd/ondeck-head/ -run 'JudgeEvent|StepEvent|StepNoLink|DeferEventNudge|WatchDefer'`
  Expected: FAIL.

- [ ] **Step 3: Implement.** Only the session-link path keeps the
  `watchMarkSeen` logic. Events have no "seen" state.

- [ ] **Step 4: Run the tests, then the full package.** Expected: PASS.

- [ ] **Step 5: Commit.** `feat(defer): release an event defer on a newer emit`

---

### Task 4: `defer --on-event`, `emit`, `events`

**Files:**
- Modify: `cmd/ondeck-head/defercmd.go`
- Create: `cmd/ondeck-head/emitcmd.go`
- Modify: `cmd/ondeck-head/main.go`. This covers `knownSubcommands` at line 20
  and the dispatch next to `defer` at line 155.
- Modify: `bin/ondeck`. This covers the pass-through `case` at around line
  1770 and the usage header at line 5.
- Test: `cmd/ondeck-head/defercmd_test.go`, `cmd/ondeck-head/emitcmd_test.go`,
  and the existing `TestLauncherReservesHeadSubcommands`.

**Interfaces:**
- Consumes: Tasks 1 and 2.
- Produces:
  - `runDefer` accepts `--on-event <name>`.
    - It is mutually exclusive with `--wait-on` and with `--clear`, and
      returns exit 2 with usage if combined.
    - An invalid name returns exit 2.
    - It writes `deferEventArgs(pane, deferWaitValue, eventReason(name, *reason), deferEvent{name, sinceNow(now)})`.
    - When `name` is not among the log's known names, it prints
      `newEventHint(name)` to stdout.
    - `runDefer` gains `now func() time.Time` and `logPath string`
      parameters, so tests stay deterministic.
    - The usage line becomes:
      `usage: ondeck-head defer --wait-on <session> [--reason <text>] | --on-event <name> [--reason <text>] | --reason <text> | --clear`
  - `func newEventHint(name string) string`. Exact copy:
    `new event @<name>: run "ondeck emit <name>" when it happens`
  - `func runEmit(args []string, stdout, stderr io.Writer, logPath string, now func() time.Time, tmux tmuxRunner, sleepDir string) int`
    - `emit <name> [--note <text>]` appends, then prints `emitted @<name>`.
      When sessions are waiting, it adds
      `; releasing: <comma-separated session names>`.
    - With no name, it prints usage plus the `runEvents` listing and exits 2.
    - An invalid name exits 2.
  - `func runEvents(stdout, stderr io.Writer, logPath string, tmux tmuxRunner, sleepDir string, now time.Time) int`
    - It lists the union of logged names, the event option on live sessions,
      and `DeferEvent` on sleep records.
    - It prints one line per name, sorted:
      `@<name>\t<last emit: "never" or e.g. "3h ago">\t<waiting session names, or "-">`
    - It finds live waiters with
      `tmux list-sessions -F '#{session_name}\t#{@claudemux_defer}\t#{@claudemux_defer_event}'`.
      A tmux failure lists the logged events only, with a note on stderr.
  - `knownSubcommands` gains `"emit"` and `"events"`. The launcher passes
    `emit | events` through, alongside `version | config | project | hook`.

- [ ] **Step 1: Write failing tests.**
  - `TestDeferOnEventWrites`:
    - With a fake tmux, `--on-event beejax-roll` writes a chain containing
      `@claudemux_defer wait`, `@claudemux_defer_reason @beejax-roll`,
      `@claudemux_defer_event beejax-roll`, and
      `@claudemux_defer_event_since <fixed now ms>`.
    - The chain unsets the session-link options.
  - `TestDeferOnEventReason`: `--on-event x --reason "clean flags"` gives the
    reason `@x clean flags`.
  - `TestDeferOnEventUsage`:
    - `--on-event x --wait-on y`, `--on-event x --clear` and `--on-event "Bad"`
      each exit 2.
    - The user's own `"1"` mark is still skipped, as with `--wait-on`.
  - `TestDeferOnEventNewHint`: an empty log prints the exact
    `newEventHint("x")`. A log already holding `x` prints nothing.
  - `TestEmitAppendsAndReports`: a fake tmux shows session `bjx` waiting on
    `beejax-roll`. Stdout is `emitted @beejax-roll; releasing: bjx`, and the
    log holds the entry.
  - `TestEmitNoArgsListsEvents`: exits 2, and stdout contains `@beejax-roll`.
  - `TestEventsListing`:
    - The log has `a`, emitted 3h ago.
    - Live session `s1` waits on `a`, and a sleep record waits on `b`.
    - The output has `@a\t3h ago\ts1` and `@b\tnever\t<sleeper>`.
  - The existing `TestLauncherReservesHeadSubcommands` must pass once both
    lists include `emit` and `events`.

- [ ] **Step 2: Run.** `go test ./cmd/ondeck-head/ -run 'DeferOnEvent|Emit|EventsListing|LauncherReserves'`
  Expected: FAIL.

- [ ] **Step 3: Implement.** In `main.go`, pass `time.Now`, `eventLogPath()`,
  `execTmux` and `sleepRecordDir()`.

- [ ] **Step 4: Run the tests, then the full package.** Expected: PASS.

- [ ] **Step 5: Commit.** `feat(events): ondeck emit / events, defer --on-event`

---

### Task 5: The blocker prompt, the chip, and the hint

**Files:**
- Modify: `cmd/ondeck-head/defercomplete.go`, covering `deferCandidates`,
  `deferSubmit` and `deferSubmitCmd`.
- Modify: `cmd/ondeck-head/deferpub.go`, covering `deferChip` and
  `deferPromptText`/`promptText`.
- Modify: the callers of `deferCandidates`, `deferSubmitCmd` and
  `deferPromptText` in `tui.go`, `switchboardtui.go` and `sleepwakelobby.go`
  (find them with `grep -n`).
- Modify: `cmd/ondeck-head/switchboardtui.go`. The lobby model gains
  `events *eventLogReader`.
- Test: `cmd/ondeck-head/defercomplete_test.go`, `cmd/ondeck-head/deferpub_test.go`

**Interfaces:**
- Consumes: Tasks 1 and 2, and `newEventHint` (Task 4).
- Produces:
  - `deferCandidates(self string, rows []fleetRow, events []string) []string`:
    the sessions in the same order as today, then `"@"+name` for each known
    event.
  - `deferSubmit(input, self string, rows []fleetRow, now time.Time) (reason string, link deferLink, ev deferEvent)`.
    - When `eventInText` matches, `ev` is set with `sinceNow(now)` and `link`
      is zero.
    - The reason is `eventReason(name, rest)`, where `rest` is the text after
      `@name`.
  - `deferSubmitCmd(target, editValue, input, self string, rows []fleetRow, now time.Time) tea.Cmd`:
    - A new defer with `ev` writes `deferEventArgs(..., deferOnValue, ...)`.
    - An edit with `ev` writes `deferEventArgs(..., editValue, ...)`.
    - An edit with neither `link` nor `ev` writes
      `deferReasonArgs(target, reason)`, chained to `-u` of both event
      options.
      - This drops a stale event. A session link stays as today.
  - `deferChip(raw, reason string) string`: when `eventInText(reason)` is ok,
    the label is `⧗` in place of `◆ defer:` / `◆ wait:`, giving
    `⧗ @beejax-roll …`. Otherwise it is unchanged.
  - `deferPromptText(input string, linked bool)` shows
    `◆ blocker: ▌  Tab: sessions, @events` while `input == ""`. `linked` is
    true for a session link or an event.
  - After a submit with `ev` whose name is not in `events.Names()`, the head
    sets its status note (`m.deferDoneNote`), and the lobby sets
    `m.undeferNote`, to `newEventHint(name)`.

- [ ] **Step 1: Write failing tests.**
  - `TestDeferCandidatesEvents`: `events = ["beejax-roll"]` gives a list
    ending `@beejax-roll`, after all the session names.
    `deferCompleter.next("@b", …)` gives `@beejax-roll`.
  - `TestDeferSubmitEvent`:
    - `@beejax-roll clean flags` gives the reason
      `@beejax-roll clean flags`, a zero link, and `ev.Name == "beejax-roll"`
      with the since of the fixed now.
    - `beejax-roll` (no `@`) gives no event.
  - `TestDeferSubmitCmdEditDropsEvent`: an edit to the text `waiting on Ana`
    writes argv containing `-u @claudemux_defer_event`, and does not unset
    `@claudemux_defer_on`. Capture it through `deferTmuxRun`.
  - `TestDeferChipEvent`: `deferChip("wait","@beejax-roll")` renders text
    starting with `⧗ @beejax-roll`. Strip the ANSI with `ansi.Strip`.
  - `TestDeferPromptHint`: an empty input shows `Tab: sessions, @events`,
    and a non-empty input doesn't.

- [ ] **Step 2: Run.** `go test ./cmd/ondeck-head/ -run 'DeferCandidates|DeferSubmit|DeferChip|DeferPrompt'`
  Expected: FAIL.

- [ ] **Step 3: Implement.** Then update every caller to the new signatures,
  so the package builds.

- [ ] **Step 4: Run the full package.** Expected: PASS.

- [ ] **Step 5: Commit.** `feat(defer): @event blockers in the d/s prompt`

---

### Task 6: Sleep, wake, heartbeat, and restore

**Files:**
- Modify: `cmd/ondeck-head/sessionrecord.go`. `sessionRecord` gains
  `DeferEvent string \`json:"defer_event,omitempty"\`` and
  `DeferEventSince string \`json:"defer_event_since,omitempty"\``.
- Modify: `cmd/ondeck-head/headrecord.go`.
  - `sessionRecordFor` fills both fields when `m.deferMark.Event.set()`.
  - `recordDeferKey` includes the event name.
- Modify: `cmd/ondeck-head/sleepaction.go`.
  - `sleepRecordFor` gains `ev deferEvent` after `link`, and sets both
    fields. Its callers pass the event from `deferSubmit`.
- Modify: `cmd/ondeck-head/sleepwake.go`, in `recordMarkArgs`. When the
  record has an event, it returns
  `deferEventArgs(name+":", value, r.DeferReason, deferEvent{r.DeferEvent, r.DeferEventSince})`.
- Modify: `cmd/ondeck-head/swrestore.go:250-255`, the same rule for a
  restored heartbeat. The original `since` is kept.
- Modify: `cmd/ondeck-head/sleepwatch.go`.
  - `sleepRecordMark` sets `Event`.
  - `sleepWatchStep` gains `latest map[string]eventEntry, eventsOK bool`, and
    judges with `judgeEvent` when the event is set.
  - `watchSleepers` reads `m.events.Latest()` once per call. A release of an
    event sleeper wakes it with `deferEventNudgeText(...)`.
- Modify: `cmd/ondeck-head/sleepremote.go:415-425`. When the glasses edit a
  sleeper's blocker and the new text is not `eventInText` for the record's
  event, the edit clears `DeferEvent` and `DeferEventSince`.
- Test: `sleepwatch_test.go`, `sleepwake_test.go`, `sleeprecord_test.go`,
  `headrecord_test.go` (or wherever `sessionRecordFor` is tested), and
  `swrestore_test.go`.

**Interfaces:**
- Consumes: Tasks 1 to 3, and `deferSubmit`'s `ev` (Task 5).

- [ ] **Step 1: Write failing tests.**
  - `TestSessionRecordCarriesEvent`: a head with an event mark writes a record
    whose JSON contains `"defer_event":"beejax-roll"` and the since.
  - `TestRecordMarkArgsEvent`: a sleep record with an event gives argv
    containing both event options, the original since, and no
    `@claudemux_defer_on` set.
  - `TestRestoreArgsEvent`: the same check for `swrestore`'s args from a
    heartbeat.
  - `TestSleepWatchEventEmitted`:
    - A sleeper with an event, and a log entry newer than since.
    - After `deferGrace` the step gives `watchClearNudge`.
    - An older entry gives `watchNone` throughout.
  - `TestWatchSleepersEventNudgeText`: the auto-wake started for an event
    sleeper carries `deferEventNudgeText` text. Use the existing
    `autoWakeStart` test seam in `sleepwatch_test.go`.
  - `TestRemoteEditDropsEvent`: a glasses edit to `waiting on Ana` clears the
    record's `DeferEvent`.

- [ ] **Step 2: Run.** `go test ./cmd/ondeck-head/ -run 'SessionRecordCarriesEvent|RecordMarkArgsEvent|RestoreArgsEvent|SleepWatchEvent|WatchSleepersEvent|RemoteEditDropsEvent'`
  Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run the full package.** Expected: PASS.

- [ ] **Step 5: Commit.** `feat(events): event defers survive sleep, wake and reboot restore`

---

### Task 7: Teach it (skill, README, help)

**Files:**
- Modify: `cmd/ondeck-head/skills/ondeck-handoff/SKILL.md`, after the Defer
  step at around line 38.
- Modify: `README.md`, adding a `### Custom events` section under
  `## The switchboard`, after the existing defer and sleep material.
- Modify: `cmd/ondeck-head/headhelp.go`, if it lists the `d` prompt's
  behavior. Add one line saying that `@name` waits on an event.
- Test: the existing skill and README tests. Run `go test ./cmd/ondeck-head/ -run 'Skill|Help|Readme'`.

**Content (exact substance; the wording around it is the writer's):**
- **SKILL.md:**
  - When this session has to wait on a recurring thing the user does
    themselves (a deploy, a roll, a release), it should run
    `ondeck-head defer --on-event <name> [--reason "<goal>"]`.
  - `<name>` is lowercase letters, digits, `.`, `_` and `-`.
  - The session should then tell the user the exact line to add to their
    runbook or script: `ondeck emit <name>`.
  - When the event fires, ondeck clears the mark and prompts the session
    itself.
  - Don't clear the mark when that prompt arrives: it is already cleared.
- **README:**
  - Names are free-form, and the first use creates one.
  - Show `@name` in the `d`/`s` prompt (Tab completes), the `--on-event`
    flag, `ondeck emit <name> [--note]`, and `ondeck events`.
  - Any emit after the defer releases it, and an emit while ondeck was down
    still counts.
  - Use the beejax example: defer `@beejax-roll`, and the roll runbook ends
    with `ondeck emit beejax-roll --note "rolled <sha8>"`.
  - This is local to one machine.

- [ ] **Step 1: Edit the three files.**
- [ ] **Step 2: Run the matching tests, then the full package.** Expected: PASS.
- [ ] **Step 3: Commit.** `docs: custom events in the handoff skill and README`

---

## After the branch merges (outside this repo, not executed by this plan)

- Add the step "if you use ondeck: `ondeck emit beejax-roll --note "rolled <sha8>"`"
  to the beejax-platform roll runbook. This covers both the team-store
  `deployment_runbook` memory and the repo doc.
- Fix the AGENTS.md beejax section. It still says rolls run through GitHub
  Actions `image-cd.yml`, but they now run on Buildkite.
