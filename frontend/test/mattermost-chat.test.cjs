const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');
const root = path.join(__dirname,'../..');
const tick = () => new Promise(resolve => setImmediate(resolve));
async function settle() {for(let i=0;i<12;i++) await tick();}
function fixture(t) {
 const dom = new JSDOM(fs.readFileSync(path.join(root,'internal/frontend/dist/index.html'),'utf8'),{url:'https://chat.example.test/',runScripts:'outside-only',pretendToBeVisual:true});
 const w=dom.window, requests=[], sockets=[], timers=[];
 w.HTMLDialogElement.prototype.showModal=function(){this.open=true;};
 w.HTMLDialogElement.prototype.close=function(){if(this.open){this.open=false;this.dispatchEvent(new w.Event('close'));}};
 w.document.hasFocus=()=>true;
 w.document.getElementById('app-chat').classList.remove('hidden');
 const me={id:'alice-id',username:'alice',nickname:'Alice',email:'alice@example.test'}, bob={id:'bob-id',username:'bob',nickname:'Боб'};
 const channel={id:'town-id',type:'O',name:'town-square',display_name:'Town Square',total_msg_count:1,last_post_at:100};
 const direct={id:'direct-id',type:'D',name:'alice-id__bob-id',display_name:'',total_msg_count:0,last_post_at:0};
 const history=[{id:'first-post',user_id:bob.id,channel_id:channel.id,message:'<img src=x onerror=alert(1)>',root_id:'',create_at:100}];
 const model={me,bob,direct,channels:[channel,direct],history,failSend:false,deferHistory:null};
 class Socket {
  static OPEN=1;
  constructor(url){this.url=String(url);this.readyState=1;this.sent=[];sockets.push(this);}
  send(data){this.sent.push(JSON.parse(data));}
  close(){this.readyState=3;this.onclose?.();}
  async emit(message){await this.onmessage?.({data:JSON.stringify(message)});}
 }
 Object.assign(w,{$:id=>w.document.getElementById(id),state:{email:'alice@example.test',tokens:{access_token:'secret-session-token'}},lang:'ru',WebSocket:Socket,isMobilePane:()=>false,setMobilePane:()=>{},setMsg:(node,text)=>{if(node)node.textContent=text;}});
 // The SIP action uses the same shared icon and translation helpers as the
 // assembled application. Load the real icon functions without mounting the shell.
 w.t=key=>key==='sip_phone'?'Телефон':key;
 const design=fs.readFileSync(path.join(root,'frontend/src/design-pack.js'),'utf8');
 w.eval(design.match(/^function designIcon\(name\) \{[\s\S]*?^\}/m)[0]);
 const workspace=fs.readFileSync(path.join(root,'frontend/src/personal-space.js'),'utf8');
 w.eval(workspace.slice(0,workspace.indexOf('(() => {')));
 w.setInterval=()=>1;w.clearInterval=()=>{};w.setTimeout=(callback,delay)=>{timers.push({callback,delay});return timers.length;};w.clearTimeout=()=>{};
 w.api=async function(route,options={}) {
  options._guard?.();requests.push({route,options});
  let result;
  if(route==='/api/v4/users/me')result=me;
  else if(route==='/api/v4/users/me/teams')result=[{id:'team-id'}];
  else if(route.endsWith('/channels/members'))result=model.channels.map(c=>({channel_id:c.id,msg_count:0}));
  else if(route==='/api/v4/users/me/teams/team-id/channels')result=model.channels;
  else if(route==='/api/v4/users/ids')result=[me,bob].filter(u=>JSON.parse(options.body).includes(u.id));
  else if(route==='/api/v4/users/search')result=[me,bob];
  else if(route.startsWith('/api/v4/users/email/'))result=model.lookup ? await model.lookup(route) : bob;
  else if(route==='/api/v4/channels/direct'){
   result=model.direct;
   if(!model.channels.some(c=>c.id===result.id))model.channels.push(result);
  }
  else if(route.startsWith('/api/v4/channels/')&&route.includes('/posts?')){
   if(model.deferHistory)result=await model.deferHistory;
   else {const url=new URL(route,w.location.href);const p=Number(url.searchParams.get('page'));const since=Number(url.searchParams.get('since')||0);const list=model.history.filter(post=>post.channel_id===url.pathname.split('/')[4]&&post.create_at>since).sort((a,b)=>b.create_at-a.create_at).slice(p*80,(p+1)*80);result={order:list.map(p=>p.id),posts:Object.fromEntries(list.map(p=>[p.id,p]))};}
  }
  else if(route==='/api/v4/channels/members/me/view')result={status:'OK'};
  else if(/^\/api\/v4\/posts\/[^/]+\/actions\/[^/]+$/.test(route))result={status:'OK'};
  else if(route==='/api/v4/posts'){
   if(model.failSend){model.failSend=false;throw Error('network failed');}
   const payload=JSON.parse(options.body);result={...payload,id:'sent-post',user_id:me.id,create_at:200};model.history.push(result);
  } else throw Error('Unexpected request '+route);
  options._guard?.();return structuredClone(result);
 };
 w.eval(fs.readFileSync(require.resolve('markdown-it/browser'),'utf8'));
 w.eval(fs.readFileSync(path.join(root,'frontend/src/chat-markdown.js'),'utf8'));
 w.eval(fs.readFileSync(path.join(root,'frontend/src/mattermost-chat.js'),'utf8')+'\nwindow.chat=mmChat;');
 w.showApp=name=>{if(name==='chat')void w.chat.refresh();};
 t.after(()=>{w.chat.stop();w.close();});
 return {w,model,requests,sockets,timers,el:id=>w.document.getElementById('mm-chat-'+id)};
}
async function selectTown(f){await f.w.chat.refresh();[...f.el('channels').querySelectorAll('button')].find(b=>b.textContent.includes('Town Square')).click();await settle();}
function follow(f,hash) {
 const w=f.w;
 w.history.replaceState(w.history.state,'',w.location.pathname+w.location.search+hash);
 w.dispatchEvent(new w.HashChangeEvent('hashchange'));
}

test('Outlook link waits for login, preserves PWA route, opens only the exact DM and keeps a repeated draft private',async t=>{
 const f=fixture(t),w=f.w,opened=[];
 f.model.channels.pop();
 w.history.replaceState({view:'mobile'},'','/mobile/?lang=ru');
 w.state.tokens=null;
 const hash='#chat?peer=bob%26co.%2Btest%25%40example.test&account=ALICE%40example.test';
 follow(f,hash);
 assert.equal(w.location.hash,hash);
 assert.equal(f.requests.length,0);
 const source=fs.readFileSync(path.join(root,'frontend/src/app.js'),'utf8');
 w.mmChat=w.chat;
 w.eval(source.slice(source.indexOf('function enterAccount('),source.indexOf('function openAndroidModule(')));
 w.mobileWorkspace=w.persistentPWA=true;
 w.notifyState={seen:new Set()};
 w.mmProfileSessions={reset(){}};
 w.show=w.applyLang=w.startNotifyLive=w.openAndroidModule=()=>{};
 let finish;
 w.loadMe=()=>new Promise(resolve=>{finish=resolve;});
 const show=w.showApp;w.showApp=name=>{opened.push(name);show(name);};
 w.enterAccount({access_token:'before-refresh'},f.model.me.email);
 assert.equal(f.requests.length,0);
 assert.equal(w.location.hash,'');
 w.state.tokens={access_token:'refreshed'};
 w.state.me=f.model.me;
 finish();await settle();
 assert.deepEqual(opened,['workspace','chat']);
 assert.equal(w.location.href,'https://chat.example.test/mobile/?lang=ru');
 assert.equal(w.history.state.view,'mobile');
 assert.ok(f.requests.some(r=>r.route==='/api/v4/users/email/bob%26co.%2Btest%25%40example.test'));
 assert.equal(f.el('title').textContent,'Боб');
 assert.equal(f.el('thread').classList.contains('hidden'),false);
 f.el('body').value='Do not send this';
 follow(f,hash);await settle();
 assert.equal(f.el('body').value,'Do not send this');
 const created=f.requests.filter(r=>r.route==='/api/v4/channels/direct');
 assert.equal(created.length,1);
 assert.deepEqual(JSON.parse(created[0].options.body),['alice-id','bob-id']);
 assert.ok(!f.requests.some(r=>r.route==='/api/v4/posts'));
});

test('a contact link pending profile verification belongs to that login only',async t=>{
 const f=fixture(t),w=f.w;
 w.state.login=Symbol();
 follow(f,'#chat?peer=bob%40example.test&account=alice%40example.test');
 assert.equal(w.location.hash,'');
 assert.equal(f.requests.length,0);
 w.chat.stop();
 w.state.login=Symbol();
 w.state.email='another@example.test';
 w.state.me={email:w.state.email};
 w.chat.openLink();await settle();
 assert.equal(f.requests.length,0);
 // A conflicting identity from the chat API must also block the lookup.
 follow(f,'#chat?peer=bob%40example.test&account=another%40example.test');await settle();
 assert.match(f.el('error').textContent,/Outlook/);
 assert.ok(!f.requests.some(r=>r.route.includes('/users/email/')||r.route.endsWith('/direct')));
});

test('chat hash ignores unrelated fragments and rejects malformed, ambiguous or mismatched identities before lookup',async t=>{
 const f=fixture(t);f.w.state.me=f.model.me;
 await selectTown(f);
 follow(f,'#android=module=mail');
 assert.equal(f.w.location.hash,'#android=module=mail');
 assert.equal(f.el('title').textContent,'Town Square');
 const invalid=['peer=','peer=foo','peer=a..b@example.test','peer=a@b..test','peer=a@-example.test','peer=x%2540example.test',
  'peer=x%0A@example.test','peer=x@example.test%2Fposts','peer=bob@example.test&body=send','peer=a@example.test&peer=b@example.test'];
 for(const params of [...invalid.map(query=>query+'&account=alice@example.test'),'peer=bob@example.test','account=alice@example.test',
  'peer=bob@example.test&account=','peer=bob@example.test&account=alice@example.test&account=alice@example.test']){
  follow(f,'#chat?'+params);await settle();
  assert.equal(f.w.location.hash,'');
  assert.match(f.el('error').textContent,/Некорректная/,params);
  assert.equal(f.el('thread').classList.contains('hidden'),true);
 }
 follow(f,'#chat?peer=bob@example.test&account=other@example.test');await settle();
 assert.match(f.el('error').textContent,/Outlook/);
 assert.ok(!f.requests.some(r=>r.route.includes('/users/email/')||r.route.endsWith('/direct')));
});

test('GAL links bind both identities before opening or creating a conversation',async t=>{
 const f=fixture(t),owner='a'.repeat(26),peer='b'.repeat(26),replacement='c'.repeat(26);
 f.model.me.id=owner;
 f.w.state.me=f.model.me;
 f.model.bob.id=peer;
 f.model.direct.name=owner+'__'+peer;
 f.model.channels.pop();
 const link='#chat?peer=bob%40EXAMPLE.test&account=alice%40example.test&peer_id='+peer+'&account_id='+owner;
 follow(f,link.replace(owner,replacement));await settle();
 assert.match(f.el('error').textContent,/устарела/);
 assert.ok(!f.requests.some(r=>r.route.includes('/users/email/')));
 follow(f,link.replace(peer,replacement));await settle();
 assert.match(f.el('error').textContent,/устарела/);
 assert.ok(!f.requests.some(r=>r.route.endsWith('/direct')||r.route.includes('/posts?')));
 follow(f,link);await settle();
 assert.equal(f.el('title').textContent,'Боб');
 assert.equal(f.el('thread').classList.contains('hidden'),false);
 assert.equal(f.requests.filter(r=>r.route.endsWith('/direct')).length,1);
 // The email address has been reassigned, but the original DM still exists.
 f.model.lookup=()=>({id:replacement});
 const previous=f.requests.length;
 follow(f,link);await settle();
 assert.match(f.el('error').textContent,/устарела/);
 assert.equal(f.el('thread').classList.contains('hidden'),true);
 assert.ok(!f.requests.slice(previous).some(r=>r.route.endsWith('/direct')||r.route.includes('/posts?')));
});

test('external links require matching domains and either two valid GAL IDs or none',async t=>{
 const f=fixture(t),owner='a'.repeat(26),peer='b'.repeat(26);
 f.w.state.me=f.model.me;
 const link='#chat?peer=bob@example.test&account=alice@example.test';
 const ids='&peer_id='+peer+'&account_id='+owner;
 const otherDomain=link.replace('bob@example.test','bob@other.example.test');
 for(const invalid of [otherDomain,otherDomain+ids,link+'&peer_id='+peer,link+'&account_id='+owner,
  link+ids+'&peer_id='+peer,link+ids+'&account_id='+owner,link+ids.replace(owner,''),link+ids.replace(peer,''),
  link+ids.replace(owner,owner.slice(1)),link+ids.replace(peer,peer+'a'),link+ids.replace(peer,'0'.repeat(26)),
  link+ids.replace(owner,'A'.repeat(26))]){
  follow(f,invalid);await settle();
  assert.match(f.el('error').textContent,/Некорректная/,invalid);
  assert.equal(f.w.location.hash,'');
 }
 assert.ok(!f.requests.some(r=>r.route.includes('/users/email/')||r.route.endsWith('/direct')));
});

test('trusted in-app navigation still opens a peer without a URL account parameter',async t=>{
 const f=fixture(t);
 await f.w.chat.openPeer('bob@example.test');
 assert.equal(f.el('title').textContent,'Боб');
 assert.ok(f.requests.some(r=>r.route==='/api/v4/users/email/bob%40example.test'));
 assert.ok(!f.requests.some(r=>r.route==='/api/v4/posts'));
});

test('contact links never fall back to another channel when the peer is absent or the DM is inconsistent',async t=>{
 const f=fixture(t);f.w.state.me=f.model.me;
 await selectTown(f);
 f.model.lookup=()=>{throw Object.assign(Error('unknown'),{status:404});};
 follow(f,'#chat?peer=unknown%40example.test&account=alice%40example.test');await settle();
 assert.match(f.el('error').textContent,/Контакт недоступен/);
 assert.equal(f.el('title').textContent,'');
 assert.equal(f.el('posts').textContent,'');
 assert.equal(f.el('thread').classList.contains('hidden'),true);
 assert.ok(!f.requests.some(r=>r.route.endsWith('/direct')));
 f.model.lookup=null;
 follow(f,'#chat?peer=bob%40example.test&account=alice%40example.test');await settle();
 assert.equal(f.el('title').textContent,'Боб');
 f.model.lookup=()=>({id:'other-id'});
 follow(f,'#chat?peer=other@example.test&account=alice@example.test');await settle();
 assert.equal(f.el('thread').classList.contains('hidden'),true);
 assert.match(f.el('error').textContent,/Диалог недоступен/);
});

test('late lookup for a previous link, manual selection or another login cannot create or select a direct channel',async t=>{
 const f=fixture(t);f.w.state.me=f.model.me;
 await selectTown(f);
 let resolve;
 f.model.lookup=route=>route.includes('slow')?new Promise(done=>{resolve=done;}):f.model.bob;
 for(const next of ['link','manual','logout']){
  follow(f,'#chat?peer=slow@example.test&account=alice@example.test');await settle();
  if(next==='link')follow(f,'#chat?peer=bob@example.test&account=alice@example.test');
  else if(next==='manual')await selectTown(f);
  else {f.w.chat.stop();f.w.state.email='another@example.test';}
  await settle();
  resolve({id:'slow-id'});await settle();
  assert.equal(f.el('title').textContent,{link:'Боб',manual:'Town Square',logout:''}[next]);
  assert.equal(f.el('error').textContent,'');
 }
 assert.ok(!f.requests.some(r=>r.route.endsWith('/direct')||r.route==='/api/v4/posts'));
});

test('shared chat uses v4 history, readable directory and safe text rendering',async t=>{
 const f=fixture(t);await selectTown(f);
 assert.equal(f.el('posts').querySelectorAll('article').length,1);
 assert.equal(f.el('posts').querySelector('img'),null);
 assert.match(f.el('posts').textContent,/<img src=x/);
 assert.match(f.el('channels').textContent,/Боб/);
 assert.ok(f.requests.every(r=>r.route.startsWith('/api/v4/')));
 assert.equal(f.sockets.length,1);assert.ok(!f.sockets[0].url.includes('secret-session-token'));
 f.sockets[0].onopen();assert.equal(f.sockets[0].sent[0].action,'authentication_challenge');
 assert.equal(f.sockets[0].sent[0].data.token,'secret-session-token');
});

test('send retry keeps idempotency key and WebSocket duplicate is displayed once',async t=>{
 const f=fixture(t);await selectTown(f);f.model.failSend=true;
 f.el('body').value='Привет с Mac';
 const submit=()=>f.el('send').dispatchEvent(new f.w.Event('submit',{cancelable:true}));
 submit();await settle();assert.equal(f.el('body').value,'Привет с Mac');
 submit();await settle();assert.equal(f.el('body').value,'');
 const calls=f.requests.filter(r=>r.route==='/api/v4/posts').map(r=>JSON.parse(r.options.body));
 assert.equal(calls.length,2);assert.equal(calls[0].pending_post_id,calls[1].pending_post_id);
 await f.sockets[0].emit({event:'posted',data:{post:JSON.stringify(f.model.history.find(p=>p.id==='sent-post'))}});
 assert.equal(f.el('posts').querySelectorAll('[data-post-id="sent-post"]').length,1);
});

test('reconnect recovers more than one page of missed messages',async t=>{
 const f=fixture(t);await selectTown(f);
 for(let i=0;i<180;i++)f.model.history.push({id:'missed-'+i,channel_id:'town-id',user_id:'bob-id',message:'Recovered '+i,root_id:'',create_at:101+i});
 f.sockets[0].close();const reconnect=f.timers.find(timer=>timer.delay===2000);assert.ok(reconnect);await reconnect.callback();
 assert.equal(f.sockets.length,2);await f.sockets[1].emit({event:'hello',data:{}});
 assert.equal(f.el('posts').querySelectorAll('article').length,181);
 assert.ok(f.requests.filter(r=>r.route.includes('since=99')).length>=3);
});

test('logout discards an in-flight history response and all chat data',async t=>{
 const f=fixture(t);await f.w.chat.refresh();let resolve;
 f.model.deferHistory=new Promise(r=>resolve=r);
 [...f.el('channels').querySelectorAll('button')].find(b=>b.textContent.includes('Town Square')).click();await tick();
 f.w.chat.stop();f.w.state.email='another@example.test';
 resolve({order:['private'],posts:{private:{id:'private',channel_id:'town-id',user_id:'bob-id',message:'Must not appear',create_at:500}}});await settle();
 assert.equal(f.el('posts').textContent,'');assert.equal(f.el('channels').textContent,'');
 assert.equal(f.el('thread').classList.contains('hidden'),true);
});


test('bot buttons use stored post action route and render labels as text',async t=>{
 const f=fixture(t);f.model.bob.is_bot=true;
 f.model.history[0].props={attachments:[{actions:[{id:'help',name:'<img src=x onerror=alert(1)>',type:'button',integration:{url:'https://untrusted.example/steal'}}]}]};
 await selectTown(f);
 const action=[...f.el('posts').querySelectorAll('button')].find(b=>b.textContent.includes('<img'));
 assert.ok(action);assert.equal(action.querySelector('img'),null);action.click();await settle();
 assert.ok(f.requests.some(r=>r.route.includes('/actions/help')&&r.options.method==='POST'));
 assert.ok(!f.requests.some(r=>r.route.includes('untrusted.example')));
});

test('bot Markdown displays in the shared chat without changing ordinary posts',async t=>{
 const f=fixture(t);
 f.model.bob.is_bot=true;
 f.model.history[0].message='**Дайджест**\n\n- Первый пункт';
 f.model.history.push({id:'plain',user_id:f.model.me.id,channel_id:'town-id',message:'**Текст**',root_id:'',create_at:101});
 await selectTown(f);
 assert.equal(f.el('posts').querySelector('.chat-markdown strong').textContent,'Дайджест');
 assert.equal(f.el('posts').querySelector('.chat-markdown li').textContent,'Первый пункт');
 assert.equal(f.el('posts').querySelector('[data-post-id="plain"] p').textContent,'**Текст**');
});

test('PWA shows Mattermost channels, direct messages and total unread even when filtered',async t=>{
 const f=fixture(t), w=f.w, doc=w.document;
 doc.querySelector('.app-main').classList.add('workspace-main');
 const header=doc.createElement('header');header.className='workspace-header';
 doc.getElementById('view-account').prepend(header);
 w.mailImageText=ru=>ru;
 w.eval(fs.readFileSync(path.join(root,'frontend/src/mobile/workspace.js'),'utf8'));
 doc.dispatchEvent(new w.CustomEvent('tayga:workspace-section',{detail:'chat'}));
 const menu=doc.querySelector('.workspace-menu');
 const badge=doc.querySelector('[data-workspace-app="chat"] .workspace-badge');
 menu.click();
 assert.match(doc.querySelector('.workspace-drawer-content').textContent,/Нет доступных чатов/);
 doc.querySelector('.workspace-drawer-header button').click();
 f.model.channels[1].total_msg_count=3;
 await w.chat.refresh();
 assert.equal(badge.textContent,'4');
 menu.click();
 const choices=[...doc.querySelectorAll('.workspace-drawer-content .workspace-peer')];
 assert.deepEqual(choices.map(button=>button.textContent),['# Town Square · 1','Боб · 3']);
 f.el('filter').value='Town';
 f.el('filter').dispatchEvent(new w.Event('input'));
 assert.equal(f.el('channels').querySelectorAll('button').length,1);
 assert.equal(badge.textContent,'4');
 choices[0].click();await settle();
 assert.equal(badge.textContent,'3');
 w.chat.stop();
 assert.equal(badge.hidden,true);
});

test('saved messages remain available as a Mattermost self-DM',async t=>{
 const f=fixture(t);
 f.model.channels.push({id:'saved',name:'alice-id__alice-id',type:'D',total_msg_count:1,last_post_at:120});
 f.model.history.push({id:'saved-note',channel_id:'saved',user_id:'alice-id',message:'Личная заметка',root_id:'',create_at:120});
 await f.w.chat.refresh();
 const saved=[...f.el('channels').querySelectorAll('button')].find(button=>button.textContent.includes('Избранное'));
 assert.ok(saved);
 saved.click();await settle();
 assert.match(f.el('posts').textContent,/Личная заметка/);
 assert.ok(f.requests.every(request=>request.route.startsWith('/api/v4/')));
});

test('unread-only list composes with search, keeps a total and opens the correct direct thread',async t=>{
 const f=fixture(t), doc=f.w.document;
 f.model.direct.total_msg_count=2;
 f.model.channels[0].total_msg_count=0;
 await f.w.chat.refresh();
 const scope=doc.querySelectorAll('.mm-scope button');
 scope[1].click();
 assert.equal(scope[1].getAttribute('aria-pressed'),'true');
 assert.equal(f.el('channels').querySelectorAll('button').length,1);
 assert.match(f.el('channels').textContent,/Боб/);
 f.el('filter').value='town';
 f.el('filter').dispatchEvent(new f.w.Event('input'));
 assert.equal(f.el('channels').querySelectorAll('button').length,0);
 scope[0].click();
 assert.equal(f.el('channels').querySelectorAll('button').length,1);
 f.el('filter').value='';
 f.el('filter').dispatchEvent(new f.w.Event('input'));
 scope[1].click();
 f.el('channels').querySelector('button').click();
 await settle();
 assert.equal(f.el('title').textContent,'Боб');
 assert.ok(f.el('symbol').querySelector('.mm-avatar'));
 assert.equal(f.el('channels').querySelectorAll('button').length,0);
 f.w.dispatchEvent(new f.w.Event('tms-products-session-ended'));
 assert.equal(scope[0].getAttribute('aria-pressed'),'true');
});

test('message timestamps are grouped by day and retain full date details',async t=>{
 const f=fixture(t);
 f.model.history.push({...f.model.history[0],id:'second',create_at:150});
 await selectTown(f);
 assert.equal(f.el('posts').querySelectorAll('.mm-day').length,1);
 const clock=f.el('posts').querySelector('time');
 assert.match(clock.textContent,/^\d\d:\d\d$/);
 assert.match(clock.title,/1970|1969/);
});

test('chat welcome shortcuts reuse the existing direct message and channel actions', async t=>{
  const f=fixture(t);
  const calls=[];
  for(const id of ['new','browse']) {
    f.el(id).addEventListener('click',e=>{ e.stopImmediatePropagation(); calls.push(id); },true);
  }
  for(const button of f.el('empty').querySelectorAll('button'))button.click();
  assert.deepEqual(calls,['new','browse']);
  await selectTown(f);
  assert.ok(f.el('empty').classList.contains('hidden'));
});
