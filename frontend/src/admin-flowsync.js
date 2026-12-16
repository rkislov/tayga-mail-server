// Keep diagnostics and recovery bound to the login that opened the dialog,
// including retries after token refresh.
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
  const eventTime = e => time(e.at) + (e.before_start ? tr(' · до запуска',' · before start') : '');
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
  const period = make('select','field-input');
  period.setAttribute('aria-label',tr('Период','Period'));
  period.add(new Option(tr('За сутки','Last 24 hours'),''));
  period.add(new Option(tr('После запуска','Since startup'),'current'));
  period.add(new Option(tr('До запуска','Before startup'),'previous'));
  period.hidden = true;
  const errors = checkbox(tr('Только ошибки','Errors only'));
  const heading = make('div','fs-account');
  const start = make('div','fs-note');
  heading.append(make('h3','',tr('Запросы','Requests')),start);
  filters.append(heading,protocol,period,errors.label);
  const warning = make('p','fs-error');
  warning.setAttribute('role','status');
  warning.hidden = true;
  warning.textContent = tr('История может быть неполной. Проверьте журнал сервера.','History may be incomplete. Check the server log.');
  const list = make('section','fs-list');
  const foot = make('p','fs-note');
  dialog.append(toolbar,summary,devices,failure,filters,warning,list,foot);
  let snapshot, timer, recovery;
  function showRecovery() {
    if (!snapshot?.enabled) {
      recovery?.remove();
      recovery = null;
      return;
    }
    // Polling the diagnostics must not reset a selection or resubmit a request.
    if (recovery) return;
    const section = recovery = make('details','fs-recovery');
    const content = make('div','fs-recovery-content');
    const notice = make('div','fs-note');
    notice.setAttribute('role','status');
    const controls = make('div','fs-recovery-row');
    const base = endpoint + '/folders';
    const available = () => active() && snapshot?.enabled && recovery === section;
    const options = {signal:controller.signal,cache:'no-store',_guard:() => {
      if (!available()) throw new Error(t('session_expired'));
    }};
    const roles = {...folderLabels, sent:folderLabels.sentitems, trash:folderLabels.deleteditems, junk:folderLabels.junkemail};
    const number = new Intl.NumberFormat(tr('ru-RU','en-GB'));
    const name = f => Object.hasOwn(roles,f.role) && roles[f.role] !== f.name ? roles[f.role]+' ('+f.name+')' : f.name;
    const count = f => tr('Писем в папке','Messages in folder')+' · '+number.format(f.total);
    let busy = false;
    section.append(make('summary','',tr('Восстановление синхронизации папки EWS','Recover EWS folder sync')),content);
    content.append(controls,notice);
    failure.after(section);
    section.ontoggle = () => {
      if (busy) return;
      controls.replaceChildren();
      if (section.open) void loadFolders();
    };
    function report(text, error = false) {
      notice.className = error ? 'fs-error' : 'fs-note';
      notice.textContent = text;
    }
    async function loadFolders() {
      if (busy || !available() || !section.open) return;
      busy = true;
      controls.replaceChildren();
      report(tr('Загрузка папок…','Loading folders…'));
      try {
        const {folders} = await api(base,options);
        if (!available() || !section.open) return;
        if (!folders.length) return report(tr('В ящике нет доступных папок.','No folders are available in this mailbox.'));
        const select = make('select','field-input');
        const prompt = tr('Выберите папку','Select a folder');
        select.setAttribute('aria-label',prompt);
        select.add(new Option(prompt,''));
        for (const f of folders) select.add(new Option(name(f),f.id));
        const selected = () => folders.find(f => f.id && f.id === select.value);
        const review = directoryButton(tr('Продолжить','Continue'), () => {
          const f = selected();
          if (busy || !available() || !section.open || !f) return;
          const cancel = directoryButton(tr('Отмена','Cancel'), () => {
            controls.replaceChildren(select,review);
            select.onchange();
            select.focus();
          });
          const confirm = directoryButton(tr('Подтвердить восстановление','Confirm recovery'), () => {
            if (controls.contains(confirm)) void schedule(f);
          }, true);
          const target = make('strong','fs-recovery-target');
          target.append(make('bdi','',user.email),' · ',make('bdi','',name(f)),' · '+count(f));
          controls.replaceChildren(target,cancel,confirm);
          report(tr('При следующей синхронизации все EWS-клиенты пользователя получат обновления этой папки. Возможна повторная загрузка писем. Письма на сервере не изменятся.',
            'All EWS clients for this user will receive updates for this folder on their next sync. Messages may download again. Mail on the server will stay unchanged.'));
          cancel.focus();
        });
        select.onchange = () => {
          const f = selected();
          review.disabled = !f;
          report(f ? count(f)+(f.requested_at ? tr(' · Последний запрос ',' · Last request ')+time(f.requested_at) : '') : '');
        };
        select.onchange();
        controls.replaceChildren(select,review);
      } catch {
        if (!available()) return;
        report(tr('Не удалось загрузить список папок.','Could not load folders.'),true);
        controls.replaceChildren(directoryButton(tr('Повторить','Retry'),loadFolders));
      } finally { busy = false; }
    }
    async function schedule(f) {
      if (busy || !available() || !section.open) return;
      busy = true;
      controls.replaceChildren();
      report(tr('Отправка запроса…','Sending request…'));
      try {
        const result = await api(base+'/'+encodeURIComponent(f.id)+'/recover',{
          ...options,method:'POST',body:JSON.stringify({folder_id:f.id})
        });
        if (!available()) return;
        if (result?.status !== 'scheduled') throw new Error();
        report(tr('Запрос принят','Recovery scheduled')+' · '+name(f)+' · '+time(result.requested_at));
      } catch (error) {
        if (!available()) return;
        if (error.status === 409) report(tr('Восстановление этой папки уже запрошено.','Recovery was already requested for this folder.'));
        else report(tr('Не удалось подтвердить отправку запроса. Обновите список папок.','Could not confirm the request. Refresh the folder list.'),true);
      } finally {
        busy = false;
        if (available()) controls.replaceChildren(directoryButton(tr('Обновить папки','Refresh folders'),loadFolders));
      }
    }
  }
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
        box.append(make('span','fs-note',last ? tr('Последний обмен','Last sync')+' · '+eventTime(last)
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
      make('span','fs-note',eventTime(e)));
    box.append(line,make('div','',[operation(e),e.code,'HTTP '+e.http].join(' · ')));
    let note = hint(e.code === '0x8004010f' && e.operation === 'RopOpenFolder' ? 'ErrorFolderNotFound' : e.code);
    if (e.protocol === 'ews' && ['ErrorSubscriptionNotFound','ErrorInvalidSubscription'].includes(e.code)) {
      const later = snapshot.events.find(row => row.protocol === 'ews' && !row.code && row.http === 200
        && (row.recovered || row.command === 'Subscribe') && new Date(row.at) > new Date(e.at));
      if (later) {
        note = (later.recovered ? tr('Позже сервер восстановил поток EWS','The server later recovered an EWS stream')
          : tr('Позже сервер создал подписку EWS','The server later created an EWS subscription'))+' · '+time(later.at);
      }
    }
    if (note) box.append(make('div','fs-note',note));
    box.append(make('code','fs-note','ID '+e.request_id));
    failure.append(box);
  }
  function showEvents() {
    if (!snapshot) return;
    period.hidden = !snapshot.started_at;
    if (period.hidden) period.value = '';
    start.textContent = snapshot.started_at ? tr('Запуск узла','Node startup')+' · '+time(snapshot.started_at) : '';
    warning.hidden = !snapshot.history_incomplete;
    foot.textContent = snapshot.started_at ? tr(
      'За последние 24 часа показано до 64 запросов до запуска узла и до 64 после. Учтены только запросы после входа.',
      'Up to 64 authenticated requests before node startup and 64 since startup, within the last 24 hours.'
    ) : tr('До 64 запросов за сутки в памяти узла.','Up to 64 requests in node memory over the past day.');
    const rows = snapshot.events.filter(e => (!protocol.value || e.protocol === protocol.value)
      && (!period.value || (period.value === 'previous') === Boolean(e.before_start))
      && (!errors.input.checked || e.code));
    const previous = new Map(Array.from(list.querySelectorAll('.fs-event')).map(row => [row.dataset.id,row]));
    const scroll = list.scrollTop;
    const focused = document.activeElement;
    const nodes = [];
    let boundary = false;
    for (const e of rows) {
      if (!period.value && e.before_start && !boundary) {
        nodes.push(make('div','fs-boundary',tr('До запуска узла','Before node startup')));
        boundary = true;
      }
      if (previous.has(e.request_id)) { nodes.push(previous.get(e.request_id)); continue; }
      const row = make('details','fs-event');
      row.dataset.id = e.request_id;
      const title = make('summary');
      const source = make('span','',protocols[e.protocol]);
      const client = [e.client,e.device?.slice(0,8)].filter(Boolean).join(' · ');
      if (client) source.append(make('small','fs-note',client));
      const result = e.code || [
        e.app_manifest_requested === false && tr('Клиент не запросил манифесты','Client skipped manifests'),
        e.app_manifest_requested === true && Number.isInteger(e.app_manifest_count) &&
          tr('Выдано манифестов','Manifests served')+' · '+e.app_manifest_count,
        e.wait_disconnected && tr('Клиент закрыл сеанс · MAPI 10','Client disconnected · MAPI 10'),
        e.folder_refresh === 'page' && tr('Восстановление папки','Folder refresh'),
        e.folder_refresh === 'last' && tr('Выдана последняя страница восстановления','Last refresh page served'),
        e.recovered && tr('Поток восстановлен','Recovered stream'),
        e.new_mail && tr('Новая почта','New mail')
      ].filter(Boolean).join(' · ') || 'HTTP '+e.http;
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
      showRecovery();
      showEvents();
      status.textContent = tr('Обновлено в ','Updated at ')+new Date().toLocaleTimeString(tr('ru-RU','en-GB'));
    } catch {
      if (!active()) return;
      snapshot = null;
      showRecovery();
      for (const box of [summary,devices,failure,list,start,foot]) box.replaceChildren();
      devices.hidden = period.hidden = warning.hidden = true;
      status.textContent = tr('Не удалось получить данные','Could not load data');
    } finally { refresh.disabled = false; }
  }
  protocol.onchange = period.onchange = errors.input.onchange = () => {list.scrollTop = 0; showEvents();};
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
