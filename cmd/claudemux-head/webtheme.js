// webtheme.js: the pages' colour scheme, spliced into the <head> of
// webpage.html and webremote.html (webtheme.go) so it runs before the first
// paint. The choice is auto (follow the system), light or dark, kept in
// localStorage under one key, so the fleet page and the remote share it.
// The resolved scheme goes on <html data-theme="light|dark">, which is all
// the stylesheets read; <html data-theme-pref> carries the choice itself.
(() => {
  'use strict';
  const KEY = 'claudemux.theme';
  const PREFS = ['auto', 'light', 'dark'];
  const mq = window.matchMedia ? matchMedia('(prefers-color-scheme: light)') : null;
  const read = () => { try { return localStorage.getItem(KEY); } catch (_) { return null; } };
  let pref = PREFS.includes(read()) ? read() : 'auto';
  const resolved = () => pref === 'auto' ? (mq && mq.matches ? 'light' : 'dark') : pref;
  const listeners = [];
  function apply() {
    const root = document.documentElement;
    const t = resolved();
    root.dataset.theme = t;
    root.dataset.themePref = pref;
    // The browser chrome (iOS status bar, Android toolbar) follows the page.
    const meta = document.querySelector('meta[name="theme-color"]');
    if (meta) meta.content = getComputedStyle(root).getPropertyValue('--theme-color').trim() || (t === 'light' ? '#f6f7f9' : '#0e1116');
    listeners.forEach(f => f(t, pref));
  }
  window.claudemuxTheme = {
    get pref() { return pref; },
    get theme() { return resolved(); },
    // cycle steps auto -> light -> dark -> auto and returns the new choice.
    cycle() {
      pref = PREFS[(PREFS.indexOf(pref) + 1) % PREFS.length];
      try { if (pref === 'auto') localStorage.removeItem(KEY); else localStorage.setItem(KEY, pref); } catch (_) {}
      apply();
      return pref;
    },
    onChange(f) { listeners.push(f); },
  };
  if (mq) {
    const follow = () => { if (pref === 'auto') apply(); };
    if (mq.addEventListener) mq.addEventListener('change', follow); else if (mq.addListener) mq.addListener(follow);
  }
  // Another tab (the fleet page, say) changed the choice.
  window.addEventListener('storage', e => {
    if (e.key !== KEY) return;
    pref = PREFS.includes(e.newValue) ? e.newValue : 'auto';
    apply();
  });
  apply();
  // The meta's colour comes from the stylesheet, which is parsed after this
  // script: set it again once it is.
  document.addEventListener('DOMContentLoaded', apply, { once: true });
})();
