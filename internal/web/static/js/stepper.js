// Quantity steppers shared by the product page and the basket.
import { $, $$, on } from './dom.js';

function clamp(value, min, max) {
  return Math.min(Math.max(value, min), max);
}

export function initSteppers(scope = document) {
  for (const stepper of $$('[data-stepper]', scope)) {
    if (stepper.dataset.bound) continue;
    stepper.dataset.bound = '1';
    const input = $('input', stepper);
    if (!input) continue;
    const min = Number(input.min || 1);
    const max = Number(input.max || 99);

    const set = (value) => {
      const next = clamp(Number(value) || min, min, max);
      input.value = String(next);
      input.dispatchEvent(new Event('change', { bubbles: true }));
    };

    for (const button of $$('[data-step]', stepper)) {
      on(button, 'click', () => set(Number(input.value) + Number(button.dataset.step)));
    }
    on(input, 'change', () => {
      input.value = String(clamp(Number(input.value) || min, min, max));
    });
  }
}
