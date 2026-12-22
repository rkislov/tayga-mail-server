/* Desktop navigation and shared Horizon overview. No additional client storage. */
(() => {
  const root = $('app-home');
  if (!root || videoGuestPage) return;
  const words = workspaceWords;
  const txt = (ru, en) => lang === 'en' ? en : ru;
  const html = escapeHtml;
  const icon = workspaceIcon;
  const search = $('workspace-search');
  const desktop = mobileWorkspace ? null : desktopNavigation();
  function desktopNavigation() {
    const brand = $('header-branding');
    brand.setAttribute('role', 'button');
    brand.tabIndex = 0;
    brand.title = words('Главная', 'Home');
    brand.onclick = () => showApp('home');
    brand.onkeydown = e => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); brand.click(); }
    };
    const nav = document.createElement('nav');
    nav.className = 'dawn-links';
    nav.setAttribute('aria-label', words('Приложения', 'Apps'));
    const link = (app, glyph, ru, en) =>
      `<button type="button" data-dawn-link="${app}" title="${words(ru,en)}">${icon(glyph)}<span>${words(ru,en)}</span></button>`;
    nav.innerHTML = link('mail','mail','Почта','Mail') + link('calendar','calendar','Календарь','Calendar') +
      link('chat','chat','Чаты','Chats') + link('vks','video','Встречи','Meetings') +
      `<details class="dawn-more"><summary aria-label="${words('Все приложения','All apps')}">${icon('more')}</summary>
        <div>${link('home','tree','Главная','Home')}${link('contacts','contacts','Контакты','Contacts')}
          ${link('tasks','tasks','Задачи','Tasks')}${link('notes','notes','Заметки','Notes')}
          ${link('files','files','Файлы','Files')}${link('monitor','admin','Администрирование','Administration')}</div></details>`;
    brand.after(nav);
    const more = nav.querySelector('details');
    const admin = nav.querySelector('[data-dawn-link="monitor"]');
    const shortcut = document.createElement('kbd');
    shortcut.textContent = /Mac/.test(navigator.platform) ? '⌘ K' : 'Ctrl K';
    search.after(shortcut);
    const unread = document.createElement('small');
    unread.hidden = true;
    nav.querySelector('[data-dawn-link="chat"]').append(unread);
    document.addEventListener('tayga:workspace-chat', ({detail}) => {
      unread.textContent = String(detail.unread);
      unread.hidden = !(detail.unread > 0);
    });
    const scheduledMail = $('btn-mail-scheduled');
    if (scheduledMail) {
      scheduledMail.closest('.workspace-mail-folders')?.append(scheduledMail);
      scheduledMail.insertAdjacentHTML('beforebegin','<span class="dawn-clock" aria-hidden="true">'+icon('clock')+'</span>');
    }
    const settings = document.createElement('button');
    settings.className = 'dawn-settings';
    settings.type = 'button';
    settings.title = words('Настройки','Settings');
    settings.setAttribute('aria-label', settings.title);
    settings.innerHTML = icon('settings');
    settings.onclick = () => showApp('profile');
    $('btn-notify-perm').before(settings);
    const phone = $('sip-phone-open');
    if (phone) {
      const dock = document.createElement('button');
      dock.className = 'dawn-phone';
      dock.type = 'button';
      dock.innerHTML = '<i></i><span>' + words('Телефония','Phone') + '</span>';
      dock.onclick = () => {
        setNavOpen(false);
        window.TaygaPhone.open();
      };
      $('sidebar-collapse').before(dock);
      const call = document.createElement('button');
      call.className = 'dawn-call';
      call.type = 'button';
      call.title = words('Телефония','Phone');
      call.setAttribute('aria-label', call.title);
      call.innerHTML = '<i></i>';
      call.onclick = dock.onclick;
      settings.before(call);
      for (const button of [phone, dock, call]) {
        const badge = document.createElement('small');
        badge.className = 'phone-state';
        button.append(badge);
      }
      function syncPhone() {
        call.hidden = dock.hidden = phone.hidden || phone.classList.contains('hidden');
        const mode = phone.dataset.line || 'unknown';
        const desk = phone.dataset.desk === 'true';
        const text = {on:txt('Вкл.','On'), other:txt('В другом окне','Other tab'), off:txt('Выкл.','Off'), waiting:'…', unknown:'?', error:txt('Сбой','Error')}[mode];
        for (const button of [phone, dock, call]) {
          const glyph = button.querySelector('i,.nav-ico');
          if (glyph.dataset.desk !== String(desk)) {
            glyph.dataset.desk = String(desk);
            glyph.innerHTML = icon(desk ? 'deskphone' : 'phone');
          }
          const badge = button.querySelector('.phone-state');
          badge.dataset.mode = mode;
          badge.textContent = desk ? txt('Веб ','Web ') + text : text;
          if (button !== phone) {
            button.title = phone.title || t('sip_phone');
            button.setAttribute('aria-label', button.title);
          }
        }
      }
      new MutationObserver(syncPhone).observe(phone,{attributes:true,attributeFilter:['class','hidden','data-line','data-desk','title']});
      syncPhone();
    }
    nav.onclick = e => {
      const target = e.target.closest('[data-dawn-link]');
      if (!target || target.hidden) return;
      more.open = false;
      showApp(target.dataset.dawnLink);
    };
    document.addEventListener('click', e => { if (!more.contains(e.target)) more.open = false; });
    document.addEventListener('keydown', e => {
      if (e.key === 'Escape' && more.open) { more.open = false; more.querySelector('summary').focus(); }
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k' &&
          !document.querySelector('dialog[open]') && !e.target.closest('input,textarea,[contenteditable=true]')) {
        const field = [search, $('mm-chat-filter'), $('contact-search'), $('settings-search'), $('admin-user-search')]
          .find(el => el?.getClientRects().length && !el.disabled);
        if (field) { e.preventDefault(); field.focus(); field.select(); }
      }
    });
    const syncRole = () => { admin.hidden = !state.me?.is_admin; };
    new MutationObserver(syncRole).observe($('workspace-admin-entry'),{attributes:true,attributeFilter:['hidden']});
    syncRole();

    return {nav, admin, more, syncRole};
  }

  let visit, timer, scheduled, requestedEvent;
  const clock = value => new Date(value).toLocaleTimeString(lang === 'en' ? 'en-GB' : 'ru-RU', {hour:'2-digit',minute:'2-digit'});
  const dateLabel = value => new Date(value).toLocaleDateString(lang === 'en' ? 'en-GB' : 'ru-RU', {day:'numeric', month:'short'});
  function greet() {
    desktop?.syncRole();
    if (!visit) return;
    const now = new Date();
    const hour = now.getHours();
    const name = (state.me?.display_name || '').trim().split(/\s+/)[0];
    const greeting = hour < 5 ? txt('Доброй ночи','Good evening') : hour < 12 ? txt('Доброе утро','Good morning') :
      hour < 18 ? txt('Добрый день','Good afternoon') : txt('Добрый вечер','Good evening');
    $('horizon-title').textContent = greeting + (name ? ', ' + name : '') + '!';
    const date = now.toLocaleDateString(lang === 'en' ? 'en-GB' : 'ru-RU', {weekday:'long', day:'numeric', month:'long'});
    $('horizon-date').textContent = date[0].toUpperCase()+date.slice(1);
  }
  const count = n => Number(n) > 0 ? '<small>' + Number(n) + '</small>' : '';
  const row = (tag, cls, markup, onClick) => {
    const item = document.createElement(tag);
    item.className = cls;
    if (tag === 'button') item.type = 'button';
    item.innerHTML = markup;
    if (onClick) item.onclick = onClick;
    return item;
  };
  const status = text => row('p','h-status', html(text));
  function inbox(folder, message) {
    if (folder) {
      Object.assign(mailState,{mailboxID:folder.id, messageID:message?.id || '', offset:0, filter:'all', searchQ:'',sort:'date',sortOrder:'desc'});
      $('mail-search').value = '';
      if (search) search.value = '';
      showMailReader(null);
    }
    showApp('mail');
  }
  function calendar(event) {
    calState.month = new Date();
    calState.selectedDay = calDayKey(calState.month);
    calState.eventID = '';
    if (event) calState.calendarID = event.calendar_id;
    requestedEvent = event?.id;
    showApp('calendar');
  }
  async function createEvent() {
    const current = visit;
    const button = $('h-add-event');
    button.disabled = true;
    try {
      // The overview can be the first screen after sign-in. Do not rely on
      // calState having been populated by a visit to Calendar.
      const data = await api('/api/v1/calendar/calendars', {signal:current.abort.signal});
      if (current !== visit || current.login !== state.login) return;
      const calendars = (data.calendars || []).filter(c => !c.external && c.writable !== false);
      const target = calendars.find(c => c.id === data.default_calendar_id) ||
        calendars.find(c => c.is_default) || calendars[0];
      if (!target) throw new Error(t('cal_readonly'));
      calState.calendars = data.calendars;
      calState.defaultCalendarID = data.default_calendar_id === target.id ? target.id : '';
      calState.calendarID = target.id;
      const start = new Date();
      start.setHours(start.getHours() + 1, 0, 0, 0);
      startNewCalEvent(calDayKey(start), start.getHours());
    } catch (err) {
      if (current !== visit) return;
      $('h-agenda').querySelector('.h-create-error')?.remove();
      const message = status(err.message || txt('Не удалось открыть календарь','Cannot open calendar'));
      message.classList.add('h-create-error');
      message.setAttribute('role','alert');
      $('h-agenda').prepend(message);
    } finally { button.disabled = false; }
  }
  async function mailCard(get) {
    const data = await get('/api/v1/mail/mailboxes');
    const folder = data.mailboxes?.find(f => f.name === 'INBOX' || f.role === 'inbox');
    const result = folder ? await get('/api/v1/mail/mailboxes/' + encodeURIComponent(folder.id) +
      '/messages?limit=12&offset=0&sort=date&order=desc&filter=all') : {};
    const messages = result.messages || [];
    return () => {
      $('h-inbox').innerHTML = html(t('mail_folder_inbox')) + count(folder?.unread) + '<span aria-hidden="true">↗</span>';
      $('h-inbox').onclick = () => inbox(folder);
      const today = calDayKey(new Date());
      const rows = messages.slice(0, mobileWorkspace ? 3 : 12).map(m => {
        const name = mailFromDisplay(m.from);
        const date = !m.internal_date ? '' : calDayKey(new Date(m.internal_date)) === today ? clock(m.internal_date) : dateLabel(m.internal_date);
        const item = row('div','h-letter'+(m.seen?'':' is-unread'),'');
        const open = row('button','h-open',`
          <span class="h-face" aria-hidden="true">${html(accountInitials(name,m.from))}</span>
          <strong>${html(name)}</strong>
          <span class="h-content"><b>${html(m.subject || txt('Без темы','No subject'))}</b>
            <span>${html(m.snippet || '')}</span></span>
          <time>${html(date)}</time>`, () => inbox(folder,m));
        const flag = row('button', 'h-flag','<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m12 2 3 6 7 1-5 5 1 7-6-3-6 3 1-7-5-5 7-1z"/></svg>');
        let flagged = String(m.flags || '').toLowerCase().split(/\s+/).includes('\\flagged');
        flag.setAttribute('aria-label',txt('Отметить письмо','Star message'));
        flag.setAttribute('aria-pressed',String(flagged));
        flag.onclick = () => change(flag, 'h-mail', async () => {
          await api('/api/v1/mail/messages/'+encodeURIComponent(m.id),{method:'PATCH',body:JSON.stringify({flagged:!flagged})});
          flagged = !flagged;
          flag.setAttribute('aria-pressed',String(flagged));
        });
        item.append(open,flag);
        return item;
      });
      $('h-mail').replaceChildren(...(rows.length ? rows : [status(t('empty_mailbox'))]));
    };
  }
  async function agendaCard(get) {
    const from = new Date(); from.setHours(0,0,0,0);
    const to = new Date(from); to.setDate(to.getDate()+1);
    const day = calDayKey(from);
    const query = new URLSearchParams({expand:'true',from:from.toISOString(),to:to.toISOString()});
    let hidden = new Set();
    try { hidden = new Set(JSON.parse(localStorage.getItem(calendarVisibilityKey()) || '[]')); } catch {}
    const sources = await Promise.all([get('/api/v1/calendar/calendars'), get('/api/v1/calendar/subscriptions')]);
    const calendars = sources.flatMap(s=>s.calendars || []).filter(c=>!hidden.has(c.id));
    const results = await Promise.allSettled(calendars.map(c => c.external ? {events:c.events} :
      get('/api/v1/calendar/calendars/'+encodeURIComponent(c.id)+'/events?'+query)));
    const events = results.flatMap(r => r.value?.events || []).filter(e => calEventOccursOnDay(e,day))
      .sort((a,b) => Number(!!b.all_day)-Number(!!a.all_day) || new Date(a.start)-new Date(b.start));
    return () => {
      const rows = events.slice(0, mobileWorkspace ? 4 : events.length).map(e => row('button','h-event',`
        <time>${e.all_day ? txt('Весь день','All day') : html(clock(e.start)) + (e.end ? '<span>'+html(clock(e.end))+'</span>' : '')}</time>
        <span><b>${html(calendarEventLabel(e))}</b>${!e.busy_only && e.location ? '<span>'+html(e.location)+'</span>' : ''}</span>`,
        () => calendar(e)));
      if (results.some(r=>r.status==='rejected' || r.value?.warnings?.length))
        rows.push(status(txt('Часть встреч не загружена','Some events could not be loaded')));
      $('h-agenda').replaceChildren(...(rows.length ? rows : [status(txt('Сегодня встреч нет','No meetings today'))]));
    };
  }
  async function tasksCard(get) {
    const {tasks = []} = await get('/api/v1/tasks');
    return () => {
      const current = visit;
      const toggle = $('h-show-completed');
      const items = new Map();
      function taskRow(task) {
        if (items.has(task)) return items.get(task);
        const item = row('div','h-task','');
        const check = document.createElement('input');
        check.type = 'checkbox';
        check.checked = !!task.completed;
        check.disabled = task.recurring || task.can_update === false;
        check.setAttribute('aria-label', t('task_completed') + ' ' + task.title);
        check.onchange = () => change(check, 'h-tasks', async () => {
          try { await setTaskCompleted(task,check.checked); }
          catch (err) { check.checked = !check.checked; throw err; }
          if (current !== visit) return;
          task.completed = check.checked;
          render();
        });
        const date = !task.due ? '' : calDayKey(new Date(task.due)) === calDayKey(new Date()) ? clock(task.due) : dateLabel(task.due);
        item.append(check,row('button','', '<span>'+html(task.title)+'</span><time>'+html(date)+'</time>', () => {
          showApp('tasks'); editTask(task);
        }));
        items.set(task,item);
        return item;
      }
      function render() {
        const pending = tasks.filter(task => !task.completed);
        $('h-tasks-title').innerHTML = html(txt('Задачи','Tasks')) + count(pending.length);
        const limit = mobileWorkspace ? 4 : 12;
        const shown = pending.slice(0,limit);
        if (toggle.checked) shown.push(...tasks.filter(task => task.completed).slice(0,limit));
        const rows = shown.map(taskRow);
        if (!rows.length) rows.push(status(taskEmptyMessage(tasks.length > 0 && !toggle.checked)));
        if (shown.length < (toggle.checked ? tasks.length : pending.length))
          rows.push(row('button','h-status',txt('Все задачи','All tasks'),() => showApp('tasks')));
        $('h-tasks').replaceChildren(...rows);
      }
      toggle.onchange = () => {
        rememberCompletedTasks(toggle.checked);
        render();
        $('h-tasks').scrollTop = 0;
      };
      render();
    };
  }

  const cards = {'h-mail':mailCard, 'h-agenda':agendaCard, 'h-tasks':tasksCard};
  async function change(control,id,action) {
    const current = visit;
    control.disabled = true;
    current.pending.add(control);
    try { await action(); }
    catch {
      if (current === visit) {
        $(id).querySelector('.h-status')?.remove();
        $(id).prepend(status(txt('Не удалось сохранить изменение','Could not save change')));
      }
    } finally { current.pending.delete(control); control.disabled = false; }
  }
  async function load(id) {
    const current = visit;
    const container = $(id);
    if (!current || current.pending.size || container.hasAttribute('aria-busy')) return;
    container.setAttribute('aria-busy','true');
    const guard = () => {
      if (current !== visit || current.login !== state.login) throw new DOMException('Inactive view','AbortError');
    };
    try {
      const render = await cards[id](path => api(path,{_guard:guard,signal:current.abort.signal}));
      guard();
      if (!current.pending.size && !container.contains(document.activeElement)) render();
    } catch {
      if (current === visit) container.replaceChildren(row('button','h-status',
        txt('Не удалось загрузить. Повторить','Could not load. Retry'),() => { container.replaceChildren(); load(id); }));
    } finally { container.removeAttribute('aria-busy'); }
  }
  function refresh() {
    if (!visit || document.hidden) return;
    greet();
    for (const id of Object.keys(cards)) void load(id);
  }
  function notify() {
    if (!visit || scheduled) return;
    scheduled = setTimeout(()=>{scheduled = null; refresh();}, 1200);
  }
  function reset() {
    clearInterval(timer); clearTimeout(scheduled); scheduled = null;
    visit?.abort.abort();
    visit = null;
    root.replaceChildren();
  }
  function navigate(app) {
    reset();
    desktop?.syncRole();
    for (const button of desktop?.nav.querySelectorAll('button') || []) {
      if (button.dataset.dawnLink === app) button.setAttribute('aria-current','page');
      else button.removeAttribute('aria-current');
    }
    if (app !== 'home') return;
    visit = {login:state.login, abort:new AbortController(), pending:new Set()};
    root.innerHTML = `
      <div class="h-welcome"><p id="horizon-date"></p><h1 id="horizon-title"></h1></div>
      <div class="h-desk">
        <section class="h-inbox">
          <header><h2><button id="h-inbox">${html(t('mail_folder_inbox'))}</button></h2>
          <button type="button" class="btn-spray" id="h-write">${icon('compose')}${txt('Написать','Compose')}</button></header>
          <div class="h-list" id="h-mail"></div>
        </section>
        <section>
          <header><h2><button type="button" id="h-today" title="${txt('В календарь','Open calendar')}">${txt('Сегодня','Today')} <span aria-hidden="true">↗</span></button></h2>
            <button type="button" class="btn-spray h-create" id="h-add-event" aria-label="${txt('Создать событие','Create event')}">${icon('plus')}${txt('Создать','Create')}</button></header>
          <div class="h-list" id="h-agenda"></div>
        </section>
        <section>
          <header class="h-tasks-head"><h2><button id="h-tasks-title">${txt('Задачи','Tasks')}</button></h2>
            <label class="task-visibility">
              <input id="h-show-completed" type="checkbox" role="switch" aria-controls="h-tasks" aria-label="${html(t('tasks_completed'))}">
              <span>${txt('Завершённые','Completed')}</span>
            </label>
            <button type="button" class="btn-spray h-create" id="h-add" aria-label="${txt('Создать задачу','Create task')}">${icon('plus')}${txt('Создать','Create')}</button></header>
          <div class="h-list" id="h-tasks"></div>
        </section>
      </div>`;
    $('h-inbox').onclick = () => showApp('mail');
    $('h-write').onclick = () => openCompose();
    $('h-today').onclick = () => calendar();
    const filter = $('h-show-completed');
    filter.checked = showCompletedTasks();
    filter.onchange = () => rememberCompletedTasks(filter.checked);
    $('h-add').onclick = () => editTask();
    $('h-add-event').onclick = createEvent;
    $('h-tasks-title').onclick = () => showApp('tasks');
    for (const id of Object.keys(cards)) $(id).append(status(txt('Загрузка…','Loading…')));
    refresh();
    timer = setInterval(refresh, 60000);
  }
  window.addEventListener('tms-products-session-ended', () => { reset(); if (desktop) { desktop.admin.hidden = true; desktop.more.open = false; } });
  if (mobileWorkspace) {
    document.addEventListener('tayga:workspace-session', e => { if (!e.detail) reset(); });
    window.addEventListener('online', refresh);
  }
  document.addEventListener('visibilitychange', refresh);
  new MutationObserver(() => { if (visit) navigate('home'); }).observe(document.documentElement,{attributes:true,attributeFilter:['lang']});
  window.TaygaHorizon = {navigate, greet, notify, takeEvent() {
    const id = requestedEvent; requestedEvent = undefined; return id;
  }};
})();
