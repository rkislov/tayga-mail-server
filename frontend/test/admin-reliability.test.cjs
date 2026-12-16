const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

const source = name => fs.readFileSync(path.join(__dirname, '../src', name), 'utf8');
const app = source('app.js');
const functions = ['fmtBytes','fmtNum','formatUptime','escapeHtml','setMsg','renderMonitorReliability',
  'refreshMonitor','videoInviteRoom','openNotifyHref','enterAccount','startNotifyLive'];
const script = functions.map(name => {
  const start = app.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, name);
  return app.slice(app.lastIndexOf('\n', start), app.indexOf('\n}', start) + 2);
}).join('\n');

function fixture(t) {
  const html = '<span id="acct-email"></span><div id="app-monitor"><div id="monitor-grid"></div><p id="monitor-msg"></p></div>';
  const dom = new JSDOM(html, {url:'https://demo.test/?notification=admin&lang=ru', runScripts:'outside-only'});
  const w = dom.window;
  t.after(() => w.close());
  w.$ = id => w.document.getElementById(id);
  w.state = {me:{id:'actor', is_global_admin:true, is_admin:true}};
  w.lang = 'ru';
  w.mailImageText = (ru, en) => w.lang === 'en' ? en : ru;
  w.monitorRequest = 0;
  w.renderDeployment = w.renderMonitorHistory = () => {};
  w.eval(script);
  return w;
}

const GiB = 1024 ** 3;
const checked = '2026-01-02T10:00:00Z';
const rotation = {enabled:true, state:'ok', keep_last:7, keep_days:30, last_run:checked, managed:10, removed:2, bytes:3*GiB};
const snapshot = {
  checked_at:checked, min_free_bytes:2*GiB, min_free_percent:10, rotation,
  disks:[
    {role:'mail',state:'low',available_bytes:GiB,total_bytes:20*GiB},
    {role:'database',state:'ok',available_bytes:10*GiB,total_bytes:20*GiB},
    {role:'logs',state:'unavailable',available_bytes:0,total_bytes:0}
  ],
  sync_available:true, sync_total:21,
  sync:Array.from({length:20}, (_,i) => ({
    email:i ? 'box'+i+'@example.test' : '<img src=x>@example.test', protocol:['ews','activesync','mapi-http'][i%3],
    failures:4, since:'2026-01-02T09:52:00Z', last:checked
  }))
};

test('renders only the global overview, clears stale data on missing snapshots and access failures', async t => {
  const w = fixture(t);
  let reliability = snapshot;
  w.api = async (url, opts) => {
    if (url !== '/api/v1/admin/status') return {};
    assert.equal(opts.cache, 'no-store');
    return {reliability};
  };
  const section = () => w.$('monitor-reliability');
  for (const empty of [null, undefined]) {
    reliability = snapshot;
    await w.refreshMonitor();
    assert.equal(w.$('monitor-grid').nextElementSibling, section());
    assert.match(section().textContent, /Надёжность/);
    reliability = empty;
    await w.refreshMonitor();
    assert.equal(section(), null);
  }
  reliability = snapshot;
  await w.refreshMonitor();
  w.state.me.is_global_admin = false;
  await w.refreshMonitor();
  assert.equal(section(), null);
  w.state.me.is_global_admin = true;
  await w.refreshMonitor();
  w.api = async () => { throw Error('forbidden'); };
  await w.refreshMonitor();
  assert.equal(section(), null);
  assert.equal(w.$('monitor-msg').textContent, 'forbidden');
});

test('ignores a late response from a previous administrator and outdated refresh errors', async t => {
  const w = fixture(t);
  let resolveStatus, rejectStatus;
  w.api = url => url === '/api/v1/admin/status'
    ? new Promise((resolve, reject) => {resolveStatus = resolve; rejectStatus = reject;})
    : Promise.resolve({});
  const pending = w.refreshMonitor();
  w.state.me.id = 'other';
  resolveStatus({reliability:snapshot});
  await pending;
  assert.equal(w.$('monitor-reliability'), null);
  const stale = w.refreshMonitor();
  w.api = async () => ({reliability:snapshot});
  await w.refreshMonitor();
  rejectStatus(Error('expired'));
  await stale;
  assert.ok(w.$('monitor-reliability'));
  assert.equal(w.$('monitor-msg').textContent, '');
});

test('shows actual disk and rotation results and renders mailbox strings as text', t => {
  const w = fixture(t);
  w.renderMonitorReliability(snapshot);
  const root = w.$('monitor-reliability');
  const disks = root.querySelectorAll('.reliability-columns li');
  assert.match(disks[0].textContent, /1.00 GiB из 20.00 GiB · 5\s*%Мало места/);
  assert.match(disks[1].textContent, /База данных.*В норме/);
  assert.equal(disks[2].textContent, 'ЖурналыНет данных');
  assert.match(root.textContent, /2.00 GiB \/ 10\s*%/);
  assert.match(root.textContent, /Удалено копий2 · 3.00 GiB/);
  const sync = root.querySelector('.reliability-sync');
  assert.equal(sync.querySelectorAll('li').length, 20);
  assert.match(sync.textContent, /Показано 20 из 21/);
  assert.match(sync.textContent, /<img src=x>@example.testEWSОшибок · 4Первая · .+Последняя · /);
  assert.match(sync.textContent, /ActiveSync.*MAPI\/HTTP/);
  assert.equal(sync.querySelector('img'), null);
});

test('opens diagnostics by user ID, preserving keyboard focus by mailbox and protocol on refresh', t => {
  const w = fixture(t);
  const calls = [];
  w.state.tokens = {access_token:'test'};
  w.openFlowSyncDiagnostics = user => calls.push({...user});
  const ews = {...snapshot.sync[0],user_id:'box/one'};
  const mapi = {...ews,protocol:'mapi-http'};
  const other = {...snapshot.sync[1],user_id:'another'};
  const legacy = snapshot.sync[2];
  const render = sync => w.renderMonitorReliability({...snapshot, sync, sync_total:sync.length});
  render([ews, mapi, other, legacy]);
  const buttons = w.document.querySelectorAll('.reliability-sync button');
  assert.equal(buttons.length, 3);
  assert.equal(w.document.querySelector('.reliability-sync li:last-child > bdi').textContent, legacy.email);
  assert.equal(buttons[0].type, 'button');
  assert.equal(buttons[0].title, 'Открыть диагностику FlowSync');
  assert.equal(buttons[0].getAttribute('aria-haspopup'), 'dialog');
  assert.equal(buttons[0].getAttribute('aria-label'), ews.email + ' · EWS · ' + buttons[0].title);
  assert.equal(w.document.querySelector('img'), null);
  buttons[0].click();
  assert.deepEqual(calls, [{id:ews.user_id, email:ews.email}]);
  buttons[1].focus();
  w.lang = 'en';
  render([mapi, other, ews, legacy]);
  const active = w.document.activeElement;
  assert.equal(active, w.document.querySelector('.reliability-sync button'));
  assert.match(active.getAttribute('aria-label'), /MAPI\/HTTP · Open FlowSync diagnostics/);
  buttons[1].click(); // detached before the new snapshot
  w.state.me.is_global_admin = false;
  active.click();
  w.state.me.is_global_admin = true;
  w.state.tokens = null;
  active.click();
  w.state.tokens = {access_token:'new'};
  w.state.me = {...w.state.me}; // another session, same administrator
  active.click();
  assert.equal(calls.length, 1);
});

test('distinguishes no incidents from missing data and never reports bytes from a failed or incomplete rotation', t => {
  const w = fixture(t);
  w.lang = 'en';
  for (const [state, label] of Object.entries({off:'Off',pending:'Pending',running:'Running',failed:'Failed'})) {
    w.renderMonitorReliability({...snapshot,rotation:{...rotation,state,enabled:state !== 'off'},sync_available:false});
    const root = w.$('monitor-reliability');
    assert.match(root.textContent, new RegExp('Backup rotation' + label));
    assert.doesNotMatch(root.textContent, /3.00 GiB|Backups removed|@example|No repeated failures/);
    assert.match(root.textContent, /Mail syncUnavailable/);
  }
  w.renderMonitorReliability({...snapshot,sync:null,sync_total:0});
  assert.match(w.$('monitor-reliability').textContent, /No repeated failures/);
  assert.equal(w.document.querySelectorAll('#monitor-reliability').length, 1);
});

test('notification launch waits for the account role and only opens the overview for global administrators', async t => {
  for (const global of [false, true]) {
    const w = fixture(t);
    const opened = [];
    w.state.me = null;
    w.mmProfileSessions = {reset() {}};
    w.mobileWorkspace = w.persistentPWA = false;
    w.show = w.applyLang = w.openAndroidModule = w.stopNotifyLive = () => {};
    w.showApp = name => opened.push(name);
    let done;
    w.loadMe = () => new Promise(resolve => {done = resolve;});
    w.enterAccount({}, 'admin@example.test');
    assert.deepEqual(opened, ['mail']);
    w.state.me = {is_admin:true, is_global_admin:global};
    done();
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(w.location.search, '?lang=ru');
    assert.deepEqual(opened, global ? ['mail','monitor'] : ['mail']);
    w.openNotifyHref('admin');
    w.openNotifyHref('admin?redirect=https://elsewhere.test');
    assert.deepEqual(opened, global ? ['mail','monitor','monitor'] : ['mail']);
  }
});

test('push worker passes only the exact admin route to the notification', async t => {
  const w = fixture(t);
  const routes = [];
  w.clients = {matchAll:async () => []};
  w.registration = {showNotification:(_, options) => routes.push(options.data.href)};
  w.eval(source('sw.js'));
  for (const href of ['admin','admin?next=mail']) {
    const event = new w.Event('push');
    let promise;
    event.data = {json:() => ({href})};
    event.waitUntil = value => {promise = value;};
    w.dispatchEvent(event);
    await promise;
  }
  assert.deepEqual(routes, ['admin','mail']);
});
