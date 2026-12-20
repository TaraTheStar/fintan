// SPDX-License-Identifier: AGPL-3.0-or-later

// The service worker shows a notification when the box pushes one, and
// opens the list of notices when it is tapped. It does nothing else: it
// keeps no copy of the page, since a kept page would outlive an update.
//
// What arrives is a pointer, the kind of notice waiting and nothing of its
// words (design §8.8), so the notification says only that.

const words = {
  reminder: 'A reminder',
  event: 'A calendar alert',
  task: 'A task has run',
  proposal: 'A task is proposed',
};

self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));

self.addEventListener('push', (e) => {
  let kind = '';
  try {
    kind = (e.data && e.data.json().kind) || '';
  } catch {
    // Something that is not the box's shape still says something is waiting.
  }
  e.waitUntil(
    self.registration.showNotification('fintan', {
      body: words[kind] || 'Something is waiting',
      icon: '/icon-192.png',
    }),
  );
});

// Opening any notification opens the list of every notice, and clears the
// others, since all of them are in it.
self.addEventListener('notificationclick', (e) => {
  e.notification.close();
  e.waitUntil(
    (async () => {
      const open = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
      const done = open.length
        ? (open[0].postMessage({ go: 'notices' }), open[0].focus())
        : self.clients.openWindow('/#/notices');
      for (const n of await self.registration.getNotifications()) n.close();
      return done;
    })(),
  );
});
