const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');
const source = fs.readFileSync(path.join(__dirname,'../src/design-pack.js'),'utf8');
const settle = () => new Promise(resolve=>setImmediate(resolve));

async function setup(t,oauth={}) {
 const dom=new JSDOM('<body></body>',{runScripts:'outside-only'});
 const w=dom.window;
 t.after(()=>dom.window.close());
 w.state={me:{id:'local'}};
 w.mailImageText=ru=>ru;
 w.t=k=>k;
 w.refreshCalendar=async()=>{};
 w.HTMLDialogElement.prototype.showModal=function(){this.open=true};
 w.HTMLDialogElement.prototype.close=function(){this.open=false;this.dispatchEvent(new w.Event('close'))};
 const calls=[];
 let calendars=[];
 w.api=async(path,opts)=>{
  opts._guard();
  const data=opts.body?JSON.parse(opts.body):null;
  const method=opts.method||'GET';
  calls.push({path,method,data,headers:opts.headers});
  if(path.endsWith('/oauth/start'))return {flow:'once',url:'https://login.example.test/auth'};
  if(path.endsWith('/oauth/status'))return {ready:true};
  if(path.includes('action=access')){calendars[0].writable=data.writable;return}

  if(path.endsWith('action=discover'))return {calendars:[{id:'work&42',name:'<b>Work</b>'}]};
  if(method==='DELETE')calendars=[];
  if(method==='POST' && data)calendars=[{kind:data.kind,id:'example',display_name:data.display_name,updated_at:new Date().toISOString()}];
  return {calendars,oauth};
 };
 w.eval(source.slice(source.indexOf('async function openCalendarSubscriptions()')));
 await w.openCalendarSubscriptions();
 const find=selector=>w.document.querySelector(selector);
 const form=find('form');
 const click=label=>[...w.document.querySelectorAll('button')].find(b=>b.textContent===label).click();
 const change=(field,value)=>{form.elements[field].value=value;form.elements[field].dispatchEvent(new w.Event('change'))};
 return {w,form,fields:form.elements,calls,click,find,change};
}

test('discovery, connect, update and disconnect only after confirmation',async t=>{
 const {fields,form,calls,click,find}=await setup(t);
 fields.username.value='alice';fields.password.value='local-test';
 fields.url.value='https://exchange.example.org/';
 fields.auth.value='ntlm';
 click('Найти календари');await settle();
 assert.equal(fields.collection.value,'work&42');
 assert.equal(find('option b'),null);
 fields.display_name.value='Офис';
 form.requestSubmit();await settle();
 assert.equal(calls[2].data.collection,'work&42');
 assert.equal(calls[2].data.auth,'ntlm');
 assert.equal(fields.password.value,'');
 assert.equal(find('.connection-row strong').textContent,'Офис');
 click('Обновить');await settle();
 assert.match(calls[4].path,/action=refresh&id=example/);
 click('Отключить');click('Отмена');
 assert.equal(calls.some(c=>c.method==='DELETE'),false);
 click('Отключить');click('Отключить');await settle();
 assert.equal(find('.connection-row'),null);
 assert.equal(calls.filter(c=>c.method==='DELETE').length,1);
});

test('changing source or account discards stale choices and prevents submitting to a different account',async t=>{
 const {w,fields,form,calls,change,click,find}=await setup(t);
 fields.password.value='local-test';
 change('kind','caldav');
 assert.equal(fields.password.value,'');
 fields.url.value='https://calendar.example.org/dav/';
 click('Найти календари');await settle();
 assert.equal(fields.collection.value,'work&42');
 fields.url.dispatchEvent(new w.Event('input'));
 assert.equal(fields.collection.value,'');
 fields.display_name.value='Local';
 w.state.me.id='another';
 form.requestSubmit();await settle();
 assert.equal(calls.length,2);
 assert.equal(find('[role=status]').textContent,'session_expired');
});

test('Graph uses the registered OAuth provider and exposes no password fields',async t=>{
 const {w,fields,form,calls,change,click,find}=await setup(t,{Office:'graph'});
 let location='',closed=false;
 w.open=()=>({location:{replace:u=>location=u},close:()=>{closed=true}});
 w.setTimeout=fn=>setImmediate(fn);
 change('kind','graph');
 for(const el of [fields.url,fields.username,fields.password]){
  assert.equal(el.required,false);
  assert.equal(el.parentElement.hidden,true);
 }
 assert.equal(fields.writable.checked,false);
 click('Войти через OAuth 2.0');await settle();await settle();
 assert.equal(location,'https://login.example.test/auth');
 assert.equal(closed,true);
 assert.equal(fields.collection.value,'work&42');
 fields.display_name.value='Office';
 form.requestSubmit();await settle();
 assert.deepEqual(calls[4].data,{kind:'graph',auth:'oauth2',provider:'Office',flow:'once',collection:'work&42',display_name:'Office',writable:false});
 click('Разрешить изменения');await settle();
 assert.match(calls[6].path,/action=access&id=example/);
 assert.equal(calls[6].data.writable,true);
 assert.match(find('.connection-row').textContent,/Двусторонняя/);
});

test('one remote occurrence carries its opaque version and edits cannot cross accounts',async t=>{
 const {w,find,calls}=await setup(t);
 const calendar={id:'external-test',kind:'exchange',external:true,display_name:'Test',writable:true};
 w.calState={calendars:[calendar]};
 const event={id:'instance',calendar_id:calendar.id,etag:'"opaque"',summary:'Тема',all_day:true,remote_occurrence:true,start:'2026-12-25T00:00:00Z',end:'2026-12-26T00:00:00Z'};
 w.openRemoteCalendarEvent(calendar,event);
 const form=find('dialog:last-child form');
 assert.equal(form.elements.start.value,'2026-12-25');
 form.elements.summary.value='Новое';
 form.requestSubmit();await settle();
 assert.equal(calls[1].method,'PUT');
 assert.equal(calls[1].path,'/api/v1/calendar/subscriptions/external-test/events/instance');
 assert.equal(calls[1].headers['If-Match'],'"opaque"');
 assert.equal(calls[1].data.start,'2026-12-25T00:00:00.000Z');
 assert.equal(calls[1].data.summary,'Новое');
 assert.ok(!('description' in calls[1].data));
 w.state.me.id='different';
 await assert.rejects(w.writeRemoteEvent(calendar,event,null,'local'),/session_expired/);
 assert.equal(calls.length,2);
});
