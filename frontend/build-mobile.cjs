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
const urls = [...new Set([...mobileFiles.map(name => '/mobile/' + name), ...embeddedAssets])];
const worker = fs.readFileSync(path.join(source, 'sw.js'), 'utf8');
const revision = crypto.createHash('sha256').update(index).update(worker);
for (const url of urls) revision.update(fs.readFileSync(path.join(dist, url.split('?')[0])));
fs.writeFileSync(path.join(target, 'sw.js'), worker
  .replace('__TAYGA_OFFLINE_REVISION__', revision.digest('hex').slice(0, 20))
  .replace('/* __TAYGA_OFFLINE_ASSETS__ */ []', JSON.stringify(urls)));
