const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');
const source = fs.readFileSync(path.join(__dirname,'../src/design-pack.js'),'utf8');
const settle = () => new Promise(resolve=>setImmediate(resolve));

async function setup(t) {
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
  calls.push({path,method,data});
  if(path.endsWith('action=discover'))return {calendars:[{id:'work&42',name:'<b>Work</b>'}]};
  if(method==='DELETE')calendars=[];
  if(method==='POST' && data)calendars=[{kind:data.kind,id:'example',display_name:data.display_name,updated_at:new Date().toISOString()}];
  return {calendars};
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
