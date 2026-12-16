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

const archive = {id:'folder/one',name:'Archive',role:'archive',total:22757,requested_at:entry.at};
const folders = [archive,{id:'two',name:'<img src=x>',role:'',total:0}];
const folderPath = '/api/v1/admin/users/target/flowsync/folders';
async function openRecovery(w) {
  await settle();
  const section = w.document.querySelector('.fs-recovery');
  const opened = new Promise(resolve=>section.addEventListener('toggle',resolve,{once:true}));
  section.open = true;
  await opened;
  await settle();
  return section;
}
function chooseFolder(w, section, id = archive.id) {
  const select = section.querySelector('select');
  select.value = id;
  select.dispatchEvent(new w.Event('change'));
  section.querySelector('button').click();
}

test('loads folders on demand and schedules one folder only after explicit review',async t=>{
  const calls=[];
  let finish;
  const w=fixture(t,async(path,opts)=>{
    calls.push({path,opts});
    opts._guard();
    if (opts.method==='POST') return new Promise(resolve=>{finish=resolve;});
    return path===folderPath?{folders}:data;
  });
  await settle();
  assert.equal(calls.length,1);
  const section=await openRecovery(w);
  assert.equal(calls[1].path,folderPath);
  assert.equal(calls[1].opts.cache,'no-store');
  assert.equal(section.querySelector('select').value,'');
  assert.ok(section.querySelector('button').disabled);
  chooseFolder(w,section,'two');
  assert.match(section.textContent,/<img src=x>/);
  assert.equal(section.querySelector('img'),null);
  assert.match(section.textContent,/Писем в папке · 0/);
  const cancelled=section.querySelector('.btn-spray');
  section.querySelector('.btn-secondary').click();
  cancelled.click();
  assert.equal(calls.length,2);
  assert.equal(section.querySelector('.btn-spray'),null);
  assert.equal(section.querySelector('select').value,'two');
  const select=section.querySelector('select');
  select.value=archive.id;
  select.dispatchEvent(new w.Event('change'));
  assert.match(section.textContent,/Последний запрос/);
  section.querySelector('button').click();
  assert.match(section.textContent,/demo@example\.test · Архив \(Archive\) · Писем в папке · 22\s757/);
  assert.match(section.textContent,/все EWS-клиенты/);
  assert.match(section.textContent,/Письма на сервере не изменятся/);
  const submit=section.querySelector('.btn-spray');
  w.document.querySelector('.fs-toolbar button').click();
  await settle();
  assert.equal(section.querySelector('.btn-spray'),submit);
  assert.equal(calls.length,3);
  assert.ok(calls.every(c=>!c.opts.method));
  submit.click();
  submit.click();
  assert.equal(calls.length,4);
  const post=calls[3];
  assert.equal(post.path,folderPath+'/folder%2Fone/recover');
  assert.deepEqual(JSON.parse(post.opts.body),{folder_id:archive.id});
  assert.equal(post.opts.method,'POST');
  assert.equal(post.opts.cache,'no-store');
  finish({status:'scheduled',requested_at:entry.at});
  await settle();
  assert.match(section.textContent,/Запрос принят · Архив/);
  assert.equal(section.querySelector('.btn-spray'),null);
});

test('failed loading can be retried and a conflict is reported without automatic resubmission',async t=>{
  let gets=0, posts=0;
  const w=fixture(t,async(path,opts)=>{
    if (path===folderPath) {
      if (++gets===1) throw Error('private');
      return {folders};
    }
    if (opts.method==='POST') {
      posts++;
      throw Object.assign(new Error('private'),{status:409});
    }
    return data;
  });
  const section=await openRecovery(w);
  assert.match(section.textContent,/Не удалось загрузить/);
  section.querySelector('button').click();
  await settle();
  chooseFolder(w,section);
  section.querySelector('.btn-spray').click();
  await settle();
  assert.equal(posts,1);
  assert.match(section.textContent,/уже запрошено/);
  assert.doesNotMatch(section.textContent,/private/);
  section.querySelector('button').click();
  await settle();
  assert.equal(gets,3);
  assert.equal(posts,1);
  assert.equal(section.querySelector('select').value,'');
});

test('recovery is unavailable with FlowSync disabled and rejects stale confirmation after a refresh',async t=>{
  let enabled=false, posts=0, options;
  const w=fixture(t,async(path,opts)=>{
    if (path===folderPath) {options=opts;return {folders};}
    if (opts.method==='POST') posts++;
    return {...data,enabled};
  });
  await settle();
  assert.equal(w.document.querySelector('.fs-recovery'),null);
  enabled=true;
  const refresh=w.document.querySelector('.fs-toolbar button');
  refresh.click();
  const section=await openRecovery(w);
  chooseFolder(w,section);
  const submit=section.querySelector('.btn-spray');
  enabled=false;
  refresh.click();
  await settle();
  assert.equal(section.isConnected,false);
  assert.throws(options._guard);
  submit.click();
  assert.equal(posts,0);
});

test('session change prevents a retry and discards late results for both recovery requests',async t=>{
  for (const stage of ['folders','schedule']) {
    let finish,request;
    const w=fixture(t,async(path,opts)=>{
      if (path===folderPath && stage==='schedule') return {folders};
      if (path===folderPath || opts.method==='POST') {
        request=opts;
        return new Promise(resolve=>{finish=resolve;});
      }
      return data;
    });
    const section=await openRecovery(w);
    if (stage==='schedule') {
      chooseFolder(w,section);
      section.querySelector('.btn-spray').click();
    }
    w.state.me.id='another';
    assert.throws(request._guard);
    finish(stage==='folders'?{folders}:{status:'scheduled',requested_at:entry.at});
    await settle();
    assert.doesNotMatch(section.textContent,/Запрос принят|Archive/);
    w.dispatchEvent(new w.Event('tms-products-session-ended'));
    assert.equal(request.signal.aborted,true);
    assert.equal(w.document.querySelector('dialog'),null);
  }
});

test('distinguishes a cancelled MAPI wait from a stale session and tracks EWS recovery pages',async t=>{
  const wait = {...entry,command:'NotificationWait',operation:'',folder:'',code:'mapi_status_10'};
  const page = {...entry,command:'SyncFolderItems',operation:'',folder:'archive',protocol:'ews',code:''};
  const w=fixture(t,async()=>({...data,last_failure:wait,events:[
    wait, {...wait,code:'',request_id:'closed',wait_disconnected:true},
    {...page,request_id:'page',folder_refresh:'page'}, {...page,request_id:'last',folder_refresh:'last'}
  ]}));
  await settle();
  const doc=w.document;
  assert.match(doc.querySelector('.fs-list').textContent,/Клиент закрыл сеанс · MAPI 10/);
  assert.match(doc.querySelector('.fs-list').textContent,/Восстановление папки/);
  assert.match(doc.querySelector('.fs-list').textContent,/Выдана последняя страница восстановления/);
  doc.querySelectorAll('input')[1].click();
  assert.equal(doc.querySelectorAll('.fs-event').length,1);
  assert.match(doc.querySelector('.fs-list').textContent,/mapi_status_10/);
});

test('shows whether an EWS client requested manifests, including empty responses',async t=>{
  const app = {...entry,command:'GetAppManifests',protocol:'ews',operation:'',folder:'',code:'',app_manifest_requested:true};
  const w=fixture(t,async()=>({...data,events:[
    {...app,request_id:'empty',app_manifest_count:0},
    {...app,request_id:'one',app_manifest_count:1},
    {...app,request_id:'skip',app_manifest_requested:false,app_manifest_count:0}
  ]}));
  await settle();
  const results=[...w.document.querySelectorAll('.fs-event')].map(e=>e.textContent);
  assert.match(results[0],/Выдано манифестов · 0/);
  assert.match(results[1],/Выдано манифестов · 1/);
  assert.match(results[2],/Клиент не запросил манифесты/);
});
