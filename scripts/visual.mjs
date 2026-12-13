#!/usr/bin/env node
// ==========================================================================
// NEXUS visual QA harness — real browser rendering, zero dependencies.
//
//   node scripts/visual.mjs [--strict] [--pages=a,b] [--full] [--out=DIR]
//
// The harness starts the real server binary against a *copy* of the demo
// database, drives a real headless Chrome over the DevTools Protocol and
// captures PNG screenshots plus layout diagnostics for every console and
// storefront page. Nothing is fabricated: every screenshot comes from a
// real render of a real page served by bin/nexus.
//
// Design rules honoured here:
//   * no npm packages — Node 24 built-ins only (node:*, global WebSocket);
//   * Chrome is started WITHOUT --no-sandbox and without disabling any OS or
//     browser sandbox;
//   * the real database is never opened for writes: data/nexus.db{,-wal,-shm}
//     are copied into .tmp/visual-db first;
//   * the server runs on a free high loopback port picked at runtime (never
//     8080, never 18789) with NEXUS_SEED=false;
//   * every spawned child PID is tracked and terminated (and reaped) on
//     normal exit, on error and on signal — exactly that PID, nothing else.
// ==========================================================================

import { spawn } from 'node:child_process';
import {
  copyFileSync, existsSync, mkdirSync, rmSync, writeFileSync,
} from 'node:fs';
import net from 'node:net';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const CHROME = process.env.NEXUS_CHROME || '/usr/bin/google-chrome';
const FORBIDDEN_PORTS = new Set([8080, 18789]);
const PORT_MIN = 20000;
const PORT_MAX = 49999;

// ---------------------------------------------------------------------------
// CLI
// ---------------------------------------------------------------------------

const argv = process.argv.slice(2);
const opts = {
  strict: false,
  full: false,
  pages: null,
  out: path.join(ROOT, '.tmp', 'visual'),
  build: false,
  settle: 550,
  list: false,
  help: false,
};

function usage() {
  process.stdout.write(`NEXUS visual harness

  node scripts/visual.mjs [options]

options:
  --strict            exit non-zero on console errors, failed requests or
                      horizontal overflow
  --pages=a,b,c       only capture these pages (page key or path substring);
                      repeatable
  --full              also write a full-page screenshot next to the viewport
                      one (<name>.full.png)
  --out=DIR           output directory (default .tmp/visual)
  --settle=MS         extra wait after load, for charts and lazy art
  --build             force a fresh go build of bin/nexus
  --list              list the known pages and exit
  --help              this text
`);
}

for (let i = 0; i < argv.length; i++) {
  const a = argv[i];
  const eq = a.indexOf('=');
  // Accept both --flag=value and --flag value.
  const flag = a.startsWith('--') ? (eq > 0 ? a.slice(0, eq) : a) : a;
  const inline = eq > 0 ? a.slice(eq + 1) : null;
  const value = () => (inline !== null ? inline : argv[++i]);
  switch (flag) {
    case '--strict': opts.strict = true; break;
    case '--full': opts.full = true; break;
    case '--build': opts.build = true; break;
    case '--list': opts.list = true; break;
    case '--help': case '-h': opts.help = true; break;
    case '--pages': opts.pages = (opts.pages || []).concat(String(value()).split(',').map((s) => s.trim()).filter(Boolean)); break;
    case '--out': opts.out = path.resolve(ROOT, String(value())); break;
    case '--settle': opts.settle = Number(value()); break;
    default:
      if (a.startsWith('--')) {
        process.stderr.write(`visual: unknown option ${a}\n`);
        process.exit(2);
      }
  }
}

if (opts.help) { usage(); process.exit(0); }

// ---------------------------------------------------------------------------
// Page catalogue
// ---------------------------------------------------------------------------

const VIEWPORTS = [
  { name: 'desktop', width: 1440, height: 900, scale: 1, mobile: false },
  { name: 'mobile', width: 390, height: 844, scale: 2, mobile: true },
];

// Console pages. `auth: false` pages must be captured before sign-in because
// /admin/login redirects an authenticated visitor straight to the dashboard.
const CONSOLE_PAGES = [
  { key: 'login', path: '/admin/login', auth: false, family: 'login' },
  { key: 'dashboard', path: '/admin', auth: true, family: 'admin' },
  { key: 'products', path: '/admin/products', auth: true, family: 'admin' },
  { key: 'product-form', path: '/admin/products/new', auth: true, family: 'admin' },
  {
    key: 'product-edit', path: '/admin/products/{id}/edit', auth: true, family: 'admin',
    discover: {
      from: '/admin/products',
      css: 'a[href^="/admin/products/"][href$="/edit"]',
      api: '/admin/api/products?per_page=1',
      pick: (j) => (j?.data?.[0]?.id ? `/admin/products/${j.data[0].id}/edit` : null),
    },
  },
  { key: 'categories', path: '/admin/categories', auth: true, family: 'admin' },
  { key: 'inventory', path: '/admin/inventory', auth: true, family: 'admin' },
  { key: 'orders', path: '/admin/orders', auth: true, family: 'admin' },
  {
    key: 'order-detail', path: '/admin/orders/{id}', auth: true, family: 'admin',
    discover: {
      from: '/admin/orders',
      css: 'a.row-link[href^="/admin/orders/"]',
      api: '/admin/api/orders?per_page=1',
      pick: (j) => (j?.data?.[0]?.id ? `/admin/orders/${j.data[0].id}` : null),
    },
  },
  { key: 'customers', path: '/admin/customers', auth: true, family: 'admin' },
  {
    key: 'customer-detail', path: '/admin/customers/{id}', auth: true, family: 'admin',
    discover: {
      from: '/admin/customers',
      css: 'a.row-link[href^="/admin/customers/"]',
      api: '/admin/api/customers?per_page=1',
      pick: (j) => (j?.data?.[0]?.id ? `/admin/customers/${j.data[0].id}` : null),
    },
  },
  { key: 'settings', path: '/admin/settings', auth: true, family: 'admin' },
  { key: 'account', path: '/admin/account', auth: true, family: 'admin' },
];

const STORE_PAGES = [
  { key: 'home', path: '/', family: 'site' },
  { key: 'catalog', path: '/c', family: 'site' },
  { key: 'catalog-audio', path: '/c/audio', family: 'site' },
  {
    key: 'product', path: '/p/{slug}', family: 'site',
    discover: {
      from: '/',
      css: 'a[href^="/p/"], a[href^="/product/"]',
      api: '/api/products?per_page=1',
      pick: (j) => (j?.data?.[0]?.slug ? `/p/${j.data[0].slug}` : null),
    },
  },
  { key: 'cart', path: '/cart', family: 'site' },
  { key: 'checkout', path: '/checkout', family: 'site' },
];

const PAGES = [...STORE_PAGES, ...CONSOLE_PAGES];

// Layout containers whose resolved computed style is recorded per page family.
// A container that exists in the markup but matches zero CSS rules is the
// signature of unstyled/broken layout, so the probe counts matching rules.
const STYLE_SELECTORS = {
  site: [
    'body', 'header.site-header', 'main#main', 'footer.site-footer',
    'nav', '.product-card', '.section',
  ],
  admin: [
    'body', '.console__grid', '.sidebar', '.console__main', '.topbar',
    'main#main', '.content', '.content__head', '.content__body',
    'table', '.btn',
  ],
  login: [
    'body', '.auth__split', '.auth__form-pane', '.auth__inner',
    '.auth__form', '.auth__art',
  ],
};

const ADMIN_EMAIL = 'admin@nexus.dev';
const ADMIN_PASSWORD = 'NexusAdmin!2024';

if (opts.list) {
  for (const p of PAGES) process.stdout.write(`${p.key.padEnd(16)} ${p.path}\n`);
  process.exit(0);
}

// ---------------------------------------------------------------------------
// Small utilities
// ---------------------------------------------------------------------------

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// A consumer that closes the pipe early (`node scripts/visual.mjs | head`)
// must not turn into an EPIPE death spiral: every write is guarded, and the
// streams themselves are told to ignore the error.
for (const stream of [process.stdout, process.stderr]) {
  stream.on('error', (err) => {
    if (err && (err.code === 'EPIPE' || err.code === 'ERR_STREAM_DESTROYED')) return;
    /* let anything else surface */
  });
}

function log(...args) {
  try { process.stdout.write(args.join(' ') + '\n'); } catch { /* pipe closed */ }
}
function warn(...args) {
  try { process.stderr.write('visual: ' + args.join(' ') + '\n'); } catch { /* pipe closed */ }
}

function pad(s, n) {
  s = String(s ?? '');
  return s.length >= n ? s.slice(0, n) : s + ' '.repeat(n - s.length);
}

// ---------------------------------------------------------------------------
// Child process tracking: exactly the PID we spawned, always reaped.
// ---------------------------------------------------------------------------

const children = new Set();
let shuttingDown = false;

function track(child, label) {
  const entry = { child, label, exited: false };
  entry.done = new Promise((resolve) => {
    child.once('exit', (code, signal) => {
      entry.exited = true;
      entry.code = code;
      entry.signal = signal;
      resolve(entry);
    });
    child.once('error', (err) => {
      entry.error = err;
      resolve(entry);
    });
  });
  children.add(entry);
  return entry;
}

async function stopChild(entry, graceMs = 5000) {
  if (!entry || entry.exited) return;
  const { child, label } = entry;
  try { if (!child.killed) child.kill('SIGTERM'); } catch { /* already gone */ }
  const deadline = Date.now() + graceMs;
  while (!entry.exited && Date.now() < deadline) await sleep(50);
  if (!entry.exited) {
    warn(`${label} did not stop on SIGTERM, sending SIGKILL to pid ${child.pid}`);
    try { child.kill('SIGKILL'); } catch { /* already gone */ }
    const hard = Date.now() + 3000;
    while (!entry.exited && Date.now() < hard) await sleep(50);
  }
  children.delete(entry);
}

async function shutdown() {
  if (shuttingDown) return;
  shuttingDown = true;
  for (const entry of [...children]) await stopChild(entry);
}

// Safety nets: a synchronous kill on the way out, and clean handling of the
// two signals a developer (or a CI runner) actually sends.
process.on('exit', () => {
  for (const entry of children) {
    try { entry.child.kill('SIGKILL'); } catch { /* best effort */ }
  }
});
for (const sig of ['SIGINT', 'SIGTERM']) {
  process.on(sig, () => {
    warn(`received ${sig}, stopping children`);
    shutdown().then(() => process.exit(128 + (sig === 'SIGINT' ? 2 : 15)));
  });
}
let fatalReported = false;
function fatal(kind, err) {
  if (fatalReported) { shutdown().then(() => process.exit(1)); return; }
  fatalReported = true;
  warn(kind + ':', err && err.stack ? err.stack : String(err));
  shutdown().then(() => process.exit(1));
}
process.on('uncaughtException', (err) => fatal('uncaught exception', err));
process.on('unhandledRejection', (err) => fatal('unhandled rejection', err));

// ---------------------------------------------------------------------------
// Step 1 — binary
// ---------------------------------------------------------------------------

const BIN = path.join(ROOT, 'bin', 'nexus');

function ensureBinary() {
  if (!opts.build && existsSync(BIN)) return;
  log('build: go build -o bin/nexus ./cmd/nexus');
  const res = spawn('go', ['build', '-o', BIN, './cmd/nexus'], { cwd: ROOT, stdio: 'inherit' });
  return new Promise((resolve, reject) => {
    res.once('error', reject);
    res.once('exit', (code) => (code === 0 ? resolve() : reject(new Error(`go build exited ${code}`))));
  });
}

// ---------------------------------------------------------------------------
// Step 2 — database copy (the real database is never written to)
// ---------------------------------------------------------------------------

const DB_DIR = path.join(ROOT, '.tmp', 'visual-db');
const DB_PATH = path.join(DB_DIR, 'nexus.db');

function copyDatabase() {
  const src = path.join(ROOT, 'data', 'nexus.db');
  if (!existsSync(src)) {
    throw new Error(
      'data/nexus.db is missing. The harness only reads the real database and ' +
      'writes to a copy; run `make seed` once to create the demo database.',
    );
  }
  rmSync(DB_DIR, { recursive: true, force: true });
  mkdirSync(DB_DIR, { recursive: true });
  const copied = [];
  for (const suffix of ['', '-wal', '-shm']) {
    const from = src + suffix;
    if (!existsSync(from)) continue;
    copyFileSync(from, path.join(DB_DIR, 'nexus.db' + suffix));
    copied.push(path.basename(from));
  }
  return copied;
}

// ---------------------------------------------------------------------------
// Step 3 — free port
// ---------------------------------------------------------------------------

function portIsFree(port) {
  return new Promise((resolve) => {
    const srv = net.createServer();
    srv.once('error', () => resolve(false));
    srv.listen({ port, host: '127.0.0.1' }, () => srv.close(() => resolve(true)));
  });
}

async function freePort() {
  for (let i = 0; i < 200; i++) {
    const port = PORT_MIN + Math.floor(Math.random() * (PORT_MAX - PORT_MIN));
    if (FORBIDDEN_PORTS.has(port)) continue;
    // eslint-disable-next-line no-await-in-loop
    if (await portIsFree(port)) return port;
  }
  throw new Error('no free loopback port found in ' + PORT_MIN + '-' + PORT_MAX);
}

// ---------------------------------------------------------------------------
// Step 4 — server
// ---------------------------------------------------------------------------

async function waitForHealth(base, pidEntry, timeoutMs = 20000) {
  const deadline = Date.now() + timeoutMs;
  let last = 'no response';
  while (Date.now() < deadline) {
    if (pidEntry.exited) throw new Error(`server exited before becoming ready (code=${pidEntry.code} signal=${pidEntry.signal})`);
    try {
      const res = await fetch(base + '/healthz', { signal: AbortSignal.timeout(2000) });
      if (res.ok) { await res.text(); return; }
      last = 'HTTP ' + res.status;
    } catch (err) {
      last = err.message;
    }
    await sleep(100);
  }
  throw new Error('server did not become healthy: ' + last);
}

// ---------------------------------------------------------------------------
// Step 5 — minimal CDP client over Node's built-in WebSocket
// ---------------------------------------------------------------------------

class CDP {
  constructor(ws) {
    this.ws = ws;
    this.nextId = 1;
    this.pending = new Map();
    this.handlers = new Map();
    ws.addEventListener('message', (ev) => this._message(ev.data));
    ws.addEventListener('close', () => {
      for (const { reject } of this.pending.values()) reject(new Error('CDP connection closed'));
      this.pending.clear();
    });
  }

  static async connect(url, timeoutMs = 15000) {
    const ws = new WebSocket(url);
    await new Promise((resolve, reject) => {
      const t = setTimeout(() => reject(new Error('timed out connecting to DevTools')), timeoutMs);
      ws.addEventListener('open', () => { clearTimeout(t); resolve(); }, { once: true });
      ws.addEventListener('error', () => { clearTimeout(t); reject(new Error('DevTools WebSocket error')); }, { once: true });
    });
    return new CDP(ws);
  }

  _message(raw) {
    let msg;
    try { msg = JSON.parse(typeof raw === 'string' ? raw : raw.toString()); } catch { return; }
    if (msg.id !== undefined) {
      const p = this.pending.get(msg.id);
      if (!p) return;
      this.pending.delete(msg.id);
      if (msg.error) p.reject(new Error(`${p.method}: ${msg.error.message}`));
      else p.resolve(msg.result);
      return;
    }
    const list = this.handlers.get(msg.method);
    if (list) for (const fn of list) {
      try { fn(msg.params, msg.sessionId); } catch (err) { warn('handler error:', err.message); }
    }
  }

  send(method, params = {}, sessionId, timeoutMs = 30000) {
    const id = this.nextId++;
    const payload = { id, method, params };
    if (sessionId) payload.sessionId = sessionId;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`${method} timed out after ${timeoutMs}ms`));
      }, timeoutMs);
      this.pending.set(id, {
        method,
        resolve: (v) => { clearTimeout(timer); resolve(v); },
        reject: (e) => { clearTimeout(timer); reject(e); },
      });
      try { this.ws.send(JSON.stringify(payload)); } catch (err) { clearTimeout(timer); reject(err); }
    });
  }

  on(method, fn) {
    if (!this.handlers.has(method)) this.handlers.set(method, []);
    this.handlers.get(method).push(fn);
  }

  close() { try { this.ws.close(); } catch { /* ignore */ } }
}

// ---------------------------------------------------------------------------
// Step 6 — page controller
// ---------------------------------------------------------------------------

const emptyCollector = () => ({
  consoleErrors: [],
  pageErrors: [],
  failedRequests: [],
  aborted: [],
  responses: [],
  docStatus: null,
  finalUrl: null,
});

class Page {
  constructor(cdp, sessionId) {
    this.cdp = cdp;
    this.sid = sessionId;
    this.collector = emptyCollector();
    this._loadWaiters = [];
    this.wire();
  }

  send(method, params) { return this.cdp.send(method, params, this.sid); }

  wire() {
    const c = this.cdp;
    c.on('Runtime.consoleAPICalled', (p, sid) => {
      if (sid !== this.sid) return;
      // Only errors count as failures; warnings are deliberately ignored.
      if (p.type !== 'error' && p.type !== 'assert') return;
      const text = (p.args || []).map((a) => a.value ?? a.description ?? a.unserializableValue ?? `[${a.type}]`).join(' ');
      this.collector.consoleErrors.push({
        kind: 'console', level: p.type, text: text.slice(0, 400),
        where: p.stackTrace?.callFrames?.[0]
          ? `${p.stackTrace.callFrames[0].url || ''}:${p.stackTrace.callFrames[0].lineNumber ?? ''}`
          : '',
      });
    });
    c.on('Runtime.exceptionThrown', (p, sid) => {
      if (sid !== this.sid) return;
      const d = p.exceptionDetails || {};
      this.collector.pageErrors.push({
        kind: 'exception',
        text: (d.exception?.description || d.text || 'uncaught error').split('\n')[0].slice(0, 400),
        where: d.url ? `${d.url}:${d.lineNumber ?? ''}` : '',
      });
    });
    c.on('Log.entryAdded', (p, sid) => {
      if (sid !== this.sid) return;
      const e = p.entry || {};
      if (e.level !== 'error') return;
      this.collector.consoleErrors.push({
        kind: 'log', level: 'error', text: String(e.text || '').slice(0, 400),
        where: e.url ? `${e.url}:${e.lineNumber ?? ''}` : (e.source || ''),
      });
    });
    c.on('Network.responseReceived', (p, sid) => {
      if (sid !== this.sid) return;
      const r = p.response || {};
      this.collector.responses.push({ url: r.url, status: r.status, type: p.type });
      if (p.type === 'Document') this.collector.docStatus = r.status;
      if (r.status >= 400) {
        this.collector.failedRequests.push({
          url: r.url, status: r.status, kind: 'http',
          type: p.type || '',
        });
      }
    });
    c.on('Network.loadingFailed', (p, sid) => {
      if (sid !== this.sid) return;
      const rec = { url: p.url || '', errorText: p.errorText || 'failed', type: p.type || '', canceled: !!p.canceled };
      if (rec.canceled || /abort/i.test(rec.errorText)) this.collector.aborted.push(rec);
      else this.collector.failedRequests.push({ ...rec, kind: 'network' });
    });
  }

  async enable() {
    await this.send('Page.enable');
    await this.send('Runtime.enable');
    await this.send('Network.enable');
    await this.send('Log.enable', { level: 'verbose' }).catch(() => this.send('Log.enable'));
  }

  reset() { this.collector = emptyCollector(); }

  onceLoad(timeoutMs = 25000) {
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this._loadWaiters = this._loadWaiters.filter((w) => w.timer !== timer);
        reject(new Error('page load timed out'));
      }, timeoutMs);
      const waiter = { timer, fn: () => resolve() };
      this._loadWaiters.push(waiter);
    });
  }

  attachLoadEvent() {
    this.cdp.on('Page.loadEventFired', (p, sid) => {
      if (sid !== this.sid) return;
      const waiters = this._loadWaiters.splice(0, this._loadWaiters.length);
      for (const w of waiters) { clearTimeout(w.timer); w.fn(); }
    });
  }

  async evaluate(expression, { awaitPromise = false } = {}) {
    const res = await this.send('Runtime.evaluate', {
      expression, returnByValue: true, awaitPromise, userGesture: true,
    });
    if (res.exceptionDetails) {
      throw new Error('evaluate failed: ' + (res.exceptionDetails.exception?.description || res.exceptionDetails.text));
    }
    return res.result?.value;
  }

  async viewport(v) {
    await this.send('Emulation.setDeviceMetricsOverride', {
      width: v.width, height: v.height, deviceScaleFactor: v.scale, mobile: v.mobile,
    });
    if (v.mobile) {
      await this.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 5 });
    }
  }

  async goto(url, { settle = opts.settle } = {}) {
    this.reset();
    const loaded = this.onceLoad();
    const res = await this.send('Page.navigate', { url });
    if (res.errorText) throw new Error('navigate failed: ' + res.errorText);
    await loaded;
    await this.settle(settle);
    return this.info();
  }

  async settle(ms) {
    await this.evaluate('document.fonts && document.fonts.ready ? document.fonts.ready.then(() => true) : true', { awaitPromise: true })
      .catch(() => {});
    if (ms > 0) await sleep(ms);
  }

  // Scroll through the document so IntersectionObserver reveals fire, then
  // return to the top. Keeps the real animations intact while making sure a
  // screenshot never shows content stuck at opacity:0.
  async revealSweep() {
    await this.evaluate(`(async () => {
      const step = Math.max(240, Math.round(window.innerHeight * 0.75));
      const total = document.documentElement.scrollHeight;
      for (let y = 0; y <= total; y += step) {
        window.scrollTo(0, y);
        await new Promise((r) => setTimeout(r, 45));
      }
      window.scrollTo(0, 0);
      await new Promise((r) => setTimeout(r, 140));
      return true;
    })()`, { awaitPromise: true }).catch(() => {});
  }

  async info() {
    const [url, title] = await Promise.all([
      this.evaluate('location.href').catch(() => null),
      this.evaluate('document.title').catch(() => null),
    ]);
    this.collector.finalUrl = url;
    return { url, title };
  }

  async metrics() {
    return this.evaluate(`(() => {
      const de = document.documentElement;
      // clientWidth is the layout viewport minus the scrollbar; under mobile
      // emulation window.innerWidth can report the *visual* viewport instead,
      // so the layout width is the honest basis for an overflow measurement.
      const innerWidth = window.innerWidth;
      const layoutWidth = de.clientWidth || innerWidth;
      const scrollWidth = Math.max(de.scrollWidth, document.body ? document.body.scrollWidth : 0);
      const offenders = [];
      const nodes = document.querySelectorAll('body *');
      // An element hanging outside the viewport is only a defect if no
      // ancestor clips it — a marquee inside overflow:hidden is intentional.
      const clipped = (el) => {
        for (let a = el.parentElement; a && a !== document.body; a = a.parentElement) {
          const ox = getComputedStyle(a).overflowX;
          if (ox === 'hidden' || ox === 'clip' || ox === 'auto' || ox === 'scroll') return true;
        }
        return false;
      };
      for (let i = 0; i < nodes.length && offenders.length < 8; i++) {
        const el = nodes[i];
        const r = el.getBoundingClientRect();
        if (r.width === 0 && r.height === 0) continue;
        if (clipped(el)) continue;
        // Only the right-hand edge matters: in a left-to-right document an
        // element parked off the left edge (a closed drawer) cannot make the
        // page scroll, but one past the right edge clips real content.
        if (r.right > layoutWidth + 1) {
          const cls = (el.className && el.className.baseVal !== undefined ? el.className.baseVal : el.className) || '';
          offenders.push({
            selector: el.tagName.toLowerCase()
              + (el.id ? '#' + el.id : '')
              + (typeof cls === 'string' && cls ? '.' + cls.trim().split(/\\s+/).slice(0, 3).join('.') : ''),
            left: Math.round(r.left), right: Math.round(r.right), width: Math.round(r.width),
          });
        }
      }
      // Interaction audit: for every visible control, is it actually the top
      // element at its own centre? A mismatch means something overlaps it and
      // a real user cannot click/type it.
      const controls = Array.from(document.querySelectorAll(
        'a[href], button, input, select, textarea, summary, [role="button"]'));
      const blocked = [];
      let controlCount = 0;
      for (const el of controls) {
        const r = el.getBoundingClientRect();
        if (r.width < 2 || r.height < 2) continue;
        // Only probe a control whose centre really is on screen. Clamping an
        // off-screen control to the viewport edge would sample somebody else
        // and report a overlap that does not exist.
        const cx = r.x + r.width / 2;
        const cy = r.y + r.height / 2;
        if (cx < 0 || cy < 0 || cx >= window.innerWidth || cy >= window.innerHeight) continue;
        const cs = getComputedStyle(el);
        if (cs.visibility === 'hidden' || cs.display === 'none' || Number(cs.opacity) === 0) continue;
        // An ancestor may be transparent rather than the control itself: a
        // [data-reveal] wrapper sits at opacity 0 until its observer fires, and
        // every child then computes to opacity 1. Such a control is not
        // "covered", it is simply not on screen yet, so it is not an overlap.
        let invisibleAncestor = false;
        for (let a = el.parentElement; a; a = a.parentElement) {
          const acs = getComputedStyle(a);
          if (acs.display === 'none' || acs.visibility === 'hidden'
              || Number(acs.opacity) === 0) { invisibleAncestor = true; break; }
        }
        if (invisibleAncestor) continue;
        controlCount++;
        const top = document.elementFromPoint(cx, cy);
        if (!top) continue;
        if (top === el || el.contains(top) || top.contains(el)) continue;
        const cls = (typeof el.className === 'string' ? el.className : '') || '';
        const tcls = (typeof top.className === 'string' ? top.className : '') || '';
        blocked.push({
          control: el.tagName.toLowerCase()
            + (el.id ? '#' + el.id : '')
            + (cls ? '.' + cls.trim().split(/\\s+/).slice(0, 2).join('.') : ''),
          coveredBy: top.tagName.toLowerCase()
            + (top.id ? '#' + top.id : '')
            + (tcls ? '.' + tcls.trim().split(/\\s+/).slice(0, 2).join('.') : ''),
          rect: { x: Math.round(r.x), y: Math.round(r.y), width: Math.round(r.width), height: Math.round(r.height) },
          text: (el.textContent || '').trim().replace(/\s+/g, ' ').slice(0, 48),
          href: el.getAttribute('href') || null,
        });
        if (blocked.length >= 12) break;
      }

      const sheets = Array.from(document.styleSheets);
      let ruleCount = 0;
      const ruleLists = [];
      for (const s of sheets) {
        try { ruleLists.push(Array.from(s.cssRules || [])); ruleCount += (s.cssRules || []).length; }
        catch { ruleCount += 0; }
      }
      const cs = getComputedStyle(document.body);
      const rootCs = getComputedStyle(de);
      const token = (name) => rootCs.getPropertyValue(name).trim();
      // An off-canvas drawer translated off-screen inflates scrollWidth in
      // some engines without the page actually being horizontally scrollable,
      // so prove it: try to scroll right and see whether the viewport moves.
      const prevX = window.scrollX;
      window.scrollTo(99999, window.scrollY);
      const scrolledTo = window.scrollX;
      window.scrollTo(prevX, window.scrollY);
      // The right-most edge any element reaches is the honest content width.
      let contentRight = 0;
      for (let i = 0; i < nodes.length; i++) {
        const r = nodes[i].getBoundingClientRect();
        if (r.width === 0 && r.height === 0) continue;
        if (r.right > contentRight) contentRight = r.right;
      }

      // A table wider than its card is clipped by the card's overflow, which
      // the page-level overflow check above can never see: the pixels simply
      // stop at the card edge. Measure every table against its own box.
      const clippedTables = [];
      for (const t of document.querySelectorAll('table.data-table, .table')) {
        const holder = t.closest('.card--table, .table-wrap, .card');
        if (!holder) continue;
        const ox = getComputedStyle(holder).overflowX;
        if (ox === 'auto' || ox === 'scroll') continue;   // deliberately scrollable
        const hidden = ox === 'hidden' || ox === 'clip';
        const excess = Math.round(t.getBoundingClientRect().width - holder.clientWidth);
        if (excess <= 1) continue;
        clippedTables.push({
          table: (t.getAttribute('data-table') || t.className.trim().split(/\s+/)[0] || 'table'),
          holder: (typeof holder.className === 'string' ? holder.className.trim().split(/\s+/).slice(0, 2).join('.') : ''),
          excessPx: excess,
          scrollable: hidden ? false : true,
        });
      }

      return {
        innerWidth, innerHeight: window.innerHeight,
        layoutWidth,
        scrollWidth, clientWidth: de.clientWidth,
        contentRight: Math.round(contentRight),
        scrollsX: scrolledTo > 0,
        scrollAttemptPx: Math.round(scrolledTo),
        overflowPx: Math.max(0, scrollWidth - layoutWidth),
        docHeight: de.scrollHeight,
        offenders,
        controls: controlCount,
        blocked,
        clippedTables,
        styles: {
          styleSheets: sheets.length,
          cssRules: ruleCount,
          bodyFontFamily: cs.fontFamily,
          bodyBackgroundColor: cs.backgroundColor,
          bodyColor: cs.color,
          tokens: { bg: token('--bg'), accent: token('--accent'), sidebar: token('--sidebar-w') },
        },
      };
    })()`);
  }

  // Per-container resolved style + how many CSS rules actually match it.
  async styleProbe(selectors) {
    const list = JSON.stringify(selectors);
    return this.evaluate(`(() => {
      const sels = ${list};
      const sheets = [];
      for (const s of Array.from(document.styleSheets)) {
        try { sheets.push(Array.from(s.cssRules || [])); } catch { /* cross-origin */ }
      }
      const all = sheets.flat();
      const props = ['display', 'position', 'width', 'height', 'overflowX', 'overflowY',
                     'backgroundColor', 'color', 'fontFamily', 'fontSize', 'padding', 'zIndex'];
      const out = [];
      for (const sel of sels) {
        let el = null;
        try { el = document.querySelector(sel); } catch { el = null; }
        if (!el) { out.push({ selector: sel, found: false }); continue; }
        const cs = getComputedStyle(el);
        const style = {};
        for (const p of props) style[p] = cs.getPropertyValue(p);
        const rect = el.getBoundingClientRect();
        let matching = 0;
        for (const rule of all) {
          if (!rule.selectorText) continue;
          for (const part of rule.selectorText.split(',')) {
            try { if (el.matches(part.trim())) { matching++; break; } } catch { /* invalid */ }
          }
        }
        out.push({
          selector: sel, found: true, matchingRules: matching,
          rect: { x: Math.round(rect.x), y: Math.round(rect.y), width: Math.round(rect.width), height: Math.round(rect.height) },
          style,
        });
      }
      return out;
    })()`);
  }

  async elementHref(selector) {
    return this.evaluate(`(() => { const el = document.querySelector(${JSON.stringify(selector)}); return el ? el.getAttribute('href') : null; })()`);
  }

  async json(pathname) {
    return this.evaluate(`fetch(${JSON.stringify(pathname)}, { credentials: 'same-origin' })
        .then((r) => r.ok ? r.json() : null).catch(() => null)`, { awaitPromise: true });
  }

  async screenshot(file, { full = false } = {}) {
    let data;
    try {
      const res = await this.send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: full });
      data = res.data;
    } catch (err) {
      if (!full) throw err;
      // Older/newer Chrome may reject captureBeyondViewport; fall back to a
      // clip built from the real layout metrics.
      const m = await this.send('Page.getLayoutMetrics');
      const size = m.cssContentSize || m.contentSize;
      const res = await this.send('Page.captureScreenshot', {
        format: 'png',
        clip: { x: 0, y: 0, width: size.width, height: size.height, scale: 1 },
      });
      data = res.data;
    }
    writeFileSync(file, Buffer.from(data, 'base64'));
  }

  // Real user interaction through the browser input pipeline: DOM focus,
  // keystroke-level text insertion and a real mouse press/release.
  async focus(selector) {
    const doc = await this.send('DOM.getDocument', { depth: -1, pierce: false });
    const node = await this.send('DOM.querySelector', { nodeId: doc.root.nodeId, selector });
    if (!node?.nodeId) throw new Error('no element for selector ' + selector);
    await this.send('DOM.focus', { nodeId: node.nodeId });
    return node.nodeId;
  }

  async type(selector, text) {
    await this.focus(selector);
    await this.send('Input.insertText', { text });
    return this.evaluate(
      `document.querySelector(${JSON.stringify(selector)}).value`,
    );
  }

  async click(selector) {
    const box = await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) return null;
      el.scrollIntoView({ block: 'center', inline: 'center' });
      const r = el.getBoundingClientRect();
      return { x: Math.round(r.x + r.width / 2), y: Math.round(r.y + r.height / 2) };
    })()`);
    if (!box) throw new Error('no element for selector ' + selector);
    await sleep(80);
    await this.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: box.x, y: box.y, buttons: 0 });
    await this.send('Input.dispatchMouseEvent', {
      type: 'mousePressed', x: box.x, y: box.y, button: 'left', clickCount: 1, buttons: 1,
    });
    await sleep(40);
    await this.send('Input.dispatchMouseEvent', {
      type: 'mouseReleased', x: box.x, y: box.y, button: 'left', clickCount: 1, buttons: 0,
    });
  }

  // What is actually on top at the centre of an element? A different element
  // here means something is overlapping it — the classic "unclickable button".
  async topElementAt(selector) {
    return this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) return null;
      const r = el.getBoundingClientRect();
      const t = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2);
      if (!t) return null;
      const cls = (typeof t.className === 'string' ? t.className : '') || '';
      return t.tagName.toLowerCase()
        + (t.id ? '#' + t.id : '')
        + (cls ? '.' + cls.trim().split(/\\s+/).slice(0, 3).join('.') : '');
    })()`);
  }
}

// ---------------------------------------------------------------------------
// Chrome
// ---------------------------------------------------------------------------

async function launchChrome(profileDir) {
  rmSync(profileDir, { recursive: true, force: true });
  mkdirSync(profileDir, { recursive: true });
  const args = [
    '--headless=new',
    '--disable-gpu',
    '--remote-debugging-port=0',
    `--user-data-dir=${profileDir}`,
    '--no-first-run',
    '--no-default-browser-check',
    '--disable-background-timer-throttling',
    '--disable-backgrounding-occluded-windows',
    '--disable-renderer-backgrounding',
    '--window-size=1440,900',
    'about:blank',
  ];
  const child = spawn(CHROME, args, { cwd: ROOT, stdio: ['ignore', 'ignore', 'pipe'] });
  const entry = track(child, 'chrome');
  let stderr = '';
  child.stderr.on('data', (d) => { stderr += d.toString(); });

  const endpoint = await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(
      'Chrome did not print a DevTools endpoint.\n--- chrome stderr (tail) ---\n' + stderr.split('\n').slice(-25).join('\n'),
    )), 30000);
    const check = () => {
      const m = stderr.match(/DevTools listening on (ws:\/\/\S+)/);
      if (m) { clearTimeout(timer); resolve(m[1]); return; }
      if (entry.exited) {
        clearTimeout(timer);
        reject(new Error('Chrome exited during start-up (code=' + entry.code + ' signal=' + entry.signal + ')\n' + stderr.split('\n').slice(-25).join('\n')));
        return;
      }
      setTimeout(check, 100);
    };
    check();
  });
  entry.endpoint = endpoint;
  entry.stderr = () => stderr;
  return entry;
}

// ---------------------------------------------------------------------------
// Main
// ---------------------------------------------------------------------------

const SHOTS_DIR = path.join(opts.out, 'shots');
const FULL_DIR = path.join(opts.out, 'full');

async function main() {
  mkdirSync(opts.out, { recursive: true });
  rmSync(SHOTS_DIR, { recursive: true, force: true });
  mkdirSync(SHOTS_DIR, { recursive: true });
  if (opts.full) { rmSync(FULL_DIR, { recursive: true, force: true }); mkdirSync(FULL_DIR, { recursive: true }); }

  await ensureBinary();
  const copied = copyDatabase();
  log(`db: copied ${copied.join(', ')} -> .tmp/visual-db (real database untouched)`);

  const port = await freePort();
  const base = `http://127.0.0.1:${port}`;
  const server = track(
    spawn(BIN, [], {
      cwd: ROOT,
      stdio: ['ignore', 'pipe', 'pipe'],
      env: {
        ...process.env,
        NEXUS_ADDR: `127.0.0.1:${port}`,
        NEXUS_DB: DB_PATH,
        NEXUS_SEED: 'false',
        NEXUS_LOG_LEVEL: 'warn',
      },
    }),
    'nexus',
  );
  let serverLog = '';
  server.child.stdout.on('data', (d) => { serverLog += d; });
  server.child.stderr.on('data', (d) => { serverLog += d; });
  log(`server: pid ${server.child.pid} on ${base} (db .tmp/visual-db/nexus.db, seed=false)`);

  await waitForHealth(base, server);
  log('server: /healthz ok');

  const chromeEntry = await launchChrome(path.join(ROOT, '.tmp', 'visual-profile'));
  log(`chrome: pid ${chromeEntry.child.pid} ${chromeEntry.endpoint}`);

  const cdp = await CDP.connect(chromeEntry.endpoint);
  let browserVersion = {};
  try {
    // Ask the browser itself rather than scraping its HTTP endpoint, which
    // rejects requests whose Host header is not an allowed one.
    const v = await cdp.send('Browser.getVersion');
    browserVersion = {
      Browser: `${v.product} ${v.revision}`,
      userAgent: v.userAgent,
      protocolVersion: v.protocolVersion,
    };
  } catch { /* version is informational only */ }

  try {
    const { targetId } = await cdp.send('Target.createTarget', { url: 'about:blank' });
    const { sessionId } = await cdp.send('Target.attachToTarget', { targetId, flatten: true });
    const page = new Page(cdp, sessionId);
    page.attachLoadEvent();
    await page.enable();

    const run = {
      generatedAt: new Date().toISOString(),
      tool: 'scripts/visual.mjs',
      strict: opts.strict,
      base,
      serverPid: server.child.pid,
      chromePid: chromeEntry.child.pid,
      chrome: browserVersion['Browser'] || 'unknown',
      database: '.tmp/visual-db/nexus.db',
      viewports: VIEWPORTS.map((v) => `${v.name} ${v.width}x${v.height}@${v.scale}x`),
      pages: [],
      notes: [],
    };

    const selected = PAGES.filter((p) => {
      if (!opts.pages) return true;
      return opts.pages.some((f) => p.key === f || p.key.includes(f) || p.path.includes(f));
    });
    if (!selected.length) throw new Error('no pages match the --pages filter: ' + opts.pages.join(','));

    const discovered = new Map();
    const results = [];
    const failures = [];
    let signedIn = false;

    for (const def of selected) {
      // Detail pages carry a real record id/slug discovered from the running
      // app (rendered link first, JSON API as the fallback). Nothing is
      // invented: an undiscoverable detail page is reported and skipped.
      let def2 = def;
      if (def.path.includes('{')) {
        const href = await discover(page, def, discovered, run, base);
        if (!href) {
          run.notes.push(`${def.key}: no real record found for ${def.path}; page skipped (nothing invented)`);
          continue;
        }
        def2 = { ...def, path: href };
      }

      // The sign-in page has to be rendered before a session exists, because
      // /admin/login redirects an authenticated visitor straight to the console.
      if (def2.auth && !signedIn) signedIn = await signIn(page, base, run);

      for (const v of VIEWPORTS) {
        const label = `${def2.key}.${v.name}`;
        const record = {
          key: def2.key, family: def2.family, path: def2.path, viewport: v.name,
          width: v.width, height: v.height, screenshot: null, notes: [],
        };
        try {
          await page.viewport(v);
          const url = base + def2.path;
          const info = await page.goto(url);
          record.url = info.url;
          record.title = info.title;
          record.status = page.collector.docStatus;

          // A guarded page that bounced to the sign-in screen is not a render.
          if (def2.auth && /\/admin\/login/.test(record.url || '')) {
            record.notes.push('redirected to /admin/login: administrator session missing');
            failures.push(`${label}: redirected to the sign-in page`);
          }

          await page.revealSweep();
          const metrics = await page.metrics();
          record.metrics = metrics;
          record.styleProbe = await page.styleProbe(STYLE_SELECTORS[def2.family] || STYLE_SELECTORS.site);

          const shot = path.join(SHOTS_DIR, `${label}.png`);
          await page.screenshot(shot);
          record.screenshot = path.relative(ROOT, shot);
          if (opts.full) {
            const full = path.join(FULL_DIR, `${label}.full.png`);
            await page.screenshot(full, { full: true });
            record.screenshotFull = path.relative(ROOT, full);
          }

          record.consoleErrors = page.collector.consoleErrors;
          record.pageErrors = page.collector.pageErrors;
          record.failedRequests = page.collector.failedRequests;
          record.abortedRequests = page.collector.aborted.length;
          record.unstyled = !metrics.styles || metrics.styles.cssRules === 0;

          results.push(record);
          run.pages.push(record);
          log(line(record, failures));
        } catch (err) {
          record.error = String(err && err.message || err);
          failures.push(`${label}: ${record.error}`);
          results.push(record);
          run.pages.push(record);
          log(line(record, failures, true));
        }
      }

    }

    cdp.close();

    // ---- report ----------------------------------------------------------
    const summary = {
      pages: run.pages.length,
      screenshots: run.pages.filter((p) => p.screenshot).length,
      consoleErrors: run.pages.reduce((n, p) => n + (p.consoleErrors?.length || 0), 0),
      pageErrors: run.pages.reduce((n, p) => n + (p.pageErrors?.length || 0), 0),
      failedRequests: run.pages.reduce((n, p) => n + (p.failedRequests?.length || 0), 0),
      horizontalOverflow: run.pages.filter((p) => (p.metrics?.overflowPx || 0) > 1).length,
      unstyled: run.pages.filter((p) => p.unstyled).length,
      errors: failures.length,
    };
    run.summary = summary;
    const reportPath = path.join(opts.out, 'report.json');
    writeFileSync(reportPath, JSON.stringify(run, null, 2) + '\n');
    writeFileSync(path.join(opts.out, 'server.log'), serverLog);
    writeFileSync(path.join(opts.out, 'chrome.log'), chromeEntry.stderr());

    log('');
    log(`report: ${path.relative(ROOT, reportPath)}`);
    log(`shots:  ${path.relative(ROOT, SHOTS_DIR)}`);
    log(`summary: ${summary.screenshots}/${summary.pages} screenshots, `
      + `${summary.consoleErrors} console errors, ${summary.pageErrors} page errors, `
      + `${summary.failedRequests} failed requests, ${summary.horizontalOverflow} overflowing pages`);

    if (failures.length) {
      log('');
      for (const f of failures) warn('problem: ' + f);
    }
    if (opts.strict) {
      const bad = summary.consoleErrors + summary.pageErrors + summary.failedRequests
        + summary.horizontalOverflow + summary.errors;
      if (bad > 0) {
        warn(`--strict: ${bad} problem(s) found; see ${path.relative(ROOT, reportPath)}`);
        return 1;
      }
    }
    return 0;
  } finally {
    cdp.close();
    await stopChild(chromeEntry);
    await stopChild(server);
  }
}

function line(record, failures, isError = false) {
  const m = record.metrics || {};
  const cells = [
    pad(record.key, 15),
    pad(record.viewport, 8),
    pad(record.status ?? (isError ? 'ERR' : '-'), 5),
    pad(record.consoleErrors?.length ?? 0, 4),
    pad(record.pageErrors?.length ?? 0, 4),
    pad(record.failedRequests?.length ?? 0, 4),
    pad(m.scrollWidth !== undefined ? `${m.scrollWidth}/${m.innerWidth}` : '-', 12),
    pad(m.overflowPx > 1 ? `+${m.overflowPx}` : 'ok', 6),
    pad(record.unstyled ? 'UNSTYLED' : (m.styles?.cssRules ? 'styled' : '?'), 8),
  ];
  return cells.join(' ') + '  ' + (record.screenshot || record.error || '');
}

function header() {
  return [
    pad('PAGE', 15), pad('VIEW', 8), pad('HTTP', 5), pad('CON', 4), pad('ERR', 4),
    pad('REQ', 4), pad('SCROLL/W', 12), pad('OVF', 6), pad('CSS', 8), 'SCREENSHOT',
  ].join(' ');
}

// Resolve a detail page URL from the list page that was just rendered, falling
// back to the JSON API so the harness never guesses an identifier.
async function discover(page, def, discovered, run, base) {
  const d = def.discover;
  if (discovered.has(def.key)) return discovered.get(def.key);
  // Walk the real list page in the browser first: the identifier we capture is
  // then guaranteed to be one the UI itself links to.
  let href = null;
  try {
    await page.goto(base + d.from, { settle: 150 });
    href = await page.elementHref(d.css);
  } catch { /* list page may have failed */ }
  if (!href) {
    // Fall back to the JSON API the console itself uses.
    try {
      const json = await page.json(d.api);
      href = d.pick(json) || null;
    } catch { href = null; }
  }
  if (href && !href.startsWith('/')) href = '/' + href;
  discovered.set(def.key, href);
  if (!href) run.notes.push(`${def.key}: could not discover a real record via ${d.from} (${d.css}) or ${d.api}`);
  return href;
}

// Sign in through the real sign-in form: real focus, real keystrokes, real
// mouse press on the submit button. If the button turns out to be covered by
// another element (a genuine layout defect), the submission falls back to the
// form's own requestSubmit() so the rest of the run can still be captured —
// and the obstruction is reported, never hidden.
async function signIn(page, base, run) {
  try {
    await page.goto(base + '/admin/login');
    const csrf = await page.evaluate(`(() => {
      const input = document.querySelector('form input[name="csrf_token"]');
      if (input && input.value) return input.value;
      const meta = document.querySelector('meta[name="csrf-token"]');
      return meta ? meta.content : '';
    })()`);
    run.notes.push(`login: scraped csrf token (${csrf ? csrf.length + ' chars' : 'the form exposes none'})`);

    await page.type('#email', ADMIN_EMAIL);
    await page.type('#password', ADMIN_PASSWORD);

    const covered = await page.topElementAt('.auth__form button[type="submit"]');
    const loaded = page.onceLoad(30000);
    await page.click('.auth__form button[type="submit"]');

    let navigated = true;
    try { await loaded; } catch { navigated = false; }
    if (!navigated) {
      run.notes.push(
        'login: the submit button did not take a real click'
        + (covered ? ` (covered by ${covered})` : '')
        + '; submitted the form with requestSubmit() instead',
      );
      const loaded2 = page.onceLoad(30000);
      await page.evaluate(`(() => {
        const f = document.querySelector('.auth__form');
        if (f.requestSubmit) f.requestSubmit(); else f.submit();
        return true;
      })()`);
      await loaded2;
    }
    await page.settle(400);
    const info = await page.info();
    const ok = /\/admin(\/|$|\?)/.test(info.url || '') && !/\/admin\/login/.test(info.url || '');
    run.notes.push(`login: ${ok ? 'authenticated' : 'FAILED'} -> ${info.url}`);
    if (!ok) warn('admin sign-in did not reach the console: ' + info.url);
    return ok;
  } catch (err) {
    warn('admin sign-in error: ' + (err && err.message));
    run.notes.push('login: error ' + (err && err.message));
    return false;
  }
}

log(header());
main()
  .then(async (code) => { await shutdown(); process.exit(code); })
  .catch(async (err) => {
    warn('fatal: ' + (err && err.stack ? err.stack : String(err)));
    await shutdown();
    process.exit(1);
  });
