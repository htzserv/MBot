const CACHE_NAME = 'mbot-go-pwa-v6';
const PRECACHE_URLS = ['/manifest.json', '/favicon.svg', '/icon-192.png', '/icon-512.png'];

self.addEventListener('install', (e) => {
  e.waitUntil(
    caches.open(CACHE_NAME)
      .then(cache => cache.addAll(PRECACHE_URLS).catch(() => {}))
      .then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', (e) => {
  e.waitUntil(
    caches.keys()
      .then(ks => Promise.all(ks.filter(k => k !== CACHE_NAME).map(k => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', (e) => {
  const req = e.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;
  // Never intercept HTML navigations, app shells, or API calls so updates always load fresh!
  if (
    req.mode === 'navigate' ||
    url.pathname === '/' ||
    url.pathname === '/app' ||
    url.pathname === '/app.html' ||
    url.pathname === '/miniapp' ||
    url.pathname === '/ui2' ||
    url.pathname === '/ui2.html' ||
    url.pathname === '/index.html' ||
    url.pathname.startsWith('/api/') ||
    url.pathname === '/open'
  ) {
    return;
  }
  e.respondWith(
    fetch(req)
      .then(res => {
        if (res && res.ok) {
          const copy = res.clone();
          caches.open(CACHE_NAME).then(c => c.put(req, copy)).catch(() => {});
        }
        return res;
      })
      .catch(() => caches.match(req).then(hit => hit || Response.error()))
  );
});
