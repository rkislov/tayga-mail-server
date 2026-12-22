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
function updateVKSSpeakers(){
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
 event.preventDefault();const epoch=vksEpoch,guard=vksGuard(epoch,state.me?.id);
 try{const resolved=$('vks-participants').value.split(/[\s,]+/).filter(Boolean);
 const meeting=await api('/api/v1/vks/meetings',{method:'POST',body:JSON.stringify({title:$('vks-title').value,participants:resolved,webinar:$('vks-webinar').checked,gomon:$('vks-gomon')?.checked||undefined}),_guard:guard});vksGomonChoice=null;await refreshVKS();await joinVKS(meeting.room);
 }catch(e){if(epoch===vksEpoch)setMsg($('vks-msg'),e.message,'err');}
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
$('btn-logout')?.addEventListener('click',()=>{++vksEpoch;++vksScopeEpoch;vksGomonChoice=null;$('vks-gomon-field')?.classList.add('hidden');if($('vks-gomon'))$('vks-gomon').checked=false;vksMeetingAPI?.dispose();vksMeetingAPI=null;window.TaygaMeetings?.close();});
