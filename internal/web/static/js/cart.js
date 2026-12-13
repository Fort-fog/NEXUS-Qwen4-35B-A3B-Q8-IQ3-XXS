// Basket behaviour: optimistic add-to-cart through the JSON API, with the
// plain form posts as the fallback when the request fails.
import { api, ApiError, csrfToken } from './api.js';
import { $, $$, money, on } from './dom.js';
import { notify } from './toast.js';

const state = { cart: null, pending: new Set() };
const listeners = new Set();

export function getCart() {
  return state.cart;
}

export function onCartChange(fn) {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

function emit() {
  for (const fn of listeners) {
    try {
      fn(state.cart);
    } catch (err) {
      console.error('cart listener failed', err);
    }
  }
}

function setCart(cart) {
  if (!cart) return;
  state.cart = cart;
  paintHeader();
  emit();
}

// paintHeader keeps the basket badge and subtotal in the header in sync.
function paintHeader() {
  const cart = state.cart;
  const count = cart && cart.totals ? cart.totals.item_count : 0;
  for (const badge of $$('[data-cart-count]')) {
    badge.textContent = String(count);
    badge.classList.toggle('is-visible', count > 0);
  }
  for (const button of $$('[data-cart-button]')) {
    button.setAttribute('aria-label', count > 0 ? `Basket, ${count} item${count === 1 ? '' : 's'}` : 'Basket, empty');
  }
  for (const subtotal of $$('[data-cart-subtotal]')) {
    if (count > 0) {
      subtotal.textContent = `Checkout · ${money(cart.totals.subtotal_cents, cart.totals.currency)}`;
    } else {
      subtotal.textContent = 'Basket';
    }
  }
}

function bump() {
  for (const button of $$('[data-cart-button]')) {
    button.classList.remove('is-bumped');
    // Force a reflow so the animation restarts on rapid clicks.
    void button.offsetWidth;
    button.classList.add('is-bumped');
  }
}

async function refresh() {
  try {
    const payload = await api.get('/api/cart');
    if (payload && payload.cart) setCart(payload.cart);
    // This call may be what created the basket, so the forms on screen are
    // now a generation behind: bring their tokens up to date.
    syncCSRFToken();
    return state.cart;
  } catch (err) {
    return null;
  }
}

// syncCSRFToken keeps the no-JavaScript fallback honest.
//
// A card is rendered before the basket exists, so its form has no csrf_token
// field; the basket is created a moment later by the first /api/cart call, and
// from then on the server expects a token on every write. Stamping the current
// cookie into the form (and into data-csrf, which the API fallback reads) means
// the plain form post carries exactly what the API call would have sent, so a
// shopper is never bounced to /cart?error=csrf for a token they were never
// given. The visual design is untouched: the field is hidden.
function syncCSRFToken(form) {
  const token = csrfToken();
  if (!token) return;
  if (form) {
    let field = form.querySelector('input[name=csrf_token]');
    if (!field) {
      field = document.createElement('input');
      field.type = 'hidden';
      field.name = 'csrf_token';
      form.appendChild(field);
    }
    if (field.value !== token) field.value = token;
  }
  const body = document.body;
  if (body && body.dataset.csrf !== token) body.dataset.csrf = token;
}

function formFor(form) {
  return {
    slug: form.dataset.slug || form.querySelector('[name=product_slug]')?.value,
    quantity: Number(form.querySelector('[name=quantity]')?.value || 1),
  };
}

// addItem adds via the API and only falls back to the form post on failure.
async function addItem(form) {
  const { slug, quantity } = formFor(form);
  if (!slug) return false;
  // A second click while the first request is in flight is ignored, not
  // handed back to the plain form post.
  if (state.pending.has(slug)) return true;
  state.pending.add(slug);
  const button = form.querySelector('[data-add-button], button[type=submit]');
  const label = button ? button.textContent : '';
  if (button) {
    button.disabled = true;
    button.dataset.idle = label;
    button.textContent = 'Adding…';
  }
  try {
    const payload = await api.post('/api/cart/items', { product_slug: slug, quantity });
    setCart(payload.cart || payload.data);
    bump();
    notify.success(
      payload.data && payload.data.line ? `${payload.data.line.quantity} × ${payload.data.line.name} added` : 'Added to your basket',
      { action: { href: '/cart', label: 'View basket' } },
    );
    // Hand the button back: the card stays usable for the next item, and the
    // toast plus the basket badge carry the confirmation.
    if (button) {
      button.disabled = false;
      button.textContent = label;
    }
    return true;
  } catch (err) {
    const message = err instanceof ApiError ? err.message : 'Could not reach the basket service';
    notify.error(message);
    if (button) {
      button.disabled = false;
      button.textContent = label;
    }
    return false;
  } finally {
    state.pending.delete(slug);
  }
}

function bindAddForms(scope = document) {
  for (const form of $$('[data-add-to-cart]', scope)) {
    syncCSRFToken(form);
    if (form.dataset.bound) continue;
    form.dataset.bound = '1';
    on(form, 'submit', async (event) => {
      // Whatever happens next — the API call, the native fallback or the
      // browser's own submit — the form must carry the token the server
      // issued, which may be newer than the one baked into this markup.
      syncCSRFToken(form);
      if (event.submitter && event.submitter.dataset.noAjax !== undefined) return;
      event.preventDefault();
      const ok = await addItem(form);
      if (!ok) form.submit();
    });
  }
}

export function initCart(scope = document) {
  bindAddForms(scope);
  refresh();
}

// initCartForms binds the add-to-cart forms without touching the basket
// service. The catalogue uses it after an in-place update: the markup is new
// but the basket itself has not changed.
export function initCartForms(scope = document) {
  bindAddForms(scope);
}

export { refresh as refreshCart, addItem };
