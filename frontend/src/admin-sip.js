async function openAdminSIP(tenant, domain) {
  if (!tenant.id) return;
  const label = mailImageText;
  const heading = domain ? t('sip_routing_admin') : t('sip_admin_organization');
  const dialog = directoryDialog(`${heading} · ${domain?.name || tenant.name}`, 'org-editor');
  const endpoint = domain ? `/api/v1/admin/domains/${encodeURIComponent(domain.id)}/sip`
    : `/api/v1/admin/tenants/${encodeURIComponent(tenant.id)}/sip`;
  const status = document.createElement('p');
  status.className = 'msg';
  status.setAttribute('role', 'status');
  const form = document.createElement('form');
  form.className = 'migration-form';
  const fields = document.createElement('div');
  const toolbar = document.createElement('div');
  toolbar.className = 'org-toolbar';
  const save = directoryButton(t('save'), null, true);
  save.type = 'submit';
  const reload = directoryButton(label('Обновить', 'Reload'), () => load());
  toolbar.append(save, reload);
  if (!domain) {
    if (state.me?.can_view_sip_queues) toolbar.append(directoryButton(t('sip_supervisor'), () => openSIPQueueOverview(tenant)));
    toolbar.append(directoryButton(t('sip_diagnostics'), () => openSIPDiagnostics(tenant)));
  }
  form.append(fields, toolbar);
  dialog.append(status, form);
  let plan;
  let busy = false;

  function lock(value) {
    busy = value;
    form.querySelectorAll('button, input, select').forEach(el => { el.disabled = value; });
    save.disabled = value || !plan;
  }

  function group(title) {
    const block = document.createElement('fieldset');
    block.className = 'config-collection';
    const heading = document.createElement('legend');
    heading.className = 'heading';
    heading.textContent = title;
    block.append(heading);
    return block;
  }

  function input(title, value, change, options = {}) {
    const field = document.createElement('label');
    field.className = options.type === 'checkbox' ? 'field-check' : 'field';
    const control = document.createElement('input');
    control.type = options.type || 'text';
    control.className = options.type === 'checkbox' ? '' : 'field-input';
    if (options.type === 'checkbox') control.checked = !!value;
    else control.value = value ?? '';
    if (options.placeholder) control.placeholder = options.placeholder;
    if (options.required) control.required = true;
    if (options.type === 'password') control.autocomplete = 'new-password';
    if (options.type === 'number') { control.min = options.min ?? 0; control.max = options.max ?? 65535; }
    control.addEventListener('input', () => change(options.type === 'checkbox' ? control.checked : options.type === 'number' ? Number(control.value) : control.value));
    field.append(options.type === 'checkbox' ? control : document.createTextNode(title), options.type === 'checkbox' ? document.createTextNode(title) : control);
    return field;
  }

  const split = value => String(value || '').split(/[\s,]+/).filter(Boolean);

  function rowActions(...buttons) {
    const row = document.createElement('div');
    row.className = 'org-toolbar';
    row.append(...buttons);
    return row;
  }

  function renderTrunk(trunk) {
    const item = document.createElement('details');
    item.className = 'admin-create';
    item.open = !!trunk.open;
    item.addEventListener('toggle', () => { trunk.open = item.open; });
    const title = document.createElement('summary');
    title.textContent = `${trunk.name || label('Новый транк', 'New trunk')}${trunk.peer ? ` · ${trunk.peer}` : ''}`;
    const grid = document.createElement('div');
    grid.className = 'config-field-grid';
    const basic = [
      ['name', label('Имя транка', 'Trunk name'), true], ['peer', label('Адрес оператора IPv4 и порт', 'Operator IPv4 and port'), true],
      ['domain', label('SIP-домен', 'SIP domain')], ['caller_id', label('Исходящий номер Caller ID', 'Outbound caller ID')],
      ['advertise', label('Публичный адрес SIP и порт', 'Public SIP address and port')], ['media_advertise', label('Публичный IPv4 для RTP', 'Public RTP IPv4')],
      ['username', label('Имя пользователя Digest', 'Digest username')],
    ];
    for (const [key, name, required] of basic) {
      grid.append(input(name, trunk[key], value => {
        const previous = trunk[key];
        trunk[key] = value.trim();
        if (key === 'name') {
          if (previous) for (const owner of plan.trunks) {
            if (owner.backups) owner.backups = owner.backups.map(name => name === previous ? trunk.name : name);
          }
          plan.dialplan.filter(rule => rule.trunk === previous).forEach(rule => { rule.trunk = trunk.name; });
          for (const queue of plan.voice.queues) {
            if (previous && queue.callback?.trunk === previous) queue.callback.trunk = trunk.name;
          }
          syncTrunkOptions();
        }
        if (key === 'name' || key === 'peer') title.textContent = `${trunk.name || label('Новый транк', 'New trunk')}${trunk.peer ? ` · ${trunk.peer}` : ''}`;
      }, { required, placeholder: key === 'peer' ? '203.0.113.20:5060' : key === 'caller_id' ? '+74951230000' : '' }));
    }
    grid.append(
      input(label('Домен DNS SRV для исходящих звонков', 'Outbound DNS SRV domain'), trunk.srv_domain, value => { trunk.srv_domain = value.trim(); }, {placeholder:'sip.example.org'}),
      input(label('Дополнительные доверенные IPv4 для SRV', 'Additional trusted SRV IPv4 addresses'), (trunk.srv_addresses || []).join(', '), value => { trunk.srv_addresses = split(value); }, {placeholder:'192.0.2.20, 192.0.2.21'}),
      input(label('Резервные транки по порядку, до 3 имён', 'Backup trunks in order, up to 3 names'), (trunk.backups || []).join(', '), value => { trunk.backups = split(value); }, {placeholder:'backup1, backup2'}),
      input(label('Пароль Digest', 'Digest password'), trunk.password, value => { trunk.password = value; }, { type: 'password', placeholder: trunk.password_set ? label('Пароль сохранён', 'Password is saved') : '' }),
      input(label('Регистрация у оператора', 'Register with operator'), trunk.register, value => { trunk.register = value; }, { type:'checkbox' }),
      input(label('Первый порт RTP', 'First RTP port'), trunk.media_ports[0], value => { trunk.media_ports[0] = value; }, { type:'number', min:1024, required:true }),
      input(label('Последний порт RTP', 'Last RTP port'), trunk.media_ports[1], value => { trunk.media_ports[1] = value; }, { type:'number', min:1027, required:true }),
      input(label('Сети RTP оператора', 'Operator RTP networks'), (trunk.media_networks || []).join(', '), value => { trunk.media_networks = split(value); }, { placeholder:'203.0.113.0/25' }),
    );
    const incoming = group(label('Входящие маршруты', 'Inbound routes'));
    for (const [index, route] of trunk.inboundRows.entries()) {
      const row = document.createElement('div');
      row.className = 'config-field-grid';
      row.append(
        input(label('Городской номер', 'Public number'), route.did, value => { route.did = value.trim(); }, {required:true}),
        input(label('Добавочный', 'Extension'), route.extension, value => { route.extension = value.trim(); }, {required:true}),
        directoryButton(t('delete'), () => { trunk.inboundRows.splice(index, 1); render(); }),
      );
      incoming.append(row);
    }
    incoming.append(directoryButton(label('Добавить входящий маршрут','Add inbound route'), () => {
      trunk.inboundRows.push({did:'', extension:''}); render();
    }));
    const routingHint = document.createElement('p');
    routingHint.className = 'meta';
    routingHint.textContent = label('Для исходящих звонков можно указать домен без _sip._udp. Разрешены IP оператора и указанные доверенные адреса. При сбое используются резервные транки. Входящие и регистрация остаются на основном адресе.',
      'Enter the outbound domain without _sip._udp. Only the operator IP and trusted addresses are allowed. Backup trunks handle technical failures. Incoming calls and registration use the fixed address.');
    item.append(title, grid, routingHint, incoming, rowActions(directoryButton(label('Удалить транк', 'Remove trunk'), async () => {
      if (!await askConfirm(label('Удалить транк и его исходящие правила?', 'Remove this trunk and its outbound rules?'), {danger:true})) return;
      plan.trunks = plan.trunks.filter(owner => owner !== trunk);
      for (const owner of plan.trunks) {
        if (owner.backups) owner.backups = owner.backups.filter(name => name !== trunk.name);
      }
      plan.dialplan = plan.dialplan.filter(rule => rule.trunk !== trunk.name);
      for (const queue of plan.voice.queues) {
        if (queue.callback?.trunk === trunk.name) {
          queue.callback.trunk = '';
          queue.callback.prefixes = [];
        }
      }
      render();
    })));
    return item;
  }

  const trunkSelects = new Map();
  const callbackTrunkSelects = new Map();
  function syncTrunkOptions() {
    for (const [control, rule] of trunkSelects) {
      control.replaceChildren(new Option(label('Выберите транк','Choose a trunk'), ''));
      for (const trunk of plan.trunks) {
        if (trunk.name) control.append(new Option(trunk.name, trunk.name));
      }
      control.value = rule.trunk || '';
    }
    for (const [control, callback] of callbackTrunkSelects) {
      control.replaceChildren(new Option(label('Только внутренние номера', 'Internal numbers only'), ''));
      for (const trunk of plan.trunks) {
        if (trunk.name) control.append(new Option(trunk.name, trunk.name));
      }
      control.value = callback.trunk || '';
    }
  }

  function render() {
    if (!plan) { fields.replaceChildren(); return; }
    trunkSelects.clear();
    callbackTrunkSelects.clear();
    const trunks = group(label('Транки', 'Trunks'));
    for (const trunk of plan.trunks) trunks.append(renderTrunk(trunk));
    trunks.append(directoryButton(label('Добавить транк','Add trunk'), () => {
      plan.trunks.push({name:'', peer:'', media_ports:[18000,18199], inboundRows:[], open:true}); render();
    }));
    const outgoing = group(label('Исходящий диалплан', 'Outbound dial plan'));
    for (const [index, rule] of plan.dialplan.entries()) {
      const card = group(`${index + 1}. ${label('Правило', 'Rule')}`);
      const grid = document.createElement('div');
      grid.className = 'config-field-grid';
      const field = document.createElement('label');
      field.className = 'field';
      field.textContent = label('Транк', 'Trunk');
      const select = document.createElement('select');
      select.className = 'field-input';
      select.required = true;
      select.onchange = () => { rule.trunk = select.value; };
      trunkSelects.set(select, rule);
      field.append(select);
      grid.append(field,
        input(label('Префикс набора','Dialed prefix'), rule.prefix, value => { rule.prefix = value.trim(); }, {required:true}),
        input(label('Удалить начальных символов','Leading characters to strip'), rule.strip || 0, value => { rule.strip = value; }, {type:'number',max:24}),
        input(label('Добавить перед номером','Prepend to number'), rule.prepend, value => { rule.prepend = value.trim(); }),
        input(label('Разрешённые добавочные','Allowed extensions'), (rule.extensions || []).join(', '), value => { rule.extensions = split(value); }, {required:true}),
      );
      const move = offset => {
        const next = index + offset;
        if (next < 0 || next >= plan.dialplan.length) return;
        [plan.dialplan[index], plan.dialplan[next]] = [plan.dialplan[next], plan.dialplan[index]];
        render();
      };
      const up = directoryButton(label('Выше','Move up'), () => move(-1));
      const down = directoryButton(label('Ниже','Move down'), () => move(1));
      up.disabled = index === 0;
      down.disabled = index === plan.dialplan.length - 1;
      card.append(grid, rowActions(up, down, directoryButton(t('delete'), () => { plan.dialplan.splice(index,1); render(); })));
      outgoing.append(card);
    }
    outgoing.append(directoryButton(label('Добавить исходящее правило','Add outbound rule'), () => {
      plan.dialplan.push({trunk:plan.trunks[0]?.name || '',prefix:'',strip:0,prepend:'',extensions:[]}); render();
    }));
    fields.replaceChildren(trunks, outgoing, ...(domain ? [] : [renderVoice()]));
    syncTrunkOptions();
  }

  function renderVoice() {
    const voice = plan.voice;
    const block = group(label('Голосовые сервисы','Voice services'));
    block.append(
      input(label('Голосовая почта при занятости или отсутствии ответа','Voicemail on busy or no answer'), voice.voicemail, value => { voice.voicemail = value; }, {type:'checkbox'}),
      input(label('Запись разговоров','Record conversations'), voice.recording, value => { voice.recording = value; }, {type:'checkbox'}),
    );
    const ivr = group(label('Голосовые меню IVR','IVR menus'));
    for (const [index,menu] of voice.menus.entries()) {
      const box = group(menu.extension || label('Новое меню','New menu'));
      box.append(input(label('Добавочный меню','Menu extension'),menu.extension,value=>{menu.extension=value.trim();},{required:true}),
        input(label('Добавочный при таймауте','Timeout extension'),menu.timeout_to,value=>{menu.timeout_to=value.trim();}));
      box.append(
        input(label('Предлагать выбор языка при входящем звонке','Offer a language choice on inbound calls'),
          menu.language_selection !== false, value=>{ menu.language_selection = value; }, {type:'checkbox'}),
        input(label('Разрешить набор добавочного при входящем звонке','Allow extension dialing on inbound calls'),
          menu.direct_dial !== false, value=>{ menu.direct_dial = value; }, {type:'checkbox'}),
        input(label('Клавиша 0 · добавочный или очередь оператора','Key 0 · operator extension or queue'),
          menu.operator,value=>{menu.operator=value.trim();}),
        localizedPromptFields(menu, label('Приветствие IVR','IVR greeting')),
      );
      for (const [key,option] of menu.optionRows.entries()) {
        const row = document.createElement('div'); row.className='config-field-grid';
        const keyField = input(label('Клавиша','Digit'),option.digit,value=>{option.digit=value.trim();},{required:true});
        const keyInput = keyField.querySelector('input');
        keyInput.maxLength = 1;
        keyInput.pattern = '[1-9*#]';
        row.append(keyField,
          input(label('Добавочный или очередь','Extension or queue'),option.extension,value=>{option.extension=value.trim();},{required:true}),
          directoryButton(t('delete'),()=>{menu.optionRows.splice(key,1);render();}));
        box.append(row);
      }
      box.append(rowActions(directoryButton(label('Добавить клавишу','Add menu digit'),()=>{menu.optionRows.push({digit:'',extension:''});render();}),
        directoryButton(label('Удалить меню','Remove menu'),()=>{voice.menus.splice(index,1);render();})));
      ivr.append(box);
    }
    ivr.append(directoryButton(label('Добавить меню','Add menu'),()=>{voice.menus.push({extension:'',optionRows:[]});render();}));
    const queues=group(label('Очереди call-центра','Call center queues'));
    for (const [index,queue] of voice.queues.entries()) {
      const box=group(queue.extension||label('Новая очередь','New queue'));
      const strategy = document.createElement('label');
      strategy.className = 'field';
      const selector = document.createElement('select');
      selector.className = 'field-input';
      selector.setAttribute('aria-label', label('Распределение вызовов','Call distribution'));
      for (const [value,text] of [['ordered',label('По списку','In order')],['longest_idle',label('Дольше всех свободен','Longest idle')]]) {
        selector.append(new Option(text,value));
      }
      selector.value = queue.strategy || 'ordered';
      selector.onchange = () => { queue.strategy = selector.value; };
      strategy.append(label('Распределение вызовов','Call distribution'),selector);
      box.append(input(label('Добавочный очереди','Queue extension'),queue.extension,value=>{queue.extension=value.trim();},{required:true}),
        input(label('Добавочные операторов по порядку','Agent extensions in order'),(queue.agents||[]).join(', '),value=>{queue.agents=split(value);},{required:true}),
        input(label('Оператор должен войти в очередь','Agents must join the queue'),queue.require_join,value=>{queue.require_join=value;},{type:'checkbox'}),
        input(label('Ожидание в секундах','Wait in seconds'),queue.wait_seconds,value=>{queue.wait_seconds=value;},{type:'number',min:5,max:300,required:true}),
        input(label('Добавочный при таймауте','Timeout extension'),queue.timeout_to,value=>{queue.timeout_to=value.trim();}),
        strategy,
        input(label('Постобработка, секунды','Wrap-up, seconds'),queue.wrap_seconds ?? 0,value=>{queue.wrap_seconds=value;},{type:'number',min:0,max:3600,required:true}),
        callbackFields(queue),
        directoryButton(label('Удалить очередь','Remove queue'),()=>{voice.queues.splice(index,1);render();}));
      queues.append(box);
    }
    queues.append(directoryButton(label('Добавить очередь','Add queue'),()=>{voice.queues.push({extension:'',agents:[],wait_seconds:30,require_join:true});render();}));
    const recordings=document.createElement('details');
    recordings.className='admin-create';
    const summary=document.createElement('summary');summary.textContent=label('Записи разговоров','Call recordings');
    const listing=document.createElement('div');
    recordings.append(summary,listing);
    recordings.ontoggle=()=>{if(recordings.open)loadSIPAudioList(`${endpoint}/media`,listing,label('Записей пока нет','No recordings yet'));};
    block.append(ivr,queues,recordings);
    return block;
  }

  function localizedPromptFields(owner, title) {
    const block = group(title);
    const grid = document.createElement('div');
    grid.className = 'config-field-grid';
    for (const [language, name] of [['ru','Русский'],['en','English']]) {
      const field = document.createElement('label');
      field.className = 'field';
      const upload = document.createElement('input');
      upload.type = 'file';
      upload.className = 'field-input';
      upload.accept = 'audio/*,.wav,.mp3,.ogg,.m4a,.flac';
      const source = document.createElement('small');
      source.className = 'meta';
      source.textContent = owner.prompts?.[language] ? label('Своя запись','Custom recording') : label('Стандартная запись','Built-in recording');
      upload.onchange = async () => {
        const picked = upload.files[0];
        if (!picked) return;
        lock(true);
        try {
          const wav = await wavForSIPVoiceNotification(picked);
          if (!dialog.open) return;
          const buffer = new Uint8Array(wav);
          let binary = '';
          for (let i=0; i<buffer.length; i+=8192) binary += String.fromCharCode(...buffer.subarray(i,i+8192));
          (owner.prompts ||= {})[language] = btoa(binary);
          render();
        } catch (error) {
          if (dialog.open) setMsg(status,error.message,'err');
        } finally { lock(false); }
      };
      field.append(name,upload,source);
      const item = document.createElement('div');
      item.append(field);
      if (owner.prompts?.[language]) item.append(directoryButton(label('Убрать запись','Remove recording'),()=>{
        delete owner.prompts[language];
        render();
      }));
      grid.append(item);
    }
    block.append(grid);
    if (owner.prompt) {
      const original = document.createElement('p');
      original.className = 'meta';
      const name = owner.prompt_language === 'ru' ? 'Русский' : owner.prompt_language === 'en' ? 'English' : label('язык организации','organization language');
      original.textContent = label('Ранее загруженная запись','Previously uploaded recording') + ' · ' + name;
      block.append(original,directoryButton(label('Убрать прежнюю запись','Remove previous recording'),()=>{
        delete owner.prompt;
        delete owner.prompt_language;
        render();
      }));
    }
    return block;
  }

  function callbackFields(queue) {
    const block = group(label('Перезвон из очереди', 'Queue callback'));
    block.append(input(label('Предлагать обратный звонок', 'Offer a callback'), !!queue.callback, enabled => {
      if (enabled) queue.callback = {digit:'1', prefixes:[]};
      else delete queue.callback;
      render();
    }, {type:'checkbox'}));
    const callback = queue.callback;
    if (!callback) return block;
    const digit = input(label('Клавиша для перезвона', 'Callback digit'), callback.digit, value => { callback.digit = value.trim(); }, {required:true});
    const digitInput = digit.querySelector('input');
    digitInput.maxLength = 1;
    digitInput.pattern = '[0-9*#]';
    const trunk = document.createElement('label');
    trunk.className = 'field';
    const select = document.createElement('select');
    select.className = 'field-input';
    select.onchange = () => {
      callback.trunk = select.value;
      if (!callback.trunk) callback.prefixes = [];
      render();
    };
    trunk.append(label('Транк для внешних перезвонов', 'Trunk for external callbacks'), select);
    callbackTrunkSelects.set(select, callback);
    block.append(digit,
      input(label('Всего попыток, включая первую', 'Attempts including the first'), callback.max_attempts || 1, n => { callback.max_attempts = n; }, {type:'number', min:1, max:5, required:true}),
      input(label('Интервал повтора, секунд', 'Retry interval, seconds'), callback.retry_seconds || 60, n => { callback.retry_seconds = n; }, {type:'number', min:5, max:900, required:true}),
      localizedPromptFields(callback, label('Объявление о перезвоне','Callback announcement')), trunk);
    if (callback.trunk) {
      block.append(input(label('Разрешённые префиксы E.164', 'Allowed E.164 prefixes'),
        (callback.prefixes || []).join(', '), value => { callback.prefixes = split(value); }, {required:true, placeholder:'+7495, +7812'}));
    }
    return block;
  }

  function setPlan(data) {
    const voice=data.voice||{};
    const menus = (voice.menus || []).map(menu=>({
      ...menu, operator:menu.options?.['0'] || '',
      optionRows:Object.entries(menu.options || {}).filter(([digit])=>digit !== '0').map(([digit,extension])=>({digit,extension})),
    }));
    plan = { ...data, voice:{...voice, queues:voice.queues||[], menus}, trunks: data.trunks.map(trunk => ({...trunk,
      inboundRows:Object.entries(trunk.inbound || {}).map(([did,extension]) => ({ did, extension })),
    })) };
    render();
  }

  async function load() {
    if (busy) return;
    lock(true);
    try { setPlan(await api(endpoint)); setMsg(status, plan.source === 'organization' ? t('sip_domain_inherit') : ''); }
    catch (error) { setMsg(status,error.status === 503 ? label('SIP-сервис выключен','SIP service is disabled') : error.message,'err'); }
    finally { lock(false); }
  }

  form.addEventListener('submit',async event => {
    event.preventDefault();
    if (busy || !plan) return;
    try {
      const trunks = plan.trunks.map(({inboundRows,open,password_set,password,...spec}) => {
        const inbound = Object.fromEntries(inboundRows.map(({did,extension}) => [did,extension]));
        if (Object.keys(inbound).length !== inboundRows.length) throw Error(label('Повторяющийся входящий номер','Duplicate inbound number'));
        return {...spec, inbound, ...(password ? {password} : {})};
      });
      const voice={...plan.voice,menus:plan.voice.menus.map(({optionRows,operator,...menu})=>{
        const options=Object.fromEntries(optionRows.map(({digit,extension})=>[digit,extension]));
        if(Object.keys(options).length!==optionRows.length)throw Error(label('Повторяющаяся клавиша меню','Duplicate menu digit'));
        if (operator) options['0'] = operator;
        return {...menu,options};
      })};
      lock(true);
      setPlan(await api(endpoint,{method:'PUT', body:JSON.stringify({revision:plan.revision,trunks,dialplan:plan.dialplan,voice})}));
      setMsg(status,label('Настройки применены к новым звонкам','Settings applied to new calls'),'ok');
    } catch (error) {
      setMsg(status,error.status === 409 ? label('Правила уже изменены. Обновите их перед сохранением.','Routing changed. Reload it before saving.') : error.message,'err');
    } finally { lock(false); }
  });
  await load();
}

function openSIPDiagnostics(tenant) {
  if (!tenant.id || $('sip-diagnostics-dialog')?.open) return;
  const label = mailImageText;
  const dialog = directoryDialog(`${t('sip_diagnostics')} · ${tenant.name}`, 'sip-supervisor sip-diagnostics');
  dialog.id = 'sip-diagnostics-dialog';
  const endpoint = `/api/v1/admin/tenants/${encodeURIComponent(tenant.id)}/sip/diagnostics`;
  const controller = new AbortController();
  dialog.addEventListener('close', () => controller.abort(), {once:true});
  const date = value => new Date(value).toLocaleString(lang === 'en' ? 'en-GB' : 'ru-RU');
  const text = (tag, value, className = '') => {
    const node = document.createElement(tag);
    node.textContent = value;
    node.className = className;
    return node;
  };
  const status = text('p', '', 'msg');
  status.setAttribute('role', 'status');
  const tls = text('p', '', 'meta');
  tls.hidden = true;
  const grid = document.createElement('div');
  grid.className = 'sip-diagnostics-grid';
  function section(title, parent) {
    const block = document.createElement('section');
    const items = document.createElement('div');
    items.className = 'sip-diagnostics-items';
    block.append(text('h3', title, 'heading'), items);
    parent.append(block);
    return {block, items};
  }
  const phones = section(label('Телефоны', 'Phones'), grid);
  const trunks = section(label('Транки', 'Trunks'), grid);
  dialog.append(status, tls, grid);
  const calls = section(label('Звонки', 'Calls'), dialog);
  const form = document.createElement('form');
  form.className = 'sip-diagnostics-search';
  const field = text('label', label('Номер или Call-ID', 'Number or Call-ID'), 'field');
  const query = document.createElement('input');
  query.type = 'search';
  query.maxLength = 256;
  query.className = 'field-input';
  field.append(query);
  const search = directoryButton(label('Найти', 'Search'), null, true);
  search.type = 'submit';
  const refresh = directoryButton(label('Обновить', 'Refresh'), () => load());
  form.append(field, search, refresh);
  calls.block.insertBefore(form, calls.items);
  form.onsubmit = event => { event.preventDefault(); load(); };

  function phoneCard(phone) {
    const card = document.createElement('article');
    card.append(text('strong', [phone.extension, phone.name].filter(Boolean).join(' · ')));
    if (phone.registration) {
      const {transport, source, updated_at, expires_at} = phone.registration;
      card.append(
        text('p', [label('Зарегистрирован', 'Registered'), transport, source].join(' · ')),
        text('p', `${label('Последний REGISTER', 'Last REGISTER')} ${date(updated_at)} · ${label('до', 'until')} ${date(expires_at)}`, 'meta'),
      );
    }
    if (phone.registrar) {
      const {domain, transport, peer, until} = phone.registrar;
      const title = [label('УАТС', 'PBX'), domain, transport].join(' · ');
      const state = until
        ? [label('Регистрация активна', 'Registered'), peer, label('до', 'until') + ' ' + date(until)]
        : [label('Нет регистрации на УАТС', 'Not registered with PBX')];
      card.append(text('p', title), text('p', state.join(' · '), until ? 'meta' : 'sip-diagnostics-expiry'));
    }
    if (phone.web_until) card.append(text('p', `WebRTC · ${label('сеанс до', 'session until')} ${date(phone.web_until)}`));
    if (!phone.registration && !phone.web_until) card.append(text('p', label('Нет активной регистрации', 'No active registration'), 'meta'));
    for (const profile of phone.profiles || []) {
      card.append(text('p', `${label('Выдача профиля', 'Profile sent')} · ${profile.profile} · ${profile.mac} · ${date(profile.at)}`, 'meta'));
    }
    return card;
  }

  function checkSummary(check) {
    if (!check) return label('Ещё нет результата', 'No result yet');
    const result = check.sip_status ? `SIP ${check.sip_status}` : check.problem === 'unexpected_source'
      ? label('Ответ с другого адреса', 'Unexpected response source') : label('Нет ответа', 'No response');
    return `${result} · ${check.duration_ms} ${label('мс', 'ms')} · ${date(check.at)}`;
  }

  function trunkCard(trunk) {
    const card = document.createElement('article');
    card.append(text('strong', [trunk.name, trunk.domain_name, trunk.peer].filter(Boolean).join(' · ')));
    if (trunk.registers) {
      card.append(text('p', `REGISTER · ${checkSummary(trunk.registration)}`));
      if (trunk.registered_until) {
        const valid = new Date(trunk.registered_until).getTime() > Date.now();
        card.append(text('p', `${valid ? label('Регистрация действует до', 'Registration valid until') :
          label('Регистрация истекла', 'Registration expired')} · ${date(trunk.registered_until)}`, valid ? 'meta' : 'msg err'));
      }
    } else {
      card.append(text('p', label('Статический транк', 'Static trunk'), 'meta'));
    }
    const result = text('p', `OPTIONS · ${checkSummary(trunk.probe)}`, 'meta');
    result.setAttribute('role', 'status');
    const check = directoryButton(label('Проверить транк', 'Check trunk'), async () => {
      check.disabled = true;
      result.textContent = label('Ожидаем ответ на SIP OPTIONS…', 'Waiting for SIP OPTIONS response…');
      try {
        const scope = trunk.domain_id ? '?domain_id=' + encodeURIComponent(trunk.domain_id) : '';
        const data = await api(`${endpoint}/${encodeURIComponent(trunk.name)}/check${scope}`, {method:'POST', signal:controller.signal});
        result.textContent = `OPTIONS · ${checkSummary(data.probe)}`;
      } catch (error) {
        if (dialog.open) result.textContent = error.status === 429
          ? label('Повторите проверку через несколько секунд.', 'Wait a few seconds before checking again.') : error.message;
      } finally { check.disabled = false; }
    });
    card.append(result, check);
    return card;
  }

  const callCard = sipCallCardRenderer(label, text, date);

  async function load() {
    search.disabled = refresh.disabled = true;
    setMsg(status, label('Загрузка…', 'Loading…'));
    try {
      const data = await api(`${endpoint}?q=${encodeURIComponent(query.value.trim())}`, {signal:controller.signal});
      if (!dialog.open) return;
      tls.hidden = !data.tls;
      const remaining = data.tls_expires_at ? new Date(data.tls_expires_at).getTime() - Date.now() : 0;
      const expired = remaining <= 0;
      const soon = remaining > 0 && remaining < 30 * 86400000;
      tls.className = expired ? 'msg err' : soon ? 'sip-diagnostics-expiry' : 'meta';
      tls.textContent = data.tls_expires_at
        ? `${expired ? label('Срок SIP-сертификата истёк', 'SIP certificate expired') :
          soon ? label('Срок SIP-сертификата скоро истечёт', 'SIP certificate expires soon') :
            label('SIP-сертификат действует до', 'SIP certificate valid until')} · ${date(data.tls_expires_at)}`
        : label('Для слушателя SIP TLS требуется сертификат.', 'The SIP TLS listener needs a certificate.');
      const replace = (area, rows, empty) => area.replaceChildren(...(rows.length ? rows : [text('p', empty, 'meta')]));
      const expanded = new Set([...calls.items.querySelectorAll('details[open]')].map(card => card.dataset.callKey));
      replace(phones.items, data.phones.map(phoneCard), label('Добавочных номеров пока нет', 'No extensions yet'));
      replace(trunks.items, data.trunks.map(trunkCard), label('Транки не настроены', 'No trunks configured'));
      replace(calls.items, data.calls.map(call => callCard(call, expanded)), label('Звонки не найдены', 'No calls found'));
      setMsg(status, '');
    } catch (error) {
      if (dialog.open) setMsg(status, error.message, 'err');
    } finally { search.disabled = refresh.disabled = false; }
  }
  load();
}

function sipCallCardRenderer(label, text, date) {
  const routes = {
    registrar: label('Регистратор УАТС', 'PBX registrar'),
    extension: label('Добавочный', 'Extension'), did: label('Входящий номер', 'Inbound number'),
    unknown_did: label('Входящий номер отсутствует в диалплане', 'Inbound number has no route'),
    dialplan: label('Правило диалплана', 'Dial plan rule'), trunk_prefix: label('Префикс транка', 'Trunk prefix'),
    external_forbidden: label('Исходящий маршрут недоступен', 'Outbound route unavailable'),
    ivr: 'IVR', queue: label('Очередь', 'Queue'), queue_code: label('Код оператора', 'Agent code'), time_service: t('sip_time_service'),
    echo_test: t('sip_echo_test'), my_extension: t('sip_my_extension'), my_voicemail: t('sip_my_voicemail'),
    call_forward: label('Переадресация', 'Call forwarding'), forward_enable: t('sip_forward_enable'), forward_disable: t('sip_forward_disable'),
    call_forward_busy: label('Переадресация по занятости', 'Forwarding when busy'), call_forward_no_answer: label('Переадресация по неответу', 'Forwarding on no answer'),
    forward_busy_enable: t('sip_forward_busy_enable'), forward_busy_disable: t('sip_forward_busy_disable'),
    forward_no_answer_enable: t('sip_forward_no_answer_enable'), forward_no_answer_disable: t('sip_forward_no_answer_disable'),
    call_pickup: t('sip_call_pickup'),
    call_waiting_enable: t('sip_call_waiting_enable'), call_waiting_disable: t('sip_call_waiting_disable'),
    dnd_enable: t('sip_dnd_enable'), dnd_disable: t('sip_dnd_disable'),
  };
  const directions = {inbound:label('Входящий', 'Inbound'), outbound:label('Исходящий', 'Outbound'), internal:label('Внутренний', 'Internal')};
  const problems = {
    registration_mismatch: label('Запрос не совпал с активной регистрацией', 'Request did not match the active registration'),
    secure_audio_requires_tls: label('Для SRTP требуется SIP по TLS или DTLS', 'SRTP requires SIP over TLS or DTLS'),
    invalid_offer: label('Телефония не приняла параметры звука в INVITE', 'Audio settings in the INVITE were rejected'),
    invalid_answer: label('Назначение вернуло неподдерживаемые параметры звука', 'Destination returned unsupported audio settings'),
    destination_unknown: label('Добавочный не найден', 'Extension was not found'),
    destination_unregistered: label('У назначения нет активной регистрации', 'Destination has no active registration'),
    line_busy: label('Линия занята', 'Line is busy'), do_not_disturb: label('Не беспокоить', 'Do Not Disturb'),
    forward_loop: label('Цикл переадресации', 'Forwarding loop'),
    media_resources: label('Нет доступных портов для звука', 'No media ports available'),
    destination_send_failure: label('Отправка INVITE не удалась', 'Could not send INVITE'),
    destination_timeout: label('Истекло время ожидания назначения', 'Destination timed out'),
  };
  const sideLabel = side => side === 'caller' ? label('Абоненту', 'To caller') : label('От назначения', 'From destination');
  return function callCard(call, expanded) {
    const card = document.createElement('details');
    card.dataset.callKey = JSON.stringify([call.call_id, call.started_at]);
    card.open = expanded.has(card.dataset.callKey);
    const sip = call.responses.filter(response => response.side === 'caller').at(-1)?.code;
    const summary = text('summary', [
      `${call.caller || '—'} → ${call.dialed || '—'}`, date(call.started_at), sip && `SIP ${sip}`,
      !call.ended_at && label('Идёт', 'In progress'),
    ].filter(Boolean).join(' · '));
    const work = [
      directions[call.direction], call.transport, routes[call.route], call.trunk,
      call.rule && `№ ${call.rule}`,
      call.prefix && `${label('префикс', 'prefix')} ${call.prefix}`,
      call.target && `${label('назначение', 'target')} ${call.target}`,
    ].filter(Boolean);
    card.append(summary, text('p', work.join(' · ')), text('p', `Call-ID ${call.call_id || '—'}`, 'meta'));
    if (call.ended_at) {
      const seconds = Math.max(0, Math.round((new Date(call.ended_at) - new Date(call.started_at)) / 1000));
      card.append(text('p', `${label('Завершён', 'Ended')} ${date(call.ended_at)} · ${seconds} ${label('с', 's')}`, 'meta'));
    }
    for (const id of call.peer_call_ids || []) {
      card.append(text('p', `${label('Call-ID назначения', 'Destination Call-ID')} ${id}`, 'meta'));
    }
    if (problems[call.problem]) card.append(text('p', problems[call.problem], 'meta'));
    if (call.responses.length) {
      const responses = document.createElement('ol');
      responses.className = 'sip-diagnostics-responses';
      for (const response of call.responses) {
        responses.append(text('li', `${date(response.at)} · ${sideLabel(response.side)} · SIP ${response.code}`));
      }
      card.append(responses);
    }
    for (const metric of call.media || []) {
      const side = metric.side === 'caller' ? label('Со стороны абонента', 'Caller side') : label('Со стороны назначения', 'Destination side');
      const quality = metric.rtcp ? [
        `${label('потери по RTCP', 'RTCP loss')} ${Number(metric.rtcp.loss_percent.toFixed(2)).toLocaleString()}%`,
        `${label('джиттер', 'jitter')} ${metric.rtcp.jitter_rtp_units} ${label('отсчётов RTP', 'RTP ticks')}`,
      ] : [];
      card.append(text('p', [side, `RTP ${fmtNum(metric.rtp_packets)}`, ...quality].join(' · '), 'meta'));
    }
    return card;
  };
}

function openSIPQueueOverview(tenant) {
  if (!state.me?.can_view_sip_queues || $('sip-supervisor-dialog')?.open) return;
  const title = tenant ? `${t('sip_supervisor')} · ${tenant.name}` : t('sip_supervisor');
  const dialog = directoryDialog(title, 'sip-supervisor');
  dialog.id = 'sip-supervisor-dialog';
  const status = document.createElement('p');
  status.setAttribute('role', 'status');
  const overview = document.createElement('div');
  overview.className = 'sip-queue-overview';
  const endpoint = '/api/v1/sip/queues/overview' + (tenant ? `?tenant_id=${encodeURIComponent(tenant.id)}` : '');
  const controller = new AbortController();
  const statistics = sipQueueStatistics(tenant, controller.signal);
  const wrapups = sipWrapupOverview(tenant, controller.signal);
  const callbacks = sipCallbackOverview(tenant, controller.signal);
  const metrics = document.createElement('div');
  metrics.className = 'sip-supervisor-metrics';
  const live = document.createElement('section');
  live.append(metrics, overview);
  const tabs = document.createElement('nav');
  tabs.className = 'sip-supervisor-tabs';
  tabs.setAttribute('aria-label', t('sip_supervisor'));
  const panels = [
    [mailImageText('Сейчас', 'Live'), live],
    [statistics.querySelector('summary').textContent, statistics],
    [callbacks.panel.querySelector('summary').textContent, callbacks.panel],
    [wrapups.querySelector('summary').textContent, wrapups],
  ];
  for (const [label, panel] of panels) {
    if (panel instanceof HTMLDetailsElement) panel.classList.add('sip-supervisor-panel');
    tabs.append(directoryButton(label, () => selectPanel(panel)));
  }
  function selectPanel(selected) {
    panels.forEach(([, panel], index) => {
      const active = selected === panel;
      panel.hidden = !active;
      if (panel instanceof HTMLDetailsElement) panel.open = active;
      tabs.children[index].setAttribute('aria-pressed', String(active));
    });
  }
  dialog.append(tabs, status, ...panels.map(([, panel]) => panel));
  selectPanel(live);
  let previous;
  let timer;

  function renderQueue(queue) {
    const section = document.createElement('section');
    const header = document.createElement('header');
    const heading = document.createElement('h3');
    heading.textContent = `${t('sip_queue_number')} ${queue.extension}`;
    const waiting = document.createElement('span');
    waiting.className = 'sip-queue-waiting';
    const count = document.createElement('strong');
    count.textContent = fmtNum(queue.waiting);
    waiting.append(t('sip_supervisor_waiting'), count);
    header.append(heading, waiting);
    if (queue.callback_waiting) {
      const callback = document.createElement('span');
      callback.className = 'sip-queue-waiting';
      callback.textContent = mailImageText('Ждут перезвона', 'Waiting for callback');
      const total = document.createElement('strong');
      total.textContent = fmtNum(queue.callback_waiting);
      callback.append(total);
      header.append(callback);
    }
    section.append(header);
    const table = document.createElement('table');
    table.className = 'admin-users-table';
    table.setAttribute('aria-label', heading.textContent);
    const headings = table.createTHead().insertRow();
    for (const key of ['sip_supervisor_agent', 'sip_supervisor_membership', 'sip_supervisor_call']) {
      const cell = document.createElement('th');
      cell.scope = 'col';
      cell.textContent = t(key);
      headings.append(cell);
    }
    const rows = table.createTBody();
    for (const agent of queue.agents) {
      const row = rows.insertRow();
      const name = row.insertCell();
      name.textContent = agent.name || agent.extension;
      if (agent.name) {
        const extension = document.createElement('span');
        extension.className = 'sip-queue-agent-extension';
        extension.textContent = agent.extension;
        name.append(extension);
      }
      const membership = row.insertCell();
      const badge = document.createElement('span');
      const participation = !agent.provisioned ? 'sip_supervisor_unavailable'
        : agent.paused ? 'sip_queue_paused' : agent.joined ? 'sip_queue_joined' : 'sip_queue_left';
      badge.className = agent.paused ? 'sip-queue-state paused' : agent.joined && agent.provisioned ? 'sip-queue-state joined' : 'sip-queue-state';
      badge.textContent = t(participation);
      membership.append(badge);
      const call = row.insertCell();
      call.textContent = agent.talking ? t('sip_supervisor_talking') : agent.ringing ? t('sip_supervisor_ringing') : agent.wrapping_up ? t('sip_wrap_title') : '—';
    }
    section.append(table);
    return section;
  }

  async function poll() {
    callbacks.refresh();
    try {
      const { queues } = await api(endpoint, { signal: controller.signal });
      if (!dialog.open) return;
      const revision = JSON.stringify([lang, queues]);
      if (revision !== previous) {
        overview.replaceChildren(...queues.map(renderQueue));
        const countAgents = key => new Set(queues.flatMap(queue => queue.agents.filter(agent => agent[key]).map(agent => agent.extension))).size;
        const totals = [
          [t('sip_supervisor_waiting'), queues.reduce((sum, queue) => sum + queue.waiting, 0)],
          [mailImageText('В очередях', 'In queues'), countAgents('joined')],
          [mailImageText('На паузе', 'Paused'), countAgents('paused')],
          [mailImageText('Разговаривают', 'Talking'), countAgents('talking')],
        ];
        metrics.replaceChildren(...totals.map(([caption, total]) => {
          const tile = document.createElement('div'), label = document.createElement('span'), value = document.createElement('strong');
          label.textContent = caption;
          value.textContent = fmtNum(total);
          tile.append(label, value);
          return tile;
        }));
        if (!queues.length) overview.textContent = t('sip_supervisor_empty');
        previous = revision;
      }
      setMsg(status, '');
    } catch (error) {
      if (!dialog.open) return;
      setMsg(status, t('sip_supervisor_error'), 'err');
      if ([401, 403, 404, 503].includes(error.status)) {
        overview.replaceChildren();
        metrics.replaceChildren();
        tabs.remove();
        statistics.remove();
        wrapups.remove();
        callbacks.panel.remove();
        controller.abort();
        return;
      }
    }
    timer = setTimeout(poll, 2000);
  }

  dialog.addEventListener('close', () => { clearTimeout(timer); controller.abort(); }, { once: true });
  poll();
}

$('sip-supervisor-open')?.addEventListener('click', () => openSIPQueueOverview());

function sipCallbackOverview(tenant, signal) {
  const label = mailImageText;
  const panel = document.createElement('details');
  panel.className = 'sip-queue-stats';
  const summary = document.createElement('summary');
  summary.textContent = label('Обратные звонки', 'Callbacks');
  const results = document.createElement('div');
  const notice = document.createElement('p');
  notice.className = 'msg';
  notice.setAttribute('role','status');
  const metrics = document.createElement('p');
  metrics.className = 'meta sip-callback-metrics';
  results.className = 'sip-callback-list';
  panel.append(summary, notice, metrics, results);
  const statuses = {
    cancelled: label('Отменён', 'Cancelled'),
    waiting: label('Ожидает оператора', 'Waiting for an agent'),
    dialing: label('Звонок абоненту', 'Calling customer'),
    completed: label('Выполнен', 'Completed'),
    failed: label('Не состоялся', 'Failed'),
    expired: label('Время ожидания истекло', 'Expired'),
  };
  const reasons = {
    busy: label('Занято', 'Busy'),
    offline: label('Телефон не в сети', 'Phone offline'),
    trunk_unavailable: label('Транк недоступен', 'Trunk unavailable'),
    supervisor: label('Отменено супервизором', 'Cancelled by supervisor'),
    wait_timeout: label('Время ожидания истекло', 'Wait timed out'),
    queue_changed: label('Настройки очереди изменились', 'Queue settings changed'),
    destination_unavailable: label('Номер недоступен для исходящего звонка', 'Number is unavailable for callback'),
    no_answer: label('Абонент не ответил', 'Customer did not answer'),
    destination_rejected: label('Номер или оператор отклонил вызов', 'Customer or carrier declined the call'),
    media: label('Не удалось согласовать звук', 'Audio negotiation failed'),
    agent_hangup: label('Оператор завершил вызов до соединения', 'Agent hung up before connection'),
    interrupted: label('Вызов прерван при остановке телефонии', 'Call interrupted by SIP shutdown'),
  };
  const scope = tenant ? '?tenant_id=' + encodeURIComponent(tenant.id) : '';
  const endpoint = '/api/v1/sip/queues/callbacks';
  const date = ms => new Date(ms).toLocaleString(lang === 'en' ? 'en-GB' : 'ru-RU');
  let loading = false, changing = false, revisionID = 0;
  let previous;
  async function change(callback, action) {
    if (changing || signal.aborted) return;
    const prompt = {
      cancel: label('Отменить заявку на перезвон?', 'Cancel this callback?'),
      now: label('Поставить заявку в очередь сейчас?', 'Queue this callback now?'),
      redial: label('Создать новую заявку на один звонок?', 'Queue one new call?'),
    };
    changing = true;
    ++revisionID;
    try {
      if (!await askConfirm(prompt[action] + ' ' + callback.number, {danger:action === 'cancel'}) || signal.aborted) return;
      await api(endpoint + '/action' + scope, {method:'POST', body:JSON.stringify({id:callback.id, action}), signal});
      setMsg(notice, action === 'cancel' ? label('Заявка отменена', 'Callback cancelled') :
        label('Заявка в очереди. Сначала позвоним свободному оператору.', 'Queued. An available agent will be called first.'), 'ok');
    } catch (error) {
      if (!signal.aborted) setMsg(notice, error.status === 409
        ? label('Состояние изменилось или очередь заполнена. Проверьте список.', 'The state changed or the queue is full. Check the list.')
        : label('Не удалось изменить заявку', 'Could not change callback'), 'err');
    } finally {
      changing = false;
      previous = undefined;
      refresh();
    }
  }
  async function refresh() {
    if (loading || changing || !panel.open || signal.aborted) return;
    loading = true;
    const requestID = revisionID;
    try {
      const {callbacks} = await api(endpoint + scope, {signal});
      if (signal.aborted || !panel.open || requestID !== revisionID) return;
      const now = Date.now();
      const revision = JSON.stringify([lang, callbacks, callbacks.map(c => c.next_ms > now)]);
      if (previous === revision) return;
      const finished = callbacks.filter(c => ['completed','failed','expired'].includes(c.status));
      const answered = finished.filter(c => c.status === 'completed').length;
      metrics.textContent = finished.length ? label('Успешные звонки в списке · ', 'Completed calls in list · ') +
        answered + label(' из ', ' of ') + finished.length + ' (' + Math.round(100 * answered / finished.length) + '%)' : '';
      const rows = callbacks.map(callback => {
        const row = document.createElement('article');
        row.className = 'sip-callback-row';
        const info = document.createElement('div'), title = document.createElement('strong');
        const status = document.createElement('span'), detail = document.createElement('small');
        const controls = document.createElement('div');
        const waiting = callback.status === 'waiting';
        const delayed = waiting && callback.next_ms > now;
        title.textContent = callback.number + ' · ' + t('sip_queue_number') + ' ' + callback.extension;
        status.className = 'sip-callback-status';
        status.dataset.state = callback.status;
        status.textContent = delayed ? label('Повтор запланирован', 'Retry scheduled') : statuses[callback.status] || callback.status;
        const next = delayed ? label('Повтор ', 'Retry ') + date(callback.next_ms) : '';
        detail.textContent = [label('Попытки ', 'Attempts ') + (callback.attempts || 0) + '/' + (callback.max_attempts || 1),
          reasons[callback.reason], next || date(callback.finished_ms || callback.queued_ms)].filter(Boolean).join(' · ');
        info.append(title, detail);
        if (delayed) controls.append(directoryButton(label('В очередь сейчас','Queue now'), () => change(callback,'now')));
        if (waiting) controls.append(directoryButton(label('Отменить','Cancel'), () => change(callback,'cancel')));
        if (['failed','expired'].includes(callback.status) && !callback.reissued && callback.reason !== 'destination_rejected') {
          controls.append(directoryButton(label('Перезвонить','Call again'), () => change(callback,'redial')));
        }
        row.append(info, status, controls);
        return row;
      });
      results.replaceChildren(...rows);
      if (!rows.length) results.textContent = label('Обратных звонков пока нет', 'No callbacks yet');
      previous = revision;
    } catch {
      if (!signal.aborted && requestID === revisionID) {
        metrics.textContent = '';
        results.textContent = label('Не удалось загрузить обратные звонки', 'Could not load callbacks');
        previous = undefined;
      }
    } finally {
      loading = false;
      if (requestID !== revisionID && !changing) refresh();
    }
  }
  panel.addEventListener('toggle', refresh);
  return {panel, refresh};
}

const sipWrapupOutcomes = ['resolved','follow_up','transferred','other'];

function sipWrapupOverview(tenant, signal) {
  const panel = document.createElement('details');
  panel.className = 'sip-queue-stats';
  const summary = document.createElement('summary');
  summary.textContent = t('sip_wrap_results');
  const results = document.createElement('div');
  panel.append(summary,results);
  panel.addEventListener('toggle', async () => {
    if (!panel.open) return;
    try {
      const endpoint = '/api/v1/sip/queues/wrapups' + (tenant ? '?tenant_id=' + encodeURIComponent(tenant.id) : '');
      const { calls } = await api(endpoint, { signal });
      if (signal.aborted) return;
      results.replaceChildren();
      if (!calls.length) results.textContent = t('sip_wrap_empty');
      for (const call of calls) {
        const row = document.createElement('p');
        row.className = 'sip-wrap-result';
        const state = call.outcome ? t('sip_wrap_' + call.outcome) : t('sip_wrap_pending');
        row.textContent = [call.agent, call.caller, t('sip_queue_number') + ' ' + call.queue, state, call.note].filter(Boolean).join(' · ');
        results.append(row);
      }
    } catch {
      if (!signal.aborted) results.textContent = t('sip_wrap_error');
    }
  });
  return panel;
}

function sipQueueStatistics(tenant, signal) {
  const panel = document.createElement('details');
  panel.className = 'sip-queue-stats';
  const summary = document.createElement('summary');
  summary.textContent = t('sip_stats_title');
  const period = document.createElement('form');
  period.className = 'sip-stats-period';
  const today = new Date();
  const firstDay = new Date(today);
  firstDay.setDate(today.getDate() - 6);
  const [from, to] = [[t('sip_stats_from'), firstDay], [t('sip_stats_to'), today]].map(([label, date]) => {
    const field = document.createElement('label');
    field.className = 'field';
    const input = document.createElement('input');
    input.className = 'field-input';
    input.type = 'date';
    input.required = true;
    input.value = calDayKey(date);
    field.append(label, input);
    period.append(field);
    return input;
  });
  const submit = document.createElement('button');
  submit.type = 'submit';
  submit.className = 'btn-spray';
  submit.textContent = t('sip_stats_show');
  period.append(submit);
  const note = document.createElement('p');
  note.className = 'meta';
  note.textContent = t('sip_stats_note');
  const status = document.createElement('p');
  status.setAttribute('role', 'status');
  const results = document.createElement('div');
  results.className = 'sip-stats-results';
  panel.append(summary, period, note, status, results);

  function duration(milliseconds) {
    if (milliseconds == null) return '—';
    const seconds = Math.round(milliseconds / 1000);
    const minutes = Math.floor(seconds / 60);
    const short = `${String(minutes % 60).padStart(2, '0')}:${String(seconds % 60).padStart(2, '0')}`;
    return minutes < 60 ? short : `${Math.floor(minutes / 60)}:${short}`;
  }

  function report(title, identity, entries) {
    const section = document.createElement('section');
    const heading = document.createElement('h3');
    heading.textContent = t(title);
    section.append(heading);
    const scroll = document.createElement('div');
    scroll.className = 'org-table-wrap';
    scroll.tabIndex = 0;
    scroll.setAttribute('role', 'region');
    scroll.setAttribute('aria-label', heading.textContent);
    const table = document.createElement('table');
    table.className = 'admin-users-table';
    table.setAttribute('role', 'table');
    const header = table.createTHead();
    header.setAttribute('role', 'rowgroup');
    const fields = header.insertRow();
    fields.setAttribute('role', 'row');
    const metrics = ['sip_stats_answered', 'sip_stats_missed', 'sip_stats_wait', 'sip_stats_talk'];
    for (const key of [identity, ...metrics]) {
      const cell = document.createElement('th');
      cell.scope = 'col';
      cell.setAttribute('role', 'columnheader');
      cell.textContent = t(key);
      fields.append(cell);
    }
    const body = table.createTBody();
    body.setAttribute('role', 'rowgroup');
    for (const line of entries) {
      const row = body.insertRow();
      row.setAttribute('role', 'row');
      const name = row.insertCell();
      name.setAttribute('role', 'cell');
      name.textContent = line.name || line.extension;
      if (line.name) {
        const extension = document.createElement('span');
        extension.className = 'sip-queue-agent-extension';
        extension.textContent = line.extension;
        name.append(extension);
      }
      const values = [fmtNum(line.answered), fmtNum(line.missed), duration(line.average_wait_ms), duration(line.average_talk_ms)];
      for (const [index, value] of values.entries()) {
        const cell = row.insertCell();
        cell.setAttribute('role', 'cell');
        const label = document.createElement('span');
        label.className = 'sip-stats-metric-label';
        label.setAttribute('aria-hidden', 'true');
        label.textContent = t(metrics[index]);
        const measurement = document.createElement('span');
        measurement.className = 'sip-stats-value';
        measurement.textContent = value;
        cell.append(label, measurement);
      }
    }
    scroll.append(table);
    section.append(scroll);
    return section;
  }

  let loaded = false;
  let pending = false;
  async function load() {
    if (pending || signal.aborted) return;
    results.replaceChildren();
    const start = new Date(`${from.value}T00:00:00`);
    const end = new Date(`${to.value}T00:00:00`);
    end.setDate(end.getDate() + 1);
    if (!(start < end)) {
      setMsg(status, t('sip_stats_period_error'), 'err');
      return;
    }
    pending = true;
    from.disabled = to.disabled = submit.disabled = true;
    setMsg(status, t('sip_stats_loading'));
    const query = new URLSearchParams({ from: start.toISOString(), to: end.toISOString() });
    if (tenant) query.set('tenant_id', tenant.id);
    try {
      const { queues, agents } = await api(`/api/v1/sip/queues/stats?${query}`, { signal });
      if (signal.aborted) return;
      if (queues.length) results.append(report('sip_stats_queues', 'sip_queue_number', queues));
      if (agents.length) results.append(report('sip_stats_agents', 'sip_supervisor_agent', agents));
      setMsg(status, queues.length || agents.length ? '' : t('sip_stats_empty'));
      loaded = true;
    } catch {
      if (!signal.aborted) setMsg(status, t('sip_stats_error'), 'err');
    } finally {
      pending = false;
      from.disabled = to.disabled = submit.disabled = false;
    }
  }
  panel.addEventListener('toggle', () => {
    if (panel.open && !loaded) load();
  });
  period.addEventListener('submit', event => {
    event.preventDefault();
    load();
  });
  return panel;
}

async function loadSIPAudioList(endpoint, host, empty) {
  try {
    const {items}=await api(endpoint);
    host.replaceChildren();
    if (!items.length) {host.textContent=empty;return;}
    for(const entry of items){
      const row=document.createElement('div');row.className='alias-row';
      const text=document.createElement('span');text.textContent=`${entry.caller} → ${entry.recipient} · ${new Date(entry.created_at*1000).toLocaleString()} · ${entry.seconds} ${mailImageText('с','s')}`;
      const play=directoryButton(mailImageText('Прослушать','Play'),async()=>{
        play.disabled=true;
        try {
          const res=await fetch(`${endpoint}/${encodeURIComponent(entry.id)}`,{headers:{Authorization:`Bearer ${state.tokens.access_token}`}});
          if(!res.ok)throw Error(mailImageText('Запись недоступна','Audio unavailable'));
          const url=URL.createObjectURL(await res.blob());
          const audio=document.createElement('audio');audio.controls=true;audio.src=url;
          audio.addEventListener('loadeddata',()=>URL.revokeObjectURL(url),{once:true});
          play.replaceWith(audio);audio.play().catch(()=>{});
        } catch(error) {play.textContent=error.message;play.disabled=false;}
      });
      row.append(text,play);host.append(row);
    }
  } catch(error) {host.textContent=error.message;}
}

async function openSIPExtension(user) {
  if (!user) return;
  const dialog = directoryDialog(`${t('sip_phone')} · ${user.email}`, 'org-editor');
  const endpoint = '/api/v1/admin/users/' + encodeURIComponent(user.id) + '/sip';
  const form = document.createElement('form');
  form.className = 'migration-form';
  const label = document.createElement('label');
  label.className = 'field-label';
  label.textContent = t('sip_number');
  const number = document.createElement('input');
  number.className = 'field-input';
  number.inputMode = 'numeric';
  number.pattern = '[0-9]{2,8}';
  number.required = true;
  label.append(number);
  const credentials = document.createElement('pre');
  const status = document.createElement('p');
  status.setAttribute('role','status');
  const save = directoryButton(t('save'), null, true);
  save.type = 'submit';
  form.append(label,save,credentials,status);
  dialog.append(form);
  dialog.showModal();
  save.disabled = true;
  try {
    const current = await api(endpoint);
    number.value = current.extension;
  } catch (error) {
    if (error.status !== 404) {
      setMsg(status,error.message,'err');
      return;
    }
  }
  save.disabled = false;
  form.onsubmit = async event => {
    event.preventDefault();
    if (number.defaultValue && !await askConfirm(mailImageText('Текущий SIP-пароль будет заменён. Продолжить?', 'Replace the existing SIP password?'),{danger:true})) return;
    save.disabled = true;
    credentials.textContent = '';
    setMsg(status,'');
    try {
      const account = await api(endpoint,{method:'PUT',body:JSON.stringify({extension:number.value})});
      number.defaultValue = account.extension;
      credentials.textContent = `${account.auth_username}\n${account.password}`;
      setMsg(status,mailImageText('Сохраните SIP-пароль. Он показан один раз.', 'Save the SIP password. It is shown once.'),'ok');
    } catch (error) {
      setMsg(status,error.message,'err');
    } finally { save.disabled = false; }
  };
  number.defaultValue = number.value;
}

async function openSIPServiceCodes(tenant) {
  const account = state.me?.id;
  const dialog = directoryDialog(t('sip_service_codes') + ' · ' + tenant.name);
  const endpoint = '/api/v1/admin/tenants/' + encodeURIComponent(tenant.id) + '/sip/service-codes';
  const status = document.createElement('p');
  status.className = 'msg';
  status.setAttribute('role', 'status');
  dialog.append(status);
  const active = () => dialog.open && state.me?.id === account;
  try {
    let settings = await api(endpoint);
    if (!active()) return;

    const form = document.createElement('form');
    form.className = 'sip-notification-panel';
    const title = document.createElement('h3');
    title.textContent = t('sip_time_service');
    const enabled = document.createElement('input');
    enabled.type = 'checkbox';
    const activation = document.createElement('label');
    activation.append(enabled, ' ' + mailImageText('Озвучивать дату, день недели и время с секундами', 'Announce the date, weekday and time with seconds'));
    const number = document.createElement('input');
    number.type = 'tel';
    number.maxLength = 9;
    number.pattern = '[*][0-9]{2,8}';
    number.placeholder = '*100';
    const zone = document.createElement('input');
    zone.maxLength = 128;
    zone.placeholder = 'Europe/Moscow';
    zone.spellcheck = false;
    const zones = document.createElement('datalist');
    zones.id = dialog.querySelector('h2').id + '-zones';
    zone.setAttribute('list', zones.id);
    for (const item of Intl.supportedValuesOf?.('timeZone') || []) zones.append(new Option(item));

    const fields = document.createElement('div');
    fields.className = 'communications-fields';
    for (const [label, input] of [[mailImageText('Код набора', 'Dial code'), number], [mailImageText('Часовой пояс', 'Time zone'), zone]]) {
      const field = document.createElement('label');
      field.className = 'field';
      input.className = 'field-input';
      input.required = true;
      field.append(label, input);
      fields.append(field);
    }
    const save = document.createElement('button');
    save.type = 'submit';
    save.className = 'btn-primary';
    save.textContent = t('save');
    const actions = document.createElement('div');
    actions.className = 'communications-actions';
    actions.append(save);
    form.append(title, activation, fields, zones, actions);

    const serviceTitle = document.createElement('h3');
    serviceTitle.textContent = t('sip_builtin_codes');
    const serviceList = document.createElement('ul');
    serviceList.className = 'sip-phone-list';
    function codeRow(label, number) {
      const row = document.createElement('li'), code = document.createElement('code');
      code.textContent = number;
      row.append(label, code);
      return row;
    }
    const queueTitle = document.createElement('h3');
    queueTitle.textContent = mailImageText('Коды операторов очереди', 'Queue agent codes');
    const help = document.createElement('p');
    help.className = 'meta';
    help.textContent = mailImageText('После кода наберите номер своей очереди.', 'Enter your queue extension immediately after the prefix.');
    const list = document.createElement('ul');
    list.className = 'sip-phone-list';
    for (const entry of settings.queue) {
      list.append(codeRow(t('sip_queue_' + entry.action), entry.prefix));
    }
    dialog.insertBefore(form, status);
    dialog.append(serviceTitle, serviceList, queueTitle, help, list);

    const apply = () => {
      enabled.checked = settings.time.enabled;
      number.value = settings.time.code;
      zone.value = settings.time.time_zone;
      const services = settings.services || [];
      serviceTitle.hidden = serviceList.hidden = services.length === 0;
      serviceList.replaceChildren(...services.map(service => codeRow(t('sip_' + service.action), service.code)));
    };
    apply();
    form.onsubmit = async event => {
      event.preventDefault();
      if (!active()) return;
      save.disabled = true;
      setMsg(status, '');
      try {
        settings = await api(endpoint, {
          method: 'PUT',
          body: JSON.stringify({revision: settings.revision, time: {
            enabled: enabled.checked, code: number.value.trim(), time_zone: zone.value.trim()
          }})
        });
        if (active()) {
          apply();
          setMsg(status, mailImageText('Настройки сохранены.', 'Settings saved.'), 'ok');
        }
      } catch (failure) {
        if (active()) setMsg(status, failure.message, 'err');
      } finally {
        save.disabled = false;
      }
    };
  } catch (failure) {
    if (active()) setMsg(status, failure.message, 'err');
  }
}

async function openSIPPickupGroups(tenant) {
  const account = state.me?.id;
  const dialog = directoryDialog(t('sip_pickup_groups') + ' · ' + tenant.name);
  const endpoint = '/api/v1/admin/tenants/' + encodeURIComponent(tenant.id) + '/sip/pickup-groups';
  const active = () => dialog.open && state.me?.id === account;
  const status = document.createElement('p');
  status.className = 'msg';
  status.setAttribute('role', 'status');
  dialog.append(status);
  try {
    let settings = await api(endpoint);
    if (!active()) return;

    const form = document.createElement('form');
    form.className = 'sip-notification-panel';
    const groupList = document.createElement('div');
    groupList.className = 'sip-notification-panel';
    const empty = document.createElement('p');
    empty.className = 'meta';
    empty.textContent = mailImageText('Группы пока не настроены.', 'No pickup groups are configured.');
    const actions = document.createElement('div');
    actions.className = 'communications-actions';
    const save = document.createElement('button');
    save.type = 'submit';
    save.className = 'btn-primary';
    save.textContent = t('save');
    const editors = new Map();

    function addGroup(group) {
      const row = document.createElement('section');
      row.className = 'communications-card sip-notification-panel';
      const nameLabel = document.createElement('label');
      nameLabel.className = 'field';
      const name = document.createElement('input');
      name.className = 'field-input';
      name.required = true;
      name.maxLength = 80;
      name.value = group.name;
      nameLabel.append(mailImageText('Название группы', 'Group name'), name);

      const pickerLabel = document.createElement('label');
      pickerLabel.className = 'field';
      const picker = document.createElement('select');
      picker.className = 'field-input';
      pickerLabel.append(mailImageText('Добавить участника', 'Add member'), picker);
      const list = document.createElement('ul');
      list.className = 'sip-phone-list';
      const members = new Set(group.members);

      function renderMembers() {
        const labels = new Map(settings.lines.map(line => [line.id, line.extension + ' · ' + line.name]));
        const available = settings.lines.filter(line => !members.has(line.id));
        picker.replaceChildren(new Option(mailImageText('Выберите добавочный', 'Select extension'), ''),
          ...available.map(line => new Option(labels.get(line.id), line.id)));
        picker.disabled = available.length === 0;
        list.hidden = members.size === 0;
        list.replaceChildren(...Array.from(members, id => {
          const item = document.createElement('li');
          const label = labels.get(id) || mailImageText('Недоступная линия', 'Unavailable extension');
          const remove = directoryButton(t('domains_remove'), () => {
            members.delete(id);
            renderMembers();
            picker.focus();
          });
          remove.setAttribute('aria-label', t('domains_remove') + ' ' + label);
          item.append(label, remove);
          return item;
        }));
      }

      picker.onchange = () => {
        if (!picker.value) return;
        members.add(picker.value);
        renderMembers();
      };
      const tools = document.createElement('div');
      tools.className = 'communications-actions';
      tools.append(directoryButton(mailImageText('Удалить группу', 'Remove group'), () => {
        editors.delete(row);
        row.remove();
        empty.hidden = editors.size !== 0;
      }));
      row.append(nameLabel, list, pickerLabel, tools);
      editors.set(row, {name, members});
      renderMembers();
      groupList.append(row);
      empty.hidden = true;
      return name;
    }

    actions.append(directoryButton(mailImageText('Добавить группу', 'Add group'), () =>
      addGroup({name:'', members:[]}).focus()), save);
    form.append(empty, groupList, actions);
    dialog.insertBefore(form, status);
    settings.groups.forEach(addGroup);
    form.onsubmit = async event => {
      event.preventDefault();
      if (!active() || save.disabled) return;
      const groups = Array.from(editors.values(), editor => ({
        name: editor.name.value.trim(), members: Array.from(editor.members),
      }));
      if (groups.some(group => group.members.length < 2)) {
        setMsg(status, mailImageText('Добавьте в каждую группу хотя бы два добавочных.', 'Add at least two extensions to each group.'), 'err');
        return;
      }
      form.inert = true;
      save.disabled = true;
      setMsg(status, '');
      try {
        settings = await api(endpoint, {method:'PUT', body:JSON.stringify({revision: settings.revision, groups})});
        if (active()) setMsg(status, mailImageText('Группы сохранены.', 'Pickup groups saved.'), 'ok');
      } catch (failure) {
        if (active()) setMsg(status, failure.message, 'err');
      } finally {
        form.inert = false;
        save.disabled = false;
      }
    };
  } catch (failure) {
    if (active()) setMsg(status, failure.message, 'err');
  }
}

let sipAdminTenants = [];
let sipAdminDomains = [];
let sipAdminRequest = 0;
const sipAdminTenant = $('sip-admin-tenant');
const sipAdminDomain = $('sip-admin-domain');
const sipAdminOrganizationActions = [
  [$('sip-admin-organization'), tenant => openAdminSIP(tenant)],
  [$('sip-admin-service-codes'), tenant => openSIPServiceCodes(tenant)],
  [$('sip-admin-pickup-groups'), tenant => openSIPPickupGroups(tenant)],
  [$('sip-admin-voice-notifications'), tenant => openSIPVoiceNotifications(tenant)],
  [$('sip-admin-queue-music'), tenant => openSIPHoldMusic(tenant)],
  [$('sip-admin-diagnostics'), tenant => openSIPDiagnostics(tenant)],
  [$('sip-admin-supervisor'), tenant => openSIPQueueOverview(tenant)],
];

function canManageTelephony(account) {
  return !!account?.is_admin;
}

function syncSIPActions() {
  const tenant = sipAdminTenants.find(item => item.id === sipAdminTenant.value);
  const account = state.me;
  const organizationAdmin = account?.is_global_admin || account?.admin_scope === 'tenant';
  for (const [button] of sipAdminOrganizationActions) {
    const supervisor = button.id === 'sip-admin-supervisor';
    button.hidden = supervisor ? !account?.can_view_sip_queues : !organizationAdmin;
    button.disabled = !tenant;
  }
  const hasDomain = sipAdminDomains.some(domain => domain.id === sipAdminDomain.value);
  for (const id of ['sip-admin-routing', 'sip-admin-call-log', 'sip-admin-provisioning', 'sip-admin-hold-music']) $(id).disabled = !hasDomain;
}

async function refreshSIPDomains(preferred = '') {
  const request = ++sipAdminRequest;
  const account = state.me?.id;
  const tenant = sipAdminTenant.value;
  sipAdminDomains = [];
  sipAdminDomain.replaceChildren();
  sipAdminDomain.disabled = true;
  syncSIPActions();
  if (!tenant) return;
  try {
    const {domains} = await api('/api/v1/admin/domains?tenant_id=' + encodeURIComponent(tenant));
    if (request !== sipAdminRequest || state.me?.id !== account) return;
    sipAdminDomains = domains || [];
    sipAdminDomain.replaceChildren(...sipAdminDomains.map(domain => new Option(domain.name, domain.id)));
    if (sipAdminDomains.some(domain => domain.id === preferred)) sipAdminDomain.value = preferred;
    sipAdminDomain.disabled = sipAdminDomains.length < 2;
    syncSIPActions();
    setMsg($('sip-admin-msg'), sipAdminDomains.length ? '' : mailImageText('Нет доступных доменов.', 'No domains available.'));
  } catch (error) {
    if (request === sipAdminRequest && state.me?.id === account) setMsg($('sip-admin-msg'), error.message, 'err');
  }
}

async function refreshTelephony() {
  const request = ++sipAdminRequest;
  const account = state.me;
  const preferred = sipAdminTenant.value || tenantNav.tenantID || account?.tenant_id;
  const preferredDomain = sipAdminDomain.value || account?.domain_id;
  sipAdminTenant.disabled = true;
  sipAdminTenants = [];
  sipAdminDomains = [];
  sipAdminDomain.replaceChildren();
  sipAdminDomain.disabled = true;
  syncSIPActions();
  $('sip-admin-bootstrap').hidden = !account?.is_global_admin;
  $('sip-admin-provisioning-listener').hidden = !account?.is_global_admin;
  if (!canManageTelephony(account)) {
    sipAdminTenant.replaceChildren();
    setMsg($('sip-admin-msg'), mailImageText('Доступно администраторам.', 'Available to administrators.'));
    return;
  }
  try {
    const {tenants} = await api('/api/v1/admin/tenants');
    if (request !== sipAdminRequest || state.me?.id !== account.id) return;
    sipAdminTenants = tenants || [];
    sipAdminTenant.replaceChildren(...sipAdminTenants.map(tenant => new Option(tenant.name, tenant.id)));
    if (sipAdminTenants.some(tenant => tenant.id === preferred)) sipAdminTenant.value = preferred;
    sipAdminTenant.disabled = sipAdminTenants.length < 2;
    if (sipAdminTenants.length) await refreshSIPDomains(preferredDomain);
    else setMsg($('sip-admin-msg'), mailImageText('Нет доступных организаций.', 'No organizations available.'));
  } catch (error) {
    if (request === sipAdminRequest && state.me?.id === account.id) setMsg($('sip-admin-msg'), error.message, 'err');
  }
}

sipAdminTenant.addEventListener('change', () => refreshSIPDomains());
sipAdminDomain.addEventListener('change', syncSIPActions);
$('sip-admin-routing').addEventListener('click', () => {
  const tenant = sipAdminTenants.find(item => item.id === sipAdminTenant.value);
  const domain = sipAdminDomains.find(item => item.id === sipAdminDomain.value);
  if (tenant && domain) openAdminSIP(tenant, domain);
});
$('sip-admin-hold-music').addEventListener('click', () => {
  const tenant = sipAdminTenants.find(item => item.id === sipAdminTenant.value);
  const domain = sipAdminDomains.find(item => item.id === sipAdminDomain.value);
  if (tenant && domain) openSIPHoldMusic(tenant, domain);
});
for (const [button, open] of sipAdminOrganizationActions) {
  button.addEventListener('click', () => {
    const tenant = sipAdminTenants.find(item => item.id === sipAdminTenant.value);
    if (tenant) open(tenant);
  });
}

async function openCommunicationBootstrap(section, status, view) {
  if (!state.me?.is_global_admin) return;
  try {
    await refreshSettings();
    if (!settingsState.all?.schema?.[section]) throw new Error(t('config_no_results'));
    await openAdminConfig(section, view);
  } catch (error) {
    setMsg(status, error.message, 'err');
  }
}
$('sip-admin-bootstrap').addEventListener('click', () => openCommunicationBootstrap('sip', $('sip-admin-msg')));
$('sip-admin-provisioning-listener').addEventListener('click', () =>
  openCommunicationBootstrap('sip', $('sip-admin-msg'), 'provisioning'));

function openSIPCallLog(tenant, selectedDomain, domains) {
  const label = mailImageText;
  const dialog = directoryDialog(t('sip_call_log') + ' · ' + tenant.name, 'sip-diagnostics sip-call-log');
  const controller = new AbortController();
  const form = document.createElement('form'), filters = document.createElement('div');
  filters.className = 'communications-fields';
  function field(title, control) {
    const field = document.createElement('label');
    field.className = 'field-label';
    control.className = 'field-input';
    field.append(title, control);
    filters.append(field);
    return control;
  }
  const scope = field(t('sip_admin_domain'), document.createElement('select'));
  if (state.me?.is_global_admin || state.me?.admin_scope === 'tenant') {
    scope.add(new Option(label('Все домены организации', 'All organization domains'), ''));
  }
  for (const domain of domains) scope.add(new Option(domain.name, domain.id));
  scope.value = selectedDomain.id;
  const direction = field(label('Направление', 'Direction'), document.createElement('select'));
  for (const [value, caption] of [
    ['', label('Все вызовы', 'All calls')],
    ['internal', label('Внутренние', 'Internal')],
    ['inbound', label('Входящие', 'Inbound')],
    ['outbound', label('Исходящие', 'Outbound')],
  ]) direction.add(new Option(caption, value));
  const from = field(label('Начало периода', 'Start date'), document.createElement('input'));
  const to = field(label('Конец периода', 'End date'), document.createElement('input'));
  from.type = to.type = 'date';
  from.required = to.required = true;
  const localDate = date => [
    date.getFullYear(), String(date.getMonth() + 1).padStart(2, '0'), String(date.getDate()).padStart(2, '0'),
  ].join('-');
  const today = new Date(), weekAgo = new Date(today);
  weekAgo.setDate(today.getDate() - 6);
  from.value = localDate(weekAgo);
  to.value = localDate(today);
  const search = field(label('Номер, транк или Call-ID', 'Number, trunk or Call-ID'), document.createElement('input'));
  search.type = 'search';
  search.maxLength = 256;
  const apply = directoryButton(label('Найти звонки', 'Find calls'), null, true);
  apply.type = 'submit';
  form.append(filters, apply);
  const results = document.createElement('div');
  results.className = 'sip-diagnostics-items';
  const paging = document.createElement('div');
  paging.className = 'communications-actions';
  const status = document.createElement('p');
  status.className = 'msg';
  status.setAttribute('role', 'status');
  const prev = directoryButton(label('Назад', 'Previous'), () => load(page - 1));
  const next = directoryButton(label('Вперёд', 'Next'), () => load(page + 1));
  const indicator = document.createElement('span');
  indicator.className = 'meta';
  paging.append(prev, indicator, next);
  dialog.append(form, status, results, paging);
  dialog.addEventListener('close', () => controller.abort(), {once: true});

  const text = (tag, content, style) => {
    const node = document.createElement(tag);
    node.textContent = content;
    if (style) node.className = style;
    return node;
  };
  const date = value => new Date(value).toLocaleString(lang);
  const callCard = sipCallCardRenderer(label, text, date);
  let page = 0, filtersSnapshot, inFlight = 0;
  async function load(index) {
    const request = ++inFlight;
    prev.disabled = next.disabled = true;
    const params = new URLSearchParams(filtersSnapshot);
    params.set('page', index);
    try {
      setMsg(status, label('Загрузка…', 'Loading…'));
      const { calls, has_more: more } = await api('/api/v1/admin/sip/calls?' + params, {signal: controller.signal});
      if (request !== inFlight || controller.signal.aborted) return;
      page = index;
      indicator.textContent = label('Страница ', 'Page ') + (page + 1);
      results.replaceChildren(...calls.map(call => callCard(call, new Set())));
      setMsg(status, calls.length ? '' : label('За этот период звонков не найдено.', 'No calls matched this period.'));
      prev.disabled = page === 0;
      next.disabled = !more;
    } catch (error) {
      if (request !== inFlight || controller.signal.aborted) return;
      indicator.textContent = '';
      results.replaceChildren();
      setMsg(status, error.message, 'err');
    }
  }
  function applyFilters() {
    const start = new Date(from.value + 'T00:00:00'), end = new Date(to.value + 'T00:00:00');
    end.setDate(end.getDate() + 1);
    const until = new Date(Math.min(end.getTime(), Date.now() + 1000));
    if (!(until > start) || until - start > 32*86400000) {
      setMsg(status, label('Укажите период до 31 дня.', 'Select a period of up to 31 days.'), 'err');
      return;
    }
    filtersSnapshot = {
      tenant_id: tenant.id, domain_id: scope.value, direction: direction.value,
      from: start.toISOString(), to: until.toISOString(), q: search.value.trim(),
    };
    load(0);
  }
  form.onsubmit = event => { event.preventDefault(); applyFilters(); };
  applyFilters();
}

$('sip-admin-call-log').addEventListener('click', () => {
  const tenant = sipAdminTenants.find(item => item.id === sipAdminTenant.value);
  const domain = sipAdminDomains.find(item => item.id === sipAdminDomain.value);
  if (tenant && domain) openSIPCallLog(tenant, domain, sipAdminDomains);
});
