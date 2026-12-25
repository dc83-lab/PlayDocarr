#!/usr/bin/env node
// Opens every view of the new-user journey in headless Chrome, on a phone and on a desktop, takes a picture of
// each and checks the word and size budgets of docs/decisions/2026-12-23-one-question-interface.md on what is
// really drawn.
//
//   scripts/demo/run.sh &
//   go run ./scripts/demo -views http://127.0.0.1:8787 -listen 127.0.0.1:8790 &
//   node scripts/demo/journey-shots.mjs http://127.0.0.1:8790 DIR [view…]
//
// Exit 1 when a budget is broken. CHROME names the browser when it is not in its usual place.
import {spawn} from 'node:child_process';
import {mkdirSync, mkdtempSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';

const [base, dir, ...only] = process.argv.slice(2);
if (!dir) { console.error('usage: journey-shots.mjs BASE DIR [view…]; DIR - takes no pictures'); process.exit(2); }
const pictures = dir !== '-';
if (pictures) mkdirSync(dir, {recursive: true});
// One browser for each screen size, walked at the same time: a second tab of one browser is a hidden page, and
// a hidden page may never be drawn.
const open = async () => {
const profile = mkdtempSync(join(tmpdir(), 'dpd-shots-'));
const chrome = spawn(process.env.CHROME || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  ['--headless=new', ...(process.platform === 'linux' ? ['--no-sandbox'] : []), '--remote-debugging-port=0', '--hide-scrollbars', '--no-first-run', `--user-data-dir=${profile}`, 'about:blank'], {stdio: ['ignore', 'ignore', 'pipe']});
const close = () => new Promise(ok => { const t = setTimeout(() => chrome.kill('SIGKILL'), 5000); chrome.once('exit', () => { clearTimeout(t); try { rmSync(profile, {recursive: true, force: true, maxRetries: 5}); } catch (e) {} ok(); }); chrome.kill(); });
try {
const port = await new Promise((ok, no) => { let b = ''; chrome.stderr.on('data', d => { b += d; const m = /127\.0\.0\.1:(\d+)/.exec(b); if (m) ok(m[1]); }); setTimeout(() => no(new Error('Chrome did not start')), 20000); });
const page = await (await fetch(`http://127.0.0.1:${port}/json/new?about:blank`, {method: 'PUT'})).json();
const ws = new WebSocket(page.webSocketDebuggerUrl);
await new Promise((ok, no) => { ws.onopen = ok; ws.onerror = () => no(new Error('no connection to Chrome')); });
let n = 0; const waits = new Map();
ws.onmessage = e => { const m = JSON.parse(e.data); if (waits.has(m.id)) { waits.get(m.id)(m.result || m); waits.delete(m.id); } };
const cdp = (method, params = {}) => new Promise((ok, no) => { const t = setTimeout(() => no(new Error(`Chrome did not answer ${method} in 20 s`)), 20000); waits.set(++n, r => { clearTimeout(t); ok(r); }); ws.send(JSON.stringify({id: n, method, params})); });
const run = async (f, arg) => { const r = await cdp('Runtime.evaluate', {expression: `(${f})(${JSON.stringify(arg) || ''})`, awaitPromise: true, returnByValue: true}); if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails.exception)); return r.result.value; };
return {cdp, run, close};
} catch (e) { await close(); throw e; }
};
const pause = ms => new Promise(ok => setTimeout(ok, ms));

// What is drawn: the budgets, each broken one as a line.
const measure = width => {
  const out = [], see = e => e.checkVisibility({visibilityProperty: true}) && e.getClientRects().length > 0, all = q => [...document.querySelector('main').querySelectorAll(q)].filter(see);
  const words = t => (t.trim().match(/[^\s·—✓]+/g) || []).length, said = e => e.innerText.replace(/\s+/g, ' ').trim();
  const max = (q, m, what) => all(q).forEach(e => { if (words(said(e)) > m) out.push(`${what} of ${words(said(e))} words: ${said(e)}`); });
  const crash = document.body.innerText.match(/.*(is not a function|is not defined|Cannot read prop|undefined|\[object ).*/); if (crash) out.push('page error: ' + crash[0]);
  const simple = /#\/(setup|home|settings)/.test(location.hash) || !document.querySelector('#acctcard').classList.contains('hide');
  if (document.documentElement.scrollWidth > width) out.push(`scrolls sideways: ${document.documentElement.scrollWidth} of ${width}`);
  const raw = document.body.innerText.match(/\b[a-z0-9]+_[a-z0-9_]+\b/g); if (raw && simple) out.push('internal names: ' + raw.join(', '));
  if (simple && !document.querySelector('#settings:not(.hide)')) {
    max('h2', 7, 'heading'); max('label:not(.opt)', 5, 'label'); max('button, .btn', 3, 'button'); max('.opt small', 14, 'helper'); max('p.mut', 18, 'text');
    if (location.hash.startsWith('#/setup')) {
      if (all('input:not([type=radio]), select').length > 3) out.push('more than 3 inputs');
      if (all('button:not(.link):not(.ghost)').length > 1) out.push('more than 1 main button');
    }
    if (location.hash.startsWith('#/settings') && all('input, select, button, summary').length > 8) out.push('controls: ' + all('input, select, button, summary').map(e => said(e) || e.id || e.name).join(' | '));
    if (location.hash.startsWith('#/home')) {
      if (all('section.card').length > 3) out.push('more than 3 cards');
      const b = all('button, .btn').filter(e => !e.closest('.films')); if (b.length > 3) out.push('buttons: ' + b.map(said).join(' | '));
    }
  }
  if (matchMedia('(pointer: coarse)').matches) all('button, .btn, select, input:not([type=radio]):not([type=checkbox])').forEach(e => { const r = e.getBoundingClientRect(); if (r.height < 44) out.push(`touch target ${Math.round(r.height)} px: ${said(e) || e.id}`); });
  document.querySelectorAll('.card .card, .onb-card .card').forEach(e => { if (see(e) && getComputedStyle(e).borderTopWidth !== '0px') out.push('a card inside a card'); });
  return out;
};
const names = only.length ? only : [...(await (await fetch(base + '/demo/')).text()).matchAll(/href='\/demo\/([^']+)'/g)].map(m => m[1]);
let broken = 0;
try {
  const ends = await Promise.allSettled([['phone', 360, 760, true], ['desktop', 1280, 800, false]].map(async ([kind, width, height, mobile]) => {
    const {cdp, run, close} = await open();
    try {
    await cdp('Emulation.setFocusEmulationEnabled', {enabled: true});
    await cdp('Emulation.setDeviceMetricsOverride', {width, height, deviceScaleFactor: mobile ? 2 : 1, mobile});
    await cdp('Emulation.setTouchEmulationEnabled', {enabled: mobile});
    await cdp('Emulation.setEmulatedMedia', {features: [{name: 'prefers-color-scheme', value: mobile ? 'dark' : 'light'}]});
    for (const name of names) {
      await cdp('Page.navigate', {url: `${base}/demo/${name}`});
      for (let i = 0, same = 0, was = ''; i < 60 && same < 3; i++) { // drawn when the page stops changing
        await pause(80);
        const now = await run(() => location.pathname === '/' ? document.querySelector('main').innerHTML : '').catch(() => '');
        same = now && now === was && !/>Loading…</.test(now) ? same + 1 : 0; was = now;
      }
      // What a yes adds to the question is drawn once it is picked.
      if (/^step-4-(torrents|expired)/.test(name)) { await run(() => document.querySelector('input[value=yes]').click()); await pause(100); }
      for (const line of await run(measure, width)) { broken++; console.log(`${name} (${kind}): ${line}`); }
      if (!pictures) continue;
      const full = await run(() => Math.min(4000, document.documentElement.scrollHeight));
      const shot = await cdp('Page.captureScreenshot', {format: 'png', captureBeyondViewport: true, clip: {x: 0, y: 0, width, height: Math.max(height, full), scale: 1}});
      writeFileSync(join(dir, `${name}-${kind}.png`), Buffer.from(shot.data, 'base64'));
    }
    } finally { await close(); }
  }));
  for (const e of ends) if (e.status === 'rejected') { broken++; console.log(`not finished: ${e.reason.message}`); }
  console.log(`${names.length} views, ${broken} broken budgets`);
} catch (e) { broken++; console.log(`not finished: ${e.message}`); }
process.exit(broken ? 1 : 0);
