// Uniq service worker: shows the notifications uniq-core sends (answer ready,
// task done) and opens the right chat when one is tapped. Nothing is cached.
self.addEventListener('install', function () { self.skipWaiting(); });
self.addEventListener('activate', function (e) { e.waitUntil(self.clients.claim()); });

self.addEventListener('push', function (e) {
  var n = { title: 'Uniq', body: '' };
  try { n = e.data.json(); } catch (err) { if (e.data) n.body = e.data.text(); }
  e.waitUntil(self.registration.showNotification(n.title || 'Uniq', {
    body: n.body || '',
    tag: n.tag || undefined,
    icon: '/assets/icons/icon-192.png',
    badge: '/assets/icons/icon-192.png',
    data: { url: n.url || '/' }
  }));
});

self.addEventListener('notificationclick', function (e) {
  e.notification.close();
  var url = new URL((e.notification.data && e.notification.data.url) || '/', self.location.origin).href;
  e.waitUntil(self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then(function (list) {
    for (var i = 0; i < list.length; i++) {
      if (list[i].url.indexOf(self.location.origin) === 0 && 'focus' in list[i]) {
        return list[i].focus().then(function (c) { return c.navigate ? c.navigate(url) : c; });
      }
    }
    return self.clients.openWindow(url);
  }));
});
