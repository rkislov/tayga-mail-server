const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

const read = file => fs.readFileSync(path.resolve(__dirname, '../src', file), 'utf8');
const app = read('app.js');
const enter = app.slice(app.indexOf('function enterAccount('), app.indexOf('function openAndroidModule('));
const restore = app.slice(app.indexOf('(async function restoreSession()'), app.indexOf('const calendarPropertiesDialog='));
const settle = () => new Promise(resolve => setImmediate(resolve));

function fixture(t) {
  const {window:w} = new JSDOM('<div id="acct-email"></div><button id="btn-org-structure"></button>', {
    url:'https://mail.example.test/mobile/?lang=ru', runScripts:'outside-only'
  });
  t.after(() => w.close());
  const f = {w, reads:[], books:[{id:'gal'}]};
  const me = {id:'self',email:'me@example.test',enabled:true,is_admin:true,features:{mattermost:true}};
  f.users=[me];
  w.$ = id => w.document.getElementById(id);
  w.HTMLDialogElement.prototype.showModal = function(){this.open=true;};
  w.HTMLDialogElement.prototype.close = function(){this.open=false;this.dispatchEvent(new w.Event('close'));};
  w.lang='en';
  w.t = k => k;
  w.mailImageText = (_,en) => en;
  w.mobileWorkspace=w.videoGuestPage=w.persistentPWA=false;
  w.mmChat = {stop(){}, openLink(){}};
  w.mmProfileSessions={reset(){}};
  w.show=w.showApp=w.applyLang=w.startNotifyLive=w.openAndroidModule=()=>{};
  w.state={};
  w.loadMe=async()=>{w.state.me=me;};
  w.api=async (url,opts={})=>{
    f.reads.push([url,opts.method||'GET']);
    if(url==='/api/v1/me')return me;
    if(url==='/api/v1/contacts/books')return {books:await f.books};
    if(url==='/api/v1/directory'||url==='/api/v1/admin/directory?domain_id=example'){
      return {domain:{name:'example.test'},groups:[],users:[...f.users],editable:true};
    }
    throw Error('Unexpected request');
  };
  w.eval(enter+read('directory.js'));
  f.login=()=>w.enterAccount({access_token:'test'},me.email);
  f.dialog=()=>w.document.querySelector('dialog.org-dialog[open]');
  f.follow=hash=>{
    w.history.replaceState({key:'kept'},'', '/mobile/?lang=ru'+hash);
    w.dispatchEvent(new w.HashChangeEvent('hashchange'));
  };
  return f;
}

const reads=[['/api/v1/contacts/books','GET'],['/api/v1/directory','GET']];

test('the organization link waits for ordinary login, opens the user view once and preserves the PWA route',async t=>{
  const f=fixture(t),w=f.w;
  f.follow('#organization');
  await w.eval(restore);
  assert.equal(w.location.hash,'#organization');
  assert.deepEqual(f.reads,[]);
  f.login();
  await settle();
  assert.equal(w.location.href,'https://mail.example.test/mobile/?lang=ru');
  assert.equal(w.history.state.key,'kept');
  assert.deepEqual(f.reads,reads);
  assert.match(f.dialog().textContent,/me@example.test/);
  assert.equal(f.dialog().querySelectorAll('.org-toolbar:first-of-type button').length,1);
  f.dialog().close();
  await w.eval(restore);
  await settle();
  assert.equal(f.dialog(),null);
  assert.deepEqual(f.reads,[...reads,['/api/v1/me','GET']]);
});

test('a saved session or in-page hash change opens only the public directory even for an administrator',async t=>{
  const f=fixture(t),w=f.w;
  w.localStorage.setItem('tayga.tokens',JSON.stringify({access_token:'saved'}));
  w.history.replaceState(null,'','/?domain_id=other#organization');
  await w.eval(restore);
  await settle();
  assert.deepEqual(f.reads,[['/api/v1/me','GET'],...reads]);
  assert.ok(f.dialog());
  f.follow('#organization');
  await settle();
  assert.equal(w.document.querySelectorAll('dialog[open]').length,1);
  f.dialog().close();
  f.follow('#organization');
  await settle();
  assert.ok(f.dialog());
  assert.deepEqual(f.reads,[['/api/v1/me','GET'],...reads,...reads]);
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  assert.equal(f.dialog(),null);
});

test('a malformed link, absent GAL or a session switch cannot open the directory',async t=>{
  const f=fixture(t),w=f.w;
  f.login();
  await settle();
  for(const hash of ['#organization?domain_id=other','#organization/admin','#organization&sync=1','#other']){
    f.follow(hash);
    await settle();
    assert.equal(w.location.hash,hash);
  }
  assert.deepEqual(f.reads,[]);
  f.books=[{id:'personal'}];
  f.follow('#organization');
  await settle();
  assert.equal(f.dialog(),null);
  assert.equal(w.location.hash,'');
  let finish;
  f.books=new Promise(resolve=>{finish=resolve;});
  f.follow('#organization');
  w.state.login=Symbol();
  finish([{id:'gal'}]);
  await settle();
  assert.equal(f.dialog(),null);
  assert.deepEqual(f.reads,[reads[0],reads[0]]);
});

async function chatDirectory(t) {
  const f=fixture(t),w=f.w;
  f.users.push(
    {id:'alice',email:'alice@example.test',name:'Алиса',enabled:true,chat_available:true},
    {id:'off',email:'off@example.test',enabled:false,chat_available:true},
    {id:'restricted',email:'restricted@example.test',enabled:true,chat_available:false},
    {id:'unknown',email:'unknown@example.test',enabled:true},
    {id:'alias',email:'ME@example.test',enabled:true,chat_available:true},
    {id:'outsider',email:'other@outside.test',enabled:true,chat_available:true}
  );
  f.users[0].chat_available=true;
  f.actions=[];
  w.openCompose=({to})=>f.actions.push(['mail',to]);
  w.mmChat.openPeer=(...args)=>f.actions.push(['peer',...args]);
  w.mailImageText=ru=>ru;
  f.login();
  await settle();
  w.showApp=name=>f.actions.push(['app',name]);
  f.follow('#organization');
  await settle();
  return f;
}

test('В чат opens only the selected colleague after an explicit click, without composing or sending',async t=>{
  const f=await chatDirectory(t),w=f.w;
  assert.deepEqual(f.actions,[]);
  const buttons=f.dialog().querySelectorAll('.org-person-row button');
  assert.equal(buttons.length,1);
  const [button]=buttons;
  assert.equal(button.type,'button');
  assert.equal(button.textContent,'В чат');
  assert.match(button.getAttribute('aria-label'),/Алиса/);
  for(const key of ['Enter',' ']){
    const event=new w.KeyboardEvent('keydown',{key,bubbles:true,cancelable:true});
    button.dispatchEvent(event);
    assert.equal(event.defaultPrevented,false);
  }
  assert.deepEqual(f.actions,[]);
  button.click();
  assert.equal(f.dialog(),null);
  assert.deepEqual(f.actions,[['app','chat'],['peer','alice@example.test','me@example.test']]);
  assert.deepEqual(f.reads,reads);
});

test('ordinary row clicks and keyboard activation still compose email',async t=>{
  const f=await chatDirectory(t),w=f.w;
  for(const key of [null,'Enter',' ']){
    const row=f.dialog().querySelector('.org-person-row button').closest('tr');
    if(key)row.dispatchEvent(new w.KeyboardEvent('keydown',{key,bubbles:true,cancelable:true}));
    else row.cells[1].click();
    assert.equal(f.dialog(),null);
    assert.deepEqual(f.actions.splice(0),[['mail','alice@example.test']]);
    await w.openOrganization();
  }
});

test('no chat from an admin dialog, disabled client or stale account',async t=>{
  const f=await chatDirectory(t),w=f.w;
  const chat=()=>f.dialog().querySelector('.org-person-row button');
  const stale=chat();
  w.state.login=Symbol();
  stale.click();
  assert.deepEqual(f.actions,[]);
  f.dialog().close();
  await w.openOrganization('example');
  assert.equal(chat(),null);
  f.dialog().close();
  w.state.me.features.mattermost=false;
  await w.openOrganization();
  assert.equal(chat(),null);
  f.dialog().close();
  delete w.state.me.features;
  await w.openOrganization();
  assert.ok(chat(),'explicit server permission also works without a local feature map');
  f.dialog().close();
  delete w.mmChat.openPeer;
  await w.openOrganization();
  assert.equal(chat(),null);
  assert.deepEqual(f.actions,[]);
  assert.ok(f.reads.every(([,method])=>method==='GET'));
});
