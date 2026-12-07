(() => {
  if (location.pathname !== '/' && location.pathname !== '/index.html') return;
  if (navigator.standalone !== true && !window.matchMedia('(display-mode: standalone)').matches) return;
  location.replace(`/mobile/${location.search}${location.hash}`);
})();
