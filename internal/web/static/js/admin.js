// NEXUS console behaviour. Every feature here is progressive enhancement: the
// pages post real forms and render real data without any of this running.
import { $, $$, on, debounce, escapeHTML, focusables, prefersReducedMotion } from './dom.js';
import { notify, showQueryNotices } from './toast.js';
import { api } from './api.js';
import { autoInit, refreshChart } from './charts.js';

const consoleRoot = $('[data-console]');
const csrfMeta = $('meta[name="csrf-token"]');
const CSRF = (csrfMeta && csrfMeta.content) || '';

// ---------------------------------------------------------------------------
// Sidebar, topbar, admin menu
// ---------------------------------------------------------------------------

function initSidebar() {
  const sidebar = $('[data-sidebar]');
  const toggle = $('[data-sidebar-toggle]');
  const mobile = $('[data-sidebar-mobile]');
  if (!sidebar) return;

  const setCollapsed = (collapsed) => {
    document.body.classList.toggle('console--collapsed', collapsed);
    if (toggle) {
      toggle.setAttribute('aria-expanded', String(!collapsed));
      toggle.setAttribute('aria-label', collapsed ? 'Expand navigation' : 'Collapse navigation');
    }
    try {
      localStorage.setItem('nexus.admin.collapsed', collapsed ? '1' : '0');
    } catch { /* storage may be blocked; the UI still works */ }
  };

  setCollapsed(localStorageSafeGet('nexus.admin.collapsed') === '1');

  if (toggle) on(toggle, 'click', () => setCollapsed(!document.body.classList.contains('console--collapsed')));
  const closeDrawer = () => {
    if (!document.body.classList.contains('console--nav-open')) return;
    document.body.classList.remove('console--nav-open');
    if (mobile) mobile.setAttribute('aria-expanded', 'false');
  };

  if (mobile) {
    on(mobile, 'click', () => {
      const open = document.body.classList.toggle('console--nav-open');
      mobile.setAttribute('aria-expanded', String(open));
    });
  }
  // Escape closes the mobile drawer.
  on(document, 'keydown', (event) => {
    if (event.key === 'Escape') closeDrawer();
  });
  // The open drawer is covered by a scrim painted over the main column, so a
  // tap beside the drawer lands on .console__main itself: close on that.
  on(document, 'click', (event) => {
    const target = event.target;
    if (target && target.classList && target.classList.contains('console__main')) closeDrawer();
  });
}

function initMenu() {
  const root = $('[data-menu]');
  if (!root) return;
  const button = $('[data-menu-button]', root);
  const panel = $('[data-menu-panel]', root);
  if (!button || !panel) return;

  const close = () => {
    panel.hidden = true;
    button.setAttribute('aria-expanded', 'false');
  };
  const open = () => {
    panel.hidden = false;
    button.setAttribute('aria-expanded', 'true');
    const first = $('a, button', panel);
    if (first) first.focus();
  };
  on(button, 'click', (event) => {
    event.stopPropagation();
    if (panel.hidden) open(); else close();
  });
  on(document, 'click', (event) => {
    if (!root.contains(event.target)) close();
  });
  on(document, 'keydown', (event) => {
    if (event.key === 'Escape' && !panel.hidden) {
      close();
      button.focus();
    }
  });
}

// ---------------------------------------------------------------------------
// Charts
// ---------------------------------------------------------------------------

function initCharts() {
  autoInit(document);

  const switcher = $('.range-switch');
  if (!switcher) return;
  const figure = switcher.closest('[data-chart]');
  on(switcher, 'click', async (event) => {
    const button = event.target.closest('[data-chart-range]');
    if (!button || !figure) return;
    event.preventDefault();
    $$('.range-switch__item', switcher).forEach((item) => {
      item.classList.toggle('is-active', item === button);
      item.setAttribute('aria-pressed', String(item === button));
    });
    const range = button.getAttribute('data-chart-range');
    const canvas = $('[data-chart-canvas]', figure);
    if (canvas) canvas.classList.add('is-loading');
    try {
      const payload = await api.get(`/admin/api/charts/series?metric=revenue&range=${encodeURIComponent(range)}`);
      const points = payload.points || payload.series || [];
      refreshChart(figure, { series: points });
      notify.success(`Range updated to ${range}`);
    } catch (error) {
      notify.error(error.message || 'The chart could not be reloaded');
    } finally {
      if (canvas) canvas.classList.remove('is-loading');
    }
  });
}

// ---------------------------------------------------------------------------
// Modals (focus trap, escape, restore focus)
// ---------------------------------------------------------------------------

function initModals() {
  on(document, 'click', (event) => {
    const opener = event.target.closest('[data-modal-open]');
    if (opener) {
      event.preventDefault();
      openModal($(`[data-modal="${opener.getAttribute('data-modal-open')}"]`), opener);
      return;
    }
    if (event.target.closest('[data-modal-close]')) {
      event.preventDefault();
      closeModal(event.target.closest('[data-modal]'));
    }
  });

  on(document, 'keydown', (event) => {
    const modal = $('[data-modal]:not([hidden])');
    if (!modal) return;
    if (event.key === 'Escape') {
      event.preventDefault();
      closeModal(modal);
      return;
    }
    if (event.key !== 'Tab') return;
    const items = focusables(modal);
    if (!items.length) return;
    const first = items[0];
    const last = items[items.length - 1];
    if (event.shiftKey && document.activeElement === first) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && document.activeElement === last) {
      event.preventDefault();
      first.focus();
    }
  });
}

let modalOpener = null;

function openModal(modal, opener) {
  if (!modal) return;
  modalOpener = opener || null;
  modal.hidden = false;
  document.body.classList.add('has-modal');
  const target = $('input:not([type=hidden]), button:not([data-modal-close]), select, textarea', modal) ||
    $('[data-modal-close]', modal);
  if (target) target.focus();
}

function closeModal(modal) {
  if (!modal) return;
  modal.hidden = true;
  document.body.classList.remove('has-modal');
  if (modalOpener) {
    modalOpener.focus();
    modalOpener = null;
  }
}

// ---------------------------------------------------------------------------
// Table niceties
// ---------------------------------------------------------------------------

function initTables() {
  // Sticky header offsets and skeleton removal are pure CSS/HTML; this only
  // keeps the bulk bar in sync with the checkboxes.
  const checks = $$('[data-bulk-check]');
  if (!checks.length) return;
  const bar = $('[data-bulk-bar]');
  const counter = $('[data-bulk-count]');
  const clearButton = $('[data-bulk-clear]');
  const actionSelect = $('[data-bulk-action]');
  const apply = $('[data-bulk-apply]');

  const sync = () => {
    const selected = checks.filter((check) => check.checked);
    if (bar) bar.hidden = selected.length === 0;
    if (counter) counter.textContent = String(selected.length);
    checks.forEach((check) => {
      const row = check.closest('tr');
      if (row) row.classList.toggle('is-selected', check.checked);
    });
  };

  checks.forEach((check) => on(check, 'change', sync));
  sync();

  if (clearButton) on(clearButton, 'click', () => {
    checks.forEach((check) => { check.checked = false; });
    sync();
  });

  if (apply) on(apply, 'click', async () => {
    const selected = checks.filter((check) => check.checked).map((check) => check.value);
    const action = actionSelect && actionSelect.value;
    if (!selected.length || !action) {
      notify.error('Choose an action and at least one product');
      return;
    }
    apply.disabled = true;
    try {
      const payload = await api.post('/admin/api/products/bulk', { ids: selected.map(Number), action });
      notify.success(`Applied "${action}" to ${payload.applied !== undefined ? payload.applied : selected.length} products`);
      window.setTimeout(() => window.location.reload(), 500);
    } catch (error) {
      notify.error(error.message || 'The bulk action failed');
    } finally {
      apply.disabled = false;
    }
  });
}

function initAutoSubmit() {
  $$('[data-autosubmit]').forEach((field) => {
    on(field, 'change', () => field.form && field.form.submit());
    if (field.getAttribute('type') === 'search') {
      on(field, 'input', debounce(() => field.form && field.form.submit(), 600));
    }
  });
}

// ---------------------------------------------------------------------------
// Optimistic publish toggle with rollback
// ---------------------------------------------------------------------------

function initOptimistic() {
  on(document, 'submit', (event) => {
    const form = event.target.closest('[data-publish-form]');
    if (!form) return;
    // Let the plain form post run; the button simply shows the pending state.
    const button = $('[data-publish-toggle]', form);
    if (!button) return;
    const original = button.textContent;
    button.textContent = 'Saving…';
    button.disabled = true;
    window.setTimeout(() => {
      button.textContent = original;
      button.disabled = false;
    }, 4000);
  });
}

// ---------------------------------------------------------------------------
// Product form: slug preview, specs repeater, palette picker, artwork preview
// ---------------------------------------------------------------------------

function initProductForm() {
  const form = $('[data-product-form]');
  if (!form) return;

  const source = $('[data-slug-source]', form);
  const slug = $('[data-slug-preview]', form);
  const output = $('[data-slug-output]', form);
  const slugify = (value) => String(value || '').toLowerCase().trim()
    .replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '');
  const syncSlug = () => {
    if (!output) return;
    const value = (slug && slug.value.trim()) || (source && slugify(source.value)) || '';
    output.textContent = value ? `/p/${value}` : '/p/…';
  };
  if (source) on(source, 'input', debounce(syncSlug, 120));
  if (slug) on(slug, 'input', debounce(syncSlug, 120));
  syncSlug();

  // Specs repeater
  const addRow = $('[data-spec-add]', form);
  const repeater = $('[data-specs-repeater]', form);
  const hidden = $('[data-specs-json]', form);
  const syncSpecs = () => {
    if (!hidden) return;
    const obj = {};
    $$('[data-spec-row]', repeater || form).forEach((row) => {
      const key = $('[name=spec_key]', row);
      const value = $('[name=spec_value]', row);
      if (key && key.value.trim()) obj[key.value.trim()] = value ? value.value : '';
    });
    hidden.value = JSON.stringify(obj);
  };
  if (addRow && repeater) {
    on(addRow, 'click', () => {
      const row = document.createElement('div');
      row.className = 'repeat';
      row.setAttribute('data-spec-row', '');
      row.innerHTML = '<input class="input" name="spec_key" placeholder="Key" aria-label="Specification key">' +
        '<input class="input" name="spec_value" placeholder="Value" aria-label="Specification value">' +
        '<button class="btn btn--ghost btn--sm" type="button" data-spec-remove aria-label="Remove row">&times;</button>';
      repeater.appendChild(row);
      const first = $('input', row);
      if (first) first.focus();
      syncSpecs();
    });
    on(repeater, 'click', (event) => {
      const remove = event.target.closest('[data-spec-remove]');
      if (!remove) return;
      event.preventDefault();
      const row = remove.closest('[data-spec-row]');
      if (row) row.remove();
      syncSpecs();
    });
    on(repeater, 'input', debounce(syncSpecs, 200));
  }
  syncSpecs();

  // Palette + glyph picker driving the artwork preview
  const specField = $('[data-image-spec]', form);
  const glyphSelect = $('[data-glyph-select]', form);
  const preview = $('[data-artwork-image]', form);
  const artworkURL = () => `/admin/artwork?spec=${encodeURIComponent((specField && specField.value) || '')}`;
  const refreshArtwork = () => {
    if (preview) preview.src = artworkURL();
  };
  $$('[data-palette]', form).forEach((button) => {
    on(button, 'click', () => {
      $$('[data-palette]', form).forEach((other) => other.classList.toggle('is-active', other === button));
      if (specField) specField.value = button.getAttribute('data-palette');
      if (glyphSelect) {
        const spec = safeJSON(button.getAttribute('data-palette'));
        if (spec && spec.glyph) glyphSelect.value = spec.glyph;
      }
      refreshArtwork();
    });
  });
  if (glyphSelect) {
    on(glyphSelect, 'change', () => {
      const spec = safeJSON(specField && specField.value) || {};
      spec.glyph = glyphSelect.value;
      if (specField) specField.value = JSON.stringify(spec);
      refreshArtwork();
    });
  }
  if (preview && preview.complete === false) {
    on(preview, 'error', () => {
      preview.src = '/img/product/unknown.svg';
    });
  }
}

function initInventoryForm() {
  const mode = $('[data-inv-mode]');
  const qty = $('#inv-delta');
  if (!mode || !qty) return;
  on(mode, 'change', () => {
    const absolute = mode.value === 'absolute';
    const label = qty.closest('.field') && $('label', qty.closest('.field'));
    if (label) label.textContent = absolute ? 'New stock level' : 'Quantity';
    qty.min = absolute ? '0' : '';
  });
}

// ---------------------------------------------------------------------------
// Settings: JSON field validation feedback
// ---------------------------------------------------------------------------

function initSettingsForm() {
  $$('[data-json-input]').forEach((field) => {
    const feedback = () => {
      const valid = !field.value.trim() || isJSON(field.value);
      field.classList.toggle('is-invalid', !valid);
      field.setAttribute('aria-invalid', String(!valid));
      let note = field.parentElement && $('.field__hint', field.parentElement);
      if (!note) return;
      note.textContent = valid ? note.dataset.hint || note.textContent
        : 'This value is not valid JSON.';
      if (valid && note.dataset.hint) note.textContent = note.dataset.hint;
    };
    field.dataset.hint = ($('.field__hint', field.parentElement) || {}).textContent || '';
    on(field, 'input', debounce(feedback, 250));
  });
}

// ---------------------------------------------------------------------------
// Utilities
// ---------------------------------------------------------------------------

function safeJSON(raw) {
  try {
    return JSON.parse(raw || '');
  } catch {
    return null;
  }
}

function isJSON(raw) {
  try {
    JSON.parse(raw);
    return true;
  } catch {
    return false;
  }
}

function localStorageSafeGet(key) {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

// ---------------------------------------------------------------------------
// Boot
// ---------------------------------------------------------------------------

function boot() {
  document.documentElement.classList.remove('no-js');
  document.documentElement.classList.add('js');
  initSidebar();
  initMenu();
  initCharts();
  initModals();
  initTables();
  initAutoSubmit();
  initOptimistic();
  initProductForm();
  initInventoryForm();
  initSettingsForm();
  showQueryNotices();
  if (prefersReducedMotion()) document.body.classList.add('reduce-motion');
  if (!CSRF) console.warn('admin: no CSRF token found on the page');
}

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', boot, { once: true });
} else {
  boot();
}

export { boot, openModal, closeModal, refreshChart, escapeHTML };
