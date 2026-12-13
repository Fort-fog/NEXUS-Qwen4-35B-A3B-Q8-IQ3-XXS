// Mobile drawer: open, focus trap, Escape to close, restore focus.
import { $, $$, focusables, on, prefersReducedMotion } from './dom.js';

export function initDrawer(scope = document) {
  const drawer = $('[data-drawer]', scope);
  if (!drawer) return;
  const panel = drawer.querySelector('.drawer__panel');
  const openers = $$('[data-drawer-open]', scope);
  let lastFocused = null;

  const open = () => {
    lastFocused = document.activeElement;
    drawer.hidden = false;
    drawer.classList.add('is-open');
    document.body.style.overflow = 'hidden';
    for (const opener of openers) opener.setAttribute('aria-expanded', 'true');
    const first = focusables(panel)[0];
    if (first) first.focus();
  };

  const close = () => {
    drawer.classList.remove('is-open');
    document.body.style.overflow = '';
    for (const opener of openers) opener.setAttribute('aria-expanded', 'false');
    const hide = () => {
      drawer.hidden = true;
    };
    if (prefersReducedMotion()) hide();
    else setTimeout(hide, 160);
    if (lastFocused && lastFocused.focus) lastFocused.focus();
  };

  for (const opener of openers) {
    on(opener, 'click', () => (drawer.classList.contains('is-open') ? close() : open()));
  }
  for (const closer of $$('[data-drawer-close]', drawer)) {
    on(closer, 'click', close);
  }

  on(document, 'keydown', (event) => {
    if (!drawer.classList.contains('is-open')) return;
    if (event.key === 'Escape') {
      event.preventDefault();
      close();
      return;
    }
    if (event.key !== 'Tab') return;
    const items = focusables(panel);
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

  // Tapping a navigation link inside the drawer closes it.
  for (const link of $$('.drawer__nav a', drawer)) {
    on(link, 'click', close);
  }
}
