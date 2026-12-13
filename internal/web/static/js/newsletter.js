// Footer newsletter: posts JSON, falls back to the normal form post.
import { api, ApiError } from './api.js';
import { $, $$, on } from './dom.js';
import { notify } from './toast.js';

export function initNewsletter(scope = document) {
  for (const form of $$('[data-newsletter]', scope)) {
    if (form.dataset.bound) continue;
    form.dataset.bound = '1';
    const input = form.querySelector('input[type=email]');
    const status = form.querySelector('[data-newsletter-status]');
    const button = form.querySelector('button[type=submit]');

    on(form, 'submit', async (event) => {
      event.preventDefault();
      const email = (input.value || '').trim();
      if (!email || !/^[^\s@]+@[^\s@]+\.[^\s@]{2,}$/.test(email)) {
        if (status) {
          status.dataset.state = 'error';
          status.textContent = 'Enter a valid email address.';
        }
        input.focus();
        return;
      }
      if (button) button.disabled = true;
      try {
        const payload = await api.post('/api/newsletter', { email });
        if (status) {
          status.dataset.state = 'ok';
          status.textContent = payload.message || 'Thanks — you are on the list.';
        }
        notify.success(payload.message || 'Subscribed', { title: 'Newsletter' });
        form.reset();
      } catch (err) {
        const message = err instanceof ApiError ? err.message : 'Could not subscribe right now.';
        if (status) {
          status.dataset.state = 'error';
          status.textContent = message;
        }
        notify.error(message);
        form.submit();
      } finally {
        if (button) button.disabled = false;
      }
    });
  }
}
