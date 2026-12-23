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
    <button id="sip-phone-open" class="hidden"><span class="nav-ico"></span></button>
    <button id="sidebar-collapse"></button><button id="workspace-admin-entry"></button><input id="mail-search"><section id="app-home"></section>`,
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
    state:{login:Symbol(),email:'a@example.test',me:{display_name:'Роман Тест',is_admin:false}},mailState:{searchQ:'last'},calState:{},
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
  w.$('h-show-completed').click();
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

test('completed tasks are hidden by default, toggled locally and remembered per account',async t=>{
  const {w,root,data,calls}=fixture(t);
  data['/api/v1/tasks']={tasks:[{id:'one',title:'Closed',completed:true},{id:'two',title:'Open'}]};
  const home = async () => { w.TaygaHorizon.navigate('home'); await settle(); };
  const filter = () => w.$('h-show-completed');
  const titles = () => [...root.querySelectorAll('.h-task span')].map(e=>e.textContent);
  await home();
  assert.equal(filter().checked,false);
  assert.deepEqual(titles(),['Open']);
  filter().click();
  assert.deepEqual(titles(),['Open','Closed']);
  assert.equal(calls.filter(c=>c.url==='/api/v1/tasks').length,1);
  await home();
  assert.equal(filter().checked,true);
  filter().click();
  root.querySelector('.h-task input').click();
  await settle();
  assert.deepEqual(titles(),[]);
  assert.match(w.$('h-tasks').textContent,/Нет открытых задач/);
  filter().click();
  assert.equal(titles().length,2);
  w.state.email='b@example.test';
  await home();
  assert.equal(filter().checked,false);
  assert.deepEqual(titles(),[]);
});

test('open tasks beyond the first twelve completed entries remain visible', async t=>{
  const {w,root,data}=fixture(t);
  data['/api/v1/tasks']={tasks:[...Array.from({length:15},(_,i)=>({id:String(i),title:'Done',completed:true})),{id:'a',title:'Pending'}]};
  w.TaygaHorizon.navigate('home');
  await settle();
  assert.equal(root.querySelectorAll('.h-task').length,1);
  assert.match(w.$('h-tasks').textContent,/Pending/);
  assert.equal(w.$('h-tasks-title').querySelector('small').textContent,'1');
});

test('phone entry separates browser state from a registered SIP phone in every layout',async t=>{
  const {w}=fixture(t);
  const phone=w.$('sip-phone-open');
  const buttons=[phone,w.document.querySelector('.dawn-call'),w.document.querySelector('.dawn-phone')];
  assert.ok(buttons.slice(1).every(b=>b.hidden));
  for (const [mode,desk,label] of [['off',true,'Веб Выкл.'],['on',true,'Веб Вкл.'],['on',false,'Вкл.'],['unknown',false,'?']]) {
    phone.classList.remove('hidden');
    phone.dataset.line=mode;
    phone.dataset.desk=String(desk);
    phone.title='Phone · 111';
    await settle();
    for(const button of buttons){
      assert.equal(button.hidden,false);
      assert.equal(button.querySelector('.phone-state').textContent,label);
      assert.equal(button.querySelector('i,.nav-ico').dataset.desk,String(desk));
    }
  }
});

test('overview shortcuts create a task and an event without switching apps', async t=>{
  const {w,data,opened}=fixture(t);
  const requests=[];
  w.editTask=()=>requests.push('task');
  w.startNewCalEvent=()=>requests.push(w.calState.calendarID);
  data['/api/v1/calendar/calendars']={calendars:[{id:'a',writable:false},{id:'b',writable:true}],default_calendar_id:'b'};
  w.TaygaHorizon.navigate('home');
  await settle();
  w.$('h-add').click();
  w.$('h-add-event').click();
  await settle();
  assert.deepEqual(requests,['task','b']);
  assert.deepEqual(opened,[]);
  data['/api/v1/calendar/calendars']={calendars:[{id:'a',writable:false}]};
  w.$('h-add-event').click();
  await settle();
  assert.equal(w.document.querySelector('.h-create-error').textContent,'cal_readonly');
  assert.equal(w.$('h-add-event').disabled,false);
  assert.equal(requests.length,2);
});

test('header and side phone buttons only open the dialer', async t=>{
  const {w}=fixture(t);
  const opens=[];
  w.setNavOpen=()=>{};
  w.TaygaPhone={open:(...args)=>opens.push(args)};
  w.$('sip-phone-open').classList.remove('hidden');
  await settle();
  for(const selector of ['.dawn-call','.dawn-phone'])w.document.querySelector(selector).click();
  assert.deepEqual(opens,[[],[]]);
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
