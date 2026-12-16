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
  const me = {email:'me@example.test', is_admin:true};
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
    if(url==='/api/v1/directory')return {domain:{name:'example.test'},groups:[],users:[me],editable:true};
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
