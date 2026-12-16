// Read-only per-account diagnostics. Keep requests and polling bound to the
// login that opened the dialog, including retries after token refresh.
function openFlowSyncDiagnostics(user) {
  if (!user || !state.me?.is_admin) return;
  const tr = mailImageText;
  const actor = state.me.id;
  const endpoint = '/api/v1/admin/users/' + encodeURIComponent(user.id) + '/flowsync';
  const dialog = directoryDialog(tr('Диагностика FlowSync', 'FlowSync diagnostics'), 'fs-diagnostics');
  const controller = new AbortController();
  const active = () => dialog.open && state.me?.is_admin && state.me.id === actor;
  const guard = () => { if (!active()) throw new Error(t('session_expired')); };
  const make = (tag, cls, text) => {
    const node = document.createElement(tag);
    if (cls) node.className = cls;
    if (text != null) node.textContent = text;
    return node;
  };
  const checkbox = text => {
    const label = make('label');
    const input = make('input');
    input.type = 'checkbox';
    label.append(input, text);
    return {label, input};
  };
  const protocols = {ews:'EWS', 'mapi-http':'MAPI/HTTP', activesync:'ActiveSync', autodiscover:'Autodiscover'};
  const date = new Intl.DateTimeFormat(tr('ru-RU','en-GB'), {day:'2-digit', month:'short', hour:'2-digit', minute:'2-digit', second:'2-digit'});
  const time = value => date.format(new Date(value));
  const folderLabels = {
    inbox:tr('Входящие','Inbox'), deleteditems:tr('Удалённые','Deleted Items'), sentitems:tr('Отправленные','Sent Items'),
    calendar:tr('Календарь','Calendar'), tasks:tr('Задачи','Tasks'), contacts:tr('Контакты','Contacts'),
    drafts:tr('Черновики','Drafts'), notes:tr('Заметки','Notes'), archive:tr('Архив','Archive'),
    folder:tr('Другая папка','Other folder'), mail:tr('Почта','Mail'), junkemail:tr('Спам','Junk'),
    recoverableitemsdeletions:tr('Восстанавливаемые','Recoverable Items')
  };
  const folder = e => {
    const key = e.folder?.replace(/^default_|_folder$/g,'');
    return Object.hasOwn(folderLabels,key) ? folderLabels[key] : e.folder;
  };
  const operation = e => [e.operation || e.command, folder(e)].filter(Boolean).join(' · ');
  const auto = checkbox(tr('Автообновление 10 с','Auto-refresh 10 s'));
  const refresh = directoryButton(tr('Обновить','Refresh'), load);
  const status = make('span','fs-note');
  status.setAttribute('role','status');
  const toolbar = make('div','fs-toolbar');
  toolbar.append(make('strong','fs-account',user.email),status,auto.label,refresh);
  const summary = make('section','fs-overview');
  const devices = make('details','fs-devices');
  devices.hidden = true;
  const failure = make('section');
  const filters = make('div','fs-toolbar');
  const protocol = make('select','field-input');
  protocol.setAttribute('aria-label',tr('Протокол','Protocol'));
  protocol.add(new Option(tr('Все протоколы','All protocols'),''));
  for (const [value,name] of Object.entries(protocols)) protocol.add(new Option(name,value));
  const errors = checkbox(tr('Только ошибки','Errors only'));
  filters.append(make('h3','fs-account',tr('Запросы','Requests')),protocol,errors.label);
  const list = make('section','fs-list');
  const foot = make('p','fs-note',tr(
    'До 64 последних запросов после входа за 24 часа на этом узле. История сбрасывается при перезапуске сервера.',
    'Up to 64 authenticated requests on this node in the past 24 hours. History resets on server restart.'
  ));
  dialog.append(toolbar,summary,devices,failure,filters,list,foot);
  let snapshot, timer;
  function showDevices() {
    const rows = snapshot.devices;
    devices.hidden = !rows.length;
    devices.replaceChildren(make('summary','',tr('Устройства ActiveSync','ActiveSync devices')+' · '+rows.length));
    for (const device of rows) {
      const row = make('div','fs-device');
      const client = snapshot.events.find(e => e.device === device.id && e.client)?.client;
      row.append(make('strong','',(client || 'ActiveSync')+' · '+device.id.slice(0,8)),
        make('span','fs-note',tr('Последний запрос','Last request')+' · '+time(device.last_seen)),
        make('span',device.blocked?'fs-error':'',device.blocked?tr('Заблокировано','Blocked'):tr('Разрешено','Allowed')));
      devices.append(row);
    }
  }
  function showSummary() {
    summary.replaceChildren();
    if (!snapshot.enabled) {
      summary.append(make('p','fs-note',tr('FlowSync выключен на этом узле.','FlowSync is disabled on this node.')));
      return;
    }
    function metric(key, line) {
      const box = make('div','fs-metric');
      const last = snapshot.last_sync[key];
      box.append(make('h3','',protocols[key]), make('div','',line));
      if (key !== 'mapi-http' || snapshot.mapi_enabled) {
        box.append(make('span','fs-note',last ? tr('Последний обмен','Last sync')+' · '+time(last.at)
          : tr('Нет данных о синхронизации','No sync data')));
      }
      summary.append(box);
    }
    metric('ews',tr('Подписки','Subscriptions')+' '+snapshot.ews_subscriptions+' · '+tr('Потоки','Streams')+' '+snapshot.ews_streams);
    metric('mapi-http',snapshot.mapi_enabled?tr('Сеансы','Sessions')+' '+snapshot.mapi_sessions+' · '+tr('Подписки','Subscriptions')+' '+snapshot.mapi_registrations+' · '+tr('Ожидания','Waits')+' '+snapshot.mapi_waits:tr('Выключен','Disabled'));
    metric('activesync',tr('Устройства','Devices')+' · '+snapshot.devices.length);
  }
  function hint(code) {
    switch (code) {
      case 'ErrorSubscriptionNotFound': case 'ErrorInvalidSubscription':
        return tr('Проверьте, появился ли новый Subscribe или восстановленный поток EWS.','Check for a new Subscribe or a recovered EWS stream.');
      case 'ErrorFolderNotFound':
        return tr('Проверьте, какую папку запросил клиент и доступна ли она в ящике.','Check which folder the client requested and whether it exists in the mailbox.');
      case '0x80040102': case 'unsupported_operation':
        return tr('Операция не поддерживается. Сверьте её с версией клиента.','Unsupported operation. Check the client version.');
      case 'ErrorAccessDenied': case '0x80070005': case 'HTTP 403':
        return tr('Проверьте права на ящик и блокировку устройства.','Check mailbox permissions and device blocks.');
      case 'mapi_status_10': case 'mapi_status_15':
        return tr('Проверьте, открыл ли клиент новый сеанс MAPI/HTTP.','Check whether the client opened a new MAPI/HTTP session.');
      default: return '';
    }
  }
  function showFailure() {
    const e = snapshot.last_failure;
    failure.replaceChildren();
    if (!e) return;
    const box = make('div','fs-failure');
    const line = make('div','fs-toolbar');
    line.append(make('strong','fs-account',tr('Последняя ошибка','Last error')+' · '+protocols[e.protocol]),
      make('span','fs-note',time(e.at)));
    box.append(line,make('div','',[operation(e),e.code,'HTTP '+e.http].join(' · ')));
    const note = hint(e.code === '0x8004010f' && e.operation === 'RopOpenFolder' ? 'ErrorFolderNotFound' : e.code);
    if (note) box.append(make('div','fs-note',note));
    box.append(make('code','fs-note','ID '+e.request_id));
    failure.append(box);
  }
  function showEvents() {
    if (!snapshot) return;
    const rows = snapshot.events.filter(e => (!protocol.value || e.protocol === protocol.value) && (!errors.input.checked || e.code));
    const previous = new Map(Array.from(list.children).map(row => [row.dataset.id,row]));
    const scroll = list.scrollTop;
    const focused = document.activeElement;
    const nodes = [];
    for (const e of rows) {
      if (previous.has(e.request_id)) { nodes.push(previous.get(e.request_id)); continue; }
      const row = make('details','fs-event');
      row.dataset.id = e.request_id;
      const title = make('summary');
      const source = make('span','',protocols[e.protocol]);
      const client = [e.client,e.device?.slice(0,8)].filter(Boolean).join(' · ');
      if (client) source.append(make('small','fs-note',client));
      const result = e.code || (e.recovered ? tr('Поток восстановлен','Recovered stream') : e.new_mail ? tr('Новая почта','New mail') : 'HTTP '+e.http);
      title.append(make('time','',time(e.at)),source,make('span','',operation(e)),make('span',e.code?'fs-error':'',result));
      const detail = make('div','fs-event-detail');
      detail.append(make('div','',[e.command,'HTTP '+e.http,e.duration_ms+tr(' мс',' ms')].join(' · ')),make('code','','ID '+e.request_id));
      row.append(title,detail);
      nodes.push(row);
    }
    if (!rows.length) nodes.push(make('p','fs-empty',snapshot.events.length?
      tr('Нет запросов по этим фильтрам.','No requests match these filters.'):
      tr('Запросов пока нет. Откройте почтовый клиент и обновите список.','No requests yet. Open the mail client and refresh.')));
    list.replaceChildren(...nodes);
    list.scrollTop = scroll;
    if (focused && list.contains(focused)) focused.focus({preventScroll:true});
  }
  async function load() {
    if (!active() || refresh.disabled) return;
    refresh.disabled = true;
    if (!snapshot) status.textContent = tr('Загрузка…','Loading…');
    try {
      const data = await api(endpoint,{cache:'no-store',signal:controller.signal,_guard:guard});
      if (!active()) return;
      snapshot = data;
      showSummary();
      showDevices();
      showFailure();
      showEvents();
      status.textContent = tr('Обновлено в ','Updated at ')+new Date().toLocaleTimeString(tr('ru-RU','en-GB'));
    } catch {
      if (!active()) return;
      snapshot = null;
      for (const box of [summary,devices,failure,list]) box.replaceChildren();
      devices.hidden = true;
      status.textContent = tr('Не удалось получить данные','Could not load data');
    } finally { refresh.disabled = false; }
  }
  protocol.onchange = errors.input.onchange = () => {list.scrollTop = 0; showEvents();};
  auto.input.onchange = () => {
    clearInterval(timer);
    if (auto.input.checked) timer = setInterval(() => { if (!document.hidden) void load(); },10000);
  };
  const close = () => dialog.close();
  window.addEventListener('tms-products-session-ended',close);
  dialog.addEventListener('close',() => {
    clearInterval(timer);
    controller.abort();
    window.removeEventListener('tms-products-session-ended',close);
  },{once:true});
  void load();
}
