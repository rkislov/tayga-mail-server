/* Authenticated TMS conferencing. Meeting links never contain JWTs. */
let vksMeetingAPI = null;
let vksEpoch = 0;
// Only preselect the provider for a fresh form. A background refresh must
// preserve the user's choice and never carry it across accounts.
let vksGomonChoice = null;
let vksScopes = [];
let vksScopeEpoch = 0;
function vksGuard(epoch, account) { return () => { if (epoch !== vksEpoch || state.me?.id !== account) throw new Error('Учётная запись изменилась'); }; }
async function refreshVKS() {
 const epoch=++vksEpoch, account=state.me?.id, guard=vksGuard(epoch,account);
 try {
  const out=await api('/api/v1/vks/meetings',{_guard:guard});
  const native=out.provider==='tayga_sfu';
  $('vks-webinar-field').classList.toggle('hidden',!native);
  if(!native) $('vks-webinar').checked=false;
  $('vks-gomon-field')?.classList.toggle('hidden',!out.gomon_available);
  const gomonLabel=$('vks-gomon-field')?.querySelector('span');
  const gomonCapacity=out.gomon_capacity===500?500:20;
  if(gomonLabel)gomonLabel.textContent=mailImageText(
    `Gomon · до ${gomonCapacity} участников, ${out.gomon_sso?'вход через Тайгу':'отдельный вход'}`,
    `Gomon · up to ${gomonCapacity} participants, ${out.gomon_sso?'sign in with Tayga':'separate sign-in'}`
  );
  const gomon=$('vks-gomon');
  if(!out.gomon_available || !native || vksGomonChoice?.account!==account) vksGomonChoice=null;
  if(gomon) gomon.checked=Boolean(native && out.gomon_available && !$('vks-webinar').checked &&
    (vksGomonChoice?.selected ?? out.gomon_default_for_web));
  vksPicker?.configure(account,out.guest_invitations===true);
  updateVKSSpeakers();
  $('vks-meetings').replaceChildren();
  for(const meeting of out.meetings||[]) {
   const item=document.createElement('article');item.className='vks-room-item';
   const title=document.createElement('strong');title.textContent=meeting.provider==='gomon'?'Gomon — '+meeting.title:meeting.title;
   const actions=document.createElement('div');actions.className='communications-actions';
   const join=directoryButton(mailImageText('Войти', 'Join'),()=>{
    if(meeting.provider==='gomon' && out.gomon_sso){
     const link=new URL('/',location.origin);
     link.search=new URLSearchParams({app:'vks',room:meeting.room,join:'1'}).toString();
     window.open(link.href,'_blank','noopener,noreferrer');
    }else joinVKS(meeting.room);
   },true);
   const share=directoryButton(mailImageText('Скопировать ссылку', 'Copy link'),async()=>{
    const link=new URL('/',location.origin);link.searchParams.set('app','vks');link.searchParams.set('room',meeting.room);
    try { await navigator.clipboard.writeText(link.href);setMsg($('vks-msg'),mailImageText('Ссылка скопирована','Link copied'),'ok'); }
    catch { setMsg($('vks-msg'),mailImageText('Не удалось скопировать ссылку','Could not copy the link'),'err'); }
   });
   actions.append(join,share);item.append(title,actions);
   if(native && meeting.provider!=='gomon' && account && meeting.owner_id === account) {
    const archive=window.TaygaMeetings?.archive(meeting.room,account);
    if(archive) item.append(archive);
   }
   $('vks-meetings').append(item);
  }
  if (!out.meetings?.length) {
   const empty=document.createElement('p');empty.className='meta';
   empty.textContent=mailImageText('Доступных встреч пока нет.','No meetings are available yet.');
   $('vks-meetings').append(empty);
  }
  setMsg($('vks-msg'),'');
 }catch(e){if(epoch===vksEpoch)setMsg($('vks-msg'),e.message,'err');}
 const room=new URL(location.href).searchParams.get('room');if(room&&epoch===vksEpoch) await joinVKS(room);
}
let vksAdminRequest = 0;
async function refreshVKSAdmin() {
 const request = ++vksAdminRequest;
 const account = state.me;
 $('sfu-node-overview').hidden = !account?.is_global_admin;
 window.TaygaGateways?.refresh();
 if (account?.is_global_admin) refreshSFUNodes();
 $('vks-scope').disabled = true;
 $('vks-policy-form').inert = true;
 if (!account?.is_admin) return;
 try {
  const {scopes} = await api('/api/v1/admin/mattermost/scopes');
  if (request !== vksAdminRequest || state.me?.id !== account.id) return;
  const select = $('vks-scope');
  const previous = select.value;
  vksScopes = scopes || [];
  select.replaceChildren(...vksScopes.map((scope, index) => new Option(scope.label, index)));
  if (previous !== '' && vksScopes[Number(previous)]) select.value = previous;
  select.disabled = vksScopes.length < 2;
  await loadVKSScope();
 } catch (error) {
  if (request === vksAdminRequest && state.me?.id === account.id) setMsg($('vks-policy-msg'), error.message, 'err');
 }
}
$('sfu-admin-bootstrap').addEventListener('click', () => openCommunicationBootstrap('meetings', $('vks-policy-msg')));

let sfuNodeRequest = 0;
async function refreshSFUNodes() {
 const request=++sfuNodeRequest, account=state.me?.id;
 const button=$('sfu-nodes-refresh'), host=$('sfu-node-list'), status=$('sfu-nodes-status');
 button.disabled=true;
 host.replaceChildren();
 setMsg(status,mailImageText('Проверка медиаузлов…','Checking media nodes…'));
 try {
  const {nodes}=await api('/api/v1/admin/vks/nodes');
  if (request!==sfuNodeRequest || state.me?.id!==account) return;
  for (const {url,health,configured_capacity:configured} of nodes) {
   const card=document.createElement('article');card.className='sfu-node';
   const head=document.createElement('header');head.className='communications-section-head';
   const title=document.createElement('strong');title.textContent=url;
   const ready=document.createElement('span');ready.className='badge';
   ready.textContent=health?.ready ? mailImageText('Готов','Ready') : mailImageText('Недоступен','Unavailable');
   head.append(title,ready);
   const metrics=document.createElement('dl');
   for (const [label,value] of [
    [mailImageText('Комнаты','Rooms'),health?.rooms],
    [mailImageText('Участники','Participants'),health?.peers],
    [mailImageText('Ёмкость','Capacity'),health?.capacity || configured],
    [mailImageText('Потери каскада','Cascade drops'),health?.cascade_packets_dropped],
   ]) {
    const item=document.createElement('div'), term=document.createElement('dt'), data=document.createElement('dd');
    term.textContent=label;data.textContent=value == null ? '—' : Number(value).toLocaleString(lang);
    item.append(term,data);metrics.append(item);
   }
   card.append(head,metrics);host.append(card);
  }
  setMsg(status,nodes.length?'':mailImageText('Медиаузлы не подключены.','No media nodes are connected.'));
 } catch (error) {
  if (request===sfuNodeRequest && state.me?.id===account) setMsg(status,error.message,'err');
 } finally { if(request===sfuNodeRequest) button.disabled=false; }
}
$('sfu-nodes-refresh').addEventListener('click',refreshSFUNodes);

let vksPolicyProvider = '';
function syncSfuPolicyFields() {
 const provider=$('vks-provider').value;
 $('vks-kontur-fields').hidden=(provider==='inherit'?vksPolicyProvider:provider)!=='kontur_talk';
 for(const kind of ['kontur','stun','turn']) {
  const field=kind==='kontur'?'vks-kontur-url':'vks-'+kind;
  $(field).disabled=$('vks-'+kind+'-inherit').checked;
 }
}

async function loadVKSScope(){
 const item=vksScopes[Number($('vks-scope').value)];if(!item)return;const epoch=++vksScopeEpoch,account=state.me?.id;
 const guard=()=>{if(epoch!==vksScopeEpoch||account!==state.me?.id)throw new Error('Область изменилась');};
 $('vks-policy-form').inert=true;
 try {
  const value=await api('/api/v1/admin/vks'+mmQuery(item.scope),{_guard:guard});
  const own=value.overrides||{},effective=value.effective;
  vksPolicyProvider=effective.provider;
  const jitsi=$('vks-provider').querySelector('[value="jitsi"]');
  jitsi.hidden=jitsi.disabled=!value.jitsi_configured;
  $('vks-enabled').value=mmBool(own.enabled);
  $('vks-provider').value=own.provider||'inherit';
  $('vks-kontur-inherit').checked=own.kontur_url===undefined;
  $('vks-kontur-url').value=own.kontur_url??effective.kontur_url??'';
  for(const kind of ['stun','turn']){
   const urls=own[kind+'_urls'];
   $('vks-'+kind).value=(urls ?? effective[kind+'_urls'] ?? []).join('\n');
   $('vks-'+kind+'-inherit').checked=urls===undefined;
  }
  syncSfuPolicyFields();
  const status=value.available?mailImageText('ВКС доступна','Video meetings available'):
   effective.enabled?mailImageText('Требуется настройка','Setup required'):mailImageText('ВКС выключена','Video meetings disabled');
  const provider={tayga_sfu:'Gomon / LiveKit',kontur_talk:'Контур.Толк',jitsi:'Jitsi Meet'}[effective.provider]||effective.provider;
  $('vks-policy-status').textContent=[status,provider].filter(Boolean).join(' · ');
  setMsg($('vks-policy-msg'),'');
 }catch(e){if(epoch===vksScopeEpoch)setMsg($('vks-policy-msg'),e.message,'err');}finally{if(epoch===vksScopeEpoch)$('vks-policy-form').inert=false;}
}
$('vks-scope')?.addEventListener('change',loadVKSScope);
// The same account-scoped address books and GAL as the mail composer.
function createMeetingPicker() {
 const field = $('vks-participants'), chips = $('vks-chips'), list = $('vks-suggestions');
 if (!field || !chips || !list) return;
 const hint = $('vks-guest-info'), status = $('vks-people-status');
 const selected = new Map(), gomon = $('vks-gomon');
 const words = (ru,en) => mailImageText(ru,en);
 const normalize = value => value.toLocaleLowerCase().replaceAll('ё','е');
 const address = value => value.trim().toLowerCase();
 const valid = value => value.length <= 254 && /^[^\s<>,;@"()]+@[^\s<>,;@"()]+\.[^\s<>,;@"().]+$/.test(value) && !value.includes('..');
 const self = () => address(state.me?.email || state.email || '');
 const external = email => email.split('@')[1] !== self().split('@')[1];
 let contacts = [], loading = false, loaded = false, failed = false, revision = 0;
 let account, guestsAllowed = false, results = [], active = -1, restoreGomon = false;

 function hide() {
  results=[]; active=-1;
  list.replaceChildren(); list.hidden=true;
  field.setAttribute('aria-expanded','false');
  field.removeAttribute('aria-activedescendant');
 }
 function explain(error='') {
  field.setAttribute('aria-invalid',String(!!error));
  status.textContent=error;
  status.hidden=!error;
 }
 function sync() {
  const hasGuest = [...selected.keys()].some(external);
  const webinar = $('vks-webinar').checked;
  if (gomon) {
   if (hasGuest && gomon.checked) { restoreGomon=true; gomon.checked=false; }
   if (!hasGuest && restoreGomon && !webinar && !$('vks-gomon-field').classList.contains('hidden')) gomon.checked=true;
   if (!hasGuest || webinar) restoreGomon=false;
   gomon.disabled=hasGuest;
  }
  hint.textContent = !guestsAllowed ?
   words('Для этой встречи доступны только участники вашего домена.','Only participants in your domain are available for this meeting.') :
   webinar ? words('До пяти докладчиков из вашего домена. Внешние гости получат ссылку зрителя.','Up to five presenters in your domain. External guests receive a viewer link.') :
   hasGuest ? words('Гости получат ссылку на 2 часа. Вы впустите их из зала ожидания.','Guests receive a two-hour link. Admit them from the waiting room.') :
   words('Гостям из других доменов отправим ссылку по почте.','Guests from other domains will receive a link by email.');
 }
 function render() {
  chips.replaceChildren();
  for (const [email,name] of selected) {
   const chip=document.createElement('span'), text=document.createElement('span'), remove=document.createElement('button');
   chip.className='vks-person'; chip.title=email;
   text.textContent=name||email; chip.append(text);
   if(external(email)){
    const badge=document.createElement('small');badge.textContent=words('Гость','Guest');chip.append(badge);
   }
   remove.type='button';remove.textContent='×';
   remove.setAttribute('aria-label',words('Удалить ','Remove ')+email);
   remove.onclick=()=>{selected.delete(email);render();explain();field.focus();};
   chip.append(remove);chips.append(chip);
  }
  sync();
 }
 function add(entries) {
  const pending=new Map();
  for (const item of entries) {
   const email=address(item.email);
   if(!valid(email)){explain(words('Выберите человека из списка или введите полный email.','Select a person or enter a full email address.'));return false;}
   if(email===self()) continue;
   if(external(email)&&!guestsAllowed){explain(words('Гостевой вход недоступен для этой встречи.','Guest access is unavailable for this meeting.'));return false;}
   if(!selected.has(email)) pending.set(email,item.name||contacts.find(c=>address(c.email)===email)?.name||email);
  }
  for(const [email,name] of pending)selected.set(email,name);
  field.value='';hide();explain();render();return true;
 }
 function commit(value=field.value){
  const parts=value.split(/[\s,;]+/).filter(Boolean);
  return !parts.length||add(parts.map(email=>({email})));
 }
 function suggest(){
  hide();
  const query=normalize(field.value.trim());
  if(!query||document.activeElement!==field)return;
  const terms=query.split(/\s+/);
  const rows=contacts.filter(c=>{
   const email=address(c.email);
   if(c.group||!valid(email)||selected.has(email)||email===self())return false;
   const name=normalize([c.name,c.fullName,email].join(' '));
   return terms.every(part=>name.includes(part));
  });
  const exact=rows.find(c=>address(c.email)===address(field.value));
  if(valid(field.value.trim())&&address(field.value)!==self()&&!selected.has(address(field.value))&&!exact)rows.unshift({email:address(field.value)});
  else if(exact)rows.unshift(...rows.splice(rows.indexOf(exact),1));
  results=rows.slice(0,8);
  if(!results.length){
   const note=document.createElement('div'); note.className='vks-search-note';
   note.textContent=loading?words('Ищем контакты…','Searching…'):failed?words('Справочник недоступен. Введите email.','Directory unavailable. Enter an email.'):words('Совпадений нет. Можно ввести email.','No matches. You can enter an email.');
   list.append(note);
  }
  results.forEach((c,i)=>{
   const row=document.createElement('div'),avatar=document.createElement('span'),who=document.createElement('span');
   const name=document.createElement('strong'),email=document.createElement('small');
   row.id='vks-option-'+i;row.setAttribute('role','option');row.setAttribute('aria-selected','false');
   avatar.className='vks-avatar';avatar.setAttribute('aria-hidden','true');
   avatar.textContent=c.name ? c.name.trim().split(/\s+/).slice(0,2).map(p=>p[0]).join('').toUpperCase() : '+';
   name.textContent=c.name||words('Добавить адрес','Add email');email.textContent=c.email;
   who.append(name,email);row.append(avatar,who);
   row.onmousedown=e=>e.preventDefault();
   row.onclick=()=>{add([c]);field.focus()};
   list.append(row);
  });
  list.hidden=false;field.setAttribute('aria-expanded','true');
 }
 async function lookup(){
  if(loading || loaded || !field.value.trim()) return;
  const ticket=++revision, id=state.me?.id;
  loading=true;failed=false;
  try {
   const data=await composeContacts();
   if(ticket===revision && state.me?.id===id){contacts=data;loaded=true;}
  } catch { if(ticket===revision) failed=true; }
  finally { if(ticket===revision){loading=false;suggest()} }
 }
 field.addEventListener('input',e=>{
  explain();
  if(!e.isComposing && /[,;\s]$/.test(field.value) && valid(field.value.trim().replace(/[,;]$/,''))){commit();return;}
  lookup();suggest();
 });
 field.addEventListener('focus',()=>{lookup();suggest()});
 // Keep the submit button under the pointer until the click has fired.
 // Blurring first would close the list and move the button out of reach.
 field.form?.querySelector('button[type=submit]')?.addEventListener('mousedown',e=>{
  if(document.activeElement===field && e.button===0)e.preventDefault();
 });
 field.addEventListener('blur',()=>{hide();if(valid(field.value.trim()))commit()});
 field.addEventListener('paste',e=>{
  const text=e.clipboardData?.getData('text')?.trim()||'';
  if(!text.includes('@')||!/[\s,;]/.test(text))return;
  e.preventDefault();
  const full=field.value.slice(0,field.selectionStart)+text+field.value.slice(field.selectionEnd);
  if(!commit(full)){field.value=full;hide()}
 });
 field.addEventListener('keydown',e=>{
  if(e.isComposing)return;
  if(e.key==='Escape'){hide();return;}
  if(e.key==='Backspace'&&!field.value&&selected.size){selected.delete([...selected.keys()].pop());render();return;}
  if(results.length && (e.key==='ArrowDown'||e.key==='ArrowUp')){
   e.preventDefault();
   const step=e.key==='ArrowDown'?1:-1;
   active=active===-1?(step===1?0:results.length-1):(active+step+results.length)%results.length;
   [...list.children].forEach((row,i)=>row.setAttribute('aria-selected',String(i===active)));
   const row=list.children[active]; field.setAttribute('aria-activedescendant',row.id);row.scrollIntoView?.({block:'nearest'});return;
  }
  if(e.key==='Enter'||e.key===','||e.key===';'){
   e.preventDefault();
   if(e.key==='Enter'&&(active!==-1||(!field.value.includes('@')&&results.length===1)))add([results[active<0?0:active]]);
   else commit();
  }
 });
 function reset(){
  ++revision; contacts=[];loaded=loading=failed=restoreGomon=false;selected.clear();field.value='';hide();explain();render();
 }
 new MutationObserver(()=>{render();suggest()}).observe(document.documentElement,{attributes:true,attributeFilter:['lang']});
 window.addEventListener('tms-products-session-ended',()=>{
  account=undefined;guestsAllowed=false;field.form?.reset();reset();
 });
 return {
  configure(id,allowed){
   guestsAllowed=allowed;
   if(account!==undefined&&account!==id){$('vks-title').value='';reset()}else render();
   account=id;
  },
  values(){if(!commit()){field.focus();return null}return [...selected.keys()]},
  sync,reset
 };
}
const vksPicker=createMeetingPicker();


function updateVKSSpeakers(){
 vksPicker?.sync();
 const label=$('vks-participants-label');
 label.dataset.i18n=$('vks-webinar').checked?'meetings_speakers':'vks_invite';
 label.textContent=t(label.dataset.i18n);
}
$('vks-webinar')?.addEventListener('change',()=>{
 if($('vks-webinar').checked && $('vks-gomon')){
  $('vks-gomon').checked=false;
  vksGomonChoice={account:state.me?.id,selected:false};
 }
 updateVKSSpeakers();
});
$('vks-gomon')?.addEventListener('change',()=>{
 vksGomonChoice={account:state.me?.id,selected:$('vks-gomon').checked};
 if($('vks-gomon').checked) $('vks-webinar').checked=false;
 updateVKSSpeakers();
});
for(const id of ['vks-provider','vks-kontur-inherit','vks-stun-inherit','vks-turn-inherit']) $(id)?.addEventListener('change',syncSfuPolicyFields);
$('vks-policy-form')?.addEventListener('submit',async event=>{
 event.preventDefault();const item=vksScopes[Number($('vks-scope').value)];if(!item)return;const epoch=vksScopeEpoch,account=state.me?.id,guard=()=>{if(epoch!==vksScopeEpoch||account!==state.me?.id)throw new Error('Область изменилась');};
 const body={};if($('vks-enabled').value!=='inherit')body.enabled=$('vks-enabled').value==='on';
 const provider=$('vks-provider').value;
 if(provider!=='inherit')body.provider=provider;
 if(!$('vks-kontur-inherit').checked)body.kontur_url=$('vks-kontur-url').value.trim();
 for(const kind of ['stun','turn'])if(!$('vks-'+kind+'-inherit').checked)body[kind+'_urls']=$('vks-'+kind).value.split(/\s+/).filter(Boolean);
 try{await api('/api/v1/admin/vks'+mmQuery(item.scope),{method:'PUT',body:JSON.stringify(body),_guard:guard});await loadVKSScope();setMsg($('vks-policy-msg'),'Настройки области сохранены','ok');}catch(e){if(epoch===vksScopeEpoch)setMsg($('vks-policy-msg'),e.message,'err');}
});
$('vks-create')?.addEventListener('submit',async event=>{
 event.preventDefault();
 const form=event.currentTarget, submit=form.querySelector('button[type=submit]');
 if(submit.disabled)return;
 const epoch=vksEpoch, account=state.me?.id, guard=vksGuard(epoch,account);
 const participants=vksPicker.values();
 if(!participants)return;
 const data={title:$('vks-title').value,participants,webinar:$('vks-webinar').checked,
  gomon:$('vks-gomon')?.checked||undefined,invite_by_email:true};
 submit.disabled=true;
 try{
  const meeting=await api('/api/v1/vks/meetings',{method:'POST',body:JSON.stringify(data),_guard:guard});
  guard();
  vksGomonChoice=null;form.reset();vksPicker.reset();
  await refreshVKS();
  if(state.me?.id!==account)return;
  if(meeting.guest_count) setMsg($('vks-msg'),mailImageText('Гостевых приглашений в очереди на отправку: ','Guest invitations queued: ')+meeting.guest_count,'ok');
  await joinVKS(meeting.room);
 }catch(e){
  const messages={
   'invalid meeting email':['Проверьте адрес участника.','Check the participant address.'],
   'local recipient not found':['Адрес в локальном домене не найден.','Address not found in the local domain.'],
   'participant must be an active user of this domain':['Для этого режима доступны только участники вашего домена.','Only participants in your domain can join in this mode.'],
   'a Tayga webinar supports up to five invited presenters':['Можно добавить до пяти докладчиков.','You can add up to five presenters.'],
   'invalid meeting title or participant count':['Проверьте название и количество участников.','Check the meeting title and participant count.'],
   'guest invitations unavailable':['Не удалось подготовить приглашения. Повторите попытку позже.','Could not prepare invitations. Please try again later.']
  };
  if(epoch===vksEpoch && state.me?.id===account)setMsg($('vks-msg'),Object.hasOwn(messages,e.message)?mailImageText(...messages[e.message]):e.message,'err');
 }finally{submit.disabled=false}
});
async function joinVKS(room, {direct = false} = {}){
 let epoch=vksEpoch,guard=vksGuard(epoch,state.me?.id);
 try{
  const url=new URL(location.href);
  const challenge=direct && url.searchParams.get('room')===room ? url.searchParams.get('gomon_challenge') : null;
  if(challenge!==null && !/^[A-Za-z0-9_-]{43}$/.test(challenge))throw new Error('Недействительный запрос входа Gomon');
  const headers=challenge?{'X-Gomon-Challenge':challenge}:{};
  const out=await api('/api/v1/vks/join/'+encodeURIComponent(room),{method:'POST',headers,_guard:guard});
  if(out.provider==='tayga_sfu'){
   guard();
   vksMeetingAPI?.dispose();vksMeetingAPI=null;
   $('vks-conference-title').textContent='';
   $('vks-conference').replaceChildren();
   $('vks-leave').classList.add('hidden');
   await window.TaygaMeetings.open(out.room, {direct});
   return;
  }
  if(out.provider==='kontur_talk'||out.provider==='gomon'){
   const destination=new URL(out.join_url);
   if(destination.protocol!=='https:')throw new Error('Для ВКС требуется HTTPS');
   if(out.provider==='gomon' && ['light','dark'].includes(document.documentElement.dataset.colorMode)) {
    destination.searchParams.set('theme',document.documentElement.dataset.colorMode);
   }
   guard();vksMeetingAPI?.dispose();vksMeetingAPI=null;
   if(direct){
    if(challenge){
     if(out.provider!=='gomon'||!/^#ticket=[a-f0-9]{64}$/.test(destination.hash))throw new Error('Единый вход в Gomon недоступен');
     location.replace(destination.href);
    }else location.assign(destination.href);
    return;
   }
   const open=document.createElement('a');
   open.className='btn-spray';open.textContent=out.provider==='gomon'?mailImageText('Открыть встречу в Gomon','Open meeting in Gomon'):'Открыть встречу в Контур.Толке';
   open.href=destination.href;open.target='_blank';open.rel='noopener noreferrer';
   $('vks-conference-title').textContent=out.provider==='gomon'?'Gomon':'Контур.Толк';
   $('vks-conference').replaceChildren(open);
   $('vks-leave').classList.remove('hidden');open.focus();
   return;
  }
  if(direct){
   const url=new URL(location.href);
   url.searchParams.delete('join');url.searchParams.delete('room');
   history.replaceState(history.state,'',url);
   showApp('vks');
   epoch=vksEpoch;guard=vksGuard(epoch,state.me?.id);
  }
  const host=new URL(out.public_url);if(host.protocol!=='https:')throw new Error('Для ВКС требуется HTTPS');
  if(!window.JitsiMeetExternalAPI){await new Promise((resolve,reject)=>{const script=document.createElement('script');script.src=host.origin+'/external_api.js';script.onload=resolve;script.onerror=()=>reject(new Error('Не удалось загрузить Jitsi'));document.head.append(script);});}
  guard();vksMeetingAPI?.dispose();$('vks-conference').replaceChildren();$('vks-conference-title').textContent=out.branding?.name||'Видеоконференция';
  vksMeetingAPI=new JitsiMeetExternalAPI(host.host,{roomName:out.room,jwt:out.jwt,parentNode:$('vks-conference'),width:'100%',height:640,configOverwrite:{disableDeepLinking:true,...(direct?{prejoinConfig:{enabled:false},startWithAudioMuted:true,startWithVideoMuted:true}:{})},interfaceConfigOverwrite:{APP_NAME:out.branding?.name||'TMS',NATIVE_APP_NAME:out.branding?.name||'TMS'}});
  $('vks-leave').classList.remove('hidden');
 }catch(e){if(epoch===vksEpoch){if(direct)showToast({kind:'system',title:t('nav_vks'),body:e.message});else setMsg($('vks-msg'),e.message,'err');}}
}
$('vks-leave')?.addEventListener('click',()=>{vksMeetingAPI?.dispose();vksMeetingAPI=null;$('vks-conference').replaceChildren();$('vks-leave').classList.add('hidden');});
$('btn-logout')?.addEventListener('click',()=>{++vksEpoch;++vksScopeEpoch;vksGomonChoice=null;$('vks-create')?.reset();vksPicker?.reset();$('vks-gomon-field')?.classList.add('hidden');if($('vks-gomon'))$('vks-gomon').checked=false;vksMeetingAPI?.dispose();vksMeetingAPI=null;window.TaygaMeetings?.close();});
