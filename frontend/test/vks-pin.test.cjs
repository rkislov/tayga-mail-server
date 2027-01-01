const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

const shell = fs.readFileSync(path.join(__dirname, '../../internal/frontend/dist/index.html'), 'utf8');
const code = fs.readFileSync(path.join(__dirname, '../src/vks.js'), 'utf8');
const tick = () => new Promise(resolve => setImmediate(resolve));
const meetings = '/api/v1/vks/meetings';
const room = 'tms-'+'a'.repeat(32);
const owner = {title:'Review', provider:'tayga_sfu', room, owner_id:'owner', guest_pin_available:true};
const invite = () => ({pin:'001234', url:'https://mail.example.test/meeting?room='+room+'#guest_pin='+'b'.repeat(43),
  expires_at:new Date(Date.now()+7200000).toISOString()});

async function setup(t, rooms=[owner], english=false) {
  const {window:w}=new JSDOM(shell,{url:'https://mail.example.test/', runScripts:'outside-only'});
  t.after(()=>w.close());
  const $=w.$=id=>w.document.getElementById(id);
  const list={provider:'tayga_sfu',guest_pin_available:true,guest_invitations:true,meetings:rooms};
  const model={requests:[],copies:[],prompts:[],confirm:false,link:invite()};
  w.state={me:{id:'owner',email:'me@example.test'}};
  w.mailImageText=(ru,en)=>english?en:ru;
  w.t=key=>key;
  w.setMsg=(el,msg)=>{el.textContent=msg;};
  w.directoryButton=(label,fn)=>{
    const b=w.document.createElement('button');
    b.type='button'; b.textContent=label; b.onclick=fn;
    return b;
  };
  w.confirm=msg=>{model.prompts.push(msg);return model.confirm;};
  w.navigator.clipboard={writeText:async text=>model.copies.push(text)};
  w.api=async (url,opts)=>{
    opts._guard?.();
    if(url===meetings && !opts.method)return list;
    model.requests.push({url,...opts});
    if(url===meetings){list.meetings=[owner];return owner;}
    if(url===meetings+'/'+room+'/guest-link'){
      if(model.respond)return model.respond();
      return opts.method==='DELETE'?{ok:true}:model.link;
    }
    throw new Error('Unexpected request');
  };
  w.eval(code);
  await w.refreshVKS();
  const panel=()=>$('vks-meetings').querySelector('.vks-pin-panel');
  const action=(index=0)=>panel().querySelectorAll('.communications-actions button')[index];
  const values=()=>Array.from(panel().querySelectorAll('input'),input=>input.value);
  const submit=()=>$('vks-create').dispatchEvent(new w.Event('submit',{cancelable:true}));
  return {w,$,model,list,panel,action,values,submit};
}

test('PIN control is limited to enabled native rooms of the organizer and never issues on expand', async t=>{
  const {w,$,list,model,panel}=await setup(t,[owner,{...owner,owner_id:'participant'},
    {...owner,guest_pin_available:false},{...owner,provider:'gomon'},{...owner,provider:'jitsi'}]);
  assert.deepEqual(Array.from($('vks-meetings').children,item=>!!item.querySelector('.vks-pin-panel')),
    [true,false,false,false,false]);
  panel().querySelector('summary').click();
  await tick();
  assert.equal(panel().querySelector('select').value,'direct');
  assert.match(panel().textContent,/войдут сразу/);
  assert.equal(model.requests.length,0);
  list.provider='jitsi';
  await w.refreshVKS();
  assert.equal(panel(),null);
  assert.ok($('vks-pin').disabled);
  list.provider='tayga_sfu';
  list.guest_pin_available=false;
  await w.refreshVKS();
  assert.ok($('vks-pin-field').classList.contains('hidden'));
});

test('separate clipboard actions preserve leading zeros, no secret survives a list refresh',async t=>{
  const {w,$,model,list,panel,action,values}=await setup(t);
  const {url,pin,expires_at}=model.link;
  panel().open=true;
  action().click();action().click();await tick();
  assert.deepEqual(model.requests.map(r=>[r.url,r.method,r.body,r.headers['X-Tayga-Guest-Expires'],r.cache]),
    [[meetings+'/'+room+'/guest-link','POST','{"admission":"direct"}','none','no-store']]);
  assert.deepEqual(values(),[url,pin]);
  assert.equal(panel().querySelector('time').dateTime,expires_at);
  assert.match(panel().textContent,/по отдельности/);
  const fields=Array.from(panel().querySelectorAll('input'));
  for(const copy of panel().querySelectorAll('.vks-pin-row button')){copy.click();await tick();}
  assert.deepEqual(model.copies,[url,pin]);
  assert.equal(w.location.href,'https://mail.example.test/');
  assert.equal(w.sessionStorage.length+w.localStorage.length,0);
  assert.equal($('vks-msg').textContent,'');
  list.meetings=[{...owner,guest_pin_expires_at:expires_at}];
  await w.refreshVKS();
  assert.deepEqual(values(),[]);
  assert.ok(fields.every(input=>!input.value));
  assert.equal(panel().querySelector('time').dateTime,expires_at);
  assert.equal(model.requests.length,1);
});

test('replacement and revocation require confirmation and the exact expiry shown',async t=>{
  const expires=new Date(Date.now()+60000).toISOString();
  const {model,panel,action,values}=await setup(t,[{...owner,guest_pin_expires_at:expires}],true);
  panel().open=true;
  action().click(); action(1).click();await tick();
  assert.equal(model.requests.length,0);
  assert.ok(model.prompts.every(text=>text.includes('disconnected')));
  model.confirm=true;
  action().click();await tick();
  assert.deepEqual(values(),[model.link.url,model.link.pin]);
  action(1).click();await tick();
  assert.deepEqual(model.requests.map(r=>[r.method,r.headers['X-Tayga-Guest-Expires']]),
    [['POST',expires],['DELETE',model.link.expires_at]]);
  assert.deepEqual(values(),[]);
  assert.equal(panel().querySelector('time'),null);
  assert.match(panel().textContent,/revoked/);
});

test('a concurrent change removes outdated values and does not retry the mutation',async t=>{
  const {model,panel,action,values}=await setup(t);
  panel().open=true;
  action().click();await tick();
  model.confirm=true;
  model.respond=()=>{throw Object.assign(Error(model.link.pin),{status:409});};
  action().click();await tick();
  assert.equal(model.requests.length,2);
  assert.deepEqual(values(),[]);
  assert.match(panel().textContent,/Ссылка изменилась/);
  assert.ok(!panel().textContent.includes(model.link.pin));
  action().click();await tick();
  assert.equal(model.requests.length,2);
});

test('expiry clears both fields even if the card is left open',async t=>{
  const {w,model,panel,action,values}=await setup(t);
  let expire;
  w.setTimeout=fn=>{expire=fn;return 1;};
  panel().open=true;
  action().click();await tick();
  assert.equal(values().length,2);
  w.Date.now=()=>Date.parse(model.link.expires_at);
  expire();
  assert.deepEqual(values(),[]);
  assert.equal(panel().querySelector('time'),null);
  assert.match(panel().textContent,/истёк/);
  assert.equal(model.requests.length,1);
});

test('closing a session cancels pending requests and account changes immediately wipe issued values',async t=>{
  const {w,model,panel,action}=await setup(t);
  let resolve;
  model.respond=()=>new Promise(done=>{resolve=done;});
  const previous=panel();
  action().click();
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  assert.ok(model.requests[0].signal.aborted);
  resolve(model.link);await tick();
  assert.equal(panel(),null);
  assert.equal(previous.querySelector('input'),null);
  model.respond=null;
  await w.refreshVKS();
  action().click();await tick();
  const pin=panel().querySelector('[aria-label="PIN"]');
  assert.equal(pin.value,model.link.pin);
  w.state.me={id:'other'};
  w.api=async()=>{throw Error('offline');};
  await w.refreshVKS();
  assert.equal(pin.value,'');
  assert.equal(panel(),null);
});

test('new meeting opts in to native PIN access, opens the card without auto-join and clears the choice',async t=>{
  const {w,$,model,list,panel,values,submit}=await setup(t,[]);
  list.gomon_available=list.gomon_default_for_web=true;
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  await w.refreshVKS();
  assert.ok($('vks-gomon').checked && !$('vks-pin').checked);
  $('vks-pin').click();
  assert.ok(!$('vks-gomon').checked);
  $('vks-gomon').click();
  assert.ok(!$('vks-pin').checked);
  $('vks-webinar').click();
  $('vks-pin').click();
  $('vks-title').value='Review';
  submit();submit();await tick();
  assert.deepEqual(model.requests.map(r=>r.url),[meetings,meetings+'/'+room+'/guest-link']);
  assert.deepEqual(JSON.parse(model.requests[0].body),{title:'Review',participants:[],webinar:true,invite_by_email:true});
  assert.ok(panel().open && !$('vks-pin').checked);
  assert.deepEqual(values(),[model.link.url,model.link.pin]);
});

test('a guest link failure after meeting creation can be retried without re-creating or joining a room',async t=>{
  const {w,$,model,panel,values,submit,action}=await setup(t,[]);
  w.history.replaceState(null,'','/?app=vks&room=previous');
  model.respond=()=>{throw Object.assign(Error(model.link.url),{status:503});};
  $('vks-title').value='Review';
  assert.ok($('vks-pin').checked);
  submit();await tick();
  assert.deepEqual(values(),[]);
  assert.match(panel().textContent,/Повторите попытку/);
  assert.ok(!panel().textContent.includes(model.link.url));
  model.respond=null;
  action().click();await tick();
  const path=meetings+'/'+room+'/guest-link';
  assert.deepEqual(model.requests.map(r=>r.url),[meetings,path,path]);
  assert.deepEqual(values(),[model.link.url,model.link.pin]);
});

test('native creation defaults to direct PIN and remembers approval only for the issued link',async t=>{
  const {w,$,model,list,panel,submit}=await setup(t,[]);
  assert.ok($('vks-pin').checked && !$('vks-pin-mode-field').hidden);
  assert.equal($('vks-pin-mode').value,'direct');
  $('vks-title').value='Review';
  $('vks-pin-mode').value='approval';
  submit();await tick();
  assert.equal(JSON.parse(model.requests[1].body).admission,'approval');
  assert.match(panel().textContent,/зал ожидания/);
  assert.equal($('vks-pin-mode').value,'direct');
  list.meetings=[{...owner,guest_pin_expires_at:model.link.expires_at}];
  await w.refreshVKS();
  assert.equal(panel().querySelector('select').value,'approval');
  assert.match(panel().querySelector('summary').textContent,/подтверждением/);
  list.meetings[0].guest_pin_direct=true;
  await w.refreshVKS();
  assert.equal(panel().querySelector('select').value,'direct');
  assert.equal(model.requests.length,2);
});
test('history holds older rooms and allows reopening without issuing a link',async t=>{
  const {w,$,model,panel}=await setup(t,[{...owner,created_at:'2020-01-02T18:00:00Z'}]);
  assert.ok(!panel() && $('vks-archive').hidden);
  $('vks-history').click();
  assert.ok($('vks-meetings').hidden && !$('vks-archive').hidden);
  $('vks-archive').querySelector('button').click();
  assert.ok(panel() && !$('vks-meetings').hidden);
  assert.equal(model.requests.length,0);
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  assert.equal($('vks-archive').childElementCount,0);
});

test('closing the email invitation does not replace the PIN link',async t=>{
  const expires=new Date(Date.now()+86400000).toISOString();
  const {panel,model}=await setup(t,[{...owner,guest_pin_expires_at:expires,guest_email_expires_at:expires}]);
  panel().open=true;
  const close=panel().querySelector('.vks-email-access button');
  close.click();await tick();
  assert.equal(model.requests.length,0);
  model.confirm=true;
  close.click();await tick();
  assert.equal(model.requests[0].method,'DELETE');
  assert.equal(model.requests[0].headers['X-Tayga-Guest-Type'],'email');
  assert.equal(model.requests[0].headers['X-Tayga-Guest-Expires'],expires);
  assert.equal(panel().querySelector('.vks-email-access'),null);
  assert.equal(panel().querySelector('time').dateTime,expires);
});
