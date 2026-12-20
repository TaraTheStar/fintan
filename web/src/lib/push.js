// SPDX-License-Identifier: AGPL-3.0-or-later

// Push to a phone (design §8.8), from this browser's side. The box is told
// where to send and which kinds of notice this device chose; what it sends
// is a pointer, shown by the service worker in public/sw.js.

import { api } from './api.js';

// Which kinds a device may choose, as the page names them.
export const kindNames = {
  reminder: 'Reminders',
  event: 'Calendar alerts',
  task: 'Tasks that ran',
  proposal: 'Proposed tasks',
};

export function supported() {
  return 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window;
}

// An iPhone offers push only to a site opened from the Home Screen.
export function needsHomeScreen() {
  const ios = /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
  const standalone = window.matchMedia('(display-mode: standalone)').matches || navigator.standalone === true;
  return ios && !standalone;
}

// register starts the service worker, and has a tapped notification that
// finds the page already open bring it to the list of notices.
export function register(go) {
  if (!('serviceWorker' in navigator)) return;
  navigator.serviceWorker.register('/sw.js').catch(() => {
    // A browser that refuses it is one that cannot be sent notifications.
  });
  navigator.serviceWorker.addEventListener('message', (e) => {
    if (e.data && e.data.go === 'notices') go('notices');
  });
}

const fromB64 = (s) => {
  const b = atob(s.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - (s.length % 4)) % 4));
  return Uint8Array.from(b, (c) => c.charCodeAt(0));
};
const toB64 = (buf) =>
  btoa(String.fromCharCode(...new Uint8Array(buf)))
    .replace(/\+/g, '-')
    .replace(/\//g, '_')
    .replace(/=+$/, '');

// turnOn asks for permission, subscribes this browser under the box's key,
// and hands the box the subscription with the kinds chosen.
export async function turnOn(key, kinds) {
  if ((await Notification.requestPermission()) !== 'granted') {
    throw new Error('This browser was not given permission to show notifications. It can be given in its settings for this site.');
  }
  const reg = await navigator.serviceWorker.ready;
  let sub = await reg.pushManager.getSubscription();
  // A subscription made under another key, or another box's, is not this
  // box's to use.
  const wanted = fromB64(key);
  const held = sub && sub.options.applicationServerKey && new Uint8Array(sub.options.applicationServerKey);
  if (sub && !(held && held.length === wanted.length && held.every((b, i) => b === wanted[i]))) {
    await sub.unsubscribe();
    sub = null;
  }
  if (!sub) sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: wanted });
  return api.post('/api/push', {
    endpoint: sub.endpoint,
    p256dh: toB64(sub.getKey('p256dh')),
    auth: toB64(sub.getKey('auth')),
    kinds,
  });
}

export async function turnOff() {
  const out = await api.del('/api/push');
  try {
    const reg = await navigator.serviceWorker.getRegistration();
    const sub = reg && (await reg.pushManager.getSubscription());
    if (sub) await sub.unsubscribe();
  } catch {
    // The box sends nothing more either way.
  }
  return out;
}

// held reports whether this browser still has a subscription. One whose
// data was cleared has none, while the box still thinks it does.
export async function held() {
  try {
    const reg = await navigator.serviceWorker.getRegistration();
    return !!(reg && (await reg.pushManager.getSubscription()));
  } catch {
    return false;
  }
}
