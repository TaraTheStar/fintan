// SPDX-License-Identifier: AGPL-3.0-or-later

// What a persona writes is rendered as markdown, and it is not trusted: it
// may repeat a web page it fetched, and that page may have been written to
// attack whoever reads the answer. So the rendered markup is reduced to a
// short list of harmless elements before it reaches the page.

import DOMPurify from 'dompurify';
import { Marked } from 'marked';

const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

// Two things never become markup at all, before the sanitiser is reached.
//
// Raw HTML in a reply is shown as the text it is. A persona has no reason
// to write markup, and showing it makes an attempt visible instead of
// silently dropped.
//
// An image is shown as its address. Rendering one is a request to somebody
// else's server, which tells them the answer was read and can carry
// anything the model was talked into putting in the address.
const marked = new Marked({
  gfm: true,
  breaks: true,
  renderer: {
    html(token) {
      return esc(token.text);
    },
    image(token) {
      return esc(`[${token.text || 'image'}: ${token.href}]`);
    },
  },
});

const purify = DOMPurify(window);

// The sanitiser is the second line: if an image element reaches it anyway,
// it is replaced by its address here too.
purify.addHook('uponSanitizeElement', (node, data) => {
  if (data.tagName !== 'img') return;
  const alt = node.getAttribute('alt') || 'image';
  const src = node.getAttribute('src') || '';
  const span = node.ownerDocument.createElement('span');
  span.textContent = src ? `[${alt}: ${src}]` : `[${alt}]`;
  node.replaceWith(span);
});

// A link opens in a new tab with no way back to this page, and only to a
// web or mail address.
purify.addHook('afterSanitizeAttributes', (node) => {
  if (node.tagName !== 'A') return;
  const href = node.getAttribute('href') || '';
  if (!/^(https?:|mailto:)/i.test(href)) {
    node.removeAttribute('href');
    return;
  }
  node.setAttribute('target', '_blank');
  node.setAttribute('rel', 'noopener noreferrer nofollow');
  // The address is shown on hover, so a link whose text says one place and
  // whose target is another can be seen for what it is.
  node.setAttribute('title', href);
});

const allowed = {
  ALLOWED_TAGS: [
    'p', 'br', 'hr', 'em', 'strong', 'del', 'code', 'pre', 'blockquote',
    'ul', 'ol', 'li', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'a',
    'table', 'thead', 'tbody', 'tr', 'th', 'td', 'span', 'img',
  ],
  // No class and no style: a reply cannot dress itself as part of the page.
  ALLOWED_ATTR: ['href', 'title', 'target', 'rel', 'align', 'start'],
  ALLOW_DATA_ATTR: false,
  ALLOW_ARIA_ATTR: false,
  ALLOWED_URI_REGEXP: /^(?:https?:|mailto:)/i,
};

export function render(text) {
  const html = marked.parse(text || '', { async: false });
  return purify.sanitize(html, allowed);
}

// snippet turns a search result into markup: everything escaped, and the
// matched words, which the box marks with two control characters, wrapped
// for emphasis.
export function snippet(text) {
  return esc(text || '').replace(/\x02/g, '<mark>').replace(/\x03/g, '</mark>');
}
