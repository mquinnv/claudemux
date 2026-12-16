// Node tests for webconductor.js. Each case mirrors a Go case in
// swconductor_test.go (named in its comment) where one exists: the browser's
// conductor must follow the lobby's rules branch by branch.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);
const WC = require('./webconductor.js');
const { LOBBY, SNOOZE_TTL_MS } = WC;

const NOW = 1_754_700_000_000;
const sec = (n) => NOW + n * 1000;

const waiting = (name, since) => ({ name, waiting: true, deferred: false, booting: false, stay: false, since_unix: since });
const busy = (name) => ({ name, waiting: false, deferred: false, booting: false, stay: false, since_unix: 1754700000 });
const deferredWaiting = (name, since) => ({ ...waiting(name, since), deferred: true });
const starting = (name) => ({ ...busy(name), booting: true });
const staying = (name) => ({ ...busy(name), stay: true });

// snap builds what GET /api/remote/queue gives the page: sessions plus the
// lobby's waitingQueue order with no snoozes (waiting, not deferred, oldest
// first, name as tiebreak).
function snap(...sessions) {
  const queue = sessions
    .filter((s) => s.waiting && !s.deferred)
    .sort((a, b) => a.since_unix - b.since_unix || (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))
    .map((s) => s.name);
  return { sessions, queue };
}

// escortTo starts a fresh conductor parked on the lobby and lets it dispatch.
function escortTo(sessions, want) {
  const c = WC.create();
  assert.equal(WC.step(c, snap(...sessions), LOBBY, NOW), want);
  return c;
}

// pauseAt is the user opening name themselves: the parked conductor sees the
// view off the lobby (pauses), then takes its first look at the spot.
function pauseAt(name, ...sessions) {
  const c = WC.create();
  assert.equal(WC.step(c, snap(...sessions), name, NOW), null);
  assert.equal(c.phase, 'paused');
  assert.equal(WC.step(c, snap(...sessions), name, NOW), null);
  return c;
}

test('create starts parked with nothing observed', () => {
  const c = WC.create();
  assert.equal(c.phase, 'parked');
  assert.equal(c.escortee, '');
  assert.ok(c.snoozed instanceof Map);
  assert.equal(c.snoozed.size, 0);
  assert.equal(SNOOZE_TTL_MS, 600000);
  assert.equal(LOBBY, '\u0000lobby');
});

// TestConductorParkedDispatchesOldest
test('parked dispatches the queue head', () => {
  const c = WC.create();
  assert.equal(WC.step(c, snap(waiting('a', 100), waiting('b', 200)), LOBBY, NOW), 'a');
  assert.equal(c.phase, 'escorting');
  assert.equal(c.escortee, 'a');
});

// TestConductorParkedIdleFleetNoAction
test('parked with nothing waiting stays', () => {
  const c = WC.create();
  assert.equal(WC.step(c, snap(busy('work')), LOBBY, NOW), null);
  assert.equal(c.phase, 'parked');
});

// TestConductorEscortHoldsWhileWaiting
test('escort holds while the escortee waits', () => {
  const c = escortTo([waiting('a', 100)], 'a');
  assert.equal(WC.step(c, snap(waiting('a', 100)), 'a', NOW), null);
  assert.equal(c.phase, 'escorting');
});

// TestConductorEscortAdvancesOnResolve
test('hand-back moves on', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 200)), 'a', NOW), 'b');
  assert.equal(c.phase, 'escorting');
  assert.equal(c.escortee, 'b');
});

// TestConductorEscortReturnsToLobbyWhenQueueEmpty
test('hand-back with nothing waiting returns to the lobby', () => {
  const c = escortTo([waiting('a', 100), busy('b')], 'a');
  assert.equal(WC.step(c, snap(busy('a'), busy('b')), 'a', NOW), LOBBY);
  assert.equal(c.phase, 'parked');
  assert.equal(c.escortee, '');
});

// TestConductorManualLeavePausesAndSnoozes (lobby half)
test('walk-away snoozes', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  assert.equal(WC.step(c, snap(waiting('a', 100), waiting('b', 200)), LOBBY, NOW), null);
  assert.equal(c.phase, 'parked');
  assert.equal(c.escortee, '');
  assert.deepEqual(c.snoozed.get('a'), { since: 100, at: NOW });
  assert.deepEqual(WC.queue(c, snap(waiting('a', 100), waiting('b', 200)), NOW), ['b']);
  assert.equal(WC.step(c, snap(waiting('a', 100), waiting('b', 200)), LOBBY, NOW), 'b');
});

// TestConductorManualLeavePausesAndSnoozes (elsewhere half)
test('walking to another session snoozes and pauses', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  assert.equal(WC.step(c, snap(waiting('a', 100), waiting('b', 200)), 'x', NOW), null);
  assert.equal(c.phase, 'paused');
  assert.ok(c.snoozed.has('a'));
  assert.match(WC.statusLine(c, snap(waiting('a', 100), waiting('b', 200)), NOW), /^paused — you navigated away/);
});

// TestConductorLobbyReturnReleasesSoleSnooze
test('esc skip with nothing else waiting releases', () => {
  const c = escortTo([waiting('a', 100), busy('work')], 'a');
  assert.equal(WC.step(c, snap(waiting('a', 100), busy('work')), LOBBY, NOW), null);
  assert.ok(c.snoozed.has('a'));
  assert.equal(WC.step(c, snap(waiting('a', 100), busy('work')), LOBBY, NOW), 'a');
  assert.equal(c.snoozed.size, 0);
});

// TestConductorReleasesSnoozesWhenQueueEmpties
test('release dispatches the oldest released waiter, never a deferred one', () => {
  const c = WC.create();
  c.snoozed.set('a', { since: 100, at: NOW });
  c.snoozed.set('b', { since: 200, at: NOW });
  const s = snap(waiting('b', 200), waiting('a', 100), busy('work'), deferredWaiting('blocked', 50));
  assert.equal(WC.step(c, s, LOBBY, NOW), 'a');
  assert.equal(c.snoozed.size, 0);
});

// TestConductorEscortAdvancesToReleasedSnooze
test('escort advances to a released snooze rather than the lobby', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  c.snoozed.set('b', { since: 200, at: NOW });
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 200)), 'a', NOW), 'b');
  assert.equal(c.escortee, 'b');
});

// TestConductorEscortDeferDispatchesToNextWaiter
test('defer here moves on to the next waiter', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  assert.equal(WC.step(c, snap(deferredWaiting('a', 100), waiting('b', 200)), 'a', sec(1)), 'b');
  assert.equal(c.escortee, 'b');
});

// TestConductorEscortDeferReturnsToLobbyWhenQueueEmpty
test('defer here with nothing waiting returns to the lobby and stays', () => {
  const c = escortTo([waiting('a', 100), busy('b')], 'a');
  assert.equal(WC.step(c, snap(deferredWaiting('a', 100), busy('b')), 'a', sec(1)), LOBBY);
  assert.equal(c.phase, 'parked');
  assert.equal(c.escortee, '');
  assert.equal(WC.step(c, snap(deferredWaiting('a', 100), busy('b')), LOBBY, sec(2)), null);
});

// TestConductorSoleSessionDeferReturnsToLobby
test('defer beats the sole-session hold', () => {
  const c = escortTo([waiting('a', 100)], 'a');
  assert.equal(WC.step(c, snap(deferredWaiting('a', 100)), 'a', sec(1)), LOBBY);
  assert.equal(c.phase, 'parked');
});

// TestConductorHoldsOnSoleSession + TestStatusLineReportsSoleSessionHold
test('sole session holds', () => {
  const c = escortTo([waiting('a', 100)], 'a');
  assert.equal(WC.step(c, snap(busy('a')), 'a', NOW), null);
  assert.equal(c.phase, 'escorting');
  assert.equal(c.escortee, 'a');
  assert.equal(WC.step(c, snap(busy('a')), 'a', sec(60)), null);
  assert.equal(WC.statusLine(c, snap(busy('a')), NOW), 'holding — only session in the fleet');
  assert.equal(WC.statusLine(c, snap(waiting('a', 100)), NOW), 'escorting → a · 1 waiting');
});

// TestConductorSoleSessionHoldReleasesWhenAnotherWaits
test('sole-session hold releases when another waits', () => {
  const c = escortTo([waiting('a', 100)], 'a');
  WC.step(c, snap(busy('a')), 'a', NOW);
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 900)), 'a', sec(60)), 'b');
  assert.equal(c.escortee, 'b');
});

// TestConductorSoleSessionHoldYieldsToManualLobbyReturn
test('sole-session hold yields to a manual lobby return', () => {
  const c = escortTo([waiting('a', 100)], 'a');
  WC.step(c, snap(busy('a')), 'a', NOW);
  assert.equal(WC.step(c, snap(busy('a')), LOBBY, sec(1)), null);
  assert.equal(c.phase, 'parked');
  assert.equal(WC.step(c, snap(waiting('a', 300)), LOBBY, sec(2)), 'a');
});

// TestConductorEscortHoldsThroughStarting
test('starting holds', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  assert.equal(WC.step(c, snap(starting('a'), waiting('b', 200)), 'a', sec(1)), null);
  assert.equal(c.escortee, 'a');
  assert.equal(WC.step(c, snap(waiting('a', 300), waiting('b', 200)), 'a', sec(2)), null);
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 200)), 'a', sec(3)), 'b');
});

// TestConductorEscortStartingDoesNotReturnToLobby
test('starting with an empty queue does not return to the lobby', () => {
  const c = escortTo([waiting('a', 100), busy('b')], 'a');
  assert.equal(WC.step(c, snap(starting('a'), busy('b')), 'a', sec(1)), null);
  assert.equal(c.phase, 'escorting');
});

test('stay holds', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  assert.equal(WC.step(c, snap(staying('a'), waiting('b', 200)), 'a', sec(1)), null);
  assert.equal(c.escortee, 'a');
  assert.equal(WC.statusLine(c, snap(staying('a'), waiting('b', 200)), sec(1)), 'staying on a (#stay) · 1 waiting');
  // The next unmarked prompt moves them on.
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 200)), 'a', sec(2)), 'b');
});

test('a waiting session with a stale stay mark is not staying', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  const a = { ...waiting('a', 100), stay: true };
  assert.equal(WC.statusLine(c, snap(a, waiting('b', 200)), NOW), 'escorting → a · 2 waiting');
});

// TestPausedHandBackDispatchesToWaiting
test('manual open then hand-back resumes', () => {
  const c = pauseAt('a', waiting('a', 50), busy('b'));
  assert.equal(WC.step(c, snap(waiting('a', 50), busy('b')), 'a', sec(1)), null);
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 100)), 'a', sec(2)), 'b');
  assert.equal(c.phase, 'escorting');
  assert.equal(c.escortee, 'b');
  assert.equal(c.pausedCur, '');
  assert.equal(c.pausedHandedBack, false);
});

// TestPausedHandBackStickyUntilQueueFills
test('hand-back latches until a waiter appears', () => {
  const c = pauseAt('a', waiting('a', 50));
  assert.equal(WC.step(c, snap(busy('a')), 'a', sec(1)), null);
  assert.equal(c.pausedHandedBack, true);
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 900)), 'a', sec(180)), 'b');
});

// TestPausedWatchingBusySessionNeverYanked
test('manual open of busy session never latches', () => {
  const c = pauseAt('a', busy('a'));
  for (let i = 0; i < 3; i++) {
    assert.equal(WC.step(c, snap(busy('a'), waiting('b', 100)), 'a', sec(i)), null);
  }
  assert.equal(c.phase, 'paused');
  assert.equal(c.pausedHandedBack, false);
});

// TestPausedMovingAgainResetsHandBack
test('moving again resets the hand-back', () => {
  const c = pauseAt('a', waiting('a', 50));
  WC.step(c, snap(busy('a')), 'a', sec(1));
  WC.step(c, snap(busy('a'), busy('c2')), 'c2', sec(2));
  assert.equal(WC.step(c, snap(busy('a'), busy('c2'), waiting('x', 900)), 'c2', sec(3)), null);
});

// TestPausedLobbyReturnClearsHandBack
test('lobby return clears the paused observation', () => {
  const c = pauseAt('a', waiting('a', 50));
  WC.step(c, snap(busy('a')), 'a', sec(1));
  assert.equal(WC.step(c, snap(busy('a')), LOBBY, sec(2)), null);
  assert.equal(c.phase, 'parked');
  assert.equal(c.pausedCur, '');
  assert.equal(c.pausedHandedBack, false);
});

// TestPausedDeferDispatchesToWaiting + TestPausedDeferReturnsToLobbyWhenQueueEmpty
test('fresh defer while paused moves on', () => {
  const c = pauseAt('a', waiting('a', 50), waiting('b', 100));
  assert.equal(WC.step(c, snap(deferredWaiting('a', 50), waiting('b', 100)), 'a', sec(1)), 'b');
  assert.equal(c.phase, 'escorting');
  assert.equal(c.escortee, 'b');

  const d = pauseAt('a', waiting('a', 50), busy('c2'));
  assert.equal(WC.step(d, snap(deferredWaiting('a', 50), busy('c2')), 'a', sec(1)), LOBBY);
  assert.equal(d.phase, 'parked');
});

// TestPausedPreexistingDeferDoesNotYank
test('walked into deferred session stays', () => {
  const c = pauseAt('a', deferredWaiting('a', 50), waiting('b', 100));
  for (let i = 0; i < 3; i++) {
    assert.equal(WC.step(c, snap(deferredWaiting('a', 50), waiting('b', 100)), 'a', sec(i)), null);
  }
  assert.equal(c.phase, 'paused');
});

// TestPausedDeferClearedThenSetFiresAgain
test('defer cleared then set fires again', () => {
  const c = pauseAt('a', waiting('a', 50), busy('c2'));
  assert.equal(WC.step(c, snap(deferredWaiting('a', 50), busy('c2')), 'a', sec(1)), LOBBY);
  // The page shows LOBBY now; the user opens a again and un-defers.
  WC.step(c, snap(waiting('a', 50), busy('c2')), 'a', sec(2)); // parked -> paused
  WC.step(c, snap(waiting('a', 50), busy('c2')), 'a', sec(3)); // first look
  assert.equal(WC.step(c, snap(deferredWaiting('a', 50), busy('c2')), 'a', sec(4)), LOBBY);
});

// TestPausedStartingDoesNotLatchHandBack
test('paused starting does not latch the hand-back', () => {
  const c = pauseAt('a', waiting('a', 50));
  assert.equal(WC.step(c, snap(starting('a'), waiting('b', 100)), 'a', sec(1)), null);
  assert.equal(WC.step(c, snap(waiting('a', 300), waiting('b', 100)), 'a', sec(2)), null);
  assert.equal(c.pausedHandedBack, false);
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 100)), 'a', sec(3)), 'b');
});

// TestPausedHandBackSurvivesStartingTick
test('paused hand-back survives a starting tick', () => {
  const c = pauseAt('a', waiting('a', 50), waiting('b', 100));
  WC.step(c, snap(starting('a'), waiting('b', 100)), 'a', sec(1));
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 100)), 'a', sec(2)), 'b');
});

test('paused stay turn is not the hand-back edge', () => {
  const c = pauseAt('a', waiting('a', 50));
  assert.equal(WC.step(c, snap(staying('a'), waiting('b', 100)), 'a', sec(1)), null);
  assert.equal(c.pausedHandedBack, false);
  assert.equal(c.pausedCurWaiting, true);
  assert.equal(WC.step(c, snap(busy('a'), waiting('b', 100)), 'a', sec(2)), 'b');
});

// TestConductorEscortGoneSessionCountsResolved + TestConductorSoleSessionGoneReturnsToLobby
test('escortee gone moves on', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  assert.equal(WC.step(c, snap(waiting('b', 200)), 'a', NOW), 'b');

  const d = escortTo([waiting('a', 100)], 'a');
  assert.equal(WC.step(d, snap(), 'a', NOW), LOBBY);
  assert.equal(d.phase, 'parked');
});

// TestSnoozeExpiresAfterTTL + TestExpiredSnoozeIsPruned
test('snooze expires', () => {
  const s = snap(waiting('a', 100), waiting('b', 200));
  const c = WC.create();
  c.snoozed.set('a', { since: 100, at: NOW });
  assert.deepEqual(WC.queue(c, s, NOW + SNOOZE_TTL_MS - 60000), ['b']);
  assert.deepEqual(WC.queue(c, s, NOW + SNOOZE_TTL_MS + 60000), ['a', 'b']);
  c.phase = 'paused';
  c.pausedCur = 'x';
  WC.step(c, s, 'x', NOW + SNOOZE_TTL_MS + 60000);
  assert.equal(c.snoozed.has('a'), false);
});

// TestConductorManualLeavePausesAndSnoozes (new-episode half)
test('new episode unsnoozes', () => {
  const c = WC.create();
  c.snoozed.set('a', { since: 100, at: NOW });
  assert.deepEqual(WC.queue(c, snap(waiting('a', 100), waiting('b', 200)), NOW), ['b']);
  assert.deepEqual(WC.queue(c, snap(waiting('a', 300), waiting('b', 200)), NOW), ['b', 'a']);
  assert.equal(WC.step(c, snap(waiting('a', 300), busy('b')), LOBBY, NOW), 'a');
});

// TestStatusLineShowsSnoozedCount, ...OmitsExpiredSnoozeFromCount,
// ...ShowsSnoozedThenDeferred, ...OmitsDeferredNotWaiting
test('statusLine counts like the lobby', () => {
  const c = WC.create();
  assert.equal(WC.statusLine(c, snap(waiting('a', 100)), NOW), 'conducting · 1 waiting');
  c.snoozed.set('a', { since: 100, at: NOW });
  assert.equal(WC.statusLine(c, snap(waiting('a', 100), waiting('b', 200)), NOW), 'conducting · 1 waiting · 1 snoozed');
  assert.equal(
    WC.statusLine(c, snap(waiting('a', 100), deferredWaiting('b', 200)), NOW),
    'conducting · 0 waiting · 1 snoozed · 1 deferred',
  );
  c.snoozed.set('a', { since: 100, at: NOW - SNOOZE_TTL_MS - 60000 });
  assert.equal(WC.statusLine(c, snap(waiting('a', 100)), NOW), 'conducting · 1 waiting');
  const busyDeferred = { ...busy('b'), deferred: true };
  assert.equal(WC.statusLine(WC.create(), snap(waiting('a', 100), busyDeferred), NOW), 'conducting · 1 waiting');
  const sleeper = { ...busy('z'), deferred: true, sleeping: true };
  const closing = { ...busy('r'), closing: 'ready' };
  assert.equal(
    WC.statusLine(WC.create(), snap(waiting('a', 100), sleeper, closing), NOW),
    'conducting · 1 waiting · 1 closing · 1 deferred',
  );
});

test('statusLine does not release snoozes', () => {
  const c = WC.create();
  c.snoozed.set('a', { since: 100, at: NOW });
  assert.equal(WC.statusLine(c, snap(waiting('a', 100)), NOW), 'conducting · 0 waiting · 1 snoozed');
  assert.equal(c.snoozed.size, 1);
});

// ---- page helpers (Task 5) ----

test('answered hold reads as hand-back', () => {
  const sessions = [waiting('a', 100), waiting('b', 200), busy('c')];
  const s = WC.snapFor(sessions, ['a', 'b'], (sess) => sess.name === 'a');
  assert.equal(s.sessions.find((x) => x.name === 'a').waiting, false);
  assert.equal(s.sessions.find((x) => x.name === 'b').waiting, true);
  assert.deepEqual(s.queue, ['b']);
  // The page's own session objects are left alone.
  assert.equal(sessions[0].waiting, true);
  // Escorting a, the held answer moves the view on rather than stalling.
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  assert.equal(WC.step(c, s, 'a', NOW), 'b');
});

test('draft freezes the conductor', () => {
  assert.equal(WC.shouldTick({ conduct: true, draft: 'x' }), false);
  assert.equal(WC.shouldTick({ conduct: true, draft: '  ' }), true);
  assert.equal(WC.shouldTick({ conduct: false, draft: '' }), false);
});

test('vanished current goes to lobby', () => {
  assert.equal(WC.afterVanish('a', 'a'), LOBBY);
  assert.equal(WC.afterVanish('b', 'a'), 'b');
  assert.equal(WC.afterVanish(LOBBY, 'a'), LOBBY);
});

// settle runs step until it moves the view or stops changing phase: a
// walk-away (skip) dispatches the next session on the same poll instead of
// showing the empty lobby until the next one.
test('skip dispatches the next at once', () => {
  const s = snap(waiting('a', 100), waiting('b', 200));
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  assert.equal(WC.settle(c, s, LOBBY, NOW), 'b');
  assert.equal(c.phase, 'escorting');
  assert.ok(c.snoozed.has('a'));
});

test('skip with one waiting comes back to it', () => {
  const s = snap(waiting('a', 100), busy('b'));
  const c = escortTo([waiting('a', 100), busy('b')], 'a');
  assert.equal(WC.settle(c, s, LOBBY, NOW), 'a');
  assert.equal(c.snoozed.size, 0);
});

test('settle stops when nothing changes', () => {
  const c = escortTo([waiting('a', 100)], 'a');
  assert.equal(WC.settle(c, snap(waiting('a', 100)), 'a', NOW), null);
  assert.equal(c.phase, 'escorting');
  // A manual open pauses and takes its first look in one settle.
  const d = WC.create();
  assert.equal(WC.settle(d, snap(waiting('a', 100), busy('x')), 'x', NOW), null);
  assert.equal(d.phase, 'paused');
  assert.equal(d.pausedCur, 'x');
});

// ---- review fixes (Task 5, round 1) ----

// toggleStandby (switchboardtui.go): entering standby neutralizes the
// conductor without snoozing its escortee.
test('standby then resume elsewhere snoozes nothing', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  WC.onStandbyToggle(c, true);
  assert.equal(c.phase, 'paused');
  assert.equal(c.escortee, '');
  // Browsed to b during standby, then resumed there.
  assert.equal(WC.settle(c, snap(waiting('a', 100), waiting('b', 200)), 'b', NOW), null);
  assert.equal(c.snoozed.size, 0);
  assert.equal(c.pausedCur, 'b');
});

test('standby then resume holds the session a hand-back happened on', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  WC.onStandbyToggle(c, true);
  // a was answered while standby was on; resuming on a first-looks it
  // instead of moving straight on.
  assert.equal(WC.settle(c, snap(busy('a'), waiting('b', 200)), 'a', NOW), null);
  assert.equal(c.phase, 'paused');
  assert.equal(c.pausedCur, 'a');
});

test('standby clears a latched hand-back', () => {
  const c = pauseAt('x', waiting('x', 100), waiting('b', 200));
  c.pausedHandedBack = true;
  WC.onStandbyToggle(c, true);
  assert.equal(c.pausedHandedBack, false);
  assert.equal(c.pausedCur, '');
  // Leaving standby changes nothing: paused self-heals at the lobby.
  WC.onStandbyToggle(c, false);
  assert.equal(c.phase, 'paused');
  assert.equal(WC.settle(c, snap(waiting('b', 200)), LOBBY, NOW), 'b');
});

// A draft holds only the session it is typed for: on LOBBY the composer is
// hidden, so a kept draft must not freeze the conductor there.
test('draft on lobby does not freeze the conductor', () => {
  assert.equal(WC.shouldTick({ conduct: true, draft: 'x', view: LOBBY }), true);
  assert.equal(WC.shouldTick({ conduct: true, draft: 'x', view: 'a' }), false);
  assert.equal(WC.shouldTick({ conduct: false, draft: 'x', view: LOBBY }), false);
});

test('vanish with draft, conduct on, queue non-empty: not stuck on lobby', () => {
  const c = escortTo([waiting('a', 100), waiting('b', 200)], 'a');
  const view = WC.afterVanish('a', 'a');
  assert.equal(view, LOBBY);
  assert.equal(WC.shouldTick({ conduct: true, draft: 'kept draft', view }), true);
  assert.equal(WC.settle(c, snap(waiting('b', 200)), view, NOW), 'b');
});

// swWantsBanner: announce arrivals at sessions, not the return to the lobby.
test('wantsBanner: sessions yes, lobby and empty no', () => {
  assert.equal(WC.wantsBanner('a'), true);
  assert.equal(WC.wantsBanner(LOBBY), false);
  assert.equal(WC.wantsBanner(''), false);
});

// onDeck is the scoreboard's second row: the head of the conductor's queue,
// never the session just arrived at (bannerFor in switchboardtui.go).
test('onDeck skips the target and counts the rest', () => {
  assert.deepEqual(WC.onDeck(['a', 'b', 'c', 'd'], 'a'), { next: 'b', more: 2 });
  assert.deepEqual(WC.onDeck(['b', 'a', 'c'], 'a'), { next: 'b', more: 1 });
  assert.deepEqual(WC.onDeck(['b', 'a'], 'a'), { next: 'b', more: 0 });
});

test('onDeck with no one else waiting', () => {
  assert.deepEqual(WC.onDeck([], 'a'), { next: '', more: 0 });
  assert.deepEqual(WC.onDeck(['a'], 'a'), { next: '', more: 0 });
  assert.deepEqual(WC.onDeck(null, 'a'), { next: '', more: 0 });
});

// An unknown or missing conductor.banner reads as the default, so an older
// lobby that sends none gets the scoreboard.
test('bannerStyle: three choices, anything else is the scoreboard', () => {
  assert.equal(WC.bannerStyle('train'), 'train');
  assert.equal(WC.bannerStyle('none'), 'none');
  assert.equal(WC.bannerStyle('scoreboard'), 'scoreboard');
  assert.equal(WC.bannerStyle(undefined), 'scoreboard');
  assert.equal(WC.bannerStyle('confetti'), 'scoreboard');
});

// shortModel mirrors tui.go shortModel for the arrival card's stats line.
test('shortModel mirrors the Go display form', () => {
  assert.equal(WC.shortModel('claude-opus-4-5'), 'opus 4.5');
  assert.equal(WC.shortModel('claude-sonnet-4-5[1m]'), 'sonnet 4.5 1M');
  assert.equal(WC.shortModel('claude-opus-5-20260101'), 'opus 5');
  assert.equal(WC.shortModel('gpt'), 'gpt');
});

// ---- final review fixes ----

// Esc in the wide session view is skip (spec 2a): after a manual open the
// conductor is paused, so the lobby return alone snoozes nothing. The page
// snoozes the episode in view first (WC.snooze), so the conductor moves on
// to the next waiter instead of bouncing straight back.
test('skip from a manually opened session dispatches the next waiter, not it', () => {
  const ss = [waiting('b', 100), waiting('c', 200)];
  const s = snap(...ss);
  // Without the snooze, the lobby return dispatches b again: the bounce.
  const bounce = pauseAt('b', ...ss);
  assert.equal(WC.settle(bounce, s, LOBBY, NOW), 'b');
  const c = pauseAt('b', ...ss);
  assert.equal(WC.snooze(c, ss[0], NOW), true);
  assert.equal(WC.settle(c, s, LOBBY, NOW), 'c');
  assert.ok(WC.isSnoozed(c, ss[0], NOW));
});

test('snooze leaves a session that is not waiting alone', () => {
  const c = WC.create();
  assert.equal(WC.snooze(c, busy('x'), NOW), false);
  assert.equal(WC.snooze(c, null, NOW), false);
  assert.equal(c.snoozed.size, 0);
});
