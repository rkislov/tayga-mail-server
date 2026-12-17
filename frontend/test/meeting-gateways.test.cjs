// SPDX-License-Identifier: Apache-2.0
const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');
const tick = () => new Promise(resolve => setImmediate(resolve));
const source = fs.readFileSync(path.join(__dirname,'../src/meeting-gateways.js'),'utf8');
const room='tms-'+'a'.repeat(32);

function page(t) {
  const {window:w}=new JSDOM('<div id="sfu-gateways" hidden></div><div id="meeting-tools"></div>',
    {url:'https://mail.example.test/', runScripts:'outside-only'});
  t.after(()=>w.close());
  w.$=id=>w.document.getElementById(id);
  w.mailImageText=ru=>ru;
  w.state={me:{id:'u',is_global_admin:true}};
  w.setMsg=(el,msg)=>el.textContent=msg;
  w.eval(source);
  const buttons=()=>[...w.document.querySelectorAll('button')];
  const click=name=>buttons().find(b=>b.textContent===name).click();
  const field=name=>[...w.document.querySelectorAll('label')].find(l=>l.textContent.startsWith(name)).querySelector('input,select');
  return {w,click,field};
}
test('admin configures SIP PIN and one-time enrollment, drops secrets on logout',async t=>{
  const {w,click,field}=page(t);
  let request;
  w.api=async(path,opt)=>{
    assert.equal(path,'/api/v1/admin/vks/gateways');
    if(opt.method==='PUT'){request=JSON.parse(opt.body);return {key:'one-time-key'};}
    return {gateways:[]};
  };
  await w.TaygaGateways.refresh();
  click('Добавить шлюз');
  field('ID').value='pbx-1';
  field('Название').value='Транк';
  click('Добавить маршрут');
  field('Номер линии').value='7001';
  field('Код комнаты').value='https://mail.example.test/?app=vks&room='+room;
  field('Код комнаты').dispatchEvent(new w.Event('change'));
  field('Кому можно').value='123@pbx.test, 456@pbx.test';
  field('Только по PIN').click();
  field('PIN от').value='0540';
  click('Сохранить');
  assert.equal(request,undefined);
  field('Общий номер').value='7999';
  click('Сохранить');
  await tick();
  assert.equal(request.policy.entry,'7999');
  assert.deepEqual(request.policy.routes[0],{number:'7001',room,enabled:true,video:true,protected:true,pin:'0540',targets:['123@pbx.test','456@pbx.test']});
  assert.equal(field('Ключ агента').value,'one-time-key');
  assert.equal(field('Ключ агента').type,'password');
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  assert.equal(w.$('sfu-gateways').childElementCount,0);
});
test('global admin manages H.323 neighbors, ordinary users do not load policies',async t=>{
  const {w,field,click}=page(t);
  let hits=0,request;
  w.api=async(path,opt)=>{
    hits++;
    if(opt.method==='PUT'){request=JSON.parse(opt.body);return {};}
    return {gateways:[{policy:{id:'gk',name:'<b>test</b>',protocol:'h323',enabled:true,revision:7,routes:[],neighbors:[]},status:'ready'}]};
  };
  w.state.me.is_global_admin=false;
  await w.TaygaGateways.refresh();
  assert.equal(hits,0);
  w.state.me.is_global_admin=true;
  await w.TaygaGateways.refresh();
  assert.equal(w.document.querySelector('strong b'),null);
  click('Настроить');
  field('Включить GNU').click();
  click('Добавить соседний GateKeeper');
  field('ID GateKeeper').value='north';
  field('Частный IPv4').value='10.1.1.2';
  field('Исходящий').value='80';
  field('Входящий').value='70';
  click('Сохранить');
  await tick();
  assert.equal(request.policy.gatekeeper,true);
  assert.deepEqual(request.policy.neighbors,[{id:'north',host:'10.1.1.2',send:'80',accept:'70'}]);
  assert.equal(request.policy.revision,7);
});
test('organizer dials and stops an allowed destination, releases polling on leave',async t=>{
  const {w,click}=page(t);
  const actions=[];
  const base='/api/v1/vks/sfu/'+room+'/participants/session';
  w.api=async(path,opt)=>{
    assert.equal(path,base+'/dial');
    const req=JSON.parse(opt.body);
    actions.push(req);
    return {options:[{name:'PBX',gateway:'gw',number:'7002',online:true,targets:['303@pbx.test'],
      calls:actions.length>1?[{target:'303@pbx.test',id:'id1',state:'calling'}]:[]}]};
  };
  const dispose=w.TaygaGateways.dialer({account:'u',path:base,controller:new w.AbortController()});
  const panel=w.document.querySelector('details');
  panel.open=true;
  await new Promise(resolve=>w.setTimeout(resolve,12));
  click('Позвонить');await tick();
  assert.deepEqual(actions[1],{action:'dial',gateway:'gw',number:'7002',target:'303@pbx.test'});
  click('Завершить');await tick();
  assert.equal(actions[3].id,'id1');
  dispose();
  assert.equal(w.document.querySelector('details'),null);
});
test('H.323 terminal targets keep video enabled and omit SIP PIN',async t=>{
  const {w,click,field}=page(t);
  let request;
  w.api=async(path,opt)=>{
    if(opt.method==='PUT'){request=JSON.parse(opt.body);return {key:'test'};}
    return {gateways:[]};
  };
  await w.TaygaGateways.refresh();
  click('Добавить шлюз');
  field('ID').value='video';
  field('Название').value='H.323';
  field('Протокол').value='h323';
  field('Протокол').dispatchEvent(new w.Event('change'));
  click('Добавить маршрут');
  field('Номер линии').value='7001';
  field('Код комнаты').value=room;
  const targets=field('Терминалы H.323');
  targets.value='8201@10.1.1.20';
  targets.dispatchEvent(new w.Event('input'));
  assert.ok(field('Видео').disabled && field('Видео').checked);
  click('Сохранить');
  await tick();
  assert.equal(request.policy.protocol,'h323');
  assert.equal(request.policy.entry,'');
  assert.deepEqual(request.policy.routes[0],{number:'7001',room,enabled:true,video:true,protected:false,pin:'',targets:[targets.value]});
});
