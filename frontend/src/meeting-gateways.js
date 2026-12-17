// SPDX-License-Identifier: Apache-2.0
(() => {
  const endpoint = '/api/v1/admin/vks/gateways';
  const text = (ru, en) => mailImageText(ru, en);
  const el = (tag, cls, label) => {
    const node = document.createElement(tag);
    if (cls) node.className = cls;
    if (label) node.textContent = label;
    return node;
  };
  function button(label, fn, primary = false) {
    const b = el('button', primary ? 'btn-primary btn-sm' : 'btn-secondary btn-sm', label);
    b.type = 'button';
    b.onclick = fn;
    return b;
  }
  function field(row, label, value = '', type = 'text', placeholder = '') {
    const box = el('label', type === 'checkbox' ? 'field-check' : 'field-label');
    const input = el('input', type === 'checkbox' ? '' : 'field-input');
    input.type = type;
    input.autocomplete = type === 'password' ? 'new-password' : 'off';
    input.placeholder = placeholder;
    if (type === 'checkbox') {
      input.checked = !!value;
      box.append(input, el('span', '', label));
    } else {
      input.value = value;
      box.append(el('span', '', label), input);
    }
    row.append(box);
    return input;
  }
  function required(input, pattern) {
    input.required = true;
    if (pattern) input.pattern = pattern;
    return input;
  }
  const main = () => $('sfu-gateways');
  let generation = 0;
  let editor, feedback, secret;
  function reset() {
    generation++;
    const host = main();
    if (host) { host.replaceChildren(); host.hidden = true; }
    editor = feedback = secret = null;
  }
  window.addEventListener('tms-products-session-ended', reset);
  window.addEventListener('pagehide', reset);

  async function refresh() {
    reset();
    const host = main();
    if (!host || !state.me?.is_global_admin) return;
    const owner = state.me.id, epoch = generation;
    const valid = () => epoch === generation && state.me?.id === owner && state.me?.is_global_admin;
    const guard = () => { if (!valid()) throw new Error('Session changed'); };
    host.hidden = false;
    const head = el('header', 'communications-section-head');
    const actions = el('div', 'communications-actions');
    const listing = el('div', 'gateway-list');
    head.append(el('h4', '', text('Шлюзы SIP и H.323', 'SIP and H.323 gateways')), actions);
    feedback = el('p', 'msg');
    feedback.setAttribute('role','status');
    secret = el('div', 'gateway-key');
    editor = el('div');
    host.append(head, feedback, secret, listing, editor);
    actions.append(button(text('Обновить','Refresh'),refresh),
      button(text('Добавить шлюз','Add gateway'), () => edit(null,save), true));
    function status(message, error = false) {
      if (valid()) setMsg(feedback,message,error ? 'err' : 'ok');
    }
    async function list() {
      const result = await api(endpoint, {_guard:guard});
      if (!valid()) return;
      const labels = {ready:text('Работает','Ready'), offline:text('Нет связи','Offline'),
        disabled:text('Отключён','Disabled'), applying:text('Применение','Applying'), error:text('Ошибка настройки','Configuration error')};
      listing.replaceChildren();
      for (const {policy:p,status:phase} of result.gateways.sort((a,b) => a.policy.name.localeCompare(b.policy.name))) {
        const card = el('article','gateway-card');
        const info = el('div');
        info.append(el('strong','',p.name), el('p','meta',[p.protocol === 'sip' ? 'SIP' : 'H.323',p.id,
          (p.routes||[]).filter(r=>r.enabled).map(r=>r.number).join(' · ') || text('Нет активных номеров','No active numbers')].join(' · ')));
        const badge = el('span','gateway-state',labels[phase] || labels.offline);
        badge.dataset.phase = phase;
        card.append(info,badge,button(text('Настроить','Configure'),()=>edit(p,save)));
        listing.append(card);
      }
      if (!listing.childElementCount) listing.append(el('p','meta',text('Добавьте шлюз и свяжите его локальные линии с комнатами.','Add a gateway to map local lines to meeting rooms.')));
    }
    async function save(payload, form) {
      if (!valid()) return;
      form.inert = true;
      status(text('Сохранение…','Saving…'));
      try {
        const result = await api(endpoint,{method:'PUT',body:JSON.stringify(payload),_guard:guard});
        if (!valid()) return;
        editor.replaceChildren();
        secret.replaceChildren();
        if (result.key) {
          secret.append(el('strong','',text('Сохраните ключ на узле шлюза. Повторно он не отображается.','Save this one-time key on the gateway host.')));
          const key = field(secret,text('Ключ агента','Agent key'),result.key,'password');
          key.readOnly = true;
          secret.append(button(text('Скопировать','Copy'),async()=>{
            try { await navigator.clipboard.writeText(key.value); status(text('Ключ скопирован','Key copied')); }
            catch { key.type='text'; key.select(); }
          }),button(text('Закрыть','Close'),()=>secret.replaceChildren()));
        }
        status(text('Изменения сохранены','Changes saved'));
        await list();
      } catch(e) {
        status(e.status===409 ? text('Настройки изменились. Обновите список.','Settings changed. Refresh the list.') :
          e.status===422 ? text('Проверьте код комнаты Тайги. Поддерживаются обычные встречи SFU.','Check the room ID. Use a standard SFU meeting.') :
          text('Проверьте номера, PIN, адреса и доступность сервера.','Check numbers, PINs, addresses and server availability.'),true);
      } finally { form.inert = false; }
    }
    try { await list(); } catch { status(text('Не удалось получить список шлюзов','Could not load gateways'),true); }
  }

  function edit(p,save) {
    const form = el('form','gateway-form');
    editor.replaceChildren(form);
    const top = el('div','gateway-grid');
    const id = required(field(top,'ID',p?.id,'text','office-1'),'[A-Za-z][A-Za-z0-9_\\-]{0,31}');
    id.readOnly = !!p;
    const name = required(field(top,text('Название','Name'),p?.name));
    name.maxLength=80;
    const protocol = el('select','field-input');
    protocol.append(new Option('SIP','sip'),new Option('H.323','h323'));
    protocol.value = p?.protocol || 'sip';
    protocol.disabled = !!p;
    const kind = el('label','field-label',text('Протокол','Protocol'));
    kind.append(protocol);top.append(kind);
    const enabled = field(top,text('Включён','Enabled'),p?.enabled ?? true,'checkbox');
    const sip = el('div','gateway-grid');
    const entry = field(sip,text('Общий номер входа по DTMF','DTMF access number'),p?.entry,'tel','7900');
    entry.pattern='[0-9]{1,15}';
    sip.append(el('p','meta',text('После ответа наберите номер конференции, #, PIN и #. Клавиша * начинает ввод заново.','After answer, enter the conference number, #, PIN and #. Press * to restart.')));
    const routes = el('div','gateway-list');
    const readRoutes = new Map(), readPeers = new Map();
    function rowFor(host,map) {
      const row = el('div','gateway-grid gateway-row');
      row.append(button(text('Убрать','Remove'),()=>{row.remove();map.delete(row);}));
      host.append(row);
      return row;
    }
    function addRoute(r={}) {
      const row=rowFor(routes,readRoutes);
      row.classList.add("gateway-route");
      const n=required(field(row,text('Номер линии','Line number'),r.number,'tel','7001'),'[0-9]{1,15}');
      const room=required(field(row,text('Код комнаты или ссылка','Room ID or link'),r.room,'text','tms-…'));
      room.onchange=()=>{
        try {
          const u=new URL(room.value);
          if (u.origin===location.origin && u.searchParams.has('room')) room.value=u.searchParams.get('room');
        } catch { /* a room ID */ }
      };
      const active=field(row,text('Активна','Enabled'),r.enabled ?? true,'checkbox');
      const video=field(row,text('Видео','Video'),r.video ?? true,'checkbox');
      const extra=el('div','gateway-grid gateway-sip');
      const targets=field(row,text('Кому можно звонить из встречи','Allowed dial-out targets'),r.targets?.join(', '),'text','203@pbx.example, 204@pbx.example');
      const protect=field(extra,text('Только по PIN','Require PIN'),r.protected,'checkbox');
      const pin=field(extra,text('PIN от 4 до 12 цифр','PIN of 4 to 12 digits'),'','password',r.protected?text('Оставить прежний','Keep existing'):'');
      pin.inputMode='numeric';pin.pattern='[0-9]{4,12}';
      const sync=()=>{
        const isSIP=protocol.value==='sip';
        extra.hidden=!isSIP;
        targets.placeholder=isSIP?'203@pbx.example, 204@pbx.example':'8201@10.0.0.21, 8202@10.0.0.22';
        targets.parentElement.querySelector('span').textContent=isSIP
          ? text('Кому можно звонить из встречи','Allowed dial-out targets')
          : text('Терминалы H.323 (номер@внутренний IPv4)','H.323 terminals (number@private IPv4)');
        pin.disabled=!isSIP||!protect.checked;
        pin.required=!pin.disabled && (!r.protected||room.value!==r.room||n.value!==r.number);
        const requiresVideo=!isSIP && !!targets.value.trim();
        video.disabled=requiresVideo||(!pin.disabled&&!targets.value.trim());
        video.nextElementSibling.textContent=pin.disabled ? text('Видео','Video') : text('Видео для исходящих','Outbound video');
        if (video.disabled) video.checked=requiresVideo;
      };
      protect.onchange=sync;targets.oninput=sync;
      room.addEventListener('change',sync);n.oninput=sync;
      row.append(extra);sync();
      readRoutes.set(row,{sync,read:()=>({number:n.value,room:room.value.trim(),enabled:active.checked,video:video.checked,
        targets:targets.value.split(/[,\s]+/).filter(Boolean), protected:!pin.disabled,pin:pin.disabled?'':pin.value})});
    }
    const h323=el('div','gateway-list'),neighbors=el('div','gateway-list');
    const gk=field(h323,text('Включить GNU Gatekeeper','Enable GNU Gatekeeper'),p?.gatekeeper,'checkbox');
    function addPeer(n={}) {
      const row=rowFor(neighbors,readPeers);
      const key=required(field(row,'ID GateKeeper',n.id));
      const host=required(field(row,text('Частный IPv4','Private IPv4'),n.host,'text','10.20.0.2'));
      const send=required(field(row,text('Исходящий префикс','Send prefix'),n.send,'tel','80'),'[0-9]{1,15}');
      const accept=required(field(row,text('Входящий префикс','Accept prefix'),n.accept,'tel','70'),'[0-9]{1,15}');
      readPeers.set(row,()=>({id:key.value,host:host.value,send:send.value,accept:accept.value}));
    }
    h323.append(neighbors,button(text('Добавить соседний GateKeeper','Add neighbor'),()=>addPeer()));
    form.append(top,sip,el('h5','',text('Маршруты','Routes')),
      el('p','meta',text('Номер должен совпадать с локальной линией шлюза. Пригласите её служебную запись во встречу.','Use a line configured on the gateway. Invite its service account to the meeting.')),
      routes,button(text('Добавить маршрут','Add route'),()=>addRoute()),h323);
    for(const r of p?.routes||[])addRoute(r);
    for(const n of p?.neighbors||[])addPeer(n);
    protocol.onchange=()=>{
      sip.hidden=protocol.value!=='sip';h323.hidden=!sip.hidden;
      entry.disabled=sip.hidden;
      h323.querySelectorAll('input').forEach(x=>x.disabled=h323.hidden);
      for(const row of readRoutes.values())row.sync();
    };
    protocol.onchange();
    const tools=el('div','communications-actions');
    const submit=el('button','btn-primary',text('Сохранить','Save'));submit.type='submit';
    tools.append(submit,button(text('Отмена','Cancel'),()=>editor.replaceChildren()));
    const rotate=p && field(tools,text('Сменить ключ агента','Rotate agent key'),false,'checkbox');
    if(p) tools.append(button(text('Удалить шлюз','Delete gateway'),()=>{
      if(confirm(text('Удалить настройки шлюза и отозвать его ключ?','Remove this gateway and revoke its key?'))) save({policy:{id:p.id,revision:p.revision},delete:true},form);
    }));
    form.append(tools);
    form.onsubmit=e=>{
      e.preventDefault();
      const policy={id:id.value,name:name.value.trim(),protocol:protocol.value,revision:p?.revision||0,enabled:enabled.checked,
        entry:entry.disabled?'':entry.value,routes:[...readRoutes.values()].map(x=>x.read()),gatekeeper:!h323.hidden&&gk.checked,
        neighbors:h323.hidden?[]:[...readPeers.values()].map(read=>read())};
      if(policy.routes.some(r=>r.protected)&&!policy.entry){entry.focus();setMsg(feedback,text('Укажите общий номер входа','Set the access number'),'err');return;}
      if(rotate?.checked&&!confirm(text('Действующий ключ перестанет работать. Продолжить?','The current key will stop working. Continue?')))return;
      save({policy,rotate:!!rotate?.checked},form);
    };
    (p?name:id).focus();
  }

  function dialer(current) {
    const panel=el('details','meeting-options meeting-dialer');
    const body=el('div','meeting-option-body');
    const status=el('p','msg');status.setAttribute('role','status');
    const controls=el('div','communications-actions');
    const destinations=el('select','field-input');
    destinations.setAttribute('aria-label',text('Адрес SIP или H.323','SIP or H.323 address'));
    const calls=el('div','gateway-list');
    const labels={queued:text('В очереди','Queued'),calling:text('Вызов','Calling'),connected:text('На связи','Connected'),
      stopping:text('Завершение','Stopping'),ended:text('Завершён','Ended'),failed:text('Не удалось соединить','Failed')};
    let timer,closed=false,pending=false;
    const valid=()=>!closed && current.account===state.me?.id && !current.controller.signal.aborted;
    const call=button(text('Позвонить','Call'),()=>{
      if(destinations.value) request({action:'dial',...JSON.parse(destinations.value)});
    },true);
    controls.append(destinations,call);
    body.append(controls,calls,status);
    panel.append(el('summary','',text('Позвонить по SIP или H.323','Call via SIP or H.323')),body);
    function render(options) {
      const previous=destinations.value;
      destinations.replaceChildren(); calls.replaceChildren();
      for(const o of options) {
        const route={number:o.number,gateway:o.gateway};
        for(const target of o.targets) {
          const item=new Option((o.protocol==='h323'?'H.323':'SIP')+' · '+target+' · '+o.name+' / '+o.number,JSON.stringify({...route,target}));
          item.disabled=!o.online;
          destinations.append(item);
        }
        for(const c of o.calls||[]) {
          const row=el('div','communications-actions');
          row.append(el('span','',c.target+' · '+(labels[c.state]||'')));
          if(!['failed','ended','stopping'].includes(c.state)) row.append(button(text('Завершить','Hang up'),()=>request({action:'stop',...route,id:c.id})));
          calls.append(row);
        }
      }
      if([...destinations.options].some(o=>!o.disabled&&o.value===previous))destinations.value=previous;
      if(destinations.selectedOptions[0]?.disabled) destinations.selectedIndex=[...destinations.options].findIndex(o=>!o.disabled);
      setMsg(status,!options.length?text('Для встречи нет разрешённых направлений','No destinations configured'):
        !options.some(o=>o.online)?text('Шлюз не в сети','Gateway offline'):'');
    }
    async function request(payload={action:'list'}) {
      if(!valid()||pending||!panel.open)return;
      pending=true;clearTimeout(timer);call.disabled=true;
      const path=current.path+'/dial';
      const send=body=>api(path,{method:'POST',body:JSON.stringify(body),signal:current.controller.signal,
        _guard:()=>{if(!valid())throw new Error('Session changed');}});
      try {
        if(payload.action!=='list')await send(payload);
        const result=await send({action:'list'});
        if(valid())render(result.options);
      } catch {
        if(valid())setMsg(status,text('Проверьте доступность линии и права организатора','Check line availability and organizer permissions'),'err');
      } finally {
        pending=false;call.disabled=!destinations.value;
        if(valid()&&panel.open)timer=setTimeout(()=>request(),3000);
      }
    }
    panel.ontoggle=()=>{clearTimeout(timer);if(panel.open)request();};
    $('meeting-tools').append(panel);
    return ()=>{closed=true;clearTimeout(timer);panel.remove();};
  }
  window.TaygaGateways={refresh,dialer};
})();
