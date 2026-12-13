// Fetch wrapper: JSON in, JSON out, CSRF header on mutations.
import { readCookie } from './dom.js';

export class ApiError extends Error {
  constructor(message, status, code) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
  }
}

// csrfToken is the token to submit on a mutation. The readable cookie names
// the session the browser is presenting, so it wins; the token rendered into
// the page is the fallback for a browser whose cookie was cleared, and it is
// what lets the server hand out a fresh pair instead of refusing the write.
export function csrfToken() {
  const fromCookie = readCookie('nexus_csrf');
  if (fromCookie) return fromCookie;
  const body = typeof document !== 'undefined' ? document.body : null;
  return (body && body.dataset.csrf) || '';
}

async function parse(response) {
  const text = await response.text();
  let payload = null;
  if (text) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }
  if (!response.ok) {
    const info = payload && payload.error ? payload.error : null;
    throw new ApiError((info && info.message) || `request failed (${response.status})`, response.status, info && info.code);
  }
  return payload;
}

export function request(method, url, { body = null, headers = {} } = {}) {
  const init = { method, headers: { Accept: 'application/json', ...headers }, credentials: 'same-origin' };
  if (body !== null) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  if (method !== 'GET' && method !== 'HEAD') {
    const token = csrfToken();
    if (token) init.headers['X-CSRF-Token'] = token;
  }
  return fetch(url, init).then(parse);
}

export const api = {
  get: (url) => request('GET', url),
  post: (url, body) => request('POST', url, { body: body ?? {} }),
  patch: (url, body) => request('PATCH', url, { body: body ?? {} }),
  del: (url) => request('DELETE', url),
};
