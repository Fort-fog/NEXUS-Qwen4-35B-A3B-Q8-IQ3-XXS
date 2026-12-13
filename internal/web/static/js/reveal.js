// Scroll reveals and a light parallax on the hero. Both are no-ops when the
// visitor prefers reduced motion or IntersectionObserver is unavailable.
import { $, $$, on, prefersReducedMotion } from './dom.js';

// One observer is shared by every batch of revealed elements: the catalogue
// replaces its markup in place, and a fresh observer per update would pile up.
let revealObserver = null;

function observer() {
  if (revealObserver) return revealObserver;
  revealObserver = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue;
        entry.target.classList.add('is-revealed');
        revealObserver.unobserve(entry.target);
      }
    },
    { rootMargin: '0px 0px -8% 0px', threshold: 0.08 },
  );
  return revealObserver;
}

export function initReveal(scope = document) {
  const elements = $$('[data-reveal]:not(.is-revealed)', scope);
  if (!elements.length) return;

  if (prefersReducedMotion() || typeof IntersectionObserver !== 'function') {
    for (const el of elements) el.classList.add('is-revealed');
    return;
  }

  const io = observer();
  for (const el of elements) io.observe(el);
}

export function initParallax(scope = document) {
  const hero = $('[data-parallax]', scope) || document.querySelector('[data-parallax]');
  const layers = $$('[data-parallax-layer]', scope);
  if (!hero || !layers.length || prefersReducedMotion()) return;

  let frame = 0;
  const update = () => {
    frame = 0;
    const rect = hero.getBoundingClientRect();
    if (rect.bottom < 0 || rect.top > window.innerHeight) return;
    const offset = -rect.top;
    for (const layer of layers) {
      const speed = Number(layer.dataset.parallaxLayer || 0.1);
      layer.style.setProperty('--parallax', `${(offset * speed).toFixed(2)}px`);
    }
  };
  const schedule = () => {
    if (frame) return;
    frame = window.requestAnimationFrame(update);
  };
  on(window, 'scroll', schedule, { passive: true });
  on(window, 'resize', schedule);
  update();
}
