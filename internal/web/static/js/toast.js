// Toast notifications: queued in a container rendered by the layout.
const ICONS = { success: '✓', error: '!', info: 'i' };

let container = null;

function host() {
  if (!container || !container.isConnected) container = document.querySelector('[data-toasts]');
  return container;
}

export function toast(message, { kind = 'info', title = '', timeout = 4200, action = null } = {}) {
  const root = host();
  if (!root) return null;

  const el = document.createElement('div');
  el.className = `toast toast--${kind}`;
  el.innerHTML = `<span class="toast__dot" aria-hidden="true">${ICONS[kind] ?? ICONS.info}</span>
    <span class="toast__body"></span>`;
  const body = el.querySelector('.toast__body');
  if (title) {
    const heading = document.createElement('span');
    heading.className = 'toast__title';
    heading.textContent = title;
    body.appendChild(heading);
    body.appendChild(document.createElement('br'));
  }
  body.appendChild(document.createTextNode(message));
  if (action) {
    const link = document.createElement('a');
    link.className = 'toast__action';
    link.href = action.href;
    link.textContent = action.label;
    el.appendChild(link);
  }

  root.appendChild(el);
  const remove = () => {
    el.classList.add('is-leaving');
    setTimeout(() => el.remove(), 220);
  };
  const timer = setTimeout(remove, timeout);
  el.addEventListener('click', (event) => {
    if (event.target.closest('.toast__action')) return;
    clearTimeout(timer);
    remove();
  });
  return el;
}

export const notify = {
  success: (message, options) => toast(message, { ...options, kind: 'success' }),
  error: (message, options) => toast(message, { ...options, kind: 'error', timeout: 6000 }),
  info: (message, options) => toast(message, { ...options, kind: 'info' }),
};

// showQueryNotices surfaces the notice/error codes carried in the URL.
const COPY = {
  added: ['Added to your basket.', 'success'],
  updated: ['Basket updated.', 'success'],
  removed: ['Item removed.', 'success'],
  coupon_applied: ['Promotion applied.', 'success'],
  delivery_set: ['Delivery updated.', 'success'],
  csrf: ['Your session expired. Please try again.', 'error'],
  coupon_invalid: ['That promotion code is not recognised.', 'error'],
  coupon_minimum: ['That promotion needs a larger basket.', 'error'],
  coupon_expired: ['That promotion has expired.', 'error'],
  quantity: ['Enter a quantity between 1 and 99.', 'error'],
  stock: ['That is more than we have in stock.', 'error'],
  empty: ['The basket is empty.', 'error'],
  line: ['That item is no longer available.', 'error'],
  delivery: ['Choose one of the delivery options.', 'error'],
  checkout_empty: ['Add something to your basket first.', 'error'],
  checkout_invalid: ['Please correct the highlighted fields.', 'error'],
  failed: ['Something went wrong. Please try again.', 'error'],
};

export function showQueryNotices(search = window.location.search) {
  const params = new URLSearchParams(search);
  const code = params.get('notice') || params.get('error');
  if (!code) return;
  const entry = COPY[code];
  if (!entry) return;
  toast(entry[0], { kind: entry[1] });
  params.delete('notice');
  params.delete('error');
  const query = params.toString();
  window.history.replaceState({}, '', window.location.pathname + (query ? `?${query}` : '') + window.location.hash);
}
