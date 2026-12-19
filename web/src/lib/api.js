// SPDX-License-Identifier: AGPL-3.0-or-later

// Every call goes to the box this page came from and nowhere else. The
// page's content policy enforces that; this module just never tries.

export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

async function call(method, path, body) {
  const init = { method, credentials: 'same-origin', headers: {} };
  if (body instanceof Blob) {
    // A file is sent as its bytes, with nothing around them.
    init.headers['Content-Type'] = 'application/octet-stream';
    init.body = body;
  } else if (body !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(path, init);
  } catch {
    throw new ApiError(0, 'The box cannot be reached.');
  }
  let data = null;
  try {
    data = await res.json();
  } catch {
    // An answer that is not JSON has nothing to show.
  }
  if (!res.ok) {
    throw new ApiError(res.status, (data && data.error) || `The box answered ${res.status}.`);
  }
  return data;
}

export const api = {
  get: (path) => call('GET', path),
  post: (path, body = {}) => call('POST', path, body),
  del: (path) => call('DELETE', path),
  // upload sends a file's bytes as the body of a POST.
  upload: (path, file) => call('POST', path, file),
};
