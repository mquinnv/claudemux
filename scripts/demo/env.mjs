// Shared settings for the demo scripts: where the demo lives, the
// environment every demo process runs under, and the tmux wrapper.

import { execFileSync } from 'node:child_process';
import os from 'node:os';
import path from 'node:path';

// demoSetting reads ONDECK_DEMO_<name>, or CLAUDEMUX_DEMO_<name>, the name
// before the rename.
export function demoSetting(name) {
  return process.env[`ONDECK_DEMO_${name}`] || process.env[`CLAUDEMUX_DEMO_${name}`] || '';
}

export const SOCK = demoSetting('SOCKET') || 'ondeck-demo';
export const WEB_PORT = Number(demoSetting('WEB_PORT') || 47474);
export const STUB_PORT = Number(demoSetting('STUB_PORT') || 47475);
export const remoteToken = 'demo0000000000000000000000000000'; // remote token; the server is loopback-only
// THEME picks the terminal and browser colours of a run: dark or light.
// demo.mjs all sets it for each half of a full run.
export const THEME = demoSetting('THEME') === 'light' ? 'light' : 'dark';
export const LIGHT = THEME === 'light';
// The terminal's own background and text, as ansi2html.mjs draws them.
export const TERM_BG = LIGHT ? '#ffffff' : '#0f1318';
export const TERM_FG = LIGHT ? '#1f2328' : '#d6dde6';
export const MARKER = '.ondeck-demo';

function demoRoot() {
  const want = demoSetting('ROOT') || path.join(os.platform() === 'darwin' ? '/private/tmp' : '/tmp', 'ondeck-demo');
  return path.resolve(want);
}
export const ROOT = demoRoot();
export const HOME = path.join(ROOT, 'home');
export const BIN = path.join(ROOT, 'bin');
export const FAKE = path.join(ROOT, 'fake');
export const SHIMS = path.join(ROOT, 'shims');
export const SCREENS = path.join(ROOT, 'screens');

export const webURL = `http://127.0.0.1:${WEB_PORT}`;

// The whole environment every demo process sees. Nothing from the caller's
// environment leaks in (no API keys, no real HOME, no real PATH).
export function demoEnv(extra = {}) {
  return {
    HOME,
    USER: 'demo',
    LOGNAME: 'demo',
    SHELL: '/bin/bash',
    PATH: [SHIMS, BIN, '/usr/bin', '/bin', '/usr/sbin', '/sbin'].join(':'),
    LANG: 'en_US.UTF-8',
    LC_ALL: 'en_US.UTF-8',
    TERM: 'xterm-256color',
    COLORTERM: 'truecolor',
    // The lobby normally takes light or dark from its tmux client. The demo
    // lobby has no client, so it falls back to this, as iTerm2 sets it.
    COLORFGBG: LIGHT ? '0;15' : '15;0',
    TZ: process.env.TZ || 'America/New_York',
    XDG_CONFIG_HOME: path.join(HOME, '.config'),
    ANTHROPIC_API_KEY: 'sk-ant-demo-not-a-real-key',
    ANTHROPIC_BASE_URL: `http://127.0.0.1:${STUB_PORT}`,
    ONDECK_REMOTE_TOKEN: remoteToken,
    ONDECK_CLAUDE_BIN: path.join(SHIMS, 'claude'),
    ONDECK_ENV: path.join(HOME, '.config', 'ondeck', 'env'),
    TMUX_TMPDIR: path.join(ROOT, 'tmux'),
    ...extra,
  };
}


export function tmux(...args) {
  return execFileSync(path.join(BIN, 'tmux'), ['-L', SOCK, ...args], { encoding: 'utf8', env: demoEnv() }).replace(/\n$/, '');
}
