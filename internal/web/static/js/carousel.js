// Keyboard accessible, swipeable product carousel.
import { $$, on, prefersReducedMotion } from './dom.js';

export function initCarousel(scope = document) {
  for (const carousel of $$('[data-carousel]', scope)) {
    if (carousel.dataset.bound) continue;
    carousel.dataset.bound = '1';

    const viewport = carousel.querySelector('.carousel__viewport');
    const dotsRow = carousel.querySelector('[data-carousel-dots]');
    if (!viewport) continue;

    const step = () => {
      const first = viewport.querySelector('.carousel__track > *');
      if (!first) return 320;
      const gap = parseFloat(getComputedStyle(viewport.querySelector('.carousel__track') || viewport).columnGap || '16');
      return first.getBoundingClientRect().width + gap;
    };

    const scrollBy = (direction) => {
      viewport.scrollBy({ left: direction * step(), behavior: prefersReducedMotion() ? 'auto' : 'smooth' });
    };

    const controls = document.querySelectorAll('[data-carousel-controls]');
    for (const control of controls) {
      const prev = control.querySelector('[data-carousel-prev]');
      const next = control.querySelector('[data-carousel-next]');
      if (prev) on(prev, 'click', () => scrollBy(-1));
      if (next) on(next, 'click', () => scrollBy(1));
    }

    on(viewport, 'keydown', (event) => {
      if (event.key === 'ArrowRight') {
        event.preventDefault();
        scrollBy(1);
      } else if (event.key === 'ArrowLeft') {
        event.preventDefault();
        scrollBy(-1);
      } else if (event.key === 'Home') {
        event.preventDefault();
        viewport.scrollTo({ left: 0, behavior: 'smooth' });
      } else if (event.key === 'End') {
        event.preventDefault();
        viewport.scrollTo({ left: viewport.scrollWidth, behavior: 'smooth' });
      }
    });

    // Dots reflect (and drive) the scroll position.
    const slides = $$('.carousel__track > *', viewport);
    const paintDots = () => {
      if (!dotsRow) return;
      const size = Math.max(1, step());
      const current = Math.round(viewport.scrollLeft / size);
      dotsRow.innerHTML = '';
      const count = Math.max(1, Math.ceil(viewport.scrollWidth / viewport.clientWidth));
      for (let i = 0; i < count; i += 1) {
        const dot = document.createElement('button');
        dot.type = 'button';
        dot.className = 'carousel__dot' + (i === current ? ' is-active' : '');
        dot.setAttribute('aria-label', `Go to slide ${i + 1}`);
        on(dot, 'click', () => viewport.scrollTo({ left: i * size, behavior: 'smooth' }));
        dotsRow.appendChild(dot);
      }
    };
    on(viewport, 'scroll', () => window.requestAnimationFrame(paintDots), { passive: true });
    on(window, 'resize', paintDots);
    paintDots();

    // Pointer drag gives desktop users the same feel as a touch swipe.
    let startX = 0;
    let startScroll = 0;
    let dragging = false;
    on(viewport, 'pointerdown', (event) => {
      if (event.pointerType === 'touch') return;
      dragging = true;
      startX = event.clientX;
      startScroll = viewport.scrollLeft;
      viewport.style.scrollSnapType = 'none';
    });
    on(viewport, 'pointermove', (event) => {
      if (!dragging) return;
      viewport.scrollLeft = startScroll - (event.clientX - startX);
    });
    const stop = () => {
      if (!dragging) return;
      dragging = false;
      viewport.style.scrollSnapType = '';
    };
    on(viewport, 'pointerup', stop);
    on(viewport, 'pointerleave', stop);
    on(viewport, 'pointercancel', stop);

    void slides;
  }
}
