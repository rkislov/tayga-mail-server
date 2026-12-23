// Only public, versioned Workspace assets belong in Cache Storage.
const prefix = 'tayga-workspace-shell-';
const cacheName = prefix + '64a9a9e4ffd73206d9a0';
const start = '/mobile/';
const assets = ["/mobile/icon-180.png","/mobile/icon-192.png","/mobile/icon-512.png","/mobile/launch.js","/mobile/manifest.webmanifest","/mobile/offline.js?v=05cd6851fbe8567d","/mobile/workspace.css?v=38d28859600f75dd","/mobile/workspace.js?v=ab4c6247327151b5","/assets/favicon.svg?v=1.0.5","/assets/app.css?v=1.4.6-web.4","/assets/ckeditor5/ckeditor5.css","/assets/markdown-it.js?v=15.0.3","/assets/app.js?v=1.4.6-web.4","/assets/dawn/day.webp","/assets/dawn/night.webp","/assets/dawn/onest-cyrillic.woff2","/assets/dawn/onest-latin.woff2"];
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
