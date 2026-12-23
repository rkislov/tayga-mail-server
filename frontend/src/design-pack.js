async function boundedPreviewBlob(response,limit) {
 if(Number(response.headers.get('Content-Length'))>limit){await response.body?.cancel();throw new Error('Файл слишком велик для предпросмотра')}
 const reader=response.body.getReader(),chunks=[];let size=0;
 try{for(;;){const {done,value}=await reader.read();if(done)break;size+=value.byteLength;if(size>limit){await reader.cancel();throw new Error('Файл слишком велик для предпросмотра')}chunks.push(value)}}finally{reader.releaseLock()}
 return new Blob(chunks,{type:response.headers.get('Content-Type')||'application/octet-stream'});
}
// Shared stroke language for reader actions and document previews.
function designIcon(name) {
  const paths={phone:'M5 4h4l2 5-2.5 2a15 15 0 0 0 4.5 4.5l2-2.5 5 2v4a1 1 0 0 1-1 1A17 17 0 0 1 4 5a1 1 0 0 1 1-1Z',lock:'M5 11h14v10H5zM8 11V7a4 4 0 0 1 8 0v4',unlock:'M5 11h14v10H5zM8 11V7a4 4 0 0 1 8 0',restore:'M4 4v6h6M4 10a8 8 0 1 1 1 9',wipe:'M7 2h10v20H7zM10 6l4 4m0-4-4 4M11 18h2',undo:'M9 4 3 10l6 6M3 10h11a6 6 0 0 1 0 12',bot:'M12 3v3M7 6h10a4 4 0 0 1 4 4v6a4 4 0 0 1-4 4H7a4 4 0 0 1-4-4v-6a4 4 0 0 1 4-4zM8 12h.01m8 0h.01M9 16h6',calendar:'M4 6h16v14H4zM8 3v6m8-6v6M4 11h16',files:'M4 7h16v13H4zM7 7l2-3h6l2 3M4 12h16',check:'m5 12 4 4L19 6',question:'M9 8a3 3 0 0 1 6 0c0 3-3 2-3 5m0 4h.01',read:'M3 9l9-6 9 6v12H3zM3 9l9 7 9-7',unread:'M3 5h18v14H3zM3 6l9 7 9-7',settings:'M9 3h6l1 4 4 1v6l-4 1-1 4H9l-1-4-4-1V8l4-1zM9 11a3 3 0 1 0 6 0 3 3 0 0 0-6 0',key:'M15 7a5 5 0 1 0-7 7l-5 5v3h3v-3h3l3-3M15 7h.01',shield:'M12 3 3 7v5c0 5 9 9 9 9s9-4 9-9V7zM9 12l2 2 4-4',refresh:'M20 7v5h-5M4 17v-5h5M6 7a7 7 0 0 1 12-1l2 6M4 12l2 6a7 7 0 0 0 12-1',disconnect:'M9 5H4v14h5M12 12h9m-4-4 4 4-4 4',forward:'m15 5 6 6-6 6M21 11h-9a8 8 0 0 0-8 8',reply:'M9 5 3 11l6 6M3 11h9a8 8 0 0 1 8 8','reply-all':'m8 4-6 6 6 6m5-12-6 6 6 6M7 10h6a8 8 0 0 1 8 8',trip:'M8 2h8v4H8zM5 6h14v15H5zM9 10v6m6-6v6',spam:'m7 3-4 4v10l4 4h10l4-4V7l-4-4zM12 7v6m0 4h.01',archive:'M3 3h18v5H3zM5 8v13h14V8M9 12h6',delete:'M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7',download:'M12 3v12m-5-5 5 5 5-5M4 17v4h16v-4',close:'m6 6 12 12M18 6 6 18'};
  return '<svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="'+(paths[name]||paths.download)+'"/></svg>';
}
function documentPreviewType(name) {
  const ext=String(name||'').split('.').pop().toLowerCase();
  return ({png:'image/png',jpg:'image/jpeg',jpeg:'image/jpeg',gif:'image/gif',webp:'image/webp',avif:'image/avif',pdf:'application/pdf'})[ext]||'';
}
async function openDocumentPreview({url,name,size,blob:suppliedBlob}) {
  const focus=document.activeElement,dialog=document.createElement('dialog');dialog.className='document-preview';dialog.setAttribute('aria-label',name);
  const header=document.createElement('header'),title=document.createElement('strong');title.textContent=name;
  const download=document.createElement('button');download.type='button';download.className='btn-secondary btn-sm';download.textContent=t('download');download.disabled=true;
  const close=document.createElement('button');close.type='button';close.className='btn-secondary action-icon';close.title=mailImageText('Закрыть','Close');close.setAttribute('aria-label',close.title);close.innerHTML=designIcon('close');close.onclick=()=>dialog.close();header.append(title,download,close);
  const content=document.createElement('div');content.className='document-preview-content';content.setAttribute('role','status');content.textContent=mailImageText('Загрузка…','Loading…');dialog.append(header,content);document.body.append(dialog);dialog.showModal();
  const controller=new AbortController();let objectURL='',pdfDocument=null,pdfLoadingTask=null,renderTask=null;dialog.addEventListener('close',()=>{dialog.remove();controller.abort();if(objectURL)URL.revokeObjectURL(objectURL);try{renderTask?.cancel();pdfLoadingTask?.destroy()?.catch(()=>{})}catch{}if(focus?.isConnected)focus.focus()},{once:true});
  try {
    if(size>64*1024*1024)throw new Error(mailImageText('Файл больше 64 МиБ. Используйте скачивание.','File exceeds 64 MiB. Use download.'));
    let blob=suppliedBlob;
    if(!blob){const headers={};if(new URL(url,location.href).origin===location.origin&&state.tokens?.access_token)headers.Authorization='Bearer '+state.tokens.access_token;
    const response=await fetch(url,{headers,signal:controller.signal});if(!response.ok)throw new Error(mailImageText('Не удалось открыть файл','Unable to open file'));
    blob=await boundedPreviewBlob(response,64*1024*1024);}
    if(!dialog.open)return;if(blob.size>64*1024*1024)throw new Error(mailImageText("Файл больше 64 МиБ","File exceeds 64 MiB"));
    const type=documentPreviewType(name);objectURL=URL.createObjectURL(type?new Blob([blob],{type}):blob);download.disabled=false;
    download.onclick=()=>{const link=document.createElement('a');link.href=objectURL;link.download=name;link.click()};
    if(type.startsWith('image/')){const image=document.createElement('img');image.alt=name;image.src=objectURL;image.onerror=()=>{content.textContent=mailImageText('Изображение не удалось прочитать.','Unable to decode image.')};content.replaceChildren(image)}
    else if(type==='application/pdf'){
      const pdfjs=await import('/assets/pdfjs/pdf.mjs');pdfjs.GlobalWorkerOptions.workerSrc='/assets/pdfjs/pdf.worker.mjs';
      if(!dialog.open)return;
      pdfLoadingTask=pdfjs.getDocument({data:new Uint8Array(await blob.arrayBuffer()),isEvalSupported:false,cMapUrl:'/assets/pdfjs/cmaps/',cMapPacked:true,standardFontDataUrl:'/assets/pdfjs/standard_fonts/',wasmUrl:'/assets/pdfjs/wasm/'});pdfDocument=await pdfLoadingTask.promise;
      if(!dialog.open){pdfLoadingTask.destroy();return}
      const nav=document.createElement('div');nav.className='pdf-preview-nav';const previous=document.createElement('button'),next=document.createElement('button'),pageLabel=document.createElement('span');for(const button of [previous,next]){button.type='button';button.className='btn-secondary btn-sm'}previous.textContent='‹';next.textContent='›';previous.setAttribute('aria-label',mailImageText('Предыдущая страница','Previous page'));next.setAttribute('aria-label',mailImageText('Следующая страница','Next page'));nav.append(previous,pageLabel,next);header.after(nav);
      let pageNumber=1;const render=async()=>{previous.disabled=true;next.disabled=true;const page=await pdfDocument.getPage(pageNumber);if(!dialog.open)return;const viewport=page.getViewport({scale:Math.min(2,Math.max(1,content.clientWidth-32)/page.getViewport({scale:1}).width,4096/page.getViewport({scale:1}).height)}),canvas=document.createElement('canvas');canvas.width=Math.ceil(viewport.width);canvas.height=Math.ceil(viewport.height);canvas.setAttribute('aria-label',mailImageText('Страница PDF ','PDF page ')+pageNumber);content.replaceChildren(canvas);renderTask=page.render({canvasContext:canvas.getContext('2d'),viewport});await renderTask.promise;pageLabel.textContent=pageNumber+' / '+pdfDocument.numPages;previous.disabled=pageNumber===1;next.disabled=pageNumber===pdfDocument.numPages;};
      const change=async(delta)=>{pageNumber+=delta;try{await render()}catch(error){if(dialog.open)content.textContent=error.message}};previous.onclick=()=>change(-1);next.onclick=()=>change(1);await render();
    }
    else content.textContent=mailImageText('Для этого формата доступно скачивание.','Download is available for this format.');
  }catch(error){if(error.name!=='AbortError'&&dialog.open)content.textContent=error.message}
}
function mountComposeDesign() {
  const panel=$('compose-panel');if(!panel||panel.dataset.designMounted)return;panel.dataset.designMounted='true';ensureComposeCC();
  for(const id of ['compose-to','compose-cc','compose-subject']){const input=$(id);if(!input)continue;const label=input.previousElementSibling;const row=document.createElement('div');row.className='compose-address-row';input.before(row);if(label?.tagName==='LABEL')row.append(label);row.append(input);}
  const footer=document.createElement('div');footer.className='compose-footer';const attachment=$('compose-attach');const label=attachment.previousElementSibling;const group=document.createElement('div');group.className='compose-file-control';if(label?.tagName==='LABEL')group.append(label);group.append(attachment);footer.append(group,panel.querySelector('.actions'));panel.append(footer,$('compose-msg'));
}
mountComposeDesign();
const selectedMailIDs=new Set();
let mailBatchBusy=false;
function renderMailSelection(messages) {
 selectedMailIDs.clear();let bar=$('mail-selection');if(!bar){bar=document.createElement('div');bar.id='mail-selection';bar.className='mail-selection';$('mail-msg-list').before(bar)}bar.replaceChildren();bar.hidden=!messages.length;
 const all=document.createElement('input');all.type='checkbox';all.setAttribute('aria-label',mailImageText('Выбрать письма на этой странице','Select messages on this page'));bar.append(all);
 const count=document.createElement('span');count.className='meta';bar.append(count);const buttons=[];
 const update=()=>{bar.hidden=!selectedMailIDs.size;count.textContent=mailImageText('Выбрано: ','Selected: ')+selectedMailIDs.size;all.checked=messages.length>0&&selectedMailIDs.size===messages.length;all.indeterminate=selectedMailIDs.size>0&&!all.checked;buttons.forEach(b=>b.disabled=mailBatchBusy||!selectedMailIDs.size);};
 all.onchange=()=>{$('mail-msg-list').querySelectorAll('.mail-select').forEach(input=>{input.checked=all.checked;if(all.checked)selectedMailIDs.add(input.value);else selectedMailIDs.delete(input.value)});update()};
 for(const message of messages){const row=$('mail-msg-list').querySelector('[data-msg="'+CSS.escape(message.id)+'"]')?.parentElement;if(!row)continue;row.classList.add('selectable-mail');const input=document.createElement('input');input.className='mail-select';input.type='checkbox';input.value=message.id;input.setAttribute('aria-label',mailImageText('Выбрать письмо: ','Select message: ')+(message.subject||''));input.onchange=()=>{if(input.checked)selectedMailIDs.add(message.id);else selectedMailIDs.delete(message.id);update()};row.prepend(input);}
 for(const [action,label] of [['read',mailImageText('Прочитано','Mark read')],['unread',mailImageText('Не прочитано','Mark unread')],['archive',mailImageText('В архив','Archive')],['spam',mailImageText('В спам','Spam')],['delete',t('delete')]]) {const button=document.createElement('button');button.type='button';button.className='btn-secondary btn-sm';button.innerHTML=designIcon(action);button.title=label;button.setAttribute('aria-label',label);button.classList.add('action-icon');buttons.push(button);bar.append(button);button.onclick=async()=>{
  if(mailBatchBusy)return;const ids=[...selectedMailIDs];if(action==='delete'&&!await askConfirm(mailImageText('Удалить выбранные письма: ','Delete selected messages: ')+ids.length+'?',{danger:true}))return;
  if(mailBatchBusy)return;mailBatchBusy=true;
  const progress=document.createElement('progress');progress.max=ids.length;progress.value=0;progress.setAttribute('aria-label',mailImageText('Обработка писем','Processing messages'));bar.append(progress);
  const status=document.createElement('span');status.className='mail-batch-status';status.setAttribute('role','status');status.setAttribute('aria-live','polite');bar.append(status);
  let processed=0,completed=0;const failed=[];const pendingIDs=new Set(ids);let interrupted=false;
  const describe=()=>{progress.value=processed;status.textContent=mailImageText('Обработано: ','Processed: ')+processed+'/'+ids.length+mailImageText(' · Успешно: ',' · Succeeded: ')+completed;};
  const disabled=[...bar.querySelectorAll('button,input'),...$('mail-msg-list').querySelectorAll('.mail-select')];disabled.forEach(e=>e.disabled=true);bar.setAttribute('aria-busy','true');describe();
  try {
   for(let offset=0;offset<ids.length;offset+=10){
    const batch=ids.slice(offset,offset+10).map(id=>({id,mailbox_id:messages.find(m=>m.id===id)?.mailbox_id||mailState.mailboxID}));
    const response=await api('/api/v1/mail/messages/batch',{method:'POST',body:JSON.stringify({action,items:batch})});
    for(const item of batch){const result=response.results?.find(result=>result.id===item.id);processed++;if(result?.ok){completed++;pendingIDs.delete(item.id);selectedMailIDs.delete(item.id);const checkbox=$('mail-msg-list').querySelector('.mail-select[value="'+CSS.escape(item.id)+'"]');if(checkbox)checkbox.checked=false;}else failed.push(result?.error||'mail_operation_failed');}
    describe();
   }
  }catch(error){interrupted=true;}
  finally{mailBatchBusy=false;bar.removeAttribute('aria-busy');disabled.forEach(e=>e.disabled=false);}
  const retryIDs=[...pendingIDs];mailState.messageID='';
  await refreshMail();
  for(const input of $('mail-msg-list').querySelectorAll('.mail-select')){if(retryIDs.includes(input.value)){input.checked=true;input.dispatchEvent(new Event('change'));}}
  if(failed.length||interrupted){
   const explanation=interrupted?mailImageText('Соединение прервалось. Обновите список перед повторной попыткой.','Connection interrupted. Refresh the list before retrying.'):
    failed.includes('message_content_unavailable')?mailImageText('Часть файлов временно недоступна. Остальные письма обработаны.','Some message files are unavailable. Other messages were processed.'):
    failed.includes('message_changed')?mailImageText('Часть писем уже перемещена другим устройством. Список обновлён.','Some messages were moved by another device. The list has been refreshed.'):
    mailImageText('Не удалось обработать часть писем. Они остались выделены, если доступны в текущем списке.','Some messages could not be processed. Available messages remain selected.');
   await askAlert(mailImageText('Успешно обработано: ','Successfully processed: ')+completed+'/'+ids.length+'. '+explanation,{title:mailImageText('Обработка писем','Mail operations')});
  }

 };}
 update();
}

function calendarDisplayLabel(calendar){
 const defaults={default:['Календарь','Main calendar'],personal:['Личный календарь','Personal calendar'],work:['Рабочий календарь','Work calendar']};const names=defaults[calendar.name];
 if(names&&(!calendar.display_name||[...names,'default','Calendar'].includes(calendar.display_name)))return mailImageText(...names);
 return calendar.display_name||calendar.name||calendar.id;
}
function calendarEventLabel(event){return event.busy_only?mailImageText('Занято','Busy'):(event.summary||'—')}
let composeContactsCache=null,composeContactsLoading=null,composeContactsIdentity="";
async function composeContacts(){
 const identity=state.tokens?.access_token||"";
 if(identity!==composeContactsIdentity){
  composeContactsCache=null;
  composeContactsLoading=null;
  composeContactsIdentity=identity;
 }
 if(composeContactsCache)return composeContactsCache;
 if(composeContactsLoading)return composeContactsLoading;
 const loading=(async()=>{
  const contacts=new Map();
  function remember(email,name,fullName='',group=false){
   email=email?.trim();
   if(!email)return;
   const key=email.toLowerCase(),known=contacts.get(key);
   const label=name?.trim()||fullName||email;
   if(!known){
    contacts.set(key,{name:label,email,fullName,group});
   }else{
    // One mailbox may have a personal label, a structured vCard and a GAL entry.
    if(known.name.toLowerCase()===key)known.name=label;
    known.fullName=[known.fullName,fullName,label].filter(Boolean).join(' ');
    known.group ||= group;
   }
  }
  const books=await api('/api/v1/contacts/books');
  for(const book of books.books||[]){
   const result=await api('/api/v1/contacts/books/'+encodeURIComponent(book.id)+'/cards');
   for(const card of result.cards||[]){
    const fullName=[card.first_name,card.middle_name,card.last_name].filter(Boolean).join(' ');
    remember(card.email,card.fn,fullName,card.kind==='group');
   }
  }
  try{
   const directory=await api('/api/v1/directory');
   for(const user of directory.users||[])remember(user.email,user.name);
  }catch{ /* The directory is optional. Personal contacts remain available. */ }
  if(identity!==composeContactsIdentity||identity!==state.tokens?.access_token)throw Error('Session changed');
  return [...contacts.values()];
 })();
 composeContactsLoading=loading;
 try{composeContactsCache=await loading;return composeContactsCache}
 finally{if(composeContactsLoading===loading)composeContactsLoading=null}
}

function mountComposeMentions(){
 const body=$('compose-body');if(!body)return;
 const popup=document.createElement('div');popup.className='compose-suggestions';popup.hidden=true;popup.id='compose-suggestions';popup.setAttribute('role','listbox');document.body.append(popup);let options=[],index=0,context=null,revision=0;
 const dismiss=()=>{revision++;popup.hidden=true;context=null;for(const id of ['compose-to','compose-cc','compose-body']){$(id)?.removeAttribute('aria-activedescendant');$(id)?.setAttribute('aria-expanded','false')}};
 const active=()=>{[...popup.children].forEach((button,i)=>button.setAttribute('aria-selected',String(i===index)));context?.field.setAttribute('aria-activedescendant','compose-option-'+index)};
 const choose=()=>{const contact=options[index],saved=context;if(!contact||!saved)return;dismiss();if(saved.range){const range=saved.range;range.deleteContents();const text=document.createTextNode('@'+contact.name+' ');range.insertNode(text);range.setStartAfter(text);range.collapse(true);const selection=window.getSelection();selection.removeAllRanges();selection.addRange(range);saved.field.focus();const cc=$('compose-cc');if(cc){const existing=cc.value.split(/[,;]/).map(s=>s.trim()).filter(Boolean);if(!existing.some(s=>s.toLowerCase()===contact.email.toLowerCase()))existing.push(contact.email);cc.value=existing.join(', ');}}else{const input=saved.field;input.value=saved.prefix+contact.email+', ';input.focus();input.setSelectionRange(input.value.length,input.value.length)} };
 const suggest=async field=>{
  const stamp=++revision;let query='',prefix='',range=null;
  if(field===body){const selection=window.getSelection();if(!selection?.rangeCount||!selection.isCollapsed){dismiss();return}const cursor=selection.getRangeAt(0);if(cursor.startContainer.nodeType!==Node.TEXT_NODE||!body.contains(cursor.startContainer)){dismiss();return}const text=cursor.startContainer.textContent.slice(0,cursor.startOffset),match=text.match(/(?:^|\s)@([^@\s]*)$/);if(!match){dismiss();return}query=match[1];range=cursor.cloneRange();range.setStart(cursor.startContainer,cursor.startOffset-query.length-1);}
  else{if(field.selectionStart!==field.value.length){dismiss();return}const before=field.value.slice(0,field.selectionStart),last=Math.max(before.lastIndexOf(','),before.lastIndexOf(';'));prefix=field.value.slice(0,last+1);query=before.slice(last+1).trim().replace(/^@/,'');}
  try{const contacts=await composeContacts();if(stamp!==revision||!field.isConnected)return;options=contacts.filter(c=>(c.name+' '+c.email).toLowerCase().includes(query.toLowerCase())).slice(0,8);if(!options.length){dismiss();return}context={field,prefix,range};index=0;popup.replaceChildren();options.forEach((contact,i)=>{const button=document.createElement('button');button.type='button';button.id='compose-option-'+i;button.setAttribute('role','option');const name=document.createElement('strong'),email=document.createElement('span');name.textContent=contact.name;email.textContent=contact.email;button.append(name,email);button.onmousedown=e=>e.preventDefault();button.onclick=()=>{index=i;choose()};popup.append(button)});const rect=field.getBoundingClientRect();popup.style.left=Math.max(8,Math.min(rect.left,window.innerWidth-320))+'px';popup.style.top=Math.min(rect.bottom,window.innerHeight-280)+'px';popup.hidden=false;field.setAttribute('aria-expanded','true');active();}catch{dismiss()}
 };
 for(const id of ['compose-to','compose-cc','compose-body']){const field=$(id);if(!field)continue;if(id!=='compose-body'){field.autocomplete='off';field.setAttribute('role','combobox');field.addEventListener('focus',()=>suggest(field))}field.setAttribute('aria-controls',popup.id);field.setAttribute('aria-autocomplete','list');field.addEventListener('input',()=>suggest(field));field.addEventListener('keydown',event=>{if(popup.hidden||context?.field!==field)return;if(['ArrowDown','ArrowUp','Enter','Escape','Tab'].includes(event.key)){if(event.key==='Escape'||event.key==='Tab'){dismiss();if(event.key==='Escape')event.preventDefault();return}event.preventDefault();if(event.key==='Enter')choose();else{index=(index+(event.key==='ArrowDown'?1:-1)+options.length)%options.length;active()}}});field.addEventListener('blur',()=>setTimeout(()=>{if(document.activeElement!==field&&!popup.contains(document.activeElement))dismiss()},100));}
 document.addEventListener('click',event=>{if(!popup.contains(event.target)&&!['compose-to','compose-cc','compose-body'].includes(event.target.id))dismiss()});
 $('btn-compose-close')?.addEventListener('click',dismiss);$('btn-compose-send')?.addEventListener('click',dismiss);
 const hint=document.createElement('p');hint.className='compose-shortcut-hint meta';hint.textContent=mailImageText('@ — контакт и копия · Ctrl/⌘ B, I, U — форматирование','@ — mention and CC · Ctrl/⌘ B, I, U — formatting');$('compose-rte').after(hint);
}
mountComposeMentions();
function mountCalendarPlaceSearch(){
 const location=$('cal-location');if(!location||$('cal-place-search'))return;
 const row=document.createElement('div');row.className='calendar-place-tools';const search=document.createElement('button');search.id='cal-place-search';search.className='btn-secondary btn-sm';search.type='button';search.textContent=mailImageText('Найти на карте','Find on map');const map=document.createElement('a');map.className='btn-secondary btn-sm';map.target='_blank';map.rel='noopener noreferrer';map.hidden=true;map.textContent=mailImageText('Открыть карту','Open map');const results=document.createElement('div');results.className='calendar-place-results';results.setAttribute('role','status');const hint=document.createElement('p');hint.className='meta';hint.style.fontSize='.75rem';hint.textContent=mailImageText('Поиск отправляет только введённое место в Photon. Карта: Яндекс.','Search sends only the entered place to Photon. Map: Yandex.');row.append(search,map);location.after(row,results,hint);
 location.addEventListener('input',()=>{delete location.dataset.geo;map.hidden=true;results.replaceChildren()});
 search.onclick=async()=>{const query=location.value.trim();if(query.length<3){results.textContent=mailImageText('Введите адрес или название места','Enter an address or place name');return}search.disabled=true;results.textContent=mailImageText('Поиск…','Searching…');try{const data=await api('/api/v1/calendar/places?q='+encodeURIComponent(query));results.replaceChildren();for(const place of data.places||[]){const button=document.createElement('button');button.type='button';button.className='btn-secondary btn-sm';button.textContent=place.label;button.onclick=()=>{location.value=place.label;location.dataset.geo=place.geo;const [lat,lon]=place.geo.split(';');map.href='https://yandex.ru/maps/?ll='+encodeURIComponent(lon+','+lat)+'&z=16&pt='+encodeURIComponent(lon+','+lat+',pm2rdm');map.hidden=false;results.textContent=mailImageText('Точка выбрана: ','Point selected: ')+place.geo;};results.append(button)}if(!data.places?.length)results.textContent=mailImageText('Место не найдено. Уточните адрес.','Place not found. Refine the address.')}catch(error){results.textContent=error.message}finally{search.disabled=false}};
}
mountCalendarPlaceSearch();
function findCommonSlots(users,start,end,duration,limit=3){
 const intervals=users.filter(u=>u.available==='local').flatMap(u=>u.busy||[]).map(b=>[Date.parse(b.start),Date.parse(b.end)]);const slots=[];
 for(let time=Math.ceil(start/1800000)*1800000;time+duration<=end&&slots.length<limit;time+=1800000){const local=new Date(time),finish=new Date(time+duration);if([0,6].includes(local.getDay())||local.getHours()<9||finish.getHours()*60+finish.getMinutes()>18*60||finish.getDate()!==local.getDate())continue;if(!intervals.some(([a,b])=>a<time+duration&&b>time)){slots.push(time);time+=Math.max(0,duration-1800000)}}return slots;
}
function mountCalendarPlanning(){
 const block=$('cal-freebusy')?.closest('.cal-freebusy-block');if(!block||$('cal-find-time'))return;const button=document.createElement('button');button.type='button';button.id='cal-find-time';button.className='btn-secondary btn-sm';button.textContent=mailImageText('Подобрать время','Find a time');block.querySelector('.actions').append(button);
 button.onclick=async()=>{addCalAttendeesFromInput();const start=Date.parse(localInputToISO($('cal-start').value)),finish=Date.parse(localInputToISO($('cal-end').value)),duration=finish-start,host=$('cal-freebusy');if(!Number.isFinite(duration)||duration<=0){host.textContent=mailImageText('Укажите начало и конец события','Set the event start and end');return}button.disabled=true;try{const emails=[...new Set([state.me?.email||state.email,...calState.attendees.map(a=>a.email)].filter(Boolean))];if(!emails.length)throw Error(mailImageText('Добавьте участников','Add attendees'));const horizon=start+7*86400000,result=await api('/api/v1/calendar/freebusy?'+new URLSearchParams({emails:emails.join(','),from:new Date(start).toISOString(),to:new Date(horizon).toISOString()}));host.replaceChildren();const users=result.users||[],unknown=users.filter(u=>u.available!=='local'),hint=document.createElement('p');hint.className='meta';hint.textContent=mailImageText('Следующие 7 дней, пн–пт 09:00–18:00 по вашему времени.','Next 7 days, Mon–Fri 09:00–18:00 in your timezone.')+(unknown.length?mailImageText(' Занятость неизвестна: ',' Availability unknown: ')+unknown.map(u=>u.email).join(', '):'');host.append(hint);if(!users.some(u=>u.available==='local'))return;const slots=findCommonSlots(users,start,horizon,duration);for(const slot of slots){const choose=document.createElement('button');choose.type='button';choose.className='btn-secondary btn-sm';choose.textContent=new Date(slot).toLocaleString(lang==='en'?'en-GB':'ru-RU');choose.onclick=()=>{const local=value=>new Date(value-new Date(value).getTimezoneOffset()*60000).toISOString().slice(0,16);$('cal-start').value=local(slot);$('cal-end').value=local(slot+duration);loadCalFreeBusy()};host.append(choose)}if(!slots.length){const message=document.createElement('p');message.textContent=mailImageText('Общего свободного времени не найдено','No common available time found');host.append(message)}}catch(error){host.textContent=error.message}finally{button.disabled=false}};
}
mountCalendarPlanning();

function mountContactDesign(){
 const original=$('btn-contact-new'),head=$('contact-book-title')?.parentElement;if(original&&head&&!$('btn-contact-add-visible')){const button=document.createElement('button');button.type='button';button.id='btn-contact-add-visible';button.className='btn-spray btn-sm';button.textContent=mailImageText('+ Добавить контакт','+ Add contact');button.onclick=()=>original.click();head.insertBefore(button,$('btn-contacts-refresh'));}
}
mountContactDesign();

function mountDKIMGenerator(){
 const actions=$('settings-home')?.querySelector('.actions');if(!actions)return;
 const entry=document.createElement('button');entry.type='button';entry.className='btn-secondary';entry.textContent=mailImageText('DKIM: ключи и DNS','DKIM: keys and DNS');actions.prepend(entry);
 entry.onclick=()=>{
 const dialog=document.createElement('dialog');dialog.className='dkim-generator';
 const heading=document.createElement('h3');heading.className='heading';heading.textContent=entry.textContent;
 const intro=document.createElement('p');intro.className='meta';intro.textContent=mailImageText('Создайте RSA-ключ 2048 бит, скачайте закрытый ключ и опубликуйте TXT-запись. Новый ключ не заменяет действующий автоматически.','Generate a 2048-bit RSA key, download the private key and publish the TXT record. Existing signing keys are not replaced automatically.');
 const form=document.createElement('form'),domain=document.createElement('input'),selector=document.createElement('input');
 domain.className=selector.className='field-input';domain.required=selector.required=true;domain.placeholder='example.com';selector.value='tayga';selector.pattern='[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}';
 for(const [label,input] of [[mailImageText('Домен отправителя','Sending domain'),domain],[mailImageText('Селектор (имя ключа)','Selector (key name)'),selector]]){const field=document.createElement('label');field.className='field';field.textContent=label;field.append(input);form.append(field)}
 const generate=document.createElement('button');generate.type='submit';generate.className='btn-spray';generate.textContent=mailImageText('Сгенерировать ключ','Generate key');form.append(generate);
 const result=document.createElement('section'),status=document.createElement('p');status.className='msg';status.setAttribute('role','status');
 const close=document.createElement('button');close.type='button';close.className='btn-secondary';close.textContent=t('close');close.onclick=()=>dialog.close();dialog.append(heading,intro,form,status,result,close);document.body.append(dialog);dialog.showModal();domain.focus();dialog.addEventListener('close',()=>{result.replaceChildren();dialog.remove()},{once:true});
 form.onsubmit=async event=>{event.preventDefault();generate.disabled=true;status.textContent='';result.replaceChildren();try{let key=await api('/api/v1/admin/dkim/generate',{method:'POST',body:JSON.stringify({domain:domain.value,selector:selector.value})});if(!dialog.open)return;
 for(const [label,value] of [[mailImageText('TXT — полное имя записи','TXT — full record name'),key.dns_name],[mailImageText('TXT — значение записи','TXT — record value'),key.dns_value]]){const field=document.createElement('label');field.className='field';field.textContent=label;const input=document.createElement('textarea');input.className='field-input';input.readOnly=true;input.rows=value.length>100?4:1;input.value=value;const copy=document.createElement('button');copy.type='button';copy.className='btn-secondary btn-sm';copy.textContent=mailImageText('Копировать','Copy');copy.onclick=async()=>{try{await navigator.clipboard.writeText(value)}catch{input.select()}};field.append(input,copy);result.append(field)}
 const hint=document.createElement('p');hint.className='meta';hint.textContent=mailImageText('Тип DNS: TXT, TTL: 3600. Если панель DNS добавляет домен сама, укажите только '+key.selector+'._domainkey. Значение вставьте одной строкой: DNS-провайдер должен разбить длинную TXT-запись на части до 255 байт. Закрытый ключ в DNS не публикуется.','DNS type: TXT, TTL: 3600. If your DNS panel appends the domain, enter only '+key.selector+'._domainkey. Paste the value as one line; your DNS provider must split long TXT records into chunks of at most 255 bytes. Never publish the private key.');
 const download=document.createElement('button');download.type='button';download.className='btn-spray';download.textContent=mailImageText('Скачать закрытый ключ (.pem)','Download private key (.pem)');download.onclick=()=>{const url=URL.createObjectURL(new Blob([key.private_key],{type:'application/x-pem-file'}));const link=document.createElement('a');link.href=url;link.download=key.domain+'-'+key.selector+'.pem';link.click();setTimeout(()=>URL.revokeObjectURL(url),1000)};
 const setup=document.createElement('p');setup.className='meta';setup.textContent=mailImageText('Установите PEM на сервере с правами 0600 для пользователя службы. В «Сервер → SMTP → DKIM» задайте domain='+key.domain+', selector='+key.selector+' и private_key_file (путь к PEM). Включите enabled после публикации DNS и перезапустите службу. Скачайте ключ до закрытия окна: он не сохраняется в браузере.','Install the PEM on the server with mode 0600 for the service user. Set domain='+key.domain+', selector='+key.selector+' and private_key_file under Server → SMTP → DKIM. Enable signing after publishing DNS and restart the service. Download the key before closing: it is not persisted in the browser.');result.append(hint,download,setup);
 }catch(error){status.textContent=error.message}finally{generate.disabled=false}};
 };
}
mountDKIMGenerator();

function mountCalendarPropertyTabs(props){
 const body=calendarPropertiesDialog.querySelector('.calendar-properties-body');if(!body)return;
 const children=[...body.children],nav=document.createElement('nav');nav.className='calendar-property-tabs';nav.setAttribute('aria-label',mailImageText('Разделы свойств календаря','Calendar settings sections'));
 const groups=[{name:mailImageText('Основное','General'),items:children.slice(0,1)},{name:mailImageText('Доступ','Access'),items:children.slice(1,3)},{name:mailImageText('Ссылки','Links'),items:children.slice(3)}].filter(group=>group.items.length);
 groups.forEach((group,index)=>{const button=document.createElement('button');button.type='button';button.className='btn-secondary btn-sm';button.textContent=group.name;nav.append(button);button.onclick=()=>{groups.forEach((other,i)=>{nav.children[i].setAttribute('aria-pressed',String(i===index));other.items.forEach(item=>item.hidden=i!==index)})};});nav.firstElementChild?.click();
 body.before(nav);groups[0]?.items.forEach(item=>item.hidden=false);groups.slice(1).forEach(group=>group.items.forEach(item=>item.hidden=true));
 if(props.owned!==false){const button=document.createElement('button');button.type='button';button.className='btn-secondary btn-sm';const id=props.id||props.calendar?.id;button.textContent=mailImageText('Сделать календарём по умолчанию','Set as default calendar');button.disabled=id===calState.defaultCalendarID;button.onclick=async()=>{try{await api('/api/v1/calendar/default',{method:'PUT',body:JSON.stringify({calendar_id:id})});calState.defaultCalendarID=id;button.disabled=true;await refreshCalendar();}catch(error){setMsg($('cal-msg'),error.message,'err')}};groups[0]?.items[0].append(button);}
 if(props.busy_only){const note=document.createElement('p');note.className='meta';note.textContent=mailImageText('Персональный календарь: другим пользователям и по публичной ссылке показывается только занятость без названий и деталей.','Personal calendar: shared and public views show busy intervals without event titles or details.');groups[0].items[0].prepend(note);const write=$('calendar-access-rights')?.querySelector('[value=write]');if(write)write.remove();}
}

function updateCreateButton(app) {
 document.querySelectorAll('.mail-settings').forEach(settings=>{settings.hidden=app!==(settings.dataset.app||'mail');const menu=settings.querySelector('.create-fab-menu');if(menu)menu.hidden=true;settings.querySelector('button.mail-settings-toggle')?.setAttribute('aria-expanded','false');});
 document.getElementById('section-create')?.remove();
}

async function openMailboxAccess(ownerID='') {
 const dialog=document.createElement('dialog');dialog.className='document-preview delegation-dialog';dialog.setAttribute('aria-label',mailImageText('Делегирование почты и календаря','Mail and calendar delegation'));
 const header=document.createElement('header'),title=document.createElement('strong'),close=document.createElement('button');title.textContent=mailImageText('Делегирование','Delegation');close.type='button';close.className='btn-secondary';close.textContent='×';close.onclick=()=>dialog.close();header.append(title,close);
 const body=document.createElement('div');body.className='document-preview-content';const form=document.createElement('form'),email=document.createElement('input');email.type='email';email.required=true;email.setAttribute('aria-label',mailImageText('Сотрудник — адрес почты','Employee email address'));email.placeholder='user@example.com';email.className='field-input';const emailLabel=document.createElement('label');emailLabel.className='delegation-email';emailLabel.textContent=mailImageText('Сотрудник','Colleague');emailLabel.append(email);form.append(emailLabel);
 const fields=[['can_manage_mail',mailImageText('Управлять письмами (без права отправки)','Manage messages (sending is separate)')],['can_read',mailImageText('Читать письма','Read messages')],['can_send_as',mailImageText('Отправлять как владелец','Send as owner')],['can_send_on_behalf',mailImageText('Отправлять от имени владельца (видно секретаря)','Send on behalf (shows the assistant)')],['can_read_calendar',mailImageText('Просматривать календари','View calendars')],['can_manage_calendar',mailImageText('Создавать, переносить и отменять встречи руководителя','Create, reschedule and cancel owner meetings')],['can_respond_invites',mailImageText('Отвечать на приглашения за руководителя','Respond to invitations for the owner')]];
 const hint=document.createElement('p');hint.className='meta';hint.textContent=mailImageText('Права выдаются отдельно. Личный календарь не открывается делегату. Отзыв применяется при следующем запросе.','Permissions are separate. The personal calendar remains private. Revocation takes effect on the next request.');body.append(hint);
 const groups=Object.fromEntries(['mail','calendar'].map(key=>{const group=document.createElement('fieldset'),legend=document.createElement('legend');legend.textContent=mailImageText(key==='mail'?'Почта':'Календарь',key==='mail'?'Mail':'Calendar');group.append(legend);form.append(group);return [key,group]}));
 const checks={};for(const [key,label] of fields){const line=document.createElement('label'),input=document.createElement('input');input.type='checkbox';input.checked=key==='can_read';checks[key]=input;const caption=document.createElement('span');caption.textContent=label;line.append(input,caption);groups[key.includes('calendar')||key==='can_respond_invites'?'calendar':'mail'].append(line);}
 const reset=()=>{save.textContent=mailImageText('Предоставить доступ','Grant access');email.value='';email.readOnly=false;for(const key in checks)checks[key].checked=key==='can_read';};

 const save=document.createElement('button');save.type='submit';save.className='btn-spray';save.textContent=mailImageText('Предоставить доступ','Grant access');const actions=document.createElement('footer');actions.append(save);form.append(actions);const status=document.createElement('p'),list=document.createElement('div');status.setAttribute('role','status');list.className='delegation-list';body.append(form,status,list);dialog.append(header,body);document.body.append(dialog);dialog.addEventListener('close',()=>dialog.remove(),{once:true});dialog.showModal();
 const suffix=ownerID?'?owner_id='+encodeURIComponent(ownerID):'';
 const refresh=async()=>{const result=await api('/api/v1/mail/delegates'+suffix);list.replaceChildren();for(const item of result.delegates||[]){const row=document.createElement('div');row.className='delegation-member';const info=document.createElement('p');row.append(info);info.textContent=(item.email||item.delegate_id)+' · '+fields.filter(([key])=>item[key]).map(([,label])=>label).concat([item.ews_inbox_permission&&item.ews_inbox_permission!=='None'?'EWS Inbox: '+item.ews_inbox_permission:'',item.ews_calendar_permission&&item.ews_calendar_permission!=='None'?'EWS Calendar: '+item.ews_calendar_permission:'',item.ews_receive_meetings?mailImageText('копии приглашений','meeting copies'):''].filter(Boolean)).join(', ');const change=document.createElement('button');change.type='button';change.className='btn-secondary btn-sm';change.textContent=mailImageText('Изменить','Edit');change.onclick=()=>{email.value=item.email||'';email.readOnly=true;save.textContent=mailImageText('Сохранить права','Save permissions');for(const key in checks)checks[key].checked=!!item[key];email.focus();};const revoke=document.createElement('button');revoke.type='button';revoke.className='btn-secondary btn-sm';revoke.textContent=mailImageText('Отозвать','Revoke');revoke.onclick=async()=>{revoke.disabled=true;try{await api('/api/v1/mail/delegates/'+encodeURIComponent(item.delegate_id)+suffix,{method:'DELETE'});reset();await refresh();}catch(error){status.textContent=error.message}finally{revoke.disabled=false}};row.append(change,revoke);list.append(row);}};

 form.onsubmit=async event=>{event.preventDefault();save.disabled=true;try{const request={email:email.value};for(const key in checks)request[key]=checks[key].checked;await api('/api/v1/mail/delegates'+suffix,{method:'POST',body:JSON.stringify(request)});reset();await refresh();}catch(error){status.textContent=error.message}finally{save.disabled=false}};
 try{await refresh();}catch(error){status.textContent=error.message}
}
const mailboxAccessButton=document.createElement('button');mailboxAccessButton.type='button';mailboxAccessButton.className='btn-secondary btn-sm';mailboxAccessButton.textContent=mailImageText('Делегирование почты и календаря','Mail and calendar delegation');mailboxAccessButton.onclick=()=>openMailboxAccess();mountMailSettings();

function mountMailSettings(){
 const host=document.querySelector('.mail-folders');const folders=$('btn-mail-folders');if(!host||!folders)return;
 const root=document.createElement('div');root.className='mail-settings';
 const menu=document.createElement('div');menu.id='mail-settings-menu';menu.className='create-fab-menu';menu.hidden=true;
 folders.removeAttribute('class');mailboxAccessButton.removeAttribute('class');menu.append(folders,mailboxAccessButton);
 const button=document.createElement('button');button.type='button';button.className='mail-settings-toggle';button.innerHTML=designIcon('settings');button.title=mailImageText('Настройки почты','Mail settings');button.setAttribute('aria-label',button.title);button.setAttribute('aria-controls',menu.id);button.setAttribute('aria-expanded','false');
 const close=()=>{menu.hidden=true;button.setAttribute('aria-expanded','false')};
 button.onclick=()=>{menu.hidden=!menu.hidden;button.setAttribute('aria-expanded',String(!menu.hidden))};
 menu.addEventListener('click',event=>{if(event.target.closest('button'))close()});
 root.addEventListener('keydown',event=>{if(event.key==='Escape'){close();button.focus()}});
 document.addEventListener('click',event=>{if(!root.contains(event.target))close()});
 root.append(menu,button);$('app-mail').querySelector('.mail-list-toolbar').append(root);
}

function mountProfilePassword(){
 const host=$('profile-security');if(!host)return;const section=document.createElement('section');section.className='card';const title=document.createElement('h3');title.textContent=mailImageText('Смена пароля','Change password');const form=document.createElement('form');const fields=[];
 for(const [text,autocomplete] of [[mailImageText('Текущий пароль','Current password'),'current-password'],[mailImageText('Новый пароль','New password'),'new-password'],[mailImageText('Повторите новый пароль','Confirm new password'),'new-password']]){const label=document.createElement('label');label.className='field';label.textContent=text;const input=document.createElement('input');input.type='password';input.required=true;input.maxLength=256;input.autocomplete=autocomplete;input.className='field-input';label.append(input);form.append(label);fields.push(input);}
 const save=document.createElement('button');save.className='btn-spray';save.textContent=mailImageText('Сменить пароль','Change password');const status=document.createElement('p');status.setAttribute('role','status');form.append(save,status);section.append(title,form);host.prepend(section);
 form.onsubmit=async event=>{event.preventDefault();if(fields[1].value!==fields[2].value){status.textContent=mailImageText('Пароли не совпадают','Passwords do not match');return}save.disabled=true;try{await api('/api/v1/me/password',{method:'POST',body:JSON.stringify({current_password:fields[0].value,new_password:fields[1].value})});form.reset();forceLogin();}catch(error){status.textContent=error.message}finally{save.disabled=false}};
}
mountProfilePassword();

function renderCalendarMap(geo){
 document.getElementById('calendar-reader-map')?.remove();
 const parts=String(geo||'').split(';').map(Number);if(parts.length!==2||!parts.every(Number.isFinite)||Math.abs(parts[0])>90||Math.abs(parts[1])>180)return;
 const container=document.createElement('div');container.id='calendar-reader-map';
 const map=document.createElement('iframe');map.title=mailImageText('Место события на Яндекс Картах','Event location on Yandex Maps');map.loading='lazy';map.referrerPolicy='no-referrer';map.setAttribute('sandbox','allow-scripts allow-same-origin allow-popups');map.style.cssText='display:block;width:100%;height:240px;border:0;border-radius:12px';const point=parts[1]+','+parts[0];map.src='https://yandex.ru/map-widget/v1/?ll='+encodeURIComponent(point)+'&z=16&pt='+encodeURIComponent(point+',pm2rdm');container.append(map);$('cal-headers')?.after(container);
}

async function openFileAccess(path){return openFileCard(path)}

function avatarFallback(image,email='') {
 let fallback=image._initials;
 if(!fallback){fallback=document.createElement('span');fallback.className=image.className+' avatar-initials';image.after(fallback);image._initials=fallback;}
 const name=image.dataset.displayName || (!email ? state.me?.display_name : '');
 fallback.textContent=accountInitials(name,email||state.email);fallback.setAttribute('aria-label',name||email||state.email||'');
 image.hidden=true;fallback.hidden=false;
}
function clearAvatarImage(image) {
  image._avatarRequest = null;
  image.hidden = true;
  image.removeAttribute('src');
  if (image.dataset.blobURL) URL.revokeObjectURL(image.dataset.blobURL);
  delete image.dataset.blobURL;
}
async function loadAccountAvatar(image, email = '') {
  const login = state.login;
  const request = image._avatarRequest = Symbol();
  const current = () => state.login === login && image._avatarRequest === request;
  if (!image.dataset.blobURL) avatarFallback(image, email);
  let url;
  try {
    const response = await fetch('/api/v1/me/avatar' + (email ? '?email=' + encodeURIComponent(email) : ''),
      {headers: {Authorization: 'Bearer ' + state.tokens.access_token}});
    if (!current()) return;
    if (!response.ok) throw Error(response.statusText);
    const blob = await response.blob();
    if (!current()) return;
    // Keep the existing photo visible while validating the replacement.
    const preview = new Image();
    preview.src = url = URL.createObjectURL(blob);
    await preview.decode();
    if (!current()) return;
    if (image.dataset.blobURL) URL.revokeObjectURL(image.dataset.blobURL);
    image.src = image.dataset.blobURL = url;
    url = null;
    image.hidden = false;
    image._initials.hidden = true;
  } catch {
    if (!current()) return;
    clearAvatarImage(image);
    avatarFallback(image, email);
  } finally {
    if (url) URL.revokeObjectURL(url);
  }
  if (!email) renderAccountBadges(state.me?.display_name, state.email);
}
function renderSenderAvatar(from){const email=String(from||'').match(/[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}/i)?.[0];const host=$('mail-from');if(!host||!email)return;const image=document.createElement('img');image.className='account-avatar';image.alt='';image.hidden=true;image.dataset.displayName=String(from||'').replace(email,'');host.prepend(image);loadAccountAvatar(image,email);}
function mountProfileAvatar() {
  const host = $('profile-form');
  if (!host) return;
  const row = document.createElement('div');
  row.className = 'profile-avatar-controls';
  const image = document.createElement('img');
  image.id = 'profile-avatar';
  image.className = 'account-avatar profile-avatar';
  image.alt = mailImageText('Аватар', 'Avatar');
  image.hidden = true;
  const input = document.createElement('input');
  input.type = 'file';
  input.accept = 'image/png,image/jpeg';
  const label = document.createElement('label');
  label.textContent = mailImageText('Фото профиля', 'Profile photo');
  label.append(input);
  const remove = document.createElement('button');
  remove.type = 'button';
  remove.className = 'btn-secondary btn-sm';
  remove.textContent = mailImageText('Удалить своё фото', 'Remove custom photo');
  const status = document.createElement('p');
  status.setAttribute('role', 'status');
  row.append(image, label, remove, status);
  host.before(row);

  function reset() {
    clearAvatarImage(image);
    if (image._initials) image._initials.hidden = true;
    renderAccountBadges('', state.email);
    status.textContent = input.value = '';
    input.disabled = remove.disabled = false;
  }
  window.addEventListener('tms-products-session-ended', reset);
  window.addEventListener('tms-session-started', () => {
    reset();
    void loadAccountAvatar(image);
  });
  $('btn-refresh-me')?.addEventListener('click', () => loadAccountAvatar(image));

  async function changePhoto(file) {
    const login = state.login;
    const guard = () => { if (state.login !== login) throw Error('Account changed'); };
    input.disabled = remove.disabled = true;
    status.textContent = '';
    try {
      await api('/api/v1/me/avatar', file
        ? {method: 'PUT', headers: {'Content-Type': file.type}, body: file, _guard: guard}
        : {method: 'DELETE', _guard: guard});
      guard();
      // The server normalizes uploads and may return a directory photo after deletion.
      await loadAccountAvatar(image);
      guard();
      status.textContent = file ? mailImageText('Аватар сохранён', 'Avatar saved')
        : mailImageText('Свой аватар удалён', 'Custom avatar removed');
    } catch (error) {
      if (state.login === login) status.textContent = error.message;
    } finally {
      if (state.login === login) {
        input.disabled = remove.disabled = false;
        input.value = '';
      }
    }
  }
  input.onchange = () => { if (input.files?.[0]) return changePhoto(input.files[0]); };
  remove.onclick = () => changePhoto(null);
}
mountProfileAvatar();

// Shared, accessible browser for administrative connection records.
function enhanceConnectionTable(table) {
  table.querySelectorAll('th').forEach(cell => cell.setAttribute('scope','col'));
  const rows = Array.from(table.querySelectorAll('tr')).filter(row => row.querySelector('td'));
  const records = rows.filter(row => row.cells.length > 1);
  const labels = Array.from(table.querySelectorAll('th'), cell => cell.textContent);
  const wrapper = document.createElement('section'); wrapper.className = 'data-browser';
  const toolbar = document.createElement('div'); toolbar.className = 'data-toolbar';
  const search = document.createElement('input'); search.type = 'search'; search.className = 'field-input';
  search.placeholder = mailImageText('Поиск по пользователю, устройству или IP…', 'Search user, device or IP…');
  search.setAttribute('aria-label', mailImageText('Поиск в таблице', 'Search table'));
  const size = document.createElement('select'); size.className = 'field-input';
  size.setAttribute('aria-label', mailImageText('Строк на странице', 'Rows per page'));
  for (const value of [10,25,50,100]) { const option = new Option(String(value), String(value)); size.add(option); }
  const footer = document.createElement('div'); footer.className = 'data-pagination';
  const count = document.createElement('span'); count.setAttribute('role','status');
  const prev = document.createElement('button'), next = document.createElement('button');
  prev.textContent = '←'; next.textContent = '→';
  prev.setAttribute('aria-label', mailImageText('Предыдущая страница','Previous page'));
  next.setAttribute('aria-label', mailImageText('Следующая страница','Next page'));
  for (const button of [prev,next]) {button.type='button';button.className='btn-secondary action-icon';}
  toolbar.append(search,size); footer.append(count,prev,next);
  const scroll = document.createElement('div'); scroll.className='data-table-scroll';
  table.before(wrapper); scroll.append(table); wrapper.append(toolbar,scroll,footer);
  const empty = document.createElement('p'); empty.className='data-empty'; empty.textContent=mailImageText('Ничего не найдено','No results'); scroll.after(empty);
  let page=0;
  function render() {
    const query=search.value.trim().toLocaleLowerCase();
    const filtered=records.filter(row=>row.textContent.toLocaleLowerCase().includes(query));
    const limit=Number(size.value); page=Math.min(page,Math.max(0,Math.ceil(filtered.length/limit)-1));
    const visible=new Set(filtered.slice(page*limit,(page+1)*limit));
    rows.forEach(row=>{row.hidden=!visible.has(row)});
    empty.hidden=filtered.length>0;
    count.textContent=(filtered.length?page*limit+1:0)+'–'+Math.min((page+1)*limit,filtered.length)+' / '+filtered.length;
    prev.disabled=page===0; next.disabled=(page+1)*limit>=filtered.length;
  }
  function details(row) {
    const dialog=document.createElement('dialog'); dialog.className='document-preview record-dialog';
    const header=document.createElement('header'), title=document.createElement('strong'), close=document.createElement('button');
    title.textContent=row.cells[0].textContent; dialog.setAttribute('aria-label',title.textContent); close.type='button';close.className='btn-secondary action-icon';close.innerHTML=designIcon('close');close.setAttribute('aria-label',mailImageText('Закрыть','Close'));close.onclick=()=>dialog.close();header.append(title,close);
    const list=document.createElement('dl');list.className='record-details';
    Array.from(row.cells).forEach((cell,index)=>{if(cell.querySelector('button'))return;const dt=document.createElement('dt'),dd=document.createElement('dd');dt.textContent=labels[index]||'—';dd.textContent=cell.textContent;list.append(dt,dd)});
    dialog.append(header,list);document.body.append(dialog);dialog.addEventListener('close',()=>{dialog.remove();if(row.isConnected)row.focus()},{once:true});dialog.showModal();
  }
  for(const row of records){
    row.classList.add('data-row');row.tabIndex=0;row.setAttribute('aria-label',mailImageText('Подробнее: ','Details: ')+row.cells[0].textContent);
    row.onclick=event=>{if(!event.target.closest('button,a,input,select'))details(row)};
    row.onkeydown=event=>{if(event.target===row&&(event.key==='Enter'||event.key===' ')){event.preventDefault();details(row)}};
  }
  search.oninput=()=>{page=0;render()};size.onchange=()=>{page=0;render()};prev.onclick=()=>{page--;render()};next.onclick=()=>{page++;render()};render();
}

async function openAdminSessions(){
  const content=$('admin-session-content'),status=$('admin-session-status'),refresh=$('admin-session-refresh');
  const account=state.tokens?.access_token;
  refresh.onclick=()=>openAdminSessions();
  refresh.disabled=true;
  setMsg(status,'');
  try{
    const data=await api('/api/v1/admin/sessions');
    if(state.tokens?.access_token!==account||!state.me?.is_admin)return;
    const table=document.createElement('table');
    table.className='admin-users-table';
    const head=table.createTHead().insertRow();
    for(const name of [mailImageText('Пользователь','User'),mailImageText('Протокол','Protocol'),'IP',mailImageText('Клиент','Client'),mailImageText('Последняя активность','Last activity'),mailImageText('Действия','Actions')]){
      const heading=document.createElement('th');
      heading.textContent=name;
      head.append(heading);
    }
    const body=table.createTBody();
    for(const item of data.sessions||[]){
      const row=body.insertRow();
      for(const value of [item.email,item.protocol,item.address||'—',item.agent||'—',new Date(item.last_seen).toLocaleString()]) row.insertCell().textContent=value;
      const button=document.createElement('button');
      button.type='button';
      button.className='btn-secondary btn-sm';
      button.textContent=mailImageText('Завершить','End session');
      button.disabled=!!item.is_current;
      if(item.is_current)button.title=mailImageText('Текущая сессия','Current session');
      button.onclick=async()=>{
        if(!await askConfirm(mailImageText('Завершить эту сессию?','End this session?'),{danger:true}))return;
        button.disabled=true;
        try{
          await api('/api/v1/admin/sessions/'+encodeURIComponent(item.id),{method:'DELETE'});
          await openAdminSessions();
        }catch(error){setMsg(status,error.message,'err');button.disabled=false;}
      };
      row.insertCell().append(button);
    }
    content.replaceChildren(table);
    if(body.rows.length)enhanceConnectionTable(table);
    else setMsg(status,mailImageText('Активных сессий нет','No active sessions'));
  }catch(error){setMsg(status,error.message,'err');}
  finally{refresh.disabled=false;}
}

async function openAdminDevices(panel){
  const refresh=panel.querySelector('#admin-device-refresh');
  const archive=panel.querySelector('#admin-device-archive');
  const body=panel.querySelector('#admin-device-content');
  const status=panel.querySelector('#admin-device-status');
  const account=state.tokens?.access_token;
  let includeRetired=false;
  refresh.textContent=t('refresh');
  archive.textContent=mailImageText('Показать забытые','Show forgotten');
  const wipeLabel=value=>({none:mailImageText('Очистка не запрашивалась','No wipe requested'),pending:mailImageText('Очистка ожидает подключения','Wipe waiting for connection'),sent:mailImageText('Очистка отправлена, ждём подтверждения','Wipe sent, awaiting confirmation'),acknowledged:mailImageText('Клиент подтвердил очистку','Client acknowledged wipe'),cancelled:mailImageText('Неотправленная команда отменена','Unsent wipe cancelled')})[value]||value;
  const load=async()=>{
    const data=await api('/api/v1/admin/devices'+(includeRetired?'?include_retired=true':''));if(state.tokens?.access_token!==account||!state.me?.is_admin)return;body.replaceChildren();const table=document.createElement('table');table.className='admin-users-table device-table';
    const thead=document.createElement('thead'),headRow=document.createElement('tr');for(const label of [mailImageText('Пользователь','User'),mailImageText('Устройство / клиент','Device / client'),'IP',mailImageText('Последняя активность','Last activity'),mailImageText('Состояние','State'),mailImageText('Действия','Actions')]){const th=document.createElement('th');th.textContent=label;headRow.append(th);}thead.append(headRow);const tbody=document.createElement('tbody');table.append(thead,tbody);body.append(table);
    for(const item of data.devices||[]){
      const row=document.createElement('tr'),retired=!!item.retired_at;
      const stateLabel=retired?mailImageText('Забыто на сервере; ID заблокирован','Forgotten on server; ID blocked'):(item.blocked?mailImageText('Заблокировано','Blocked'):mailImageText('Разрешено','Allowed'));
      const cell=(className,primary,secondary)=>{
        const td=document.createElement('td');td.className=className;
        const main=document.createElement('span');main.className='device-cell-main';main.textContent=primary;td.append(main);
        if(secondary){const detail=document.createElement('span');detail.className='device-cell-detail';detail.textContent=secondary;td.append(detail);}
        row.append(td);return td;
      };
      cell('device-user',item.email);
      const device=cell('device-client',item.type||'—',item.agent||'');
      const id=document.createElement('span');id.className='device-cell-detail device-id';id.textContent=item.device_id;device.querySelector('.device-cell-main').after(id);
      cell('device-address',item.address||'—');
      const seen=new Date(item.last_seen);cell('device-seen',seen.toLocaleDateString(),seen.toLocaleTimeString());
      cell('device-state',stateLabel,wipeLabel(item.wipe_status)).dataset.state=retired?'retired':item.blocked?'blocked':'allowed';
      const actions=document.createElement('td');actions.className='device-actions';row.append(actions);
      const buttons=document.createElement('div');buttons.className='device-action-buttons';actions.append(buttons);
      const deviceActions=retired?[['restore',mailImageText('Восстановить запись','Restore registration')]]:[[item.blocked?'unblock':'block',item.blocked?mailImageText('Разрешить','Allow'):mailImageText('Заблокировать','Block')],['retire',mailImageText('Забыть на сервере','Forget on server')],['wipe_account',mailImageText('Очистить учётную запись на телефоне','Erase account on phone')],['cancel_wipe',mailImageText('Отменить неотправленную очистку','Cancel unsent wipe')]];for(const [action,label] of deviceActions){
        const button=document.createElement('button');button.type='button';button.className='btn-secondary action-icon';button.innerHTML=designIcon(({block:'lock',unblock:'unlock',retire:'archive',wipe_account:'wipe',cancel_wipe:'undo',restore:'restore'})[action]);button.title=label;button.setAttribute('aria-label',label);button.dataset.action=action;
        if(action==='wipe_account')button.disabled=!item.account_wipe_supported||['pending','sent','acknowledged'].includes(item.wipe_status);
        if(action==='cancel_wipe')button.disabled=item.wipe_status!=='pending';
        button.onclick=async()=>{
          let confirm='';if(action==='wipe_account'||action==='retire'||action==='restore'){
            const prompt=action==='restore'?mailImageText('Восстановить запись забытого устройства? Старая команда очистки не возобновится. Устройство останется заблокированным до отдельного разрешения; потребуется новая регистрация/синхронизация. Введите Device ID:','Restore the forgotten registration? Old wipe commands will not resume. It stays blocked until separately allowed and needs new provisioning/sync. Confirm Device ID:'):action==='retire'?mailImageText('Забыть устройство на сервере, сохранить блокировку его ID и убрать кэш синхронизации? Команда очистки телефона не отправляется. Для подтверждения введите Device ID:','Forget on server, keep its ID blocked and remove sync cache? No phone wipe is sent. Confirm Device ID:'):mailImageText('Очистка удалит данные этой учётной записи на телефоне при следующем подключении. Для подтверждения введите Device ID:','The client will erase this account on its next connection. Confirm Device ID:');
            confirm=await askPrompt(prompt,item.device_id);if(confirm!==item.device_id)return;
          }
          button.disabled=true;status.textContent='';try{const result=await api('/api/v1/admin/devices/'+encodeURIComponent(item.id),{method:'POST',body:JSON.stringify({action,confirm_device_id:confirm})});await load();status.textContent=action==='retire'?mailImageText('Устройство забыто на сервере. Старый ID заблокирован; команда очистки не отправлялась.','Device forgotten on server. Old ID blocked; no wipe sent.'):action==='restore'?mailImageText('Запись восстановлена. Доступ пока заблокирован — разрешите его отдельной кнопкой.','Registration restored. Access remains blocked until separately allowed.'):mailImageText('Настройка устройства обновлена.','Device setting updated.');}catch(error){status.textContent=error.message;button.disabled=false;}
        };buttons.append(button);
      }
      tbody.append(row);
    }
    if(!data.devices?.length){const row=document.createElement('tr'),cell=document.createElement('td');cell.colSpan=6;cell.textContent=mailImageText('Устройств в этом списке нет','No devices in this list');row.append(cell);tbody.append(row);}
    enhanceConnectionTable(table);const hint=document.createElement('p');hint.className='meta';hint.textContent=mailImageText('«Забыть на сервере» подходит для сброшенного или больше не используемого телефона. Очистка учётной записи — отдельная команда клиенту ActiveSync 16.1 после Provision; без подключения телефона она не выполнится.','Forget on server is for reset or unused phones. Account wipe is a separate command to a provisioned ActiveSync 16.1 client and requires that phone to connect.');body.append(hint);
  };
  const reload=async()=>{refresh.disabled=true;status.textContent='';try{await load();}catch(error){status.textContent=error.message;}finally{refresh.disabled=false;}};
  refresh.onclick=reload;archive.onclick=()=>{includeRetired=!includeRetired;archive.textContent=includeRetired?mailImageText('Скрыть забытые','Hide forgotten'):mailImageText('Показать забытые','Show forgotten');reload();};await reload();
}

async function openSharedFiles(){const dialog=document.createElement('dialog');dialog.className='document-preview';const header=document.createElement('header'),title=document.createElement('strong'),close=document.createElement('button');title.textContent=mailImageText('Доступные мне файлы','Shared with me');close.textContent='×';close.className='btn-secondary';close.onclick=()=>dialog.close();header.append(title,close);const body=document.createElement('div');body.className='document-preview-content';dialog.append(header,body);document.body.append(dialog);dialog.addEventListener('close',()=>dialog.remove(),{once:true});dialog.showModal();try{const data=await api('/api/v1/files/access?shared=1');for(const item of data.access||[]){const button=document.createElement('button');button.type='button';button.className='btn-secondary';button.textContent=item.path+' · '+item.rights;button.onclick=async()=>{filesState.ownerID=item.owner_id;filesState.sharedRoot=item.path;filesState.sharedRights=item.rights;filesState.listTarget=item.is_dir?'':item.path;filesState.path=item.path;filesState.selected=null;dialog.close();await refreshFiles();updateCreateButton('files')};body.append(button)}if(!data.access?.length)body.textContent=mailImageText('Общих файлов пока нет','No shared files yet')}catch(error){body.textContent=error.message}}
const sharedFilesButton=document.createElement('button');sharedFilesButton.type='button';sharedFilesButton.className='btn-secondary btn-sm';sharedFilesButton.textContent=mailImageText('Доступные мне','Shared with me');sharedFilesButton.onclick=openSharedFiles;$('btn-files-refresh')?.after(sharedFilesButton);const ownFilesButton=document.createElement('button');ownFilesButton.type='button';ownFilesButton.className='btn-secondary btn-sm';ownFilesButton.textContent=mailImageText('Мои файлы','My files');ownFilesButton.onclick=()=>{filesState.ownerID='';filesState.sharedRoot='';filesState.listTarget='';filesState.sharedRights='write';filesState.path='';filesState.selected=null;refreshFiles();updateCreateButton('files')};sharedFilesButton.after(ownFilesButton);

async function openUserRole(user){
 if(!user||!state.me?.is_global_admin)return;const dialog=document.createElement('dialog');dialog.className='document-preview user-role-dialog';const head=document.createElement('header'),title=document.createElement('strong'),close=document.createElement('button');title.textContent=mailImageText('Роль пользователя: ','User role: ')+user.email;close.type='button';close.className='btn-secondary action-icon';close.innerHTML=designIcon('close');close.setAttribute('aria-label',mailImageText('Закрыть','Close'));close.onclick=()=>dialog.close();head.append(title,close);
 const body=document.createElement('div');body.className='document-preview-content';const form=document.createElement('form'),select=document.createElement('select');select.className='field-input';select.setAttribute('aria-label',mailImageText('Роль','Role'));for(const [id,label] of [['',mailImageText('Пользователь','User')],['domain_admin',mailImageText('Администратор доменов','Domain administrator')],['tenant_admin',mailImageText('Администратор организации / тенанта пользователя','User organization / tenant administrator')],['global_admin',mailImageText('Глобальный администратор','Global administrator')]]){const option=document.createElement('option');option.value=id;option.textContent=label;select.append(option)}select.value=user.roles?.includes('global_admin')?'global_admin':user.roles?.includes('domain_admin')?'domain_admin':user.roles?.includes('tenant_admin')?'tenant_admin':'';form.append(select);
 const supervisorLabel = document.createElement('label');
 supervisorLabel.className = 'field-check';
 const supervisor = document.createElement('input');
 supervisor.type = 'checkbox';
 supervisor.checked = !!user.roles?.includes('sip_supervisor');
 supervisorLabel.append(supervisor, document.createTextNode(t('sip_supervisor_role')));
 form.append(supervisorLabel);
 const domains=document.createElement('fieldset');const legend=document.createElement('legend');legend.textContent=mailImageText('Домены, которыми можно управлять','Domains this administrator can manage');domains.append(legend);const hint=document.createElement('p');hint.className='meta';hint.textContent=mailImageText('Назначать роли может только глобальный администратор. Администратор домена управляет пользователями только отмеченных доменов.','Only a global administrator can assign roles. A domain administrator can manage users in the selected domains only.');const save=document.createElement('button');save.className='btn-spray';save.textContent=t('save');const status=document.createElement('p');status.setAttribute('role','status');form.append(domains,hint,save,status);body.append(form);dialog.append(head,body);document.body.append(dialog);dialog.onclose=()=>dialog.remove();dialog.showModal();const update=()=>domains.hidden=select.value!=='domain_admin';select.onchange=update;
 try{const tenants=await api('/api/v1/admin/tenants');for(const tenant of tenants.tenants||[]){const result=await api('/api/v1/admin/domains?tenant_id='+encodeURIComponent(tenant.id));for(const domain of result.domains||[]){const label=document.createElement('label'),input=document.createElement('input');input.type='checkbox';input.value=domain.id;input.checked=user.domain_ids?.length?user.domain_ids.includes(domain.id):domain.id===user.domain_id;label.append(input,document.createTextNode(' '+domain.name));domains.append(label)}}update()}catch(error){status.textContent=error.message;save.disabled=true}
 form.onsubmit=async event=>{event.preventDefault();const ids=[...domains.querySelectorAll('input:checked')].map(input=>input.value);if(select.value==='domain_admin'&&!ids.length){status.textContent=mailImageText('Выберите хотя бы один домен','Select at least one domain');return}save.disabled=true;try{await api('/api/v1/admin/users/'+encodeURIComponent(user.id),{method:'PATCH',body:JSON.stringify({roles:[select.value||'user',...(supervisor.checked?['sip_supervisor']:[])],domain_ids:select.value==='domain_admin'?ids:[]})});dialog.close();await loadMe();await refreshAdminUsers()}catch(error){status.textContent=error.message;save.disabled=false}};
}

function mountContactSettings(){
 const root=document.createElement('div');root.className='mail-settings';root.dataset.app='contacts';root.hidden=true;
 const menu=document.createElement('div');menu.className='create-fab-menu';menu.id='contact-settings-menu';menu.hidden=true;
 const button=document.createElement('button');button.type='button';button.className='mail-settings-toggle';button.innerHTML=designIcon('settings');button.title=mailImageText('Настройки контактов','Contact settings');button.setAttribute('aria-label',button.title);button.setAttribute('aria-controls',menu.id);button.setAttribute('aria-expanded','false');
 const close=()=>{menu.hidden=true;button.setAttribute('aria-expanded','false')};
 const refresh=document.createElement('button');refresh.type='button';refresh.textContent=mailImageText('Обновить адресные книги','Refresh address books');refresh.onclick=()=>{close();refreshContacts()};
 const exportButton=document.createElement('button');exportButton.type='button';exportButton.textContent=mailImageText('Экспорт выбранных контактов','Export selected contacts');exportButton.onclick=()=>{close();contactBulkAction('export')};
 const label=document.createElement('label');label.textContent=mailImageText('Порядок имени','Name order');label.htmlFor='contact-name-order';const order=document.createElement('select');order.id='contact-name-order';order.className='field-input field-input-sm';for(const [value,text] of [['first',mailImageText('Имя Фамилия','First Last')],['last',mailImageText('Фамилия Имя','Last First')]]){const option=document.createElement('option');option.value=value;option.textContent=text;order.append(option)}order.value=contactNameOrder();order.onchange=()=>{setContactNameOrder(order.value);close()};
 menu.append(label,order,refresh,exportButton);button.onclick=()=>{order.value=contactNameOrder();exportButton.disabled=!contactState.selected.size;menu.hidden=!menu.hidden;button.setAttribute('aria-expanded',String(!menu.hidden))};

 root.addEventListener('keydown',event=>{if(event.key==='Escape'){close();button.focus()}});document.addEventListener('click',event=>{if(!root.contains(event.target))close()});root.append(menu,button);$('contact-book-title').parentElement.append(root);
}
mountContactSettings();


const mailLabelColors={red:'#d85565',orange:'#dc894b',yellow:'#d0ad35',green:'#47996e',blue:'#568bd0',purple:'#9770c8'};
function mailMessageColor(message){
 const color=message.color||String(message.flags||'').split(/\s+/).find(flag=>flag.startsWith('$TaygaColor-'))?.slice(12);
 return Object.hasOwn(mailLabelColors,color)?color:'';
}
function mountMailLabels(messages){
 for(const message of messages){
  const row=$('mail-msg-list').querySelector('[data-msg="'+CSS.escape(message.id)+'"]')?.parentElement;if(!row)continue;
  const flag=document.createElement('button');flag.type='button';flag.className='mail-label-action mail-flag-toggle';
  const flagged=String(message.flags||'').split(/\s+/).some(value=>value.toLowerCase()==='\\flagged');
  flag.setAttribute('aria-pressed',String(flagged));flag.title=mailImageText(flagged?'Снять флажок':'Поставить флажок',flagged?'Remove flag':'Flag message');flag.setAttribute('aria-label',flag.title);flag.innerHTML='<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m12 2 3 6 7 1-5 5 1 7-6-3-6 3 1-7-5-5 7-1z"/></svg>';
  flag.onclick=async()=>{flag.disabled=true;try{await api('/api/v1/mail/messages/'+encodeURIComponent(message.id),{method:'PATCH',body:JSON.stringify({flagged:!flagged})});await refreshMailMessages()}catch(error){setMsg($('mail-msg'),error.message,'err');flag.disabled=false}};
  const color=document.createElement('button');color.type='button';color.className='mail-label-action mail-color-toggle';color.title=mailImageText('Цвет письма','Message color');color.setAttribute('aria-label',color.title);color.innerHTML='<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m3 12 9-9h8v8l-9 10z"/><circle cx="16" cy="7" r="1"/></svg>';color.onclick=()=>showMailColorPicker(message,color);row.append(flag,color);
 }
}
function showMailColorPicker(message,trigger){
 const dialog=document.createElement('dialog');dialog.className='mail-color-dialog';dialog.setAttribute('aria-label',mailImageText('Цвет письма','Message color'));
 const title=document.createElement('strong');title.textContent=mailImageText('Цвет письма','Message color');const colors=document.createElement('div');colors.className='mail-color-options';const status=document.createElement('p');status.setAttribute('role','status');
 const names={red:['Красный','Red'],orange:['Оранжевый','Orange'],yellow:['Жёлтый','Yellow'],green:['Зелёный','Green'],blue:['Синий','Blue'],purple:['Фиолетовый','Purple'],'':['Без цвета','No color']};
 for(const key of [...Object.keys(mailLabelColors),'']){const button=document.createElement('button');button.type='button';button.className='mail-color-option';button.title=mailImageText(...names[key]);button.setAttribute('aria-label',button.title);button.setAttribute('aria-pressed',String(mailMessageColor(message)===key));if(key){button.style.setProperty('--swatch',mailLabelColors[key]);button.innerHTML='<span aria-hidden="true"></span>'}else button.textContent='×';button.onclick=async()=>{colors.querySelectorAll('button').forEach(el=>el.disabled=true);try{await api('/api/v1/mail/messages/'+encodeURIComponent(message.id),{method:'PATCH',body:JSON.stringify({color:key})});dialog.close();await refreshMailMessages()}catch(error){status.textContent=error.message;colors.querySelectorAll('button').forEach(el=>el.disabled=false)}};colors.append(button)}
 const close=document.createElement('button');close.type='button';close.className='btn-secondary btn-sm';close.textContent=mailImageText('Закрыть','Close');close.onclick=()=>dialog.close();dialog.append(title,colors,status,close);dialog.onclose=()=>{dialog.remove();if(trigger.isConnected)trigger.focus()};document.body.append(dialog);dialog.showModal();
}

function mountSectionSettings(app,title,items){
 const root=document.createElement('div');root.className='mail-settings';root.dataset.app=app;root.hidden=true;
 const menu=document.createElement('div');menu.className='create-fab-menu';menu.id=app+'-settings-menu';menu.hidden=true;
 const button=document.createElement('button');button.type='button';button.className='mail-settings-toggle';button.innerHTML='<span aria-hidden="true">⚙</span>';button.title=title;button.setAttribute('aria-label',title);button.setAttribute('aria-controls',menu.id);button.setAttribute('aria-expanded','false');
 const close=()=>{menu.hidden=true;button.setAttribute('aria-expanded','false')};
 for(const item of items){
  const action=item.element||document.createElement('button');action.type='button';action.className='';
  if(item.label)action.textContent=item.label;
  if(item.run)action.onclick=()=>{close();item.run()};
  menu.append(action);
 }
 menu.addEventListener('click',event=>{if(event.target.closest('button'))close()});
 button.onclick=()=>{menu.hidden=!menu.hidden;button.setAttribute('aria-expanded',String(!menu.hidden))};
 root.addEventListener('keydown',event=>{if(event.key==='Escape'){close();button.focus()}});
 document.addEventListener('click',event=>{if(!root.contains(event.target))close()});root.append(menu,button);$('contact-book-title').parentElement.append(root);
}
mountSectionSettings('calendar',mailImageText('Настройки календаря','Calendar settings'),[
 {label:mailImageText('Добавить календарь','Add calendar'),run:()=>$('btn-cal-add')?.click()},
 {label:mailImageText('Внешние календари','External calendars'),run:()=>openCalendarSubscriptions()},
 {label:mailImageText('Приглашения','Invitations'),run:()=>$('btn-cal-invites')?.click()},
 {label:mailImageText('Обновить календари','Refresh calendars'),run:()=>$('btn-cal-refresh')?.click()}
]);
mountSectionSettings('files',mailImageText('Настройки файлов','File settings'),[
 {element:ownFilesButton},{element:sharedFilesButton},
 {label:mailImageText('Обновить файлы','Refresh files'),run:()=>$('btn-files-refresh')?.click()}
]);

mountSectionSettings('chat',mailImageText('Настройки чатов','Chat settings'),[
 {label:mailImageText('Обновить беседы','Refresh conversations'),run:()=>refreshChat()},
 {label:mailImageText('Мой профиль и аватар','My profile and avatar'),run:()=>showApp('profile')}
]);
function openDirectoryCreate(formID,title){
 const form=$(formID);if(!form)return;
 const parent=form.parentElement,next=form.nextSibling,hidden=form.classList.contains('hidden');
 const dialog=document.createElement('dialog');dialog.className='directory-create-dialog';const head=document.createElement('header'),name=document.createElement('strong'),close=document.createElement('button');name.textContent=title;close.type='button';close.className='btn-icon';close.innerHTML=designIcon('close');close.title=t('close');close.onclick=()=>dialog.close();head.append(name,close);dialog.append(head,form);form.classList.remove('hidden');document.body.append(dialog);dialog.onclose=()=>{parent.insertBefore(form,next);form.classList.toggle('hidden',hidden);dialog.remove()};dialog.showModal();form.querySelector('input')?.focus();
}
const directoryCreate=document.createElement('button');directoryCreate.id='btn-directory-create';directoryCreate.type='button';directoryCreate.hidden=true;directoryCreate.onclick=()=>{const level=tenantNav.level;openDirectoryCreate('form-create-'+({tenants:'tenant',domains:'domain',users:'user'}[level]||'user'),t({tenants:'tenants_new',domains:'domains_new',users:'users_create'}[level]||'users_create'))};$('view-account').append(directoryCreate);

const directoryResource=document.createElement('button');directoryResource.type='button';directoryResource.id='btn-directory-resource';directoryResource.hidden=true;directoryResource.onclick=()=>openDirectoryCreate('form-create-resource',t('resources_add'));$('view-account').append(directoryResource);

function confirmDKIMReplacement(){
 return new Promise(resolve=>{const dialog=document.createElement('dialog');dialog.className='directory-create-dialog dkim-confirm';const message=document.createElement('p');message.textContent='Заменить действующий ключ? После замены нужно обновить TXT-запись DNS.';const actions=document.createElement('div');actions.className='actions';for(const [label,value]of [['Отмена','cancel'],['Заменить ключ','replace']]){const button=document.createElement('button');button.type='button';button.className=value==='replace'?'btn-spray':'btn-secondary';button.textContent=label;button.onclick=()=>dialog.close(value);actions.append(button)}dialog.append(message,actions);document.body.append(dialog);dialog.addEventListener('close',()=>{resolve(dialog.returnValue==='replace');dialog.remove()},{once:true});dialog.showModal();actions.firstElementChild.focus()});
}
async function openDomainDKIM(){
 const dialog=document.createElement('dialog');dialog.className='document-preview dkim-generator';
 const header=document.createElement('header'),title=document.createElement('strong'),close=document.createElement('button');title.textContent='DKIM — '+mailImageText('домены, ключи и DNS','domains, keys and DNS');close.className='btn-secondary action-icon';close.innerHTML=designIcon('close');close.setAttribute('aria-label',t('close'));close.onclick=()=>dialog.close();header.append(title,close);
 const body=document.createElement('div');body.className='document-preview-content';const status=document.createElement('p');status.setAttribute('role','status');dialog.append(header,body,status);document.body.append(dialog);dialog.onclose=()=>dialog.remove();dialog.showModal();
 const load=async()=>{const data=await api('/api/v1/admin/dkim');body.replaceChildren();const table=document.createElement('table');table.className='admin-users-table';const row=document.createElement('tr');for(const label of ['Домен','Селектор','Подпись','Ключ / DNS']){const th=document.createElement('th');th.textContent=label;row.append(th)}table.append(row);body.append(table);
 for(const item of data.items||[]){const tr=document.createElement('tr');for(const value of [item.domain,item.selector||'—',item.enabled?'Включена':item.configured?'Выключена':'Нет ключа']){const td=document.createElement('td');td.textContent=value;tr.append(td)}const cell=document.createElement('td'),edit=document.createElement('button');edit.className='btn-secondary action-icon';edit.innerHTML=designIcon('key');edit.title='Ключ и DNS';edit.setAttribute('aria-label',edit.title+' — '+item.domain);cell.append(edit);{const download=document.createElement("button");download.dataset.dkimDownload="1";download.hidden=!item.configured;download.type="button";download.className="btn-secondary action-icon";download.innerHTML=designIcon("download");download.title="Скачать закрытый PEM";download.setAttribute("aria-label",download.title+" — "+item.domain);download.onclick=async()=>{try{const response=await fetch("/api/v1/admin/dkim?domain="+encodeURIComponent(item.domain),{headers:{Authorization:"Bearer "+state.tokens.access_token}});if(!response.ok)throw new Error("Не удалось получить PEM");const url=URL.createObjectURL(await response.blob()),link=document.createElement("a");link.href=url;link.download=item.domain+"-"+item.selector+".pem";link.click();setTimeout(()=>URL.revokeObjectURL(url),1000)}catch(error){status.textContent=error.message}};cell.append(download)}tr.append(cell);table.append(tr);
 edit.onclick=()=>{body.querySelector('.dkim-domain-form')?.remove();const form=document.createElement('form');form.className='dkim-domain-form';const heading=document.createElement('h3');heading.textContent=item.domain;form.append(heading);
 const selector=document.createElement('input');selector.value=item.selector||'mail';selector.required=true;selector.className='field-input';const pem=document.createElement('textarea');pem.rows=4;pem.className='field-input';pem.placeholder='-----BEGIN PRIVATE KEY-----';
 const enabled=document.createElement('input');enabled.type='checkbox';enabled.checked=!!item.enabled;
 for(const [name,input] of [['Селектор',selector],['Подписывать исходящие письма этого домена',enabled]]){const label=document.createElement('label');label.className='field';label.textContent=name;label.append(input);form.append(label)}
 const upload=document.createElement('input');upload.type='file';upload.accept='.pem';upload.setAttribute('aria-label','Импорт PEM файла');upload.onchange=async()=>{if(upload.files[0])pem.value=await upload.files[0].text()};const importKey=document.createElement('details'),importTitle=document.createElement('summary');importTitle.textContent='Импортировать существующий PEM';importKey.append(importTitle,pem,upload);form.append(importKey);
 const dns=document.createElement('div');const showDNS=value=>{dns.replaceChildren();for(const [label,text] of [['TXT — полное имя',value.dns_name],['TXT — значение',value.dns_value]]){if(!text)continue;const field=document.createElement('label');field.className='field';field.textContent=label;const input=document.createElement('textarea');input.className='field-input';input.readOnly=true;input.value=text;input.rows=text.length>100?4:1;field.append(input);dns.append(field)}const hint=document.createElement('p');hint.className='meta';hint.textContent='В DNS укажите тип TXT, TTL 3600. Если панель добавляет домен сама, имя: '+(value.selector||selector.value)+'._domainkey. PEM в DNS не публикуется. Включайте подпись после публикации TXT. Изменение применяется без перезапуска.';dns.append(hint)};showDNS(item);form.append(dns);
 const save=document.createElement('button'),generate=document.createElement('button');save.type=generate.type='button';save.className=generate.className='btn-spray';save.textContent='Сохранить привязку';generate.textContent='Создать новый ключ и привязать';const actions=document.createElement('div');actions.className='actions';actions.append(save,generate);form.append(actions);body.append(form);
 const submit=async make=>{if(!selector.reportValidity())return;if(make&&item.configured&&!await confirmDKIMReplacement())return;save.disabled=generate.disabled=true;try{const result=await api('/api/v1/admin/dkim',{method:'POST',body:JSON.stringify({domain:item.domain,selector:selector.value,private_key:make?'':pem.value,enabled:enabled.checked,generate:make})});pem.value='';showDNS(result);status.textContent='Ключ закреплён за '+item.domain;for(const [i,v]of [[1,result.selector],[2,result.enabled?'Включена':'Выключена']])tr.children[i].textContent=v;item.configured=true;tr.querySelector('[data-dkim-download]').hidden=false;item.selector=result.selector;item.enabled=result.enabled;item.dns_name=result.dns_name;item.dns_value=result.dns_value}catch(error){status.textContent=error.message}finally{save.disabled=generate.disabled=false}};save.onclick=()=>submit(false);generate.onclick=()=>submit(true);
 };
 }
 if(!data.items?.length){const p=document.createElement('p');p.textContent='Нет доступных доменов.';body.append(p)}
 };try{await load()}catch(error){status.textContent=error.message}
}
const dkimNav=document.createElement('button');dkimNav.type='button';dkimNav.className='nav-btn';dkimNav.textContent='DKIM — ключи и DNS';dkimNav.onclick=()=>{setNavOpen(false);openDomainDKIM()};$('nav-admin')?.append(dkimNav);

async function openRolesDirectory(){
 const dialog=document.createElement('dialog');dialog.className='document-preview';const header=document.createElement('header'),title=document.createElement('strong'),close=document.createElement('button');title.textContent='Роли и области администрирования';close.className='btn-secondary action-icon';close.innerHTML=designIcon('close');close.onclick=()=>dialog.close();close.setAttribute('aria-label',t('close'));header.append(title,close);const body=document.createElement('div');body.className='document-preview-content';dialog.append(header,body);document.body.append(dialog);dialog.onclose=()=>dialog.remove();dialog.showModal();
 try{const tenants=await api('/api/v1/admin/tenants');const hint=document.createElement('p');hint.className='meta';hint.textContent='В текущей модели организация — это тенант. Администратор организации управляет всеми её доменами, администратор домена — выбранными доменами, глобальный — всем сервером. Назначения меняет глобальный администратор.';body.append(hint);for(const tenant of tenants.tenants||[]){const heading=document.createElement('h3');heading.textContent=tenant.name;body.append(heading);const data=await api('/api/v1/admin/users?tenant_id='+encodeURIComponent(tenant.id));const table=document.createElement('table');table.className='admin-users-table';body.append(table);for(const user of data.users||[]){const row=document.createElement('tr');for(const value of [user.email,(user.roles||[]).join(', ')||'user']){const cell=document.createElement('td');cell.textContent=value;row.append(cell)}const cell=document.createElement('td'),button=document.createElement('button');button.className='btn-secondary action-icon';button.innerHTML=designIcon('shield');button.title='Назначить роль и область доступа';button.setAttribute('aria-label',button.title+' — '+user.email);button.disabled=!state.me?.is_global_admin;button.onclick=()=>openUserRole(user);cell.append(button);row.append(cell);table.append(row)}}}catch(error){const p=document.createElement('p');p.textContent=error.message;body.append(p)}
}
const rolesNav=document.createElement('button');rolesNav.type='button';rolesNav.className='nav-btn';rolesNav.textContent='Роли и права';rolesNav.onclick=()=>{setNavOpen(false);openRolesDirectory()};$('nav-admin')?.append(rolesNav);

async function openCalendarSubscriptions() {
 const words=mailImageText, endpoint='/api/v1/calendar/subscriptions', owner=state.me?.id;
 const make=(tag,cls='',text='')=>{
  const el=document.createElement(tag);el.className=cls;el.textContent=text;return el;
 };
 const button=(label,cls='btn-secondary')=>{
  const b=make('button',cls,label);b.type='button';return b;
 };
 const dialog=make('dialog','calendar-connections');
 const header=make('header'), title=make('h2','',words('Внешние календари','External calendars'));
 title.id='calendar-connections-title';dialog.setAttribute('aria-labelledby',title.id);
 const close=button('×','btn-secondary action-icon');
 close.setAttribute('aria-label',t('close'));close.onclick=()=>dialog.close();header.append(title,close);
 const hint=make('p','meta',words('Обновление каждые 15 минут. Если разрешить изменения, правки личных событий сразу отправляются на внешний сервер.','Updates every 15 minutes. Enable editing to send changes to personal events immediately.'));
 const list=make('div','connection-list'),form=make('form'),status=make('p','connection-status');
 status.setAttribute('role','status');
 const fields={};
 function field(key,label,type='text',full=false) {
  const wrap=make('label',full?'connection-wide':'',label);
  const el=make(type==='select'?'select':'input','field-input');
  if(type!=='select') el.type=type;
  el.name=key;wrap.append(el);form.append(wrap);fields[key]=el;return el;
 }
 const kind=field('kind',words('Источник','Source'),'select');
 kind.append(new Option('Exchange (EWS)','exchange'),new Option('Microsoft Graph','graph'),new Option('CalDAV','caldav'),new Option('iCalendar (.ics)','ical'));
 const auth=field('auth',words('Способ входа','Authentication'),'select');
 let providers={},flow='';
 const signIn=button(words('Войти через OAuth 2.0','Sign in with OAuth 2.0'),'btn-secondary connection-wide');form.append(signIn);
 const url=field('url',words('Адрес сервера или календаря','Server or calendar URL'),'url',true);
 url.required=true;url.autocomplete='off';
 const instructions=make('p','connection-wide meta');form.append(instructions);
 const user=field('username',words('Логин','Username')),password=field('password',words('Пароль или пароль приложения','Password or app password'),'password');
 user.autocomplete='off';password.autocomplete='new-password';
 const discover=button(words('Найти календари','Find calendars'));
 const collection=field('collection',words('Календарь на сервере','Remote calendar'),'select');
 form.insertBefore(discover,collection.parentElement);
 const name=field('display_name',words('Название в «Тайге»','Name in Tayga'),'text',true);
 name.required=true;name.maxLength=200;name.autocomplete='off';
 const editLabel=make('label','connection-wide connection-opt-in');
 const writable=make('input');writable.type='checkbox';writable.name='writable';
 editLabel.append(writable,words('Разрешить изменение личных событий на сервере','Allow changes to personal events on the server'));form.append(editLabel);
 const submit=button(words('Подключить','Connect'),'btn connection-wide');submit.type='submit';form.append(submit);
 function resetChoices() {
  collection.replaceChildren();
  collection.parentElement.hidden=true;
  status.textContent='';
 }
 function useOAuth(){return auth.value.startsWith('oauth:')}
 function sourceChanged(){
  auth.replaceChildren();
  if(kind.value!=='graph')auth.append(new Option('Basic · HTTPS','basic'));
  if(kind.value==='exchange')auth.append(new Option('Windows · NTLM','ntlm'));
  for(const [provider,type] of Object.entries(providers)){
   if(type===kind.value)auth.append(new Option('OAuth 2.0 · '+provider,'oauth:'+provider));
  }
  writable.checked=false;
  methodChanged();
 }
 function methodChanged(){
  flow='';
  user.value=password.value=url.value='';
  signIn.textContent=words('Войти через OAuth 2.0','Sign in with OAuth 2.0');
  resetChoices();
  const exchange=kind.value==='exchange',ics=kind.value==='ical';
  const oauth=useOAuth(),missing=kind.value==='graph'&&!oauth;
  auth.parentElement.hidden=auth.options.length<2 && !oauth;
  user.required=password.required=exchange && !oauth;
  url.required=!oauth && !missing;
  user.parentElement.hidden=password.parentElement.hidden=url.parentElement.hidden=oauth||missing;
  signIn.hidden=!oauth;
  editLabel.hidden=ics || missing;
  discover.hidden=ics || oauth || missing;
  submit.hidden=oauth || missing;
  if(missing){instructions.textContent=words('Администратору нужно настроить OAuth 2.0 для Microsoft Graph.','Ask your administrator to configure Microsoft Graph OAuth 2.0.');return}
  if(oauth){instructions.textContent=words('Войдите в открывшемся окне, затем выберите календарь.','Sign in in the new window, then select your calendar.');return}
  url.placeholder=exchange?'https://mail.example.org/EWS/Exchange.asmx':ics?'https://example.org/calendar.ics':'https://example.org/dav/';
  instructions.textContent=exchange
   ?words('Укажите HTTPS-адрес Exchange. По умолчанию откроется основной календарь. Для выбора другого нажмите «Найти календари».','Enter your Exchange HTTPS URL. The default calendar opens automatically. Choose “Find calendars” to select another.')
   :ics?words('Укажите ссылку HTTPS или webcal на файл .ics. Для открытой ссылки оставьте логин и пароль пустыми.','Enter an HTTPS or webcal link to an .ics file. Leave credentials blank for a public feed.')
   :words('Укажите адрес CalDAV и нажмите «Найти календари» или сразу вставьте адрес конкретного календаря. Для открытого календаря вход не нужен.','Enter a CalDAV endpoint and choose “Find calendars”, or paste a calendar collection URL. Public calendars require no login.');
 }
 kind.onchange=()=>{user.value=password.value=url.value='';sourceChanged()};
 auth.onchange=methodChanged;
 for(const el of [url,user,password]) el.addEventListener('input',resetChoices);
 sourceChanged();
 function payload(){
  const data=Object.fromEntries(Object.entries(fields).map(([k,el])=>[k,el.value]));
  if(useOAuth()){
   if(!flow)throw new Error(words('Сначала войдите через OAuth 2.0','Sign in with OAuth 2.0 first'));
   delete data.username;delete data.password;delete data.url;
   Object.assign(data,{flow,auth:'oauth2',provider:auth.value.slice(6)});
  }else if(kind.value!=='exchange')delete data.auth;
  if(kind.value==='graph' && !flow)throw new Error(words('Требуется OAuth 2.0','OAuth 2.0 required'));
  data.writable=writable.checked && kind.value!=='ical';
  if(collection.parentElement.hidden) delete data.collection;
  return JSON.stringify(data);
 }
 function guard(){
  if(!dialog.open || state.me?.id!==owner) throw new Error(t('session_expired'));
 }
 const request=(suffix='',opts={})=>api(endpoint+suffix,{...opts,_guard:guard});
 let busy=false;
 async function run(label,fn){
  if(busy)return;
  busy=true;status.textContent=label;status.classList.remove('err');
  const controls=[...form.elements,...list.querySelectorAll('button')];
  for(const el of controls)el.disabled=true;
  try {guard();await fn()}
  catch(e){status.textContent=e.message;status.classList.add('err')}
  finally {busy=false;for(const el of controls)el.disabled=false}
 }
 signIn.onclick=()=>{
  if(busy)return;
  const popup=window.open('about:blank','_blank','popup,width=560,height=760');
  if(!popup){status.textContent=words('Разрешите всплывающие окна для входа','Allow pop-ups to sign in');return}
  popup.opener=null;
  run(words('Ожидаем входа…','Waiting for sign-in…'),async()=>{
   const oauth=(action,data)=>api('/api/v1/calendar/oauth/'+action,{method:'POST',body:JSON.stringify(data),_guard:guard});
   try{
    const grant=await oauth('start',{provider:auth.value.slice(6)});
    guard();
    if(new URL(grant.url).protocol!=='https:')throw new Error('HTTPS required');
    popup.location.replace(grant.url);
    for(let i=0;i<300;i++){
     await new Promise(resolve=>setTimeout(resolve,2000));
     guard();
     const result=await oauth('status',{flow:grant.flow});
     if(result.failed)break;
     if(!result.ready)continue;
     guard();flow=grant.flow;
     discover.hidden=submit.hidden=false;signIn.hidden=true;
     instructions.textContent=words('Вход выполнен. Выберите календарь.','Signed in. Select your calendar.');
     await findCalendars();return;
    }
    throw new Error(words('Вход не завершён. Повторите попытку.','Sign-in incomplete. Try again.'));
   }finally{popup.close()}
  });
 };
 discover.onclick=()=>{
  if(![url,user,password].every(el=>el.reportValidity()))return;
  run(words('Ищем календари…','Finding calendars…'),findCalendars);
 };
 async function findCalendars(){
   const data=await request('?action=discover',{method:'POST',body:payload()});
   guard();resetChoices();
   for(const cal of data.calendars||[]) collection.append(new Option(cal.name||cal.id,cal.id));
   if(!collection.options.length){
    status.textContent=words('Календари не найдены. Проверьте адрес и права доступа.','No calendars found. Check the URL and permissions.');
    return;
   }
   collection.parentElement.hidden=false;
   status.textContent=words('Выберите календарь и укажите название.','Select a calendar and enter a name.');
 }
 const labels={graph:'Microsoft Graph',exchange:'Exchange',caldav:'CalDAV',ical:'iCalendar'};
 async function render(){
  const data=await request();guard();list.replaceChildren();
  if(JSON.stringify(data.oauth||{})!==JSON.stringify(providers)){
   providers=data.oauth||{};sourceChanged();
  }
  for(const cal of data.calendars||[]){
   const row=make('div','connection-row'),info=make('div'),actions=make('div','connection-actions');
   const updated=new Date(cal.updated_at).toLocaleString();
   info.append(make('strong','',cal.display_name),make('p','meta',(labels[cal.kind]||cal.kind)+' · '+words('Обновлено ','Updated ')+updated));
   if(cal.error)info.append(make('p','err',words('Показана последняя копия. ','Showing last snapshot. ')+cal.error));
   const refresh=button(words('Обновить','Refresh'),'btn-secondary btn-sm'),remove=button(words('Отключить','Disconnect'),'btn-secondary btn-sm');
   refresh.onclick=()=>run(words('Обновляем…','Refreshing…'),async()=>{
    try {await request('?action=refresh&id='+encodeURIComponent(cal.id),{method:'POST'})}
    finally {await render();await refreshCalendar()}
    status.textContent=words('Календарь обновлён','Calendar updated');
   });
   const buttons=[refresh,remove];
   if(cal.kind!=='ical'){
    const access=button(cal.writable?words('Только чтение','Make read-only'):words('Разрешить изменения','Enable editing'),'btn-secondary btn-sm');
    info.append(make('p','meta',cal.writable?words('Двусторонняя синхронизация','Two-way sync'):words('Только чтение','Read only')));
    access.onclick=()=>run(words('Сохраняем…','Saving…'),async()=>{
     await request('?action=access&id='+encodeURIComponent(cal.id),{method:'POST',body:JSON.stringify({writable:!cal.writable})});
     await render();await refreshCalendar();status.textContent=words('Настройки обновлены','Settings updated');
    });
    buttons.unshift(access);
   }
   remove.onclick=()=>{
    const prompt=make('p','meta',words('Отключить в «Тайге»? На сервере события сохранятся.','Disconnect from Tayga? Remote events will be kept.'));
    const cancel=button(words('Отмена','Cancel'),'btn-secondary btn-sm');
    const confirm=button(words('Отключить','Disconnect'),'btn btn-sm');
    cancel.onclick=()=>{prompt.remove();actions.replaceChildren(...buttons);remove.focus()};
    confirm.onclick=()=>run(words('Отключаем…','Disconnecting…'),async()=>{
     await request('?id='+encodeURIComponent(cal.id),{method:'DELETE'});
     await render();await refreshCalendar();status.textContent=words('Календарь отключён','Calendar disconnected');
    });
    info.append(prompt);actions.replaceChildren(cancel,confirm);cancel.focus();
   };
   actions.append(...buttons);row.append(info,actions);list.append(row);
  }
 }
 form.onsubmit=event=>{
  event.preventDefault();
  run(words('Загружаем календарь…','Loading calendar…'),async()=>{
   try{await request('',{method:'POST',body:payload()})}
   finally{if(useOAuth())methodChanged()}
   guard();password.value=user.value=name.value=url.value='';writable.checked=false;resetChoices();
   await render();await refreshCalendar();
   status.textContent=words('Календарь подключён','Calendar connected');
  });
 };
 dialog.append(header,hint,list,form,status);document.body.append(dialog);
 dialog.addEventListener('close',()=>{password.value=user.value=url.value='';dialog.remove()},{once:true});
 dialog.showModal();
 await run('',render);
}

async function writeRemoteEvent(calendar,event,fields,owner){
 const guard=()=>{
  if(!owner || state.me?.id!==owner)throw new Error(t('session_expired'));
  const current=calState.calendars.find(c=>c.id===calendar.id);
  if(!current?.external || !current.writable || (event && (!event.etag || event.calendar_id!==current.id)))throw new Error(t('cal_readonly'));
 };
 guard();
 const path='/api/v1/calendar/subscriptions/'+encodeURIComponent(calendar.id)+'/events'+(event?'/'+encodeURIComponent(event.id):'');
 try{
  return await api(path,{method:event?(fields?'PUT':'DELETE'):'POST',headers:event?{'If-Match':event.etag}:{},body:fields?JSON.stringify(fields):undefined,_guard:guard});
 }catch(err){
  if(err.status===412)throw new Error(mailImageText('Событие изменилось. Нажмите «Обновить» во внешних календарях и откройте его заново.','Event changed. Refresh the external calendar and reopen the event.'));
  throw err;
 }
}

async function finishRemoteChange(result,owner){
 if(state.me?.id!==owner)return;
 calState.eventID='';
 await refreshCalendar();
 if(result?.refresh_pending && state.me?.id===owner)setMsg($('cal-load-msg'),mailImageText('Изменение принято. Обновите календарь позже, повторять сохранение не нужно.','Saved remotely. Refresh later without saving again.'),'err');
}

function openRemoteCalendarEvent(calendar,event,day,hour){
 const owner=state.me?.id,words=mailImageText;
 const dialog=document.createElement('dialog');dialog.className='calendar-connections';
 const form=document.createElement('form'),status=document.createElement('p');
 status.setAttribute('role','status');status.className='connection-status err';
 const heading=document.createElement('h2');
 heading.textContent=event?.remote_occurrence?words('Изменить одно повторение','Edit one occurrence'):event?words('Изменить событие','Edit event'):words('Новое событие','New event');
 dialog.setAttribute('aria-label',heading.textContent);
 const hint=document.createElement('p');hint.className='meta';
 hint.textContent=words('Изменения будут отправлены во внешний календарь «','Changes will be sent to “')+calendar.display_name+words('».','”.');
 const field=(key,label,type='text',value='',wide=true)=>{
  const wrap=document.createElement('label');wrap.textContent=label;
  if(wide)wrap.className='connection-wide';
  const input=document.createElement('input');input.name=key;input.type=type;
  if(type==='checkbox')wrap.classList.add('connection-opt-in');
  else{input.className='field-input';input.value=value;input.autocomplete='off'}
  wrap.append(input);form.append(wrap);return input;
 };
 const summary=field('summary',words('Название','Title'),'text',event?.summary||'');summary.required=true;
 const location=field('location',words('Место','Location'),'text',event?.location||'');
 const description=(!event || calendar.kind==='caldav')?field('description',words('Описание','Description'),'text',event?.description||''):null;
 const all=field('all_day',words('Весь день','All day'),'checkbox');all.checked=!!event?.all_day;
 const start=field('start',words('Начало','Start'),'datetime-local','',false);
 const end=field('end',words('Окончание','End'),'datetime-local','',false);
 start.required=end.required=true;
 const seed=event?.start||day+'T'+String(hour).padStart(2,'0')+':00';
 const initialEnd=event?.end||new Date(new Date(seed).getTime()+3600000).toISOString();
 function dates(from,to){
  start.type=end.type=all.checked?'date':'datetime-local';
  if(all.checked){
   start.value=from.slice(0,10);end.value=to.slice(0,10);
   if(end.value<=start.value)end.value=new Date(Date.parse(start.value)+86400000).toISOString().slice(0,10);
  }else{
   start.value=calendarLocalInput(from);end.value=calendarLocalInput(to);
  }
  end.parentNode.firstChild.textContent=all.checked?words('Окончание (не включительно)','End (exclusive)'):words('Окончание','End');
 }
 dates(seed,initialEnd);
 all.onchange=()=>{
  if(!start.value || !end.value){dates(seed,initialEnd);return}
  if(all.checked)dates(start.value,end.value);
  else dates(start.value+'T10:00',end.value+'T10:00');
 };
 const cancel=document.createElement('button'),save=document.createElement('button');
 cancel.type='button';cancel.textContent=words('Отмена','Cancel');cancel.className='btn-secondary';cancel.onclick=()=>dialog.close();
 save.type='submit';save.className='btn';save.textContent=words('Сохранить на сервере','Save on server');
 form.append(cancel,save);dialog.append(heading,hint,form,status);document.body.append(dialog);
 dialog.oncancel=e=>{if(save.disabled)e.preventDefault()};
 dialog.onclose=()=>dialog.remove();
 form.onsubmit=async e=>{
  e.preventDefault();
  if(save.disabled)return;
  const from=new Date(start.value),to=new Date(end.value);
  if(!summary.value.trim() || !(to>from)){status.textContent=words('Проверьте название и время события','Check the event title and time');return}
  const fields={summary:summary.value.trim(),location:location.value,start:from.toISOString(),end:to.toISOString(),all_day:all.checked};
  if(description && (!event || description.value!==event.description))fields.description=description.value;
  for(const el of form.elements)el.disabled=true;
  status.textContent='';
  try{
   const result=await writeRemoteEvent(calendar,event,fields,owner);
   dialog.close();
   await finishRemoteChange(result,owner);
  }catch(err){
   status.textContent=err.message;
   for(const el of form.elements)el.disabled=false;
  }
 };
 dialog.showModal();summary.focus();
}
