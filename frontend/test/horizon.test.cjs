const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

const source = name => fs.readFileSync(path.join(__dirname, '../src', name), 'utf8');
const settle = () => new Promise(resolve => setImmediate(resolve));
function fixture(t, mobileWorkspace = false) {
  const {window:w} = new JSDOM(`<header><div id="header-branding"></div>
    <input id="workspace-search"><button id="btn-notify-perm"></button></header>
    <button id="workspace-admin-entry"></button><input id="mail-search"><section id="app-home"></section>`,
    {url:'https://mail.example.test/', runScripts:'outside-only',pretendToBeVisual:true});
  t.after(() => w.close());
  const calls = [], opened = [];
  const data = {
    '/api/v1/mail/mailboxes':{mailboxes:[{id:'m 1',name:'INBOX',unread:2}]},
    '/api/v1/mail/mailboxes/m%201/messages':{messages:[{id:'letter',from:'Alice',subject:'<b>Subject</b>',flags:'\\Flagged'}]},
    '/api/v1/tasks':{tasks:[{id:'todo',title:'Review'},{id:'read',title:'Shared',can_update:false}]},
    '/api/v1/calendar/calendars':{calendars:[{id:'a'},{id:'b'}]},
    '/api/v1/calendar/subscriptions':{calendars:[]},
    '/api/v1/calendar/calendars/a/events':{events:[{id:'event',calendar_id:'a',summary:'Meeting',start:new Date().toISOString()}]},
  };
  Object.assign(w,{
    $:id=>w.document.getElementById(id),mobileWorkspace,videoGuestPage:false,lang:'ru',
    state:{login:Symbol(),me:{display_name:'Роман Тест',is_admin:false}},mailState:{searchQ:'last'},calState:{},
    workspaceWords:ru=>ru,workspaceIcon:()=>'<svg></svg>',t:key=>key,calendarVisibilityKey:()=> 'hidden',
    accountInitials:name=>name[0],calendarEventLabel:e=>e.summary,showMailReader:()=>{},
    showApp:name=>{opened.push(name);w.TaygaHorizon.navigate(name);},
    api:async (url,options={})=>{
      calls.push({url,options});
      const result=data[url.split('?')[0]];
      if (typeof result === 'function') return result(options);
      return result || {};
    },
  });
  w.localStorage.setItem('hidden','["b"]');
  const app = source('app.js');
  const slice = (from,to)=>app.slice(app.indexOf(from),app.indexOf(to,app.indexOf(from)));
  w.eval(slice('function escapeHtml(', '\n}')+'}\n'+slice('function mailFromDisplay(', 'function mailDateShort(')+
    slice('function calDayKey(', 'function fmtCalEventWhen(')+slice('function setTaskCompleted(', 'async function refreshTasks(')+source('horizon.js'));
  return {w,calls,opened,data,root:w.$('app-home')};
}

test('Horizon opens real mail, hides admin actions, and only requests visible calendars', async t=>{
  const {w,calls,root,opened} = fixture(t);
  w.TaygaHorizon.navigate('home');
  await settle();
  assert.match(w.$('horizon-title').textContent,/Роман/);
  assert.equal(w.document.querySelector('[data-dawn-link="monitor"]').hidden,true);
  assert.equal(root.querySelector('.h-content b').textContent,'<b>Subject</b>');
  assert.equal(root.querySelectorAll('.h-event').length,1);
  assert.equal(root.querySelector('.h-flag').getAttribute('aria-pressed'),'true');
  assert.ok(calls.some(c=>c.url.includes('a/events?expand=true')));
  assert.ok(!calls.some(c=>c.url.includes('/b/events')));
  root.querySelector('.h-open').click();
  assert.deepEqual(opened,['mail']);
  assert.equal(w.mailState.mailboxID,'m 1');
  assert.equal(w.mailState.messageID,'letter');
  assert.equal(w.mailState.searchQ,'');
  assert.equal(root.textContent,'');
  w.$('header-branding').click();
  await settle();
  root.querySelector('.h-event').click();
  assert.equal(opened.at(-1),'calendar');
  assert.equal(w.TaygaHorizon.takeEvent(),'event');
  assert.equal(w.TaygaHorizon.takeEvent(),undefined);
});

test('one failed source does not remove other cards, task errors roll back, read-only tasks stay protected',async t=>{
  const {w,calls,root,data} = fixture(t);
  data['/api/v1/mail/mailboxes']=()=>{throw Error('offline');};
  w.TaygaHorizon.navigate('home');
  await settle();
  assert.ok(w.$('h-mail').querySelector('button.h-status'));
  const [toggle,shared]=root.querySelectorAll('.h-task input');
  assert.equal(shared.disabled,true);
  toggle.click();await settle();
  const request = calls.find(c=>c.options.method==='PUT');
  assert.equal(request.url,'/api/v1/tasks/todo');
  assert.equal(JSON.parse(request.options.body).status,'Completed');
  assert.equal(toggle.checked,true);
  data['/api/v1/tasks/todo']=()=>{throw Error('offline');};
  toggle.click();await settle();
  assert.equal(toggle.checked,true);
  assert.ok(w.$('h-tasks').querySelector('.h-status'));
});

test('sign-out cancels reads, forgets the greeting and ignores a late result',async t=>{
  const {w,root,data,calls}=fixture(t);
  const late=Promise.withResolvers();
  data['/api/v1/tasks']=()=>late.promise;
  w.TaygaHorizon.navigate('home');
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  w.state.login=Symbol();
  late.resolve({tasks:[{id:'old',title:'Old account'}]});
  await settle();
  assert.ok(calls.every(c=>c.options.signal.aborted));
  assert.equal(root.textContent,'');
});

test('mobile Today shares the cards without desktop navigation and clears data on lock', async t => {
  const {w, root, data} = fixture(t, true);
  data['/api/v1/mail/mailboxes/m%201/messages'].messages = Array.from({length: 6}, (_, i) =>
    ({id:String(i), subject:'Message '+i, from:'Alice'}));
  w.TaygaHorizon.navigate('home');
  await settle();
  assert.equal(w.document.querySelector('.dawn-links'), null);
  assert.equal(root.querySelectorAll('.h-letter').length, 3);
  assert.equal(root.querySelectorAll('.h-event').length, 1);
  assert.equal(root.querySelectorAll('.h-task').length, 2);
  w.document.dispatchEvent(new w.CustomEvent('tayga:workspace-session', {detail:false}));
  assert.equal(root.textContent, '');
});
