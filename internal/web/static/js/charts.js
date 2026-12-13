// A tiny, dependency-free SVG chart module for the NEXUS console.
//
// It renders three chart types from plain JSON:
//   area  – time series with axes, gridlines, hover/focus tooltip
//   donut – proportional slices with a centre label
//   bars  – horizontal bars with value labels
//
// Everything is server-rendered first (each chart ships an accessible data
// table inside <details>), so this module is pure enhancement: if the script
// never runs, the numbers are still on the page.
//
// Public API:
//   renderChart(el)                  render one figure from its data-* attrs
//   autoInit(root)                   scan a subtree for [data-chart]
//   formatValue(value, kind)         money / number / percent formatting
//   destroyChart(el)                 detach listeners and timers

const SVG_NS = 'http://www.w3.org/2000/svg';

const DEFAULTS = {
  width: 720,
  height: 260,
  padding: { top: 16, right: 16, bottom: 28, left: 52 },
  gridLines: 4,
  ticks: 5,
  animationMs: 420,
  donutThickness: 0.34,
  barHeight: 22,
};

const PALETTE = [
  'var(--chart-1, #7c5cff)',
  'var(--chart-2, #12d3c6)',
  'var(--chart-3, #f5b64b)',
  'var(--chart-4, #ff7a90)',
  'var(--chart-5, #6ee7a8)',
  'var(--chart-6, #60a5fa)',
  'var(--chart-7, #c084fc)',
  'var(--chart-8, #fb923c)',
];

const state = new WeakMap();

// ---------------------------------------------------------------------------
// Formatting
// ---------------------------------------------------------------------------

export function formatValue(value, kind = 'number', currency = 'USD') {
  const n = Number(value);
  if (!Number.isFinite(n)) return String(value ?? '');
  if (kind === 'money') return money(n, currency);
  if (kind === 'percent') return `${round(n, 1)}%`;
  return new Intl.NumberFormat().format(round(n, 2));
}

function money(amount, currency) {
  try {
    return new Intl.NumberFormat(undefined, { style: 'currency', currency }).format(amount);
  } catch {
    return `$${amount.toFixed(2)}`;
  }
}

function round(value, digits) {
  const factor = 10 ** digits;
  return Math.round(value * factor) / factor;
}

function compact(value) {
  const n = Number(value) || 0;
  const abs = Math.abs(n);
  if (abs >= 1e9) return `${round(n / 1e9, 1)}B`;
  if (abs >= 1e6) return `${round(n / 1e6, 1)}M`;
  if (abs >= 1e3) return `${round(n / 1e3, 1)}k`;
  return String(round(n, 2));
}

function reducedMotion() {
  return window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false;
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function el(tag, attrs = {}, text) {
  const node = document.createElementNS(SVG_NS, tag);
  for (const [key, value] of Object.entries(attrs)) {
    if (value === null || value === undefined || value === false) continue;
    node.setAttribute(key, String(value));
  }
  if (text !== undefined) node.textContent = text;
  return node;
}

function parseAttr(node, name, fallback) {
  const raw = node.getAttribute(`data-chart-${name}`);
  if (!raw) return fallback;
  try {
    return JSON.parse(raw);
  } catch {
    return fallback;
  }
}

// niceMax grows a raw maximum into a readable axis maximum (1, 2, 2.5, 5, 10 × 10^n).
function niceMax(max, divisions) {
  if (!Number.isFinite(max) || max <= 0) return divisions;
  const rough = max / divisions;
  const magnitude = 10 ** Math.floor(Math.log10(rough));
  const normalized = rough / magnitude;
  let step;
  if (normalized <= 1) step = 1;
  else if (normalized <= 2) step = 2;
  else if (normalized <= 2.5) step = 2.5;
  else if (normalized <= 5) step = 5;
  else step = 10;
  step *= magnitude;
  return step * divisions;
}

function tooltipEl(figure) {
  let tip = figure.querySelector('[data-chart-tooltip]');
  if (!tip) {
    tip = document.createElement('div');
    tip.className = 'chart__tooltip';
    tip.setAttribute('data-chart-tooltip', '');
    tip.setAttribute('role', 'status');
    tip.hidden = true;
    figure.appendChild(tip);
  }
  return tip;
}

function showTooltip(figure, html, x, y) {
  const tip = tooltipEl(figure);
  tip.innerHTML = html;
  tip.hidden = false;
  const bounds = figure.getBoundingClientRect();
  tip.style.left = `${Math.max(4, Math.min(x - bounds.left + 12, bounds.width - tip.offsetWidth - 8))}px`;
  tip.style.top = `${Math.max(4, y - bounds.top - tip.offsetHeight - 10)}px`;
}

function hideTooltip(figure) {
  const tip = figure.querySelector('[data-chart-tooltip]');
  if (tip) tip.hidden = true;
}

// legend paints the colour key under a chart.
function legend(figure, entries) {
  const list = figure.querySelector('[data-chart-legend]');
  if (!list) return;
  list.innerHTML = '';
  entries.forEach((entry, i) => {
    const li = document.createElement('li');
    li.className = 'chart__legend-item';
    const swatch = document.createElement('span');
    swatch.className = 'chart__swatch';
    swatch.style.background = entry.color || PALETTE[i % PALETTE.length];
    const label = document.createElement('span');
    label.textContent = entry.label;
    li.append(swatch, label);
    list.appendChild(li);
  });
}

// ---------------------------------------------------------------------------
// Area / line chart
// ---------------------------------------------------------------------------

export function renderArea(figure, options = {}) {
  const points = normaliseSeries(parseAttr(figure, 'series', options.series || []));
  const format = figure.getAttribute('data-chart-format') || options.format || 'number';
  const canvas = figure.querySelector('[data-chart-canvas]');
  if (!canvas) return null;
  clear(canvas);

  const width = options.width || DEFAULTS.width;
  const height = options.height || DEFAULTS.height;
  const pad = { ...DEFAULTS.padding, ...(options.padding || {}) };

  if (!points.length) {
    canvas.appendChild(emptyState('No data in this period'));
    return null;
  }

  const svg = el('svg', {
    class: 'chart__svg', viewBox: `0 0 ${width} ${height}`,
    role: 'img', 'aria-label': figure.getAttribute('data-chart-title') || 'Chart',
    preserveAspectRatio: 'none', focusable: 'false',
  });

  const plotW = width - pad.left - pad.right;
  const plotH = height - pad.top - pad.bottom;
  const values = points.map((p) => p.value);
  const maxValue = niceMax(Math.max(...values), DEFAULTS.gridLines);
  const minValue = 0;
  const x = (i) => pad.left + (points.length === 1 ? plotW / 2 : (i / (points.length - 1)) * plotW);
  const y = (v) => pad.top + plotH - ((v - minValue) / (maxValue - minValue)) * plotH;

  // gridlines and y axis labels
  for (let i = 0; i <= DEFAULTS.gridLines; i += 1) {
    const value = minValue + ((maxValue - minValue) / DEFAULTS.gridLines) * i;
    const yy = y(value);
    svg.appendChild(el('line', {
      class: 'chart__grid', x1: pad.left, x2: pad.left + plotW, y1: yy, y2: yy,
    }));
    svg.appendChild(el('text', {
      class: 'chart__axis', x: pad.left - 8, y: yy + 4, 'text-anchor': 'end',
    }, compact(value)));
  }

  // x axis labels (thinned so they never collide)
  const step = Math.max(1, Math.ceil(points.length / 8));
  points.forEach((point, i) => {
    if (i % step !== 0 && i !== points.length - 1) return;
    svg.appendChild(el('text', {
      class: 'chart__axis', x: x(i), y: height - 8, 'text-anchor': 'middle',
    }, point.shortLabel || point.label));
  });

  // area path
  const line = points.map((p, i) => `${i === 0 ? 'M' : 'L'}${round(x(i), 2)},${round(y(p.value), 2)}`).join(' ');
  const area = `${line} L${round(x(points.length - 1), 2)},${round(y(minValue), 2)} L${round(x(0), 2)},${round(y(minValue), 2)} Z`;
  const gradientId = `grad-${Math.random().toString(36).slice(2, 8)}`;
  const defs = el('defs');
  const gradient = el('linearGradient', { id: gradientId, x1: '0', y1: '0', x2: '0', y2: '1' });
  gradient.appendChild(el('stop', { offset: '0%', 'stop-color': PALETTE[0], 'stop-opacity': '0.45' }));
  gradient.appendChild(el('stop', { offset: '100%', 'stop-color': PALETTE[0], 'stop-opacity': '0' }));
  defs.appendChild(gradient);
  svg.appendChild(defs);

  svg.appendChild(el('path', { class: 'chart__area', d: area, fill: `url(#${gradientId})` }));
  const stroke = el('path', { class: 'chart__line', d: line });
  svg.appendChild(stroke);

  // interaction layer: one invisible target per point
  const cursor = el('line', { class: 'chart__cursor', y1: pad.top, y2: pad.top + plotH, visibility: 'hidden' });
  svg.appendChild(cursor);
  const focusDot = el('circle', { class: 'chart__dot', r: 4, visibility: 'hidden' });
  svg.appendChild(focusDot);

  points.forEach((point, i) => {
    const hit = el('rect', {
      class: 'chart__hit', x: x(i) - plotW / Math.max(points.length, 1) / 2, y: pad.top,
      width: plotW / Math.max(points.length, 1), height: plotH, tabindex: '-1',
      'data-index': i, 'aria-label': `${point.label}: ${formatValue(point.value, format)}`,
    });
    const enter = (event) => {
      cursor.setAttribute('x1', x(i));
      cursor.setAttribute('x2', x(i));
      cursor.setAttribute('visibility', 'visible');
      focusDot.setAttribute('cx', x(i));
      focusDot.setAttribute('cy', y(point.value));
      focusDot.setAttribute('visibility', 'visible');
      const rect = svg.getBoundingClientRect();
      const scale = rect.width / width;
      showTooltip(figure,
        `<strong>${escapeText(point.label)}</strong><span>${formatValue(point.value, format)}</span>` +
        (point.orders ? `<em>${point.orders} orders</em>` : ''),
        (x(i) * scale), (y(point.value) * (rect.height / height)));
      if (event && typeof event.clientX === 'number') {
        const rect2 = figure.getBoundingClientRect();
        showTooltip(figure, figure.querySelector('[data-chart-tooltip]').innerHTML,
          event.clientX - rect2.left, event.clientY - rect2.top);
      }
    };
    hit.addEventListener('pointerenter', enter);
    hit.addEventListener('pointermove', enter);
    hit.addEventListener('focus', () => enter());
    hit.addEventListener('blur', () => hideTooltip(figure));
    hit.addEventListener('pointerleave', () => {
      cursor.setAttribute('visibility', 'hidden');
      focusDot.setAttribute('visibility', 'hidden');
      hideTooltip(figure);
    });
    svg.appendChild(hit);
  });

  canvas.appendChild(svg);

  if (!reducedMotion() && typeof stroke.getTotalLength === 'function') {
    try {
      const length = stroke.getTotalLength();
      stroke.style.strokeDasharray = `${length}`;
      stroke.style.strokeDashoffset = `${length}`;
      stroke.getBoundingClientRect();
      stroke.style.transition = `stroke-dashoffset ${DEFAULTS.animationMs}ms ease-out`;
      stroke.style.strokeDashoffset = '0';
    } catch {
      /* geometry unavailable: the chart is still correct, just static */
    }
  }

  legend(figure, [{ label: figure.getAttribute('data-chart-title') || 'Revenue', color: PALETTE[0] }]);
  return svg;
}

function normaliseSeries(points) {
  return (points || []).map((raw) => {
    const value = Number(raw.revenue ?? raw.value ?? raw.orders ?? 0);
    const label = String(raw.label ?? raw.day ?? '');
    return {
      value,
      label,
      shortLabel: label.length > 10 ? label.slice(5) : label,
      orders: Number(raw.orders ?? 0),
    };
  });
}

// ---------------------------------------------------------------------------
// Donut
// ---------------------------------------------------------------------------

export function renderDonut(figure, options = {}) {
  const slices = (parseAttr(figure, 'slices', options.slices || []) || [])
    .map((raw, i) => ({
      label: String(raw.label ?? raw.status ?? 'Other'),
      value: Math.max(0, Number(raw.count ?? raw.value ?? 0)),
      color: raw.color || PALETTE[i % PALETTE.length],
    }))
    .filter((s) => s.value > 0);
  const canvas = figure.querySelector('[data-chart-canvas]');
  if (!canvas) return null;
  clear(canvas);
  if (!slices.length) {
    canvas.appendChild(emptyState('No orders in this period'));
    return null;
  }

  const size = options.size || 220;
  const radius = size / 2 - 6;
  const thickness = radius * DEFAULTS.donutThickness;
  const total = slices.reduce((sum, s) => sum + s.value, 0);
  const svg = el('svg', {
    class: 'chart__svg chart__svg--donut', viewBox: `0 0 ${size} ${size}`,
    role: 'img', 'aria-label': `${figure.getAttribute('data-chart-title') || 'Distribution'}: ${total} total`,
  });

  const cx = size / 2;
  const cy = size / 2;
  let angle = -Math.PI / 2;
  slices.forEach((slice) => {
    const sweep = (slice.value / total) * Math.PI * 2;
    const path = el('path', {
      class: 'chart__slice', d: arcPath(cx, cy, radius, thickness, angle, angle + sweep),
      fill: slice.color, tabindex: '0',
      'aria-label': `${slice.label}: ${slice.value} (${Math.round((slice.value / total) * 100)}%)`,
    });
    const move = (event) => {
      const rect = figure.getBoundingClientRect();
      showTooltip(figure,
        `<strong>${escapeText(slice.label)}</strong><span>${slice.value} &middot; ${Math.round((slice.value / total) * 100)}%</span>`,
        (event.clientX || rect.left + rect.width / 2) - rect.left,
        (event.clientY || rect.top) - rect.top);
    };
    path.addEventListener('pointerenter', move);
    path.addEventListener('pointermove', move);
    path.addEventListener('focus', move);
    path.addEventListener('pointerleave', () => hideTooltip(figure));
    path.addEventListener('blur', () => hideTooltip(figure));
    svg.appendChild(path);
    angle += sweep;
  });

  svg.appendChild(el('text', { class: 'chart__centre', x: cx, y: cy - 2, 'text-anchor': 'middle' }, String(total)));
  svg.appendChild(el('text', { class: 'chart__centre-label', x: cx, y: cy + 16, 'text-anchor': 'middle' }, 'orders'));
  canvas.appendChild(svg);
  legend(figure, slices.map((s) => ({ label: `${s.label} (${s.value})`, color: s.color })));
  return svg;
}

function arcPath(cx, cy, radius, thickness, start, end) {
  const outer = radius;
  const inner = Math.max(0, radius - thickness);
  const largeArc = end - start > Math.PI ? 1 : 0;
  const p = (r, a) => `${round(cx + r * Math.cos(a), 3)},${round(cy + r * Math.sin(a), 3)}`;
  if (end - start >= Math.PI * 2 - 0.0001) {
    // Full circle: two half arcs keep the path valid in every renderer.
    return `M${p(outer, 0)} A${outer},${outer} 0 1 1 ${p(outer, Math.PI)} A${outer},${outer} 0 1 1 ${p(outer, 0)} ` +
      `M${p(inner, 0)} A${inner},${inner} 0 1 0 ${p(inner, Math.PI)} A${inner},${inner} 0 1 0 ${p(inner, 0)} Z`;
  }
  return [
    `M${p(outer, start)}`,
    `A${outer},${outer} 0 ${largeArc} 1 ${p(outer, end)}`,
    `L${p(inner, end)}`,
    `A${inner},${inner} 0 ${largeArc} 0 ${p(inner, start)}`,
    'Z',
  ].join(' ');
}

// ---------------------------------------------------------------------------
// Horizontal bars
// ---------------------------------------------------------------------------

export function renderBars(figure, options = {}) {
  const rows = (parseAttr(figure, 'rows', options.rows || []) || []).map((raw, i) => ({
    label: String(raw.label ?? raw.name ?? `#${i + 1}`),
    value: Number(raw.value ?? raw.revenue ?? raw.cents ?? 0),
    text: raw.text || '',
    count: Number(raw.count ?? 0),
    color: raw.color || PALETTE[i % PALETTE.length],
  })).filter((r) => r.value !== 0);
  const canvas = figure.querySelector('[data-chart-canvas]');
  if (!canvas) return null;
  clear(canvas);
  if (!rows.length) {
    canvas.appendChild(emptyState('Nothing to plot yet'));
    return null;
  }

  const format = figure.getAttribute('data-chart-format') || options.format || 'number';
  const rowH = options.rowHeight || DEFAULTS.barHeight;
  const gap = 14;
  const height = Math.max(120, rows.length * (rowH + gap) + 8);
  const width = options.width || DEFAULTS.width;
  const labelWidth = Math.min(180, Math.max(90, Math.round(width * 0.28)));
  const plotW = width - labelWidth - 76;
  const max = Math.max(...rows.map((r) => Math.abs(r.value))) || 1;

  const svg = el('svg', {
    class: 'chart__svg', viewBox: `0 0 ${width} ${height}`, role: 'img',
    'aria-label': figure.getAttribute('data-chart-title') || 'Bar chart',
  });

  rows.forEach((row, i) => {
    const yy = 8 + i * (rowH + gap);
    const barW = Math.max(2, (Math.abs(row.value) / max) * plotW);
    svg.appendChild(el('text', { class: 'chart__label', x: labelWidth - 10, y: yy + rowH / 2 + 4, 'text-anchor': 'end' },
      row.label.length > 22 ? `${row.label.slice(0, 21)}…` : row.label));
    svg.appendChild(el('rect', { class: 'chart__bar-track', x: labelWidth, y: yy, width: plotW, height: rowH, rx: rowH / 2 }));
    const bar = el('rect', {
      class: 'chart__bar', x: labelWidth, y: yy, width: barW, height: rowH, rx: rowH / 2,
      fill: row.color, tabindex: '0',
      'aria-label': `${row.label}: ${row.text || formatValue(row.value, format)}`,
    });
    const move = (event) => {
      const rect = figure.getBoundingClientRect();
      showTooltip(figure,
        `<strong>${escapeText(row.label)}</strong><span>${escapeText(row.text || formatValue(row.value, format))}</span>` +
        (row.count ? `<em>${row.count} units</em>` : ''),
        (event.clientX || rect.left + labelWidth) - rect.left,
        (event.clientY || rect.top) - rect.top);
    };
    bar.addEventListener('pointerenter', move);
    bar.addEventListener('pointermove', move);
    bar.addEventListener('focus', move);
    bar.addEventListener('pointerleave', () => hideTooltip(figure));
    bar.addEventListener('blur', () => hideTooltip(figure));
    svg.appendChild(bar);
    svg.appendChild(el('text', { class: 'chart__value', x: labelWidth + barW + 8, y: yy + rowH / 2 + 4 },
      row.text || compact(row.value)));

    if (!reducedMotion()) {
      bar.style.transformOrigin = `${labelWidth}px center`;
      bar.style.animation = `chart-grow ${DEFAULTS.animationMs}ms ease-out ${i * 40}ms both`;
    }
  });

  canvas.appendChild(svg);
  return svg;
}

// ---------------------------------------------------------------------------
// Entry points
// ---------------------------------------------------------------------------

function emptyState(message) {
  const holder = document.createElement('p');
  holder.className = 'chart__empty';
  holder.textContent = message;
  return holder;
}

function clear(node) {
  while (node.firstChild) node.removeChild(node.firstChild);
  hideTooltip(node.closest('[data-chart]') || document.body);
}

function escapeText(value) {
  const div = document.createElement('span');
  div.textContent = String(value ?? '');
  return div.innerHTML;
}

export function renderChart(figure, options = {}) {
  if (!figure || state.has(figure)) return;
  const kind = figure.getAttribute('data-chart-kind') || options.kind;
  let rendered = null;
  if (kind === 'donut') rendered = renderDonut(figure, options);
  else if (kind === 'bars') rendered = renderBars(figure, options);
  else rendered = renderArea(figure, options);
  if (rendered) {
    figure.setAttribute('data-chart-ready', 'true');
    state.set(figure, kind);
  }
}

export function refreshChart(figure, data, options = {}) {
  if (!figure) return;
  for (const [key, value] of Object.entries(data)) {
    figure.setAttribute(`data-chart-${key}`, JSON.stringify(value));
  }
  const canvas = figure.querySelector('[data-chart-canvas]');
  if (canvas) clear(canvas);
  renderChart(figure, options);
}

export function destroyChart(figure) {
  state.delete(figure);
  hideTooltip(figure);
}

export function autoInit(root = document) {
  root.querySelectorAll('[data-chart]:not([data-chart-ready])').forEach((figure) => renderChart(figure));
}

export default { autoInit, renderChart, refreshChart, destroyChart, formatValue, renderArea, renderDonut, renderBars };
