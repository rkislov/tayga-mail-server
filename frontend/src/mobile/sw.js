// Only public, versioned Workspace assets belong in Cache Storage.
const prefix = 'tayga-workspace-shell-';
const cacheName = prefix + '__TAYGA_OFFLINE_REVISION__';
const start = '/mobile/';
const assets = /* __TAYGA_OFFLINE_ASSETS__ */ [];
const paths = new Set(assets);

self.addEventListener('install', event => {
  event.waitUntil((async () => {
    const cache = await caches.open(cacheName);
    await cache.addAll([start, ...assets].map(url => new Request(url, {cache: 'reload', credentials: 'omit'})));
    await self.skipWaiting();
  })());
});

self.addEventListener('activate', event => {
  event.waitUntil((async () => {
    for (const name of await caches.keys()) {
      if (name.startsWith(prefix) && name !== cacheName) await caches.delete(name);
    }
    await self.clients.claim();
  })());
});

self.addEventListener('fetch', event => {
  const {request} = event;
  const url = new URL(request.url);
  if (request.method !== 'GET' || url.origin !== self.location.origin) return;
  if (request.mode === 'navigate' && url.pathname === start) {
    event.respondWith(fetch(request).catch(async () => (await (await caches.open(cacheName)).match(start)) || Response.error()));
    return;
  }
  const key = url.pathname + url.search;
  if (!paths.has(key)) return;
  event.respondWith(caches.open(cacheName).then(async cache => (await cache.match(key)) || fetch(request)));
});
