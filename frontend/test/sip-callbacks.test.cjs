const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

function load(name) {
  return fs.readFileSync(path.join(__dirname, '../src', name), 'utf8');
}
const source = load('admin-sip.js');
const directory = load('directory.js');

function fixture(t) {
  const dom = new JSDOM('', {runScripts:'outside-only'});
  const w = dom.window;
  t.after(() => dom.window.close());
  w.lang = 'ru';
  w.mailImageText = ru => ru;
  w.t = () => 'Очередь';
  w.setMsg = (el,msg) => {el.textContent = msg;};
  w.askConfirm = async () => true;
  const calls = [];
  const cb = {number:'101',extension:'710',queued_ms:Date.now(),attempts:1,max_attempts:3};
  const callbacks = [
    {...cb,id:'later',status:'waiting',reason:'busy',next_ms:Date.now()+60000},
    {...cb,id:'failed',status:'failed',reason:'no_answer'},
    {...cb,id:'done',status:'completed'},
    {...cb,id:'calling',status:'dialing'},
    {...cb,id:'refused',status:'failed',reason:'destination_rejected'},
    {...cb,id:'again',status:'failed',reissued:true},
  ];
  w.api = async (url,opt) => {
    if (opt.method === 'POST') {
      calls.push({url,body:JSON.parse(opt.body)});
      return {ok:true};
    }
    assert.equal(url,'/api/v1/sip/queues/callbacks?tenant_id=org%2Ftest');
    return {callbacks};
  };
  w.eval(directory.slice(directory.indexOf('function directoryButton('), directory.indexOf('function directoryDialog(')) +
    source.slice(source.indexOf('function sipCallbackOverview('),source.indexOf('const sipWrapupOutcomes')));
  const controller = new w.AbortController();
  const view = w.sipCallbackOverview({id:'org/test'},controller.signal);
  w.document.body.append(view.panel);
  view.panel.open = true;
  return {w,calls,view,controller};
}

test('Supervisor sees retry status and only eligible actions', async t => {
  const {w,calls,view} = fixture(t);
  await view.refresh();
  const rows = [...view.panel.querySelectorAll('article')];
  assert.equal(rows.length,6);
  assert.match(rows[0].textContent,/Занято/);
  assert.match(rows[0].textContent,/Попытки 1\/3/);
  assert.match(rows[0].textContent,/Повтор запланирован/);
  assert.deepEqual(rows.map(row=>row.querySelectorAll('button').length),[2,1,0,0,0,0]);
  for (const [label,id,action] of [['В очередь сейчас','later','now'],['Отменить','later','cancel'],['Перезвонить','failed','redial']]) {
    const button=[...view.panel.querySelectorAll('button')].find(b=>b.textContent===label);
    await Promise.all([button.onclick(),button.onclick()]);
    assert.deepEqual(calls.pop(),{url:'/api/v1/sip/queues/callbacks/action?tenant_id=org%2Ftest',body:{id,action}});
    assert.equal(calls.length,0);
  }
  w.askConfirm = async () => false;
  await view.panel.querySelector('button').onclick();
  assert.equal(calls.length,0);
});

test('Scheduled callback becomes ready without a new server revision', async t => {
  const {w,view} = fixture(t);
  await view.refresh();
  assert.match(view.panel.textContent,/В очередь сейчас/);
  w.Date.now = () => Date.now()+90000;
  await view.refresh();
  assert.match(view.panel.textContent,/Ожидает оператора/);
  assert.doesNotMatch(view.panel.textContent,/В очередь сейчас|Повтор запланирован/);
});

test('Supervisor sees conflicts and a closed panel sends no commands', async t => {
  const {w,view,controller} = fixture(t);
  await view.refresh();
  const send = w.api;
  let count=0;
  w.api = async (url,opt) => {
    if (opt.method === 'POST') {count++; throw {status:409};}
    return send(url,opt);
  };
  await view.panel.querySelector('button').onclick();
  assert.match(view.panel.querySelector('[role=status]').textContent,/Состояние изменилось/);
  controller.abort();
  await view.panel.querySelector('button').onclick();
  assert.equal(count,1);
});
