const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

const read = file => fs.readFileSync(path.join(__dirname, file), 'utf8');
const markup = read('../../internal/frontend/dist/index.html');
const source = read('../src/sip-phone.js');
const settle = () => new Promise(resolve => setImmediate(resolve));
const line = {available:true, extension:'111'};
const connected = {...line, web_registered:true, session:'fixture'};

function phone(t, answer) {
  const {window:w} = new JSDOM(markup, {url:'https://mail.example.test',runScripts:'outside-only',pretendToBeVisual:true});
  t.after(() => w.close());
  const $ = id => w.document.getElementById(id);
  const dialog = $('sip-phone-dialog');
  dialog.showModal = () => {dialog.open=true;};
  dialog.close = () => {dialog.open=false;};
  const calls = [];
  let microphone = 0;
  Object.defineProperty(w.navigator,'mediaDevices',{value:{getUserMedia(){microphone++;}}});
  Object.assign(w, {
    $, t:key=>key, setMsg:()=>{}, RTCPeerConnection:class {},isMobilePane:()=>false,mobileWorkspace:false,
    state:{me:{sip_web_enabled:true},login:Symbol()},fetch:async()=>({ok:true}),
    api:async (url,options={})=>{
      if(url!=='/api/v1/sip/web')return {};
      const action=options.body ? JSON.parse(options.body).action : options.headers ? 'poll' : 'status';
      calls.push(action);
      return answer(action,options);
    },
  });
  w.eval(source);
  w.state.tokens={access_token:'test'};
  return {w,$,calls,dialog,mode:()=>$('sip-phone-open').dataset.line,microphone:()=>microphone};
}

test('click during idle check registers once and a late status cannot turn it off',async t=>{
  let finish;
  const {w,$,mode,calls,microphone}=phone(t,a=>a==='status'?new Promise(r=>{finish=r}):connected);
  const checking=w.TaygaPhone.check();
  $('sip-phone-power').click();
  $('sip-phone-power').click();
  assert.equal(mode(),'waiting');
  await settle();
  finish(line);
  await checking;
  assert.equal(mode(),'on');
  assert.deepEqual(calls,['status','start','poll']);
  assert.equal(microphone(),0);
  assert.equal($('sip-phone-status').textContent,'sip_ready');
});

test('registration in another tab can expire before the next status refresh',async t=>{
  const {w,$,mode}=phone(t,a=>a==='status'?{...line,web_registered:true}:connected);
  await w.TaygaPhone.check();
  assert.equal(mode(),'other');
  w.TaygaPhone.open();
  $('sip-phone-power').click();
  await settle();
  assert.equal(mode(),'on');
  assert.equal($('sip-phone-power').getAttribute('aria-checked'),'true');
});

test('start failure, incomplete response, active peer and retry are distinct',async t=>{
  let starts=0;
  const {w,$,mode,dialog}=phone(t,a=>{
    if(a==='status')return line;
    if(a==='start'){
      starts++;
      if(starts===1)throw Object.assign(Error(),{status:503});
      if(starts===2)return line;
      if(starts===3)throw Object.assign(Error(),{status:409});
    }
    return connected;
  });
  await w.TaygaPhone.check();
  w.TaygaPhone.open();
  for(const expected of ['error','error','other','on']){
    $('sip-phone-power').click();
    await settle();
    assert.equal(mode(),expected);
    assert.ok(dialog.open);
    assert.equal($('sip-phone-power').disabled,false);
  }
  assert.equal(starts,4);
});

test('a late successful start after logout does not register the next account',async t=>{
  let finish;
  const {w,$,calls,mode}=phone(t,a=>a==='start'?new Promise(r=>{finish=r}):line);
  await w.TaygaPhone.check();
  $('sip-phone-open').click();
  $('sip-phone-power').click();
  await w.TaygaPhone.disconnect();
  w.state.login=Symbol();
  finish(connected);
  await settle();
  assert.equal(mode(),'unknown');
  assert.deepEqual(calls,['status','start']);
});

test('registration timeout leaves the dialog open for a retry',async t=>{
  let timeout, starts=0;
  const {w,$,mode,dialog}=phone(t,(action,options)=>{
    if(action==='status')return line;
    if(action==='start' && ++starts===1){
      return new Promise((resolve,reject)=>{
        options.signal.addEventListener('abort',()=>reject(options.signal.reason),{once:true});
      });
    }
    return connected;
  });
  const schedule=w.setTimeout.bind(w);
  w.setTimeout=(fn,ms,...args)=>{
    if(ms===12000){ timeout=fn; return 0; }
    return schedule(fn,ms,...args);
  };
  await w.TaygaPhone.check();
  $('sip-phone-open').click();
  $('sip-phone-power').click();
  assert.equal(mode(),'waiting');
  timeout();
  await settle();
  assert.equal(mode(),'error');
  assert.ok(dialog.open);
  assert.equal($('sip-phone-status').textContent,'sip_web_retry');
  $('sip-phone-power').click();
  await settle();
  assert.equal(mode(),'on');
});

test('expired session shows an actionable message without closing the phone',async t=>{
  let poll, expired=false;
  const {w,$,mode,dialog}=phone(t,action=>{
    if(action==='status')return line;
    if(action==='poll' && expired)throw Object.assign(Error(),{status:404});
    return connected;
  });
  const schedule=w.setTimeout.bind(w);
  w.setTimeout=(fn,ms,...args)=>{
    if(ms===1000){ poll=fn; return 0; }
    return schedule(fn,ms,...args);
  };
  await w.TaygaPhone.check();
  $('sip-phone-open').click();
  $('sip-phone-power').click();
  await settle();
  assert.equal(mode(),'on');
  expired=true;
  await poll();
  await settle();
  assert.equal(mode(),'error');
  assert.ok(dialog.open);
  assert.equal($('sip-phone-status').textContent,'sip_web_lost');
  assert.equal($('sip-phone-power').hidden,false);
});

test('only the switch changes power, including after closing and reopening the dialer',async t=>{
  let finish;
  const {w,$,calls,mode,dialog}=phone(t,a=>{
    if(a==='status')return line;
    if(a==='stop')return new Promise(resolve=>{finish=resolve;});
    return connected;
  });
  const switchPhone=$('sip-phone-power');
  const reopen=()=>{
    $('sip-phone-close').click();
    assert.equal(dialog.open,false);
    $('sip-phone-open').click();
    assert.ok(dialog.open);
  };
  await w.TaygaPhone.check();
  $('sip-phone-open').click();
  reopen();
  assert.equal(mode(),'off');
  assert.equal(switchPhone.getAttribute('aria-checked'),'false');
  assert.deepEqual(calls,['status']);
  switchPhone.click();
  await settle();
  reopen();
  assert.equal(mode(),'on');
  assert.equal($('sip-phone-close').textContent,'sip_minimize');
  assert.equal(switchPhone.getAttribute('aria-checked'),'true');
  assert.deepEqual(calls,['status','start','poll']);
  switchPhone.click();
  switchPhone.click();
  assert.equal(mode(),'waiting');
  assert.ok(switchPhone.disabled);
  finish(line);
  await settle();
  assert.ok(dialog.open);
  reopen();
  assert.equal(mode(),'off');
  assert.equal(switchPhone.getAttribute('aria-checked'),'false');
  assert.deepEqual(calls,['status','start','poll','stop','status']);
});

test('failed stop does not display a false off status',async t=>{
  const {w,$,mode}=phone(t,a=>{
    if(a==='status')return line;
    if(a==='stop')throw Object.assign(Error(),{status:503});
    return connected;
  });
  await w.TaygaPhone.check();
  $('sip-phone-open').click();
  $('sip-phone-power').click();
  await settle();
  $('sip-phone-power').click();
  await settle();
  assert.equal(mode(),'on');
  assert.equal($('sip-phone-power').getAttribute('aria-checked'),'true');
  assert.equal($('sip-phone-status').textContent,'sip_stop_failed');
});
