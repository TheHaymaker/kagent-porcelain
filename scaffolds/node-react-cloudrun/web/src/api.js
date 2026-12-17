// Thin client for the Express API. Same origin, so IAP's session cookie is sent
// automatically; no tokens in the browser code.

// What a failed call throws. `code` (from the API, or "offline") and `status`
// are for web/src/messages.js to choose a plain sentence from; the message is
// for the console and tests, never for the page.
export class ApiError extends Error {
  constructor(message, { code, status } = {}) {
    super(message);
    this.name = 'ApiError';
    this.code = code;
    this.status = status;
  }
}

async function request(path, options = {}) {
  let response;
  try {
    response = await fetch(`/api${path}`, {
      headers: { 'Content-Type': 'application/json' },
      ...options,
    });
  } catch {
    throw new ApiError('Network request failed', { code: 'offline' });
  }
  const body = await response.json().catch(() => ({}));
  if (!response.ok) {
    throw new ApiError(body.error ?? `Request failed (${response.status})`, {
      code: body.code,
      status: response.status,
    });
  }
  return body;
}

export const api = {
  me: () => request('/me'),
  listItems: () => request('/items').then((b) => b.items),
  addItem: (title) => request('/items', { method: 'POST', body: JSON.stringify({ title }) }),
  toggleItem: (id) => request(`/items/${id}/toggle`, { method: 'POST' }),
};
