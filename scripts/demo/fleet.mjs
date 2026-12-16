// The demo fleet: every project, session, account, PR and canned model reply
// the demo shows. All of it is invented. Nothing here may name a real person,
// company, host or repository — the screenshots it produces are committed to
// a public repo.

export const accounts = {
  // work is the default account and is maxed out (5h window at 100%), so the
  // new-session picker preselects personal and says "(default maxed)".
  work: { color: 'blue', configDir: '~/.claude-accounts/work', fiveHour: 100, sevenDay: 71, fiveResetMin: 74, sevenResetH: 52 },
  personal: { color: 'magenta', configDir: '', fiveHour: 34, sevenDay: 22, fiveResetMin: 186, sevenResetH: 101 },
};
export const defaultAccount = 'work';

// Projects live at ~/Projects/<name> inside the demo HOME. color is the
// project color (tmux status, tab, lobby name tint); emoji its badge.
export const projects = {
  'acme-api': { color: '4f8cff', emoji: '🚀', description: 'Public REST API', repo: 'acme-corp/acme-api', branch: 'feat/region-backfill' },
  'billing-service': { color: '3fb950', emoji: '💳', description: 'Invoices and payments', repo: 'acme-corp/billing-service', branch: 'feat/invoice-totals' },
  'docs-site': { color: 'a371f7', emoji: '📚', description: 'Developer docs', repo: 'acme-corp/docs-site', branch: 'docs/v2-quickstart' },
  'mobile-app': { color: 'f0883e', emoji: '📱', description: 'iOS and Android app', repo: 'acme-corp/mobile-app', branch: 'feat/push-notifications' },
  'web-dashboard': { color: 'db61a2', emoji: '📊', description: 'Customer dashboard', repo: 'acme-corp/web-dashboard', branch: 'feat/revenue-chart' },
  'infra': { color: '39c5cf', emoji: '🌐', description: 'Terraform and CI', repo: 'acme-corp/infra', branch: 'chore/vpc-endpoints' },
  'data-pipeline': { color: 'd29922', emoji: '🧪', description: 'Event ingestion', repo: 'acme-corp/data-pipeline', branch: 'fix/dedupe-events' },
  'auth-service': { color: 'e5534b', emoji: '🔐', description: 'Login and tokens', repo: 'acme-corp/auth-service', branch: 'feat/token-rotation' },
};

// PR status as the shared cache holds it (prstatus.go's PRStatus).
export const prs = {
  'acme-corp/acme-api#311': { state: 'OPEN', draft: true, checks: 'pass', mergeable: 'MERGEABLE', headRef: 'feat/region-backfill' },
  'acme-corp/billing-service#482': { state: 'OPEN', checks: 'pending', review: 'REVIEW_REQUIRED', mergeable: 'MERGEABLE', headRef: 'feat/invoice-totals' },
  'acme-corp/docs-site#57': { state: 'OPEN', checks: 'pass', review: 'APPROVED', mergeable: 'MERGEABLE', headRef: 'docs/v2-quickstart' },
  'acme-corp/mobile-app#1204': { state: 'OPEN', checks: 'fail', review: 'CHANGES_REQUESTED', mergeable: 'MERGEABLE', headRef: 'feat/push-notifications' },
  'acme-corp/data-pipeline#96': { state: 'MERGED', checks: 'pass', review: 'APPROVED', headRef: 'fix/dedupe-events' },
};

// sessions, in creation order (a handoff parent before its child). since is
// seconds in the current state; ctx the context percentage. A session with
// real: true runs the real claudemux-head against a fabricated transcript;
// the rest run a stand-in head and have their state published by the script.
export const sessions = [
  {
    name: 'acme-api', project: 'acme-api', account: 'personal', model: 'claude-opus-5',
    state: 'Awaiting', since: 95, ctx: 38, priority: true, pr: 311,
    topic: 'backfill account regions',
    summary: 'waiting to run the region backfill migration on staging',
    prompt: 'add a migration that backfills accounts.region from the billing address, then run it on staging',
    screen: 'permitBash',
  },
  {
    name: 'docs-site', project: 'docs-site', account: 'personal', model: 'claude-sonnet-5',
    state: 'Idle', since: 260, ctx: 54, pr: 57,
    topic: 'v2 client quickstart',
    summary: 'quickstart rewritten for the v2 client; PR approved and green',
    prompt: 'rewrite the quickstart for the v2 client and fix whatever the link checker flags',
    screen: 'idleDocs',
  },
  {
    name: 'mobile-app', project: 'mobile-app', account: 'work', model: 'claude-opus-5',
    state: 'Asking', since: 48, ctx: 61, pr: 1204,
    topic: 'push notification opt-in',
    summary: 'asking which push provider to standardize on',
    prompt: 'reviewers want one push provider instead of two. consolidate and fix the failing iOS test',
    screen: 'askProvider',
  },
  {
    name: 'web-dashboard', project: 'web-dashboard', account: 'work', model: 'claude-opus-5',
    state: 'Idle', since: 540, ctx: 47,
    topic: 'revenue chart',
    summary: 'handed the invoice totals endpoint to billing-service',
    prompt: 'add a monthly revenue chart to the overview page',
    defer: { wait: true, on: 'billing-service', reason: 'billing-service: GET /invoices/totals endpoint' },
    screen: 'idleHandoff',
  },
  {
    name: 'billing-service', project: 'billing-service', account: 'work', model: 'claude-opus-5',
    real: true, parent: 'web-dashboard', pr: 482,
    topic: 'invoice totals endpoint',
    summary: 'running the handler tests for GET /invoices/totals',
    prompt: 'web-dashboard needs GET /invoices/totals?month=YYYY-MM. add it with tests and open a PR',
    screen: 'workingTests',
  },
  {
    name: 'infra', project: 'infra', account: 'personal', model: 'claude-opus-5',
    state: 'Thinking', since: 34, ctx: 22,
    topic: 'private VPC endpoints',
    summary: 'planning S3 and ECR endpoints for the private subnets',
    prompt: 'add VPC endpoints for S3 and ECR so the private subnets stop going through NAT',
    screen: 'thinkingInfra',
  },
  {
    name: 'acme-api-2', project: 'acme-api', account: 'work', model: 'claude-sonnet-5',
    state: 'Tool:Edit', since: 12, ctx: 29,
    topic: 'per-key rate limiting',
    summary: 'adding a token bucket limiter to the API middleware',
    prompt: 'rate limit by API key: 100 req/min default, configurable per plan',
    screen: 'editLimiter',
  },
  {
    name: 'data-pipeline', project: 'data-pipeline', account: 'personal', model: 'claude-sonnet-5',
    state: 'Asking', since: 21, ctx: 73, closing: 'wrapup', pr: 96,
    topic: 'dedupe replayed events',
    summary: '/done: confirming branch cleanup',
    prompt: '/done',
    screen: 'doneConfirm',
  },
];

// A sleeping session: deferred and shut down, kept as a record only.
export const sleepers = [
  {
    name: 'auth-service', project: 'auth-service', account: 'work', model: 'claude-opus-5',
    topic: 'refresh token rotation', ctx: 44, sleptMin: 190,
    summary: 'rotation done; blocked on the security review',
    reason: 'security review of the token rotation design',
  },
];

// Sessions closed on purpose, for the lobby's reopen picker (u).
export const closed = [
  { name: 'docs-site-2', project: 'docs-site', account: 'personal', topic: 'search index rebuild', closedMin: 42 },
  { name: 'auth-service-2', project: 'auth-service', account: 'work', topic: 'session cookie flags', closedMin: 205 },
  { name: 'mobile-app-2', project: 'mobile-app', account: 'work', topic: 'crash on deep links', closedMin: 1560 },
  { name: 'infra-2', project: 'infra', account: 'personal', topic: 'CI cache for Go builds', closedMin: 4400 },
];

// Canned model replies for the localhost stub, keyed by tool name. match is
// a substring of the request prompt; the first entry that matches wins.
export const stubReplies = {
  // Fleet headline (web status page).
  headline: [
    { match: '', input: { text: 'Shipping the invoice totals endpoint for the revenue chart; acme-api and mobile-app are waiting on you.' } },
  ],
  // Phone/desktop remote suggested replies.
  suggest: [
    { match: 'backfill', input: { replies: [
      { label: 'Yes, run it', key: '1' },
      { label: 'No', key: '3' },
    ] } },
    { match: 'quickstart', input: { replies: [
      { label: 'Merge it', text: 'Squash-merge PR #57 and delete the branch' },
      { label: 'Update API reference', text: 'Also move the API reference examples to the v2 client' },
      { label: 'Add changelog entry', text: 'Add a changelog entry for the new quickstart first' },
    ] } },
    { match: 'push provider', input: { replies: [
      { label: 'Firebase', key: '1' },
      { label: 'OneSignal', key: '2' },
    ] } },
    { match: '', input: { replies: [
      { label: 'Continue', text: 'Continue with the plan' },
    ] } },
  ],
  // Glasses suggestions (one per line).
  suggest_replies: [
    { match: '', input: { text: 'Squash-merge PR #57 and delete the branch\nAlso update the API reference examples' } },
  ],
  // Per-session head summary (topic / now / tab).
  summarize: [
    { match: 'invoices/totals', input: {
      topic: 'GET /invoices/totals endpoint for the dashboard revenue chart',
      now: 'running the handler and repository tests',
      tab: 'invoice totals endpoint',
    } },
    { match: '', input: { topic: 'working on the task', now: 'working', tab: 'working' } },
  ],
};
