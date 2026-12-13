#!/usr/bin/env node
// Real-browser purchase journey for NEXUS step-014.
//
// Boots bin/nexus against a *copy* of data/nexus.db on a free high loopback
// port, drives a real headless Chrome over the DevTools Protocol and walks the
// whole customer journey with genuine clicks and real form posts, capturing a
// screenshot at every step plus every console error and failed request.
//
//   node work/browser-journey.mjs
//
// Same rules as scripts/visual.mjs: no npm packages, no --no-sandbox, the real
// database is never written to, every child PID is tracked and reaped.

import { spawn } from 'node:child_process';
import { copyFileSync, existsSync, mkdirSync, rmSync, writeFileSync } from 'node:fs';
import net from 'node:net';
import path from 'node:path';

const ROOT = path.resolve(path.dirname(new URL(import.meta.url).pathname), '..');
const CHROME = process.env.NEXUS_CHROME || '/usr/bin/google-chrome';
const OUT = path.join(ROOT, 'work', 'shots');
const DBDIR = path.join(ROOT, 'work', 'browser-db');
const DB = path.join(DBDIR, 'nexus.db');
const FORBIDDEN = new Set([8080, 18789]);
const SLUG = 'kardo-stone-mini-speaker';   // stock 4 in the demo data
const OTHER = 'auric-halo-buds-pro';
const EMAIL = 'journey@example.com';

const log = (...a) => process.stdout.write(a.join(' ') + '\n');
const FAILS = [];
function check(name, ok, detail = '') {
  log((ok ? '  ok   ' : '  FAIL ') + name + (detail ? '  -- ' + detail : ''));
  if (!ok) FAILS.push(name);
}

// ---------------------------------------------------------------- children
const children = [];
function track(child, what) {
  const rec = { child, what, exited: false, code: null, signal: null };
  child.on('exit', (code, signal) => { rec.exited = true; rec.code = code; rec.signal = signal; });
  children.push(rec);
  return rec;
}
function stopAll() {
  for (const rec of children) {
    if (rec.exited) continue;
    try { rec.child.kill('SIGTERM'); } catch { /* already gone */ }
  }
}
process.on('exit', stopAll);
for (const sig of ['SIGINT', 'SIGTERM']) process.on(sig, () => { stopAll(); process.exit(1); });

async function freePort() {
  for (let attempt = 0; attempt < 200; attempt++) {
    const p = 21000 + Math.floor(Math.random() * 20000);
    if (FORBIDDEN.has(p)) continue;
    const ok = await new Promise((resolve) => {
      const srv = net.createServer();
      srv.once('error', () => { srv.close(); resolve(false); });
      srv.listen(p, '127.0.0.1', () => srv.close(() => resolve(true)));
    });
    if (ok) return p;
  }
  throw new Error('no free port');
}

// ---------------------------------------------------------------- CDP
class CDP {
  constructor(ws) {
    this.ws = ws; this.nextId = 1; this.pending = new Map(); this.handlers = new Map();
    ws.addEventListener('message', (ev) => this._message(ev.data));
    ws.addEventListener('close', () => {
      for (const { reject } of this.pending.values()) reject(new Error('CDP closed'));
      this.pending.clear();
    });
  }
  static async connect(url, timeoutMs = 20000) {
    const ws = new WebSocket(url);
    await new Promise((resolve, reject) => {
      const t = setTimeout(() => reject(new Error('DevTools connect timeout')), timeoutMs);
      ws.addEventListener('open', () => { clearTimeout(t); resolve(); }, { once: true });
      ws.addEventListener('error', () => { clearTimeout(t); reject(new Error('DevTools ws error')); }, { once: true });
    });
    return new CDP(ws);
  }
  _message(raw) {
    let msg; try { msg = JSON.parse(typeof raw === 'string' ? raw : raw.toString()); } catch { return; }
    if (msg.id !== undefined) {
      const p = this.pending.get(msg.id); if (!p) return;
      this.pending.delete(msg.id);
      if (msg.error) p.reject(new Error(`${p.method}: ${msg.error.message}`)); else p.resolve(msg.result);
      return;
    }
    const list = this.handlers.get(msg.method);
    if (list) for (const fn of list) { try { fn(msg.params, msg.sessionId); } catch { /* ignore */ } }
  }
  send(method, params = {}, sessionId, timeoutMs = 30000) {
    const id = this.nextId++;
    const payload = { id, method, params };
    if (sessionId) payload.sessionId = sessionId;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => { this.pending.delete(id); reject(new Error(`${method} timeout`)); }, timeoutMs);
      this.pending.set(id, {
        method,
        resolve: (v) => { clearTimeout(timer); resolve(v); },
        reject: (e) => { clearTimeout(timer); reject(e); },
      });
      try { this.ws.send(JSON.stringify(payload)); } catch (err) { clearTimeout(timer); reject(err); }
    });
  }
  on(method, fn) { if (!this.handlers.has(method)) this.handlers.set(method, []); this.handlers.get(method).push(fn); }
  close() { try { this.ws.close(); } catch { /* ignore */ } }
}

class Page {
  constructor(cdp, sid) { this.cdp = cdp; this.sid = sid; this.loadWaiters = []; this.wire(); }
  send(method, params) { return this.cdp.send(method, params, this.sid); }
  wire() {
    const c = this.cdp;
    c.on('Runtime.consoleAPICalled', (p, sid) => {
      if (sid !== this.sid || (p.type !== 'error' && p.type !== 'assert')) return;
      this.errors.push('console: ' + (p.args || []).map((a) => a.value ?? a.description ?? '').join(' ').slice(0, 300));
    });
    c.on('Runtime.exceptionThrown', (p, sid) => {
      if (sid !== this.sid) return;
      const d = p.exceptionDetails || {};
      this.errors.push('exception: ' + String(d.exception?.description || d.text || 'error').split('\n')[0].slice(0, 300));
    });
    c.on('Log.entryAdded', (p, sid) => {
      if (sid !== this.sid) return;
      const e = p.entry || {};
      if (e.level === 'error') this.errors.push('log: ' + String(e.text || '').slice(0, 300));
    });
    c.on('Network.responseReceived', (p, sid) => {
      if (sid !== this.sid) return;
      const r = p.response || {};
      this.trail.push(`${p.type || ''} ${r.status} ${r.url}`);
      if (r.status >= 400) this.failed.push(`${r.status} ${r.url}`);
    });
    c.on('Network.loadingFailed', (p, sid) => {
      if (sid !== this.sid) return;
      if (p.canceled || /abort/i.test(p.errorText || '')) return;
      this.failed.push(`network ${p.errorText} ${p.url}`);
    });
    c.on('Page.loadEventFired', (p, sid) => {
      if (sid !== this.sid) return;
      const w = this.loadWaiters.splice(0);
      for (const x of w) { clearTimeout(x.timer); x.fn(); }
    });
  }
  errors = [];
  failed = [];
  trail = [];
  async enable() {
    await this.send('Page.enable');
    await this.send('Runtime.enable');
    await this.send('Network.enable');
    await this.send('Log.enable').catch(() => {});
  }
  async evaluate(expression, awaitPromise = false) {
    const res = await this.send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise, userGesture: true });
    if (res.exceptionDetails) throw new Error(res.exceptionDetails.exception?.description || 'eval failed');
    return res.result?.value;
  }
  async goto(url) {
    const load = new Promise((resolve) => {
      const timer = setTimeout(resolve, 25000);
      this.loadWaiters.push({ timer, fn: resolve });
    });
    await this.send('Page.navigate', { url });
    await load;
    await new Promise((r) => setTimeout(r, 700));
  }
  async viewport(w, h) { await this.send('Emulation.setDeviceMetricsOverride', { width: w, height: h, deviceScaleFactor: 1, mobile: false }); }
  async shot(name) {
    const { data } = await this.send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: false });
    const file = path.join(OUT, name + '.png');
    writeFileSync(file, Buffer.from(data, 'base64'));
    return file;
  }
  // A genuine mouse click at the centre of an element, dispatched through the
  // browser input pipeline rather than a synthetic element.click(). The first
  // candidate that is actually hit-testable at its own centre wins, so a card
  // hidden inside the drawer or an off-screen carousel slide is never "clicked".
  async click(selector, { index = 0 } = {}) {
    const target = await this.evaluate(`(() => {
      const els = [...document.querySelectorAll(${JSON.stringify(selector)})];
      const order = els.map((_, i) => i);
      if (${JSON.stringify(index)} !== null) order.sort((a, b) => (a === ${JSON.stringify(index)} ? -1 : b === ${JSON.stringify(index)} ? 1 : 0));
      for (const i of order) {
        const el = els[i];
        if (!el) continue;
        el.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
        const r = el.getBoundingClientRect();   // instant scroll: already final
        if (r.width < 1 || r.height < 1) continue;
        const x = r.x + r.width / 2, y = r.y + r.height / 2;
        if (x < 0 || y < 0 || x > innerWidth || y > innerHeight) continue;
        const top = document.elementFromPoint(x, y);
        if (!top || !(el === top || el.contains(top) || top.contains(el))) continue;
        const cs = getComputedStyle(el);
        if (cs.visibility === 'hidden' || cs.display === 'none' || Number(cs.opacity) === 0) continue;
        return { i, x, y, text: (el.textContent || '').trim().slice(0, 40) };
      }
      return null;
    })()`);
    if (!target) throw new Error('no hit-testable element for ' + selector);
    for (const type of ['mouseMoved', 'mousePressed', 'mouseReleased']) {
      await this.send('Input.dispatchMouseEvent', {
        type, x: target.x, y: target.y,
        button: 'left', buttons: type === 'mouseReleased' ? 0 : 1,
        clickCount: 1, pointerType: 'mouse',
      });
    }
    await new Promise((r) => setTimeout(r, 1100));
    return target;
  }

  // toast.js strips ?notice=... from the address bar once the flash has been
  // shown, so assertions about a redirect have to read the network trail
  // rather than location.href.
  sawDocument(urlPart) {
    return this.trail.some((t) => t.startsWith('Document ') && t.includes(urlPart));
  }
  sawCSRF() {
    return this.trail.some((t) => t.includes('error=csrf'));
  }

  async type(selector, value) {
    await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) throw new Error('no field ' + ${JSON.stringify(selector)});
      el.value = ${JSON.stringify(value)};
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
    })()`);
  }
}

// ---------------------------------------------------------------- boot
async function main() {
  mkdirSync(OUT, { recursive: true });
  rmSync(DBDIR, { recursive: true, force: true });
  mkdirSync(DBDIR, { recursive: true });
  const copied = [];
  for (const suffix of ['', '-wal', '-shm']) {
    const src = path.join(ROOT, 'data', 'nexus.db' + suffix);
    if (existsSync(src)) { copyFileSync(src, DB + suffix); copied.push(path.basename(DB + suffix)); }
  }
  log(`db: copied ${copied.join(', ')} -> work/browser-db (real database untouched)`);

  const port = await freePort();
  const base = `http://127.0.0.1:${port}`;
  const server = track(spawn(path.join(ROOT, 'bin', 'nexus'), [], {
    cwd: ROOT, stdio: ['ignore', 'pipe', 'pipe'],
    env: { ...process.env, NEXUS_ADDR: `127.0.0.1:${port}`, NEXUS_DB: DB, NEXUS_SEED: 'false', NEXUS_LOG_LEVEL: 'warn' },
  }), 'nexus');
  let serverLog = '';
  server.child.stdout.on('data', (d) => { serverLog += d; });
  server.child.stderr.on('data', (d) => { serverLog += d; });
  log(`server: pid ${server.child.pid} on ${base}`);

  for (let i = 0; i < 120; i++) {
    try { const r = await fetch(base + '/'); if (r.ok) break; } catch { /* not yet */ }
    await new Promise((r) => setTimeout(r, 250));
  }

  // chrome, sandbox intact
  const profile = path.join(ROOT, 'work', 'chrome-profile');
  rmSync(profile, { recursive: true, force: true });
  mkdirSync(profile, { recursive: true });
  const chrome = track(spawn(CHROME, [
    '--headless=new', '--disable-gpu', '--remote-debugging-port=0',
    `--user-data-dir=${profile}`, '--no-first-run', '--no-default-browser-check',
    '--disable-background-timer-throttling', '--window-size=1440,1000', 'about:blank',
  ], { cwd: ROOT, stdio: ['ignore', 'ignore', 'pipe'] }), 'chrome');
  let cstderr = '';
  chrome.child.stderr.on('data', (d) => { cstderr += d.toString(); });
  const endpoint = await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('no DevTools endpoint\n' + cstderr.slice(-800))), 30000);
    const poll = () => {
      const m = cstderr.match(/DevTools listening on (ws:\/\/\S+)/);
      if (m) { clearTimeout(timer); resolve(m[1]); return; }
      if (chrome.exited) { clearTimeout(timer); reject(new Error('chrome exited\n' + cstderr.slice(-800))); return; }
      setTimeout(poll, 100);
    };
    poll();
  });
  log(`chrome: pid ${chrome.child.pid} ${endpoint}`);

  const cdp = await CDP.connect(endpoint);
  const { targetId } = await cdp.send('Target.createTarget', { url: 'about:blank' });
  const { sessionId } = await cdp.send('Target.attachToTarget', { targetId, flatten: true });
  const page = new Page(cdp, sessionId);
  await page.enable();
  await page.viewport(1440, 1000);

  // ------------------------------------------------------------ 1 cold homepage
  log('\n== 1. cold homepage, real browser ==');
  await page.goto(base + '/');
  await page.shot('01-home-cold');
  const coldTokens = await page.evaluate(`document.querySelectorAll('[data-add-to-cart] input[name=csrf_token]').length`);
  const coldForms = await page.evaluate(`document.querySelectorAll('[data-add-to-cart]').length`);
  check('homepage renders add-to-cart cards', coldForms > 0, `${coldForms} forms`);
  check('cold page has no baked-in card token (basket not created yet)', coldTokens === 0, `${coldTokens} tokens`);
  // app.js bootstraps the basket on every page load; wait for it.
  await new Promise((r) => setTimeout(r, 1200));
  const afterBoot = await page.evaluate(`({
    csrf: document.body.dataset.csrf || '',
    cookie: document.cookie.split('; ').find((c) => c.startsWith('nexus_csrf=')) || '',
    badge: (document.querySelector('[data-cart-count]') || {}).textContent || '',
  })`);
  check('basket bootstrap issued a token to the page', afterBoot.csrf.length === 64, afterBoot.csrf.slice(0, 12));

  // ------------------------------------------------------------ 2 card add (real click)
  log('\n== 2. click Add on a catalog card ==');
  const clicked = await page.click('[data-add-to-cart] button[type=submit]', { index: 0 });
  await page.shot('02-card-add');
  const afterCard = await page.evaluate(`({
    url: location.href,
    badge: (document.querySelector('[data-cart-count]') || {}).textContent || '',
    toast: (document.querySelector('.toast, [data-toast]') || {}).textContent || '',
  })`);
  check('card Add did not bounce to /cart?error=csrf', !/error=csrf/.test(afterCard.url), afterCard.url);
  check('basket badge shows the added item', afterCard.badge.trim() !== '' && afterCard.badge.trim() !== '0',
    `badge="${afterCard.badge.trim()}" toast="${afterCard.toast.trim().slice(0, 60)}"`);

  // ------------------------------------------------------------ 3 product page add
  log('\n== 3. product page add with a real quantity ==');
  await page.goto(`${base}/p/${SLUG}`);
  await page.shot('03-product');
  await page.type('.product__buyrow input[name=quantity]', '2');
  const beforeStock = await page.evaluate(`
    (document.querySelector('.product__meta .badge--warning, .product__meta .badge--success') || {}).textContent || ''`);
  // The same level through the catalog API, so the badge can be compared
  // against what the server actually serves. The response is {"data":{...}},
  // and awaitPromise must be explicit or Runtime.evaluate hands back the
  // Promise object instead of its value. A cache-buster keeps a conditional
  // GET from answering 304 with an empty body.
  const stockAPI = await page.evaluate(
    `fetch('/api/products/` + SLUG + `?t=' + Date.now(), { cache: 'no-store' })
       .then(r => r.json())
       .then(j => (j && j.data && j.data.stock))`,
    true,
  ).catch(() => 'n/a');
  await page.click('.product__buyrow button[data-add-button]');
  await page.shot('04-product-added');
  const afterProduct = await page.evaluate(`({ url: location.href, badge: (document.querySelector('[data-cart-count]')||{}).textContent || '' })`);
  check('product page Add did not bounce to /cart?error=csrf', !/error=csrf/.test(afterProduct.url), afterProduct.url);
  log(`     stock label on the product page: "${beforeStock.trim().slice(0, 80)}" (api says ${stockAPI})`);
  check('product page shows a stock badge', beforeStock.trim().length > 0, beforeStock.trim());
  // The rendered badge and the served number must tell the same story.
  const badgeNumber = Number((beforeStock.match(/(\d+)/) || [])[0]);
  check('product page badge agrees with the catalog API',
    String(stockAPI) === String(badgeNumber),
    `badge ${badgeNumber} vs api ${stockAPI}`);

  // ------------------------------------------------------------ 4 basket
  log('\n== 4. basket: quantity, coupon, delivery ==');
  await page.goto(`${base}/cart`);
  await page.shot('05-cart');
  const cartInfo = await page.evaluate(`({
    lines: document.querySelectorAll('[data-cart-line], .basket__line').length,
    token: (document.querySelector('input[name=csrf_token]') || {}).value || '',
    text: document.body.innerText.slice(0, 0),
  })`);
  check('basket page shows lines', cartInfo.lines > 0, `${cartInfo.lines} lines`);
  check('basket page carries a CSRF token', cartInfo.token.length === 64, cartInfo.token.slice(0, 12));

  // coupon through the real form
  await page.evaluate(`(() => {
    const f = document.querySelector('form.coupon') || document.querySelector('form[action="/cart/coupon"]');
    if (!f) throw new Error('no coupon form');
    const field = f.querySelector('input[name=code]');
    if (!field) throw new Error('no coupon field');
    field.value = 'NEXUS10';
  })()`);
  page.trail.length = 0;
  await page.click('form.coupon button[type=submit]');
  await page.shot('06-cart-coupon');
  const couponToast = await page.evaluate(`(document.querySelector('.toast, [data-toast]') || {}).textContent || ''`);
  check('coupon applied (redirect to /cart?notice=coupon_applied)',
    page.sawDocument('/cart?notice=coupon_applied'), couponToast.trim().slice(0, 60));
  check('coupon apply was not a CSRF bounce', !page.sawCSRF());

  // delivery method through the real radio + auto-submit
  page.trail.length = 0;
  await page.evaluate(`(() => {
    const r = document.querySelector('input[name=delivery_method][value=express]');
    if (!r) throw new Error('no express option');
    r.click();
  })()`);
  await new Promise((r) => setTimeout(r, 1400));
  await page.shot('07-cart-delivery');
  const deliveryToast = await page.evaluate(`(document.querySelector('.toast, [data-toast]') || {}).textContent || ''`);
  check('delivery choice accepted (redirect back to the basket)',
    page.sawDocument('/cart') && !page.sawCSRF(),
    deliveryToast.trim().slice(0, 60) + ' | ' + page.trail.filter((t) => t.startsWith('Document ')).join(','));

  // ------------------------------------------------------------ 5 checkout
  log('\n== 5. checkout ==');
  await page.goto(`${base}/checkout`);
  await page.shot('08-checkout');
  for (const [name, value] of Object.entries({
    email: EMAIL, name: 'Journey Tester', line1: '12 Test Way', city: 'Bristol',
    region: 'Avon', postal_code: 'BS1 4TA', country: 'GB', phone: '0117 555 0101',
  })) {
    await page.type(`[name=${name}]`, value);
  }
  await page.shot('09-checkout-filled');
  await page.click('[data-checkout-submit]');
  await new Promise((r) => setTimeout(r, 1500));
  await page.shot('10-confirmation');
  const confUrl = await page.evaluate(`location.href`);
  check('checkout landed on the order confirmation', /\/order\/NX-/.test(confUrl), confUrl);
  const conf = await page.evaluate(`({
    url: location.href,
    text: document.body.innerText,
  })`);
  const orderNumber = (confUrl.match(/NX-\d{8}-\d{5}/) || [])[0] || '';
  check('confirmation shows the order number', orderNumber && conf.text.includes(orderNumber), orderNumber);
  check('confirmation shows the customer email', conf.text.includes(EMAIL));
  check('confirmation is not a CSRF error', !/error=csrf/.test(conf.url), conf.url);

  // ------------------------------------------------------------ 6 lookup
  log('\n== 6. order lookup by number and email ==');
  await page.goto(`${base}/order`);
  await page.shot('11-order-lookup');
  await page.type('input[name=number]', orderNumber);
  await page.type('input[name=email]', EMAIL);
  await page.click('form[action="/order"] button[type=submit], form[action="/order"] input[type=submit]');
  await new Promise((r) => setTimeout(r, 1200));
  await page.shot('12-order-found');
  const lookupUrl = await page.evaluate(`location.href`);
  const lookupText = await page.evaluate(`document.body.innerText`);
  check('lookup by number+email reaches the confirmation',
    lookupUrl.includes(orderNumber) && lookupText.includes(orderNumber), lookupUrl);

  // ------------------------------------------------------------ 7 mobile
  log('\n== 7. mobile viewport ==');
  await page.viewport(390, 844);
  await page.goto(`${base}/`);
  await new Promise((r) => setTimeout(r, 900));
  await page.shot('13-home-mobile');
  const overflow = await page.evaluate(`({
    scroll: document.documentElement.scrollWidth,
    client: document.documentElement.clientWidth,
  })`);
  check('no horizontal overflow on mobile', overflow.scroll <= overflow.client + 1,
    `scrollWidth=${overflow.scroll} clientWidth=${overflow.client}`);

  // ------------------------------------------------------------ 8 console
  log('\n== 8. console and network ==');
  check('no response anywhere carried error=csrf', !page.sawCSRF(),
    page.trail.filter((t) => t.includes('error=csrf')).join(' | '));
  check('no console errors or failed requests', page.errors.length === 0 && page.failed.length === 0,
    [...page.errors, ...page.failed].slice(0, 6).join(' | '));
  const noise = ['broken pipe', 'connection reset by peer'];
  const srvErrors = serverLog.split('\n').filter((l) => /level=ERROR|panic/i.test(l) && !noise.some((n) => l.includes(n)));
  check('no product errors in the server log', srvErrors.length === 0, srvErrors.slice(-3).join(' | '));

  writeFileSync(path.join(ROOT, 'work', 'browser-journey.json'), JSON.stringify({
    generatedAt: new Date().toISOString(), base, orderNumber,
    serverPid: server.child.pid, chromePid: chrome.child.pid,
    errors: page.errors, failed: page.failed, serverLog: serverLog.slice(-4000),
    failures: FAILS,
  }, null, 2));

  cdp.close();
  log('\n' + (FAILS.length ? 'FAILURES: ' + FAILS.join(', ') : 'BROWSER JOURNEY: ALL PASS'));
  process.exitCode = FAILS.length ? 1 : 0;
}

main().catch((err) => { log('fatal: ' + (err && err.stack || err)); process.exitCode = 1; })
  .finally(() => { stopAll(); setTimeout(() => process.exit(process.exitCode || 0), 300); });
