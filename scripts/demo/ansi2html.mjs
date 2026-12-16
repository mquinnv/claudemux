// ANSI (tmux capture-pane -e) to HTML, styled as a terminal window, for
// screenshots. Panes are parsed into a cell grid and composited at their
// tmux offsets with pane borders between them, so a whole tmux window can be
// drawn the way a terminal would show it. Every non-ASCII glyph sits in a
// fixed-width box so box drawing, gauges and emoji stay on the column grid
// whatever font the browser falls back to.

import { LIGHT, TERM_BG, TERM_FG } from './env.mjs';

const PALETTE16 = LIGHT ? [
  '#24292f', '#cf222e', '#116329', '#7d4e00', '#0969da', '#8250df', '#1b7c83', '#6e7781',
  '#57606a', '#a40e26', '#1a7f37', '#633c01', '#218bff', '#a475f9', '#3192aa', '#8c959f',
] : [
  '#1b1f24', '#ff7b72', '#3fb950', '#d29922', '#58a6ff', '#bc8cff', '#39c5cf', '#c9d1d9',
  '#6e7681', '#ffa198', '#56d364', '#e3b341', '#79c0ff', '#d2a8ff', '#56d4dd', '#f0f6fc',
];
const DEFAULT_FG = TERM_FG;
export const DEFAULT_BG = TERM_BG;
const BORDER = LIGHT ? '#d0d7de' : '#30363d';
const CHROME = LIGHT
  ? { bar: '#f0f2f5', line: '#d8dee4', title: '#57606a', ring: 'rgba(0,0,0,.12)', shadow: 'rgba(0,0,0,.18)' }
  : { bar: '#1c2128', line: '#2a3038', title: '#9aa4ae', ring: 'rgba(255,255,255,.08)', shadow: 'rgba(0,0,0,.35)' };

function color256(n) {
  if (n < 16) return PALETTE16[n];
  if (n < 232) {
    const i = n - 16;
    const steps = [0, 95, 135, 175, 215, 255];
    const r = steps[Math.floor(i / 36)];
    const g = steps[Math.floor(i / 6) % 6];
    const b = steps[i % 6];
    return `rgb(${r},${g},${b})`;
  }
  const v = 8 + (n - 232) * 10;
  return `rgb(${v},${v},${v})`;
}

// cellWidth: 2 for emoji presentation and East Asian wide glyphs.
const WIDE = /\p{Emoji_Presentation}|[ᄀ-ᅟ⺀-꓏가-힣豈-﫿︰-﹏＀-｠￠-￦]/u;
const graphemes = new Intl.Segmenter('en', { granularity: 'grapheme' });
function cellWidth(g) {
  if (g.includes('️') || WIDE.test(g)) return 2;
  return 1;
}

// parse turns one pane's capture into rows of cells {ch, st, w}; st is a
// style object, w the cell width (a wide glyph is followed by a w=0 cell).
export function parse(text, width, height) {
  const rows = [];
  let st = {};
  for (const line of text.replace(/\n$/, '').split('\n').slice(0, height)) {
    const row = [];
    const re = /\x1b\[([0-9;:]*)m|\x1b\][^\x07]*\x07|\x1b[()][A-Z0-9]/gy;
    let i = 0;
    const plain = (s) => {
      for (const { segment } of graphemes.segment(s)) {
        if (segment === '\r') continue;
        const w = cellWidth(segment);
        row.push({ ch: segment, st, w });
        if (w === 2) row.push({ ch: '', st, w: 0 });
      }
    };
    while (i < line.length) {
      const esc = line.indexOf('\x1b', i);
      if (esc < 0) { plain(line.slice(i)); break; }
      plain(line.slice(i, esc));
      re.lastIndex = esc;
      const m = re.exec(line);
      if (!m) { i = esc + 1; continue; }
      if (m[1] !== undefined) st = applySGR(st, m[1]);
      i = re.lastIndex;
    }
    while (row.length < width) row.push({ ch: ' ', st: {}, w: 1 });
    rows.push(row.slice(0, width));
  }
  while (rows.length < height) rows.push(Array.from({ length: width }, () => ({ ch: ' ', st: {}, w: 1 })));
  return rows;
}

function applySGR(prev, params) {
  const st = { ...prev };
  const p = params === '' ? [0] : params.split(/[;:]/).map((x) => (x === '' ? 0 : Number(x)));
  for (let i = 0; i < p.length; i++) {
    const n = p[i];
    if (n === 0) { for (const k of Object.keys(st)) delete st[k]; }
    else if (n === 1) st.bold = true;
    else if (n === 2) st.dim = true;
    else if (n === 3) st.italic = true;
    else if (n === 4) st.underline = true;
    else if (n === 7) st.reverse = true;
    else if (n === 9) st.strike = true;
    else if (n === 22) { delete st.bold; delete st.dim; }
    else if (n === 23) delete st.italic;
    else if (n === 24) delete st.underline;
    else if (n === 27) delete st.reverse;
    else if (n === 29) delete st.strike;
    else if (n >= 30 && n <= 37) st.fg = PALETTE16[n - 30];
    else if (n >= 90 && n <= 97) st.fg = PALETTE16[n - 90 + 8];
    else if (n >= 40 && n <= 47) st.bg = PALETTE16[n - 40];
    else if (n >= 100 && n <= 107) st.bg = PALETTE16[n - 100 + 8];
    else if (n === 39) delete st.fg;
    else if (n === 49) delete st.bg;
    else if (n === 38 || n === 48) {
      const key = n === 38 ? 'fg' : 'bg';
      if (p[i + 1] === 5) { st[key] = color256(p[i + 2]); i += 2; }
      else if (p[i + 1] === 2) {
        // 38;2;r;g;b or 38:2::r:g:b (empty colorspace id)
        let j = i + 2;
        if (p.length - j >= 4 && params.includes('::')) j += 1;
        st[key] = `rgb(${p[j]},${p[j + 1]},${p[j + 2]})`;
        i = j + 2;
      }
    }
  }
  return st;
}

const esc = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');

function css(st) {
  let fgc = st.fg || DEFAULT_FG;
  let bgc = st.bg || '';
  if (st.reverse) { [fgc, bgc] = [bgc || DEFAULT_BG, fgc]; }
  const out = [];
  // Faint text fades its colour only. Opacity would fade the cell's
  // background too, and a faint run on a popup would show as a lighter patch.
  if (st.dim) out.push(`color:color-mix(in srgb,${fgc} 60%,transparent)`);
  else if (fgc !== DEFAULT_FG) out.push(`color:${fgc}`);
  // background-color, not the shorthand: a vertical rule's line is its
  // background-image (.vb), which the shorthand would erase.
  if (bgc) out.push(`background-color:${bgc}`);
  if (st.bold) out.push('font-weight:700');
  if (st.italic) out.push('font-style:italic');
  if (st.underline || st.strike) out.push(`text-decoration:${st.underline ? 'underline' : ''} ${st.strike ? 'line-through' : ''}`);
  return out.join(';');
}

// rowsToHTML renders a cell grid; runs of same-styled ASCII share a span.
export function rowsToHTML(rows) {
  return rows.map((row) => {
    let html = '';
    let run = '';
    let runCss = null;
    const flush = () => {
      if (run) html += runCss ? `<span style="${runCss}">${esc(run)}</span>` : esc(run);
      run = '';
    };
    for (const c of row) {
      if (c.w === 0) continue;
      const k = css(c.st);
      if (/^[\x20-\x7e]$/.test(c.ch)) {
        if (k !== runCss) { flush(); runCss = k; }
        run += c.ch;
      } else {
        flush();
        runCss = null;
        // A vertical rule is drawn as a full-height line, so pane borders
        // and boxes stay unbroken across the line spacing.
        if (c.ch === '│') {
          html += `<span class="w1 vb"${k ? ` style="${k}"` : ''}></span>`;
          continue;
        }
        const cls = c.w === 2 ? 'w2' : 'w1';
        html += `<span class="${cls}"${k ? ` style="${k}"` : ''}>${esc(c.ch)}</span>`;
      }
    }
    flush();
    return `<div class="ln">${html || ' '}</div>`;
  }).join('');
}

const blankCell = (c) => (c.ch === ' ' || c.ch === '') && !c.st.bg && !c.st.reverse;

// trimRows drops trailing rows with nothing drawn on them, keeping one.
export function trimRows(rows) {
  let n = rows.length;
  while (n > 1 && rows[n - 1].every(blankCell) && rows[n - 2].every(blankCell)) n--;
  return rows.slice(0, n);
}

// composite lays panes ({left, top, width, height, text}) into one window
// grid and draws tmux-style borders in the gaps between them.
export function composite(panes, width, height, borderColor = BORDER) {
  const blank = () => ({ ch: ' ', st: {}, w: 1 });
  const grid = Array.from({ length: height }, () => Array.from({ length: width }, blank));
  const owned = Array.from({ length: height }, () => new Array(width).fill(false));
  for (const p of panes) {
    const rows = parse(p.text, p.width, p.height);
    rows.forEach((row, y) => row.forEach((c, x) => {
      if (p.top + y < height && p.left + x < width) {
        grid[p.top + y][p.left + x] = c;
        owned[p.top + y][p.left + x] = true;
      }
    }));
  }
  const bst = { fg: borderColor };
  const free = (x, y) => y >= 0 && y < height && x >= 0 && x < width && !owned[y][x];
  for (let y = 0; y < height; y++) {
    for (let x = 0; x < width; x++) {
      if (owned[y][x]) continue;
      const up = free(x, y - 1); const dn = free(x, y + 1);
      const lf = free(x - 1, y); const rt = free(x + 1, y);
      let ch = '─';
      if ((up || dn) && !(lf || rt)) ch = '│';
      else if (up && dn && lf && rt) ch = '┼';
      else if (dn && lf && rt) ch = '┬';
      else if (up && lf && rt) ch = '┴';
      else if (up && dn && rt) ch = '├';
      else if (up && dn && lf) ch = '┤';
      grid[y][x] = { ch, st: bst, w: 1 };
    }
  }
  return grid;
}

// page wraps rendered rows in a terminal window with a title bar.
export function page(rowsHTML, { title = '', fontSize = 13 } = {}) {
  return `<!doctype html><html><head><meta charset="utf-8"><style>
  html,body{margin:0;background:transparent}
  body{padding:28px;display:inline-block}
  .win{background:${DEFAULT_BG};border-radius:10px;box-shadow:0 18px 50px ${CHROME.shadow},0 0 0 1px ${CHROME.ring};overflow:hidden;display:inline-block}
  .bar{height:34px;display:flex;align-items:center;padding:0 14px;background:${CHROME.bar};border-bottom:1px solid ${CHROME.line};position:relative}
  .dot{width:12px;height:12px;border-radius:50%;margin-right:8px}
  .t{position:absolute;left:0;right:0;text-align:center;font:600 12.5px -apple-system,system-ui,sans-serif;color:${CHROME.title};pointer-events:none}
  .term{padding:12px 14px 14px;font-family:Menlo,"SF Mono",ui-monospace,monospace;font-size:${fontSize}px;line-height:1.3;color:${DEFAULT_FG};white-space:pre}
  .ln{height:1.3em}
  /* Full-height cells, so a background fills the line spacing too. */
  .ln>span{display:inline-block;height:1.3em;vertical-align:top}
  .w1,.w2{display:inline-block;text-align:center;overflow:visible;vertical-align:top}
  .w1{width:1ch}.w2{width:2ch}
  .vb{height:1.3em;background:linear-gradient(currentColor,currentColor) center/1px 100% no-repeat}
  </style></head><body><div class="win"><div class="bar">
  <span class="dot" style="background:#ff5f57"></span><span class="dot" style="background:#febc2e"></span><span class="dot" style="background:#28c840"></span>
  <span class="t">${esc(title)}</span></div><div class="term">${rowsHTML}</div></div></body></html>`;
}
