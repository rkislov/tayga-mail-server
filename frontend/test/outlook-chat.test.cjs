const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

const read = file => fs.readFileSync(path.resolve(__dirname, '../..', file), 'utf8');
const panelHTML = read('internal/outlookchat/panel.html');
const panelJS = read('internal/outlookchat/panel.js');
const profileJS = read('frontend/src/mattermost-sessions.js');
const indexHTML = read('internal/frontend/dist/index.html');
const profileHTML = ['outlook-chat-card', 'mm-session-card'].map(id =>
  indexHTML.match(new RegExp('<section [^>]*id="' + id + '"[^>]*>[\\s\\S]*?</section>'))[0]
).join('');
const settle = () => new Promise(resolve => setImmediate(resolve));
const origin = 'https://mail.example.test';

function fixture(t, html, url) {
  // Neither Office.js nor any remote resources are loaded. Only evaluate the source under test.
  const {window: w} = new JSDOM(html, {url, runScripts: 'outside-only'});
  const calls = [];
  function unexpected(name) {
    return function () { calls.push(name); throw new Error('Unexpected ' + name); };
  }
  for (const name of ['fetch', 'XMLHttpRequest', 'WebSocket', 'open']) w[name] = unexpected(name);
  w.navigator.sendBeacon = unexpected('sendBeacon');
  t.after(() => {
    w.close();
    assert.deepEqual(calls, [], 'No message sends or unsolicited requests');
  });
  return w;
}

function panel(t, item, {office = true, account = ' Self@EXAMPLE.test ', language = 'en-US'} = {}) {
  const w = fixture(t, panelHTML, origin + '/outlook/chat/panel');
  const opened = [], reads = [];
  if (item) {
    for (const field of ['body', 'bcc', 'subject', 'attachments']) {
      Object.defineProperty(item, field, {get() { reads.push(field); throw new Error(field); }});
    }
  }
  t.after(() => assert.deepEqual(reads, []));
  let ready;
  if (office) {
    w.Office = {
      onReady(callback) { ready = callback; },
      context: {
        displayLanguage: language,
        mailbox: {userProfile: {emailAddress: account}, item},
        ui: {openBrowserWindow(url) { opened.push(url); }},
      },
    };
  }
  w.eval(panelJS);
  const links = () => [...w.document.querySelectorAll('#people a')];
  assert.deepEqual(links(), []);
  if (office) ready();
  assert.deepEqual(opened, []);
  return {w, links, opened, status: w.document.getElementById('status')};
}

function clickHandled(w, link) {
  let handled;
  link.addEventListener('click', event => {
    handled = event.defaultPrevented;
    event.preventDefault(); // Observe ordinary browser fallback without navigating jsdom.
  }, {once: true});
  link.dispatchEvent(new w.MouseEvent('click', {bubbles: true, cancelable: true}));
  return handled;
}

test('Outlook lists unique colleagues only and opens the chosen peer under the current account', async t => {
  const name = '<img src=x onerror="alert(1)"> & Павел';
  const {w, links, opened} = panel(t, {
    from: {emailAddress: ' A&x+team@EXAMPLE.test ', displayName: name},
    sender: {emailAddress: 'delegate@example.test'},
    to: [{emailAddress: 'self@example.test'}, {emailAddress: 'a&x+TEAM@example.test'},
      {emailAddress: 'outside@sub.example.test'}, {emailAddress: 'a..b@example.test'},
      {emailAddress: 'attacker@evil.test@example.test'}, {emailAddress: 'to@example.test'}],
    cc: [{emailAddress: 'cc@example.test'}, {emailAddress: 'SELF@example.test'}],
  });
  await settle();
  assert.deepEqual(opened, []);
  const people = links();
  assert.deepEqual(people.map(a => a.querySelector('span').textContent),
    ['a&x+team@example.test', 'delegate@example.test', 'to@example.test', 'cc@example.test']);
  assert.equal(people[0].querySelector('strong').textContent, name);
  assert.equal(people[0].querySelector('img'), null);
  assert.equal(people[0].href, origin + '/#chat?peer=a%26x%2Bteam%40example.test&account=self%40example.test');
  assert.equal(clickHandled(w, people[0]), true);
  assert.deepEqual(opened, [people[0].href]);
});

test('Outlook falls back to a safe ordinary link if native opening is missing or fails', t => {
  const {w, links, opened} = panel(t, {to: [{emailAddress: 'bob@example.test'}]}, {language: 'ru-RU'});
  const [link] = links();
  assert.equal(link.href, origin + '/#chat?peer=bob%40example.test&account=self%40example.test');
  assert.equal(link.target, '_blank');
  assert.ok(link.relList.contains('noopener') && link.relList.contains('noreferrer'));
  assert.match(link.textContent, /В чат/);
  w.Office.context.ui.openBrowserWindow = () => { throw new Error('Unsupported'); };
  assert.equal(clickHandled(w, link), false);
  delete w.Office.context.ui;
  assert.equal(clickHandled(w, link), false);
  assert.deepEqual(opened, []);
});

test('Outlook does not offer a chat without Office, a valid account, an item or a colleague', t => {
  const bob = () => ({from: {emailAddress: 'bob@example.test'}});
  for (const [item, options, status] of [
    [bob(), {office: false}, /Office\.js/],
    [bob(), {account: 'invalid'}, /Open an email/],
    [null, {}, /Open an email/],
    [{from: {emailAddress: 'outside@other.test'}}, {}, /No other participants/],
  ]) {
    const f = panel(t, item, options);
    assert.deepEqual(f.links(), []);
    assert.match(f.status.textContent, status);
  }
});

test('Outlook opens the organization on the Tayga origin without including recipient data', t => {
  const {w, opened} = panel(t, {to: [{emailAddress: 'bob@example.test'}]}, {language: 'ru-RU'});
  const org = w.document.getElementById('organization');
  assert.equal(org.hidden, false);
  assert.match(org.textContent, /оргструктура/);
  assert.equal(clickHandled(w, org), true);
  assert.deepEqual(opened, [origin + '/#organization']);
  assert.equal(panel(t, null).w.document.getElementById('organization').href, origin + '/#organization');
});

const addinPath = '/api/v1/me/outlook-chat';
const sessionsPath = '/api/v4/users/me/sessions';

function profile(t) {
  const w = fixture(t, profileHTML, origin);
  const f = {current: {available: true, installed: false}, consent: false, prompts: [], calls: []};
  w.$ = id => w.document.getElementById(id);
  w.state = {tokens: {access_token: 'test'}};
  w.mailImageText = (_, en) => en;
  w.setMsg = (el, text) => { el.textContent = text; };
  w.confirm = prompt => { f.prompts.push(prompt); return f.consent; };
  w.api = async (url, options = {}) => {
    const method = options.method || 'GET';
    f.calls.push([url, method, options.body]);
    options._guard();
    if (url === sessionsPath && method === 'GET') return [];
    if (url !== addinPath) throw new Error('Unexpected API');
    if (method === 'GET') return f.current;
    const installed = method === 'POST';
    f.current = {available: true, installed, enabled: installed};
  };
  w.eval(profileJS + '\nwindow.profile = mmProfileSessions;');
  f.card = w.$('outlook-chat-card');
  f.button = w.$('outlook-chat-action');
  f.status = w.$('outlook-chat-status');
  f.refresh = async () => { await w.profile.refresh(); await settle(); };
  f.reset = w.profile.reset;
  f.writes = () => f.calls.filter(([, method]) => method !== 'GET');
  return f;
}

test('Profile reads status only, requires separate consent for installation and removal', async t => {
  const f = profile(t);
  assert.equal(f.card.hidden, true);
  assert.deepEqual(f.calls, []);
  await f.refresh();
  assert.deepEqual(f.calls, [[addinPath, 'GET', undefined], [sessionsPath, 'GET', undefined]]);
  assert.equal(f.card.hidden, false);
  assert.equal(f.button.hidden, false);
  assert.match(f.button.textContent, /Add to Outlook/);
  assert.deepEqual(f.prompts, []);
  f.button.click();
  await settle();
  assert.match(f.prompts[0], /allow reading the open Outlook item/);
  assert.deepEqual(f.writes(), []);
  f.consent = true;
  f.button.click();
  f.button.click();
  await settle();
  assert.deepEqual(f.writes(), [[addinPath, 'POST', undefined]]);
  assert.match(f.status.textContent, /Added to this mailbox/);
  assert.match(f.button.textContent, /Remove/);
  f.consent = false;
  f.button.click();
  await settle();
  assert.match(f.prompts.at(-1), /Remove Tayga Chat/);
  assert.equal(f.writes().length, 1);
  f.consent = true;
  f.button.click();
  await settle();
  assert.deepEqual(f.writes(), [[addinPath, 'POST', undefined], [addinPath, 'DELETE', undefined]]);
  assert.match(f.button.textContent, /Add to Outlook/);
});

test('Profile hides conflicting actions, only offers removal for stale or disabled installations', async t => {
  const f = profile(t);
  f.consent = true;
  await f.refresh();
  const oldAction = f.button.onclick;
  f.current = {available: false, installed: false, conflict: true};
  await f.refresh();
  assert.equal(f.card.hidden, false);
  assert.match(f.status.textContent, /Another add-in/);
  assert.equal(f.button.hidden, true);
  assert.equal(f.button.onclick, null);
  f.button.click();
  await oldAction();
  assert.deepEqual(f.prompts, []);
  for (const [flags, message] of [
    [{available: true, stale: true, enabled: true}, /server address has changed/],
    [{available: true, enabled: false}, /Disabled in Outlook/],
    [{available: false}, /unavailable/],
  ]) {
    f.current = {installed: true, ...flags};
    await f.refresh();
    assert.equal(f.card.hidden, false);
    assert.equal(f.button.hidden, false);
    assert.match(f.button.textContent, /Remove/);
    assert.match(f.status.textContent, message);
  }
  assert.deepEqual(f.writes(), []);
  f.button.click();
  await settle();
  assert.deepEqual(f.writes(), [[addinPath, 'DELETE', undefined]]);
});

test('Unavailable chat and a late status from the previous profile cannot re-enable actions', async t => {
  const f = profile(t);
  f.current = {available: false, installed: false};
  await f.refresh();
  assert.equal(f.card.hidden, true);
  let resolve;
  f.current = new Promise(done => { resolve = done; });
  await f.refresh();
  f.reset();
  resolve({available: true, installed: true, enabled: true});
  await settle();
  assert.equal(f.card.hidden, true);
  assert.equal(f.button.onclick, null);
  assert.deepEqual(f.writes(), []);
});

test('Mac may finish loading Office.js with a replacement mailbox context', t => {
  const w = fixture(t, panelHTML, origin + '/outlook/chat/panel');
  let done;
  w.Office = {onReady(fn) {done=fn;}};
  w.eval(panelJS);
  w.Office = {context:{mailbox:{userProfile:{emailAddress:'me@example.test'},item:{from:{emailAddress:'qa@example.test'}}}}};
  done();
  assert.equal(w.document.querySelector('#people a').href, origin+'/#chat?peer=qa%40example.test&account=me%40example.test');
});

test('if Office never resolves, a usable directory link remains without exposing recipients', t => {
  const w = fixture(t, panelHTML, origin + '/outlook/chat/panel');
  let deadline;
  w.setTimeout = fn => {deadline = fn;};
  w.Office = {onReady() {}};
  w.eval(panelJS);
  deadline();
  assert.equal(w.document.querySelector('#people a'), null);
  const org=w.document.getElementById('organization');
  assert.equal(org.href, origin+'/#organization');
  assert.equal(org.hidden,false);
  assert.match(w.document.getElementById('status').textContent, /directory/);
});

test('only a currently available account and email can yield a recipient link after a late callback', t => {
  const w = fixture(t, panelHTML, origin + '/outlook/chat/panel');
  let retry;
  w.setTimeout = fn => {retry = fn;};
  const mailbox = {userProfile:{emailAddress:'me@example.test'}};
  w.Office = {context:{mailbox}, onReady(fn) {fn();}};
  w.eval(panelJS);
  assert.equal(w.document.querySelector('#people a'), null);
  mailbox.item = {to:{0:{emailAddress:'test@example.test'},length:1}};
  retry();
  assert.equal(w.document.querySelectorAll('#people a').length,1);
});
