// Live search suggestions backed by /api/search/suggest, keyboard driven.
import { api } from './api.js';
import { $, $$, debounce, escapeHTML, on } from './dom.js';

export function initTypeahead(scope = document) {
  for (const form of $$('[data-search]', scope)) {
    if (form.dataset.bound) continue;
    form.dataset.bound = '1';

    const input = form.querySelector('[data-search-input]');
    const panel = form.querySelector('[data-typeahead]');
    const clear = form.querySelector('[data-search-clear]');
    const endpoint = form.dataset.searchEndpoint || '/api/search/suggest';
    if (!input || !panel) continue;

    let items = [];
    let active = -1;
    let controller = null;

    const close = () => {
      panel.classList.remove('is-open');
      panel.innerHTML = '';
      items = [];
      active = -1;
      input.removeAttribute('aria-activedescendant');
    };

    const open = () => {
      panel.classList.add('is-open');
    };

    const setActive = (index) => {
      const options = $$('[data-option]', panel);
      if (!options.length) return;
      active = (index + options.length) % options.length;
      options.forEach((option, i) => option.classList.toggle('is-active', i === active));
      input.setAttribute('aria-activedescendant', options[active].id);
      options[active].scrollIntoView({ block: 'nearest' });
    };

    const render = (suggestions) => {
      if (!suggestions.length) {
        panel.innerHTML = '<p class="typeahead__empty">No matches. Press Enter to search anyway.</p>';
        open();
        return;
      }
      let group = '';
      panel.innerHTML = suggestions
        .map((item, index) => {
          let head = '';
          if (item.type !== group) {
            group = item.type;
            head = `<p class="typeahead__title">${escapeHTML(group === 'product' ? 'Products' : group === 'brand' ? 'Brands' : 'Categories')}</p>`;
          }
          const image = item.image ? `<img src="${escapeHTML(item.image)}" alt="" width="36" height="36">` : '';
          return `${head}<a class="typeahead__item" id="ta-${index}" data-option data-href="${escapeHTML(item.url)}"
                  role="option" aria-selected="false" href="${escapeHTML(item.url)}">${image}
                  <span class="typeahead__label">${escapeHTML(item.label)}</span>
                  ${item.sublabel ? `<span class="typeahead__sub">${escapeHTML(item.sublabel)}</span>` : ''}</a>`;
        })
        .join('');
      items = $$('[data-option]', panel);
      open();
    };

    const search = debounce(async (term) => {
      if (controller) controller.abort();
      if (term.length < 2) {
        close();
        return;
      }
      controller = typeof AbortController === 'function' ? new AbortController() : null;
      try {
        const payload = await api.get(`${endpoint}?q=${encodeURIComponent(term)}`);
        render((payload && payload.data) || []);
      } catch {
        close();
      }
    }, 160);

    on(input, 'input', () => {
      form.classList.toggle('has-value', input.value.length > 0);
      search(input.value.trim());
    });

    on(input, 'focus', () => {
      if (items.length) open();
    });

    on(input, 'keydown', (event) => {
      if (event.key === 'Escape') {
        // Escape closes the panel even when it only holds the "no matches"
        // note, which has no options to walk through.
        close();
        return;
      }
      if (!items.length) return;
      if (event.key === 'ArrowDown') {
        event.preventDefault();
        setActive(active + 1);
      } else if (event.key === 'ArrowUp') {
        event.preventDefault();
        setActive(active - 1);
      } else if (event.key === 'Enter' && active >= 0) {
        event.preventDefault();
        window.location.href = items[active].dataset.href;
      }
    });

    if (clear) {
      on(clear, 'click', () => {
        input.value = '';
        form.classList.remove('has-value');
        close();
        input.focus();
      });
    }

    on(document, 'click', (event) => {
      if (!form.contains(event.target)) close();
    });

    form.classList.toggle('has-value', input.value.length > 0);
  }
}
