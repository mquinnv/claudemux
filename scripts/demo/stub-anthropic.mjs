// A stand-in for the Anthropic Messages API, bound to 127.0.0.1 only. The
// demo points claudemux at it with ANTHROPIC_BASE_URL, so the summaries,
// the fleet headline and the remote's suggested replies all come from the
// canned answers in fleet.mjs. It never forwards anything anywhere.
//
//   node stub-anthropic.mjs <port> <log-file>

import http from 'node:http';
import fs from 'node:fs';
import { stubReplies } from './fleet.mjs';

const port = Number(process.argv[2]);
const logFile = process.argv[3];
const log = (msg) => logFile && fs.appendFileSync(logFile, `${new Date().toISOString()} ${msg}\n`);

function promptText(body) {
  const parts = [];
  for (const m of body.messages ?? []) {
    if (typeof m.content === 'string') parts.push(m.content);
    else for (const c of m.content ?? []) if (c.type === 'text') parts.push(c.text);
  }
  return parts.join('\n');
}

const server = http.createServer((req, res) => {
  let raw = '';
  req.on('data', (d) => { raw += d; });
  req.on('end', () => {
    if (req.method !== 'POST' || !req.url.startsWith('/v1/messages')) {
      res.writeHead(404, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ type: 'error', error: { type: 'not_found_error', message: 'demo stub' } }));
      return;
    }
    let body;
    try { body = JSON.parse(raw); } catch { body = {}; }
    const toolName = body.tool_choice?.name ?? body.tools?.[0]?.name ?? '';
    const text = promptText(body);
    const entry = (stubReplies[toolName] ?? []).find((e) => text.includes(e.match));
    log(`${toolName} -> ${entry ? JSON.stringify(entry.match) : 'no match'}`);
    if (!entry) {
      res.writeHead(400, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ type: 'error', error: { type: 'invalid_request_error', message: `demo stub has no reply for tool ${toolName}` } }));
      return;
    }
    res.writeHead(200, { 'content-type': 'application/json', 'request-id': 'req_demo' });
    res.end(JSON.stringify({
      id: 'msg_demo',
      type: 'message',
      role: 'assistant',
      model: body.model ?? 'claude-haiku-4-5',
      content: [{ type: 'tool_use', id: 'toolu_demo', name: toolName, input: entry.input }],
      stop_reason: 'tool_use',
      stop_sequence: null,
      usage: { input_tokens: 1, output_tokens: 1 },
    }));
  });
});

server.listen(port, '127.0.0.1', () => log(`listening on 127.0.0.1:${port}`));
