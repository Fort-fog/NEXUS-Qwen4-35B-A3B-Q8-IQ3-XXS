// NEXUS storefront entry point. Everything degrades to plain HTML forms when
// this file never runs.
import { initCart } from './cart.js';
import { initCheckout } from './checkout.js';
import { initDrawer } from './drawer.js';
import { initFilters } from './filters.js';
import { initCarousel } from './carousel.js';
import { initNewsletter } from './newsletter.js';
import { initParallax, initReveal } from './reveal.js';
import { initSteppers } from './stepper.js';
import { initTabs } from './tabs.js';
import { initTypeahead } from './typeahead.js';
import { $, $$, on } from './dom.js';
import { showQueryNotices } from './toast.js';

document.documentElement.classList.remove('no-js');

// Sticky header shadow: a single class toggle, driven by IntersectionObserver
// so the scroll handler stays cheap.
function initHeader() {
  const header = $('[data-header]');
  if (!header) return;
  const sentinel = document.createElement('div');
  sentinel.setAttribute('aria-hidden', 'true');
  sentinel.style.cssText = 'position:absolute;top:0;height:1px;width:1px;';
  document.body.prepend(sentinel);
  if (typeof IntersectionObserver !== 'function') {
    header.classList.add('is-stuck');
    return;
  }
  new IntersectionObserver(([entry]) => {
    header.classList.toggle('is-stuck', !entry.isIntersecting && entry.boundingClientRect.top < 0);
  }).observe(sentinel);
}

// Close any open "More" navigation menu when the pointer leaves it.
function initNavMenus() {
  for (const details of $$('[data-nav-more]')) {
    on(details, 'mouseleave', () => {
      if (window.matchMedia('(min-width: 1025px)').matches) details.removeAttribute('open');
    });
    on(details, 'focusout', () => details.removeAttribute('open'));
  }
}

// Order lookup turns the number + email into the canonical URL.
function initOrderLookup() {
  const form = $('form[action="/order"]');
  if (!form) return;
  const number = form.querySelector('[data-order-number]');
  const email = form.querySelector('[name=email]');
  on(form, 'submit', (event) => {
    if (!number || !email) return;
    event.preventDefault();
    const params = new URLSearchParams();
    if (number.value.trim()) params.set('number', number.value.trim());
    if (email.value.trim()) params.set('email', email.value.trim());
    window.location.assign('/order?' + params.toString());
  });
}

// Basket page: keep the line totals in step with the server-side cart.
function initBasketPage() {
  const lines = $('[data-cart-lines]');
  if (!lines) return;
  for (const form of $$('[data-line-form]', lines)) {
    on(form, 'submit', () => {
      const row = form.closest('[data-cart-line]');
      if (row) row.classList.add('is-removing');
    });
  }
  bindAutoSubmit();
}

// Controls marked data-auto-submit push their own form as soon as they change:
// the quantity steppers and the delivery choice recalculate the basket without
// a second click. The content security policy allows script-src 'self' only,
// so an inline onchange would be blocked and the control would do nothing.
function bindAutoSubmit() {
  for (const control of $$('[data-auto-submit]')) {
    const form = control.form;
    if (!form || control.dataset.autoSubmitBound) continue;
    control.dataset.autoSubmitBound = '1';
    on(control, 'change', () => {
      if (typeof form.requestSubmit === 'function') form.requestSubmit();
      else form.submit();
    });
  }
}

function boot() {
  initHeader();
  initNavMenus();
  initDrawer();
  initTypeahead();
  initCart();
  initSteppers();
  initTabs();
  initCarousel();
  initFilters();
  initCheckout();
  initNewsletter();
  initOrderLookup();
  initBasketPage();
  initReveal();
  initParallax();
  showQueryNotices();
}

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', boot, { once: true });
} else {
  boot();
}
