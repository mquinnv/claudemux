// The browser's conductor: a port of the lobby's conductor that runs in the
// wide web remote. Spliced into webremote.html at its marker (see
// webremote.go) and loaded directly by node for tests (webconductor_test.mjs).
//
// The RULES are the lobby's (swconductor.go), branch by branch; only the
// plumbing differs. There is exactly one "client", the page, so the lobby's
// resolveClient and clientChanged have no counterpart. The lobby's cur is
// the page's view, s.Lobby is LOBBY, and "issue switch-client to T" is
// "return T" from step. Nothing here moves a tmux client.
//
// snap is GET /api/remote/queue: {sessions:[{name, waiting, deferred,
// booting, stay, since_unix, closing, sleeping}], queue:[name...]}, where
// queue is already the lobby's waitingQueue order (priority, close tier,
// since, name) with no snoozes applied: waiting and not deferred.
const WebConductor = (() => {
  'use strict';

  // LOBBY is the view meaning "the switchboard list", never a session name.
  const LOBBY = '\u0000lobby';

  // SNOOZE_TTL_MS is swSnoozeTTL: the outer bound of a walk-away snooze, so a
  // skip resurfaces within one sitting. releaseSnoozes lets every snooze go
  // sooner, the moment nothing else is left to conduct to.
  const SNOOZE_TTL_MS = 10 * 60 * 1000;

  function create() {
    return {
      phase: 'parked', // 'parked' | 'escorting' | 'paused'
      escortee: '',
      // name -> {since: since_unix of the walked-away episode, at: ms}
      snoozed: new Map(),
      // Paused-session observation (see conductor in swconductor.go).
      pausedCur: '',
      pausedCurWaiting: false,
      pausedHandedBack: false,
      pausedCurDeferred: false,
    };
  }

  function session(snap, name) {
    for (const s of snap.sessions || []) {
      if (s.name === name) return s;
    }
    return null;
  }

  function snoozeHolds(sn, sess, nowMs) {
    return !!sn && sn.since === sess.since_unix && nowMs - sn.at < SNOOZE_TTL_MS;
  }

  // isSnoozed reports whether sess's current episode is snoozed right now.
  function isSnoozed(c, sess, nowMs) {
    return snoozeHolds(c.snoozed.get(sess.name), sess, nowMs);
  }

  // snooze records a skip of sess's current episode, so the conductor does
  // not bring the view straight back to it: the walk-away snooze, also
  // used by the page's Esc (skip) from a session the user opened by hand,
  // where the conductor is paused and the lobby return snoozes nothing.
  // Only a waiting episode can be skipped; it reports whether one was.
  function snooze(c, sess, nowMs) {
    if (!sess || !sess.waiting) return false;
    c.snoozed.set(sess.name, { since: sess.since_unix, at: nowMs });
    return true;
  }

  // filtered is waitingQueue(c.snoozed): snap.queue minus snoozed episodes.
  // It never mutates c.
  function filtered(c, snap, nowMs) {
    const q = [];
    for (const name of snap.queue || []) {
      const sess = session(snap, name);
      if (sess && isSnoozed(c, sess, nowMs)) continue;
      q.push(name);
    }
    return q;
  }

  // pruneSnoozes drops snoozes whose episode ended (session gone, no longer
  // waiting, or waiting anew with a different since) or whose TTL expired.
  function pruneSnoozes(c, snap, nowMs) {
    for (const [name, sn] of c.snoozed) {
      const sess = session(snap, name);
      if (!sess || !sess.waiting || sess.since_unix !== sn.since || nowMs - sn.at >= SNOOZE_TTL_MS) {
        c.snoozed.delete(name);
      }
    }
  }

  // releaseSnoozes lets every snooze go when the snooze filter is all that
  // stands between the conductor and an empty queue. A snooze is an
  // anti-bounce, not a veto; the veto is defer, and snap.queue never holds a
  // deferred session, so the release never re-queues one.
  function releaseSnoozes(c, snap, queue) {
    if (queue.length > 0 || c.snoozed.size === 0) return queue;
    const released = (snap.queue || []).slice();
    if (released.length === 0) return queue;
    c.snoozed = new Map();
    return released;
  }

  // queue is what the conductor dispatches from: snap.queue minus snoozed
  // episodes, released when the filter would leave it empty. It may clear
  // c.snoozed (releaseSnoozes), exactly as the lobby's step does.
  function queue(c, snap, nowMs) {
    return releaseSnoozes(c, snap, filtered(c, snap, nowMs));
  }

  function clearPaused(c) {
    c.pausedCur = '';
    c.pausedCurWaiting = false;
    c.pausedCurDeferred = false;
    c.pausedHandedBack = false;
  }

  // soleSession reports whether name is the entire fleet.
  function soleSession(snap, name) {
    const ss = snap.sessions || [];
    return ss.length === 1 && ss[0].name === name;
  }

  // stayingIn reports whether sess is busy on a #stay-marked turn. Waiting
  // and booting sessions never are.
  function stayingIn(sess) {
    return !!sess.stay && !sess.waiting && !sess.booting;
  }

  // holdingSole reports whether the conductor sits on the fleet's only
  // session with its turn over, instead of returning to an empty lobby.
  function holdingSole(c, snap) {
    if (c.phase !== 'escorting' || !soleSession(snap, c.escortee)) return false;
    return !snap.sessions[0].waiting;
  }

  // step advances the conductor by one poll. view is what the page shows now
  // (a session name or LOBBY). Returns the view to show, or null to stay.
  function step(c, snap, view, nowMs) {
    pruneSnoozes(c, snap, nowMs);
    const q = queue(c, snap, nowMs);

    switch (c.phase) {
      case 'parked':
        if (view !== LOBBY) {
          c.phase = 'paused';
          return null;
        }
        if (q.length > 0) {
          c.phase = 'escorting';
          c.escortee = q[0];
          return c.escortee;
        }
        break;
      case 'escorting': {
        if (view !== c.escortee) {
          // The user moved themselves: snooze the abandoned episode so the
          // lobby doesn't bounce them straight back.
          snooze(c, session(snap, c.escortee), nowMs);
          c.escortee = '';
          c.phase = view === LOBBY ? 'parked' : 'paused';
          return null;
        }
        const sess = session(snap, c.escortee);
        // A defer pressed here means "I am blocked, take me on".
        const deferredHere = !!sess && !!sess.deferred;
        // Starting (/clear rotating the id) is not a hand-back.
        if (sess && sess.booting && !deferredHere) return null;
        // A #stay turn hands the session to Claude without handing the human on.
        if (sess && stayingIn(sess) && !deferredHere) return null;
        if (!sess || !sess.waiting || deferredHere) {
          if (q.length > 0) {
            c.escortee = q[0];
            return c.escortee;
          }
          // Nowhere else to be: hold on the fleet's only session, escortee
          // kept so a manual lobby return still parks. A defer overrides.
          if (soleSession(snap, c.escortee) && !deferredHere) return null;
          c.escortee = '';
          c.phase = 'parked';
          return LOBBY;
        }
        break;
      }
      case 'paused': {
        if (view === LOBBY) {
          c.phase = 'parked';
          clearPaused(c);
          break;
        }
        const sess = session(snap, view);
        const curWaiting = !!sess && !!sess.waiting;
        const curDeferred = !!sess && !!sess.deferred;
        if (view !== c.pausedCur) {
          // First look at this spot: observation restarts. A session already
          // deferred when the user walked in never reads as a fresh defer.
          c.pausedCur = view;
          c.pausedCurWaiting = curWaiting;
          c.pausedCurDeferred = curDeferred;
          c.pausedHandedBack = false;
          break;
        }
        // A defer pressed while sitting here: move them on (edge-triggered).
        const freshDefer = curDeferred && !c.pausedCurDeferred;
        c.pausedCurDeferred = curDeferred;
        if (freshDefer) {
          clearPaused(c);
          if (q.length > 0) {
            c.phase = 'escorting';
            c.escortee = q[0];
            return c.escortee;
          }
          c.phase = 'parked';
          return LOBBY;
        }
        // Starting and #stay ticks are no observation at all: skip them so
        // the waiting seen before still pairs with the next real prompt.
        if (sess && sess.booting) break;
        if (sess && stayingIn(sess)) break;
        if (c.pausedCurWaiting && !curWaiting) c.pausedHandedBack = true;
        c.pausedCurWaiting = curWaiting;
        if (c.pausedHandedBack && !curWaiting && q.length > 0) {
          clearPaused(c);
          c.phase = 'escorting';
          c.escortee = q[0];
          return c.escortee;
        }
        break;
      }
    }
    return null;
  }

  // statusLine is the lobby's bottom-row summary, counted live against snap.
  // It never mutates c (no prune, no release), as the Go statusLine does not.
  function statusLine(c, snap, nowMs) {
    const n = filtered(c, snap, nowMs).length;
    let z = 0;
    let d = 0;
    let cl = 0;
    for (const sess of snap.sessions || []) {
      if (isSnoozed(c, sess, nowMs)) z++;
      // A sleeper has no state, but it is deferred and its turn is over.
      if (sess.deferred && (sess.waiting || sess.sleeping)) d++;
      if (sess.closing) cl++;
    }
    let suffix = '';
    if (z > 0) suffix = ` · ${z} snoozed`;
    if (cl > 0) suffix += ` · ${cl} closing`;
    if (d > 0) suffix += ` · ${d} deferred`;
    switch (c.phase) {
      case 'paused':
        return 'paused — you navigated away; finish there or return here to resume';
      case 'escorting': {
        const sess = session(snap, c.escortee);
        if (sess && stayingIn(sess)) {
          return `staying on ${c.escortee} (#stay) · ${n} waiting${suffix}`;
        }
        if (holdingSole(c, snap)) return 'holding — only session in the fleet';
        return `escorting → ${c.escortee} · ${n} waiting${suffix}`;
      }
    }
    return `conducting · ${n} waiting${suffix}`;
  }

  // ---- page plumbing (pure helpers the page calls around step) ----

  // SETTLE_MAX bounds settle's loop. A walk-away needs two steps (leave,
  // then dispatch from the lobby); a third is spare.
  const SETTLE_MAX = 3;

  // settle runs step until it returns a view or stops changing phase, at
  // most SETTLE_MAX (3) steps; 2 are ever needed.
  //
  // Why it exists: the lobby steps on every tick, and its ticks are quick.
  // The page steps once per queue poll (2s), so a Skip (a walk-away to
  // LOBBY) would leave the phone on "Nothing is waiting on you" for a
  // whole poll between "the escortee was left" and "dispatch the next".
  //
  // Why it cannot diverge from the lobby's rules: it only ever calls step,
  // on the same snap and view, and it only steps again after a step that
  // moved nothing but changed phase. Those transitions are escorting ->
  // parked, escorting -> paused, parked -> paused and paused -> parked.
  // Each is followed by a dispatch or a paused first look, which is exactly
  // what the lobby's next tick does with an unchanged fleet. The only
  // difference is that the first look samples this poll's snap rather
  // than the next one's. The caller must apply a non-null result to its
  // view before it steps again.
  function settle(c, snap, view, nowMs) {
    for (let i = 0; i < SETTLE_MAX; i++) {
      const phase = c.phase;
      const to = step(c, snap, view, nowMs);
      if (to !== null) return to;
      if (c.phase === phase) break;
    }
    return null;
  }

  // snapFor builds step's snap from the page's queue poll. A session whose
  // answer is held (held(sess) true: the page sent it a reply and its state
  // publish lags) reads as handed back: waiting false, out of the queue.
  // The page's own session objects are not changed.
  function snapFor(sessions, queue, held) {
    const out = [];
    const gone = new Set();
    for (const s of sessions || []) {
      if (s.waiting && held(s)) {
        out.push(Object.assign({}, s, { waiting: false }));
        gone.add(s.name);
      } else {
        out.push(s);
      }
    }
    return { sessions: out, queue: (queue || []).filter((n) => !gone.has(n)) };
  }

  // shouldTick reports whether the conductor may run: conducting (not
  // standby), and no draft in the composer for the session on screen. A
  // draft freezes the view it is typed for. On LOBBY the composer is
  // hidden, so a kept draft (its session vanished) holds nothing there:
  // the conductor dispatches, and the draft shows in the next session's
  // composer, addressed to it, to be sent or cleared by hand.
  function shouldTick({ conduct, draft, view }) {
    if (!conduct) return false;
    if (view === LOBBY) return true;
    return String(draft || '').trim() === '';
  }

  // onStandbyToggle is the lobby's toggleStandby (switchboardtui.go) for c.
  // Entering standby means "stop conducting", not "skip": the conductor is
  // neutralized (paused, no escortee) without snoozing what it escorted, so
  // resuming elsewhere snoozes nothing. step never runs during standby, so
  // the view can move around unseen: a hand-back latched before standby is
  // cleared and resuming re-observes from scratch. Leaving standby changes
  // nothing; paused self-heals to parked at the lobby.
  function onStandbyToggle(c, standby) {
    if (!standby) return;
    c.phase = 'paused';
    c.escortee = '';
    clearPaused(c);
  }

  // afterVanish is the view after session name vanished: the switchboard
  // if it was the one shown, else unchanged.
  function afterVanish(view, name) {
    return name === view ? LOBBY : view;
  }

  // wantsBanner mirrors swWantsBanner: announce arrivals at sessions, not the
  // return to the lobby, and never an empty target.
  function wantsBanner(target) {
    return target !== '' && target != null && target !== LOBBY;
  }

  // onDeck is the scoreboard's second row, as bannerFor builds it: the head
  // of the conductor's queue, leaving out the session just arrived at, and how
  // many wait behind it. The queue is the browser's own (queue above).
  function onDeck(q, target) {
    const rest = (q || []).filter((n) => n !== target);
    return { next: rest.length ? rest[0] : '', more: Math.max(0, rest.length - 1) };
  }

  // bannerStyle is conductor.banner as the page reads it: an unknown or
  // missing value means the scoreboard, the default.
  function bannerStyle(v) {
    return v === 'train' || v === 'none' ? v : 'scoreboard';
  }

  // shortModel mirrors shortModel in tui.go: the card's display form of a raw
  // model id ("claude-sonnet-4-5[1m]" -> "sonnet 4.5 1M").
  function shortModel(m) {
    if (!m) return '\u2014';
    let suffix = '';
    if (m.endsWith('[1m]')) { suffix = ' 1M'; m = m.slice(0, -4); }
    if (m.startsWith('claude-')) m = m.slice(7);
    const parts = m.split('-');
    const digits = (x) => /^[0-9]+$/.test(x);
    const isMinor = (x) => digits(x) && x.length < 8;
    if (parts.length >= 3 && digits(parts[1]) && isMinor(parts[2])) return parts[0] + ' ' + parts[1] + '.' + parts[2] + suffix;
    if (parts.length >= 2 && digits(parts[1])) return parts[0] + ' ' + parts[1] + suffix;
    return m + suffix;
  }

  return {
    wantsBanner, shortModel, onDeck, bannerStyle,
    LOBBY, SNOOZE_TTL_MS, create, step, queue, statusLine, isSnoozed, snooze,
    settle, snapFor, shouldTick, afterVanish, onStandbyToggle,
  };
})();
if (typeof module !== 'undefined') module.exports = WebConductor;
