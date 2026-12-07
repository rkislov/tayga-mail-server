// Only public, versioned Workspace assets belong in Cache Storage.
const prefix = 'tayga-workspace-shell-';
const cacheName = prefix + '51cd130c416f4d0aea2e';
const start = '/mobile/';
const assets = ["/mobile/icon-180.png","/mobile/icon-192.png","/mobile/icon-512.png","/mobile/launch.js","/mobile/manifest.webmanifest","/mobile/offline.js","/mobile/workspace.css","/mobile/workspace.js","/assets/favicon.svg?v=1.0.5","/assets/app.css?v=1.3.21-phone.1","/assets/ckeditor5/ckeditor5.css","/assets/markdown-it.js?v=15.0.3","/assets/app.js?v=1.3.21-phone.1"];
const paths = new Set(assets);

self.addEventListener('install', event => {
  event.waitUntil((async () => {
    const cache = await caches.open(cacheName);
    await cache.addAll([start, ...assets].map(url => new Request(url, {cache: 'reload', credentials: 'omit'})));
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
  const key = request.mode === 'navigate' && url.pathname === start ? start : url.pathname + url.search;
  if (key !== start && !paths.has(key)) return;
  event.respondWith(caches.open(cacheName).then(async cache => (await cache.match(key)) || fetch(request)));
});
