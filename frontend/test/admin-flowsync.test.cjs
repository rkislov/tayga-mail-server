const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');
const source = name => fs.readFileSync(path.join(__dirname,'../src',name),'utf8');

function fixture(t,api) {
  const dom = new JSDOM('<body></body>',{url:'https://demo.test',runScripts:'outside-only'});
  const w = dom.window;
  t.after(() => w.close());
  w.HTMLDialogElement.prototype.showModal = function(){this.open=true;};
  w.HTMLDialogElement.prototype.close = function(){this.open=false;this.dispatchEvent(new w.Event('close'));};
  w.state = {me:{id:'actor',is_admin:true}};
  w.t = k => k;
  w.mailImageText = ru => ru;
  w.api = api;
  w.eval(source('directory.js').split('function directoryErrorText')[0] + source('admin-flowsync.js'));
  w.openFlowSyncDiagnostics({id:'target',email:'demo@example.test'});
  return w;
}

const settle = () => new Promise(resolve=>setImmediate(resolve));
const entry = {at:'2026-01-01T10:00:00Z',command:'Execute',protocol:'mapi-http',http:200,request_id:'id-one',client:'Outlook',operation:'RopOpenFolder',folder:'default_tasks',code:'0x8004010f',duration_ms:25};
const data = {enabled:true,ews_streams:1,ews_subscriptions:2,mapi_enabled:true,mapi_registrations:1,mapi_sessions:1,mapi_waits:1,
  devices:[{id:'device-one',last_seen:entry.at,blocked:true}],last_failure:entry,last_sync:{},
  events:[entry,{...entry,command:'GetStreamingEvents',request_id:'id-two',protocol:'ews',client:'<img src=x>',recovered:true,operation:'',code:'',folder:''}]};

test('shows protocol failures despite HTTP 200, filters locally and keeps expanded rows across refresh',async t=>{
  const calls=[];
  const w=fixture(t,async(path,opts)=>{calls.push({path,opts});return data;});
  await settle();
  const doc=w.document;
  assert.equal(calls[0].path,'/api/v1/admin/users/target/flowsync');
  assert.equal(calls[0].opts.cache,'no-store');
  assert.match(doc.querySelector('.fs-failure').textContent,/RopOpenFolder · Задачи · 0x8004010f · HTTP 200/);
  assert.match(doc.querySelector('.fs-devices').textContent,/Заблокировано/);
  assert.match(doc.querySelector('.fs-list').textContent,/Поток восстановлен/);
  assert.equal(doc.querySelectorAll('img').length,0);
  const errors=doc.querySelectorAll('input')[1];
  errors.click();
  assert.equal(doc.querySelectorAll('.fs-event').length,1);
  const row=doc.querySelector('.fs-event');
  row.open=true;
  doc.querySelector('.fs-toolbar button').click();
  await settle();
  assert.equal(doc.querySelector('.fs-event').open,true);
  const selector=doc.querySelector('select');
  selector.value='ews';
  selector.dispatchEvent(new w.Event('change'));
  assert.equal(doc.querySelectorAll('.fs-event').length,0);
  errors.click();
  assert.equal(doc.querySelector('.fs-event').dataset.id,'id-two');
  assert.equal(calls.length,2);
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  assert.equal(calls[1].opts.signal.aborted,true);
  assert.equal(doc.querySelector('dialog'),null);
});

test('rejects late results after changing accounts and stops polling after closing',async t=>{
  let resolve, opts;
  const w=fixture(t,(_,options)=>{opts=options;return new Promise(done=>{resolve=done;});});
  let period,cleared;
  w.setInterval=(_,delay)=>{period=delay;return 7;};
  w.clearInterval=id=>{cleared=id;};
  w.document.querySelector('input').click();
  assert.equal(period,10000);
  w.state.me.id='another';
  assert.throws(opts._guard);
  resolve(data);
  await settle();
  assert.equal(w.document.querySelector('.fs-event'),null);
  w.document.querySelector('dialog').close();
  assert.equal(cleared,7);
});

test('clears stale information on access failure',async t=>{
  let calls=0;
  const w=fixture(t,async()=>{if (++calls>1) throw Error('forbidden');return data;});
  await settle();
  w.document.querySelector('.fs-toolbar button').click();
  await settle();
  assert.doesNotMatch(w.document.body.textContent,/RopOpenFolder/);
  assert.match(w.document.body.textContent,/Не удалось получить данные/);
});

test('separates startup windows, flags gaps and keeps the selected period across refresh',async t=>{
  const before = {...entry,before_start:true};
  const after = {...entry,request_id:'id-three',at:'2026-01-01T10:02:00Z',code:'',operation:'RopGetContentsTable'};
  const snapshot = {...data,started_at:'2026-01-01T10:01:00Z',history_incomplete:true,
    last_failure:before,events:[after,before]};
  const w=fixture(t,async()=>snapshot);
  await settle();
  const doc=w.document;
  assert.match(doc.querySelector('.fs-failure').textContent,/до запуска/);
  assert.match(doc.querySelector('.fs-boundary').textContent,/До запуска/);
  assert.equal(doc.querySelector('p.fs-error').hidden,false);
  const select=doc.querySelector('select[aria-label="Период"]');
  const ids=()=>Array.from(doc.querySelectorAll('.fs-event'),el=>el.dataset.id);
  assert.deepEqual(ids(),['id-three','id-one']);
  select.value='previous';
  select.dispatchEvent(new w.Event('change'));
  assert.deepEqual(ids(),['id-one']);
  assert.equal(doc.querySelector('.fs-boundary'),null);
  snapshot.history_incomplete=false;
  doc.querySelector('.fs-toolbar button').click();
  await settle();
  assert.equal(doc.querySelector('p.fs-error').hidden,true);
  assert.deepEqual(ids(),['id-one']);
  select.value='current';
  select.dispatchEvent(new w.Event('change'));
  assert.deepEqual(ids(),['id-three']);
  doc.querySelectorAll('input')[1].click();
  assert.deepEqual(ids(),[]);
  assert.match(doc.querySelector('.fs-list').textContent,/Нет запросов по этим фильтрам/);
});

test('reports later EWS recovery and new mail together without assuming client delivery',async t=>{
  const before = {...entry,protocol:'ews',command:'GetStreamingEvents',operation:'',folder:'',code:'ErrorSubscriptionNotFound',before_start:true};
  const after = {...before,request_id:'id-two',at:'2026-01-01T10:02:00Z',before_start:false,code:'',recovered:true,new_mail:true};
  const w=fixture(t,async()=>({...data,started_at:'2026-01-01T10:01:00Z',last_failure:before,events:[after,before]}));
  await settle();
  assert.match(w.document.querySelector('.fs-failure').textContent,/Позже сервер восстановил поток EWS/);
  assert.match(w.document.querySelector('.fs-event').textContent,/Поток восстановлен · Новая почта/);
});
