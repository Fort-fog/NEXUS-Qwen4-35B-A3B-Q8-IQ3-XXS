// Catalog filters: the query string stays the source of truth. With JavaScript
// the form is submitted through fetch and the server-rendered catalogue region
// is swapped into the document; without it the same form performs a plain GET.
//
// The swap installs the server's own markup instead of rebuilding the grid from
// /api/products, so the cards, the chips, the pagination, the result count and
// the sidebar can never drift away from what a no-JavaScript visitor sees.
import { money, on, prefersReducedMotion } from './dom.js';
import { initCartForms } from './cart.js';
import { initReveal } from './reveal.js';

// The catalogue fragment is requested with this header: the server answers with
// the page body and leaves the chrome (header, footer, basket) alone.
const FRAGMENT_HEADER = 'X-Nexus-Fragment';
const FRAGMENT_CATALOG = 'catalog';

// popstate is a window event, so it is bound once even though the catalogue
// region is replaced on every filter change.
let historyBound = false;

export function initFilters(scope = document) {
  const root = catalogRoot(scope);
  if (!root) return;
  bindHistory();

  const form = root.querySelector('[data-filters]');
  const toggle = root.querySelector('[data-filters-toggle]');
  const sortSelect = root.querySelector('[data-sort-select]');

  if (toggle && form) {
    on(toggle, 'click', () => {
      const open = form.classList.toggle('is-open');
      toggle.setAttribute('aria-expanded', open ? 'true' : 'false');
    });
  }

  initPriceRange(root);

  if (sortSelect) {
    on(sortSelect, 'change', () => {
      // Submitting the sort form natively would drop every other filter, so
      // the order is merged into the current query and routed through the
      // catalogue instead.
      const params = currentParams();
      params.set('sort', sortSelect.value);
      params.delete('page');
      apply(root, params);
    });
  }

  if (form) {
    on(form, 'submit', (event) => {
      event.preventDefault();
      const params = new URLSearchParams();
      for (const [key, value] of new FormData(form).entries()) {
        if (String(value).trim() === '') continue;
        params.append(key, value);
      }
      if (sortSelect && sortSelect.value) params.set('sort', sortSelect.value);
      dropUntouchedPriceWindow(form, params);
      apply(root, params);
    });
  }

  // Pagination and chip links are handled in place too. The listeners live on
  // the catalogue region, so replacing it drops them with the old markup.
  on(root, 'click', (event) => {
    if (event.defaultPrevented || event.button !== 0) return;
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const link = event.target.closest('.pagination__link, .chip[href]');
    if (!link) return;
    const url = new URL(link.href, window.location.origin);
    if (url.origin !== window.location.origin) return;
    event.preventDefault();
    apply(root, new URLSearchParams(url.search), {
      path: url.pathname,
      scroll: link.classList.contains('pagination__link'),
    });
  });
}

// bindHistory re-renders the catalogue when the visitor steps back or forward
// through the filter history instead of reloading the whole page.
function bindHistory() {
  if (historyBound) return;
  historyBound = true;
  on(window, 'popstate', () => {
    const root = document.querySelector('[data-catalog-root]');
    if (!root) return;
    apply(root, currentParams(), { push: false });
  });
}

// currentParams reads the filters out of the address bar, lifting a category
// that lives in the path (/c/<slug>) into a parameter so that it survives the
// round trip.
function currentParams() {
  const params = new URLSearchParams(window.location.search);
  const match = window.location.pathname.match(/^\/c\/([^/]+)\/?$/);
  if (match && !params.has('category')) params.set('category', decodeURIComponent(match[1]));
  return params;
}

// catalogURL turns filter parameters into a catalogue URL. A chosen category
// lives in the path, so the visitor lands on the URL the server routes.
function catalogURL(root, params, path) {
  if (!path) {
    const category = (params.get('category') || '').trim();
    params.delete('category');
    path = category
      ? '/c/' + encodeURIComponent(category)
      : root.dataset.defaultPath || root.dataset.basePath || '/c';
  }
  const query = params.toString();
  return path + (query ? `?${query}` : '');
}

// dropUntouchedPriceWindow removes a price window that spans the whole
// catalogue, which is what a slider nobody moved submits.
function dropUntouchedPriceWindow(form, params) {
  const min = form.querySelector('[data-price-min]');
  const max = form.querySelector('[data-price-max]');
  if (!min || !max) return;
  const low = Number(min.min);
  const high = Number(max.max);
  const chosenLow = Number(params.get('min_price') ?? low);
  const chosenHigh = Number(params.get('max_price') ?? high);
  if (chosenLow <= low && chosenHigh >= high) {
    params.delete('min_price');
    params.delete('max_price');
  }
}

// catalogRoot finds the catalogue region. The scope may be the document, the
// page container or the catalogue element itself, which is what an in-place
// update hands back.
function catalogRoot(scope) {
  if (scope && typeof scope.matches === 'function' && scope.matches('[data-catalog-root]')) return scope;
  return scope.querySelector('[data-catalog-root]');
}

// regionOf is the element the fragment replaces: the whole page container.
function regionOf(root) {
  return root.closest('.container') || root;
}

function apply(root, params, options = {}) {
  const url = catalogURL(root, params, options.path);
  const region = regionOf(root);
  const skeleton = root.querySelector('[data-skeleton]');
  let focus = focusPath(document.activeElement, region);

  if (skeleton) skeleton.hidden = false;
  fetchFragment(url)
    .then((next) => {
      region.replaceWith(next);
      if (options.push !== false) window.history.pushState({}, '', url);
      const fresh = document.querySelector('[data-catalog-root]');
      if (!fresh) return;
      initFilters(fresh);
      initCartForms(fresh);
      initReveal(fresh);
      // The fragment carries no <head>, so the tab title is carried along as
      // a data attribute.
      const title = fresh.dataset.pageTitle;
      if (title) document.title = title;
      const freshRegion = fresh.closest('.container') || fresh;
      // The filter drawer is a mobile overlay: once the new results are in,
      // get it out of the way exactly as the plain form post does, and hand
      // the keyboard back to the button that opened it.
      const freshForm = fresh.querySelector('[data-filters]');
      if (freshForm && freshForm.classList.contains('is-open')) {
        freshForm.classList.remove('is-open');
        const freshToggle = fresh.querySelector('[data-filters-toggle]');
        if (freshToggle) {
          freshToggle.setAttribute('aria-expanded', 'false');
          if (window.matchMedia('(max-width: 900px)').matches) {
            focus = focusPath(freshToggle, freshRegion) || focus;
          }
        }
      }
      if (focus) focusFromPath(freshRegion, focus);
      if (options.scroll) scrollToResults();
    })
    .catch(() => {
      // A failed request falls back to a normal navigation so the page is
      // never left in a broken state.
      if (skeleton) skeleton.hidden = true;
      window.location.assign(url);
    });
}

async function fetchFragment(url) {
  const response = await fetch(url, {
    headers: { [FRAGMENT_HEADER]: FRAGMENT_CATALOG },
    credentials: 'same-origin',
  });
  if (!response.ok) throw new Error(`catalog fragment: HTTP ${response.status}`);
  const doc = new DOMParser().parseFromString(await response.text(), 'text/html');
  const root = doc.querySelector('[data-catalog-root]');
  const region = root && root.closest('.container');
  if (!region) throw new Error('catalog fragment has no catalogue region');
  return document.importNode(region, true);
}

// scrollToResults keeps the visitor next to the grid after a page change.
function scrollToResults() {
  const target = document.querySelector('.catalog__bar') || document.querySelector('[data-catalog-root]');
  if (!target) return;
  const header = document.querySelector('[data-header]');
  const offset = (header ? header.offsetHeight : 0) + 16;
  const top = Math.max(0, target.getBoundingClientRect().top + window.scrollY - offset);
  window.scrollTo({ top, behavior: prefersReducedMotion() ? 'auto' : 'smooth' });
}

// focusPath records where the caret was inside the region being replaced so
// the same control can be focused again after the swap.
function focusPath(element, region) {
  if (!element || !region || !region.contains(element)) return null;
  const path = [];
  let node = element;
  while (node && node !== region) {
    const parent = node.parentNode;
    if (!parent) return null;
    path.unshift(Array.prototype.indexOf.call(parent.children, node));
    node = parent;
  }
  return path;
}

function focusFromPath(region, path) {
  let node = region;
  for (const index of path) {
    node = node.children[index];
    if (!node) return;
  }
  if (typeof node.focus === 'function') node.focus({ preventScroll: true });
}

// initPriceRange drives the dual slider: two range inputs sharing one track.
function initPriceRange(root) {
  const range = root.querySelector('[data-price-range]');
  if (!range) return;
  const minInput = range.querySelector('[data-price-min]');
  const maxInput = range.querySelector('[data-price-max]');
  const fill = range.querySelector('[data-price-fill]');
  const minLabel = root.querySelector('[data-price-min-label]');
  const maxLabel = root.querySelector('[data-price-max-label]');
  if (!minInput || !maxInput) return;

  const paint = () => {
    const min = Number(minInput.min);
    const max = Number(maxInput.max);
    const span = Math.max(1, max - min);
    let low = Number(minInput.value);
    let high = Number(maxInput.value);
    if (low > high) [low, high] = [high, low];
    if (fill) {
      fill.style.left = `${((low - min) / span) * 100}%`;
      fill.style.width = `${((high - low) / span) * 100}%`;
    }
    if (minLabel) minLabel.textContent = money(low);
    if (maxLabel) maxLabel.textContent = money(high);
    minInput.value = String(low);
    maxInput.value = String(high);
  };
  on(range, 'input', paint);
  paint();
}
