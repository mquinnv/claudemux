#!/usr/bin/env node
// The claudemux demo fleet: builds claudemux-head from this checkout and runs
// its real lobby, web status page and remote against an invented fleet, on a
// private tmux server with a private HOME, for screenshots.
//
//   node scripts/demo/demo.mjs up      build, seed and start the fleet
//   node scripts/demo/demo.mjs shoot   capture every screenshot (needs up)
//   node scripts/demo/demo.mjs down    stop everything and delete the demo dir
//   node scripts/demo/demo.mjs all     down, up, shoot, down: once dark, once light
//
// Isolation: every process runs under `env -i` with HOME, XDG and PATH
// pointing into the demo dir, on its own tmux server (-L claudemux-demo).
// PATH starts with shims that stand in for claude, gh, security, tailscale,
// op and the launcher, so nothing can reach a real login, GitHub or the
// tailnet. The Anthropic API is a localhost stub (stub-anthropic.mjs) and
// the web server binds 127.0.0.1. See README.md.

import { execFileSync, spawn } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { accounts, closed, defaultAccount, projects, prs, sessions, sleepers } from './fleet.mjs';
import { renderScreen, renderShell } from './screens.mjs';
import { BIN, FAKE, HOME, LIGHT, MARKER, ROOT, SCREENS, SHIMS, SOCK, STUB_PORT, WEB_PORT, demoEnv, tmux, webURL, remoteToken as TOKEN } from './env.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const REPO = path.resolve(HERE, '..', '..');
const sh = (cmd, args, opts = {}) => execFileSync(cmd, args, { encoding: 'utf8', ...opts });
function tmuxQuiet(...args) {
  try { return tmux(...args); } catch { return null; }
}
const write = (p, data, mode) => {
  fs.mkdirSync(path.dirname(p), { recursive: true });
  fs.writeFileSync(p, data, mode ? { mode } : undefined);
};
const which = (name) => sh('/usr/bin/which', [name]).trim();
const expand = (p) => p.replace(/^~(?=\/|$)/, HOME);
const now = () => Math.floor(Date.now() / 1000);
const projectDir = (p) => path.join(HOME, 'Projects', p);
const uuidFor = (name) => {
  const h = crypto.createHash('sha256').update(`claudemux-demo:${name}`).digest('hex');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-4${h.slice(13, 16)}-8${h.slice(17, 20)}-${h.slice(20, 32)}`;
};

// ---------------------------------------------------------------- down

export function down({ quiet = false } = {}) {
  if (tmuxQuiet('has-session') !== null || fs.existsSync(path.join(ROOT, 'tmux'))) {
    tmuxQuiet('kill-server');
  }
  const pidFile = path.join(ROOT, 'stub.pid');
  if (fs.existsSync(pidFile)) {
    const pid = Number(fs.readFileSync(pidFile, 'utf8'));
    try { process.kill(pid); } catch { /* already gone */ }
  }
  if (fs.existsSync(ROOT)) {
    if (!fs.existsSync(path.join(ROOT, MARKER))) {
      throw new Error(`${ROOT} exists but is not a demo dir (no ${MARKER}); refusing to delete it`);
    }
    fs.rmSync(ROOT, { recursive: true, force: true });
  }
  if (!quiet) console.log(`demo: down (${ROOT} removed, tmux -L ${SOCK} stopped)`);
}

// ---------------------------------------------------------------- up

function buildBinaries() {
  fs.mkdirSync(BIN, { recursive: true });
  const env = { ...process.env, CGO_ENABLED: '0' };
  sh('go', ['build', '-o', path.join(BIN, 'claudemux-head'), './cmd/claudemux-head'], { cwd: REPO, env, stdio: 'inherit' });
  fs.copyFileSync(path.join(REPO, 'bin', 'project-color-resolve.sh'), path.join(BIN, 'project-color-resolve.sh'));
  for (const name of ['claude', 'claudemux-head', 'zsh']) {
    sh('go', ['build', '-o', path.join(FAKE, name), './scripts/demo/fakeproc'], { cwd: REPO, env, stdio: 'inherit' });
  }
  // tmux and git are the only real tools the demo needs; link them in so
  // PATH can stay free of Homebrew (where a real claude and gh live).
  fs.symlinkSync(which('tmux'), path.join(BIN, 'tmux'));
  fs.symlinkSync(which('git'), path.join(BIN, 'git'));
}

function writeShims() {
  const refuse = (name) => `#!/bin/sh\necho "demo: $0 is disabled in the claudemux demo" >&2\nexit 1\n`;
  for (const name of ['claude', 'security', 'tailscale', 'claudemux', 'op', 'zoxide', 'osascript', 'open']) {
    write(path.join(SHIMS, name), refuse(name), 0o755);
  }
  // gh answers `gh pr view N --repo R --json ...` from the demo's PR table
  // and refuses everything else, so the real head can resolve its PR chip.
  write(path.join(SHIMS, 'gh'), `#!/bin/sh
if [ "$1" = pr ] && [ "$2" = view ]; then
  num=$3; repo=""
  shift 3
  while [ $# -gt 0 ]; do [ "$1" = --repo ] && repo=$2; shift; done
  f="${ROOT}/gh/$(printf %s "$repo" | tr / _)_$num.json"
  [ -f "$f" ] && exec cat "$f"
fi
echo "demo: gh is disabled in the claudemux demo" >&2
exit 1
`, 0o755);
  for (const [key, pr] of Object.entries(prs)) {
    const [repo, num] = key.split('#');
    const rollup = pr.checks === 'pass' ? [{ status: 'COMPLETED', conclusion: 'SUCCESS' }]
      : pr.checks === 'fail' ? [{ status: 'COMPLETED', conclusion: 'FAILURE' }]
        : [{ status: 'IN_PROGRESS', conclusion: '' }];
    write(path.join(ROOT, 'gh', `${repo.replace('/', '_')}_${num}.json`), JSON.stringify({
      state: pr.state, isDraft: !!pr.draft, reviewDecision: pr.review || '', mergeable: pr.mergeable || 'UNKNOWN',
      headRefName: pr.headRef, statusCheckRollup: rollup,
    }));
  }
}

function writeConfig() {
  const acct = Object.entries(accounts).map(([name, a]) =>
    `    ${name}:\n${a.configDir ? `      config_dir: ${a.configDir}\n` : ''}      color: ${a.color}\n`).join('');
  write(path.join(HOME, '.config', 'claudemux', 'config.yml'), `# claudemux demo config (scripts/demo). Invented accounts; loopback only.
summary:
  enabled: true
  min_interval: 5s
claude:
  default_account: ${defaultAccount}
  accounts:
${acct}launch:
  project_dirs: [~/Projects]
web:
  listen: 127.0.0.1:${WEB_PORT}
  title: What Alex is working on
  headline_interval: 0s
  control: true
remote:
  enabled: true
`);
  write(path.join(HOME, '.config', 'claudemux', 'env'), '');
}

function git(dir, ...args) {
  return sh(path.join(BIN, 'git'), ['-c', 'user.name=Alex Rivera', '-c', 'user.email=alex@example.com', '-c', 'init.defaultBranch=main', ...args], { cwd: dir, env: demoEnv() });
}

function writeProjects() {
  for (const [name, p] of Object.entries(projects)) {
    const dir = projectDir(name);
    fs.mkdirSync(dir, { recursive: true });
    write(path.join(dir, '.claudemux.yml'), `color: "#${p.color}"\nemoji: ${p.emoji}\ndescription: ${p.description}\n`);
    write(path.join(dir, 'README.md'), `# ${name}\n\n${p.description}.\n`);
    git(dir, 'init', '-q');
    git(dir, 'add', '-A');
    git(dir, 'commit', '-q', '-m', 'Initial commit');
    git(dir, 'remote', 'add', 'origin', `https://github.com/${p.repo}.git`);
    git(dir, 'checkout', '-q', '-b', p.branch);
  }
}

function writeAccountsAndMeters() {
  fs.mkdirSync(path.join(HOME, '.claude', 'projects'), { recursive: true });
  fs.mkdirSync(path.join(HOME, '.claude', 'claudemux'), { recursive: true });
  write(path.join(HOME, '.claude', 'settings.json'), '{}\n');
  write(path.join(HOME, '.claude.json'), '{}\n');
  // `account setup` links the shared parts of ~/.claude into the work
  // account's folder, exactly as a user would, so the lobby has no repair
  // warning to show.
  for (const [name, a] of Object.entries(accounts)) {
    if (a.configDir) sh(path.join(BIN, 'claudemux-head'), ['account', 'setup', name], { env: demoEnv(), cwd: HOME });
  }
  const t = now();
  for (const [name, a] of Object.entries(accounts)) {
    write(path.join(HOME, '.claude', 'claudemux', `rate-limits-${name}.json`), JSON.stringify({
      source: 'statusline',
      updated_at: t,
      five_hour: { used_percentage: a.fiveHour, resets_at: t + a.fiveResetMin * 60 },
      seven_day: { used_percentage: a.sevenDay, resets_at: t + a.sevenResetH * 3600 },
    }));
  }
}

// prCachePath mirrors prstatus.go's prStatusCachePath: the lobby only ever
// reads PR status from this shared cache (heads fill it from gh). The format
// version is read from the source so a bump there cannot silently orphan it.
function prCachePath(key) {
  const src = fs.readFileSync(path.join(REPO, 'cmd', 'claudemux-head', 'prstatus.go'), 'utf8');
  const version = src.match(/const prStatusFormatVersion = "([^"]+)"/)[1];
  const sum = crypto.createHash('sha256').update(`${version}\x00${key}`).digest('hex');
  return path.join(HOME, '.claude', 'claudemux', 'poll', `pr-${sum.slice(0, 16)}.json`);
}

function writePRCache() {
  const at = new Date().toISOString();
  for (const [key, pr] of Object.entries(prs)) {
    write(prCachePath(key), JSON.stringify({ at, ...pr }));
  }
}

function writeSleepers() {
  for (const s of sleepers) {
    const p = projects[s.project];
    const t = now();
    write(path.join(HOME, '.claude', 'claudemux', 'sleeping', `${s.name}.json`), JSON.stringify({
      session_name: s.name,
      launch_dir: projectDir(s.project),
      session_id: uuidFor(s.name),
      claude_cwd: projectDir(s.project),
      state: 'Idle',
      topic: s.topic,
      last_seen: t - s.sleptMin * 60,
      deferred: true,
      defer_reason: s.reason,
      account: s.account,
      slept_at: t - s.sleptMin * 60,
      created: t - s.sleptMin * 60 - 5400,
      color: p.color,
      emoji: p.emoji,
      model: s.model,
      summary: s.summary,
      context: s.ctx,
    }));
  }
}

// Closed records, as a head leaves them when a session is ended on purpose
// (closedrecord.go); the file is named by session id.
function writeClosed() {
  for (const s of closed) {
    const at = now() - s.closedMin * 60;
    const id = uuidFor(s.name);
    write(path.join(HOME, '.claude', 'claudemux', 'closed', `${id}.json`), JSON.stringify({
      session_name: s.name,
      launch_dir: projectDir(s.project),
      session_id: id,
      claude_cwd: projectDir(s.project),
      state: 'Idle',
      topic: s.topic,
      last_seen: at,
      account: s.account,
      closed_at: at,
    }));
  }
}

// The real head's transcript: a short, finished-looking session whose last
// event is a Bash tool_use still running, so it reads as working.
function writeTranscript(s) {
  const dir = projectDir(s.project);
  const id = uuidFor(s.name);
  const file = path.join(HOME, '.claude', 'projects', dir.replace(/\//g, '-'), `${id}.jsonl`);
  const start = Date.now() - 9 * 60 * 1000;
  let n = 0;
  let parent = null;
  const lines = [];
  const base = (type, offsetSec) => {
    n += 1;
    const uuid = uuidFor(`${s.name}:${n}`);
    const rec = { parentUuid: parent, isSidechain: false, type, uuid, timestamp: new Date(start + offsetSec * 1000).toISOString(),
      sessionId: id, cwd: dir, gitBranch: projects[s.project].branch, version: '2.1.226', userType: 'external', entrypoint: 'cli' };
    parent = uuid;
    return rec;
  };
  const usage = { input_tokens: 4, cache_creation_input_tokens: 2100, cache_read_input_tokens: 88400, output_tokens: 610 };
  const assistant = (offset, content) => lines.push({ ...base('assistant', offset), message: { model: s.model, id: `msg_${n}`, type: 'message', role: 'assistant', content, stop_reason: content.some((c) => c.type === 'tool_use') ? 'tool_use' : 'end_turn', usage } });
  const result = (offset, id2, text) => lines.push({ ...base('user', offset), message: { role: 'user', content: [{ tool_use_id: id2, type: 'tool_result', content: text, is_error: false }] } });
  lines.push({ ...base('user', 0), message: { role: 'user', content: s.prompt } });
  assistant(6, [{ type: 'text', text: 'I\'ll add a totals query to the invoices repository, a handler for GET /invoices/totals, and tests for both.' }]);
  const tools = [
    ['Read', { file_path: `${dir}/internal/invoices/repository.go` }, 'package invoices ...'],
    ['Edit', { file_path: `${dir}/internal/invoices/repository.go`, old_string: '', new_string: '' }, 'The file has been updated.'],
    ['Write', { file_path: `${dir}/internal/api/totals_handler.go`, content: '' }, 'File created successfully'],
    ['Write', { file_path: `${dir}/internal/api/totals_handler_test.go`, content: '' }, 'File created successfully'],
    ['Bash', { command: 'gh pr create --draft --fill', description: 'Open a draft PR' }, `https://github.com/${projects[s.project].repo}/pull/${s.pr}`],
  ];
  let t = 20;
  tools.forEach(([name, input, out], i) => {
    const tid = `toolu_demo_${i}`;
    assistant(t, [{ type: 'tool_use', id: tid, name, input }]);
    result(t + 4, tid, out);
    t += 60;
  });
  lines.push({ type: 'pr-link', prNumber: s.pr, prRepository: projects[s.project].repo, prUrl: `https://github.com/${projects[s.project].repo}/pull/${s.pr}`, timestamp: new Date(start + t * 1000).toISOString(), sessionId: id });
  // The running test command: offset so it has been going for about a minute.
  const runningAt = (Date.now() - 68 * 1000 - start) / 1000;
  assistant(runningAt, [{ type: 'tool_use', id: 'toolu_demo_run', name: 'Bash', input: { command: 'go test ./internal/...', description: 'Run the invoices and API tests' } }]);
  write(file, lines.map((l) => JSON.stringify(l)).join('\n') + '\n');
  return id;
}

function startStub() {
  const log = fs.openSync(path.join(ROOT, 'stub.log'), 'a');
  const child = spawn(process.execPath, [path.join(HERE, 'stub-anthropic.mjs'), String(STUB_PORT), path.join(ROOT, 'stub.log')], {
    detached: true, stdio: ['ignore', log, log], env: { PATH: '/usr/bin:/bin' },
  });
  child.unref();
  write(path.join(ROOT, 'stub.pid'), String(child.pid));
}

async function portFree(port) {
  const net = await import('node:net');
  return new Promise((resolve) => {
    const srv = net.createServer().once('error', () => resolve(false)).once('listening', () => srv.close(() => resolve(true)));
    srv.listen(port, '127.0.0.1');
  });
}

const W = 180; // fleet window size: head on top, claude below, shell right
const H = 40;
const HEAD_ROWS = 5;

function createSession(s, created) {
  const dir = projectDir(s.project);
  const head = s.real
    ? `exec ${path.join(BIN, 'claudemux-head')} --session ${uuidFor(s.name)}`
    : `exec ${path.join(FAKE, 'claudemux-head')}`;
  const acct = accounts[s.account];
  const extraEnv = acct.configDir ? ['-e', `CLAUDE_CONFIG_DIR=${expand(acct.configDir)}`] : [];
  if (!created) {
    tmux('-f', path.join(ROOT, 'tmux.conf'), 'new-session', '-d', '-s', s.name, '-x', String(W), '-y', String(H), '-c', dir, ...extraEnv, head);
  } else {
    tmux('new-session', '-d', '-s', s.name, '-x', String(W), '-y', String(H), '-c', dir, ...extraEnv, head);
  }
  const headPane = tmux('display-message', '-p', '-t', `=${s.name}:`, '#{pane_id}');
  const claudePane = tmux('split-window', '-v', '-P', '-F', '#{pane_id}', '-t', headPane, '-c', dir, '-l', String(H - HEAD_ROWS - 1),
    `exec ${path.join(FAKE, 'claude')} ${path.join(SCREENS, `${s.name}.ans`)}`);
  const shellPane = tmux('split-window', '-h', '-P', '-F', '#{pane_id}', '-t', claudePane, '-c', dir, '-l', '30%',
    `exec ${path.join(FAKE, 'zsh')} ${path.join(SCREENS, `${s.name}.shell.ans`)}`);
  tmux('resize-pane', '-t', headPane, '-y', String(HEAD_ROWS));
  tmux('select-pane', '-t', claudePane);
  if (acct.configDir) tmux('set-environment', '-t', s.name, 'CLAUDE_CONFIG_DIR', expand(acct.configDir));
  const size = (pane) => tmux('display-message', '-p', '-t', pane, '#{pane_width} #{pane_height}').split(' ').map(Number);
  const [cw, ch] = size(claudePane);
  write(path.join(SCREENS, `${s.name}.ans`), renderScreen(s.screen, cw, ch));
  const [sw, shh] = size(shellPane);
  write(path.join(SCREENS, `${s.name}.shell.ans`), renderShell(s.project, projects[s.project].branch, sw, shh));
  return { headPane, claudePane };
}

function publish(s, info) {
  const p = projects[s.project];
  const t = `=${s.name}:`;
  const set = (k, v) => tmux('set-option', '-t', t, k, String(v));
  set('@claudemux_account', s.account);
  if (s.real) return;
  set('@claudemux_state', s.state);
  set('@claudemux_state_since', now() - s.since);
  set('@claudemux_context', s.ctx);
  set('@claudemux_summary', s.summary);
  set('@claudemux_prompt', s.prompt);
  set('@claudemux_model', s.model);
  set('@claudemux_color', p.color);
  set('@claudemux_emoji', p.emoji);
  set('@claudemux_description', p.description);
  if (s.pr) set('@claudemux_pr', `${p.repo}#${s.pr}`);
  if (s.priority) set('@claudemux_priority', '1');
  if (s.closing) set('@claudemux_closing', s.closing);
  tmux('rename-window', '-t', t, `${p.emoji} ${s.topic}`);
}

function linkParent(s) {
  const created = tmux('display-message', '-p', '-t', `=${s.parent}:`, '#{session_created}');
  tmux('set-option', '-t', `=${s.name}:`, '@claudemux_parent', s.parent);
  tmux('set-option', '-t', `=${s.name}:`, '@claudemux_parent_created', created);
}

// deferSession runs the real `claudemux-head defer`, the command the handoff
// skill runs, from inside the session's head pane.
function deferSession(s, headPane) {
  const tmuxEnv = tmux('display-message', '-p', '-t', headPane, '#{socket_path},#{pid},0');
  sh(path.join(BIN, 'claudemux-head'), ['defer', '--wait-on', s.defer.on, '--reason', s.defer.reason], {
    env: demoEnv({ TMUX: tmuxEnv, TMUX_PANE: headPane }),
  });
}

export async function up() {
  if (tmuxQuiet('has-session') !== null) throw new Error(`a tmux server is already running on -L ${SOCK}; run down first`);
  for (const port of [WEB_PORT, STUB_PORT]) {
    if (!(await portFree(port))) throw new Error(`127.0.0.1:${port} is in use`);
  }
  down({ quiet: true });
  fs.mkdirSync(ROOT, { recursive: true });
  write(path.join(ROOT, MARKER), 'claudemux demo dir; `node scripts/demo/demo.mjs down` deletes it\n');
  fs.mkdirSync(path.join(ROOT, 'tmux'), { recursive: true, mode: 0o700 });
  fs.mkdirSync(SCREENS, { recursive: true });

  console.log(`demo: building into ${BIN}`);
  buildBinaries();
  writeShims();
  writeConfig();
  writeProjects();
  writeAccountsAndMeters();
  writePRCache();
  writeSleepers();
  writeClosed();
  for (const s of sessions) if (s.real) writeTranscript(s);
  startStub();
  write(path.join(ROOT, 'tmux.conf'), [
    'set -g default-terminal tmux-256color',
    'set -g status off',
    'set -g remain-on-exit on',
    'set -g history-limit 2000',
    'set -g escape-time 0',
    'set -g pane-border-lines single',
    `set -g pane-border-style fg=colour${LIGHT ? 250 : 238}`,
    `set -g pane-active-border-style fg=colour${LIGHT ? 250 : 238}`,
    'setw -g automatic-rename off',
    '',
  ].join('\n'));

  const panes = {};
  sessions.forEach((s, i) => {
    panes[s.name] = createSession(s, i > 0);
    publish(s, panes[s.name]);
  });
  for (const s of sessions) if (s.parent) linkParent(s);
  for (const s of sessions) if (s.defer) deferSession(s, panes[s.name].headPane);

  tmux('new-session', '-d', '-s', 'switchboard', '-x', '170', '-y', '46', '-c', HOME, `exec ${path.join(BIN, 'claudemux-head')} switchboard`);
  console.log(`demo: up. tmux -L ${SOCK}; web ${webURL}/ ; remote ${webURL}/remote#token=${TOKEN}`);
}

// ---------------------------------------------------------------- main

const cmd = process.argv[2];
if (import.meta.url === `file://${process.argv[1]}`) {
  try {
    if (cmd === 'up') await up();
    else if (cmd === 'down') down();
    else if (cmd === 'shoot') await (await import('./shoot.mjs')).shoot();
    else if (cmd === 'all') {
      // One process per theme: the palettes are fixed when modules load.
      for (const theme of ['dark', 'light']) {
        for (const step of ['down', 'up', 'shoot', 'down']) {
          execFileSync(process.execPath, [fileURLToPath(import.meta.url), step], {
            stdio: 'inherit', env: { ...process.env, CLAUDEMUX_DEMO_THEME: theme },
          });
        }
      }
    } else {
      console.error('usage: demo.mjs up | shoot | down | all');
      process.exit(2);
    }
  } catch (e) {
    console.error(`demo: ${e.message}`);
    process.exit(1);
  }
}
