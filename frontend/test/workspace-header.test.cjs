const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

const source = name => fs.readFileSync(path.join(__dirname, '../src', name), 'utf8');
const app = source('app.js');
const design = source('design-pack.js');
const settle = () => new Promise(resolve => setImmediate(resolve));

function fixture(t) {
  const {window:w} = new JSDOM(`
    <summary id="workspace-profile"><span></span><i>⌄</i></summary>
    <form id="profile-form"></form>
    <button id="btn-notify-perm"></button>`,
    {url:'https://mail.example.test/', runScripts:'outside-only'});
  t.after(() => w.close());
  w.$ = id => w.document.getElementById(id);
  w.state = {login:Symbol(), email:'owner@example.test', tokens:{access_token:'fixture'},
    me:{email:'owner@example.test', display_name:'Роман Кислов'}};
  w.mailImageText = ru => ru;
  w.workspaceIcon = icon => `<svg data-icon="${icon}"></svg>`;
  w.showToast = () => {};
  w.eval(source('i18n.js') + '\napplyLang("ru");\n'
    + app.slice(app.indexOf('function accountInitials('), app.indexOf('const systemColorMode'))
    + design.slice(design.indexOf('function avatarFallback('), design.indexOf('// Shared, accessible browser'))
    + app.slice(app.indexOf('let pushStatus ='), app.indexOf("navigator.serviceWorker?.addEventListener('message'")));
  return w;
}

test('the sidebar omits the duplicate avatar in both the static and rebuilt navigation', () => {
  const shell = fs.readFileSync(path.join(__dirname, '../../internal/frontend/dist/index.html'), 'utf8');
  assert.doesNotMatch(shell, /nav-avatar/);
  assert.doesNotMatch(source('personal-space.js'), /nav-avatar/);
});

test('the header photo survives navigation and updates after upload or deletion', async t => {
  const w = fixture(t);
  const badge = w.$('workspace-profile').firstElementChild;
  const photo = w.$('profile-avatar');
  const revoked = [];
  let server = 'original', reads = 0;
  w.URL.createObjectURL = blob => 'blob:' + blob;
  w.URL.revokeObjectURL = url => revoked.push(url);
  w.HTMLImageElement.prototype.decode = async function() {
    if (this.src === 'blob:invalid') throw Error('decode failed');
  };
  w.fetch = async (path, opts) => {
    assert.equal(opts.headers.Authorization, 'Bearer fixture');
    assert.equal(path, '/api/v1/me/avatar');
    reads++;
    return {ok:!!server, blob:async () => server};
  };
  w.api = async (_, opts) => { server = opts.method === 'PUT' ? 'new' : null; };
  w.dispatchEvent(new w.Event('tms-session-started'));
  await settle();
  const original = badge.firstElementChild;
  w.updateNavUser(w.state.email, false);
  assert.equal(reads, 1);
  assert.equal(badge.firstElementChild, original);
  assert.equal(badge.querySelector('img').src, 'blob:original');
  assert.equal(photo.hidden, false);
  assert.equal(photo.src, 'blob:original');
  const input = w.document.querySelector('.profile-avatar-controls input');
  Object.defineProperty(input, 'files', {value:[new w.File([''], 'photo.png', {type:'image/png'})]});
  await input.onchange();
  assert.equal(badge.querySelector('img').src, 'blob:new');
  assert.equal(photo.src, 'blob:new');
  await w.document.querySelector('.profile-avatar-controls button').onclick();
  assert.equal(badge.textContent, 'РК');
  assert.equal(photo.hidden, true);
  assert.deepEqual(revoked, ['blob:original', 'blob:new']);
  server = 'invalid';
  await w.loadAccountAvatar(photo);
  assert.equal(revoked.at(-1), 'blob:invalid');
  assert.equal(badge.textContent, 'РК');
});

test('a late photo cannot appear under a different login', async t => {
  const w = fixture(t);
  let release;
  w.fetch = async () => ({ok:true, blob:() => new Promise(resolve => { release = resolve; })});
  w.URL.createObjectURL = () => 'blob:old';
  w.HTMLImageElement.prototype.decode = async () => {};
  const old = w.loadAccountAvatar(w.$('profile-avatar'));
  await settle();
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  w.state.login = Symbol();
  w.state.me = {email:'new@example.test', display_name:'Анна Иванова'};
  w.state.email = w.state.me.email;
  w.fetch = async () => ({ok:false});
  w.dispatchEvent(new w.Event('tms-session-started'));
  release('old');
  await old;
  assert.equal(w.$('workspace-profile').firstElementChild.textContent, 'АИ');
  assert.equal(w.$('profile-avatar').hasAttribute('src'), false);
});

function pushFixture(t) {
  const w = fixture(t);
  w.Notification = {permission:'granted', requestPermission:async () => w.Notification.permission};
  w.PushManager = class {};
  w.b64urlToBuf = () => new ArrayBuffer(0);
  const manager = {
    getSubscription:async () => manager.sub,
    subscribe:async () => manager.sub = {endpoint:'https://example.test/fixture', unsubscribe:async () => { manager.sub = null; }}
  };
  const registration = {pushManager:manager};
  Object.defineProperty(w.navigator, 'serviceWorker', {value:{
    getRegistration:async () => registration, register:async () => registration, ready:Promise.resolve(registration)
  }});
  return {w, manager, button:w.$('btn-notify-perm')};
}

test('the bell checks browser permission and the signed-in account on the server', async t => {
  const {w, manager, button} = pushFixture(t);
  await manager.subscribe();
  let active = false;
  w.api = async (path,opts) => {
    assert.equal(path, '/api/v1/push/status');
    assert.deepEqual(JSON.parse(opts.body), {endpoint:manager.sub.endpoint});
    return {active};
  };
  await w.refreshPushStatus();
  assert.equal(button.textContent, 'Выкл.');
  assert.equal(button.querySelector('svg').dataset.icon, 'bellOff');
  active = true;
  await w.refreshPushStatus();
  assert.equal(button.textContent, 'Вкл.');
  assert.equal(button.getAttribute('aria-pressed'), 'true');
  w.applyLang('en');
  assert.equal(button.textContent, 'On');
  assert.match(button.getAttribute('aria-label'), /are on/);
  w.Notification.permission = 'denied';
  w.dispatchEvent(new w.Event('focus'));
  assert.equal(button.textContent, 'Off');
  assert.equal(button.getAttribute('aria-pressed'), 'false');
  assert.match(button.title, /site settings/);
});

test('pending clicks, failed changes and a failed status check never report false success', async t => {
  const {w, manager, button} = pushFixture(t);
  let fail = true, active = false, writes = 0;
  w.api = async (path, opts) => {
    if (path === '/api/v1/push/status') return {active};
    if (!opts.method) return {public_key:'fixture'};
    writes++;
    if (fail) throw Error('server error');
    active = opts.method === 'POST';
  };
  await w.refreshPushStatus();
  button.click();
  button.click();
  assert.equal(button.disabled, true);
  await settle();
  assert.equal(writes, 1);
  assert.equal(manager.sub, null);
  assert.equal(button.textContent, 'Выкл.');
  fail = false;
  button.click();
  await settle();
  assert.equal(button.textContent, 'Вкл.');
  fail = true;
  button.click();
  await settle();
  assert.equal(button.textContent, 'Вкл.');
  assert.ok(manager.sub);
  const api = w.api;
  w.api = async () => { throw Error('offline'); };
  await w.refreshPushStatus();
  assert.equal(button.textContent, '?');
  assert.equal(button.hasAttribute('aria-pressed'), false);
  w.api = api;
  button.click();
  await settle();
  assert.equal(button.textContent, 'Вкл.');
  fail = false;
  button.click();
  await settle();
  assert.equal(button.textContent, 'Выкл.');
  assert.equal(manager.sub, null);
});

test('meetings stay in app navigation and the profile menu keeps the phone after Profile', t => {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/frontend/dist/index.html'), 'utf8');
  const {window:w} = new JSDOM(html, {url:'https://mail.example.test/', runScripts:'outside-only'});
  t.after(() => w.close());
  w.$ = id => w.document.getElementById(id);
  w.matchMedia = () => ({matches:false, addEventListener() {}});
  Object.assign(w, {lang:'ru', mobileWorkspace:false, state:{}, designIcon:() => '', t:key => key,
    updatePushButton() {}, updateNavUser() {}});
  w.eval(source('personal-space.js'));
  const menu = w.document.querySelector('.workspace-profile-menu');
  assert.equal(menu.querySelector('[data-app="vks"]'), null);
  assert.equal(menu.querySelector('[data-app="profile"]').nextElementSibling.id, 'sip-phone-open');
  assert.ok(w.document.querySelector('.workspace-app-links [data-app="vks"]'));
});
