// Shared settings for the demo scripts: where the demo lives, the
// environment every demo process runs under, and the tmux wrapper.

import { execFileSync } from 'node:child_process';
import os from 'node:os';
import path from 'node:path';

export const SOCK = process.env.CLAUDEMUX_DEMO_SOCKET || 'claudemux-demo';
export const WEB_PORT = Number(process.env.CLAUDEMUX_DEMO_WEB_PORT || 47474);
export const STUB_PORT = Number(process.env.CLAUDEMUX_DEMO_STUB_PORT || 47475);
export const remoteToken = 'demo0000000000000000000000000000'; // remote token; the server is loopback-only
export const MARKER = '.claudemux-demo';

function demoRoot() {
  const want = process.env.CLAUDEMUX_DEMO_ROOT || path.join(os.platform() === 'darwin' ? '/private/tmp' : '/tmp', 'claudemux-demo');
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
    TZ: process.env.TZ || 'America/New_York',
    XDG_CONFIG_HOME: path.join(HOME, '.config'),
    ANTHROPIC_API_KEY: 'sk-ant-demo-not-a-real-key',
    ANTHROPIC_BASE_URL: `http://127.0.0.1:${STUB_PORT}`,
    CLAUDEMUX_REMOTE_TOKEN: remoteToken,
    CLAUDEMUX_CLAUDE_BIN: path.join(SHIMS, 'claude'),
    CLAUDEMUX_ENV: path.join(HOME, '.config', 'claudemux', 'env'),
    TMUX_TMPDIR: path.join(ROOT, 'tmux'),
    ...extra,
  };
}


export function tmux(...args) {
  return execFileSync(path.join(BIN, 'tmux'), ['-L', SOCK, ...args], { encoding: 'utf8', env: demoEnv() }).replace(/\n$/, '');
}
