const CACHE_NAME = 'mbot-go-pwa-v5';
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => {
  e.waitUntil(caches.keys().then(ks => Promise.all(ks.map(k => caches.delete(k)))));
  self.clients.claim();
});
self.addEventListener('fetch', (e) => {
  const req = e.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  // Never intercept HTML navigations, /app, /miniapp, or API calls so updates always load fresh!
  if (req.mode === 'navigate' || url.pathname === '/' || url.pathname === '/app' || url.pathname === '/miniapp' || url.pathname.startsWith('/api/')) {
    return;
  }
  e.respondWith(fetch(req).catch(() => caches.match(req)));
});
