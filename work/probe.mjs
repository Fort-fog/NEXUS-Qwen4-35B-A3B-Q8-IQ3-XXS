import { spawn } from 'node:child_process';
import { rmSync, mkdirSync } from 'node:fs';
import net from 'node:net';
const ROOT = '/var/lib/freehand-agent/workspace/NEXUS-1797020813';
const port = await new Promise((res) => { const s = net.createServer(); s.listen(0, '127.0.0.1', () => { const p = s.address().port; s.close(() => res(p)); }); });
const base = `http://127.0.0.1:${port}`;
const srv = spawn(`${ROOT}/bin/nexus`, [], { cwd: ROOT, env: { ...process.env, NEXUS_ADDR: `127.0.0.1:${port}`, NEXUS_DB: `${ROOT}/work/browser-db/nexus.db`, NEXUS_SEED: 'false', NEXUS_LOG_LEVEL: 'error' } });
for (let i = 0; i < 80; i++) { try { if ((await fetch(base + '/')).ok) break; } catch {} await new Promise(r => setTimeout(r, 200)); }
const profile = `${ROOT}/work/chrome-probe`; rmSync(profile, { recursive: true, force: true }); mkdirSync(profile, { recursive: true });
const ch = spawn('/usr/bin/google-chrome', ['--headless=new','--disable-gpu','--remote-debugging-port=0',`--user-data-dir=${profile}`,'--no-first-run','--window-size=1440,1000','about:blank'], { stdio: ['ignore','ignore','pipe'] });
let err = ''; ch.stderr.on('data', d => err += d);
const ep = await new Promise((res, rej) => { const t = setTimeout(() => rej(new Error('no ep')), 20000); const p = () => { const m = err.match(/DevTools listening on (ws:\/\/\S+)/); if (m) { clearTimeout(t); return res(m[1]); } setTimeout(p, 100); }; p(); });
const ws = new WebSocket(ep);
await new Promise(r => ws.addEventListener('open', r, { once: true }));
let id = 0; const pend = new Map(); const han = new Map();
ws.addEventListener('message', e => { const m = JSON.parse(e.data); if (m.id !== undefined) { const p = pend.get(m.id); if (p) { pend.delete(m.id); m.error ? p.reject(new Error(m.error.message)) : p.resolve(m.result); } } else { (han.get(m.method)||[]).forEach(f => f(m.params, m.sessionId)); } });
const send = (method, params = {}, sessionId) => new Promise((res, rej) => { const i = ++id; pend.set(i, { resolve: res, reject: rej }); ws.send(JSON.stringify(sessionId ? { id: i, method, params, sessionId } : { id: i, method, params })); });
const { targetId } = await send('Target.createTarget', { url: 'about:blank' });
const { sessionId } = await send('Target.attachToTarget', { targetId, flatten: true });
const S = (m, p) => send(m, p, sessionId);
await S('Page.enable'); await S('Runtime.enable');
await S('Emulation.setDeviceMetricsOverride', { width: 1440, height: 1000, deviceScaleFactor: 1, mobile: false });
const load = new Promise(r => { const t = setTimeout(r, 20000); han.set('Page.loadEventFired', [(pp, s) => { if (s === sessionId) { clearTimeout(t); r(); } }]); });
await S('Page.navigate', { url: base + '/' });
await load;
await new Promise(r => setTimeout(r, 2500));
const out = await S('Runtime.evaluate', { returnByValue: true, expression: `(() => {
  const els = [...document.querySelectorAll('[data-add-to-cart] button[type=submit]')];
  return els.slice(0, 6).map(el => {
    el.scrollIntoView({ block: 'center' });
    const r = el.getBoundingClientRect();
    const x = r.x + r.width/2, y = r.y + r.height/2;
    const top = document.elementFromPoint(x, y);
    const cs = getComputedStyle(el);
    const card = el.closest('article, .product-card, li, div');
    const ccs = card ? getComputedStyle(card) : null;
    return { text: el.textContent.trim(), rect: [Math.round(r.x), Math.round(r.y), Math.round(r.width), Math.round(r.height)],
      top: top ? top.tagName + '.' + (typeof top.className === 'string' ? top.className.split(' ')[0] : '') : null,
      same: top ? (el === top || el.contains(top) || top.contains(el)) : false,
      op: cs.opacity, vis: cs.visibility, disp: cs.display,
      cardOp: ccs ? ccs.opacity : null, cardTransform: ccs ? ccs.transform : null,
      inViewport: x >= 0 && y >= 0 && x <= innerWidth && y <= innerHeight };
  });
})()` });
console.log(JSON.stringify(out.result.value, null, 1));
ch.kill('SIGTERM'); srv.kill('SIGTERM');
process.exit(0);
