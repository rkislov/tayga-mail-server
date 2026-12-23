const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');

const source = path.join(__dirname, 'src/mobile');
const dist = path.join(__dirname, '../internal/frontend/dist');
const target = path.join(dist, 'mobile');
fs.mkdirSync(target, {recursive: true});
const mobileFiles = fs.readdirSync(source).filter(name => name !== 'sw.js').sort();
for (const name of mobileFiles) fs.copyFileSync(path.join(source, name), path.join(target, name));

const index = fs.readFileSync(path.join(dist, 'index.html'), 'utf8');
const embeddedAssets = [...index.matchAll(/(?:href|src)="(\/assets\/[^"]+)"/g)]
  .map(match => match[1]).filter(url => /\.(css|js|svg)(?:\?|$)/.test(url));
const versioned = ['workspace.css', 'workspace.js', 'offline.js'];
const mobileUrls = mobileFiles.map(name => {
  const url = '/mobile/' + name;
  if (!versioned.includes(name)) return url;
  const hash = crypto.createHash('sha256').update(fs.readFileSync(path.join(target, name)));
  return url + '?v=' + hash.digest('hex').slice(0, 16);
});
const dawn = ['day.webp', 'night.webp', 'onest-cyrillic.woff2', 'onest-latin.woff2']
  .map(file => '/assets/dawn/' + file);
const urls = [...new Set([...mobileUrls, ...embeddedAssets, ...dawn])];
const worker = fs.readFileSync(path.join(source, 'sw.js'), 'utf8');
const revision = crypto.createHash('sha256').update(index).update(worker);
for (const url of urls) revision.update(fs.readFileSync(path.join(dist, url.split('?')[0])));
fs.writeFileSync(path.join(target, 'sw.js'), worker
  .replace('__TAYGA_OFFLINE_REVISION__', revision.digest('hex').slice(0, 20))
  .replace('/* __TAYGA_OFFLINE_ASSETS__ */ []', JSON.stringify(urls)));
