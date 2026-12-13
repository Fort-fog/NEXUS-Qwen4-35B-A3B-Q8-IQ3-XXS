// Multi-step checkout: progressive disclosure with the same rules the server
// applies, so the browser can complain before the round trip.
import { $, $$, on } from './dom.js';
import { notify } from './toast.js';

const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]{2,}$/;

// validators mirror internal/shop/checkout.go ValidateCheckout.
const rules = {
  email: (value) => (value.trim() ? (EMAIL.test(value.trim()) ? '' : 'must be a valid email address') : 'is required'),
  required: (value) => (value.trim() ? '' : 'is required'),
  'minlen:2': (value) => (value.trim().length >= 2 ? '' : 'must contain at least 2 characters'),
  'minlen:3': (value) => (value.trim().length >= 3 ? '' : 'must contain at least 3 characters'),
  'minlen:4': (value) => (value.trim().length >= 4 ? '' : 'must contain the street address'),
  country: (value) => {
    const code = value.trim();
    if (!code) return 'is required';
    return /^[A-Za-z]{2}$/.test(code) ? '' : 'must be a 2-letter country code';
  },
  phone: (value) => {
    const digits = value.replace(/[^\d]/g, '');
    if (!digits) return '';
    return digits.length >= 6 ? '' : 'must be a valid phone number';
  },
};

function fieldOf(input) {
  return input.closest('.field, .delivery-option') || input.parentElement;
}

function errorSlot(input) {
  const container = fieldOf(input);
  if (!container) return null;
  return container.querySelector(`[data-error-for="${input.name}"]`) || container.querySelector('.field__error');
}

// validateInput paints the error for one input and reports whether it passed.
function validateInput(input) {
  const rule = (input.dataset.rule || '').trim();
  if (!rule) return true;
  const check = rules[rule] || rules.required;
  const message = check(input.value || '');
  const slot = errorSlot(input);
  const wrapper = fieldOf(input);
  if (message) {
    if (slot) slot.textContent = message;
    if (wrapper) wrapper.classList.add('has-error');
    input.classList.add('input--invalid');
    input.setAttribute('aria-invalid', 'true');
    return false;
  }
  if (slot) slot.textContent = '';
  if (wrapper) wrapper.classList.remove('has-error');
  input.classList.remove('input--invalid');
  input.removeAttribute('aria-invalid');
  return true;
}

function stepFields(form, step) {
  return $$(`[data-checkout-step="${step}"] input, [data-checkout-step="${step}"] textarea, [data-checkout-step="${step}"] select`, form)
    .filter((input) => !input.disabled && input.type !== 'hidden');
}

function paintSteps(form, current) {
  for (const indicator of $$('[data-step-indicator]', form)) {
    const index = Number(indicator.dataset.stepIndicator);
    indicator.classList.toggle('is-active', index === current);
    indicator.classList.toggle('is-done', index < current);
  }
}

export function initCheckout(scope = document) {
  const form = $('[data-checkout]', scope);
  if (!form) return;
  let current = 1;
  const total = Number(form.dataset.steps || 4);

  const paintSummary = () => {
    const map = {
      email: $('[name=email]', form),
      name: $('[name=name]', form),
      line1: $('[name=line1]', form),
      city: $('[name=city]', form),
      region: $('[name=region]', form),
      postal_code: $('[name=postal_code]', form),
      country: $('[name=country]', form),
    };
    for (const [key, input] of Object.entries(map)) {
      const slot = form.querySelector(`[data-summary="${key}"]`);
      if (input && slot) slot.textContent = input.value.trim() || '—';
    }
  };

  const goTo = (step, scroll = true) => {
    current = Math.min(Math.max(1, step), total);
    paintSteps(form, current);
    paintSummary();
    const target = scroll ? form.querySelector(`[data-checkout-step="${current}"]`) : null;
    if (target) {
      const heading = target.querySelector('h2');
      if (heading) heading.setAttribute('tabindex', '-1');
      target.scrollIntoView({ behavior: 'smooth', block: 'start' });
      if (heading) heading.focus({ preventScroll: true });
    }
  };

  for (const input of $$('input, textarea, select', form)) {
    on(input, 'blur', () => validateInput(input));
    on(input, 'input', () => {
      if (input.getAttribute('aria-invalid') === 'true') validateInput(input);
    });
  }

  const prev = form.querySelector('[data-checkout-prev]');
  if (prev) on(prev, 'click', () => goTo(current - 1));

  // Stepping forward from any section validates it first, then advances the
  // indicator; the sections themselves stay visible so nothing is ever lost.
  for (const section of $$('[data-checkout-step]', form)) {
    const index = Number(section.dataset.checkoutStep);
    if (index === total) continue;
    const next = document.createElement('div');
    next.className = 'row';
    next.style.justifyContent = 'flex-end';
    next.innerHTML = '<button class="btn btn--sm btn--ghost" type="button" data-step-next>Continue</button>';
    section.appendChild(next);
    on(next.querySelector('button'), 'click', () => {
      const inputs = $$('input[data-rule], textarea[data-rule]', section);
      const bad = inputs.filter((input) => !validateInput(input));
      if (bad.length) {
        bad[0].focus();
        return;
      }
      goTo(index + 1);
    });
  }

  const submit = form.querySelector('[data-checkout-submit]');
  on(form, 'submit', (event) => {
    if (form.dataset.submitted === '1') return;
    const invalid = $$('input[data-rule], textarea[data-rule]', form).filter((input) => !validateInput(input));
    if (invalid.length) {
      event.preventDefault();
      const first = invalid[0];
      first.focus();
      first.scrollIntoView({ behavior: 'smooth', block: 'center' });
      notify.error('Please correct the highlighted fields.');
      return;
    }
    form.dataset.submitted = '1';
    if (submit) {
      submit.disabled = true;
      submit.textContent = 'Placing order…';
    }
  });

  const broken = $$('input[aria-invalid="true"], .input--invalid', form);
  if (broken.length) {
    const section = broken[0].closest('[data-checkout-step]');
    current = section ? Number(section.dataset.checkoutStep) : 1;
  }
  goTo(current, false);
}

export { rules as checkoutRules };
