(() => {
  const account = $("view-account");
  const main = account.querySelector(".workspace-main");
  const top = account.querySelector(".workspace-header");
  const captions = {
    home: ["Сегодня", "Today"], mail: ["Почта", "Mail"], calendar: ["Календарь", "Calendar"],
    chat: ["Чаты", "Chats"], workspace: ["Меню", "Menu"],
    contacts: ["Контакты", "Contacts"], tasks: ["Задачи", "Tasks"],
    notes: ["Заметки", "Notes"], files: ["Файлы", "Files"],
    travel: ["Поездки", "Trips"],
    phone: ["Телефон", "Phone"], videoCall: ["Встречи", "Meetings"], profile: ["Профиль", "Profile"],
    offline: ["Офлайн-почта", "Offline mail"], lock: ["Блокировка", "Lock"],
  };
  const notices = {
    mail: ["непрочитанные письма", "unread mail"],
    calendar: ["приглашения и предложения, ожидающие ответа", "invitations and proposals awaiting a reply"],
    chat: ["непрочитанные сообщения", "unread messages"],
    tasks: ["непрочитанные уведомления", "unread notifications"],
    workspace: ["непрочитанные уведомления приложений", "unread app notifications"],
  };
  const icons = {
    home: "tree", mail: "mail", calendar: "cal", chat: "chat", workspace: "workspace-grid",
    contacts: "people", tasks: "workspace-task", notes: "notes", files: "files",
    travel: "workspace-travel", videoCall: "workspace-video", phone: "workspace-phone",
    profile: "user", offline: "mail", lock: "lock",
  };
  const phoneTrigger = $("sip-phone-open");
  const core = ["home", "mail", "calendar", "chat", "workspace"];
  const badgeViews = new Map();
  const counts = {};
  let active = "workspace";
  let badgeTimer;
  let nextRefresh;
  let session = 0;
  let wasSignedIn = false;
  let refreshing = false;
  let movedPanel;

  function local(pair) {
    return mailImageText(...pair);
  }

  function element(tag, classes, text) {
    const node = document.createElement(tag);
    if (classes) node.className = classes;
    if (text) node.textContent = text;
    return node;
  }

  function button(classes, text, action) {
    const node = element("button", classes, text);
    node.type = "button";
    node.addEventListener("click", action);
    return node;
  }

  function setCount(module, raw) {
    const count = Number(raw);
    counts[module] = Number.isFinite(count) && count > 0 ? Math.trunc(count) : 0;
    for (const [key, view] of badgeViews) {
      const current = key === "workspace" ? (counts.tasks || 0) : (counts[key] || 0);
      view.badge.textContent = current > 99 ? "99+" : String(current);
      view.badge.hidden = current === 0;
      view.button.setAttribute("aria-label", current
        ? `${local(captions[key])}. ${local(notices[key])} — ${current}`
        : local(captions[key]));
    }
  }

  function shortcut(module, classes) {
    const control = button(classes, "", () => {
      if (module === "lock") {
        if (persistentPWA) void signOutPWA();
        else location.reload();
      }
      else if (module === "videoCall") showApp("vks");
      else if (module === "offline") window.TaygaOfflineMail?.open();
      else if (module === "phone") phoneTrigger.click();
      else showApp(module);
    });
    control.dataset.workspaceApp = module;
    const icon = element("span", "nav-ico workspace-icon");
    icon.dataset.ico = icons[module];
    icon.innerHTML = workspaceIcon(({cal: "calendar", people: "contacts", "workspace-grid": "monitor", "workspace-task": "tasks", "workspace-travel": "migration", "workspace-video": "video", "workspace-phone": "phone", lock: "security"})[icons[module]] || icons[module]);
    icon.setAttribute("aria-hidden", "true");
    const label = element("span", "workspace-label", local(captions[module]));
    control.append(icon, label);
    if (notices[module]) {
      const badge = element("span", "workspace-badge");
      badge.hidden = true;
      badge.setAttribute("aria-hidden", "true");
      control.append(badge);
      badgeViews.set(module, {button: control, badge});
    }
    return control;
  }

  const nav = element("nav", "workspace-tabs");
  nav.setAttribute("aria-label", local(["Разделы Тайги", "Tayga sections"]));
  for (const module of core) nav.append(shortcut(module, "workspace-tab"));
  account.append(nav);

  const apps = element("section", "app-page workspace-apps hidden");
  apps.id = "app-workspace";
  const finder = element("input", "workspace-finder");
  finder.type = "search";
  finder.placeholder = local(["Поиск в меню", "Search menu"]);
  finder.setAttribute("aria-label", finder.placeholder);
  finder.autocomplete = "off";
  apps.append(finder);
  const groups = [
    [["Совместная работа", "Collaboration"], ["contacts", "tasks", "notes", "files", "travel"]],
    [["Связь", "Communications"], ["videoCall", "phone"]],
    [["Аккаунт", "Account"], ["profile", "offline", "lock"]],
  ];
  for (const [label, modules] of groups) {
    const group = element("section", "workspace-group");
    const title = element("h2", "", local(label));
    const grid = element("div", "workspace-grid");
    for (const module of modules) grid.append(shortcut(module, "workspace-tile"));
    group.append(title, grid);
    apps.append(group);
  }
  const empty = element("p", "workspace-empty", local(["Ничего не найдено", "No matches"]));
  apps.append(empty);
  function filterMenu() {
    const query = finder.value.trim().toLocaleLowerCase();
    let matches = 0;
    for (const group of apps.querySelectorAll(".workspace-group")) {
      for (const tile of group.querySelectorAll(".workspace-tile")) {
        const name = tile.querySelector(".workspace-label").textContent;
        const unavailable = tile.dataset.workspaceApp === "phone" && phoneTrigger.classList.contains("hidden");
        tile.hidden = unavailable || !name.toLocaleLowerCase().includes(query);
        if (!tile.hidden) matches++;
      }
      group.hidden = !group.querySelector(".workspace-tile:not([hidden])");
    }
    empty.hidden = matches !== 0;
  }
  finder.addEventListener("input", filterMenu);
  main.append(apps);
  const travel = element("section", "app-page panel-page hidden");
  travel.id = "app-travel";
  travel.append($("travel-profile"));
  main.append(travel);

  const drawer = element("dialog", "workspace-drawer");
  drawer.setAttribute("aria-labelledby", "workspace-drawer-title");
  const heading = element("h2");
  heading.id = "workspace-drawer-title";
  const close = button("workspace-round", "×", () => closeDrawer());
  close.setAttribute("aria-label", local(["Закрыть", "Close"]));
  const drawerHeader = element("div", "workspace-drawer-header");
  const drawerContent = element("div", "workspace-drawer-content");
  drawerHeader.append(heading, close);
  drawer.append(drawerHeader, drawerContent);
  document.body.append(drawer);
  function closeDrawer() {
    if (movedPanel) {
      movedPanel.slot.replaceWith(movedPanel.panel);
      movedPanel = null;
    }
    drawerContent.replaceChildren();
    if (drawer.open) drawer.close();
  }
  drawer.addEventListener("cancel", event => {
    event.preventDefault();
    closeDrawer();
  });
  drawer.addEventListener("click", event => {
    if (event.target !== drawer) return;
    const rect = drawer.getBoundingClientRect();
    if (event.clientX > rect.right || event.clientX < rect.left) closeDrawer();
  });
  drawerContent.addEventListener("click", event => {
    if (event.target.closest(".folder-btn, [data-cal-properties], #btn-cal-add, #btn-cal-new, #btn-compose, #btn-org-structure, #btn-mail-folders")
        && !event.target.closest("input, label, [data-cal-visible]")) closeDrawer();
  });

  const sectionMenus = {
    mail: ["Папки почты", "Mail folders"], calendar: ["Календари", "Calendars"],
    contacts: ["Адресные книги", "Address books"], chat: ["Чаты", "Chats"],
    notes: ["Папки заметок", "Notebook folders"],
  };
  const menu = button("workspace-round workspace-menu", "", () => {
    if (!sectionMenus[active]) {
      setNavOpen(true);
      return;
    }
    heading.textContent = local(sectionMenus[active]);
    if (active === "chat") {
      const rail = $("mm-chat-channels");
      const choices = [...(rail?.querySelectorAll(".mm-chat-channel") || [])];
      for (const choice of choices) {
        const name = choice.querySelector("span:not(.mm-chat-unread,.mm-avatar)")?.textContent || choice.textContent;
        const unread = choice.querySelector(".mm-chat-unread")?.textContent;
        drawerContent.append(button("workspace-peer", unread ? `${name} · ${unread}` : name, () => { closeDrawer(); choice.click(); }));
      }
      if (!choices.length) drawerContent.append(element("p", "workspace-muted", local(["Нет доступных чатов", "No chats available"])));
    }
    else {
      const panel = $(`app-${active}`).querySelector(":scope > .mail-folders");
      if (!panel) return;
      const slot = document.createComment("workspace folder pane");
      panel.replaceWith(slot);
      movedPanel = {panel, slot};
      drawerContent.append(panel);
    }
    const settings = $(active === "mail" ? "mail-settings-menu" : `${active}-settings-menu`);
    if (settings?.childElementCount) {
      drawerContent.append(element("h3", "", local(["Настройки", "Settings"])));
      for (const action of settings.querySelectorAll("button")) {
        drawerContent.append(button("workspace-peer", action.textContent.trim(), () => {
          closeDrawer();
          action.click();
        }));
      }
    }
    drawer.showModal();
  });
  menu.setAttribute("aria-label", local(["Меню", "Menu"]));
  for (let i = 0; i < 3; i++) menu.append(element("span"));
  top.prepend(menu);
  top.querySelector(".workspace-profile-dropdown")?.classList.add("mobile-profile-menu");

  const periodMenu = element("div", "workspace-periods");
  periodMenu.setAttribute("role", "group");
  periodMenu.setAttribute("aria-label", local(["Вид календаря", "Calendar view"]));
  const week = element("section", "workspace-week");
  week.hidden = true;
  $("cal-month").before(periodMenu, week);
  const modes = {day: ["День", "Day"], week: ["Неделя", "Week"], month: ["Месяц", "Month"], list: ["Список", "List"]};
  let mode = "month";
  let weekDate = new Date();
  for (const [key, labels] of Object.entries(modes)) {
    const option = button("", local(labels), () => chooseMode(key));
    option.dataset.mode = key;
    periodMenu.append(option);
  }
  function chooseMode(next) {
    mode = next;
    if (next === "day") {
      const today = new Date();
      const inCurrentMonth = +calMonthStart(today) === +calState.month;
      openCalDay(calState.selectedDay || calDayKey(inCurrentMonth ? today : calState.month));
    } else {
      calState.view = "month";
      if (next === "list") calState.selectedDay = "";
      if (next === "week") {
        const today = new Date();
        weekDate = calState.selectedDay ? new Date(calState.selectedDay + "T12:00")
          : +calMonthStart(today) === +calState.month ? today : new Date(calState.month);
      }
      renderCalMonth();
      renderCalEventLog();
    }
    syncCalendar();
  }

  function syncCalendar() {
    if (active !== "calendar") return;
    if (calState.view === "day") mode = "day";
    else if (mode === "day") mode = "month";
    $("app-calendar").dataset.workspacePeriod = mode;
    for (const control of periodMenu.children) control.setAttribute("aria-pressed", String(control.dataset.mode === mode));
    week.hidden = mode !== "week";
    if (mode !== "week") return;
    const monday = new Date(weekDate);
    monday.setDate(monday.getDate() - ((monday.getDay() + 6) % 7));
    const sunday = new Date(monday);
    sunday.setDate(monday.getDate() + 6);
    $("cal-month-label").textContent = `${monday.toLocaleDateString(calLocale(), {day:"numeric",month:"short"})} – ${sunday.toLocaleDateString(calLocale(), {day:"numeric",month:"short"})}`;
    week.replaceChildren();
    for (let day = 0; day < 7; day++) {
      const date = new Date(monday);
      date.setDate(monday.getDate() + day);
      const key = calDayKey(date);
      const column = element("div", "workspace-week-day");
      const dateLabel = date.toLocaleDateString(calLocale(), {weekday: "short", day: "numeric"});
      column.append(button("workspace-week-date", dateLabel, () => {
        openCalDay(key);
        syncCalendar();
      }));
      for (const event of calState.events.filter(item => calEventOccursOnDay(item, key))) {
        const label = calendarEventLabel(event);
        const time = event.all_day ? "" : fmtCalTime(event.start);
        const entry = button("workspace-week-event", "", () => {
          setMobilePane("read");
          openCalEvent(event.id);
        });
        entry.setAttribute("aria-label", time ? `${time} ${label}` : label);
        if (time) entry.append(element("time", "", time));
        entry.append(element("span", "", label));
        column.append(entry);
      }
      week.append(column);
    }
  }

  for (const [id, delta] of [["btn-cal-prev", -7], ["btn-cal-next", 7], ["btn-cal-today", 0]]) {
    $(id).addEventListener("click", event => {
      if (mode !== "week") return;
      event.stopImmediatePropagation();
      if (delta) weekDate.setDate(weekDate.getDate() + delta);
      else weekDate = new Date();
      const month = calMonthStart(weekDate);
      if (+month !== +calState.month) {
        calState.month = month;
        loadCalEvents();
      }
      syncCalendar();
    }, true);
  }
  const calendarObserver = new MutationObserver(syncCalendar);
  calendarObserver.observe($("cal-month"), {childList:true, attributes:true, attributeFilter:["class"]});

  const badgeRequests = {
    mail: ["/api/v1/mail/mailboxes", data => (data.mailboxes || [])
      .filter(box => !["trash", "junk", "drafts"].includes(String(box.role || "").toLowerCase()))
      .reduce((sum, box) => sum + Math.max(0, Number(box.unread) || 0), 0)],
    calendar: ["/api/v1/calendar/invites", data => (data.invites || [])
      .filter(inv => !inv.cancelled && inv.can_reply !== false && ["NEEDS-ACTION", "TENTATIVE"].includes(String(inv.partstat || "NEEDS-ACTION").toUpperCase())).length
      + (data.proposals?.length || 0)],
    tasks: ["/api/v1/tasks/notifications?limit=1", data => data.unread],
  };
  async function refreshBadges() {
    if (!state.tokens || document.hidden || refreshing || !navigator.onLine) return;
    refreshing = true;
    const generation = session;
    await Promise.allSettled(Object.entries(badgeRequests).map(async ([module, [path, getCount]]) => {
      const result = await api(path);
      if (generation === session && state.tokens) setCount(module, getCount(result));
    }));
    if (generation === session) refreshing = false;
  }
  function queueBadges() {
    clearTimeout(nextRefresh);
    nextRefresh = setTimeout(refreshBadges, 300);
  }

  new MutationObserver(filterMenu).observe(phoneTrigger, {attributes:true, attributeFilter:["class"]});
  filterMenu();

  document.addEventListener("tayga:workspace-section", ({detail}) => {
    closeDrawer();
    active = detail;
    if (active === "workspace") {
      finder.value = "";
      filterMenu();
    }
    for (const tab of nav.children) {
      const current = tab.dataset.workspaceApp === (core.includes(active) ? active : "workspace");
      if (current) tab.setAttribute("aria-current", "page");
      else tab.removeAttribute("aria-current");
    }
    if (["home", "workspace", "travel", "vks"].includes(active)) $("app-topbar-title").textContent = local(captions[active === "vks" ? "videoCall" : active]);
    menu.setAttribute("aria-label", local(sectionMenus[active] || ["Меню аккаунта", "Account menu"]));
    main.scrollTop = 0;
    syncCalendar();
    queueBadges();
  });
  document.addEventListener("tayga:workspace-session", ({detail: signedIn}) => {
    session++;
    refreshing = false;
    clearTimeout(nextRefresh);
    clearInterval(badgeTimer);
    for (const key of Object.keys(counts)) setCount(key, 0);
    if (signedIn) {
      wasSignedIn = true;
      queueBadges();
      badgeTimer = setInterval(refreshBadges, 30000);
    } else {
      closeDrawer();
      if (wasSignedIn) location.reload();
    }
  });
  document.addEventListener("tayga:workspace-chat", ({detail}) => {
    if (state.tokens) setCount("chat", detail.unread);
  });
  document.addEventListener("tayga:workspace-notices", queueBadges);
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) queueBadges();
  });
  window.addEventListener("pageshow", event => { if (event.persisted) location.reload(); });
})();
