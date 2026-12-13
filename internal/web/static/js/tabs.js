// Accessible tabs (product information) and the product gallery switcher.
import { $, $$, on } from './dom.js';

function wireTabs(scope) {
  for (const group of $$('[role=tablist]', scope)) {
    if (group.dataset.bound) continue;
    group.dataset.bound = '1';
    const tabs = $$('[role=tab]', group);

    const select = (index, focus = false) => {
      tabs.forEach((tab, i) => {
        const selected = i === index;
        tab.setAttribute('aria-selected', selected ? 'true' : 'false');
        tab.tabIndex = selected ? 0 : -1;
        const panel = document.getElementById(tab.getAttribute('aria-controls') || '');
        if (panel) panel.hidden = !selected;
        if (selected && focus) tab.focus();
      });
    };

    tabs.forEach((tab, index) => {
      on(tab, 'click', () => select(index));
      on(tab, 'keydown', (event) => {
        if (event.key === 'ArrowRight') {
          event.preventDefault();
          select((index + 1) % tabs.length, true);
        } else if (event.key === 'ArrowLeft') {
          event.preventDefault();
          select((index - 1 + tabs.length) % tabs.length, true);
        } else if (event.key === 'Home') {
          event.preventDefault();
          select(0, true);
        } else if (event.key === 'End') {
          event.preventDefault();
          select(tabs.length - 1, true);
        }
      });
    });
    select(0);
  }
}

function wireGallery(scope) {
  for (const root of $$('[data-product]', scope)) {
    if (root.dataset.bound) continue;
    root.dataset.bound = '1';
    const image = $('[data-gallery-image]', root);
    const caption = root.querySelector('.gallery__label');
    const thumbs = $$('[data-gallery-thumb]', root);
    if (!image || !thumbs.length) continue;

    thumbs.forEach((thumb) => {
      on(thumb, 'click', () => {
        image.src = thumb.dataset.src;
        image.alt = thumb.dataset.alt || '';
        if (caption) caption.textContent = thumb.dataset.label || '';
        thumbs.forEach((other) => {
          const active = other === thumb;
          other.classList.toggle('is-active', active);
          other.setAttribute('aria-selected', active ? 'true' : 'false');
        });
      });
    });
  }
}

export function initTabs(scope = document) {
  wireTabs(scope);
  wireGallery(scope);
}
