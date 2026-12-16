// Pre-rendered Claude Code screens for the demo's stand-in claude panes.
// The escape sequences and glyphs follow the captured fixtures under
// cmd/claudemux-head/testdata (dialog_*_ansi.txt, prompt_*.txt), so the
// remote's pane parser reads these the way it reads a real claude pane.

import { LIGHT } from './env.mjs';

const ESC = '\x1b[';
const fg = (n) => `${ESC}38;5;${n}m`;
const rgb = (r, g, b) => `${ESC}38;2;${r};${g};${b}m`;
const RESET = `${ESC}0m`;
const FG0 = `${ESC}39m`;
const BOLD = `${ESC}1m`;
const DIM = `${ESC}2m`;
// Claude Code's light theme on a light terminal, its dark one otherwise.
const GREY = LIGHT ? fg(241) : fg(246);
const WHITE = LIGHT ? fg(16) : fg(231);
const ACCENT = LIGHT ? rgb(87, 105, 247) : fg(153);
const ORANGE = rgb(215, 119, 87);
const GREEN = LIGHT ? rgb(44, 122, 57) : rgb(78, 186, 101);
const RED = LIGHT ? rgb(171, 43, 63) : rgb(255, 107, 128);
const YELLOW = LIGHT ? rgb(150, 108, 30) : fg(220);
const RULE = LIGHT ? fg(247) : fg(244);
const DASH = LIGHT ? fg(250) : fg(239);
const PROMPT_BG = `${ESC}48;5;${LIGHT ? 254 : 237}m`;
const CHIP = LIGHT ? `${fg(231)}${ESC}48;2;87;105;247m` : `${fg(16)}${ESC}48;5;153m`;

// wrap breaks text into lines of at most width cells (ASCII text only).
function wrap(text, width) {
  const out = [];
  let line = '';
  for (const word of text.split(/\s+/)) {
    if (!word) continue;
    if (line && line.length + 1 + word.length > width) {
      out.push(line);
      line = word;
    } else {
      line = line ? `${line} ${word}` : word;
    }
  }
  if (line) out.push(line);
  return out;
}

// Conversation blocks. Each returns an array of lines (escape codes allowed).
const user = (w, text) => {
  const lines = wrap(text, w - 4);
  return [
    `${GREY}${PROMPT_BG}❯ ${WHITE}${lines[0]}${FG0}${ESC}49m`,
    ...lines.slice(1).map((l) => `  ${WHITE}${l}${FG0}`),
    '',
  ];
};
const say = (w, text) => {
  const lines = wrap(text, w - 4);
  return [`${WHITE}⏺${FG0} ${lines[0]}`, ...lines.slice(1).map((l) => `  ${l}`), ''];
};
const tool = (name, arg, result, ok = true) => {
  const out = [`${ok ? GREEN : RED}⏺${FG0} ${BOLD}${name}${RESET}(${arg})`];
  result.forEach((r, i) => out.push(`  ${GREY}${i === 0 ? '⎿  ' : '   '}${r}${FG0}`));
  out.push('');
  return out;
};
const done = (text) => [`${GREY}✻ ${text}${FG0}`, ''];
const spinner = (verb, detail) => [`${ORANGE}✻ ${verb}…${FG0} ${GREY}(${detail})${FG0}`, ''];

// The idle prompt box, as in prompt_normal.txt.
function promptBox(w, placeholder) {
  const rule = `${RULE}${'─'.repeat(w)}`;
  const effort = '◐ medium · /effort';
  return [
    `${' '.repeat(Math.max(0, w - effort.length - 2))}${GREY}${effort}${FG0}`,
    rule,
    `${FG0}❯ ${placeholder ? `${DIM}${placeholder}${RESET}` : ''}`,
    rule,
    '',
    `${FG0}  ${YELLOW}⏵⏵ auto mode on${GREY} (shift+tab to cycle) · ← for agents${FG0}`,
  ];
}

// The permission dialog, as in dialog_permit_bash_ansi.txt.
function permitBash(w, title, desc, command, options) {
  const out = [
    `${ACCENT}${'─'.repeat(w)}`,
    `${FG0} ${BOLD}${ACCENT}${title}${RESET}`,
    ` ${GREY}${desc}${FG0}`,
    `${DASH}${'╌'.repeat(w)}`,
    `${FG0} ${command}`,
    `${DASH}${'╌'.repeat(w)}`,
    `${FG0} Do you want to proceed?`,
  ];
  options.forEach((o, i) => {
    const mark = i === 0 ? `${ACCENT}❯${FG0}` : ' ';
    const label = i === 0 ? `${ACCENT}${o}${FG0}` : `${FG0}${o}`;
    out.push(` ${mark} ${GREY}${i + 1}. ${label}`);
  });
  out.push('', ` ${GREY}Esc to cancel · Tab to amend${FG0}`);
  return out;
}

// The AskUserQuestion dialog, as in dialog_ask_single_ansi.txt.
function ask(w, header, question, options) {
  const out = [
    `${GREY}${ESC}49m${'─'.repeat(w)}`,
    `${CHIP} ☐ ${header} ${FG0}${ESC}49m`,
    '',
    `${BOLD}${WHITE}${question}${RESET}`,
    '',
  ];
  options.forEach(([label, desc], i) => {
    const mark = i === 0 ? `${ACCENT}❯${FG0}` : ' ';
    const l = i === 0 ? `${ACCENT}${label}${FG0}` : label;
    out.push(`${mark} ${GREY}${i + 1}.${FG0} ${l}`);
    out.push(`     ${GREY}${desc}${FG0}`);
  });
  out.push(`  ${GREY}${options.length + 1}. Type something.${FG0}`);
  out.push(`${GREY}${'─'.repeat(w)}`);
  out.push(`${FG0}  ${options.length + 2}. Chat about this`);
  out.push('');
  out.push(`${GREY}Enter to select · ↑/↓ to navigate · Esc to cancel${FG0}`);
  return out;
}

// Earlier turns, scrolled mostly off the top of each pane.
const earlier = {
  permitBash: (w) => [
    ...user(w, 'why do the region filters return nothing for older accounts?'),
    ...say(w, 'Accounts created before March have no region set: the column was added later and never backfilled, so the filter skips them.'),
    ...done('Worked for 48s'),
  ],
  idleDocs: (w) => [
    ...user(w, 'which pages still show the v1 client?'),
    ...tool('Grep', '"acme.Client(" in docs', ['Found 11 files']),
    ...say(w, 'Eleven pages still construct the v1 client, most of them under getting-started/ and guides/auth.'),
    ...done('Worked for 31s'),
  ],
  askProvider: (w) => [
    ...user(w, 'what did the reviewers flag on #1204?'),
    ...say(w, 'Two things: shipping both Firebase and OneSignal doubles the permission prompts, and PushTests fails on iOS cold start.'),
    ...done('Worked for 22s'),
  ],
  idleHandoff: (w) => [
    ...user(w, 'where does the overview page get its numbers?'),
    ...say(w, 'From /dashboard/summary, which only returns this month\'s totals; there is no per-month history yet.'),
    ...done('Worked for 19s'),
  ],
  workingTests: (w) => [
    ...user(w, 'how are invoice amounts stored?'),
    ...tool('Read', 'internal/invoices/model.go', ['Read 58 lines']),
    ...say(w, 'Amounts are integer cents with a currency code per invoice, so totals have to be grouped by currency rather than summed across the board.'),
    ...done('Worked for 24s'),
  ],
  thinkingInfra: (w) => [
    ...user(w, 'how much are we paying for NAT this month?'),
    ...tool('Bash', 'aws ce get-cost-and-usage --granularity MONTHLY ...', ['NatGateway-Bytes: 1,912 GB', '… +12 lines (ctrl+o to expand)']),
    ...say(w, 'Most of the NAT traffic is image pulls from ECR and reads from S3, both of which can go through VPC endpoints instead.'),
    ...done('Worked for 1m 05s'),
  ],
  editLimiter: (w) => [
    ...user(w, 'how are API keys loaded per request right now?'),
    ...tool('Read', 'src/auth/apiKey.ts', ['Read 97 lines']),
    ...say(w, 'The auth middleware resolves the key to an account and plan and stores both on the request context, so a limiter can key on the API key and read limits from the plan.'),
    ...done('Worked for 27s'),
  ],
  doneConfirm: (w) => [
    ...user(w, 'replayed events still get counted twice when the consumer restarts'),
    ...tool('Update', 'ingest/consumer.py', ['Updated ingest/consumer.py with 18 additions and 4 removals']),
    ...tool('Bash', 'pytest tests/ingest -q', ['42 passed in 3.1s']),
    ...say(w, 'Events are now deduplicated on (source, event_id) with a 24h window before they are counted. PR #96 is merged.'),
    ...done('Worked for 4m 51s'),
  ],
};

const screens = {
  permitBash: (w) => ({
    body: [
      ...user(w, 'add a migration that backfills accounts.region from the billing address, then run it on staging'),
      ...tool('Read', 'src/db/schema.ts', ['Read 214 lines']),
      ...tool('Write', 'migrations/0042_backfill_account_region.sql', ['Wrote 38 lines to migrations/0042_backfill_account_region.sql']),
      ...tool('Bash', 'npm run db:migrate -- --env local', ['Applied 0042_backfill_account_region (1,204 rows updated)', 'Migration complete in 0.8s']),
      ...say(w, 'The migration backfills region for every account with a billing address and leaves the rest NULL. It ran cleanly against the local database. Running it on staging next.'),
      `${FG0}  Run backfill on staging`,
      `  ${GREY}⎿  $ npm run db:migrate -- --env staging${FG0}`,
      '',
    ],
    footer: permitBash(w, 'Bash command', 'Run the region backfill migration on staging', 'npm run db:migrate -- --env staging', [
      'Yes',
      'Yes, and don\'t ask again for npm run db:migrate commands in ~/Projects/acme-api',
      'No',
    ]),
  }),
  idleDocs: (w) => ({
    body: [
      ...user(w, 'rewrite the quickstart for the v2 client and fix whatever the link checker flags'),
      ...tool('Bash', 'npm run check-links', ['14 broken links in 6 files', '… +18 lines (ctrl+o to expand)']),
      ...tool('Update', 'docs/getting-started/quickstart.md', ['Updated docs/getting-started/quickstart.md with 61 additions and 47 removals']),
      ...tool('Bash', 'npm run check-links && npm run build', ['0 broken links', 'Built 212 pages in 9.4s']),
      ...tool('Bash', 'gh pr create --fill', ['https://github.com/acme-corp/docs-site/pull/57']),
      ...say(w, 'The quickstart now uses the v2 client throughout: install, auth with an API key, and a first request with pagination. I fixed the 14 broken links the checker found (mostly moved API reference anchors). PR #57 is approved and CI is green, so it is ready to merge.'),
      ...done('Worked for 6m 12s'),
    ],
    footer: promptBox(w, 'Try "merge the PR"'),
  }),
  askProvider: (w) => ({
    body: [
      ...user(w, 'reviewers want one push provider instead of two. consolidate and fix the failing iOS test'),
      ...tool('Grep', '"registerForPush"', ['Found 9 files']),
      ...tool('Bash', 'npm test -- ios/PushTests', ['FAIL PushTests > registers device token on cold start', '1 failed, 23 passed'], false),
      ...say(w, 'The iOS test fails because both SDKs race to register the device token on cold start. Before I remove one of them: which provider should the app keep?'),
    ],
    footer: ask(w, 'Provider', 'Which push provider should the app standardize on?', [
      ['Firebase Cloud Messaging', 'Already used on Android; one SDK for both platforms'],
      ['OneSignal', 'Keeps the segmentation dashboard marketing uses'],
    ]),
  }),
  idleHandoff: (w) => ({
    body: [
      ...user(w, 'add a monthly revenue chart to the overview page'),
      ...tool('Read', 'src/pages/overview.tsx', ['Read 188 lines']),
      ...tool('Grep', '"invoices" in src/api', ['Found 2 files']),
      ...say(w, 'The chart needs monthly invoice totals, and billing-service has no endpoint for them yet. I handed that to a billing-service session (GET /invoices/totals?month=YYYY-MM) and will wire the chart up as soon as it reports back.'),
      ...done('Worked for 3m 40s'),
    ],
    footer: promptBox(w, ''),
  }),
  workingTests: (w) => ({
    body: [
      ...user(w, 'web-dashboard needs GET /invoices/totals?month=YYYY-MM. add it with tests and open a PR'),
      ...tool('Read', 'internal/invoices/repository.go', ['Read 143 lines']),
      ...tool('Update', 'internal/invoices/repository.go', ['Updated internal/invoices/repository.go with 34 additions']),
      ...tool('Write', 'internal/api/totals_handler.go', ['Wrote 71 lines to internal/api/totals_handler.go']),
      ...tool('Write', 'internal/api/totals_handler_test.go', ['Wrote 96 lines to internal/api/totals_handler_test.go']),
      ...tool('Bash', 'gh pr create --draft --fill', ['https://github.com/acme-corp/billing-service/pull/482']),
      `${ORANGE}⏺${FG0} ${BOLD}Bash${RESET}(go test ./internal/...)`,
      `  ${GREY}⎿  Running…${FG0}`,
      '',
      ...spinner('Running tests', '1m 08s · ↓ 3.2k tokens · esc to interrupt'),
    ],
    footer: promptBox(w, ''),
  }),
  thinkingInfra: (w) => ({
    body: [
      ...user(w, 'add VPC endpoints for S3 and ECR so the private subnets stop going through NAT'),
      ...tool('Read', 'modules/vpc/main.tf', ['Read 256 lines']),
      ...tool('Read', 'modules/vpc/variables.tf', ['Read 88 lines']),
      ...spinner('Planning', '34s · ↓ 1.1k tokens · esc to interrupt'),
    ],
    footer: promptBox(w, ''),
  }),
  editLimiter: (w) => ({
    body: [
      ...user(w, 'rate limit by API key: 100 req/min default, configurable per plan'),
      ...tool('Read', 'src/middleware/index.ts', ['Read 64 lines']),
      ...tool('Write', 'src/middleware/rateLimit.ts', ['Wrote 82 lines to src/middleware/rateLimit.ts']),
      `${ORANGE}⏺${FG0} ${BOLD}Update${RESET}(src/middleware/index.ts)`,
      '',
      ...spinner('Wiring the limiter', '12s · ↓ 640 tokens · esc to interrupt'),
    ],
    footer: promptBox(w, ''),
  }),
  doneConfirm: (w) => ({
    body: [
      `${GREY}${PROMPT_BG}❯ ${WHITE}/done${FG0}${ESC}49m`,
      '',
      ...tool('Bash', 'gh pr view 96 --json state', ['{"state":"MERGED"}']),
      ...say(w, 'PR #96 is merged and the worktree is clean. One thing before I tear the session down:'),
    ],
    footer: ask(w, 'Cleanup', 'Delete the merged branch fix/dedupe-events locally and on origin?', [
      ['Delete both', 'Remove the local branch and the remote one'],
      ['Keep the remote branch', 'Delete only the local branch'],
    ]),
  }),
};

// renderScreen lays a session's screen out for a w x h pane the way a
// scrolled terminal shows it: older lines go off the top and the footer
// (prompt box or dialog) is at the bottom. Exactly h lines, no trailing
// newline, so nothing scrolls when it is printed.
export function renderScreen(kind, w, h) {
  const s = screens[kind](w);
  const lines = [...earlier[kind](w), ...s.body, ...s.footer];
  while (lines.length < h) lines.unshift('');
  return lines.slice(lines.length - h).map((l) => l + RESET).join('\n');
}

// renderShell draws the shell pane beside claude: a prompt after a short
// git status, so the pane reads as a terminal someone has been using.
export function renderShell(project, branch, w, h) {
  const p = `${LIGHT ? fg(26) : fg(39)}${project}${FG0} ${LIGHT ? fg(28) : fg(76)}$${FG0}`;
  const lines = [
    `${p} git status -sb`,
    `## ${GREEN}${branch}${FG0}`,
    `${p} `,
  ];
  while (lines.length < h) lines.push('');
  return lines.slice(0, h).map((l) => l.slice(0, 400) + RESET).join('\n');
}

export const screenKinds = Object.keys(screens);
