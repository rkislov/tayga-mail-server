const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

const shell = fs.readFileSync(path.join(__dirname, '../../internal/frontend/dist/index.html'), 'utf8');
const code = fs.readFileSync(path.join(__dirname, '../src/vks.js'), 'utf8');
const tick = () => new Promise(resolve => setImmediate(resolve));

async function setup(t, guests = true) {
  const {window:w} = new JSDOM(shell, {url:'https://mail.example.test/', runScripts:'outside-only'});
  t.after(() => w.close());
  const $ = w.$ = id => w.document.getElementById(id);
  const model = {posts:[], joined:[]};
  w.state = {me:{id:'u1', email:'me@example.test'}};
  w.mailImageText = ru => ru;
  w.t = key => key;
  w.setMsg = (el,msg) => { el.textContent = msg; };
  w.TaygaMeetings = {open: async room => model.joined.push(room)};
  w.composeContacts = async () => [
    {name:'Артём Иванов', email:'art@example.test'},
    {name:'Вера Иванова', email:'vera@example.test'},
    {name:'Alice Brown', email:'alice@studio.test'}
  ];
  w.api = async (url, opts) => {
    if(url.endsWith('/join/room')) return {provider:'tayga_sfu',room:'room'};
    assert.equal(url, '/api/v1/vks/meetings');
    if(opts.method !== 'POST') return {provider:'tayga_sfu',guest_invitations:guests,
      meetings:[], gomon_available:true, gomon_default_for_web:true};
    model.posts.push(JSON.parse(opts.body));
    if(model.error) throw Error(model.error);
    return {room:'room',guest_count:1};
  };
  w.eval(code);
  await w.refreshVKS();
  $('vks-title').value = 'Обсуждение';
  const field = $('vks-participants');
  const input = async text => {
    field.focus();
    field.value = text;
    field.dispatchEvent(new w.Event('input'));
    await tick();
  };
  const key = value => field.dispatchEvent(new w.KeyboardEvent('keydown',{key:value,cancelable:true}));
  const paste = text => {
    const event = new w.Event('paste',{cancelable:true});
    event.clipboardData = {getData:()=>text};
    field.dispatchEvent(event);
  };
  const chips = () => [...$('vks-chips').children].map(el => el.title);
  const submit = () => $('vks-create').dispatchEvent(new w.Event('submit',{cancelable:true}));
  return {w,$,field,model,input,key,paste,chips,submit};
}

test('meeting picker searches full names in either order and by email, with keyboard selection', async t=>{
  const {$,field,input,key,chips} = await setup(t);
  await input('ива');
  assert.equal($('vks-suggestions').children.length,2);
  key('ArrowDown'); key('ArrowDown');
  assert.equal(field.getAttribute('aria-activedescendant'),'vks-option-1');
  key('Enter');
  assert.deepEqual(chips(),['vera@example.test']);
  await input('иванов артем');
  key('Enter');
  assert.deepEqual(chips(),['vera@example.test','art@example.test']);
  await input('alice@');
  $('vks-suggestions').firstChild.click();
  const gomon = $('vks-gomon');
  assert.ok(gomon.disabled && !gomon.checked);
  assert.match($('vks-chips').textContent,/Гость/);
  $('vks-chips').lastChild.querySelector('button').click();
  assert.ok(!gomon.disabled && gomon.checked);
  key('Backspace');
  assert.deepEqual(chips(),['vera@example.test']);
});

test('bulk invite excludes organizer, folds duplicates and submits the final uncommitted address once', async t=>{
  const {w,$,model,input,paste,chips,submit} = await setup(t);
  paste('art@example.test; me@example.test, VIP@outside.test\nvip@outside.test');
  assert.deepEqual(chips(),['art@example.test','vip@outside.test']);
  await input('new@company.test');
  const down = new w.MouseEvent('mousedown',{cancelable:true});
  $('vks-create').querySelector('[type=submit]').dispatchEvent(down);
  assert.equal(down.defaultPrevented,true);
  submit(); submit(); await tick();
  assert.deepEqual(model.posts,[{title:'Обсуждение',participants:['art@example.test','vip@outside.test','new@company.test'],webinar:false,invite_by_email:true}]);
  assert.deepEqual(model.joined,['room']);
  assert.deepEqual(chips(),[]);
  assert.equal($('vks-title').value,'');
});

test('invalid input blocks submission and service failure preserves the draft',async t=>{
  const {$,model,input,key,chips,submit} = await setup(t);
  await input('someone@studio.test'); key('Enter');
  await input('wrong@'); submit(); await tick();
  assert.equal(model.posts.length,0);
  assert.equal($('vks-participants').getAttribute('aria-invalid'),'true');
  await input('');
  model.error='guest invitations unavailable';
  submit(); await tick();
  assert.match($('vks-msg').textContent,/приглашения/);
  assert.deepEqual(chips(),['someone@studio.test']);
  assert.equal($('vks-title').value,'Обсуждение');
});

test('guest feature is gated by server capability and cannot switch a webinar to Gomon',async t=>{
  const {$,input,key,chips,submit,model} = await setup(t,false);
  await input('person@other.test');
  key('Enter'); submit();
  assert.deepEqual(chips(),[]);
  assert.equal(model.posts.length,0);
  assert.match($('vks-people-status').textContent,/недоступен/);
  await input('art@example.test'); key('Enter');
  $('vks-webinar').click(); submit(); await tick();
  assert.ok(model.posts[0].webinar && !model.posts[0].gomon);
});

test('delayed directory result cannot cross account change',async t=>{
  const {w,$,input,key,chips} = await setup(t);
  let resolve;
  w.composeContacts=()=>new Promise(done=>{resolve=done;});
  await input('alice@studio.test'); key('Enter');
  await input('vera');
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  w.state.me = {id:'u2',email:'other@example.test'};
  await w.refreshVKS();
  resolve([{email:'vera@example.test',name:'Vera'}]); await tick();
  assert.deepEqual(chips(),[]);
  assert.equal($('vks-title').value,'');
  assert.equal($('vks-suggestions').children.length,0);
});
