// Captures every README screenshot from a running demo fleet (demo.mjs up).
// Terminal shots come from tmux capture-pane, drawn by ansi2html.mjs; web
// shots from the lobby's own server. Both are rendered with Playwright's
// Chromium into docs/screenshots/.
//
// Playwright is resolved from this repo's node_modules, then from
// ONDECK_DEMO_PLAYWRIGHT (a path to a playwright package directory).
// SHOTS=lobby,head,... limits the run to some shots. A light run
// (ONDECK_DEMO_THEME=light) writes <name>-light.png beside <name>.png.

import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import { execFileSync } from 'node:child_process';
import { BIN, LIGHT, ROOT, SOCK, TERM_BG, TERM_FG, THEME, demoEnv, demoSetting, remoteToken, tmux, webURL } from './env.mjs';
import { composite, page, parse, rowsToHTML, trimRows } from './ansi2html.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const OUT = path.resolve(HERE, '..', '..', 'docs', 'screenshots');
const themed = (file) => (LIGHT ? file.replace(/\.png$/, '-light.png') : file);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function loadPlaywright() {
  const tries = [demoSetting('PLAYWRIGHT'), path.join(HERE, '..', '..', 'node_modules', 'playwright')].filter(Boolean);
  for (const t of tries) {
    try { return createRequire(path.join(t, 'package.json'))(t); } catch { /* next */ }
  }
  try { return await import('playwright'); } catch { /* fall through */ }
  throw new Error('playwright not found: npm i -D playwright, or set ONDECK_DEMO_PLAYWRIGHT=/path/to/node_modules/playwright');
}

const capture = (target) => tmux('capture-pane', '-p', '-e', '-N', '-t', target);

function paneHTML(target, title, fontSize) {
  const [w, h] = tmux('display-message', '-p', '-t', target, '#{pane_width} #{pane_height}').split(' ').map(Number);
  return page(rowsToHTML(trimRows(parse(capture(target), w, h))), { title, fontSize });
}

// windowHTML draws every pane of a session's window at its tmux position.
// rows, when given, crops the window to its first rows lines.
function windowHTML(session, title, { rows, fontSize } = {}) {
  const [ww, wh] = tmux('display-message', '-p', '-t', `=${session}:`, '#{window_width} #{window_height}').split(' ').map(Number);
  const panes = tmux('list-panes', '-t', `=${session}:`, '-F', '#{pane_id} #{pane_left} #{pane_top} #{pane_width} #{pane_height}')
    .split('\n').map((l) => {
      const [id, left, top, width, height] = l.split(' ');
      return { id, left: +left, top: +top, width: +width, height: +height };
    });
  for (const p of panes) p.text = capture(p.id);
  const grid = composite(panes, ww, wh);
  return page(rowsToHTML(rows ? grid.slice(0, rows) : grid), { title, fontSize });
}

async function shootHTML(browser, html, file) {
  const pg = await browser.newPage({ colorScheme: THEME, deviceScaleFactor: 2, viewport: { width: 800, height: 600 } });
  await pg.setContent(html, { waitUntil: 'load' });
  await pg.evaluate(() => document.fonts.ready);
  const el = await pg.$('body');
  await el.screenshot({ path: path.join(OUT, themed(file)), omitBackground: true });
  await pg.close();
  console.log(`shoot: ${themed(file)}`);
}

async function waitForPane(target, needle, ms = 8000) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (tmux('capture-pane', '-p', '-t', target).includes(needle)) return;
    await sleep(150);
  }
  throw new Error(`timed out waiting for "${needle}" in ${target}`);
}

// attachOuter starts a second, outer tmux server whose only pane is a real
// client of the demo server, attached to target and sized w by h. tmux draws
// popups only on a client, so this is how the popup shots see them. It
// returns a runner for the outer server; call outer('kill-server') when done.
function attachOuter(target, w, h) {
  const outer = (...args) => execFileSync(path.join(BIN, 'tmux'), ['-L', `${SOCK}-outer`, ...args], { encoding: 'utf8', env: demoEnv() }).replace(/\n$/, '');
  // The outer pane takes the run's terminal colours, so the inner client
  // reads the theme (#{client_theme}) a real light or dark terminal gives it.
  outer('-f', path.join(ROOT, 'tmux.conf'), 'start-server', ';',
    'set-option', '-g', 'window-style', `bg=${TERM_BG},fg=${TERM_FG}`, ';',
    'new-session', '-d', '-s', 'client', '-x', String(w), '-y', String(h),
    `TMUX= exec ${path.join(BIN, 'tmux')} -L ${SOCK} attach -t ${target}`);
  return outer;
}

// firstClient waits for the outer server's client to show up on the demo server.
async function firstClient() {
  for (let i = 0; i < 40; i++) {
    const c = tmux('list-clients', '-F', '#{client_name}');
    if (c) return c.split('\n')[0];
    await sleep(150);
  }
  throw new Error('no client attached for a popup shot');
}

// waitForOuter polls the outer client's screen for needle.
async function waitForOuter(outer, needle, failure, ms = 8000) {
  const end = Date.now() + ms;
  while (!outer('capture-pane', '-p', '-t', '=client:').includes(needle)) {
    if (Date.now() > end) throw new Error(failure);
    await sleep(150);
  }
}

const shots = {
  // The lobby: the whole fleet, account meters and the preview of the
  // selected session.
  async lobby(browser) {
    await waitForPane('=switchboard:', 'deferred');
    // The lobby refreshes its preview only while a client is on it, and a
    // client here would be carried away by the conductor. Moving the
    // selection loads the preview too.
    tmux('send-keys', '-t', '=switchboard:', 'j');
    await sleep(400);
    tmux('send-keys', '-t', '=switchboard:', 'k');
    await waitForPane('=switchboard:', 'Do you want to proceed?');
    await shootHTML(browser, paneHTML('=switchboard:', 'ondeck — switchboard', 12.5), 'lobby.png');
  },
  // The same lobby packed to one line a session with c. Toggled back after,
  // so the shots that follow (and the saved setting) see the full list.
  async lobbyCompact(browser) {
    await waitForPane('=switchboard:', 'deferred');
    tmux('send-keys', '-t', '=switchboard:', 'j');
    await sleep(400);
    tmux('send-keys', '-t', '=switchboard:', 'k');
    await waitForPane('=switchboard:', 'Do you want to proceed?');
    tmux('send-keys', '-t', '=switchboard:', 'c');
    try {
      await sleep(800);
      await shootHTML(browser, paneHTML('=switchboard:', 'ondeck — switchboard', 12.5), 'lobby-compact.png');
    } finally {
      tmux('send-keys', '-t', '=switchboard:', 'c');
      await sleep(400);
    }
  },
  // A session's window: the head on top of its claude and shell panes.
  async head(browser) {
    await waitForPane('=billing-service:.0', 'topic');
    await shootHTML(browser, windowHTML('billing-service', 'ondeck — billing-service', { fontSize: 12.5 }), 'session-head.png');
  },
  // The new-session picker, opened with n. The default account (work) is
  // maxed, so the picker starts on personal.
  async picker(browser) {
    tmux('send-keys', '-t', '=switchboard:', 'n');
    try {
      await waitForPane('=switchboard:', 'default maxed');
      await sleep(300);
      await shootHTML(browser, paneHTML('=switchboard:', 'ondeck — switchboard', 12.5), 'new-session-picker.png');
    } finally {
      tmux('send-keys', '-t', '=switchboard:', 'Escape');
    }
  },
  // The recently closed sessions, opened with u.
  async reopen(browser) {
    tmux('send-keys', '-t', '=switchboard:', 'u');
    try {
      await waitForPane('=switchboard:', 'closed sessions');
      await sleep(300);
      await shootHTML(browser, paneHTML('=switchboard:', 'ondeck — switchboard', 12.5), 'reopen-picker.png');
    } finally {
      tmux('send-keys', '-t', '=switchboard:', 'Escape');
    }
  },
  // The read-only status page teammates see.
  async status(browser) {
    const pg = await browser.newPage({ colorScheme: THEME, deviceScaleFactor: 2, viewport: { width: 1400, height: 900 } });
    await pg.goto(`${webURL}/`);
    await pg.waitForFunction(() => document.body.innerText.includes('billing-service'));
    await sleep(3500); // let the headline land
    await pg.screenshot({ path: path.join(OUT, themed('web-status.png')), fullPage: true });
    await pg.close();
    console.log(`shoot: ${themed('web-status.png')}`);
  },
  // The remote on a desktop browser: the switchboard's session view, where
  // the browser's conductor escorts it on load (acme-api, the queue head),
  // once the arrival card has gone and the suggestions are in.
  async remote(browser) {
    const pg = await browser.newPage({ colorScheme: THEME, deviceScaleFactor: 2, viewport: { width: 1680, height: 1360 } });
    await pg.goto(`${webURL}/remote#token=${remoteToken}`);
    await pg.waitForFunction(() => {
      const t = document.querySelector('main')?.innerText ?? '';
      return t.includes('CONDUCTING → acme-api') && t.includes('suggested: Yes')
        && document.getElementById('arrival')?.classList.contains('hidden');
    }, null, { timeout: 15000 });
    await sleep(800);
    await pg.screenshot({ path: path.join(OUT, themed('remote-desktop.png')) });
    await pg.close();
    console.log(`shoot: ${themed('remote-desktop.png')}`);
  },
  // The phone remote on the permission prompt at the head of the queue.
  async phone(browser) {
    // ONDECK_DEMO_PHONE_WIDTH checks other phone widths; those shots get
    // the width in their name, so the README image is always the 390 one.
    const w = Number(demoSetting('PHONE_WIDTH') || 390);
    const file = w === 390 ? 'remote-phone.png' : `remote-phone-${w}.png`;
    const pg = await browser.newPage({ colorScheme: THEME, deviceScaleFactor: 3, viewport: { width: w, height: 844 }, isMobile: true, hasTouch: true });
    await pg.goto(`${webURL}/remote#token=${remoteToken}`);
    await pg.waitForFunction(() => document.querySelector('main')?.innerText.includes('npm run db:migrate'), null, { timeout: 15000 });
    await sleep(1500);
    // Bring the answer buttons up under the session card, the way a thumb
    // scrolls to them.
    await pg.evaluate(() => {
      const h = [...document.querySelectorAll('main *')].find((e) => e.children.length === 0 && /^answer$/i.test(e.textContent.trim()));
      if (h) window.scrollBy(0, h.getBoundingClientRect().top - 360);
    });
    await sleep(500);
    await pg.screenshot({ path: path.join(OUT, themed(file)) });
    await pg.close();
    console.log(`shoot: ${themed(file)}`);
  },
  // The web new-session picker (Ctrl+N on the remote).
  async webnew(browser) {
    const pg = await browser.newPage({ colorScheme: THEME, deviceScaleFactor: 2, viewport: { width: 1680, height: 1020 } });
    await pg.goto(`${webURL}/remote#token=${remoteToken}`);
    // The wide layout has no ＋ button; Ctrl+N opens the picker, once the arrival
    // card has gone.
    await pg.waitForFunction(() => document.querySelector('main')?.innerText.includes('acme-api')
      && document.getElementById('arrival')?.classList.contains('hidden'), null, { timeout: 15000 });
    await sleep(500);
    await pg.keyboard.press('Control+n');
    // The account row: the default (work) is maxed, so personal is chosen.
    await pg.waitForFunction(() => {
      const t = document.querySelector('#newSheet')?.innerText ?? '';
      return t.includes('billing-service') && t.includes('maxed');
    }, null, { timeout: 15000 });
    await sleep(500);
    await pg.screenshot({ path: path.join(OUT, themed('web-new-session.png')) });
    await pg.close();
    console.log(`shoot: ${themed('web-new-session.png')}`);
  },
  // The session switcher popup over a session. capture-pane never sees a
  // popup, so a real client attaches from a pane of a second, outer tmux
  // server and the shot is that pane. Near the end, because it attaches a client.
  async switcher(browser) {
    const [w, h] = tmux('display-message', '-p', '-t', '=billing-service:', '#{window_width} #{window_height}').split(' ').map(Number);
    const outer = attachOuter('=docs-site', w, h);
    try {
      const client = await firstClient();
      // Visit a few sessions so the list has a most-recent-first order.
      for (const s of ['infra', 'docs-site', 'mobile-app', 'acme-api', 'billing-service']) {
        tmux('switch-client', '-c', client, '-t', `=${s}`);
        await sleep(1100);
      }
      const inner = tmux('display-message', '-p', '-t', '=billing-service:', '#{socket_path},#{pid},0');
      execFileSync(path.join(BIN, 'ondeck-head'), ['switcher', '--open', '--client', client, '--theme', THEME], { env: demoEnv({ TMUX: inner }), timeout: 1500, stdio: 'ignore' });
    } catch (e) {
      // --open stays up as long as the popup does; the timeout leaves it open.
      if (e.code !== 'ETIMEDOUT') { outer('kill-server'); throw e; }
    }
    try {
      await waitForOuter(outer, 'Switch session', 'the switcher popup never drew');
      await sleep(500);
      const text = outer('capture-pane', '-p', '-e', '-N', '-t', '=client:');
      await shootHTML(browser, page(rowsToHTML(parse(text, w, h)), { title: 'ondeck — billing-service', fontSize: 12.5 }), 'switcher.png');
    } finally {
      outer('kill-server');
    }
  },
  // The arrival card. A client that comes to the lobby is the one the
  // conductor drives: it carries it to the head of the queue (acme-api) and
  // shows the scoreboard popup there for two seconds. The popup needs a real
  // client, attached the same way as for the switcher. Last, because from
  // then on the conductor drives that client.
  async arrival(browser) {
    const [w, h] = tmux('display-message', '-p', '-t', '=acme-api:', '#{window_width} #{window_height}').split(' ').map(Number);
    const outer = attachOuter('=switchboard', w, h);
    try {
      // The card's stats line ("% context") is the last thing it prints.
      await waitForOuter(outer, '% context', 'the arrival card never drew', 15000);
      await sleep(300);
      const text = outer('capture-pane', '-p', '-e', '-N', '-t', '=client:');
      if (!text.includes('NOW UP')) throw new Error('the arrival card closed before the shot');
      // acme-api's head is a stand-in that draws nothing, so the shot starts
      // below it: Claude and the shell, with the card over them.
      const below = Math.min(...tmux('list-panes', '-t', '=acme-api:', '-F', '#{pane_top}').split('\n').map(Number).filter((t) => t > 0));
      await shootHTML(browser, page(rowsToHTML(parse(text, w, h).slice(below)), { title: 'ondeck — acme-api', fontSize: 12.5 }), 'arrival.png');
    } finally {
      outer('kill-server');
    }
  },
};

export async function shoot() {
  if (!fs.existsSync(ROOT)) throw new Error('no demo running: run `node scripts/demo/demo.mjs up` first');
  fs.mkdirSync(OUT, { recursive: true });
  const { chromium } = await loadPlaywright();
  const browser = await chromium.launch();
  const only = process.env.SHOTS ? process.env.SHOTS.split(',') : Object.keys(shots);
  try {
    for (const name of only) await shots[name](browser);
  } finally {
    await browser.close();
  }
}
