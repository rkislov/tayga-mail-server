const videoGuestPage = location.pathname === "/meeting";
const mobileWorkspace = document.documentElement.dataset.taygaWorkspace === "mobile";
const persistentPWA = mobileWorkspace && !navigator.userAgent.includes("TaygaWorkspace/");
const pwaSessionPath = "/api/v1/auth/pwa/session";
const pwaAuthHeaders = {"X-Tayga-Workspace": "pwa"};
const state = {
  tokens: null,
  email: "",
  challenge: "",
  methods: [],
  me: null,
};

const $ = (id) => document.getElementById(id);

let dialogResolve = null;
let dialogFocus = null;

function closeDialog(result) {
  const backdrop = $("dialog-backdrop");
  if (!backdrop) return;
  backdrop.classList.add("hidden");
  $("dialog-panel")?.classList.remove("is-danger");
  const resolve = dialogResolve;
  dialogResolve = null;
  dialogFocus?.focus();
  if (resolve) resolve(result);
}

function openDialog({ title, body = "", danger = false, input = false, label = "", value = "", placeholder = "", okText = "", cancelText = "", password = false, alertOnly = false }) {
  return new Promise((resolve) => {
    if (dialogResolve) closeDialog(input ? null : false);
    dialogFocus = document.activeElement;
    dialogResolve = resolve;
    const backdrop = $("dialog-backdrop");
    const panel = $("dialog-panel");
    const fieldWrap = $("dialog-field-wrap");
    const inputEl = $("dialog-input");
    if (!backdrop || !panel) {
      resolve(input ? null : false);
      return;
    }
    $("dialog-title").textContent = title || (input ? t("prompt_title") : t("confirm_title"));
    $("dialog-body").textContent = body || "";
    panel.classList.toggle("is-danger", !!danger);
    fieldWrap?.classList.toggle("hidden", !input);
    if (input && inputEl) {
      $("dialog-label").textContent = label || "";
      inputEl.type = password ? "password" : "text";
      inputEl.value = value || "";
      inputEl.placeholder = placeholder || "";
    }
    const ok = $("dialog-ok");
    const cancel = $("dialog-cancel");
    if (ok) ok.textContent = okText || t("ok");
    if (cancel) {
      cancel.textContent = cancelText || t("cancel");
      cancel.classList.toggle("hidden", !!alertOnly);
    }
    backdrop.classList.remove("hidden");
    requestAnimationFrame(() => {
      if (input && inputEl) {
        inputEl.focus();
        inputEl.select();
      } else {
        ok?.focus();
      }
    });
  });
}

function askAlert(message, opts = {}) {
  return openDialog({
    title: opts.title || t("confirm_title"),
    body: message,
    alertOnly: true,
    okText: opts.okText || t("ok"),
  });
}

function askConfirm(message, opts = {}) {
  return openDialog({
    title: opts.title || t("confirm_title"),
    body: message,
    danger: !!opts.danger,
    okText: opts.okText,
    cancelText: opts.cancelText,
  });
}

function askPrompt(label, opts = {}) {
  return openDialog({
    title: opts.title || t("prompt_title"),
    body: opts.body || "",
    input: true,
    label: label || "",
    value: opts.value || "",
    placeholder: opts.placeholder || "",
    password: !!opts.password,
    okText: opts.okText,
    cancelText: opts.cancelText,
  });
}

$("dialog-ok")?.addEventListener("click", () => {
  const inputMode = !$("dialog-field-wrap")?.classList.contains("hidden");
  closeDialog(inputMode ? ($("dialog-input")?.value ?? "") : true);
});
$("dialog-cancel")?.addEventListener("click", () => {
  const inputMode = !$("dialog-field-wrap")?.classList.contains("hidden");
  closeDialog(inputMode ? null : false);
});
$("dialog-backdrop")?.addEventListener("click", (e) => {
  if (e.target === $("dialog-backdrop")) {
    const inputMode = !$("dialog-field-wrap")?.classList.contains("hidden");
    closeDialog(inputMode ? null : false);
  }
});
$("dialog-input")?.addEventListener("keydown", (e) => {
  if (e.key === "Enter") {
    e.preventDefault();
    closeDialog($("dialog-input")?.value ?? "");
  } else if (e.key === "Escape") {
    e.preventDefault();
    closeDialog(null);
  }
});
document.addEventListener("keydown", (e) => {
  if (e.key !== "Escape") return;
  const sheet = $("editor-sheet-backdrop");
  if (sheet && !sheet.classList.contains("hidden")) {
    closeEditorSheet();
    return;
  }
  const backdrop = $("dialog-backdrop");
  if (!backdrop || backdrop.classList.contains("hidden")) return;
  const inputMode = !$("dialog-field-wrap")?.classList.contains("hidden");
  closeDialog(inputMode ? null : false);
});

$("dialog-panel")?.addEventListener("keydown", event => {
  if (event.key !== "Tab") return;
  const items = [...$("dialog-panel").querySelectorAll("button, input")].filter(item => !item.disabled && item.getClientRects().length);
  if (event.shiftKey && document.activeElement === items[0]) {event.preventDefault();items.at(-1)?.focus();}
  else if (!event.shiftKey && document.activeElement === items.at(-1)) {event.preventDefault();items[0]?.focus();}
});

const THEMES = {
  kamchatka: {
    label: "Камчатка", labelEn: "Kamchatka",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/kamchatka.jpg", image2x: "/assets/kamchatka@2x.jpg",
  },
  khabarovsk: {
    label: "Хабаровск", labelEn: "Khabarovsk",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/khabarovsk.jpg", image2x: "/assets/khabarovsk@2x.jpg",
  },
  ekaterinburg: {
    label: "Екатеринбург", labelEn: "Ekaterinburg",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/ekaterinburg.jpg", image2x: "/assets/ekaterinburg@2x.jpg",
  },
  krasnoyarsk: {
    label: "Красноярск", labelEn: "Krasnoyarsk",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/krasnoyarsk.jpg", image2x: "/assets/krasnoyarsk@2x.jpg",
  },
  surgut: {
    label: "Сургут", labelEn: "Surgut",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/surgut.jpg", image2x: "/assets/surgut@2x.jpg",
  },
  anapa: {
    label: "Анапа", labelEn: "Anapa",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/anapa.jpg", image2x: "/assets/anapa@2x.jpg",
  },
  sochi: {
    label: "Сочи", labelEn: "Sochi",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/sochi.jpg", image2x: "/assets/sochi@2x.jpg",
  },
  krasnodar: {
    label: "Краснодар", labelEn: "Krasnodar",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/krasnodar.jpg", image2x: "/assets/krasnodar@2x.jpg",
  },
  saratov: {
    label: "Саратов", labelEn: "Saratov",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/saratov.jpg", image2x: "/assets/saratov@2x.jpg",
  },
  novosibirsk: {
    label: "Новосибирск", labelEn: "Novosibirsk",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/novosibirsk.jpg", image2x: "/assets/novosibirsk@2x.jpg",
  },
  rostov: {
    label: "Ростов-на-Дону", labelEn: "Rostov",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/rostov.jpg", image2x: "/assets/rostov@2x.jpg",
  },
  samara: {
    label: "Самара", labelEn: "Samara",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/samara.jpg", image2x: "/assets/samara@2x.jpg",
  },
  vladivostok: {
    label: "Владивосток", labelEn: "Vladivostok",
    blurb: "Пейзаж региона · © Кислова Алиса Романовна",
    blurbEn: "Regional landscape · © Alisa Romanovna Kislova",
    image: "/assets/vladivostok.jpg", image2x: "/assets/vladivostok@2x.jpg",
  },
  zelenogradsk: {
    label: "Зеленоградск",
    labelEn: "Zelenogradsk",
    blurb: "Набережная Балтийского моря · © Кислова Алиса Романовна",
    blurbEn: "Baltic Sea promenade · © Alisa Romanovna Kislova",
    image: "/assets/zelenogradsk.jpg",
    image2x: "/assets/zelenogradsk@2x.jpg",
  },
  tayga: {
    label: "Тайга",
    labelEn: "Tayga",
    blurb: "Северная тайга",
    blurbEn: "Northern forest",
    image: "/assets/tayga-forest.jpg",
    image2x: "/assets/tayga-forest@2x.jpg",
  },
  cosmos: {
    label: "Космос",
    labelEn: "Cosmos",
    blurb: "Абстрактный космос",
    blurbEn: "Abstract space",
    image: "/assets/cosmic-abstract.jpg",
    image2x: "/assets/cosmic-abstract@2x.jpg",
  },
  city: {
    label: "Город",
    labelEn: "City",
    blurb: "Вечерний город",
    blurbEn: "City at dusk",
    image: "/assets/city.jpg",
    image2x: "/assets/city@2x.jpg",
  },
  kalyazin: {
    label: "Колязин",
    labelEn: "Kalyazin",
    blurb: "Затопленная колокольня",
    blurbEn: "Flooded bell tower",
    image: "/assets/kalyazin.jpg",
    image2x: "/assets/kalyazin@2x.jpg",
  },
  temple: {
    label: "Храм на Нерли",
    labelEn: "Nerl Temple",
    blurb: "Покрова на Нерли",
    blurbEn: "Church on the Nerl",
    image: "/assets/temple-nerl.jpg",
    image2x: "/assets/temple-nerl@2x.jpg",
  },
  moscow: {
    label: "Москва-Сити",
    labelEn: "Moscow City",
    blurb: "Небоскрёбы на закате",
    blurbEn: "Skyline at sunset",
    image: "/assets/moscow-city.jpg",
    image2x: "/assets/moscow-city@2x.jpg",
  },
  street: {
    label: "Стрит-арт",
    labelEn: "Street art",
    blurb: "Mail + новый Chat",
    blurbEn: "Mail + new Chat",
    image: "/assets/street-art.jpg",
    image2x: "/assets/street-art@2x.jpg",
  },
  teriberka: {
    label: "Териберка",
    labelEn: "Teriberka",
    blurb: "Берег Баренцева моря",
    blurbEn: "Barents Sea coast",
    image: "/assets/teriberka.jpg",
    image2x: "/assets/teriberka@2x.jpg",
  },
};

function themeLabel(theme) {
  return (lang === "en" ? theme.labelEn : theme.label) || theme.label;
}

function themeBlurb(theme) {
  return (lang === "en" ? theme.blurbEn : theme.blurb) || theme.blurb || "";
}

function renderThemeGallery(active) {
  const gallery = document.getElementById("theme-gallery");
  if (!gallery) return;
  gallery.innerHTML = "";
  const random = document.createElement("button");
  random.type = "button";
  random.className = "theme-tile" + (active === "random" ? " is-active" : "");
  random.setAttribute("role", "option");
  random.setAttribute("aria-selected", String(active === "random"));
  random.innerHTML = `<span class="theme-tile-shot theme-random-shot" aria-hidden="true">↻</span><span class="theme-tile-meta"><strong>${lang === "en" ? "Random background" : "Случайный фон"}</strong><em>${lang === "en" ? "Changes on page reload" : "Меняется при обновлении страницы"}</em></span>`;
  random.addEventListener("click", () => applyTheme("random"));
  gallery.appendChild(random);
  Object.entries(THEMES).forEach(([key, theme]) => {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "theme-tile" + (key === active ? " is-active" : "");
    btn.dataset.theme = key;
    btn.setAttribute("role", "option");
    btn.setAttribute("aria-selected", key === active ? "true" : "false");
    btn.innerHTML =
      `<span class="theme-tile-shot" style="background-image:url('${theme.image}')"></span>` +
      `<span class="theme-tile-meta"><strong>${themeLabel(theme)}</strong><em>${themeBlurb(theme)}</em></span>`;
    btn.addEventListener("click", () => applyTheme(key));
    gallery.appendChild(btn);
  });
}

function normalizeThemeKey(name) {
  // legacy spelling used before product branding settled on "tayga"
  if (name === "taiga") return "tayga";
  return name;
}

function applyTheme(name, {persist = true} = {}) {
  const choice = normalizeThemeKey(name);
  const automatic = !Object.hasOwn(THEMES, choice);
  let key = choice;
  if (automatic) {
    let previous = document.documentElement.dataset.theme;
    try { previous = sessionStorage.getItem("tayga.lastRandomTheme") || previous; } catch {}
    const choices = Object.keys(THEMES).filter(candidate => candidate !== previous);
    key = choices[Math.floor(Math.random() * choices.length)];
    try { sessionStorage.setItem("tayga.lastRandomTheme", key); } catch {}
  }
  const theme = THEMES[key];
  document.documentElement.dataset.theme = key;
  document.documentElement.dataset.themeMode = automatic ? "random" : "fixed";
  document.documentElement.style.setProperty(
    "--tayga-bg-image",
    `image-set(url('${theme.image}') 1x, url('${theme.image2x}') 2x)`
  );
  const sel = document.getElementById("theme-select");
  if (sel) sel.value = automatic ? "random" : key;
  const preview = document.getElementById("theme-preview");
  if (preview) preview.style.backgroundImage = `url('${theme.image}')`;
  if (persist) {
    if (automatic) localStorage.removeItem("tayga.theme");
    else localStorage.setItem("tayga.theme", key);
  }
  renderThemeGallery(automatic ? "random" : key);
}

function accountInitials(name, email='') {
  const clean=String(name||'').replace(/[<>"']/g,'').trim();
  const words=(clean&&!clean.includes('@')?clean:String(email||clean).split('@')[0]).split(/[\s._-]+/u).filter(Boolean);
  return (words.length>1 ? Array.from(words[0])[0]+Array.from(words[words.length-1])[0] : Array.from(words[0]||'?').slice(0,2).join('')).toLocaleUpperCase();
}
function updateNavUser(email, isAdmin) {
  const mail = email || state.email || localStorage.getItem("tayga.email") || "";
  const avatar = $("nav-avatar");
  const emailEl = $("nav-user-email");
  const roleEl = $("nav-user-role");
  if (avatar) avatar.textContent = accountInitials(state.me?.email===mail ? state.me.display_name : "", mail);
  if (emailEl) { const name = String(state.me?.email === mail ? state.me.display_name || "" : "").trim() || mail || "—"; emailEl.textContent = document.documentElement.classList.contains("workspace-v1") && !name.includes("@") ? name.split(" ")[0] : name; emailEl.title = mail; }
  if (roleEl) {
    const key = isAdmin ? "role_admin" : "role_user";
    roleEl.setAttribute("data-i18n", key);
    roleEl.textContent = t(key);
  }
}

const systemColorMode = window.matchMedia("(prefers-color-scheme: dark)");
function applyColorMode(mode) {
  const choice = ["light", "dark", "auto"].includes(mode) ? mode : "auto";
  document.documentElement.dataset.colorMode = choice === "auto" ? (systemColorMode.matches ? "dark" : "light") : choice;
  localStorage.setItem("tayga.colorMode", choice);
  const select = $("color-mode-select");
  if (select) select.value = choice;
  document.querySelectorAll(".color-mode-switch button").forEach(button => button.setAttribute("aria-pressed", String(button.dataset.colorMode === choice)));
  document.querySelectorAll(".workspace-mode-choices button").forEach(button => button.setAttribute("aria-pressed", String(button.dataset.mode === choice)));
}
document.querySelectorAll(".color-mode-switch button").forEach(button => button.addEventListener("click",()=>applyColorMode(button.dataset.colorMode)));
systemColorMode.addEventListener("change",()=>{if(localStorage.getItem("tayga.colorMode")==="auto")applyColorMode("auto");});
applyColorMode(localStorage.getItem("tayga.colorMode") || "light");
$("color-mode-select")?.addEventListener("change",event=>applyColorMode(event.target.value));

(function initTheme() {
  const saved = localStorage.getItem("tayga.theme") || "tayga";
  applyTheme(saved, {persist: false});
  document.getElementById("theme-select")?.addEventListener("change", (e) => {
    applyTheme(e.target.value);
  });
})();

const APPS = [
  "mail", "calendar", "contacts", "notes", "tasks", "files", "chat",
  "profile", "security", "appearance", "filters", "language", "migration",
  "monitor", "backups", "sessions", "devices", "outbound", "antispam", "maillog", "tenants", "tls", "xmpp", "mattermost", "vks", "telephony", "sfu", "server", "cos",
];
if (mobileWorkspace) APPS.push("workspace", "travel");

const mailState = { mailboxID: "", messageID: "", mailboxes: [], order: [], searchQ: "", offset: 0, pageSize: 25, request: 0, sort: "date", sortOrder: "desc", filter: "all" };
const calState = {
  showPast: false,
  hiddenCalendars: new Set(),
  loadSequence: 0,
  calendarID: "",
  eventID: "",
  currentEvent: null,
  calendars: [],
  events: [],
  month: new Date(),
  selectedDay: "",
  view: "week",
  dayClickTimer: null,
  attendees: [],
  invites: [],
  inboxFilter: "pending",
  inboxRequest: 0,
  proposals: [],
  highlightInvite: "",
  resources: [],
};
const contactState = { searchQ:"", page:0,pageSize:50,selected:new Set(), bookID: "", cardID: "", books: [], cards: [] };
const notesState = {
  folderID: "", noteID: "", folders: [], notes: [], etag: "", rights: "write",
  shareTarget: null, saveTimer: null, drawing: false, dirty:false, revision:0, attachments:[], etags:{},
};
const filesState = { sharedRights:"write",listTarget:"",ownerID:"",sharedRoot:"", path: "", selected: null, entries: [] };
const chatState = { historyRevision: 0, history: null, peer: "", roster: [], messages: [], es: null, me: "", sending: false, presence: "online", presenceSaving: false };

function show(id) {
  const account = id === "view-account";
  $("auth-layout")?.classList.toggle("hidden", account);
  $("view-account")?.classList.toggle("hidden", !account);
  if (!account) {
    $("view-login")?.classList.toggle("hidden", id !== "view-login");
    $("view-mfa")?.classList.toggle("hidden", id !== "view-mfa");
  }
  if (mobileWorkspace) document.dispatchEvent(new CustomEvent("tayga:workspace-session", {detail: account}));
}

const APP_I18N = {
  mail: "nav_mail",
  calendar: "nav_calendar",
  contacts: "nav_contacts",
  notes: "nav_notes",
  workspace: "workspace_apps",
  travel: "workspace_travel",
 tasks: "nav_tasks",
  files: "nav_files",
  chat: "nav_chat",
  profile: "nav_profile",
  security: "nav_security",
  appearance: "nav_appearance",
  filters: "nav_filters",
  language: "nav_language",
  migration: "nav_migration",
  monitor: "nav_monitor",
  backups: "nav_backups",
  sessions: "nav_sessions",
  devices: "nav_devices",
 outbound: "monitor_queue",
  antispam: "nav_antispam",
  maillog: "nav_maillog",
  tenants: "nav_tenants",
  tls: "nav_tls",
  xmpp: "nav_xmpp",
 mattermost:"nav_mattermost", vks:"nav_vks",
  telephony: "nav_telephony", sfu: "nav_sfu",
  server: "nav_server",
  cos: "nav_cos",
};

function setNavOpen(open) {
  const shell = $("view-account");
  const btn = $("btn-nav-toggle");
  const nav = $("app-nav");
  const backdrop = $("nav-backdrop");
  if (!shell) return;
  if (window.matchMedia("(min-width: 901px)").matches) open = false;
  shell.classList.toggle("nav-open", open);
  if (btn) btn.setAttribute("aria-expanded", open ? "true" : "false");
  if (nav) nav.setAttribute("aria-hidden", open || window.matchMedia("(min-width: 901px)").matches ? "false" : "true");
  if (backdrop) backdrop.hidden = !open;
  document.body.style.overflow = open ? "hidden" : "";
}

function showApp(name) {
  clearTimeout(calState.dayClickTimer);
  const app = APPS.includes(name) ? name : "mail";
  updateCreateButton(app);
  APPS.forEach((a) => $(`app-${a}`)?.classList.toggle("hidden", a !== app));
  document.querySelectorAll(".nav-btn").forEach((btn) => {
    btn.classList.toggle("is-active", btn.dataset.app === app);
  });
  const title = $("app-topbar-title");
  if (title) {
    const key = APP_I18N[app] || "nav_mail";
    title.setAttribute("data-i18n", key);
    title.textContent = t(key);
  }
  $("compose-backdrop")?.classList.add("hidden");
  setNavOpen(false);
  if (app === "profile") {loadMe();refreshSignature();refreshPasskeys();refreshMailSources();if (!mobileWorkspace) refreshTravelProfile();mmProfileSessions.refresh();}
  if (app === "travel") refreshTravelProfile();
  const migrationPane=$("app-migration");
  if (migrationPane) {
    if (!migrationPane._originalParent) migrationPane._originalParent=migrationPane.parentElement;
    (app === "profile" ? ($("workspace-profile-extra") || document.querySelector("#app-profile .workspace-settings-content") || $("app-profile")) : migrationPane._originalParent).append(migrationPane);
    migrationPane.classList.toggle("hidden", !["profile","migration"].includes(app));
    migrationPersonal = app === "profile";
    if (migrationPersonal) { migrationTargetID=""; refreshMigration(); }
    $("migration-target-row")?.classList.toggle("hidden",migrationPersonal || !state.me?.is_admin);
  }
  if (app === "mail") refreshMail();
  if (app === "calendar") refreshCalendar();
  if (app === "contacts") refreshContacts();
  if (app === "notes") refreshNotes();
 if (app === "tasks") refreshTasks();
  if (app === "files") refreshFiles();
  if (app === "chat") refreshChat();
  if (state.tokens?.access_token && !chatState.es) startChatLive();
  if (app === "filters") { refreshSieve(); refreshVacation(); }
  if(app === "outbound") refreshOutbound();
  if (app === "monitor") { refreshMonitor(); startMonitorLive(); }
  else stopMonitorLive();
  window.TaygaBackups?.sync();
  if (app === "sessions" && state.me?.is_admin) void openAdminSessions();
  if (app === "devices" && state.me?.is_admin) void openAdminDevices($("app-devices"));
  if (app === "antispam") refreshQuarantine();
  if (app === "maillog") refreshMailLog();
  if (app === "tenants") refreshTenantNav();
  if (app === "tls") refreshTLS();
  if(app==="mattermost")refreshMattermostAdmin();
  if(app==="vks")refreshVKS();
  if (app === "telephony") refreshTelephony();
  if (app === "sfu") refreshVKSAdmin();
  if (app === "migration") refreshMigration();
  if (app === "server") refreshSettings();
  if (app === "cos") refreshCoS();
  if (app === "security") refreshPasskeys();
  if (app === "profile") loadMe();
  setMobilePane("list");
  if (mobileWorkspace) document.dispatchEvent(new CustomEvent("tayga:workspace-section", {detail: app}));
}

const WEB_UPLOAD_BYTES = 10 * 1024 * 1024 * 1024;

function isMobilePane() {
  return window.matchMedia && window.matchMedia("(max-width: 900px)").matches;
}

function setMobilePane(mode) {
  const root = $("view-account");
  if (!root) return;
  root.classList.toggle("pane-mode-list", mode === "list");
  root.classList.toggle("pane-mode-read", mode === "read");
  root.classList.toggle("pane-mode-folders", mode === "folders");
}

function setMsg(el, text, kind) {
  el.textContent = text || "";
  el.className = "msg" + (kind ? " " + kind : "");
}

function isAuthPublicPath(path) {
  return path === "/api/v1/auth/login"
    || path === "/api/v1/auth/certificate"
    || path === "/api/v1/auth/token"
    || path === "/api/v1/auth/mfa/verify"
    || path.startsWith("/api/v1/auth/webauthn/login/")
    || path.startsWith("/api/v1/auth/pwa/")
    || path.startsWith("/api/v1/auth/oidc/");
}

function clearSession() {
  window.TaygaBackups?.close();
  $("restore-file").value = "";
  setMsg($("backup-msg"), "");
  $("admin-session-content")?.replaceChildren();
  $("admin-device-content")?.replaceChildren();
  window.dispatchEvent(new Event("tms-products-session-ended"));
  resetMattermostBots();
  if (typeof omemoCancelOperations === 'function') omemoCancelOperations();
  mmProfileSessions.reset();
  resetBranding();
  resetTasks();
  resetComposeAttachments();
  resetComposeSMIME();
  mailState.messageID = "";
  showMailReader(null);
  disableWebPush().catch(() => {});
  stopChatLive();
  chatState.peer='';chatState.roster=[];chatState.messages=[];
  $('chat-messages')?.replaceChildren();
  window.TaygaPhone?.disconnect();
  $("sip-supervisor-open")?.classList.add("hidden");
  $("sip-supervisor-dialog")?.close();
  state.tokens = null;
  state.me = null;
  monitorRequest++;
  $("monitor-reliability")?.remove();
  state.challenge = "";
  state.methods = [];
  if (!mobileWorkspace) localStorage.removeItem("tayga.tokens");
  setNavOpen(false);
  stopMonitorLive();
  stopNotifyLive();
  notifyState.cursor = null;
  notifyState.seen.clear();
  $("compose-backdrop")?.classList.add("hidden");
  $("cal-backdrop")?.classList.add("hidden");
  $("contact-backdrop")?.classList.add("hidden");
}

function forceLogin(msg) {
  window.dispatchEvent(new Event('tms-session-ended'));
  clearSession();
  showPWALogin();
  if (msg) setMsg($("login-msg"), msg, "err");
  else setMsg($("login-msg"), "");
}

let tokenRefreshPromise = null;
let tokenRefreshSession = null;

function requestPWASession(method = "POST") {
  const request = () => fetch(pwaSessionPath, {
    method, headers: pwaAuthHeaders, credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(6000),
  });
  return navigator.locks?.request("tayga-pwa-session", request) ?? request();
}

async function signOutPWA() {
  if (persistentPWA) {
    localStorage.setItem("tayga.pwa.locked", "1");
    await requestPWASession("DELETE").catch(() => {});
  }
  forceLogin();
}

async function refreshAccessToken() {
  const sessionTokens = state.tokens;
  const refresh = sessionTokens?.refresh_token;
  if (!sessionTokens || (!persistentPWA && !refresh)) return false;
  if (!tokenRefreshPromise || tokenRefreshSession !== sessionTokens) {
    tokenRefreshSession = sessionTokens;
    const pending = (async () => {
      const res = persistentPWA ? await requestPWASession() : await fetch("/api/v1/auth/token", {
        method: "POST",
        cache: mobileWorkspace ? "no-store" : "default",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ grant_type: "refresh_token", refresh_token: refresh }),
      });
      const text = await res.text();
      let data = null;
      try { data = text ? JSON.parse(text) : null; } catch { data = null; }
      if (persistentPWA) {
        if (data?.email?.toLowerCase() !== state.email.toLowerCase()) return false;
        data = data.tokens;
      }
      if (!res.ok || !data?.access_token || state.tokens !== sessionTokens) return false;
      state.tokens = data;
      if (!mobileWorkspace) localStorage.setItem("tayga.tokens", JSON.stringify(data));
      if (notifyState.es) startNotifyLive();
      return true;
    })().finally(() => {
      if (tokenRefreshPromise === pending) {
        tokenRefreshPromise = null;
        tokenRefreshSession = null;
      }
    });
    tokenRefreshPromise = pending;
  }
  return tokenRefreshPromise;
}

async function api(path, opts = {}) {
  // Sensitive callers bind requests (including 401 retries) to their login.
  const {_guard, ...requestOpts} = opts;
  _guard?.();
  if(filesState.ownerID&&/^\/api\/v1\/files(?:[/?]|$)/.test(path)&&!/^\/api\/v1\/files\/(?:access|shares|library|office)/.test(path))path+=(path.includes('?')?'&':'?')+'owner_id='+encodeURIComponent(filesState.ownerID);
  const headers = Object.assign(opts.body instanceof FormData ? {} : { "Content-Type": "application/json" }, opts.headers || {});
  if (persistentPWA && isAuthPublicPath(path) && opts.method === "POST") Object.assign(headers, pwaAuthHeaders);
  if (state.tokens?.access_token) {
    headers.Authorization = "Bearer " + state.tokens.access_token;
  }
  const res = await fetch(path, Object.assign({}, requestOpts, { headers }, mobileWorkspace ? {cache: "no-store"} : {}));
  const text = await res.text();
  _guard?.();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = { error: text }; }
  if (!res.ok) {
    if (res.status === 401 && !opts._authRetry && !isAuthPublicPath(path)) {
      const refreshed = await refreshAccessToken();
      _guard?.();
      if (refreshed) {
        return api(path, Object.assign({}, opts, { _authRetry: true }));
      }
      forceLogin(t("session_expired"));
    }
    const err = new Error((data && data.error) || res.statusText || "request failed");
    err.status = res.status;
    err.data = data;
    throw err;
  }
  if (mobileWorkspace && opts.method && opts.method !== "GET" && /^\/api\/v1\/(mail\/messages|calendar\/invites|tasks\/notifications)(?:[/?]|$)/.test(path)) {
    document.dispatchEvent(new Event("tayga:workspace-notices"));
  }
  return data;
}

function b64urlToBuf(v) {
  const s = v.replace(/-/g, "+").replace(/_/g, "/");
  const pad = "=".repeat((4 - (s.length % 4)) % 4);
  const bin = atob(s + pad);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out.buffer;
}

function bufToB64url(buf) {
  const bytes = new Uint8Array(buf);
  let s = "";
  for (const b of bytes) s += String.fromCharCode(b);
  return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

function reviveCreation(publicKey) {
  const o = structuredClone(publicKey);
  o.challenge = b64urlToBuf(o.challenge);
  o.user.id = b64urlToBuf(o.user.id);
  if (o.excludeCredentials) {
    o.excludeCredentials = o.excludeCredentials.map((c) => Object.assign({}, c, { id: b64urlToBuf(c.id) }));
  }
  return o;
}

function reviveRequest(publicKey) {
  const o = structuredClone(publicKey);
  o.challenge = b64urlToBuf(o.challenge);
  if (o.allowCredentials) {
    o.allowCredentials = o.allowCredentials.map((c) => Object.assign({}, c, { id: b64urlToBuf(c.id) }));
  }
  return o;
}

function credentialToJSON(cred) {
  const r = cred.response;
  const out = {
    id: cred.id,
    rawId: bufToB64url(cred.rawId),
    type: cred.type,
    response: {},
    clientExtensionResults: cred.getClientExtensionResults?.() || {},
  };
  if (r.attestationObject) {
    out.response = {
      clientDataJSON: bufToB64url(r.clientDataJSON),
      attestationObject: bufToB64url(r.attestationObject),
      transports: r.getTransports?.() || [],
    };
  } else {
    out.response = {
      clientDataJSON: bufToB64url(r.clientDataJSON),
      authenticatorData: bufToB64url(r.authenticatorData),
      signature: bufToB64url(r.signature),
      userHandle: r.userHandle ? bufToB64url(r.userHandle) : null,
    };
  }
  return out;
}

function fmtBytes(n) {
  if (n == null) return "—";
  if (n < 1024) return n + " B";
  if (n < 1024*1024) return (n/1024).toFixed(1) + " KiB";
  if (n < 1024*1024*1024) return (n/(1024*1024)).toFixed(1) + " MiB";
  return (n/(1024*1024*1024)).toFixed(2) + " GiB";
}

async function loadMe() {
  try {
    const me = await api("/api/v1/me");
    state.me = me;
    window.TaygaBackups?.sync();
    if (!me.is_global_admin) $("monitor-reliability")?.remove();
    $("sip-supervisor-open")?.classList.toggle("hidden", !me.can_view_sip_queues);
    $("mm-chat-sip")?.classList.toggle("hidden", !me.sip_web_enabled);
    if (!$("app-profile")?.classList.contains("hidden")) refreshPhoneAssignments();
    window.TaygaPhone?.check();
    refreshBranding();
    refreshMailImagePreferences();
    state.email = me.email || state.email;
    $("acct-email").textContent = me.email;
    localStorage.setItem("tayga.email", state.email);
    const q = me.quota_bytes > 0
      ? `${fmtBytes(me.used_bytes)} / ${fmtBytes(me.quota_bytes)}`
      : `${fmtBytes(me.used_bytes)} · ${t("profile_unlimited")}`;
    $("acct-quota").textContent = q;
    $("acct-role").textContent = t(me.is_admin?"profile_admin":"profile_user");
    if($("profile-name")&&document.activeElement!==$("profile-name"))$("profile-name").value=me.display_name||"";
    $("profile-info").innerHTML=`<dt>${t("users_status")}</dt><dd>${t(me.enabled?"users_active":"users_disabled")}</dd><dt>${t("profile_auth")}</dt><dd>${escapeHtml(me.auth_source||"local")}</dd><dt>${t("email")}</dt><dd>${escapeHtml(me.email)}</dd>`;
    refreshSignature();
    $("nav-admin")?.classList.toggle("hidden", !me.is_admin);
    if ($("workspace-admin-entry")) $("workspace-admin-entry").hidden = !me.is_admin;
    document.querySelectorAll('[data-app="telephony"]').forEach(button => {
      button.hidden = !canManageTelephony(me);
    });
    // Migration is always listed; forms unlock when features.migration is true.
    $("nav-migration")?.classList.toggle("hidden", !state.me?.is_admin);
    updateNavUser(me.email, !!me.is_admin);
  } catch (err) {
    if (err.status === 401) return;
    $("acct-meta").textContent = err.message;
  }
}

function fmtNum(n) {
  if (n == null) return "—";
  return Number(n).toLocaleString();
}

let monitorLastHistory = null;
const monitorHistory = {
  max: 48,
  goroutines: [],
  heap: [],
  outbound: [],
};
let monitorTimer = null;

function pushHistory(series, value) {
  series.push(Number(value) || 0);
  while (series.length > monitorHistory.max) series.shift();
}

function svgEl(tag, attrs, html) {
  const a = Object.entries(attrs || {}).map(([k, v]) => `${k}="${String(v).replace(/"/g, "&quot;")}"`).join(" ");
  return html != null ? `<${tag} ${a}>${html}</${tag}>` : `<${tag} ${a} />`;
}

function renderBarGroup(host, groups, opts = {}) {
  if (!host) return;
  const w = 320, h = 150, padL = 36, padR = 10, padT = 12, padB = 36;
  const colors = opts.colors || ["#e8b84a", "#d97706", "#5b8def"];
  const labels = groups.map((g) => g.label);
  const series = opts.series || ["a", "b"];
  const seriesLabels = opts.seriesLabels || series;
  let max = 0;
  groups.forEach((g) => series.forEach((k) => { max = Math.max(max, Number(g[k]) || 0); }));
  if (max <= 0) max = 1;
  const slot = (w - padL - padR) / Math.max(groups.length, 1);
  const barW = Math.min(18, slot / (series.length + 1.2));
  let bars = "";
  groups.forEach((g, i) => {
    const x0 = padL + i * slot + slot / 2;
    series.forEach((k, si) => {
      const v = Number(g[k]) || 0;
      const bh = ((h - padT - padB) * v) / max;
      const x = x0 - (series.length * barW + (series.length - 1) * 4) / 2 + si * (barW + 4);
      const y = h - padB - bh;
      bars += svgEl("rect", {
        x: x.toFixed(1), y: y.toFixed(1), width: barW.toFixed(1), height: Math.max(bh, 1).toFixed(1),
        rx: 2, fill: colors[si % colors.length], opacity: 0.92,
      });
    });
    bars += svgEl("text", {
      x: x0.toFixed(1), y: h - 10, "text-anchor": "middle", fill: "rgba(255,255,255,0.55)", "font-size": 11,
    }, escapeHtml(labels[i]));
  });
  const ticks = [0, 0.5, 1].map((p) => {
    const y = h - padB - (h - padT - padB) * p;
    const val = Math.round(max * p);
    return svgEl("line", { x1: padL, x2: w - padR, y1: y.toFixed(1), y2: y.toFixed(1), stroke: "rgba(255,255,255,0.08)" })
      + svgEl("text", { x: padL - 6, y: (y + 3).toFixed(1), "text-anchor": "end", fill: "rgba(255,255,255,0.4)", "font-size": 10 }, fmtNum(val));
  }).join("");
  const legend = seriesLabels.map((name, i) =>
    `<span><i style="background:${colors[i % colors.length]}"></i>${escapeHtml(name)}</span>`
  ).join("");
  host.innerHTML = `<svg viewBox="0 0 ${w} ${h}" role="img">${ticks}${bars}</svg><div class="chart-legend">${legend}</div>`;
}

function renderHBars(host, items, opts = {}) {
  if (!host) return;
  const w = 320, rowH = 28, padL = 88, padR = 54, padT = 8;
  const h = padT + items.length * rowH + 8;
  const max = Math.max(1, ...items.map((it) => Number(it.value) || 0));
  const color = opts.color || "#3d8ea8";
  let body = "";
  items.forEach((it, i) => {
    const y = padT + i * rowH;
    const bw = ((w - padL - padR) * (Number(it.value) || 0)) / max;
    body += svgEl("text", { x: padL - 8, y: y + 14, "text-anchor": "end", fill: "rgba(255,255,255,0.65)", "font-size": 11 }, escapeHtml(it.label));
    body += svgEl("rect", { x: padL, y: y + 4, width: (w - padL - padR), height: 14, rx: 3, fill: "rgba(255,255,255,0.06)" });
    body += svgEl("rect", { x: padL, y: y + 4, width: Math.max(bw, 2).toFixed(1), height: 14, rx: 3, fill: color, opacity: 0.9 });
    body += svgEl("text", { x: w - 8, y: y + 14, "text-anchor": "end", fill: "rgba(255,255,255,0.75)", "font-size": 11 }, escapeHtml(it.display || fmtNum(it.value)));
  });
  host.innerHTML = `<svg viewBox="0 0 ${w} ${h}" role="img">${body}</svg>`;
}

function renderSparkline(values, color) {
  const w = 220, h = 56, pad = 4;
  if (!values.length) {
    return `<svg viewBox="0 0 ${w} ${h}"><text x="8" y="30" fill="rgba(255,255,255,0.4)" font-size="11">нет данных</text></svg>`;
  }
  const min = Math.min(...values);
  const max = Math.max(...values);
  const span = Math.max(max - min, 1);
  const pts = values.map((v, i) => {
    const x = pad + (i * (w - pad * 2)) / Math.max(values.length - 1, 1);
    const y = h - pad - ((v - min) / span) * (h - pad * 2);
    return `${x.toFixed(1)},${y.toFixed(1)}`;
  }).join(" ");
  const last = values[values.length - 1];
  const area = `${pad},${h - pad} ${pts} ${w - pad},${h - pad}`;
  return `<svg viewBox="0 0 ${w} ${h}" role="img">
    <polygon points="${area}" fill="${color}" opacity="0.18"></polygon>
    <polyline points="${pts}" fill="none" stroke="${color}" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"></polyline>
    <circle cx="${pts.split(" ").pop().split(",")[0]}" cy="${pts.split(" ").pop().split(",")[1]}" r="2.5" fill="${color}"></circle>
  </svg>`;
}

function formatUptime(seconds) {
  let remaining = Math.max(0, Math.floor(Number(seconds) || 0));
  const ru = lang === "ru";
  const units = [[86400, ru ? "д" : "d"], [3600, ru ? "ч" : "h"], [60, ru ? "мин" : "m"], [1, ru ? "с" : "s"]];
  const parts = [];
  for (const [size, label] of units) {
    const value = Math.floor(remaining / size);
    remaining %= size;
    if (value || (size === 1 && !parts.length)) parts.push(`${value} ${label}`);
    if (parts.length === 2) break;
  }
  return parts.join(" ");
}

let monitorRequest = 0;
// Monotone Hermite interpolation passes through samples without introducing peaks.
function workspaceChartPath(points) {
 if(!points.length)return '';
 if(points.length===1)return `M${points[0][0]},${points[0][1]}`;
 const slopes=points.slice(1).map((p,i)=>(p[1]-points[i][1])/(p[0]-points[i][0]||1));
 const tangents=points.map((p,i)=>i===0?slopes[0]:i===points.length-1?slopes.at(-1):slopes[i-1]*slopes[i]<=0?0:2*slopes[i-1]*slopes[i]/(slopes[i-1]+slopes[i]));
 for(let i=0;i<slopes.length;i++){if(!slopes[i]){tangents[i]=tangents[i+1]=0;continue}const a=tangents[i]/slopes[i],b=tangents[i+1]/slopes[i],norm=a*a+b*b;if(norm>9){const scale=3/Math.sqrt(norm);tangents[i]=scale*a*slopes[i];tangents[i+1]=scale*b*slopes[i]}}
 const f=n=>Number(n.toFixed(2));let path=`M${f(points[0][0])},${f(points[0][1])}`;
 for(let i=1;i<points.length;i++){const a=points[i-1],b=points[i],step=(b[0]-a[0])/3;path+=` C${f(a[0]+step)},${f(a[1]+tangents[i-1]*step)} ${f(b[0]-step)},${f(b[1]-tangents[i]*step)} ${f(b[0])},${f(b[1])}`}
 return path;
}
function renderTimeChart(host,key,series,unit='',supplied=null,range=null){
 if(!host)return;const samples=(supplied||[]).filter(s=>Number.isFinite(s.time));
 if(!samples.length){host.innerHTML='<p class="workspace-chart-empty">'+mailImageText('История пока не накоплена. Метрики сохраняются раз в минуту.','No history yet. Metrics are saved every minute.')+'</p>';return}
 const w=680,h=236,left=48,right=16,top=18,bottom=32,plotW=w-left-right,plotH=h-top-bottom,baseline=h-bottom;
 const rawMax=Math.max(1,...samples.flatMap(s=>s.values.filter(v=>Number.isFinite(v))));const roughStep=rawMax*1.12/4,power=10**Math.floor(Math.log10(roughStep));const step=([1,2,2.5,5,10].find(v=>v*power>=roughStep)||10)*power,max=Math.ceil(rawMax*1.06/step)*step;
 const from=Number.isFinite(range?.from)?range.from:samples[0].time,to=Number.isFinite(range?.to)?range.to:samples.at(-1).time,span=Math.max(to-from,60000);
 const colors=['#628548','#cfaa65','#8fa17c','#8aa29a','#b78f78','#a4a87e'];let grid='',lines='',defs='';
 const number=v=>new Intl.NumberFormat(lang==='en'?'en-GB':'ru-RU',{maximumFractionDigits:Math.abs(v)<1?2:1}).format(v);
 for(let i=0;i<=4;i++){const y=baseline-plotH*i/4;grid+=`<line x1="${left}" x2="${w-right}" y1="${y}" y2="${y}" class="workspace-chart-grid"/><text x="${left-10}" y="${y+3}" text-anchor="end" class="workspace-chart-tick">${escapeHtml(number(max*i/4))}</text>`}
 for(let i=0;i<5;i++){const x=left+plotW*i/4;grid+=`<text x="${x}" y="${h-8}" text-anchor="${i===0?'start':i===4?'end':'middle'}" class="workspace-chart-tick">${escapeHtml(new Date(from+(to-from)*i/4).toLocaleTimeString(lang==='en'?'en-GB':'ru-RU',{hour:'2-digit',minute:'2-digit'}))}</text>`}
 const order=series.map((_,i)=>i).reverse();for(const index of order){const color=colors[index%colors.length],id='chart-'+(host.id||key).replace(/[^a-zA-Z0-9_-]/g,'')+'-'+index;defs+=`<linearGradient id="${id}" x1="0" x2="0" y1="0" y2="1"><stop offset="0%" stop-color="${color}" stop-opacity="${index===0?.3:.12}"/><stop offset="100%" stop-color="${color}" stop-opacity=".025"/></linearGradient>`;
  let points=[],previous=null,last=null;const flush=()=>{if(!points.length)return;const path=workspaceChartPath(points);if(points.length>1)lines+=`<path d="${path} L${points.at(-1)[0]},${baseline} L${points[0][0]},${baseline} Z" fill="url(#${id})" class="workspace-chart-area"/>`;lines+=`<path d="${path}" fill="none" stroke="${color}" stroke-width="${index===0?2.2:1.5}" stroke-linecap="round" stroke-linejoin="round" vector-effect="non-scaling-stroke"/>`;points=[]};
  for(const sample of samples){const value=sample.values[index];if(!Number.isFinite(value)){flush();previous=sample;continue}if(previous&&(sample.time-previous.time>150000||sample.boot!==previous.boot))flush();const p=[left+(sample.time-from)/span*plotW,baseline-value/max*plotH];if(points.length&&p[0]<=points.at(-1)[0])flush();points.push(p);last={point:p,value,time:sample.time};previous=sample}flush();if(last)lines+=`<circle cx="${last.point[0]}" cy="${last.point[1]}" r="3" fill="${color}" stroke="var(--work-panel)" stroke-width="1.4"><title>${escapeHtml(series[index].label+': '+number(last.value)+' · '+new Date(last.time).toLocaleString())}</title></circle>`;
 }
 const caption=mailImageText('Данные сервера','Server data')+' · '+unit;host.innerHTML=`<div class="workspace-chart-caption"><span>${escapeHtml(unit)}</span><span>${escapeHtml(mailImageText('Наблюдений: ','Samples: ')+samples.length)}</span></div><svg viewBox="0 0 ${w} ${h}" role="img" aria-label="${escapeHtml(series.map(s=>s.label).join(', '))}"><title>${escapeHtml(caption)}</title><desc>${escapeHtml(mailImageText('Пробелы означают отсутствие наблюдений. Плавные линии проходят через фактические значения.','Gaps indicate missing samples. Smooth lines pass through the observed values.'))}</desc><defs>${defs}</defs>${grid}${lines}</svg><div class="chart-legend">${series.map((s,i)=>`<span><i style="background:${colors[i%colors.length]}"></i>${escapeHtml(s.label)}<strong>${Number.isFinite(s.value)?escapeHtml(number(s.value)):'—'}</strong></span>`).join('')}</div>`;
}
function renderMonitorHistory(history){
 const server=history.server||[],tenant=history.tenant||[];
 const draw=(id,key,rows,definitions,unit)=>{const points=rows.map(row=>({time:row.at,boot:row.boot,values:definitions.map(item=>{const value=row.values[item.key];return typeof value==='number'?value/(item.divisor||1):null})}));const series=definitions.map((item,i)=>({label:item.label,value:points.at(-1)?.values[i]}));renderTimeChart($(id),key,series,unit,points,history)};
 const combined=tenant.map(row=>({...row,values:{...row.values}})),byTime=new Map(combined.map(row=>[row.at,row]));for(const row of server){let point=byTime.get(row.at);if(!point){point={...row,values:{}};combined.push(point)}point.values.server_messages=row.values.messages;point.values.server_bytes=row.values.bytes}combined.sort((a,b)=>a.at-b.at);
 draw('chart-bars','messages',combined,[{key:'messages',label:'Организация'},...(history.global?[{key:'server_messages',label:'Сервер'}]:[])],'Сохранённые письма');
 draw('chart-storage','storage',combined,[{key:'bytes',label:'Организация',divisor:1048576},...(history.global?[{key:'server_bytes',label:'Сервер',divisor:1048576}]:[])],'МиБ');
 if(!history.global){for(const id of ['chart-runtime','chart-sparklines','chart-network','protection-stats','chart-delivery','chart-host-cpu','chart-host-memory'])$(id).textContent='Метрики сервера доступны глобальному администратору.';return}
 // Rates use adjacent samples only; restarts and missing history remain gaps.
 const deltas=server.map((row,i)=>{const old=server[i-1],minutes=old?(row.at-old.at)/60000:0,values={};if(old&&old.boot===row.boot&&minutes>0&&minutes<=2.5){for(const key of ['mail.accepted','mail.rejected','protection.pass','protection.tag','protection.quarantine','protection.reject']){const a=row.values[key],b=old.values[key];if(typeof a==='number'&&typeof b==='number'&&a>=b)values[key]=(a-b)/minutes}const total=row.values['host.cpu_total']-old.values['host.cpu_total'],idle=row.values['host.cpu_idle']-old.values['host.cpu_idle'];if(total>0&&idle>=0&&idle<=total)values.cpu=100*(1-idle/total)}if(['protection.tag','protection.quarantine','protection.reject'].every(k=>typeof values[k]==='number'))values.spam=values['protection.tag']+values['protection.quarantine']+values['protection.reject'];return {...row,values}});
 draw('chart-delivery','delivery',deltas,[{key:'mail.accepted',label:mailImageText('Принято','Accepted')},{key:'mail.rejected',label:mailImageText('Отклонено','Rejected')},{key:'spam',label:mailImageText('Спам','Spam')},{key:'protection.pass',label:mailImageText('Не спам','Not spam')}],mailImageText('На получателя / мин · спам — результат проверки','Per recipient / min · spam is a scan result'));
 draw('chart-host-cpu','cpu',deltas,[{key:'cpu',label:'CPU'}],'%');
 draw('chart-host-memory','ram',server,[{key:'host.memory_used',label:mailImageText('Используется','Used'),divisor:1073741824},{key:'host.memory_total',label:mailImageText('Всего','Total'),divisor:1073741824},{key:'host.swap_used',label:'Swap',divisor:1073741824}],mailImageText('ГиБ · весь сервер','GiB · whole server'));
 for(const [id,available] of [['chart-host-cpu',deltas.some(r=>Number.isFinite(r.values.cpu))],['chart-host-memory',server.some(r=>Number.isFinite(r.values['host.memory_total']))],['chart-delivery',deltas.some(r=>Number.isFinite(r.values['mail.accepted']))]])if(!available&&$(id))$(id).textContent=mailImageText('Нет данных. Для CPU и почты нужны два наблюдения; метрики машины доступны на Linux.','No data. CPU and mail need two samples; host metrics are available on Linux.');
 draw('chart-runtime','runtime',server,[{key:'goroutines',label:'Горутины'},{key:'queue',label:'В очереди'}],'Количество');
 draw('chart-sparklines','heap',server,[{key:'heap',label:'Память',divisor:1048576}],'МиБ');
 const keys=[...new Set(server.flatMap(row=>Object.keys(row.values).filter(key=>key.startsWith('network.'))))].sort();
 const rates=server.map((row,i)=>{const old=server[i-1],seconds=old?(row.at-old.at)/1000:0,values={};for(const key of keys){if(old&&old.boot===row.boot&&seconds>0&&seconds<=150&&typeof row.values[key]==='number'&&typeof old.values[key]==='number'&&row.values[key]>=old.values[key])values[key]=(row.values[key]-old.values[key])/seconds/1024}return {...row,values}});
 if(keys.length)draw('chart-network','network',rates,keys.map(key=>({key,label:key.slice(8).replace('.rx_bytes',' · Приём').replace('.tx_bytes',' · Отправка')})),'КиБ/с');else $('chart-network').textContent='Сетевые счётчики недоступны на этой системе.';
 const labels={pass:'Пропущено',tag:'Помечено',quarantine:'В спам',reject:'Отклонено',greylist:'Отложено',error:'Ошибки проверки'};
 draw('protection-stats','protection',server.map(row=>({...row,values:{...Object.fromEntries(Object.keys(labels).map(key=>['protection.'+key,0])),...row.values}})),Object.entries(labels).map(([key,label])=>({key:'protection.'+key,label})),'Решения с запуска сервера');
}
$('monitor-period')?.addEventListener('change',()=>refreshMonitor());

function startMonitorLive() {
  stopMonitorLive();
  monitorTimer = setInterval(() => {
    if (!$("view-account") || $("view-account").classList.contains("hidden")) return;
    if ($("app-monitor")?.classList.contains("hidden")) return;
    refreshMonitor();
  }, 5000);
}

function stopMonitorLive() {
  if (monitorTimer) {
    clearInterval(monitorTimer);
    monitorTimer = null;
  }
}

function renderDeployment(deployment) {
  const root=$("monitor-deployment");if(!root)return;
  root.hidden=!deployment;if(!deployment){root.innerHTML="";return;}
  const text=(ru,en)=>mailImageText(ru,en);
  const states={running:text("Работает","Running"),ready:text("Готов","Ready"),active:text("Активна","Active"),listening:text("Порт открыт","Listening"),enabled:text("Включена","Enabled"),reachable:text("Доступна","Reachable"),standby:text("Резерв","Standby"),starting:text("Запускается","Starting"),draining:text("Выводится","Draining"),fenced:text("Изолирован","Fenced"),unreachable:text("Нет связи","Unreachable"),unknown:text("Нет свежих данных","Unknown"),stopped:text("Остановлен","Stopped"),disabled:text("Отключена","Disabled"),error:text("Ошибка проверки","Check failed")};
  const names={smtp:"SMTP",submission:"Submission",smtps:"SMTPS",imap:"IMAP",imaps:"IMAPS",pop3:"POP3",pop3s:"POP3S",managesieve:"ManageSieve",http:"HTTP",https:"HTTPS",cluster_transport:text("Межузловой транспорт","Cluster transport"),database:text("База данных","Database"),sip:"SIP",mattermost:"Mattermost",files:text("Файловая служба","Files"),workspace:"Workspace"};
  const mode=deployment.mode==="cluster"?text("Кластер","Cluster"):"Standalone";
  let content=`<h4>${text("Серверы и службы","Servers and services")}</h4><p><strong>${mode}</strong>`;
  if(!deployment.available){root.innerHTML=content+` · ${text("Топология временно недоступна","Topology temporarily unavailable")}</p>`;return;}
  content+=` · ${text("Всего серверов","Total servers")}: ${Number(deployment.total)||0} · ${text("На связи","Alive")}: ${Number(deployment.up)||0}</p>`;
  content+=`<p class="meta">${text("«Порт открыт» — проверка TCP; «Включена» — настройка службы. Просроченный отчёт не подтверждает работу служб.","Listening is a TCP check; Enabled describes configuration. An expired report does not prove service health.")}</p>`;
  for(const node of deployment.nodes||[]){
    content+=`<section class="card"><h4>${escapeHtml(node.id)} <span class="meta">${escapeHtml(node.role)}</span></h4><p>${escapeHtml(node.hostname||"—")} · <strong>${escapeHtml(states[node.state]||node.state)}</strong></p><p class="meta">${text("Последний отчёт","Last report")}: ${escapeHtml(node.observed_at&&!String(node.observed_at).startsWith("0001")?new Date(node.observed_at).toLocaleString():"—")}</p><dl class="monitor-grid">`;
    for(const service of node.services||[])content+=`<div><dt>${escapeHtml(names[service.name]||service.name)}</dt><dd>${escapeHtml(states[service.state]||service.state)}</dd></div>`;
    content+="</dl></section>";
  }
  root.innerHTML=content;
}

function renderMonitorReliability(snapshot) {
  const previous = $("monitor-reliability");
  if (!snapshot || !state.me?.is_global_admin) {
    previous?.remove();
    return;
  }
  const tr = mailImageText;
  const locale = tr("ru-RU", "en-GB");
  const date = new Intl.DateTimeFormat(locale, {dateStyle:"short", timeStyle:"medium"});
  const time = iso => {
    const ms = Date.parse(iso);
    return Number.isFinite(ms) && !String(iso).startsWith("0001") ? date.format(ms) : "—";
  };
  const percent = new Intl.NumberFormat(locale, {style:"percent", maximumFractionDigits:1});
  const make = (tag, text, cls) => {
    const el = document.createElement(tag);
    if (text != null) el.textContent = text;
    if (cls) el.className = cls;
    return el;
  };
  const badge = (text, tone) => make("span", text, "badge " + tone);
  const pair = (parent, name, value) => {
    const row = make("div");
    row.append(make("dt", name), make("dd", value));
    parent.append(row);
  };
  const root = make("section", null, "chart-card");
  root.id = "monitor-reliability";
  root.setAttribute("aria-labelledby", "reliability-title");
  const header = make("header");
  const title = make("h3", tr("Надёжность", "Reliability"));
  title.id = "reliability-title";
  header.append(title, make("span", tr("Проверено ", "Checked ") + time(snapshot.checked_at), "meta"));

  const columns = make("div", null, "reliability-columns");
  const disks = make("section");
  const limits = [];
  if (snapshot.min_free_bytes > 0) limits.push(fmtBytes(snapshot.min_free_bytes));
  if (snapshot.min_free_percent > 0) limits.push(percent.format(snapshot.min_free_percent / 100));
  disks.append(make("h4", tr("Свободное место на диске", "Free disk space")));
  if (limits.length) disks.append(make("p", tr("Порог предупреждения · ", "Alert threshold · ") + limits.join(" / "), "meta"));
  const roles = {mail:tr("Почта", "Mail"), database:tr("База данных", "Database"), backups:tr("Резервные копии", "Backups"), logs:tr("Журналы", "Logs")};
  const diskList = make("ul");
  for (const disk of snapshot.disks || []) {
    const item = make("li");
    item.append(make("span", Object.hasOwn(roles, disk.role) ? roles[disk.role] : "—"));
    if ((disk.state === "ok" || disk.state === "low") && disk.total_bytes > 0 && disk.available_bytes >= 0) {
      const free = fmtBytes(disk.available_bytes) + tr(" из ", " of ") + fmtBytes(disk.total_bytes);
      item.append(make("span", free + " · " + percent.format(disk.available_bytes / disk.total_bytes)),
        disk.state === "low" ? badge(tr("Мало места", "Low space"), "warn") : badge(tr("В норме", "OK"), "ok"));
    } else item.append(badge(tr("Нет данных", "Unavailable"), "neutral"));
    diskList.append(item);
  }
  if (diskList.children.length) disks.append(diskList);
  else disks.append(make("p", tr("Нет данных", "Unavailable"), "meta"));

  const rotation = snapshot.rotation;
  const backup = make("section");
  const rotationHeader = make("header");
  const states = {
    off:tr("Отключена", "Off"), pending:tr("Ожидает запуска", "Pending"), running:tr("Выполняется", "Running"),
    ok:tr("Завершена", "Completed"), failed:tr("Ошибка", "Failed")
  };
  const status = rotation.enabled ? rotation.state : "off";
  rotationHeader.append(make("h4", tr("Ротация резервных копий", "Backup rotation")),
    badge(Object.hasOwn(states, status) ? states[status] : "—", status === "failed" ? "warn" : status === "ok" ? "ok" : "neutral"));
  const policy = make("dl");
  pair(policy, tr("Сколько последних копий хранить", "Latest backups to keep"), rotation.keep_last);
  pair(policy, tr("Срок хранения, дней", "Retention in days"), rotation.keep_days);
  if (rotation.last_run) pair(policy, tr("Последний запуск", "Last run"), time(rotation.last_run));
  if (status === "ok") {
    pair(policy, tr("Проверено копий", "Backups checked"), rotation.managed);
    pair(policy, tr("Удалено копий", "Backups removed"), rotation.removed + " · " + fmtBytes(rotation.bytes));
  }
  backup.append(rotationHeader, policy);
  columns.append(disks, backup);

  const sync = make("section", null, "reliability-sync");
  const syncHeader = make("header");
  syncHeader.append(make("h4", tr("Синхронизация почты", "Mail sync")));
  sync.append(syncHeader);
  let restoreFocus;
  if (!snapshot.sync_available) {
    syncHeader.append(badge(tr("Нет данных", "Unavailable"), "neutral"));
  } else {
    const rows = snapshot.sync || [];
    syncHeader.append(snapshot.sync_total
      ? badge(tr("Активные сбои · ", "Active issues · ") + snapshot.sync_total, "warn")
      : badge(tr("Повторных сбоев нет", "No repeated failures"), "ok"));
    const note = tr("Учитываются три ошибки подряд за 15 минут в одном потоке.", "A sync stream is flagged after three consecutive errors in 15 minutes.");
    const count = snapshot.sync_total > rows.length ? tr(` Показано ${rows.length} из ${snapshot.sync_total}.`, ` Showing ${rows.length} of ${snapshot.sync_total}.`) : "";
    sync.append(make("p", note + count, "meta"));
    const protocols = {ews:"EWS", activesync:"ActiveSync", "mapi-http":"MAPI/HTTP"};
    const account = state.me;
    const actor = account.id;
    const focused = previous?.querySelector(".reliability-sync button:focus");
    const issues = make("ul");
    for (const row of rows) {
      const item = make("li");
      const protocol = Object.hasOwn(protocols, row.protocol) ? protocols[row.protocol] : "—";
      const address = make("bdi", row.email);
      if (typeof row.user_id === "string" && row.user_id.trim()) {
        const button = make("button");
        button.type = "button";
        button.title = tr("Открыть диагностику FlowSync", "Open FlowSync diagnostics");
        button.setAttribute("aria-label", [row.email, protocol, button.title].join(" · "));
        button.setAttribute("aria-haspopup", "dialog");
        button.append(address);
        button.onclick = () => {
          if (!button.isConnected || !state.tokens?.access_token || state.me !== account ||
              state.me.id !== actor || !state.me.is_global_admin) return;
          openFlowSyncDiagnostics({id:row.user_id, email:row.email});
        };
        // Polling can reorder rows while the administrator is using the keyboard.
        button.dataset.syncKey = JSON.stringify([row.user_id, row.protocol]);
        if (button.dataset.syncKey === focused?.dataset.syncKey) restoreFocus = button;
        item.append(button);
      } else item.append(address);
      item.append(make("span", protocol),
        make("span", tr("Ошибок · ", "Errors · ") + row.failures),
        make("span", tr("Первая · ", "First · ") + time(row.since), "meta"),
        make("span", tr("Последняя · ", "Last · ") + time(row.last), "meta"));
      issues.append(item);
    }
    if (issues.children.length) sync.append(issues);
  }
  root.append(header, columns, sync);
  if (previous) previous.replaceWith(root);
  else $("monitor-grid").after(root);
  restoreFocus?.focus({preventScroll:true});
}

async function refreshMonitor() {
  const request = ++monitorRequest;
  const actor = state.me?.id;
  try {
    const [d,history] = await Promise.all([api("/api/v1/admin/status", {cache:"no-store"}),api("/api/v1/admin/metrics/history?period="+($('monitor-period')?.value||'hour'))]);
    if (request !== monitorRequest || state.me?.id !== actor) return;
    const ten = d.tenant || {};
    const s = d.server || {};
    const g = d.go || {};
    const rows = [
      ["Tenant", ten.tenant_name || "—"],
      ["Uptime", formatUptime(d.uptime_sec)],
      ["Users (tenant)", fmtNum(ten.users) + " / " + fmtNum(ten.users_enabled) + " enabled"],
      ["Domains", fmtNum(ten.domains)],
      ["Messages (tenant)", fmtNum(ten.messages)],
      ["Bytes (tenant)", fmtBytes(ten.bytes_stored || 0)],
      ["Users (server)", fmtNum(s.users)],
      ["Messages (server)", fmtNum(s.messages)],
      ["Bytes (server)", fmtBytes(s.bytes_stored || 0)],
      ["Outbound queued", fmtNum(s.outbound_queued)],
      ["Goroutines", fmtNum(g.goroutines)],
      ["Heap", fmtBytes(g.heap_alloc || 0)],
    ];
    $("monitor-grid").innerHTML = rows.map(([k, v]) =>
      `<div><span class="meta">${escapeHtml(k)}</span><br/><strong>${escapeHtml(String(v))}</strong></div>`
    ).join("");
    monitorLastHistory=history;
    renderDeployment(d.deployment);
    renderMonitorReliability(d.reliability);
    renderMonitorHistory(history);
    setMsg($("monitor-msg"), "", "");
    return d;
  } catch (err) {
    if (request !== monitorRequest || state.me?.id !== actor) return;
    $("monitor-reliability")?.remove();
    setMsg($("monitor-msg"), err.message, "err");
  }
}

async function refreshQuarantine() {
  return refreshProtectionMessages();
}

$("btn-q-refresh")?.addEventListener("click", () => refreshQuarantine());
$("q-search")?.addEventListener("keydown", (e) => {
  if (e.key === "Enter") {
    e.preventDefault();
    refreshQuarantine();
  }
});

let maillogTimer = null;
let maillogOffset = 0, maillogRequest = 0;
const maillogPageSize = 100;

async function refreshMailLog(reset = true) {
  const pre = $("maillog-lines");
  const msg = $("maillog-msg");
  const scopeEl = $("maillog-scope");
  if (!pre) return;
  if (reset) maillogOffset = 0;
  const request = ++maillogRequest;
  const previous = $("maillog-prev"), next = $("maillog-next");
  if (previous) previous.disabled = true;
  if (next) next.disabled = true;
  const q = ($("maillog-q")?.value || "").trim();
  try {
    const params = new URLSearchParams({ limit: String(maillogPageSize + 1), offset: String(maillogOffset) });
    if (q) params.set("q", q);
    const d = await api("/api/v1/admin/mail-log?" + params.toString());
    if (request !== maillogRequest) return;
    const items = (d.items || []).slice(0, maillogPageSize);
    if (previous) previous.disabled = maillogOffset === 0;
    if (next) next.disabled = (d.items || []).length <= maillogPageSize;
    if (scopeEl) {
      const key = d.scope === "domain" ? "maillog_scope_domain" : "maillog_scope_global";
      scopeEl.setAttribute("data-i18n", key);
      scopeEl.textContent = t(key);
    }
    if (!items.length) {
      pre.textContent = t("maillog_empty");
    } else {
      pre.textContent = items.map((it) => it.line || "").filter(Boolean).join("\n");
    }
    pre.scrollTop = 0;
    setMsg(msg, items.length ? `${maillogOffset + 1}–${maillogOffset + items.length}` : "0", "");
  } catch (err) {
    if (request !== maillogRequest) return;
    pre.textContent = "";
    setMsg(msg, err.message, "err");
    if (previous) previous.disabled = maillogOffset === 0;
  }
}

function scheduleMailLogSearch() {
  if (maillogTimer) clearTimeout(maillogTimer);
  maillogTimer = setTimeout(() => refreshMailLog(), 220);
}

$("btn-maillog-search")?.addEventListener("click", () => refreshMailLog());
$("btn-maillog-refresh")?.addEventListener("click", () => refreshMailLog());
$("maillog-prev")?.addEventListener("click", () => {maillogOffset = Math.max(0, maillogOffset - maillogPageSize); refreshMailLog(false);});
$("maillog-next")?.addEventListener("click", () => {maillogOffset += maillogPageSize; refreshMailLog(false);});
$("maillog-q")?.addEventListener("input", () => scheduleMailLogSearch());
$("maillog-q")?.addEventListener("keydown", (e) => {
  if (e.key === "Enter") {
    e.preventDefault();
    refreshMailLog();
  }
});

let outboundOffset=0;
async function refreshOutbound() {
  const list = $("outbound-list");
  if (!list) return;
  try {
    const d = await api("/api/v1/admin/outbound?limit=30&offset="+outboundOffset);
    const items = d.items || [];
    if(!items.length && outboundOffset>0){outboundOffset=Math.max(0,outboundOffset-30);return refreshOutbound()}
    const pager=$('outbound-pager');if(pager){pager.replaceChildren();const prev=document.createElement('button'),next=document.createElement('button'),count=document.createElement('span');prev.className=next.className='btn-secondary';prev.textContent='Назад';next.textContent='Далее';prev.disabled=outboundOffset===0;next.disabled=outboundOffset+items.length>=d.total;count.textContent=items.length?`${outboundOffset+1}–${outboundOffset+items.length} / ${d.total}`:'0';prev.onclick=()=>{outboundOffset=Math.max(0,outboundOffset-30);refreshOutbound()};next.onclick=()=>{outboundOffset+=30;refreshOutbound()};pager.append(prev,count,next)}
    if (!items.length) {
      list.innerHTML = "<li class=\"meta\">Queue empty.</li>";
      return;
    }
    list.innerHTML = items.map((it) => {
      const err = it.last_error ? `<br/><span class="meta">${escapeHtml(it.last_error)}</span>` : "";
      return `<li>
        <strong>${escapeHtml(it.envelope_to)}</strong>
        <span class="meta"> from ${escapeHtml(it.envelope_from)} · ${it.attempts}/${it.max_attempts} · next ${escapeHtml(it.next_attempt || "")}</span>
        ${err}
        <div class="actions" style="margin-top:0.35rem">
          <button type="button" class="btn-secondary" data-out-retry="${escapeHtml(it.id)}">Retry now</button>
          <button type="button" class="btn-secondary" data-out-del="${escapeHtml(it.id)}">Drop</button>
        </div>
      </li>`;
    }).join("");
    list.querySelectorAll("[data-out-retry]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        try {
          await api("/api/v1/admin/outbound/" + btn.getAttribute("data-out-retry") + "/retry", { method: "POST" });
          setMsg($("outbound-msg"), "Queued for immediate retry.", "ok");
          refreshOutbound();
        } catch (err) { setMsg($("outbound-msg"), err.message, "err"); }
      });
    });
    list.querySelectorAll("[data-out-del]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        if (!await askConfirm("Drop this queued message without DSN?", { danger: true })) return;
        try {
          await api("/api/v1/admin/outbound/" + btn.getAttribute("data-out-del"), { method: "DELETE" });
          setMsg($("outbound-msg"), "Dropped.", "ok");
          refreshOutbound();
        } catch (err) { setMsg($("outbound-msg"), err.message, "err"); }
      });
    });
  } catch (err) {
    list.innerHTML = `<li class="meta">${escapeHtml(err.message)}</li>`;
  }
}

$("btn-monitor-refresh").addEventListener("click", () => refreshMonitor());

async function downloadBackup(includeMail) {
  setMsg($("backup-msg"), mailImageText("Готовим архив…","Preparing backup…"));
  try {
    const q = includeMail ? "?include_mail=1" : "";
    const headers = {};
    if (state.tokens?.access_token) headers.Authorization = "Bearer " + state.tokens.access_token;
    const res = await fetch("/api/v1/admin/backup" + q, { headers });
    if (!res.ok) {
      const text = await res.text();
      throw new Error(text || ("HTTP " + res.status));
    }
    const blob = await res.blob();
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = "tayga-backup.tar.gz";
    a.click();
    URL.revokeObjectURL(a.href);
    setMsg($("backup-msg"), mailImageText("Архив скачан.","Backup downloaded."), "ok");
  } catch (err) {
    setMsg($("backup-msg"), err.message, "err");
  }
}
$("btn-backup").addEventListener("click", () => downloadBackup(false));
$("btn-backup-mail").addEventListener("click", () => downloadBackup(true));

$("btn-restore").addEventListener("click", async () => {
  const input = $("restore-file");
  if (!input.files || !input.files[0]) {
    setMsg($("backup-msg"), mailImageText("Выберите архив резервной копии","Choose a backup archive"), "err");
    return;
  }
  if (!await askConfirm(mailImageText(
    "Восстановление изменит рабочие данные. Тайга создаст недостающие организации и пользователей и может обновить существующие учётные записи.",
    "This will change live data. Tayga will create missing organizations and users and may update existing accounts."
  ), { danger: true, title:t("backup_restore"), okText:t("backup_import") })) return;
  setMsg($("backup-msg"), mailImageText("Восстановление…","Restoring…"));
  try {
    const fd = new FormData();
    fd.append("file", input.files[0]);
    fd.append("include_mail", "1");
    const headers = {};
    if (state.tokens?.access_token) headers.Authorization = "Bearer " + state.tokens.access_token;
    const res = await fetch("/api/v1/admin/backup/restore", { method: "POST", headers, body: fd });
    const text = await res.text();
    let data;
    try { data = JSON.parse(text); } catch { data = { error: text }; }
    if (!res.ok) throw new Error(data.error || ("HTTP " + res.status));
    setMsg($("backup-msg"),
      [mailImageText("Создано пользователей", "Users created") + " · " + (data.users_created || 0),
       mailImageText("Пропущено", "Skipped") + " · " + (data.users_skipped || 0),
       mailImageText("Восстановлено скриптов", "Scripts restored") + " · " + (data.scripts_restored || 0),
       mailImageText("Файлов почты", "Mail files") + " · " + (data.mail_files || 0)].join(", "), "ok");
    refreshMonitor();
    refreshTenantNav();
  } catch (err) {
    setMsg($("backup-msg"), err.message, "err");
  }
});

const tenantNav = {
  level: "tenants", // tenants | domains | users
  tenantID: "",
  tenantName: "",
  domainID: "",
  domainName: "",
  global: false,
};

function setTenantLevel(level) {
  tenantNav.level = level;
  if (!$("app-tenants")?.classList.contains("hidden")) updateCreateButton("tenants");
  document.querySelectorAll("[data-directory]").forEach(btn=>{btn.classList.toggle("is-active",btn.dataset.directory===level);btn.disabled=(btn.dataset.directory==="domains"&&!tenantNav.tenantID)||(btn.dataset.directory==="users"&&!tenantNav.domainID);});
  $("tenant-level-tenants")?.classList.toggle("hidden", level !== "tenants");
  $("tenant-level-domains")?.classList.toggle("hidden", level !== "domains");
  $("tenant-level-users")?.classList.toggle("hidden", level !== "users");
  const heading = $("tenant-heading");
  if (heading) {
    const key = level === "domains" ? "domains_title" : level === "users" ? "users_title" : "tenants_title";
    heading.setAttribute("data-i18n", key);
    heading.textContent = t(key);
  }
  const crumb = $("tenant-crumb");
  if (crumb) {
    const parts = [];
    if (level === "tenants") {
      parts.push(`<span class="crumb-current">${escapeHtml(t("tenants_title"))}</span>`);
    } else {
      parts.push(`<button type="button" data-crumb="tenants">${escapeHtml(t("tenants_title"))}</button>`);
    }
    if (level === "domains" || level === "users") {
      parts.push(`<span class="crumb-sep">/</span>`);
      if (level === "domains") {
        parts.push(`<span class="crumb-current">${escapeHtml(tenantNav.tenantName || tenantNav.tenantID)}</span>`);
      } else {
        parts.push(`<button type="button" data-crumb="domains">${escapeHtml(tenantNav.tenantName || tenantNav.tenantID)}</button>`);
        parts.push(`<span class="crumb-sep">/</span>`);
        parts.push(`<span class="crumb-current">${escapeHtml(tenantNav.domainName || tenantNav.domainID)}</span>`);
      }
    }
    crumb.innerHTML = parts.join(" ");
    crumb.querySelectorAll("[data-crumb]").forEach((btn) => {
      btn.addEventListener("click", () => {
        if (btn.dataset.crumb === "tenants") {
          tenantNav.tenantID = "";
          tenantNav.tenantName = "";
          tenantNav.domainID = "";
          tenantNav.domainName = "";
          refreshTenantNav();
        } else if (btn.dataset.crumb === "domains") {
          tenantNav.domainID = "";
          tenantNav.domainName = "";
          refreshTenantDomains();
        }
      });
    });
  }
}

async function refreshTenantNav() {
  setTenantLevel("tenants");
  const list = $("admin-tenant-list");
  const meta = $("tenant-meta");
  try {
    const data = await api("/api/v1/admin/tenants");
    tenantNav.global = !!data.scope?.global;
    $("form-create-tenant")?.classList.toggle("hidden", !tenantNav.global);
    const groups = await Promise.all((data.tenants || []).map(async tenant => ({tenant, domains:(await api('/api/v1/admin/domains?tenant_id='+encodeURIComponent(tenant.id))).domains||[]})));
    const rows = groups.flatMap(({tenant,domains}) => (domains.length?domains:[null]).map(domain=>({tenant,domain})));
    if (!list) return;
    if(meta)meta.textContent=mailImageText('Организации и домены · выберите строку для управления пользователями','Organizations and domains · select a row to manage users');
    list.innerHTML=`<div class="directory-table-wrap"><table class="directory-table"><thead><tr><th>${escapeHtml(mailImageText('Организация / тенант','Organization / tenant'))}</th><th>${escapeHtml(mailImageText('Домен','Domain'))}</th><th>${escapeHtml(t('users_title'))}</th><th>${escapeHtml(mailImageText('Действия','Actions'))}</th></tr></thead><tbody>${rows.map(({tenant,domain},i)=>`<tr data-directory-row="${i}" tabindex="0"><td>${escapeHtml(tenant.name)}</td><td>${escapeHtml(domain?.name||'—')}</td><td><span class="badge">${Number(domain?.user_count||0)}</span></td><td><div class="user-action-icons"><button type="button" class="btn-secondary user-action-icon" data-directory-settings="${i}" title="${escapeHtml(mailImageText('Настройки доменов','Domain settings'))}" aria-label="${escapeHtml(mailImageText('Настройки доменов','Domain settings'))}">${designIcon('settings')}</button>${tenantNav.global?`<button type="button" class="btn-secondary user-action-icon" data-directory-delete="${i}" ${domain?.user_count>0?'disabled':''} title="${escapeHtml(domain?.user_count>0?mailImageText('Сначала удалите пользователей домена','Remove domain users first'):mailImageText('Удалить','Delete'))}" aria-label="${escapeHtml(mailImageText('Удалить','Delete'))}">${designIcon('delete')}</button>`:''}</div></td></tr>`).join('')||`<tr><td colspan="4">${escapeHtml(t('tenants_empty'))}</td></tr>`}</tbody></table></div>`;
    const filterRows=()=>{
      const query=String($('directory-search')?.value||'').trim().toLocaleLowerCase();let visible=0;
      list.querySelectorAll('[data-directory-row]').forEach(row=>{const {tenant,domain}=rows[row.dataset.directoryRow];row.hidden=!directoryMatches(tenant.name,domain?.name,query);if(!row.hidden)visible++});
      if($('directory-count'))$('directory-count').textContent=visible+' / '+rows.length;
      if($('directory-empty')){$('directory-empty').hidden=visible>0;$('directory-empty').textContent=mailImageText('Ничего не найдено','No matches')}
    };
    if($('directory-search')){$('directory-search').oninput=filterRows;$('directory-search').placeholder=mailImageText('Поиск организации или домена…','Search organization or domain…')}
    filterRows();
    const select = i => {const {tenant,domain}=rows[i];tenantNav.tenantID=tenant.id;tenantNav.tenantName=tenant.name;tenantNav.domainID=domain?.id||'';tenantNav.domainName=domain?.name||'';return domain?refreshAdminUsers():refreshTenantDomains()};
    list.querySelectorAll('[data-directory-row]').forEach(row=>{row.onclick=e=>{if(!e.target.closest('button,input,select,a'))select(row.dataset.directoryRow)};row.onkeydown=e=>{if(e.target===row&&(e.key==='Enter'||e.key===' ')){e.preventDefault();select(row.dataset.directoryRow)}}});
    list.querySelectorAll('[data-directory-settings]').forEach(button=>button.onclick=()=>{const {tenant}=rows[button.dataset.directorySettings];tenantNav.tenantID=tenant.id;tenantNav.tenantName=tenant.name;refreshTenantDomains()});
    list.querySelectorAll('[data-directory-delete]').forEach(button=>button.onclick=async()=>{const {tenant,domain}=rows[button.dataset.directoryDelete];const name=domain?.name||tenant.name;if(!await askConfirm(mailImageText('Удалить ','Delete ')+name+'?',{danger:true}))return;button.disabled=true;try{await api('/api/v1/admin/'+(domain?'domains/'+encodeURIComponent(domain.id):'tenants/'+encodeURIComponent(tenant.id)),{method:'DELETE'});await refreshTenantNav()}catch(err){setMsg($('admin-msg'),err.message,'err');button.disabled=false}});
  } catch(err) {if(meta)meta.textContent=err.message;if(list)list.innerHTML='';}
}

async function refreshTenantDomains() {
  setTenantLevel("domains");
  const list = $("admin-domain-list");
  const meta = $("tenant-meta");
  if (meta) meta.textContent = tenantNav.tenantName;
  try {
    const data = await api("/api/v1/admin/domains?tenant_id=" + encodeURIComponent(tenantNav.tenantID));
    const items = data.domains || [];
    if (!list) return;
    list.innerHTML = items.map((d) => `
      <li>
        <span>
          <strong>${escapeHtml(d.name)}</strong><br/>
          <span class="meta">${d.user_count || 0} ${escapeHtml(t("users_title").toLowerCase())}</span>
        </span>
        <span class="actions">
          <label class="mig-policy-label" title="${escapeHtml(t("mig_policy_hint"))}">
            <span>${escapeHtml(t("mig_policy"))}</span>
            <select class="field-input" data-dom-mig="${escapeHtml(d.id)}" style="max-width:9rem">
              <option value="inherit" ${d.migration_enabled === "inherit" || !d.migration_enabled ? "selected" : ""}>${escapeHtml(t("mig_inherit"))}</option>
              <option value="on" ${d.migration_enabled === "on" ? "selected" : ""}>${escapeHtml(t("mig_on"))}</option>
              <option value="off" ${d.migration_enabled === "off" ? "selected" : ""}>${escapeHtml(t("mig_off"))}</option>
            </select>
          </label>
          <label class="field-check" title="${escapeHtml(mailImageText('Общий адресный справочник пользователей этого домена','Global address list for users in this domain'))}"><input type="checkbox" data-domain-gal="${escapeHtml(d.id)}" ${d.gal_enabled?'checked':''}> GAL</label>
          <label class="field-check" title="${escapeHtml(mailImageText('Коллеги этого домена в XMPP и веб-чате. В XMPP обновится при переподключении.','Domain colleagues in XMPP and web chat. Reconnect XMPP to refresh.'))}"><input type="checkbox" data-domain-xmpp-gal="${escapeHtml(d.id)}" ${d.xmpp_gal_enabled?'checked':''}> ${escapeHtml(mailImageText('Общий список контактов XMPP','XMPP shared contacts'))}</label>
          <button type="button" class="btn-secondary" data-domain-branding="${escapeHtml(d.id)}">${escapeHtml(t("branding_title"))}</button>
          <button type="button" class="btn-secondary" data-domain-aliases="${escapeHtml(d.id)}">${escapeHtml(mailImageText('Алиасы','Aliases'))}</button>
          <button type="button" class="btn-spray" data-open-domain="${escapeHtml(d.id)}" data-name="${escapeHtml(d.name)}">${escapeHtml(t("domains_open"))}</button>
          <button type="button" class="btn-secondary" data-del-domain="${escapeHtml(d.name)}" ${d.user_count > 0 ? "disabled" : ""}>${escapeHtml(t("domains_remove"))}</button>
        </span>
      </li>`).join("") || `<li><span class="meta">${escapeHtml(t("domains_empty"))}</span></li>`;
    $('tenant-branding-button')?.classList.toggle('hidden', !state.me?.is_global_admin && state.me?.admin_scope !== 'tenant');
    list.querySelectorAll('[data-domain-branding]').forEach(button=>button.onclick=()=>openAdminBranding('domains',items.find(d=>d.id===button.dataset.domainBranding)));
    list.querySelectorAll('[data-domain-aliases]').forEach(button=>button.onclick=()=>openAdminAliases('domain',items.find(d=>d.id===button.dataset.domainAliases)));
    list.querySelectorAll("[data-open-domain]").forEach((btn) => {
      btn.addEventListener("click", () => {
        tenantNav.domainID = btn.dataset.openDomain;
        tenantNav.domainName = btn.dataset.name || "";
        refreshAdminUsers();
      });
    });
    list.querySelectorAll("[data-del-domain]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        if (!await askConfirm(t("domains_remove") + " " + btn.dataset.delDomain + "?", { danger: true })) return;
        try {
          await api("/api/v1/admin/domains/" + encodeURIComponent(btn.dataset.delDomain), { method: "DELETE" });
          setMsg($("admin-msg"), "OK", "ok");
          refreshTenantDomains();
        } catch (err) {
          setMsg($("admin-msg"), err.message, "err");
        }
      });
    });
    list.querySelectorAll('[data-domain-xmpp-gal]').forEach(input=>input.addEventListener('change',async()=>{const value=input.checked;input.disabled=true;try{await api('/api/v1/admin/domains/'+encodeURIComponent(input.dataset.domainXmppGal),{method:'PATCH',body:JSON.stringify({xmpp_gal_enabled:value})});}catch(error){input.checked=!value;setMsg($('admin-domains-msg'),error.message,'err')}finally{input.disabled=false}}));
    list.querySelectorAll('[data-domain-gal]').forEach(input=>input.addEventListener('change',async()=>{const value=input.checked;input.disabled=true;try{await api('/api/v1/admin/domains/'+encodeURIComponent(input.dataset.domainGal),{method:'PATCH',body:JSON.stringify({gal_enabled:value})});composeContactsCache=null;}catch(error){input.checked=!value;setMsg($('admin-domains-msg'),error.message,'err')}finally{input.disabled=false}}));
    list.querySelectorAll("[data-dom-mig]").forEach((sel) => {
      sel.addEventListener("change", async () => {
        try {
          await api("/api/v1/admin/domains/" + encodeURIComponent(sel.dataset.domMig), {
            method: "PATCH",
            body: JSON.stringify({ migration_enabled: sel.value }),
          });
          setMsg($("admin-msg"), "OK", "ok");
        } catch (err) {
          setMsg($("admin-msg"), err.message, "err");
        }
      });
    });
  } catch (err) {
    if (meta) meta.textContent = err.message;
    if (list) list.innerHTML = "";
  }
}

$("form-create-tenant")?.addEventListener("submit", async (e) => {
  e.preventDefault();
  setMsg($("admin-msg"), "…");
  try {
    await api("/api/v1/admin/tenants", {
      method: "POST",
      body: JSON.stringify({ name: $("nt-name").value.trim() }),
    });
    setMsg($("admin-msg"), "OK", "ok");
    $("form-create-tenant").reset();
    refreshTenantNav();
  } catch (err) {
    setMsg($("admin-msg"), err.message, "err");
  }
});

$("form-create-domain")?.addEventListener("submit", async (e) => {
  e.preventDefault();
  setMsg($("admin-msg"), "…");
  try {
    await api("/api/v1/admin/domains", {
      method: "POST",
      body: JSON.stringify({
        name: $("nd-name").value.trim(),
        tenant_id: tenantNav.tenantID,
      }),
    });
    setMsg($("admin-msg"), "OK", "ok");
    $("form-create-domain").reset();
    refreshTenantDomains();
  } catch (err) {
    setMsg($("admin-msg"), err.message, "err");
  }
});

$("form-create-resource")?.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (!tenantNav.domainID) {
    setMsg($("admin-msg"), "domain required", "err");
    return;
  }
  setMsg($("admin-msg"), "…");
  try {
    await api("/api/v1/admin/resources", {
      method: "POST",
      body: JSON.stringify({
        domain_id: tenantNav.domainID,
        local_part: $("nr-local").value.trim(),
        display_name: $("nr-name").value.trim(),
        kind: $("nr-kind").value,
        capacity: Number($("nr-capacity").value || 0),
        description: $("nr-desc").value.trim(),
        auto_accept: !!$("nr-auto")?.checked,
      }),
    });
    setMsg($("admin-msg"), "OK", "ok");
    $("form-create-resource").reset();
    if ($("nr-auto")) $("nr-auto").checked = true;
    await refreshAdminUsers();
  } catch (err) {
    setMsg($("admin-msg"), err.message, "err");
  }
});

let adminUserRequest = 0;
let adminSearchTimer;
let adminUserPage = 1;
let adminUserScope = "";
const adminUserPageSize = $("admin-user-page-size");
const adminUserPrev = $("admin-user-page-prev");
const adminUserNext = $("admin-user-page-next");
const storedAdminUserSize = localStorage.getItem("tayga.admin-user-page-size");
if ([...adminUserPageSize.options].some(option => option.value === storedAdminUserSize)) {
  adminUserPageSize.value = storedAdminUserSize;
}

function refreshAdminUserPage(page) {
  clearTimeout(adminSearchTimer);
  adminUserPage = page;
  refreshAdminUsers();
}

adminUserPrev.addEventListener("click", () => refreshAdminUserPage(adminUserPage - 1));
adminUserNext.addEventListener("click", () => refreshAdminUserPage(adminUserPage + 1));
adminUserPageSize.addEventListener("change", () => {
  localStorage.setItem("tayga.admin-user-page-size", adminUserPageSize.value);
  refreshAdminUserPage(1);
});
$("admin-user-search").addEventListener("input", () => {
  clearTimeout(adminSearchTimer);
  ++adminUserRequest;
  adminUserPrev.disabled = adminUserNext.disabled = true;
  adminUserPage = 1;
  adminSearchTimer = setTimeout(() => {
    if (tenantNav.level === "users" && !$("app-tenants").classList.contains("hidden")) refreshAdminUsers();
  }, 200);
});

async function refreshAdminUsers() {
  const request = ++adminUserRequest;
  adminUserPrev.disabled = adminUserNext.disabled = true;
  setTenantLevel("users");
  const list = $("admin-user-list");
  const meta = $("tenant-meta");
  if (meta) meta.textContent = tenantNav.domainName + " · " + tenantNav.tenantName;
  if ($("nu-email") && tenantNav.domainName && !$("nu-email").value) {
    $("nu-email").placeholder = "user@" + tenantNav.domainName;
  }

  try {
    const search = $("admin-user-search")?.value.trim() || "";
    const scope = tenantNav.domainID
      ? {domain_id: tenantNav.domainID}
      : {tenant_id: tenantNav.tenantID};
    const scopeKey = JSON.stringify(scope);
    if (scopeKey !== adminUserScope) {
      adminUserScope = scopeKey;
      adminUserPage = 1;
    }
    const query = new URLSearchParams({
      ...scope, q: search, page: adminUserPage, page_size: adminUserPageSize.value, locale: lang,
    });
    const [data, cosData] = await Promise.all([
      api("/api/v1/admin/users?" + query),
      api("/api/v1/admin/service-classes").catch(() => ({service_classes: []})),
    ]);
    if (!list || request !== adminUserRequest || tenantNav.level !== "users") return;
    const users = data.users;
    const resources = data.resources;
    adminUserPage = data.page;
    adminUserPrev.disabled = data.page <= 1;
    adminUserNext.disabled = data.page >= data.pages;
    $("admin-user-page-status").textContent = t("users_page_status")
      .replace("{page}", data.page).replace("{pages}", data.pages);
    $("admin-user-search-status").textContent = t("users_search_total").replace("{count}", data.total);
    function accountIcon(icon, label) {
      const safeLabel=escapeHtml(label);
      return `<span class="ico" role="img" aria-label="${safeLabel}" title="${safeLabel}">${designIcon(icon)}</span>`;
    }
    const classes = cosData.service_classes || [];
    const cosOptions = (selected) => [
      `<option value="">${escapeHtml(t("cos_none"))}</option>`,
      ...classes.map((sc) =>
        `<option value="${escapeHtml(sc.id)}" ${sc.id === selected ? "selected" : ""}>${escapeHtml(sc.name || sc.id)}</option>`
      ),
    ].join("");
    list.innerHTML = users.map((u) => `<tr data-account-id="${escapeHtml(u.id)}"><td><span class="account-kind">${u.auth_source==="bot"?accountIcon("bot",mailImageText("Бот","Bot")):""}${escapeHtml(u.display_name||"—")}</span></td><td>${escapeHtml(u.email)}</td><td><span class="badge ${u.enabled?"":"account-disabled"}">${t(u.enabled?"users_active":"users_disabled")}</span><div class="meta">${escapeHtml((u.is_global_admin||u.roles?.includes("global_admin"))?mailImageText("Глобальный администратор","Global administrator"):u.roles?.includes("tenant_admin")?mailImageText("Администратор организации","Organization administrator"):u.roles?.includes("domain_admin")?mailImageText("Администратор домена","Domain administrator"):mailImageText("Пользователь","User"))}</div></td><td>${fmtBytes(u.used_bytes)} / ${u.quota_bytes>0?fmtBytes(u.quota_bytes):"∞"}</td><td>          <label class="mig-policy-label" title="${escapeHtml(t("cos_lede"))}">
            <span>${escapeHtml(t("cos_assign"))}</span>
            <select class="field-input" data-user-cos="${escapeHtml(u.id)}" style="max-width:9rem">
              ${cosOptions(u.service_class_id || "")}
            </select>
          </label>
</td><td>          <label class="mig-policy-label" title="${escapeHtml(t("mig_policy_hint"))}">
            <span>${escapeHtml(t("mig_policy"))}</span>
            <select class="field-input" data-user-mig="${escapeHtml(u.id)}" style="max-width:9rem">
              <option value="inherit" ${u.migration_enabled === "inherit" || !u.migration_enabled ? "selected" : ""}>${escapeHtml(t("mig_inherit"))}</option>
              <option value="on" ${u.migration_enabled === "on" ? "selected" : ""}>${escapeHtml(t("mig_on"))}</option>
              <option value="off" ${u.migration_enabled === "off" ? "selected" : ""}>${escapeHtml(t("mig_off"))}</option>
            </select>
          </label>
</td><td><div class="user-action-icons">
 ${[['quota','download',t('users_quota_action')],['toggle','disconnect',t(u.enabled?'users_disable':'users_enable')],['pass','key',t('users_reset_pw')],...(canManageUserClientCertificates(u)?[['user-client-certificates','lock',mailImageText('Клиентские сертификаты','Client certificates')]]:[]),...(state.me?.is_global_admin?[['user-role','shield',mailImageText('Роль и права пользователя','User role and permissions')]]:[]),['mailbox-aliases','reply',mailImageText('Алиасы ящика','Mailbox aliases')],...((state.me?.is_global_admin||state.me?.admin_scope==='tenant')&&u.auth_source!=='bot'?[['user-sip','phone',mailImageText('Добавочный SIP','SIP extension')]]:[]),...(u.auth_source!=='bot'?[['user-flowsync','refresh',mailImageText('Диагностика FlowSync','FlowSync diagnostics')]]:[]),['mail-access','reply',mailImageText('Доступ к ящику','Mailbox access')],...((u.id!==state.me?.id&&!u.is_global_admin)?[['delete-user','delete',mailImageText('Удалить пользователя','Delete user')]]:[])].map(([action,icon,label])=>`<button type="button" class="btn-secondary user-action-icon" data-${action}="${escapeHtml(u.id)}" data-enabled="${u.enabled?'1':'0'}" title="${escapeHtml(label)}" aria-label="${escapeHtml(label)}">${designIcon(icon)}</button>`).join('')}
 </div></td></tr>`).join("");
    list.insertAdjacentHTML("beforeend",resources.map(resource=>`
      <tr data-account-id="resource-${escapeHtml(resource.id)}">
        <td><span class="account-kind">${accountIcon(resource.kind==="room"?"calendar":"files",mailImageText("Ресурс календаря","Calendar resource"))}${escapeHtml(resource.display_name || resource.local_part)}</span></td>
        <td>${escapeHtml(resource.email)}</td>
        <td><span class="badge">${escapeHtml(t("resources_kind_"+resource.kind))}</span></td><td>—</td><td></td><td></td>
        <td><div class="user-action-icons"><button type="button" class="btn-secondary" data-res-del="${escapeHtml(resource.id)}" aria-label="${escapeHtml(t("resources_delete"))}">${designIcon("delete")}</button></div></td>
      </tr>`).join(""));
    if (!list.children.length) list.innerHTML = `<tr><td colspan="7" class="meta">${t("users_empty")}</td></tr>`;
    const rowsByID = new Map(Array.from(list.rows).map(row => [row.dataset.accountId, row]));
    for (const id of data.order) list.append(rowsByID.get(id));
    list.querySelectorAll("[data-res-del]").forEach(button => {
      button.onclick = async () => {
        if (!await askConfirm(t("resources_delete")+"?", {danger:true})) return;
        try {
          await api("/api/v1/admin/resources/" + encodeURIComponent(button.dataset.resDel), {method:"DELETE"});
          await refreshAdminUsers();
        } catch (err) { setMsg($("admin-msg"), err.message, "err"); }
      };
    });
    list.querySelectorAll('[data-mailbox-aliases]').forEach(button=>button.onclick=()=>openAdminAliases('mailbox',users.find(u=>u.id===button.dataset.mailboxAliases)));
    list.querySelectorAll('[data-delete-user]').forEach(button=>button.onclick=async()=>{const user=users.find(u=>u.id===button.dataset.deleteUser);if(!await askConfirm(mailImageText('Удалить пользователя и его данные: ','Delete user and their data: ')+user.email+'?',{danger:true}))return;button.disabled=true;try{await api('/api/v1/admin/users/'+encodeURIComponent(user.id),{method:'DELETE'});await refreshAdminUsers()}catch(err){setMsg($('admin-msg'),err.message,'err');button.disabled=false}});
    list.querySelectorAll("[data-mail-access]").forEach(button=>button.onclick=()=>openMailboxAccess(button.dataset.mailAccess));list.querySelectorAll("[data-user-role]").forEach(button=>button.onclick=()=>openUserRole(users.find(u=>u.id===button.dataset.userRole)));
    list.querySelectorAll("[data-user-sip]").forEach(button => {
      button.onclick = () => openSIPExtension(users.find(user => user.id === button.dataset.userSip));
    });
    list.querySelectorAll("[data-user-flowsync]").forEach(button => {
      button.onclick = () => openFlowSyncDiagnostics(users.find(user => user.id === button.dataset.userFlowsync));
    });
    list.querySelectorAll("[data-user-client-certificates]").forEach(button => {
      button.onclick = () => openUserClientCertificates(users.find(user => user.id === button.dataset.userClientCertificates));
    });
    list.querySelectorAll("[data-user-mig]").forEach((sel) => {
      sel.addEventListener("change", async () => {
        try {
          await api("/api/v1/admin/users/" + encodeURIComponent(sel.dataset.userMig), {
            method: "PATCH",
            body: JSON.stringify({ migration_enabled: sel.value }),
          });
          setMsg($("admin-msg"), "OK", "ok");
        } catch (err) {
          setMsg($("admin-msg"), err.message, "err");
        }
      });
    });
    list.querySelectorAll("[data-user-cos]").forEach((sel) => {
      sel.addEventListener("change", async () => {
        try {
          await api("/api/v1/admin/users/" + encodeURIComponent(sel.dataset.userCos), {
            method: "PATCH",
            body: JSON.stringify({ service_class_id: sel.value }),
          });
          setMsg($("admin-msg"), "OK", "ok");
        } catch (err) {
          setMsg($("admin-msg"), err.message, "err");
        }
      });
    });
    list.querySelectorAll("[data-quota]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const raw = await askPrompt(t("users_quota"), { value: "0", body: "0 = ∞" });
        if (raw == null) return;
        const quota_bytes = Number(raw);
        if (Number.isNaN(quota_bytes) || quota_bytes < 0) {
          setMsg($("admin-msg"), "invalid quota", "err");
          return;
        }
        try {
          await api("/api/v1/admin/users/" + encodeURIComponent(btn.dataset.quota) + "/quota", {
            method: "PUT",
            body: JSON.stringify({ quota_bytes }),
          });
          setMsg($("admin-msg"), "OK", "ok");
          refreshAdminUsers();
          loadMe();
        } catch (err) {
          setMsg($("admin-msg"), err.message, "err");
        }
      });
    });
    list.querySelectorAll("[data-toggle]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const enabled = btn.dataset.enabled !== "1";
        try {
          await api("/api/v1/admin/users/" + encodeURIComponent(btn.dataset.toggle), {
            method: "PATCH",
            body: JSON.stringify({ enabled }),
          });
          setMsg($("admin-msg"), "OK", "ok");
          refreshAdminUsers();
        } catch (err) {
          setMsg($("admin-msg"), err.message, "err");
        }
      });
    });
    list.querySelectorAll("[data-pass]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const password = await askPrompt(t("password"), { password: true, body: "min 8 characters" });
        if (password == null) return;
        if (password.length < 8) {
          setMsg($("admin-msg"), "password too short", "err");
          return;
        }
        try {
          await api("/api/v1/admin/users/" + encodeURIComponent(btn.dataset.pass) + "/password", {
            method: "PUT",
            body: JSON.stringify({ password }),
          });
          setMsg($("admin-msg"), "OK", "ok");
        } catch (err) {
          setMsg($("admin-msg"), err.message, "err");
        }
      });
    });
  } catch (err) {
    if (request !== adminUserRequest || tenantNav.level !== "users") return;
    setMsg($("admin-msg"), err.message, "err");
    $("admin-user-page-status").textContent = "";
    $("admin-user-search-status").textContent = "";
    if (list) list.innerHTML = "";
  }
}

function renderTLSStatus(info) {
  if (!info || !info.configured) {
    $("tls-status").textContent = lang === "en"
      ? "No active certificate. Issue, upload, or obtain via Let’s Encrypt below."
      : "Нет активного сертификата. Выпустите, загрузите PEM или получите через Let’s Encrypt.";
    return;
  }
  const sans = [].concat(info.dns_names || [], info.ip_sans || []).join(", ") || "—";
  $("tls-status").innerHTML =
    "<strong>" + escapeHtml(info.subject || "") + "</strong><br/>" +
    "<span class=\"meta\">" + escapeHtml(info.not_before || "") + " → " + escapeHtml(info.not_after || "") +
    (info.expires_in_hours != null ? " · " + info.expires_in_hours + "h" : "") + "</span><br/>" +
    "<span class=\"meta\">SANs: " + escapeHtml(sans) + "</span><br/>" +
    "<span class=\"meta\">SHA-256: " + escapeHtml(info.fingerprint_sha256 || "") + "</span>";
}

function sourceLabel(src) {
  if (src === "self_signed") return t("ca_self_signed");
  if (src === "acme") return t("ca_acme");
  if (src === "uploaded") return t("ca_upload");
  return src || "—";
}

function renderCertList(certs) {
  const list = $("ca-cert-list");
  if (!list) return;
  if (!certs || !certs.length) {
    list.innerHTML = `<li class="meta">${t("ca_empty")}</li>`;
    return;
  }
  list.innerHTML = certs.map((c) => `
    <li class="ca-cert-item${c.active ? " is-active" : ""}">
      <div>
        <strong>${escapeHtml(c.name || c.id)}</strong>
        ${c.active ? `<span class="badge">${t("ca_active")}</span>` : ""}
        <div class="meta">${escapeHtml(sourceLabel(c.source))} · ${escapeHtml((c.domains || []).join(", ") || "—")}</div>
        <div class="meta">${escapeHtml(formatCertificateDate(c.not_before))} → ${escapeHtml(formatCertificateDate(c.not_after))}</div>
      </div>
      <div class="actions">
        ${c.active ? "" : `<button type="button" class="btn-secondary btn-sm" data-ca-act="${escapeHtml(c.id)}">${t("ca_activate")}</button>`}
        ${c.source === "acme" ? `<button type="button" class="btn-secondary btn-sm" data-ca-renew="${escapeHtml(c.id)}">${t("ca_renew")}</button>` : ""}
        ${c.active ? "" : `<button type="button" class="btn-secondary btn-sm" data-ca-del="${escapeHtml(c.id)}">${t("ca_delete")}</button>`}
      </div>
    </li>`).join("");
  list.querySelectorAll("[data-ca-act]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      try {
        await api("/api/v1/admin/certs/" + encodeURIComponent(btn.dataset.caAct) + "/activate", { method: "POST" });
        setMsg($("tls-msg"), t("ca_activate") + " OK", "ok");
        refreshTLS();
      } catch (err) { setMsg($("tls-msg"), err.message, "err"); }
    });
  });
  list.querySelectorAll("[data-ca-renew]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      setMsg($("tls-msg"), "…");
      try {
        await api("/api/v1/admin/certs/" + encodeURIComponent(btn.dataset.caRenew) + "/renew", { method: "POST" });
        setMsg($("tls-msg"), t("ca_renew") + " OK", "ok");
        refreshTLS();
      } catch (err) { setMsg($("tls-msg"), err.message, "err"); }
    });
  });
  list.querySelectorAll("[data-ca-del]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      if (!await askConfirm(t("ca_delete") + "?", { danger: true })) return;
      try {
        await api("/api/v1/admin/certs/" + encodeURIComponent(btn.dataset.caDel), { method: "DELETE" });
        refreshTLS();
      } catch (err) { setMsg($("tls-msg"), err.message, "err"); }
    });
  });
}

async function refreshTLS() {
  try {
    const data = await api("/api/v1/admin/certs");
    renderTLSStatus(data.active);
    renderCertList(data.certificates || []);
    $("ca-sip-host").textContent = data.sip?.host || t("ca_sip_unconfigured");
    $("btn-ca-sip").disabled = !data.sip?.host;
    const sip = data.sip?.certificate;
    $("ca-sip-current").classList.toggle("hidden", !sip);
    $("ca-sip-status").textContent = sip ? ["SIP", data.sip.host, formatCertificateDate(sip.not_after)].join(" · ") : "";
    const hosts = [].concat((data.active && data.active.dns_names) || []);
    if ($("ca-ss-hosts") && !$("ca-ss-hosts").value && hosts.length) {
      $("ca-ss-hosts").value = hosts.join(", ");
    }
    if ($("ca-acme-domains") && !$("ca-acme-domains").value && hosts.length) {
      $("ca-acme-domains").value = hosts.filter((h) => !/^\d|localhost|:/.test(h)).join(", ");
    }
  } catch (err) {
    try {
      const info = await api("/api/v1/admin/tls");
      renderTLSStatus(info);
      renderCertList([]);
    } catch (e2) {
    $("tls-status").textContent = err.message;
    setMsg($("tls-msg"), err.message, "err");
    }
  }
}

$("btn-tls-refresh")?.addEventListener("click", () => refreshTLS());
$("btn-ca-ss")?.addEventListener("click", async () => {
  const hosts = ($("ca-ss-hosts")?.value || "").split(",").map((s) => s.trim()).filter(Boolean);
  setMsg($("ca-msg-ss"), "…");
  const submit=$("btn-ca-ss"); if(submit.disabled)return; submit.disabled=true;
  try {
    await api("/api/v1/admin/certs/self-signed", {
      method: "POST",
      body: JSON.stringify({
        name: $("ca-ss-name")?.value || "",
        hosts,
        days: parseInt($("ca-ss-days")?.value || "365", 10) || 365,
        activate: !!$("ca-ss-activate")?.checked,
      }),
    });
    setMsg($("ca-msg-ss"), "OK", "ok");
    $("ca-dialog-ss").close();
    refreshTLS();
  } catch (err) { setMsg($("ca-msg-ss"), err.message, "err"); } finally {submit.disabled=false;}
});
$("btn-ca-upload")?.addEventListener("click", async () => {
  setMsg($("ca-msg-upload"), "…");
  const submit=$("btn-ca-upload"); if(submit.disabled)return; submit.disabled=true;
  try {
    await api("/api/v1/admin/certs/upload", {
      method: "POST",
      body: JSON.stringify({
        name: $("ca-up-name")?.value || "",
        certificate: $("tls-cert")?.value || "",
        private_key: $("tls-key")?.value || "",
        activate: !!$("ca-up-activate")?.checked,
      }),
    });
    if ($("tls-key")) $("tls-key").value = "";
    setMsg($("ca-msg-upload"), "OK", "ok");
    $("ca-dialog-upload").close();
    refreshTLS();
  } catch (err) { setMsg($("ca-msg-upload"), err.message, "err"); } finally {submit.disabled=false;}
});
$("btn-ca-acme")?.addEventListener("click", async () => {
  const domains = ($("ca-acme-domains")?.value || "").split(",").map((s) => s.trim()).filter(Boolean);
  setMsg($("ca-msg-acme"), "ACME…");
  const submit=$("btn-ca-acme"); if(submit.disabled)return; submit.disabled=true;
  try {
    await api("/api/v1/admin/certs/acme", {
      method: "POST",
      body: JSON.stringify({
        name: $("ca-acme-name")?.value || "",
        domains,
        email: $("ca-acme-email")?.value || "",
        staging: !!$("ca-acme-staging")?.checked,
        activate: !!$("ca-acme-activate")?.checked,
      }),
    });
    setMsg($("ca-msg-acme"), "OK", "ok");
    $("ca-dialog-acme").close();
    refreshTLS();
  } catch (err) { setMsg($("ca-msg-acme"), err.message, "err"); } finally {submit.disabled=false;}
});

const xmppState = { status: null, bots: [], users: [] };

function renderXMPPStatus(st) {
  const el = $("xmpp-status");
  if (!el) return;
  if (!st) {
    el.textContent = "—";
    return;
  }
  el.innerHTML = `<p><strong>${escapeHtml(st.enabled?t("xmpp_enabled"):t("xmpp_disabled"))}</strong></p><dl class="xmpp-status-grid"><dt>C2S</dt><dd>${escapeHtml(st.listen||"—")}</dd><dt>TLS</dt><dd>${escapeHtml(st.listen_tls||"—")}</dd><dt>${t("xmpp_components")}</dt><dd>${escapeHtml(st.component_listen||"—")}</dd><dt>${t("xmpp_webchat")}</dt><dd>${st.web_chat?"OK":"—"}</dd><dt>JID</dt><dd>${escapeHtml(st.hostname||"—")}</dd><dt>XEP-0357</dt><dd>${escapeHtml((st.push_services||[]).join(", ")||mailImageText("Push-шлюз не настроен","Push gateway not configured"))}</dd><dt>${mailImageText("Регистрации / в очереди","Registrations / queued")}</dt><dd>${Number(st.push_registrations)||0} / ${Number(st.push_queued)||0}</dd></dl>`;
}

function renderXMPPComponents(list) {
  const ul = $("xmpp-component-list");
  if (!ul) return;
  if (!list || !list.length) {
    ul.innerHTML = `<li class="meta">${t("xmpp_no_components")}</li>`;
    return;
  }
  ul.innerHTML = list.map((d) => `<li><code>${escapeHtml(d)}</code></li>`).join("");
}

function renderXMPPBots(bots) {
  const ul = $("xmpp-bot-list");
  if (!ul) return;
  if (!bots || !bots.length) {
    ul.innerHTML = `<li class="meta">${t("xmpp_no_bots")}</li>`;
    return;
  }
  ul.innerHTML = bots.map((b) => `
    <li class="ca-cert-item">
      <div>
        <strong>${escapeHtml(b.name || b.id)}</strong>
        <div class="meta">${escapeHtml(b.email || b.user_id || "")} · ${escapeHtml(b.token_prefix || "")}…</div>
        ${b.webhook_url ? `<div class="meta">${escapeHtml(b.webhook_url)}</div>` : ""}
      </div>
      <div class="actions">
        <button type="button" class="btn-secondary btn-sm" data-xmpp-bot-del="${escapeHtml(b.id)}">${t("ca_delete")}</button>
      </div>
    </li>`).join("");
  ul.querySelectorAll("[data-xmpp-bot-del]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      if (!await askConfirm(t("ca_delete") + "?", { danger: true })) return;
      try {
        await api("/api/v1/admin/bots/" + encodeURIComponent(btn.dataset.xmppBotDel), { method: "DELETE" });
        refreshXMPP();
      } catch (err) { setMsg($("xmpp-msg"), err.message, "err"); }
    });
  });
}

async function fillXMPPUsers() {
  const sel = $("xmpp-bot-user");
  if (!sel) return;
  try {
    const data = await api("/api/v1/admin/users");
    const users = data.users || data || [];
    xmppState.users = Array.isArray(users) ? users : [];
    const cur = sel.value;
    sel.innerHTML = "";
    xmppState.users.forEach((u) => {
      const opt = document.createElement("option");
      opt.value = u.id;
      opt.textContent = u.email || u.id;
      sel.appendChild(opt);
    });
    if (cur) sel.value = cur;
  } catch (_) {
    sel.innerHTML = "";
  }
}

async function refreshXMPP() {
  setMsg($("xmpp-msg"), "");
  try {
    const data = await api("/api/v1/admin/bots");
    xmppState.status = data.status || null;
    xmppState.bots = data.bots || [];
    renderXMPPStatus(data.status);
    renderXMPPComponents(data.components || (data.status && data.status.components) || []);
    renderXMPPBots(xmppState.bots);
    await fillXMPPUsers();

  } catch (err) {
    if ($("xmpp-status")) $("xmpp-status").textContent = err.message;
    setMsg($("xmpp-msg"), err.message, "err");
  }
}

$("btn-xmpp-refresh")?.addEventListener("click", () => refreshXMPP());
document.querySelectorAll("[data-xmpp-config]").forEach(btn=>btn.addEventListener("click",async()=>{
 try {settingsState.all=await api("/api/v1/admin/settings");await openAdminConfig("xmpp");}
 catch(err){setMsg($("xmpp-msg"),err.message,"err");}
}));
const xmppBotDialog=$("xmpp-bot-dialog");
let xmppBotBusy=false;
$("btn-xmpp-bot-open")?.addEventListener("click",async()=>{await fillXMPPUsers();xmppBotDialog.showModal();$("xmpp-bot-name").focus();});
$("xmpp-bot-close")?.addEventListener("click",()=>{if(!xmppBotBusy)xmppBotDialog.close();});
xmppBotDialog?.addEventListener("cancel",event=>{if(xmppBotBusy)event.preventDefault();});
xmppBotDialog?.addEventListener("close",()=>{
 $("xmpp-bot-form").classList.remove("hidden");$("xmpp-bot-result").classList.add("hidden");
 $("xmpp-bot-token").textContent="";$("xmpp-bot-token").dataset.token="";
 $("xmpp-bot-name").value="";$("xmpp-bot-webhook").value="";setMsg($("xmpp-bot-dialog-msg"),"");
});
$("xmpp-bot-copy")?.addEventListener("click",async()=>{
 try {await navigator.clipboard.writeText($("xmpp-bot-token").dataset.token);setMsg($("xmpp-bot-dialog-msg"),t("xmpp_token_copied"),"ok");}
 catch {setMsg($("xmpp-bot-dialog-msg"),t("xmpp_copy_manual"),"err");}
});
$("xmpp-bot-form")?.addEventListener("submit",async event=>{
 event.preventDefault();if(xmppBotBusy || !event.target.reportValidity())return;
 xmppBotBusy=true;$("btn-xmpp-bot-create").disabled=true;$("xmpp-bot-close").disabled=true;
 setMsg($("xmpp-bot-dialog-msg"),"…");
 try {
   const info=await api("/api/v1/admin/bots",{method:"POST",body:JSON.stringify({name:$("xmpp-bot-name").value.trim(),user_id:$("xmpp-bot-user").value,webhook_url:$("xmpp-bot-webhook").value.trim()})});
   await refreshXMPP();
   $("xmpp-bot-form").classList.add("hidden");$("xmpp-bot-result").classList.remove("hidden");
   $("xmpp-bot-token").textContent=info.token||"";$("xmpp-bot-token").dataset.token=info.token||"";
   setMsg($("xmpp-bot-dialog-msg"),"OK","ok");$("xmpp-bot-copy").focus();
 }catch(err){setMsg($("xmpp-bot-dialog-msg"),err.message,"err");}
 finally{xmppBotBusy=false;$("btn-xmpp-bot-create").disabled=false;$("xmpp-bot-close").disabled=false;}
});

let migrationPersonal = false;
let migrationTargetID = "";
let migrationTargets = [];
function migrationURL(path="") { return "/api/v1/migration"+path+(migrationTargetID ? "?target_user_id="+encodeURIComponent(migrationTargetID) : ""); }
const migrationPages = new Map();
function renderMigJobs(listEl, jobs) {
  if (!listEl) return;
  const key = (state.me?.id || "") + ":" + listEl.id;
  const pagination = migrationPages.get(key) || { page: 0, firstID: "" };
  const pageSize = 3;
  if (pagination.page > 0 && pagination.firstID) {
    const position = jobs.findIndex(job => job.id === pagination.firstID);
    if (position >= 0) pagination.page = Math.floor(position / pageSize);
  }
  pagination.page = Math.min(pagination.page, Math.max(0, Math.ceil(jobs.length / pageSize) - 1));
  const offset = pagination.page * pageSize;
  const visibleJobs = jobs.slice(offset, offset + pageSize);
  pagination.firstID = visibleJobs[0]?.id || "";
  migrationPages.set(key, pagination);
  let pager = $(listEl.id + "-pagination");
  if (!pager) {
    pager = document.createElement("nav");
    pager.id = listEl.id + "-pagination";
    pager.className = "mail-pagination";
    pager.setAttribute("aria-label", t("mig_history"));
    listEl.after(pager);
  }
  pager.replaceChildren();
  pager.classList.toggle("hidden", jobs.length <= pageSize);
  for (const [delta, label] of [[-1, t("mig_previous")], [1, t("mig_next")]]) {
    const button = document.createElement("button");
    button.type = "button"; button.className = "btn-secondary btn-sm";
    button.textContent = label;
    button.disabled = delta < 0 ? pagination.page === 0 : offset + pageSize >= jobs.length;
    button.addEventListener("click", () => {
      pagination.page += delta; pagination.firstID = "";
      renderMigJobs(listEl, jobs);
    });
    pager.append(button);
    if (delta < 0) {
      const range = document.createElement("span");
      range.className = "meta";
      range.textContent = `${offset + 1}–${offset + visibleJobs.length} / ${jobs.length}`;
      range.setAttribute("aria-live", "polite"); pager.append(range);
    }
  }
  if (!listEl) return;
  if (!jobs.length) {
    listEl.innerHTML = `<li class="meta">${t("mig_no_jobs")}</li>`;
    return;
  }
  listEl.innerHTML = visibleJobs.map((j) => `
    <li class="ca-cert-item">
      <div>
        <strong>${escapeHtml(j.kind)}</strong> · ${escapeHtml(j.status==="done"&&j.errors>0?mailImageText("Завершено с ошибками","Completed with errors"):t("mig_status_"+j.status))}
        ${j.user_email ? `<div class="meta">${escapeHtml(j.user_email)}</div>` : ""}
        <div class="meta">${j.copied || 0} ${t("mig_copied")} · ${j.skipped || 0} ${t("mig_skipped")} · ${j.errors || 0} ${t("mig_errors")}</div>
        ${j.last_error ? `<div class="meta">${escapeHtml(j.last_error)}</div>` : ""}
      </div>
      <div class="actions">
        ${["done","failed","cancelled"].includes(j.status)&&(!j.user_id||j.user_id===(migrationTargetID || state.me?.id))?`<button type="button" class="btn-secondary btn-sm" data-mig-retry="${escapeHtml(j.id)}">${mailImageText("Повторить","Retry")}</button>`:""}
        ${["pending","running","paused"].includes(j.status) && (!j.user_id || j.user_id === (migrationTargetID || state.me?.id))
          ? `<button type="button" class="btn-secondary btn-sm" data-mig-cancel="${escapeHtml(j.id)}">${t("mig_cancel")}</button>`
          : ""}
      </div>
    </li>`).join("");
  listEl.querySelectorAll("[data-mig-retry]").forEach(button=>button.onclick=async()=>{button.disabled=true;try{try{await api(migrationURL("/jobs/"+encodeURIComponent(button.dataset.migRetry)+"/retry"),{method:"POST",body:"{}"})}catch(error){if(!error.message.includes("source password required"))throw error;const password=await askPrompt(mailImageText("Пароль старого сервера (у старого задания он уже удалён)","Source password (older jobs no longer retain it)"),{password:true});if(!password)return;await api(migrationURL("/jobs/"+encodeURIComponent(button.dataset.migRetry)+"/retry"),{method:"POST",body:JSON.stringify({password})})}migrationPages.clear();await refreshMigration()}catch(error){setMsg($("mig-msg"),error.message,"err")}finally{button.disabled=false}});
  listEl.querySelectorAll("[data-mig-cancel]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      try {
        await api(migrationURL("/jobs/" + encodeURIComponent(btn.dataset.migCancel) + "/cancel"), { method: "POST" });
        refreshMigration();
      } catch (err) { setMsg($("mig-msg"), err.message, "err"); }
    });
  });
}

async function refreshMigration() {
  setMsg($("mig-msg"), "");
  const list = $("mig-job-list");
  const locked = $("mig-locked");
  const forms = $("mig-forms");
  const adminBox = $("mig-admin-jobs");
  if (!list) return;

  const me = state.me || {};
  const allowed = migrationTargetID ? !!migrationTargets.find(target=>target.id===migrationTargetID)?.allowed : !!me.features?.migration;
  locked?.classList.toggle("hidden", allowed);
  forms?.classList.toggle("hidden", !allowed);
  forms?.querySelectorAll("input,button").forEach((el) => {
    el.disabled = !allowed;
  });
  const canAdmin = !!me.is_admin && !migrationPersonal;
  $("btn-mig-enable-me")?.classList.toggle("hidden", allowed || !canAdmin || !me.id || !!migrationTargetID);
  $("btn-mig-enable-domain")?.classList.toggle("hidden", allowed || !canAdmin || !me.domain_id || !!migrationTargetID);
  $("btn-mig-goto-tenants")?.classList.toggle("hidden", !canAdmin);

  try {
    const data = await api(migrationURL());
    renderMigJobs(list, data.allowed ? (data.jobs || []) : []);
  } catch (err) {
    list.innerHTML = `<li class="meta">${escapeHtml(err.message)}</li>`;
  }

  if (canAdmin) {
    try {
      migrationTargets=(await api("/api/v1/admin/migration?targets=1")).targets||[];
      const select=$("migration-target");
      select.replaceChildren();
      for (const target of migrationTargets) { const option=document.createElement("option");option.value=target.id===me.id?"":target.id;option.textContent=target.email;select.append(option); }
      select.value=migrationTargetID;
    } catch(error) { setMsg($("mig-msg"),error.message,"err"); }
  }
  if (canAdmin && adminBox) {
    adminBox.classList.remove("hidden");
    try {
      const adm = await api("/api/v1/admin/migration");
      const otherJobs=(adm.jobs||[]).filter(job=>job.user_id!==state.me?.id);
      adminBox.classList.toggle("hidden",!otherJobs.length);
      renderMigJobs($("mig-admin-job-list"),otherJobs);
    } catch (err) {
      const al = $("mig-admin-job-list");
      if (al) al.innerHTML = `<li class="meta">${escapeHtml(err.message)}</li>`;
    }
  } else {
    adminBox?.classList.add("hidden");
  }
}

$("btn-mig-refresh")?.addEventListener("click", () => refreshMigration());
$("btn-mig-goto-tenants")?.addEventListener("click", () => showApp("tenants"));
$("btn-mig-enable-me")?.addEventListener("click", async () => {
  const id = state.me?.id;
  if (!id) return;
  try {
    await api("/api/v1/admin/users/" + encodeURIComponent(id), {
      method: "PATCH",
      body: JSON.stringify({ migration_enabled: "on" }),
    });
    await loadMe();
    setMsg($("mig-msg"), "OK", "ok");
    refreshMigration();
  } catch (err) { setMsg($("mig-msg"), err.message, "err"); }
});
$("btn-mig-enable-domain")?.addEventListener("click", async () => {
  const domainID = state.me?.domain_id;
  if (!domainID) return;
  try {
    await api("/api/v1/admin/domains/" + encodeURIComponent(domainID), {
      method: "PATCH",
      body: JSON.stringify({ migration_enabled: "on" }),
    });
    await loadMe();
    setMsg($("mig-msg"), "OK", "ok");
    refreshMigration();
  } catch (err) { setMsg($("mig-msg"), err.message, "err"); }
});
const migrationDialog = $("mig-dialog");
const migrationTargetRow=document.createElement("label");migrationTargetRow.id="migration-target-row";migrationTargetRow.className="hidden";
migrationTargetRow.textContent=mailImageText("Целевая учётная запись","Target account");
const migrationTargetSelect=document.createElement("select");migrationTargetSelect.id="migration-target";migrationTargetRow.append(migrationTargetSelect);
$("mig-forms")?.before(migrationTargetRow);
migrationTargetSelect.addEventListener("change",()=>{migrationTargetID=migrationTargetSelect.value;migrationPages.clear();refreshMigration();});
let migrationStarting = false;
document.querySelectorAll("[data-mig-open]").forEach(btn => btn.addEventListener("click", () => {
  if (!(migrationTargetID ? migrationTargets.find(target=>target.id===migrationTargetID)?.allowed : state.me?.features?.migration)) return;
  const kind = btn.dataset.migOpen;
  document.querySelectorAll("[data-mig-kind]").forEach(form => form.classList.toggle("hidden", form.dataset.migKind !== kind));
  $("mig-dialog-title").textContent = t({imap:"nav_mail",cal:"nav_calendar",card:"nav_contacts"}[kind]) + " · " + t("mig_title");
  setMsg($("mig-dialog-msg"), "");
  migrationDialog.showModal();
  $("mig-form-"+kind).querySelector("input")?.focus();
}));
$("mig-imap-tls")?.addEventListener("change",event=>{
 const port=$("mig-imap-port");
 if(port && ["143","993"].includes(port.value))port.value=event.target.checked?"993":"143";
});
$("mig-dialog-close")?.addEventListener("click", () => { if (!migrationStarting) migrationDialog.close(); });
migrationDialog?.addEventListener("cancel", event => {if(migrationStarting)event.preventDefault();});
migrationDialog?.addEventListener("close", () => {migrationDialog.querySelectorAll('input[type="password"]').forEach(input=>input.value="");});
document.querySelectorAll("[data-mig-kind]").forEach(form => form.addEventListener("submit", async event => {
  event.preventDefault();
  if (migrationStarting || !form.reportValidity()) return;
  const kind=form.dataset.migKind;
  const body={username:$("mig-"+kind+"-user").value.trim(),password:$("mig-"+kind+"-pass").value,options:{skip_tls_verify:$("mig-"+kind+"-skip-tls")?.checked===true}};
  if(kind==="imap") Object.assign(body,{host:$("mig-imap-host").value.trim(),port:Number($("mig-imap-port").value),tls:$("mig-imap-tls").checked});
  else body.url=$("mig-"+kind+"-url").value.trim();
  migrationStarting=true;
  form.querySelector('button[type="submit"]').disabled=true;
  $("mig-dialog-close").disabled=true;
  setMsg($("mig-dialog-msg"),t("mig_starting"));
  try {
    await api(migrationURL("/jobs"), {method:"POST",body:JSON.stringify({kind:{imap:"imap",cal:"caldav",card:"carddav"}[kind],...body})});
    migrationPages.clear();
    migrationDialog.close();
    await refreshMigration();
    setMsg($("mig-msg"),t("mig_started"),"ok");
  } catch(err) {setMsg($("mig-dialog-msg"),err.message,"err");}
  finally {migrationStarting=false;form.querySelector('button[type="submit"]').disabled=false;$("mig-dialog-close").disabled=false;}
}));
setInterval(()=>{if(state.tokens?.access_token&&!document.hidden&&!$("app-migration")?.classList.contains("hidden")&&!migrationDialog.open)refreshMigration();},5000);

const settingsState = { all: null };
const cosState = { items: [], selected: "" };

async function refreshSettings() {
  try {
    settingsState.all = await api("/api/v1/admin/settings");
    renderAdminCatalog();
    $("settings-restart")?.classList.toggle("hidden", !settingsState.all.restart_required);
    setMsg($("settings-msg"), "");
  } catch (err) { setMsg($("settings-msg"), err.message, "err"); }
}
$("btn-settings-refresh")?.addEventListener("click", refreshSettings);

const DEFAULT_COS_CONFIG = {
  quota_bytes: 0,
  max_mail_size: 26214400,
  large_attach_bytes: 10485760,
  share_max_ttl_sec: 604800,
  features: {
    files: true,
    dav: true,
    flowsync: true,
    sieve: true,
    shares: true,
    delegates: true,
    migration: true,
    sip: true,
    mobile_screen_capture: false,
    mattermost: true,
  },
};

const COS_FEATURES = [
  ["files", "cos_feat_files", "cos_feat_files_hint"],
  ["dav", "cos_feat_dav", "cos_feat_dav_hint"],
  ["flowsync", "cos_feat_flowsync", "cos_feat_flowsync_hint"],
  ["sieve", "cos_feat_sieve", "cos_feat_sieve_hint"],
  ["shares", "cos_feat_shares", "cos_feat_shares_hint"],
  ["delegates", "cos_feat_delegates", "cos_feat_delegates_hint"],
  ["migration", "cos_feat_migration", "cos_feat_migration_hint"],
  ["sip", "cos_feat_sip", "cos_feat_sip_hint"],
  ["mobile_screen_capture", "cos_feat_mobile_screen_capture", "cos_feat_mobile_screen_capture_hint"],
  ["mattermost", "cos_feat_mattermost", "cos_feat_mattermost_hint"],
];

const editorSheet = {
  mode: "",
  draft: null,
  onApply: null,
  onDelete: null,
};

function openEditorSheet({ title, lede = "", bodyHTML, showDelete = false, onApply, onDelete }) {
  $("editor-sheet")?.classList.toggle("is-cos", editorSheet.mode === "cos");
  editorSheet.focus = document.activeElement;
  if ($("view-account")) $("view-account").inert = true;
  editorSheet.onApply = onApply;
  editorSheet.onDelete = onDelete;
  if ($("editor-sheet-title")) $("editor-sheet-title").textContent = title || "";
  if ($("editor-sheet-lede")) $("editor-sheet-lede").textContent = lede || "";
  if ($("editor-sheet-body")) $("editor-sheet-body").innerHTML = bodyHTML || "";
  $("editor-sheet-delete")?.classList.toggle("hidden", !showDelete);
  setMsg($("editor-sheet-msg"), "");
  $("editor-sheet-backdrop")?.classList.remove("hidden");
}

function closeEditorSheet() {
  $("editor-sheet-backdrop")?.classList.add("hidden");
  if ($("view-account")) $("view-account").inert = false;
  if (editorSheet.focus?.isConnected) editorSheet.focus.focus();
  editorSheet.mode = "";
  editorSheet.draft = null;
  editorSheet.onApply = null;
  editorSheet.onDelete = null;
  if ($("editor-sheet-body")) $("editor-sheet-body").innerHTML = "";
  setMsg($("editor-sheet-msg"), "");
}

document.addEventListener("keydown", event => {
  if ($("editor-sheet-backdrop")?.classList.contains("hidden") || !$("dialog-backdrop")?.classList.contains("hidden")) return;
  if (event.key === "Escape") { event.preventDefault(); closeEditorSheet(); return; }
  if (event.key !== "Tab") return;
  const controls = [...$("editor-sheet").querySelectorAll("button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex='0']")].filter(el=>el.getClientRects().length);
  const first=controls[0],last=controls.at(-1);
  if (event.shiftKey && document.activeElement===first) {event.preventDefault();last?.focus();}
  else if (!event.shiftKey && document.activeElement===last) {event.preventDefault();first?.focus();}
});
$("editor-sheet-close")?.addEventListener("click", () => closeEditorSheet());
$("editor-sheet-x")?.addEventListener("click", () => closeEditorSheet());
$("editor-sheet-backdrop")?.addEventListener("click", (e) => {
  if (e.target === $("editor-sheet-backdrop")) closeEditorSheet();
});
$("editor-sheet-cancel")?.addEventListener("click", () => {
  closeEditorSheet();
});
$("editor-sheet-apply")?.addEventListener("click", async () => {
  if (typeof editorSheet.onApply === "function") {
    await editorSheet.onApply();
  }
});
$("editor-sheet-delete")?.addEventListener("click", async () => {
  if (typeof editorSheet.onDelete === "function") {
    await editorSheet.onDelete();
  }
});

function cosConfigFrom(sc) {
  const base = JSON.parse(JSON.stringify(DEFAULT_COS_CONFIG));
  const cfg = sc && sc.config ? sc.config : {};
  return {
    id: sc?.id || "",
    name: sc?.name || "",
    quota_bytes: Number(cfg.quota_bytes ?? base.quota_bytes) || 0,
    file_quota_bytes: Number(cfg.file_quota_bytes || 0),
    max_mail_size: Number(cfg.max_mail_size ?? base.max_mail_size) || 0,
    large_attach_bytes: Number(cfg.large_attach_bytes ?? base.large_attach_bytes) || 0,
    share_max_ttl_sec: Number(cfg.share_max_ttl_sec ?? base.share_max_ttl_sec) || 0,
    features: {
      ...base.features,
      ...(cfg.features || {}),
    },
  };
}

function cosFormHTML(draft) {
  const featRows = COS_FEATURES.map(([key, label, hint]) => `
    <label class="form-row-check">
      <input type="checkbox" data-cos-feat="${key}" ${draft.features[key] ? "checked" : ""} />
      <span>
        <strong>${escapeHtml(t(label))}</strong>
        <span class="field-hint">${escapeHtml(t(hint))}</span>
      </span>
    </label>`).join("");
  const limits = [
    ["cos-quota", "cos_quota", "cos_quota_hint", draft.quota_bytes],
    ["cos-file-quota", "cos_file_quota", "cos_file_quota_hint", draft.file_quota_bytes],
    ["cos-max-mail", "cos_max_mail", "cos_max_mail_hint", draft.max_mail_size],
    ["cos-large-attach", "cos_large_attach", "cos_large_attach_hint", draft.large_attach_bytes],
    ["cos-share-ttl", "cos_share_ttl", "cos_share_ttl_hint", draft.share_max_ttl_sec],
  ].map(([id,label,hint,value]) => `<div class="form-row"><label class="field-label" for="${id}">${escapeHtml(t(label))}</label><p class="field-hint">${escapeHtml(t(hint))}</p><input class="field-input" id="${id}" type="number" min="0" step="1" value="${value}" /></div>`).join("");
  return `
    <div class="form-row cos-identity">
      <label class="field-label" for="cos-name">${escapeHtml(t("cos_name"))}</label>
      <p class="field-hint">${escapeHtml(t("cos_name_hint"))}</p>
      <input class="field-input" id="cos-name" type="text" value="${escapeHtml(draft.name)}" placeholder="standard" />
    </div>
    <div class="cos-editor-grid">
      <section aria-labelledby="cos-limits-title"><h4 class="heading" id="cos-limits-title">${t("cos_limits")}</h4><div class="cos-limit-grid">${limits}</div></section>
      <section aria-labelledby="cos-features-title"><h4 class="heading" id="cos-features-title">${t("cos_features")}</h4><div class="cos-feature-grid">${featRows}</div></section>
    </div>`;
}

function readCoSForm() {
  const features = {};
  COS_FEATURES.forEach(([key]) => {
    features[key] = !!document.querySelector(`[data-cos-feat="${key}"]`)?.checked;
  });
  return {
    name: ($("cos-name")?.value || "").trim(),
    config: {
      quota_bytes: Number($("cos-quota")?.value || 0),
      file_quota_bytes: Number($("cos-file-quota")?.value || 0),
      max_mail_size: Number($("cos-max-mail")?.value || 0),
      large_attach_bytes: Number($("cos-large-attach")?.value || 0),
      share_max_ttl_sec: Number($("cos-share-ttl")?.value || 0),
      features,
    },
  };
}

function openCoSEditor(sc) {
  const draft = cosConfigFrom(sc);
  editorSheet.mode = "cos";
  editorSheet.draft = sc ? { id: sc.id, name: sc.name, config: sc.config } : null;
  openEditorSheet({
    title: sc ? t("cos_edit") : t("cos_new"),
    lede: t("cos_editor_lede"),
    bodyHTML: cosFormHTML(draft),
    showDelete: !!sc?.id,
    onApply: async () => {
      if ([...$("editor-sheet-body").querySelectorAll("input")].some(input => !input.reportValidity())) return;
      const { name, config } = readCoSForm();
      if (!name) {
        setMsg($("editor-sheet-msg"), t("cos_name") + " — ?", "err");
        return;
      }
      setMsg($("editor-sheet-msg"), "…");
      try {
        if (sc?.id) {
          await api("/api/v1/admin/service-classes/" + encodeURIComponent(sc.id), {
            method: "PUT",
            body: JSON.stringify({ name, config }),
          });
        } else {
          await api("/api/v1/admin/service-classes", {
            method: "POST",
            body: JSON.stringify({ name, config }),
          });
        }
        setMsg($("editor-sheet-msg"), "OK", "ok");
        await refreshCoS();
        closeEditorSheet();
        setMsg($("cos-msg"), "OK", "ok");
      } catch (err) {
        setMsg($("editor-sheet-msg"), err.message, "err");
      }
    },
    onDelete: async () => {
      if (!sc?.id) return;
      if (!await askConfirm(t("delete") + " " + (sc.name || sc.id) + "?", { danger: true })) return;
      try {
        await api("/api/v1/admin/service-classes/" + encodeURIComponent(sc.id), { method: "DELETE" });
        closeEditorSheet();
        setMsg($("cos-msg"), "OK", "ok");
        await refreshCoS();
      } catch (err) {
        setMsg($("editor-sheet-msg"), err.message, "err");
      }
    },
  });
  $("cos-name")?.focus();
}

function cosSummary(sc) {
  const cfg = sc.config || {};
  const q = Number(cfg.quota_bytes || 0);
  const quota = q > 0 ? fmtBytes(q) : t("cos_summary_unlimited");
  const feats = Object.entries(cfg.features || {})
    .filter(([, on]) => on)
    .map(([k]) => k)
    .slice(0, 5)
    .join(", ");
  return `${t("cos_summary_quota")}: ${quota}` + (feats ? ` · ${feats}` : "");
}

async function refreshCoS() {
  const list = $("cos-list");
  if (!list) return;
  try {
    const data = await api("/api/v1/admin/service-classes");
    cosState.items = data.service_classes || [];
    list.innerHTML = cosState.items.map((sc) => `
      <li>
        <button type="button" class="friendly-list-item" data-cos-edit="${escapeHtml(sc.id)}">
          <span>
            <strong>${escapeHtml(sc.name || sc.id)}</strong>
            <span class="meta">${escapeHtml(cosSummary(sc))}</span>
          </span>
          <span class="meta">${escapeHtml(t("server_open"))}</span>
        </button>
      </li>`).join("") || `<li class="friendly-list-empty">${escapeHtml(t("cos_empty"))}</li>`;
    list.querySelectorAll("[data-cos-edit]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const sc = cosState.items.find((x) => x.id === btn.dataset.cosEdit);
        if (sc) openCoSEditor(sc);
      });
    });
  } catch (err) {
    list.innerHTML = `<li class="friendly-list-empty">${escapeHtml(err.message)}</li>`;
  }
}

$("btn-cos-refresh")?.addEventListener("click", () => refreshCoS());
$("btn-cos-new")?.addEventListener("click", () => openCoSEditor(null));

$("form-create-user")?.addEventListener("submit", async (e) => {
  e.preventDefault();
  setMsg($("admin-msg"), "…");
  try {
    let email = $("nu-email").value.trim();
    if (email && !email.includes("@") && tenantNav.domainName) {
      email = email + "@" + tenantNav.domainName;
    }
    const body = {
      email,
      display_name: $("nu-name").value.trim(),
      password: $("nu-pass").value,
      quota_bytes: Number($("nu-quota").value) || 0,
    };
    const created = await api("/api/v1/admin/users", {
      method: "POST",
      body: JSON.stringify(body),
    });
    setMsg($("admin-msg"), "OK · " + created.email, "ok");
    $("form-create-user").reset();
    $("nu-quota").value = "0";
    refreshAdminUsers();
  } catch (err) {
    setMsg($("admin-msg"), err.message, "err");
  }
});

async function refreshSieve() {
  try {
    const data = await api("/api/v1/sieve/scripts");
    refreshVisualRules(data.scripts || []);
    renderOutlookRules(data.outlook_rules);
    const list = $("sieve-list");
    list.innerHTML = (data.scripts || []).map((sc) => `
      <li>
        <span>
          <strong>${escapeHtml(sc.name)}</strong>${sc.active ? " · active" : ""}<br/>
          <span class="meta">${escapeHtml((sc.script || "").split("\n")[0].slice(0, 72))}</span>
        </span>
        <span class="actions">
          <button type="button" class="btn-secondary" data-sieve-edit="${escapeHtml(sc.name)}">Edit</button>
          <button type="button" class="btn-secondary" data-sieve-act="${escapeHtml(sc.name)}">Activate</button>
          <button type="button" class="btn-secondary" data-sieve-del="${escapeHtml(sc.name)}">Delete</button>
        </span>
      </li>`).join("") || "<li><span class=\"meta\">No scripts yet.</span></li>";
    list.querySelectorAll("[data-sieve-edit]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const sc = (data.scripts || []).find((x) => x.name === btn.dataset.sieveEdit);
        if (!sc) return;
        $("sieve-name").value = sc.name;
        $("sieve-body").value = sc.script;
      });
    });
    list.querySelectorAll("[data-sieve-act]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        try {
          await api("/api/v1/sieve/scripts/" + encodeURIComponent(btn.dataset.sieveAct) + "/activate", { method: "POST", body: "{}" });
          setMsg($("sieve-msg"), "Activated.", "ok");
          refreshSieve();
        } catch (err) {
          setMsg($("sieve-msg"), err.message, "err");
        }
      });
    });
    list.querySelectorAll("[data-sieve-del]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        if (!await askConfirm("Delete script " + btn.dataset.sieveDel + "?", { danger: true })) return;
        try {
          await api("/api/v1/sieve/scripts/" + encodeURIComponent(btn.dataset.sieveDel), { method: "DELETE" });
          setMsg($("sieve-msg"), "Deleted.", "ok");
          refreshSieve();
        } catch (err) {
          setMsg($("sieve-msg"), err.message, "err");
        }
      });
    });
  } catch (err) {
    setMsg($("sieve-msg"), err.message, "err");
  }
}

$("btn-sieve-refresh").addEventListener("click", () => refreshSieve());

function vacationLocalTime(value) {
  if (!value) return "";
  const time = new Date(value);
  return new Date(time.getTime() - time.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
}

function showVacation(form) {
  $("vacation-enabled").checked = !!form.enabled;
  $("vacation-subject").value = form.subject || "";
  const body = $("vacation-body");
  body.dataset.original = form.body || "";
  let display = body.dataset.original;
  if (/<[a-z][^>]*>/i.test(display)) {
    const preview = document.createElement("template");
    preview.innerHTML = display;
    for (const element of preview.content.querySelectorAll("br,div,p,li")) element.after("\n");
    display = preview.content.textContent.trim();
  }
  body.value = display;
  body.dataset.display = body.value;
  $("vacation-start").value = vacationLocalTime(form.start);
  $("vacation-end").value = vacationLocalTime(form.end);
}

async function refreshVacation() {
  try {
    showVacation(await api("/api/v1/mail/vacation"));
  } catch (err) {
    setMsg($("vacation-msg"), err.message, "err");
  }
}

$("btn-vacation-save")?.addEventListener("click", async () => {
  setMsg($("vacation-msg"), "…");
  try {
    const body = $("vacation-body");
    const start = $("vacation-start").value;
    const end = $("vacation-end").value;
    const saved = await api("/api/v1/mail/vacation", {
      method: "PUT",
      body: JSON.stringify({
        enabled: $("vacation-enabled").checked,
        subject: $("vacation-subject").value,
        body: body.value === body.dataset.display ? body.dataset.original : body.value,
        start: start ? new Date(start).toISOString() : "",
        end: end ? new Date(end).toISOString() : "",
      }),
    });
    showVacation(saved);
    setMsg($("vacation-msg"), mailImageText("Автоответ сохранён", "Auto-reply saved"), "ok");
  } catch (err) {
    setMsg($("vacation-msg"), err.message, "err");
  }
});
$("btn-sieve-save").addEventListener("click", async () => {
  const name = $("sieve-name").value.trim();
  const script = $("sieve-body").value;
  if (!name || !script.trim()) {
    setMsg($("sieve-msg"), "name and script required", "err");
    return;
  }
  setMsg($("sieve-msg"), "Saving…");
  try {
    await api("/api/v1/sieve/scripts/" + encodeURIComponent(name), {
      method: "PUT",
      body: JSON.stringify({ script, active: true }),
    });
    setMsg($("sieve-msg"), "Saved and activated.", "ok");
    refreshSieve();
  } catch (err) {
    setMsg($("sieve-msg"), err.message, "err");
  }
});

function enterAccount(tokens, email) {
  if (typeof mmChat !== "undefined") mmChat.stop();
  if (typeof omemoCancelOperations === 'function') omemoCancelOperations();
  mmProfileSessions.reset();
  if (email && state.email && email !== state.email) { notifyState.cursor = null; notifyState.seen.clear(); }
  state.tokens = tokens;
  state.email = email || state.email;
  if (persistentPWA) {
    localStorage.removeItem("tayga.pwa.locked");
    localStorage.setItem("tayga.pwa.email", state.email);
  }
  if (!mobileWorkspace) {
    localStorage.setItem("tayga.tokens", JSON.stringify(tokens));
    localStorage.setItem("tayga.email", state.email);
  }
  $("acct-email").textContent = state.email;
  show("view-account");
  loadMe().then(() => {
    if (state.tokens !== tokens || !state.me) return;
    const url = new URL(location.href);
    const params = url.searchParams;
    // A push can launch a new tab before the account's role is known.
    if (params.get('notification') === 'admin') {
      params.delete('notification');
      history.replaceState(null, '', url);
      openNotifyHref('admin');
      return;
    }
    if (params.get('app') !== 'vks') return;
    const room = params.get('room');
    if (params.get('join') === '1' && /^tms-[a-f0-9]{32}$/.test(room || '')) void joinVKS(room, {direct:true});
    else showApp('vks');
  });
  if (!openAndroidModule()) showApp(mobileWorkspace ? "workspace" : /Mattermost/i.test(navigator.userAgent) ? "chat" : "mail");
  applyLang(lang);
  startNotifyLive();
  window.TaygaPhone?.check();
}

function openAndroidModule() {
  if (!navigator.userAgent.includes("TaygaWorkspace/") || !location.hash.startsWith("#android=module=")) return false;
  const params = new URLSearchParams(location.hash.slice("#android=".length));
  const module = params.get("module");
  const item = params.get("item");
  const supported = ["mail", "calendar", "contacts", "tasks", "notes", "files", "chat", "profile", "filters", "meetings", "phone"];
  if (!supported.includes(module)) return false;
  history.replaceState(history.state, "", location.pathname + location.search);
  if (module === "meetings") { showApp("vks"); return true; }
  if (module === "phone") {
    const id = "sip-phone-open";
    let retries = 0;
    const show = () => {
      const button = $(id);
      if (button && !button.classList.contains("hidden")) button.click();
      else if (++retries < 40) setTimeout(show, 250);
    };
    setTimeout(show, 0);
    return true;
  }
  if (module === "files" && item) {
    const parts = item.split("/");
    const name = parts.pop();
    filesState.path = parts.join("/");
    showApp(module);
    refreshFiles().then(() => selectFileEntry(name));
    return true;
  }
  showApp(module);
  if (!item) return true;
  const open = {
    mail: openMailMessage,
    contacts: openContactCard,
    notes: openNote,
    chat: openChatPeer,
    tasks: async id => editTask(await api("/api/v1/tasks/" + encodeURIComponent(id))),
  }[module];
  if (open) Promise.resolve(open(item)).catch(() => {});
  return true;
}

const notifyState = { es: null, seen: new Set(), cursor: null };

function stopNotifyLive() {
  try { notifyState.es?.close(); } catch (_) {}
  notifyState.es = null;
}

function showToast(ev) {
  const host = $("toast-host");
  if (!host || !ev) return;
  const el = document.createElement("div");
  const kind = ev.kind === "calendar" ? "calendar" : (ev.kind === "mail" ? "mail" : "system");
  const videoRoom = videoInviteRoom(ev.href);
  if (videoRoom) window.TaygaPhone?.inviteVideo(videoRoom);
  el.className = "toast toast-kind-" + kind;
  el.innerHTML = `<span class="toast-title">${escapeHtml(ev.title || t("notify_mail"))}</span>`
    + (ev.body ? `<span class="toast-body">${escapeHtml(ev.body)}</span>` : "");
  el.addEventListener("click", () => {
    openNotifyHref(ev.href);
    el.remove();
  });
  host.appendChild(el);
  setTimeout(() => el.remove(), 8000);

  if (typeof Notification !== "undefined" && Notification.permission === "granted" && document.hidden && !webPushEnabled) {
    try {
      const n = new Notification(ev.title || t("notify_mail"), {
        body: ev.body || "",
        tag: ev.id || ("tayga-" + kind),
      });
      n.onclick = () => {
        window.focus();
        openNotifyHref(ev.href);
        n.close();
      };
    } catch (_) {}
  }
}

function videoInviteRoom(href) {
  return /^vks\?room=(tms-[a-f0-9]{32})$/.exec(href || "")?.[1];
}

function openNotifyHref(href) {
  if (!href) return;
  if (href === "admin") {
    if (state.me?.is_global_admin) {
      showApp("monitor");
      $("app-monitor").scrollTop = 0;
    }
    return;
  }
  const room = videoInviteRoom(href);
  if (room) { window.TaygaMeetings?.open(room); return; }
  if (href === "files") { showApp("files"); openReceivedDocuments(); return; }
  if (href === "tasks") { showApp("tasks"); return; }
  if (href === "chat") { showApp("chat"); return; }
  if(href.startsWith("chat?peer=")){showApp("chat");openChatPeer(decodeURIComponent(href.slice(10)));return;}
  if (href === "mail" || href.startsWith("mail")) {
    showApp("mail");
    return;
  }
  if (href === "calendar" || href.startsWith("calendar")) {
    const m = String(href).match(/invite=([^&]+)/);
    if (m) calState.highlightInvite = decodeURIComponent(m[1]);
    showApp("calendar");
    openCalInviteInbox();
  }
}

function startNotifyLive() {
  if ('serviceWorker' in navigator) navigator.serviceWorker.getRegistration('/').then(async registration => {
    webPushEnabled = !!(await registration?.pushManager.getSubscription());
    updatePushButton();
  }).catch(() => {});
  const notificationRoute = new URL(location.href).searchParams.get('notification');
  if (['mail','calendar','chat','tasks','files'].includes(notificationRoute) || videoInviteRoom(notificationRoute)) {
    const url = new URL(location.href); url.searchParams.delete('notification'); history.replaceState(null,'',url);
    setTimeout(() => openNotifyHref(notificationRoute), 0);
  }
  stopNotifyLive();
  const tok = state.tokens?.access_token;
  if (!tok || typeof EventSource === "undefined") return;
  let streamURL = "/api/v1/notifications/stream?access_token=" + encodeURIComponent(tok);
  if (notifyState.cursor != null) streamURL += "&last_event_id=" + encodeURIComponent(notifyState.cursor);
  const es = new EventSource(streamURL);
  notifyState.es = es;
  es.addEventListener("ready", e => { if (notifyState.es === es && e.lastEventId) notifyState.cursor = e.lastEventId; });
  es.addEventListener("notify", (e) => {
    if (notifyState.es !== es) return;
    try {
      const event = JSON.parse(e.data);
      if (e.lastEventId) notifyState.cursor = e.lastEventId;
      if (notifyState.seen.has(event.id)) return;
      notifyState.seen.add(event.id);
      if (notifyState.seen.size > 200) notifyState.seen.delete(notifyState.seen.values().next().value);
      showToast(event);
      if(event.kind==='files'&&!$('app-files')?.classList.contains('hidden'))refreshFiles();
      if (event.kind === 'task' && !$('app-tasks')?.classList.contains('hidden')) refreshTasks();
    } catch (_) {}
  });
  es.addEventListener("reset", () => {
    if (notifyState.es !== es) return;
    // Resync the visible view when retained history cannot cover the cursor.
    if (!$('app-mail')?.classList.contains('hidden')) refreshMail();
    if (!$('app-calendar')?.classList.contains('hidden')) refreshCalendar();
    if (!$('app-files')?.classList.contains('hidden')) refreshFiles();
    if (!$('app-tasks')?.classList.contains('hidden')) refreshTasks();
  });
  let checkingAuth = false;
  es.onerror = async () => {
    if (notifyState.es !== es || checkingAuth) return;
    checkingAuth = true;
    try {
      // A revoked/expired token terminates the authenticated stream. Probe
      // without api() so a stale account request cannot log out a new account.
      const response = await fetch('/api/v1/notifications?limit=1', {headers:{Authorization:'Bearer '+tok}});
      if (notifyState.es !== es || state.tokens?.access_token !== tok) return;
      if (response.status === 401) {
        if (!await refreshAccessToken() && notifyState.es === es) forceLogin(t('session_expired'));
      } else if (response.ok && es.readyState === EventSource.CLOSED) startNotifyLive();
    } catch (_) {
      // Keep native EventSource reconnection during transient network failure.
    } finally { checkingAuth = false; }
  };
}

let webPushEnabled = false;
function updatePushButton() {
 const button = $('btn-notify-perm');
 if (button) { button.setAttribute('aria-pressed', String(webPushEnabled)); button.title = webPushEnabled ? 'Отключить фоновые уведомления' : 'Включить фоновые уведомления'; }
}
async function enableWebPush() {
  if (!('serviceWorker' in navigator) || !('PushManager' in window)) throw new Error('Web Push недоступен в этом браузере. На iOS откройте сайт с домашнего экрана.');
  const permission = await Notification.requestPermission();
  if (permission !== 'granted') throw new Error(t('notify_perm_denied'));
  const config = await api('/api/v1/push');
  await navigator.serviceWorker.register('/sw.js');
  const registration = await navigator.serviceWorker.ready;
  let subscription = await registration.pushManager.getSubscription();
  if (!subscription) subscription = await registration.pushManager.subscribe({userVisibleOnly:true,applicationServerKey:b64urlToBuf(config.public_key)});
  await api('/api/v1/push', {method:'POST',body:JSON.stringify(subscription)});
  webPushEnabled = true;
  updatePushButton();
}
async function disableWebPush() {
  const token = state.tokens?.access_token;
  webPushEnabled = false;
  updatePushButton();
  if (!('serviceWorker' in navigator)) return;
  const registration = await navigator.serviceWorker.getRegistration('/');
  const subscription = await registration?.pushManager.getSubscription();
  if (!subscription) return;
  // Capture credentials before clearSession clears state.
  if (token) await fetch('/api/v1/push', {method:'DELETE',headers:{Authorization:'Bearer '+token,'Content-Type':'application/json'},body:JSON.stringify(subscription),signal:AbortSignal.timeout(5000)}).catch(() => {});
  await subscription.unsubscribe();
}
$('btn-notify-perm')?.addEventListener('click', async () => {
  try {
    if (webPushEnabled) { await disableWebPush(); showToast({kind:'system',title:'Фоновые уведомления отключены'}); }
    else { await enableWebPush(); showToast({kind:'system',title:t('notify_perm_ok')}); }
  } catch (error) { showToast({kind:'system',title:'Уведомления',body:error.message}); }
});
navigator.serviceWorker?.addEventListener('message', event => {
  if (event.data?.type === 'tayga-notification' && state.tokens?.access_token) openNotifyHref(event.data.href);
});

$("form-login").addEventListener("submit", async (e) => {
  e.preventDefault();
  setMsg($("login-msg"), "Signing in…");
  try {
    const data = await api("/api/v1/auth/login", {
      method: "POST",
      body: JSON.stringify({
        email: $("email").value.trim(),
        password: $("password").value,
      }),
    });
    completeWebLogin(data, $("email").value.trim());
  } catch (err) {
    setMsg($("login-msg"), err.message, "err");
  }
});

function completeWebLogin(data, fallbackEmail = "") {
  state.email = data.email || fallbackEmail;
  setMsg($("login-msg"), "");
  if (data.mfa_required) {
    state.challenge = data.challenge;
    state.methods = data.methods || ["totp"];
    renderMfaMethods();
    show("view-mfa");
    return;
  }
  enterAccount(data.tokens, state.email);
}

const certificateLogin = $("btn-certificate-login");
if (certificateLogin && location.protocol === "https:") {
  api("/api/v1/auth/certificate").then(data => { certificateLogin.hidden = !data.enabled; }).catch(() => {});
  certificateLogin.addEventListener("click", async () => {
    certificateLogin.disabled = true;
    setMsg($("login-msg"), t("certificate_login_pending"));
    try {
      const data = await api("/api/v1/auth/certificate", { method:"POST" });
      $("password").value = "";
      completeWebLogin(data);
    } catch (error) {
      setMsg($("login-msg"), error.status === 401 ? t("certificate_login_denied") : error.message, "err");
    } finally { certificateLogin.disabled = false; }
  });
}

const mfaPasskey = $("btn-webauthn-login");
const supportsPasskeys = !!(window.PublicKeyCredential && navigator.credentials);
let mobilePasskeyOptions;
let mfaPasskeyPrompt;

function requestMfaPasskey(challenge) {
  return api("/api/v1/auth/webauthn/login/begin", {
    method: "POST",
    body: JSON.stringify({challenge, verify_device: mobileWorkspace}),
  });
}

function prepareMobilePasskey(challenge) {
  mobilePasskeyOptions = null;
  mfaPasskey.disabled = true;
  requestMfaPasskey(challenge).then(options => {
    if (state.challenge === challenge) mobilePasskeyOptions = options;
  }).catch(error => {
    if (state.challenge === challenge) setMsg($("mfa-msg"), error.message, "err");
  }).finally(() => {
    if (state.challenge === challenge) mfaPasskey.disabled = false;
  });
}

function renderMfaMethods() {
  const wrap = $("mfa-methods");
  wrap.innerHTML = state.methods.map((m) => `<span class="chip">${m}</span>`).join(" ");
  const hasTotp = state.methods.includes("totp");
  const hasWA = state.methods.includes("webauthn");
  $("form-totp").classList.toggle("hidden", !hasTotp);
  $("mfa-webauthn-actions").classList.toggle("hidden", !hasWA);
  $("mfa-device-hint").hidden = !mobileWorkspace || !hasWA || !supportsPasskeys;
  setMsg($("mfa-msg"), hasWA && !supportsPasskeys ? t("passkey_unavailable") : "");
  mfaPasskey.disabled = !supportsPasskeys;
  if (mobileWorkspace && hasWA && supportsPasskeys) prepareMobilePasskey(state.challenge);
}

$("form-totp").addEventListener("submit", async (e) => {
  e.preventDefault();
  setMsg($("mfa-msg"), "Verifying…");
  try {
    const tokens = await api("/api/v1/auth/mfa/verify", {
      method: "POST",
      body: JSON.stringify({ challenge: state.challenge, code: $("totp").value.trim() }),
    });
    enterAccount(tokens, state.email);
  } catch (err) {
    setMsg($("mfa-msg"), err.message, "err");
  }
});

mfaPasskey.addEventListener("click", async () => {
  const challenge = state.challenge;
  if (mobileWorkspace && !mobilePasskeyOptions) {
    prepareMobilePasskey(challenge);
    return;
  }
  const prompt = mfaPasskeyPrompt = new AbortController();
  mfaPasskey.disabled = true;
  setMsg($("mfa-msg"), t("passkey_pending"));
  try {
    const begin = mobileWorkspace ? mobilePasskeyOptions : await requestMfaPasskey(challenge);
    mobilePasskeyOptions = null;
    const publicKey = reviveRequest(begin.options.publicKey);
    const cred = await navigator.credentials.get({publicKey, signal: prompt.signal});
    if (prompt.signal.aborted || state.challenge !== challenge || $("view-mfa").classList.contains("hidden")) return;
    const tokens = await api("/api/v1/auth/webauthn/login/finish", {
      method: "POST",
      body: JSON.stringify({
        challenge,
        session_id: begin.session_id,
        credential: credentialToJSON(cred),
      }),
    });
    if (!prompt.signal.aborted && state.challenge === challenge && !$("view-mfa").classList.contains("hidden")) enterAccount(tokens, state.email);
  } catch (err) {
    if (prompt.signal.aborted || state.challenge !== challenge) return;
    setMsg($("mfa-msg"), err.name === "NotAllowedError" ? t("passkey_cancelled") : err.message, "err");
    if (mobileWorkspace) prepareMobilePasskey(challenge);
  } finally {
    if (mfaPasskeyPrompt === prompt) {
      mfaPasskeyPrompt = null;
      if (!mobileWorkspace) mfaPasskey.disabled = false;
    }
  }
});

const pwaPasskey = $("btn-pwa-passkey-login");
const pwaPasskeyEmail = $("email");
let pwaPasskeyReady;
let pwaPasskeySequence = 0;

async function preparePWAPasskey() {
  if (!persistentPWA || !supportsPasskeys || !pwaPasskeyEmail.checkValidity()) return;
  const email = pwaPasskeyEmail.value.trim();
  const sequence = ++pwaPasskeySequence;
  const result = await api("/api/v1/auth/pwa/passkey/begin", {method:"POST", body:JSON.stringify({email})});
  if (sequence === pwaPasskeySequence && email === pwaPasskeyEmail.value.trim()) pwaPasskeyReady = {email, ...result};
}

function showPWALogin() {
  show("view-login");
  if (!persistentPWA || !pwaPasskey) return;
  pwaPasskey.hidden = !supportsPasskeys;
  pwaPasskeyEmail.value ||= localStorage.getItem("tayga.pwa.email") || "";
  void preparePWAPasskey().catch(() => {});
}

if (persistentPWA && pwaPasskey) {
  pwaPasskeyEmail.addEventListener("input", () => { pwaPasskeyReady = null; pwaPasskeySequence++; });
  pwaPasskeyEmail.addEventListener("blur", () => void preparePWAPasskey().catch(() => {}));
  pwaPasskey.addEventListener("click", async () => {
    if (!pwaPasskeyEmail.reportValidity()) return;
    pwaPasskey.disabled = true;
    const email = pwaPasskeyEmail.value.trim();
    try {
      if (pwaPasskeyReady?.email !== email) {
        await preparePWAPasskey();
        if (pwaPasskeyReady?.email === email) setMsg($("login-msg"), t("passkey_ready"));
        return;
      }
      const assertion = pwaPasskeyReady;
      pwaPasskeyReady = null;
      setMsg($("login-msg"), t("passkey_pending"));
      const credential = await navigator.credentials.get({publicKey: reviveRequest(assertion.options.publicKey)});
      if (!credential || email !== pwaPasskeyEmail.value.trim() || $("view-login").classList.contains("hidden")) return;
      const result = await api("/api/v1/auth/pwa/passkey/finish", {method:"POST", body:JSON.stringify({
        session_id: assertion.session_id, credential: credentialToJSON(credential),
      })});
      if (!$("view-login").classList.contains("hidden")) enterAccount(result.tokens, result.email);
    } catch (error) {
      setMsg($("login-msg"), error.name === "NotAllowedError" ? t("passkey_cancelled") : error.message, "err");
      void preparePWAPasskey().catch(() => {});
    } finally {
      pwaPasskey.disabled = false;
    }
  });
}

$("btn-back-login").addEventListener("click", () => {
  mfaPasskeyPrompt?.abort();
  mobilePasskeyOptions = null;
  state.challenge = "";
  show("view-login");
});

$("btn-logout").addEventListener("click", () => void signOutPWA());
$("btn-refresh-me").addEventListener("click", loadMe);

$("btn-totp-setup").addEventListener("click", async () => {
  setMsg($("totp-msg"), "Creating secret…");
  try {
    const data = await api("/api/v1/auth/mfa/setup", { method: "POST", body: "{}" });
    $("totp-setup-box").classList.remove("hidden");
    $("totp-uri").textContent = data.otpauth_uri;
    $("totp-backup").textContent = "Backup codes: " + (data.backup_codes || []).join(", ");
    setMsg($("totp-msg"), "Scan the URI, then confirm a code.", "ok");
  } catch (err) {
    setMsg($("totp-msg"), err.message, "err");
  }
});

$("btn-totp-confirm").addEventListener("click", async () => {
  try {
    await api("/api/v1/auth/mfa/confirm", {
      method: "POST",
      body: JSON.stringify({ code: $("totp-confirm").value.trim() }),
    });
    setMsg($("totp-msg"), "TOTP enabled.", "ok");
  } catch (err) {
    setMsg($("totp-msg"), err.message, "err");
  }
});

async function refreshPasskeys() {
  try {
    const data = await api("/api/v1/auth/webauthn/credentials");
    const list = $("cred-list");
    const creds = data.credentials || [];
    if (!creds.length) {
      list.innerHTML = "<li><span class='meta'>No passkeys yet</span></li>";
      return;
    }
    list.innerHTML = creds.map((c) => `
      <li>
        <span><strong>${escapeHtml(c.name || "Passkey")}</strong><br/><span class="meta">${escapeHtml(c.id)}</span></span>
        <button type="button" class="btn-secondary" data-del="${escapeHtml(c.id)}">Remove</button>
      </li>`).join("");
    list.querySelectorAll("[data-del]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        try {
          await api("/api/v1/auth/webauthn/credentials/" + encodeURIComponent(btn.dataset.del), { method: "DELETE" });
          refreshPasskeys();
        } catch (err) {
          setMsg($("passkey-msg"), err.message, "err");
        }
      });
    });
  } catch (err) {
    setMsg($("passkey-msg"), err.message, "err");
  }
}

function escapeHtml(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({ "&":"&amp;", "<":"&lt;", ">":"&gt;", '"':"&quot;", "'":"&#39;" }[c]));
}

$("btn-passkey-refresh").addEventListener("click", refreshPasskeys);

$("btn-passkey-add").addEventListener("click", async () => {
  if (!supportsPasskeys) {
    setMsg($("passkey-msg"), t("passkey_unavailable"), "err");
    return;
  }
  setMsg($("passkey-msg"), "Creating passkey…");
  try {
    const begin = await api("/api/v1/auth/webauthn/register/begin", { method: "POST", body: "{}" });
    const publicKey = reviveCreation(begin.options.publicKey);
    const cred = await navigator.credentials.create({ publicKey });
    const name = (await askPrompt(t("prompt_title"), { value: "This device", label: "Passkey" })) || "Passkey";
    await api("/api/v1/auth/webauthn/register/finish", {
      method: "POST",
      body: JSON.stringify({
        session_id: begin.session_id,
        name,
        credential: credentialToJSON(cred),
      }),
    });
    setMsg($("passkey-msg"), t("passkey_registered"), "ok");
    refreshPasskeys();
  } catch (err) {
    setMsg($("passkey-msg"), err.message, "err");
  }
});

/* —— Mail —— */
function mailFolderLabel(mb) {
  if (mb.name === "Scheduled") return mailImageText("Отложенные", "Snoozed");
  const role = mb.role || (["inbox", "sent", "drafts", "trash", "junk", "archive"].includes(mb.name?.toLowerCase()) ? mb.name.toLowerCase() : "");
  const name = role ? t("mail_folder_" + role) : mb.name;
  return name + (mb.shared ? " · " + (mb.owner_email || t("mail_shared")) : "");
}
function sortMailFolders(folders) {
  const rank = id => { const i = mailState.order.indexOf(id); return i < 0 ? 100000 : i; };
  return folders.sort((a,b) => {
    const inbox = m => !m.shared && (m.role === "inbox" || m.name === "INBOX");
    return Number(inbox(b))-Number(inbox(a)) || rank(a.id)-rank(b.id) || a.name.localeCompare(b.name);
  });
}
async function moveMailFolder(id, direction) {
  const folders = [...mailState.mailboxes];
  const i = folders.findIndex(m => m.id === id), j = i + direction;
  if (i < 1 || j < 1 || j >= folders.length) return;
  [folders[i], folders[j]] = [folders[j], folders[i]];
  await api("/api/v1/mail/mailboxes/order", {method:"PUT", body:JSON.stringify({order:folders.map(m=>m.id)})});
  await refreshMail();
}
async function createMailFolder() {
  const name = await askPrompt(t("note_folder_name"), {title:t("note_folder_new")});
  if (!name?.trim()) return;
  await api("/api/v1/mail/mailboxes", {method:"POST",body:JSON.stringify({name})});
  await refreshMail();
}
const mailFoldersDialog = document.createElement("dialog");
mailFoldersDialog.className = "mail-folders-dialog";
mailFoldersDialog.setAttribute("aria-labelledby", "mail-folders-dialog-title");
document.body.append(mailFoldersDialog);
function renderMailFolderManager() {
  mailFoldersDialog.innerHTML = `<div class="pane-head"><strong id="mail-folders-dialog-title">${t("mail_manage_folders")}</strong><button class="btn-secondary" data-close>${t("close")}</button></div>
    <p class="meta">${t("mail_folder_help")}</p><div class="mail-folder-manager">${mailState.mailboxes.map((m,i) => `<div class="mail-folder-manager-row"><span>${escapeHtml(mailFolderLabel(m))}</span><div>
    <button class="btn-secondary btn-sm" data-up="${m.id}" aria-label="${t("mail_folder_up")}" ${i<2?"disabled":""}>↑</button>
    <button class="btn-secondary btn-sm" data-down="${m.id}" aria-label="${t("mail_folder_down")}" ${i===0||i===mailState.mailboxes.length-1?"disabled":""}>↓</button>
    ${!m.system&&!m.shared ? `<button class="btn-secondary btn-sm" data-rename="${m.id}">${t("mail_folder_rename")}</button><button class="btn-secondary btn-sm" data-delete="${m.id}">${t("delete")}</button>` : `<span class="meta">${t(m.shared?"mail_shared":"mail_folder_system")}</span>`}
    </div></div>`).join("")}</div><button class="btn-spray" data-create>${t("note_folder_new")}</button><p class="meta" id="mail-folder-manager-error" role="alert"></p>`;
  mailFoldersDialog.querySelector("[data-close]").onclick=()=>mailFoldersDialog.close();
  mailFoldersDialog.querySelectorAll("[data-up],[data-down],[data-rename],[data-delete],[data-create]").forEach(btn=>btn.onclick=async()=>{
    try {
      if(btn.hasAttribute("data-create")) { mailFoldersDialog.close(); await createMailFolder(); }
      else if(btn.dataset.up) await moveMailFolder(btn.dataset.up,-1);
      else if(btn.dataset.down) await moveMailFolder(btn.dataset.down,1);
      else {
        const id=btn.dataset.rename||btn.dataset.delete;
        const mb=mailState.mailboxes.find(m=>m.id===id);
        // Temporarily close the native modal so shared confirmation controls can receive focus.
        mailFoldersDialog.close();
        if(btn.dataset.rename) {
          const name=await askPrompt(t("note_folder_name"),{value:mb.name,title:t("mail_folder_rename")});
          if(name?.trim()) await api("/api/v1/mail/mailboxes/"+encodeURIComponent(id),{method:"PATCH",body:JSON.stringify({name})});
        } else if(await askConfirm(t("mail_folder_delete_confirm").replace("{name}",mailFolderLabel(mb)),{danger:true})) {
          await api("/api/v1/mail/mailboxes/"+encodeURIComponent(id),{method:"DELETE"});
        }
        await refreshMail();
      }
      renderMailFolderManager();
      if(!mailFoldersDialog.open) mailFoldersDialog.showModal();
    } catch(err) {
      if(!mailFoldersDialog.open)mailFoldersDialog.showModal();
      document.getElementById("mail-folder-manager-error").textContent=err.message;
    }
  });
}
$("btn-mail-folders")?.addEventListener("click",async()=>{await refreshMail();renderMailFolderManager();mailFoldersDialog.showModal();});

let mailFolderSnapshot = "";
let mailRefreshBusy = false;
setInterval(async () => {
  if (!state.tokens?.access_token || document.hidden || $("app-mail")?.classList.contains("hidden") || mailFoldersDialog.open || mailRefreshBusy) return;
  mailRefreshBusy = true;
  try {
    const data = await api("/api/v1/mail/mailboxes");
    if (JSON.stringify(data) !== mailFolderSnapshot) await refreshMail();
  } catch (err) { console.warn("Mail refresh:", err.message); }
  finally { mailRefreshBusy = false; }
}, 15000);

async function refreshMail() {
  try {
    const data = await api("/api/v1/mail/mailboxes");
    mailFolderSnapshot = JSON.stringify(data);
    mailState.order = data.order || [];
    mailState.mailboxes = sortMailFolders(data.mailboxes || []);
    const list = $("mail-folder-list");
    if (!list) return;
    if (!mailState.mailboxes.some(m => m.id === mailState.mailboxID) && mailState.mailboxes.length) {
      const inbox = mailState.mailboxes.find((m) => m.name === "INBOX") || mailState.mailboxes[0];
      mailState.mailboxID = inbox.id;
      mailState.offset = 0;
    }
    list.innerHTML = mailState.mailboxes.map((mb) => `
      <li>
        <button type="button" class="folder-btn${mb.id === mailState.mailboxID ? " is-active" : ""}" data-mb="${escapeHtml(mb.id)}">
          <span class="workspace-folder-icon" aria-hidden="true">${workspaceFolderIcon(mb)}</span><span>${escapeHtml(mailFolderLabel(mb))}</span>
          <span class="workspace-folder-count" ${mb.unread ? "" : "hidden"}>${mb.unread || ""}</span>
        </button>
      </li>`).join("") || `<li class="meta">${t("empty_mailbox")}</li>`;
    list.querySelectorAll("[data-mb]").forEach((btn) => {
      btn.addEventListener("click", () => {
        mailState.mailboxID = btn.dataset.mb;
        mailState.messageID = "";
        mailState.searchQ = "";
        mailState.offset = 0;
        if (mobileWorkspace) {
          mailState.filter = "all";
          showMailReader(null);
        }
        if ($("mail-search")) $("mail-search").value = "";
        refreshMailMessages();
        list.querySelectorAll(".folder-btn").forEach((b) => b.classList.toggle("is-active", b.dataset.mb === mailState.mailboxID));
      });
    });
    await refreshMailMessages();
  } catch (err) {
    if ($("mail-folder-list")) $("mail-folder-list").innerHTML = `<li class="meta">${escapeHtml(err.message)}</li>`;
  }
}

function mailFromDisplay(from) {
  const s = String(from || "").trim();
  if (!s) return "—";
  const m = s.match(/^"?([^"<]+?)"?\s*<[^>]+>/);
  if (m) return m[1].trim();
  return s.replace(/^<|>$/g, "");
}

function mailDateShort(iso) {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return String(iso).slice(0, 16).replace("T", " ");
  const now = new Date();
  const sameDay = d.toDateString() === now.toDateString();
  if (sameDay) {
    return d.toLocaleTimeString(lang === "en" ? "en-GB" : "ru-RU", { hour: "2-digit", minute: "2-digit" });
  }
  const sameYear = d.getFullYear() === now.getFullYear();
  return d.toLocaleDateString(lang === "en" ? "en-GB" : "ru-RU", sameYear
    ? { day: "2-digit", month: "2-digit" }
    : { day: "2-digit", month: "2-digit", year: "numeric" });
}

function mailDateFull(iso) {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return String(iso);
  return d.toLocaleString(lang === "en" ? "en-GB" : "ru-RU", {
    day: "2-digit", month: "short", year: "numeric",
    hour: "2-digit", minute: "2-digit",
  });
}

async function refreshMailMessages() {
  const list = $("mail-msg-list");
  if (!list || !mailState.mailboxID) return;
  const mb = mailState.mailboxes.find((m) => m.id === mailState.mailboxID);
  const request=++mailState.request;
 const q = (mailState.searchQ || "").trim();
 renderMailQuickFilters();
 renderMailPagination(null, true);
  if ($("mail-folder-title")) {
    $("mail-folder-title").textContent = q ? (lang === "en" ? "Search" : "Поиск") : (mb ? mailFolderLabel(mb) : t("mail_folder_inbox"));
  }
  try {
    let data;
    if (q) {
      const params = new URLSearchParams({ q, limit: String(mailState.pageSize), offset: String(mailState.offset), sort: mailState.sort, order: mailState.sortOrder, filter: mailState.filter });
      data = await api("/api/v1/mail/search?" + params.toString());
    } else {
      data = await api("/api/v1/mail/mailboxes/" + encodeURIComponent(mailState.mailboxID) + "/messages?limit=" + mailState.pageSize + "&offset=" + mailState.offset + "&sort=" + mailState.sort + "&order=" + mailState.sortOrder + "&filter=" + mailState.filter);
    }
    if(request!==mailState.request)return;
 if(typeof data.total === "number" && data.total > 0 && mailState.offset >= data.total) {mailState.offset=Math.floor((data.total-1)/mailState.pageSize)*mailState.pageSize;return refreshMailMessages();}
 renderMailPagination(data);
 const msgs = data.messages || [];
    if (!msgs.length) {
      renderMailSelection([]);
      list.innerHTML = `<li class="msg-empty meta">${t(q ? "mail_search_empty" : "empty_mailbox")}</li>`;
      showMailReader(null);
      return;
    }
    list.innerHTML = msgs.map((m) => {
      const folder = q && m.mailbox_name
        ? `<span class="msg-folder meta">${escapeHtml(mailFolderLabel({name:m.mailbox_name}))}</span>`
        : "";
      const dateBits = [
        folder,
        m.has_attachments ? `<span class="mail-attachment-icon" role="img" aria-label="${lang==='en'?'Attachment':'Вложение'}" title="${lang==='en'?'Contains attachments':'Есть вложения'}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><path d="M14 2v6h6M8 13h8M8 17h6"/></svg></span>` : "",
        `<span class="msg-date-val">${escapeHtml(mailDateShort(m.internal_date))}</span>`,
      ].filter(Boolean).join("");
      return `<li data-mail-color="${escapeHtml(mailMessageColor(m))}">
        <button type="button" class="msg-item${!m.seen ? " unread" : ""}${m.id === mailState.messageID ? " is-active" : ""}${q ? " is-search" : ""}" data-msg="${escapeHtml(m.id)}" data-mailbox="${escapeHtml(m.mailbox_id || "")}" title="${escapeHtml((m.mailbox_name ? m.mailbox_name + " · " : "") + (m.from || ""))}">
          <span class="msg-flag" aria-hidden="true"></span><span class="mail-list-avatar" aria-hidden="true">${escapeHtml(accountInitials(mailFromDisplay(m.from), m.from))}</span>
          <span class="msg-from">${escapeHtml(mailFromDisplay(m.from))}</span>
          <span class="msg-subject">${escapeHtml(m.subject || "(no subject)")}${m.snippet ? `<span class="msg-snippet meta">${escapeHtml(m.snippet)}</span>` : ""}</span>
          <span class="msg-date">${dateBits}</span>
        </button>
      </li>`;
    }).join("");
    renderMailSelection(msgs);
    mountMailLabels(msgs);
    list.querySelectorAll("[data-msg]").forEach((btn) => {
      btn.addEventListener("click", () => {
        if (btn.dataset.mailbox) {
          mailState.mailboxID = btn.dataset.mailbox;
          document.querySelectorAll("#mail-folder-list .folder-btn").forEach((b) => {
            b.classList.toggle("is-active", b.dataset.mb === mailState.mailboxID);
          });
        }
        openMailMessage(btn.dataset.msg);
      });
      btn.addEventListener("dblclick", () => openMailModal(btn.dataset.msg));
    });
    if (mailState.messageID) openMailMessage(mailState.messageID);
    else showMailReader(null);
  } catch (err) {
    if(request!==mailState.request)return;
 renderMailPagination(null);
 list.innerHTML = `<li class="msg-empty meta">${escapeHtml(err.message)}</li>`;
  }
}

// Read the inert, script-blocked document from the parent to size the full
// message. Scripts stay disabled both by sandbox and the message CSP.
function sizeMailContentFrame(frame) {
  let observer, pending;
  const cleanup = () => { observer?.disconnect(); cancelAnimationFrame(pending); };
  frame._mailResizeCleanup = cleanup;
  frame.addEventListener("load", () => {
    cleanup();
    try {
      const doc = frame.contentDocument;
      if (!doc?.body) return;
      const resize = () => {
        if (!frame.isConnected) return;
        const natural = Math.ceil(Math.max(doc.body.scrollHeight, doc.body.getBoundingClientRect().height));
        const height = Math.min(500000, Math.max(1, natural + 2));
        if (Math.abs(parseFloat(frame.style.height || "0") - height) > 1) frame.style.height = height + "px";
        doc.documentElement.style.setProperty("overflow-y", natural > 500000 ? "auto" : "hidden", "important");
      };
      const schedule = () => { cancelAnimationFrame(pending); pending = requestAnimationFrame(resize); };
      observer = new ResizeObserver(schedule);
      observer.observe(doc.body);
      doc.fonts?.ready.then(schedule);
      schedule();
    } catch { /* A followed external link cannot be measured across origins. */ }
  });
}

function showMailReader(msg) {
  const empty = $("mail-empty");
  const reader = $("mail-reader");
  if (!empty || !reader) return;
  if (!msg) {
    empty.classList.remove("hidden");
    reader.classList.add("hidden");
    const content = $("mail-body");
    content?.querySelectorAll("iframe").forEach(frame => frame._mailResizeCleanup?.());
    content?.replaceChildren();
    reader.querySelector(".workspace-reader-footer")?.replaceChildren();
    setMobilePane("list");
    return;
  }
  empty.classList.add("hidden");
  reader.classList.remove("hidden");
  setMobilePane("read");
  $("mail-subject").textContent = msg.subject || "(no subject)";
  if ($("mail-from")) $("mail-from").textContent = msg.sender ? mailImageText(msg.sender+" от имени "+msg.from,msg.sender+" on behalf of "+msg.from) : msg.from || "—";
  renderSenderAvatar(msg.from);
  if ($("mail-to")) $("mail-to").textContent = msg.to || "—";
  if ($("mail-date")) $("mail-date").textContent = mailDateFull(msg.date || msg.internal_date);
  renderMailActions(msg);
  const body = $("mail-body");
  body.querySelectorAll("iframe").forEach(frame => frame._mailResizeCleanup?.());
  body.replaceChildren();
  if (renderMailSMIME(msg, body)) return;
  if (msg.attachments?.length) {
    const attachments = document.createElement("div");
    attachments.className = "mail-attachments";
    for (const attachment of msg.attachments) {
      const button = document.createElement("button");
      button.type = "button";
      button.className = "btn-secondary btn-sm";
      button.className = "workspace-attachment-card";
      const icon=document.createElement("span");icon.className="workspace-attachment-type";icon.textContent=(attachment.filename.split('.').pop()||'FILE').slice(0,4).toUpperCase();
      const info=document.createElement("span");info.className="workspace-attachment-info";const name=document.createElement("strong");name.textContent=attachment.filename;const size=document.createElement("small");size.textContent=fmtBytes(attachment.size);info.append(name,size);button.append(icon,info);
      button.setAttribute("aria-label",mailImageText("Открыть вложение: ","Open attachment: ")+attachment.filename);
      button.addEventListener("click", () => {
        if (msg.smime_open && Object.hasOwn(msg.attachment_data || {}, attachment.id)) {
          downloadDecryptedAttachment(msg.attachment_data[attachment.id], attachment.filename);
          return;
        }
        openDocumentPreview({
          url: "/api/v1/mail/messages/" + encodeURIComponent(msg.id) + "/attachments/" + encodeURIComponent(attachment.id),
          name: attachment.filename, size: attachment.size
        });
      });
      attachments.append(button);
    }
    body.append(attachments);
  }
  if (msg.html) {
    const frame = document.createElement("iframe");
    frame.className = "mail-content-frame";
    frame.title = msg.subject || "Письмо";
    frame.setAttribute("sandbox", "allow-same-origin allow-popups allow-popups-to-escape-sandbox");
    sizeMailContentFrame(frame);
    frame.referrerPolicy = "no-referrer";
    const render = (externalImages) => {
      const documentHTML = msg.smime_open
        ? document.implementation.createHTMLDocument("")
        : new DOMParser().parseFromString(msg.html, "text/html");
      let content = documentHTML;
      if (msg.smime_open) {
        const inert = document.createElement("template");
        inert.innerHTML = msg.html;
        content = inert.content;
      }
      content.querySelectorAll("script,iframe,object,embed,form,input,button,textarea,select,meta,base,link,svg,math").forEach(element => element.remove());
      content.querySelectorAll("*").forEach(element => {
        for (const attribute of [...element.attributes]) {
          const name = attribute.name.toLowerCase();
          if (name.startsWith("on") || ["srcdoc", "formaction", "ping"].includes(name) ||
              msg.smime_open && (["srcset", "background", "poster"].includes(name) ||
                name === "src" && !/^data:image\/(?:png|jpeg|gif|webp);base64,/i.test(attribute.value))) {
            element.removeAttribute(attribute.name);
          }
        }
        if (element.tagName === "A") {
          const href = element.getAttribute("href") || "";
          if (!/^(https?:|mailto:|#)/i.test(href.trim())) element.removeAttribute("href");
          element.setAttribute("target", "_blank"); element.setAttribute("rel", "noopener noreferrer");
        }
      });
      const policy = documentHTML.createElement("meta");
      policy.httpEquiv = "Content-Security-Policy";
      policy.content = "default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src data:" + (externalImages ? " https: http:" : "") + "; font-src data:; form-action 'none'; base-uri 'none'";
      documentHTML.head.prepend(policy);
      const styles = documentHTML.createElement("style");
      styles.textContent = "html{overflow-x:auto!important}html,body{height:auto!important;min-height:0!important}body{margin:0!important;font:14px/1.65 Arial,Helvetica,sans-serif;overflow-wrap:anywhere;white-space:normal!important}body *{box-sizing:border-box;max-width:100%!important}img,video{height:auto!important}table{table-layout:auto}pre{white-space:pre-wrap!important;overflow-wrap:anywhere}body{min-width:0!important;width:auto!important}";
      documentHTML.head.append(styles);
      if (msg.smime_open) documentHTML.body.append(content);
      frame.srcdoc = "<!doctype html>" + documentHTML.documentElement.outerHTML;
    };
    const sender = msg.sender_email || "";
    const allowed = !msg.smime_open && (mailImagePreferences.mode === "always" || !!sender && (mailImagePreferences.senders || []).includes(sender));
    render(allowed);
    if (!msg.smime_open && !allowed && /<img[^>]+src=[\"\']?https?:/i.test(msg.html || "")) {
      const choices = document.createElement("div"); choices.className = "mail-image-controls";
      const status = document.createElement("span");status.className = "meta";status.textContent = mailImageText("Внешние изображения заблокированы", "External images are blocked");
      choices.append(status);
      for (const [action, label] of [["once",mailImageText("Загрузить изображения", "Load images")],["sender",mailImageText("Всегда от этого отправителя", "Always from this sender")],["always",mailImageText("Всегда загружать изображения", "Always load images")]]) {
        if (action === "sender" && !sender) continue;
        const button = document.createElement("button");button.type = "button";button.className = "btn-secondary btn-sm";button.textContent = label;
        button.addEventListener("click", async () => {
          const buttons = [...choices.querySelectorAll("button")]; buttons.forEach(item => item.disabled = true);
          try {
            if (action === "always") await saveMailImagePreferences({...mailImagePreferences,mode:"always"});
            if (action === "sender") await saveMailImagePreferences({...mailImagePreferences,senders:[...new Set([...(mailImagePreferences.senders || []),sender])]});
            render(true);choices.remove();
          } catch (error) {status.textContent = error.message;buttons.forEach(item => item.disabled = false);}
        });
        choices.append(button);
      }
      body.append(choices);
    }
    body.append(frame);
  } else {
    const text = document.createElement("div");
    text.className = "mail-plain-text";
    text.textContent = msg.text || "";
    body.append(text);
  }
  const attachmentCards=body.querySelector(".mail-attachments");if(attachmentCards)body.append(attachmentCards);
}

async function openMailMessage(id) {
  mailState.messageID = id;
  const session = state.me?.id;
  try {
    const msg = await api("/api/v1/mail/messages/" + encodeURIComponent(id));
    await refreshMailImagePreferences();
    if (mailState.messageID !== id || state.me?.id !== session) return;
    showMailReader(msg);
    if (mobileWorkspace) {
      document.dispatchEvent(new Event("tayga:workspace-notices"));
      window.TaygaOfflineMail?.remember(msg);
    }
    document.querySelectorAll(".msg-item").forEach((el) => {
      el.classList.toggle("is-active", el.dataset.msg === id);
      if (el.dataset.msg === id) el.classList.remove("unread");
    });
  } catch (err) {
    showMailReader(null);
    if ($("mail-empty")) $("mail-empty").textContent = err.message;
  }
}

$("btn-mail-refresh")?.addEventListener("click", () => refreshMail());
let mailSearchTimer = null;
$("mail-search")?.addEventListener("input", () => {
  clearTimeout(mailSearchTimer);
  mailSearchTimer = setTimeout(() => {
    mailState.searchQ = $("mail-search")?.value || "";
    mailState.offset = 0;
    mailState.messageID = "";
    refreshMailMessages();
  }, 280);
});
$("mail-search")?.addEventListener("keydown", (e) => {
  if (e.key === "Escape") {
    $("mail-search").value = "";
    mailState.searchQ = "";
        mailState.offset = 0;
    refreshMailMessages();
  }
});
$("btn-mail-archive")?.addEventListener("click", async () => {
  if (!mailState.messageID) return;
  try {
    await api("/api/v1/mail/messages/" + encodeURIComponent(mailState.messageID) + "/archive", { method: "POST" });
    mailState.messageID = "";
    await refreshMail();
  } catch (err) {
    askAlert(err.message);
  }
});
function composeBodyEl() {
  if (typeof composeRichEditor !== "undefined" && composeRichEditor) return composeRichEditor.ui.getEditableElement();
  return $("compose-body");
}

function setComposeBody(htmlOrText, asHTML) {
  const plain = document.createElement('div');
  if (!asHTML) for (const line of String(htmlOrText || '').split('\n')) { const p = document.createElement('p'); p.textContent = line; plain.append(p); }
  const editorHTML = asHTML ? (htmlOrText || '') : plain.innerHTML;
  if (typeof composeRichPendingHTML !== 'undefined') composeRichPendingHTML = editorHTML;
  if (typeof composeRichEditor !== 'undefined' && composeRichEditor) { composeRichEditor.setData(editorHTML); composeRichPendingHTML = null; return; }
  const el = composeBodyEl();
  if (!el) return;
  if (el.isContentEditable) {
    if (asHTML) {
      el.innerHTML = htmlOrText || "";
    } else {
      el.textContent = "";
      const text = String(htmlOrText || "");
      text.split(/\n/).forEach((line, i) => {
        if (i) el.appendChild(document.createElement("br"));
        el.appendChild(document.createTextNode(line));
      });
    }
    return;
  }
  el.value = htmlOrText || "";
}

function getComposeHTML() {
  if (typeof composeRichEditor !== 'undefined' && composeRichEditor) return composeRichEditor.getData();
  const el = composeBodyEl();
  if (!el) return "";
  if (el.isContentEditable) return (el.innerHTML || "").trim();
  return "";
}

function mutateComposeHTML(update) {
  const fragment = document.createElement('div'); fragment.innerHTML = getComposeHTML();
  update(fragment); setComposeBody(fragment.innerHTML, true);
}
function getComposeText() {
  const el = composeBodyEl();
  if (!el) return "";
  if (el.tagName !== "TEXTAREA") {
    const tmp = document.createElement("div");
    tmp.innerHTML = getComposeHTML();
    tmp.querySelectorAll("a[href]").forEach(link=>{if(link.textContent!==link.getAttribute("href"))link.append(document.createTextNode(" ("+link.getAttribute("href")+")"))});
    tmp.querySelectorAll("br").forEach((br) => br.replaceWith("\n"));
    tmp.querySelectorAll("div, p, li, blockquote").forEach((n) => {
      n.prepend(document.createTextNode("\n"));
      n.append(document.createTextNode("\n"));
    });
    return (tmp.textContent || "").replace(/\n{3,}/g, "\n\n").trim();
  }
  return el.value || "";
}

let composeSenderEpoch=0;
async function loadComposeSenders(preferred='') {
 const select=$('compose-from');if(!select)return;
 const epoch=++composeSenderEpoch,userID=state.me?.id,primary=state.me?.email||'';
 const add=(address,mode='send_as')=>{const option=document.createElement('option');option.value=address;option.dataset.senderMode=mode;option.textContent=mode==='on_behalf'?mailImageText(state.me.email+' от имени '+address,state.me.email+' on behalf of '+address):address;select.append(option)};
 select.replaceChildren();if(primary)add(primary);select.disabled=true;renderComposeAttachments();
 try{
  const data=await api('/api/v1/mail/senders');
  if(epoch!==composeSenderEpoch||state.me?.id!==userID)return;
  select.replaceChildren();if(data.identities){for(const identity of data.identities)add(identity.email,identity.mode);}else{for(const address of data.addresses||[])add(address);}
  const preferredOption=[...select.options].find(option=>option.value===preferred);select.selectedIndex=preferredOption?preferredOption.index:0;
 }catch(error){if(epoch===composeSenderEpoch&&state.me?.id===userID)setMsg($('compose-msg'),mailImageText('Не удалось загрузить адреса отправителя. Повторно откройте окно письма.','Could not load sender addresses. Reopen the compose window.'),'err');}
 finally{if(epoch===composeSenderEpoch&&state.me?.id===userID)select.disabled=false;renderComposeAttachments();}
}

function openCompose({ to = "", cc = "", from = "", subject = "", body = "", bodyHTML = "", smimeMode = "" } = {}) {
  if (composeAttachments.sending) return;
  resetComposeAttachments();
  $("compose-backdrop")?.classList.remove("hidden");
  resetComposeSMIME(smimeMode);
  if ($("compose-to")) $("compose-to").value = to;
 ensureComposeCC();
 if ($("compose-cc")) $("compose-cc").value = cc;
  if ($("compose-subject")) $("compose-subject").value = subject;
  if (bodyHTML) setComposeBody(bodyHTML, true);
  else setComposeBody(body, false);
  const signatureEnabled=to||body||bodyHTML?signatureState.replies:signatureState.new_messages;
  if(signatureEnabled&&signatureState.text) {const block=document.createElement("p");block.dataset.mailSignature="true";for(const line of ("-- \n"+signatureState.text).split("\n")){if(block.childNodes.length)block.append(document.createElement("br"));block.append(document.createTextNode(line));}mutateComposeHTML(surface=>{if(body||bodyHTML)surface.prepend(block);else surface.append(block);});}
  const surface = composeBodyEl();
  if (surface?.dataset) surface.dataset.placeholder = t("body");
  setMsg($("compose-msg"), "");
  loadComposeSenders(from);
  if (typeof ensureComposeRichEditor === "function") ensureComposeRichEditor().catch(()=>{});
  surface?.focus?.();
}

$("compose-rte-toolbar")?.addEventListener("click", async (e) => {
  const btn = e.target.closest("button[data-cmd]");
  if (!btn) return;
  e.preventDefault();
  const cmd = btn.dataset.cmd;
  const surface = composeBodyEl();
  surface?.focus?.();
  if (cmd === "createLink") {
    const url = await askPrompt("URL", { value: "https://" });
    if (!url) return;
    surface?.focus?.();
    document.execCommand("createLink", false, url);
    return;
  }
  if (cmd === "formatBlock") {
    document.execCommand("formatBlock", false, btn.dataset.value || "p");
    return;
  }
  document.execCommand(cmd, false, btn.dataset.value || null);
});

$("btn-compose")?.addEventListener("click", () => openCompose());
$("btn-compose-close")?.addEventListener("click", () => $("compose-backdrop")?.classList.add("hidden"));
$("compose-backdrop")?.addEventListener("click", (e) => {
  if (e.target === $("compose-backdrop")) $("compose-backdrop").classList.add("hidden");
});
async function submitComposeMessage(sendAt = null) {
  if (typeof mailEditorPending === "function" && (composeRichEditorBoot || mailEditorPending(composeRichEditor))) return;
  if (composeAttachments.sending || $("compose-from")?.disabled || composeAttachments.entries.some(item=>item.status!=="ready")) return;
  composeAttachments.sending = true;
  renderComposeAttachments();
  const to = ($("compose-to").value || "").split(/[,;]/).map((s) => s.trim()).filter(Boolean);
  setMsg($("compose-msg"), "…");
  try {
    if (sendAt && composeAttachments.entries.some(item => item.share && new Date(item.share.expires_at) <= sendAt)) {
      throw new Error(mailImageText("Срок действия ссылки на вложение истекает до отправки.", "An attachment link expires before the scheduled send."));
    }
    await prepareComposeAttachments();
    const protection = await composeSMIMEOptions();
    const text = getComposeText(), html = getComposeHTML();
    const attachments = composeAttachments.entries.filter(item=>!item.share).map(item=>item.ref);
    const payload = {
      from: $("compose-from")?.value || state.me?.email || "",
      sender_mode: $("compose-from")?.selectedOptions[0]?.dataset.senderMode || "send_as",
      to,
      cc: ($("compose-cc")?.value || "").split(/[,;]/).map(value=>value.trim()).filter(Boolean),
      subject: $("compose-subject").value,
      attachments,
      text,
    };
    if (html && /<[a-z][\s\S]*>/i.test(html)) payload.html = html;
    if (protection) payload.smime = protection;
    if (sendAt) payload.send_at = sendAt.toISOString();
    await api("/api/v1/mail/send", {
      method: "POST",
      body: JSON.stringify(payload),
    });
    setMsg($("compose-msg"), "OK", "ok");
    resetComposeAttachments();
    $("compose-backdrop")?.classList.add("hidden");
    refreshMail();
  } catch (err) {
    setMsg($("compose-msg"), err.message, "err");
  } finally {
    composeAttachments.sending = false;
    renderComposeAttachments();
  }
}
$("btn-compose-send")?.addEventListener("click", () => submitComposeMessage());
$("btn-compose-schedule")?.addEventListener("click", async () => {
  const identity = state.me?.id;
  const sendAt = await mailScheduleTime(mailImageText("Отправить позже", "Send later"));
  if (sendAt && state.me?.id === identity && !$("compose-backdrop")?.classList.contains("hidden")) {
    await submitComposeMessage(sendAt);
  }
});
$("btn-mail-delete")?.addEventListener("click", async () => {
  if (!mailState.messageID || !await askConfirm(t("delete_confirm"), { danger: true })) return;
  try {
    await api("/api/v1/mail/messages/" + encodeURIComponent(mailState.messageID), { method: "DELETE" });
    mailState.messageID = "";
    refreshMailMessages();
  } catch (err) {
    if ($("mail-empty")) $("mail-empty").textContent = err.message;
  }
});

/* —— Calendar —— */
function calLocale() {
  return lang === "en" ? "en-GB" : "ru-RU";
}

function fmtCalWhen(v) {
  if (!v) return "—";
  const d = new Date(v);
  if (Number.isNaN(d.getTime())) return String(v);
  return d.toLocaleString(calLocale(), {
    day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit",
  });
}

function fmtCalShort(v) {
  if (!v) return "—";
  const d = new Date(v);
  if (Number.isNaN(d.getTime())) return String(v).slice(5, 16);
  return d.toLocaleString(calLocale(), {
    day: "2-digit", month: "2-digit", year: "numeric", hour: "2-digit", minute: "2-digit",
  });
}

function fmtCalTime(v) {
  if (!v) return "";
  const d = new Date(v);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString(calLocale(), { hour: "2-digit", minute: "2-digit" });
}

function localInputToISO(v) {
  if (!v) return "";
  const d = new Date(v);
  if (Number.isNaN(d.getTime())) return v;
  return d.toISOString();
}

function calendarLocalInput(value) {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return calDayKey(date) + "T" + String(date.getHours()).padStart(2, "0") + ":" + String(date.getMinutes()).padStart(2, "0");
}

function calDayKey(d) {
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, "0");
  const day = String(d.getDate()).padStart(2, "0");
  return `${y}-${m}-${day}`;
}

function calEventDayKey(ev) {
  if (!ev?.start) return "";
  if (ev.all_day) return String(ev.start).slice(0,10);
  const d = new Date(ev.start);
  if (Number.isNaN(d.getTime())) return String(ev.start).slice(0, 10);
  return calDayKey(d);
}

function calEventOccursOnDay(ev,day) {
  if(!ev?.start) return false;
  if(ev.all_day) return String(ev.start).slice(0,10)<=day && String(ev.end || ev.start).slice(0,10)>day;
  const from=new Date(day+'T00:00');
  const to=new Date(from);to.setDate(to.getDate()+1);
  const start=new Date(ev.start),end=new Date(ev.end || ev.start);
  return start<to && (end>from || +start===+end && start>=from);
}

function fmtCalEventWhen(ev,value) {
  return ev.all_day ? new Date(value).toLocaleDateString(calLocale(),{timeZone:'UTC',day:'numeric',month:'short',year:'numeric'}) : fmtCalWhen(value);
}

function calMonthStart(d) {
  return new Date(d.getFullYear(), d.getMonth(), 1);
}

function showCalCompose(open) {
 if($('form-cal-event')?.dataset.saving==='true')return;
 if(open){calState.editingEvent=null;const form=$('form-cal-event');if(form)form.dataset.editorUser=state.me?.id || '';}
 if(open && $("cal-location")){delete $("cal-location").dataset.geo;$("cal-location").dispatchEvent(new Event("input"));}
  const dialog=mountCalendarEditor();
 if(dialog){if(open&&!dialog.open)dialog.showModal();if(!open&&dialog.open)dialog.close()}
 syncEventCalendarChoice();
  if (open) {
    $("cal-create-video").checked = false;
    $("cal-video-option").hidden = !state.me?.can_create_tayga_meeting;
    $("cal-video-guests").checked = false;
    $("cal-video-guest-option").hidden = true;
    const title=$('event-editor-title');if(title){title.removeAttribute('data-i18n');title.textContent=t('new_event');}
    if($('event-calendar-choice'))$('event-calendar-choice').disabled=false;
    setMsg($("cal-msg"), "");
    mountNewEventRecurrence();
    calState.attendees = [];
    renderCalAttendeeChips();
    const fb = $("cal-freebusy");
    if (fb) fb.innerHTML = "";
    if ($("cal-files")) $("cal-files").value = "";
    if ($("cal-file-list")) $("cal-file-list").innerHTML = "";
    loadCalResourceOptions();
    if (calState.selectedDay && $("cal-start") && !$("cal-start").value) {
      $("cal-start").value = calState.selectedDay + "T10:00";
      $("cal-end").value = calState.selectedDay + "T11:00";
    }
    $("cal-summary")?.focus();
  }
}

async function uploadCalAttachment(eventID, file) {
  const fd = new FormData();
  fd.append("file", file, file.name);
  const headers = {};
  if (state.tokens?.access_token) headers.Authorization = "Bearer " + state.tokens.access_token;
  const res = await fetch("/api/v1/calendar/events/" + encodeURIComponent(eventID) + "/attachments", {
    method: "POST",
    headers,
    body: fd,
  });
  const text = await res.text();
  let data;
  try { data = JSON.parse(text); } catch { data = { error: text }; }
  if (!res.ok) throw new Error(data.error || ("HTTP " + res.status));
  return data;
}

function renderCalReadAttachments(atts) {
  const row = $("cal-read-attach-row");
  const dd = $("cal-read-attachments");
  const upload = $("cal-attach-upload");
  if (!row || !dd) return;
  atts = atts || [];
  if (!atts.length) {
    row.classList.add("hidden");
    dd.innerHTML = "";
  } else {
    row.classList.remove("hidden");
    dd.innerHTML = atts.map((a) => {
      const size = a.size != null ? ` · ${fmtBytes(a.size)}` : "";
      return `<div class="cal-attach-item">
        <button type="button" class="btn-secondary btn-sm" data-att-dl="${escapeHtml(a.id)}" data-name="${escapeHtml(a.filename || "file")}">${escapeHtml(a.filename || "file")}</button>
        <span class="meta">${escapeHtml(a.content_type || "")}${size}</span>
        ${a.read_only ? "" : `<button type="button" class="btn-secondary btn-sm" data-att-del="${escapeHtml(a.id)}">${escapeHtml(t("cal_attach_delete"))}</button>`}
      </div>`;
    }).join("");
    dd.querySelectorAll("[data-att-dl]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        try {
          if(documentPreviewType(btn.dataset.name)){await openDocumentPreview({url:"/api/v1/calendar/attachments/"+encodeURIComponent(btn.dataset.attDl),name:btn.dataset.name,size:atts.find(a=>a.id===btn.dataset.attDl)?.size});return;}
          const headers = {};
          if (state.tokens?.access_token) headers.Authorization = "Bearer " + state.tokens.access_token;
          const res = await fetch("/api/v1/calendar/attachments/" + encodeURIComponent(btn.dataset.attDl), { headers });
          if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error || res.statusText);
          const blob = await res.blob();
          const url = URL.createObjectURL(blob);
          const a = document.createElement("a");
          a.href = url;
          a.download = btn.dataset.name || "file";
          a.click();
          URL.revokeObjectURL(url);
        } catch (err) {
          setMsg($("cal-msg"), err.message, "err");
        }
      });
    });
    dd.querySelectorAll("[data-att-del]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        if (!await askConfirm(t("cal_attach_delete") + "?", { danger: true })) return;
        try {
          await api("/api/v1/calendar/attachments/" + encodeURIComponent(btn.dataset.attDel), { method: "DELETE" });
          if (calState.eventID) openCalEvent(calState.eventID);
        } catch (err) {
          setMsg($("cal-msg"), err.message, "err");
        }
      });
    });
  }
  if (upload) upload.classList.toggle("hidden", !calState.eventID);
}

async function loadCalResourceOptions() {
  const sel = $("cal-resource-select");
  if (!sel) return;
  try {
    const data = await api("/api/v1/calendar/resources");
    calState.resources = data.resources || [];
    sel.innerHTML = `<option value="">—</option>` + calState.resources.map((r) => {
      const label = (r.display_name || r.local_part) + " · " + r.kind + (r.capacity ? " (" + r.capacity + ")" : "");
      return `<option value="${escapeHtml(r.email)}" data-kind="resource" data-name="${escapeHtml(r.display_name || "")}">${escapeHtml(label)}</option>`;
    }).join("");
  } catch {
    calState.resources = [];
    sel.innerHTML = `<option value="">—</option>`;
  }
}

function partstatLabel(ps) {
  const u = String(ps || "NEEDS-ACTION").toUpperCase();
  if (u === "ACCEPTED") return t("cal_partstat_accepted");
  if (u === "DECLINED") return t("cal_partstat_declined");
  if (u === "TENTATIVE") return t("cal_partstat_tentative");
  return t("cal_partstat_needs");
}

function partstatBadge(ps) {
  const status = String(ps || "NEEDS-ACTION").toUpperCase();
  const kind = status === "ACCEPTED" ? "accepted" : status === "DECLINED" ? "declined" : "pending";
  const icon = kind === "accepted" ? "check" : kind === "declined" ? "close" : "question";
  const label = escapeHtml(partstatLabel(status));
  return `<span class="cal-partstat-icon is-${kind}" role="img" aria-label="${label}" title="${label}">${designIcon(icon)}</span>`;
}

function renderCalAttendeeChips() {
  const host = $("cal-attendee-chips");
  if (!host) return;
  host.innerHTML = calState.attendees.map((a, i) => {
    const tag = a.kind === "resource" ? ` <em class="meta">(${escapeHtml(t("cal_resources"))})</em>` : "";
    const label = a.name ? `${a.name} <${a.email}>` : a.email;
    return `<li class="cal-chip"><span>${escapeHtml(label)}${tag}</span>`
      + `<button type="button" class="cal-chip-x" data-att-i="${i}" aria-label="remove">×</button></li>`;
  }).join("");
  host.querySelectorAll("[data-att-i]").forEach((btn) => {
    btn.addEventListener("click", () => {
      calState.attendees.splice(Number(btn.dataset.attI), 1);
      renderCalAttendeeChips();
    });
  });
}

function addCalAttendee(email, opts = {}) {
  email = String(email || "").trim().toLowerCase();
  if (!email.includes("@")) return;
  if (calState.attendees.some((a) => a.email === email)) return;
  calState.attendees.push({
    email,
    name: opts.name || "",
    kind: opts.kind || "individual",
  });
  renderCalAttendeeChips();
}

function addCalAttendeesFromInput() {
  const input = $("cal-attendee-input");
  if (!input) return;
  const raw = String(input.value || "");
  const parts = raw.split(/[,;\s]+/).map((s) => s.trim().toLowerCase()).filter(Boolean);
  for (const email of parts) {
    addCalAttendee(email);
  }
  input.value = "";
}

async function loadCalFreeBusy() {
  const host = $("cal-freebusy");
  if (!host) return;
  if (!calState.attendees.length) {
    host.innerHTML = `<p class="meta">${escapeHtml(t("cal_attendees_hint"))}</p>`;
    return;
  }
  const start = localInputToISO($("cal-start")?.value || "");
  const end = localInputToISO($("cal-end")?.value || "");
  if (!start || !end) {
    host.innerHTML = `<p class="meta">${escapeHtml(t("col_start"))} / ${escapeHtml(t("col_end"))}</p>`;
    return;
  }
  host.innerHTML = "…";
  try {
    const emails = calState.attendees.map((a) => a.email).join(",");
    const q = new URLSearchParams({ emails, from: start, to: end });
    const data = await api("/api/v1/calendar/freebusy?" + q.toString());
    const users = data.users || [];
    host.innerHTML = users.map((u) => {
      let status = t("cal_freebusy_unknown");
      let cls = "is-unknown";
      if (u.available === "local") {
        const busy = (u.busy || []).length > 0;
        status = busy ? t("cal_freebusy_busy") : t("cal_freebusy_free");
        cls = busy ? "is-busy" : "is-free";
      }
      const intervals = (u.busy || []).map((b) => {
        const a = fmtCalWhen(b.start);
        const e = fmtCalWhen(b.end);
        return `<span class="cal-fb-slot">${escapeHtml(a)}–${escapeHtml(e)}</span>`;
      }).join(" ");
      const label = u.display_name ? `${u.display_name} <${u.email}>` : u.email;
      const typeTag = u.type === "resource" ? ` · ${escapeHtml(t("cal_resources"))}` : "";
      return `<div class="cal-fb-row ${cls}"><strong>${escapeHtml(label)}</strong>`
        + `<span class="cal-fb-status">${escapeHtml(status)}${typeTag}</span>${intervals}</div>`;
    }).join("") || `<p class="meta">${escapeHtml(t("cal_freebusy_unknown"))}</p>`;
  } catch (err) {
    host.innerHTML = `<p class="msg err">${escapeHtml(err.message)}</p>`;
  }
}

async function refreshCalInvites() {
  const list = $("cal-invite-list");
  if (!list) return;
  const userID = state.me?.id;
  const request = calState.inboxRequest = (calState.inboxRequest || 0) + 1;
  setMsg($('cal-invite-msg'), '', '');
  try {
    const data = await api("/api/v1/calendar/invites?all=1");
    if (state.me?.id !== userID || request !== calState.inboxRequest) return;
    calState.invites = data.invites || [];
    calState.proposals = data.proposals || [];
    updateCalInviteBadge();
    const needsReply = inv => !inv.cancelled && inv.can_reply !== false && ['NEEDS-ACTION', 'TENTATIVE'].includes(String(inv.partstat || 'NEEDS-ACTION').toUpperCase());
    const filter = calState.inboxFilter || 'pending';
    const invites = calState.invites.filter(inv => filter === 'all' || (filter === 'pending' ? needsReply(inv) : !needsReply(inv)));
    $('cal-inbox-filters')?.querySelectorAll('[data-inbox-filter]').forEach(button => button.setAttribute('aria-pressed', String(button.dataset.inboxFilter === filter)));
    const visibleProposals = filter === 'history' ? [] : calState.proposals;
    if (!invites.length && !visibleProposals.length) {
      if (!$("cal-invites-backdrop").classList.contains("hidden")) $("btn-cal-invites-close").focus();
      list.innerHTML = `<li class="meta msg-empty">${escapeHtml(filter === "pending" ? t("cal_invites_empty") : t("cal_inbox_history_empty"))}</li>`;
      return;
    }
    const proposals = visibleProposals.map(proposal => `<li class="cal-invite-item cal-proposal-item">
      <div class="cal-invite-main">
        <span class="meta">${escapeHtml(mailImageText('Предложение нового времени', 'New time proposal'))}</span>
        <strong>${escapeHtml(proposal.summary || '—')}</strong>
        <span class="meta">${escapeHtml(proposal.attendee)}</span>
        <span>${escapeHtml(mailImageText('Сейчас: ', 'Current: ') + fmtCalWhen(proposal.start) + ' — ' + fmtCalWhen(proposal.end))}</span>
        <strong>${escapeHtml(mailImageText('Предложено: ', 'Proposed: ') + fmtCalWhen(proposal.proposed_start) + ' — ' + fmtCalWhen(proposal.proposed_end))}</strong>
        ${proposal.recurrence_id ? `<span class="meta">${escapeHtml(mailImageText('Изменится только это повторение. Остальные даты сохранятся.', 'Only this occurrence will change. Other dates stay unchanged.'))}</span>` : proposal.recurring ? `<span class="meta">${escapeHtml(mailImageText('Повторяющаяся встреча: изменится основное время серии.', 'Recurring meeting: the master series time will change.'))}</span>` : ''}
      </div>
      <div class="cal-invite-actions">
          <button type="button" class="btn-spray btn-sm" data-proposal-act="accept" data-key="${escapeHtml(proposal.key || proposal.id)}">${escapeHtml(mailImageText('Принять время', 'Accept time'))}</button>
          <button type="button" class="btn-secondary btn-sm" data-proposal-act="decline" data-key="${escapeHtml(proposal.key || proposal.id)}">${escapeHtml(t('cal_decline'))}</button>
      </div>
    </li>`).join('');
    list.innerHTML = proposals + invites.map((inv) => {
      const when = inv.start ? fmtCalWhen(inv.start) + (inv.end ? " — " + fmtCalWhen(inv.end) : "") : "";
      const org = inv.organizer?.email || "";
      const hi = inv.id === calState.highlightInvite ? " is-active" : "";
      return `<li class="cal-invite-item${hi}" data-invite="${escapeHtml(inv.id)}">
        <div class="cal-invite-main">
          <strong>${escapeHtml(inv.summary || "—")}</strong>
          <span class="cal-invite-status">${escapeHtml(inv.cancelled ? t('cal_inbox_cancelled') : partstatLabel(inv.partstat))}</span>
          <span class="meta">${escapeHtml(org)}</span>
          <span>${escapeHtml(when)}</span>
          ${inv.location ? `<span class="meta">${escapeHtml(inv.location)}</span>` : ''}
          ${inv.recurring ? `<span class="meta">${escapeHtml(t('cal_inbox_series'))}</span>` : ''}
        </div>
        <div class="cal-invite-actions">
          ${inv.calendar_object_id ? `<button type="button" class="btn-secondary btn-sm" data-inv-open="${escapeHtml(inv.calendar_object_id)}">${escapeHtml(t('cal_inbox_open'))}</button>` : ''}
          ${inv.can_reply !== false && !inv.cancelled ? `<button type="button" class="btn-spray btn-sm" data-inv-act="accept" data-id="${escapeHtml(inv.id)}">${escapeHtml(t("cal_accept"))}</button>
          <button type="button" class="btn-secondary btn-sm" data-inv-act="tentative" data-id="${escapeHtml(inv.id)}">${escapeHtml(t("cal_tentative"))}</button>
          <button type="button" class="btn-secondary btn-sm" data-inv-act="decline" data-id="${escapeHtml(inv.id)}">${escapeHtml(t("cal_decline"))}</button>
          <button type="button" class="btn-secondary btn-sm" data-inv-act="counter" data-id="${escapeHtml(inv.id)}">${escapeHtml(t("cal_counter"))}</button>` : ''}
        </div>
      </li>`;
    }).join("");
    if (!$("cal-invites-backdrop").classList.contains("hidden") && document.activeElement === document.body) $("btn-cal-invites-close").focus();
    list.querySelectorAll('[data-inv-open]').forEach(button => button.addEventListener('click', () => {
      closeCalInviteInbox();
      openCalEvent(button.dataset.invOpen);
    }));
    list.querySelectorAll("[data-inv-act]").forEach((btn) => {
      btn.addEventListener("click", () => replyCalInvite(btn.dataset.id, btn.dataset.invAct));
    });
    list.querySelectorAll('[data-proposal-act]').forEach(btn => btn.addEventListener('click', () => decideCalProposal(btn.dataset.key, btn.dataset.proposalAct)));
  } catch (err) {
    if (state.me?.id === userID && request === calState.inboxRequest) list.innerHTML = `<li class="meta msg-empty">${escapeHtml(err.message)}</li>`;
  }
}

let calInviteReplyBusy = false;
async function decideCalProposal(key, action) {
  if (calInviteReplyBusy) return;
  const proposal = calState.proposals.find(item => (item.key || item.id) === key);
  if (!proposal) return;
  const id=proposal.id;
  calInviteReplyBusy = true;
  const userID = state.me?.id;
  const currentUser = () => state.me?.id === userID;
  $('cal-invite-list')?.querySelectorAll('button').forEach(button => button.disabled = true);
  setMsg($('cal-invite-msg'), '', '');
  try {
    if (action === 'accept' && !await askConfirm(fmtCalWhen(proposal.proposed_start) + ' — ' + fmtCalWhen(proposal.proposed_end) + '\n' + (proposal.recurrence_id ? mailImageText('Изменится только это повторение. Все его участники получат обновлённое приглашение.', 'Only this occurrence will change. Its attendees will receive an updated invitation.') : mailImageText('Все участники получат обновлённое приглашение.', 'All attendees will receive an updated invitation.')), {
      title: mailImageText('Изменить время встречи?', 'Change meeting time?')
    })) return;
    if (!currentUser()) return;
    await api('/api/v1/calendar/invites/' + encodeURIComponent(id) + '/decision', {method:'POST', body:JSON.stringify({action, event_id:proposal.event_id, revision:proposal.revision, etag:proposal.etag,...(proposal.recurrence_id?{recurrence_id:proposal.recurrence_id}:{})})});
    if (!currentUser()) return;
    await refreshCalInvites();
    if (!currentUser()) return;
    await loadCalEvents();
    if (!currentUser()) return;
    setMsg($('cal-invite-msg'), action === 'accept' ? mailImageText('Время изменено. Участникам отправлены обновлённые приглашения.', 'Time changed. Updated invitations sent to attendees.') : mailImageText('Предложение отклонено. Время встречи не изменилось.', 'Proposal declined. The meeting time is unchanged.'), 'ok');
  } catch (err) {
    if (currentUser()) setMsg($('cal-invite-msg'), calendarRecurrenceError(err.message), 'err');
  } finally {
    calInviteReplyBusy = false;
    $('cal-invite-list')?.querySelectorAll('button').forEach(button => button.disabled = false);
  }
}

async function replyCalInvite(id, action) {
  if (calInviteReplyBusy) return;
  calInviteReplyBusy = true;
  const userID = state.me?.id;
  const currentUser = () => state.me?.id === userID;
  $("cal-invite-list")?.querySelectorAll("button").forEach(button => button.disabled = true);
  try {
    const inv = calState.invites.find((x) => x.id === id);
    const body = { action, etag: inv?.etag || "" };
    if (action === "counter") {
      const start = await askPrompt(t("col_start"), { value: calendarLocalInput(inv?.start), body: t("cal_counter") + " (YYYY-MM-DDTHH:mm)" });
      if (start == null || !String(start).trim()) return;
      const end = await askPrompt(t("col_end"), { value: calendarLocalInput(inv?.end), body: t("cal_counter") + " (YYYY-MM-DDTHH:mm)" });
      if (end == null || !String(end).trim()) return;
      body.start = localInputToISO(String(start).trim());
      body.end = localInputToISO(String(end).trim());
      if (!Number.isFinite(Date.parse(body.start)) || !Number.isFinite(Date.parse(body.end)) || new Date(body.end) <= new Date(body.start)) {
        throw new Error(mailImageText("Конец должен быть позже начала", "End must be after start"));
      }
    }
    if (!currentUser()) return;
    await api("/api/v1/calendar/invites/" + encodeURIComponent(id) + "/reply", { method: "POST", body: JSON.stringify(body) });
    if (!currentUser()) return;
    if (calState.highlightInvite === id) calState.highlightInvite = "";
    await refreshCalInvites();
    if (!currentUser()) return;
    await loadCalEvents();
    if (!currentUser()) return;
    if (action === "counter") setMsg($("cal-invite-msg"), mailImageText("Предложение отправлено организатору. Время встречи пока не изменилось.", "Proposal sent to the organizer. The meeting time has not changed."), "ok");
  } catch (err) {
    if (currentUser()) setMsg($("cal-invite-msg"), err.message, "err");
  } finally {
    calInviteReplyBusy = false;
    $("cal-invite-list")?.querySelectorAll("button").forEach(button => button.disabled = false);
  }
}

function shiftCalMonth(delta) {
  clearTimeout(calState.dayClickTimer);
  if (calState.view === "day") {
    const day = new Date(calState.selectedDay + "T12:00");
    day.setDate(day.getDate() + delta);
    calState.month = calMonthStart(day);
    openCalDay(calDayKey(day));
    renderCalMonth();
    loadCalEvents();
    return;
  }
  if (calState.view === "week") {
    const day = new Date((calState.selectedDay || calDayKey(new Date())) + "T12:00");
    day.setDate(day.getDate() + delta * 7);
    calState.selectedDay = calDayKey(day); calState.month = calMonthStart(day);
    renderCalMonth(); renderCalEventLog(); loadCalEvents(); return;
  }
  const m = calMonthStart(calState.month);
  calState.month = new Date(m.getFullYear(), m.getMonth() + delta, 1);
  calState.selectedDay="";
  renderCalMonth();
  renderCalEventLog();
  loadCalEvents();
}

function goCalToday() {
  const now = new Date();
  calState.month = calMonthStart(now);
  calState.selectedDay = calDayKey(now);
  renderCalMonth();
  renderCalEventLog();
  loadCalEvents();
}

function renderCalMonth() {
  clearTimeout(calState.dayClickTimer);
  const root = $("cal-month");
  const label = $("cal-month-label");
  if (!root) return;
  const month = calMonthStart(calState.month || new Date());
  calState.month = month;
  if (label) {
    label.textContent = month.toLocaleDateString(calLocale(), { month: "long", year: "numeric" });
  }

  const weekdayFmt = new Intl.DateTimeFormat(calLocale(), { weekday: "short" });
  // Monday-first week
  const weekdays = [];
  for (let i = 0; i < 7; i++) {
    const d = new Date(2024, 0, 1 + i); // Mon..Sun in Jan 2024
    weekdays.push(weekdayFmt.format(d));
  }

  const firstDow = (month.getDay() + 6) % 7; // 0=Mon
  const daysInMonth = new Date(month.getFullYear(), month.getMonth() + 1, 0).getDate();
  const todayKey = calDayKey(new Date());
  const cells = [];
  for (let i = 0; i < firstDow; i++) cells.push({ empty: true });
  for (let day = 1; day <= daysInMonth; day++) {
    const date = new Date(month.getFullYear(), month.getMonth(), day);
    const key = calDayKey(date);
    cells.push({ empty: false, day, key, events: calState.events.filter(ev=>calEventOccursOnDay(ev,key)) });
  }
  while (cells.length % 7) cells.push({ empty: true });

  let html = `<div class="cal-weekdays">${weekdays.map((w) => `<span>${escapeHtml(w)}</span>`).join("")}</div><div class="cal-grid">`;
  for (const cell of cells) {
    if (cell.empty) {
      html += `<div class="cal-day is-outside"></div>`;
      continue;
    }
    const dots = cell.events.slice(0, 3).map((ev) =>
      `<span class="cal-pill" style="--calendar-color:${calendarEventColor(ev)};border-left:3px solid ${calendarEventColor(ev)}" data-ev="${escapeHtml(ev.id)}" title="${escapeHtml(calendarEventLabel(ev))}">${escapeHtml(calendarEventLabel(ev))}</span>`
    ).join("");
    const more = cell.events.length > 3
      ? `<span class="cal-more">+${cell.events.length - 3}</span>`
      : "";
    const cls = [
      "cal-day",
      cell.key === todayKey ? "is-today" : "",
      cell.key === calState.selectedDay ? "is-selected" : "",
      cell.events.length ? "has-events" : "",
    ].filter(Boolean).join(" ");
    html += `<div class="${cls}" data-day="${cell.key}" role="button" tabindex="0">
      <span class="cal-day-num">${cell.day}</span>
      <span class="cal-day-events">${dots}${more}</span>
    </div>`;
  }
  html += `</div>`;
  root.innerHTML = html;

  root.querySelectorAll("[data-day]").forEach((cell) => {
    cell.setAttribute("aria-label", new Date(cell.dataset.day + "T12:00").toLocaleDateString(calLocale(), {day:"numeric",month:"long",year:"numeric"}));
    cell.setAttribute("aria-pressed", String(cell.dataset.day === calState.selectedDay));
    cell.addEventListener("click", (event) => {
      clearTimeout(calState.dayClickTimer);
      const pill = event.target.closest("[data-ev]");
      if (pill) { openCalEvent(pill.dataset.ev); return; }
      selectCalDay(cell.dataset.day);
      // Keep the original cell in the DOM until the double-click window has passed.
      calState.dayClickTimer = setTimeout(() => openCalDay(cell.dataset.day), 500);
    });
    cell.addEventListener("dblclick", (event) => {
      clearTimeout(calState.dayClickTimer);
      if (event.target.closest("[data-ev]")) {event.preventDefault();return;}
      event.preventDefault();
      selectCalDay(cell.dataset.day);
      startNewCalEvent(cell.dataset.day);
    });
    cell.addEventListener("keydown", (event) => {
      if (event.key === "Enter" || event.key === " ") {
        event.preventDefault(); clearTimeout(calState.dayClickTimer);
        if (event.shiftKey) startNewCalEvent(cell.dataset.day);
        else openCalDay(cell.dataset.day);
      }
    });
  });
  renderCalDay();
}

function selectCalDay(day) {
  calState.selectedDay = day;
  document.querySelectorAll("#cal-month [data-day]").forEach(cell => {
    cell.classList.toggle("is-selected", cell.dataset.day === day);
    cell.setAttribute("aria-pressed", String(cell.dataset.day === day));
  });
  renderCalEventLog();
}

function openCalDay(day) {
  calState.view = "day";
  selectCalDay(day);
  renderCalDay();
  $("btn-cal-month-view")?.focus({preventScroll: mobileWorkspace});
}

function renderCalDay() {
  const daily = calState.view === "day";
  $("cal-month")?.classList.toggle("hidden", daily);
  $("cal-day-view")?.classList.toggle("hidden", !daily);
  if (!daily) return;
  const day = calState.selectedDay || calDayKey(new Date());
  const date = new Date(day + "T12:00");
  const schedule = $("cal-day-schedule");
  const previousScroll = schedule.dataset.day === day ? schedule.scrollTop : null;
  $("cal-day-title").textContent = date.toLocaleDateString(calLocale(), {weekday:"long",day:"numeric",month:"long"});
  const events = calState.events.filter(event => calEventOccursOnDay(event,day));
  const allDay=events.filter(event=>event.all_day);
  const allDayHTML=allDay.length ? `<div class="cal-hour-row"><span class="meta">${escapeHtml(mailImageText('Весь день','All day'))}</span><div class="cal-hour-events">${allDay.map(event=>`<button type="button" class="cal-agenda-event" data-ev="${escapeHtml(event.id)}"><strong>${escapeHtml(calendarEventLabel(event))}</strong></button>`).join('')}</div></div>` : '';
  schedule.innerHTML = allDayHTML+Array.from({length:24}, (_, hour) => {
    const time = String(hour).padStart(2,"0") + ":00";
    const matching = events.filter(event => !event.all_day && (calEventDayKey(event)===day ? new Date(event.start).getHours()===hour : hour===0));
    return `<div class="cal-hour-row"><button type="button" class="cal-hour-slot" data-hour="${hour}" aria-label="${escapeHtml(t("new_event") + " · " + day + " " + time)}"><time>${time}</time><span>${escapeHtml(t("cal_hour_add"))}</span></button><div class="cal-hour-events">${matching.map(event => `<button type="button" class="cal-agenda-event" data-ev="${escapeHtml(event.id)}"><strong>${escapeHtml(calendarEventLabel(event))}</strong><span>${escapeHtml(fmtCalTime(event.start))}–${escapeHtml(fmtCalTime(event.end))}${event.location ? " · " + escapeHtml(event.location) : ""}</span></button>`).join("")}</div></div>`;
  }).join("");
  schedule.querySelectorAll("[data-hour]").forEach(slot => {
    if (mobileWorkspace) slot.addEventListener("click", () => startNewCalEvent(day, Number(slot.dataset.hour)));
    else {
      slot.addEventListener("dblclick", () => startNewCalEvent(day, Number(slot.dataset.hour)));
      slot.addEventListener("keydown", event => { if (event.key === "Enter" || event.key === " ") {event.preventDefault();startNewCalEvent(day,Number(slot.dataset.hour));} });
    }
  });
  schedule.querySelectorAll("[data-ev]").forEach(button => button.addEventListener("click", () => openCalEvent(button.dataset.ev)));
  if (mobileWorkspace) {
    schedule.dataset.day = day;
    const hour = day === calDayKey(new Date()) ? Math.max(0, new Date().getHours() - 1) : 8;
    schedule.scrollTop = previousScroll ?? (schedule.querySelector(`[data-hour="${hour}"]`)?.parentElement.offsetTop || 0);
  }
}

function startNewCalEvent(day = calState.selectedDay || calDayKey(new Date()), hour = 10) {
  if($('form-cal-event')?.dataset.saving==='true')return;
  if(calState.defaultCalendarID)calState.calendarID=calState.defaultCalendarID;
  if (calState.calendars.find(c=>c.id===calState.calendarID)?.writable===false) {setMsg($("cal-msg"),t("cal_readonly"),"err");return;}
  clearTimeout(calState.dayClickTimer);
  calState.selectedDay = day;
  $("form-cal-event")?.reset();
  delete $("form-cal-event").dataset.createdEvent;
  calState.uploadedFiles=new Set();
  $('cal-start').type='datetime-local';$('cal-end').type='datetime-local';
  $("cal-start").value = day + "T" + String(hour).padStart(2,"0") + ":00";
  const end = new Date(day + "T" + String(hour).padStart(2,"0") + ":00");
  end.setHours(end.getHours() + 1);
  $("cal-end").value = calDayKey(end) + "T" + String(end.getHours()).padStart(2,"0") + ":00";
  showCalCompose(true);
}

let calInboxFocus = null;
function updateCalInviteBadge() {
  const count = calState.invites.filter(inv => !inv.cancelled && inv.can_reply !== false && ["NEEDS-ACTION", "TENTATIVE"].includes(String(inv.partstat || "NEEDS-ACTION").toUpperCase())).length + (calState.proposals?.length || 0);
  $("cal-invite-count").textContent = String(count);
  $("cal-invite-count").classList.toggle("hidden", count === 0);
  const label = t("cal_inbox_title") + (count ? ` · ${count}` : "");
  $("btn-cal-invites").setAttribute("aria-label", label);
  $("btn-cal-invites").title = label;
}
async function openCalInviteInbox() {
  calInboxFocus = document.activeElement;
  if (calState.highlightInvite) calState.inboxFilter = "all";
  $("cal-invites-backdrop").classList.remove("hidden");
  $("view-account").inert = true;
  $("btn-cal-invites-close").focus();
  setMsg($("cal-invite-msg"), "");
  await refreshCalInvites();
}
function closeCalInviteInbox() {
  $("cal-invites-backdrop").classList.add("hidden");
  $("view-account").inert = false;
  calInboxFocus?.focus();
}
$('cal-inbox-filters')?.addEventListener('click', event => {
  const button = event.target.closest('[data-inbox-filter]');
  if (!button || calInviteReplyBusy) return;
  calState.inboxFilter = button.dataset.inboxFilter;
  refreshCalInvites();
});
$('btn-cal-inbox-refresh')?.addEventListener('click', () => refreshCalInvites());
$("btn-cal-invites")?.addEventListener("click", openCalInviteInbox);
$("btn-cal-invites-close")?.addEventListener("click", closeCalInviteInbox);
$("cal-invites-backdrop")?.addEventListener("click", event => { if (event.target === $("cal-invites-backdrop")) closeCalInviteInbox(); });
$("cal-invites-dialog")?.addEventListener("keydown", event => {
  if (event.key === "Escape") {event.preventDefault();event.stopPropagation();closeCalInviteInbox();}
  if (event.key === "Tab") {
    const buttons = [...$("cal-invites-dialog").querySelectorAll("button")].filter(button => !button.disabled && button.getClientRects().length);
    if (event.shiftKey && document.activeElement === buttons[0]) {event.preventDefault();buttons.at(-1)?.focus();}
    else if (!event.shiftKey && document.activeElement === buttons.at(-1)) {event.preventDefault();buttons[0]?.focus();}
  }
});
$("btn-cal-month-view")?.addEventListener("click", () => {calState.view = "month";renderCalMonth();});
$("btn-cal-new-mobile")?.addEventListener("click", () => startNewCalEvent());

function renderCalEventLog() {
  const list = $("cal-event-list");
  const logTitle = $("cal-log-title");
  if (!list) return;
  let toggle=$('cal-show-past');
  if(!toggle){const label=document.createElement('label');label.className='calendar-past-toggle';toggle=document.createElement('input');toggle.type='checkbox';toggle.id='cal-show-past';toggle.setAttribute('role','switch');label.append(toggle,document.createTextNode(mailImageText('Показывать прошедшие','Show past events')));list.before(label);toggle.onchange=()=>{calState.showPast=toggle.checked;renderCalEventLog()};}
  toggle.checked=calState.showPast;
  const isPast=e=>{const end=new Date(e.end||e.start);return !Number.isNaN(end.getTime())&&end.getTime()<Date.now()};
  let events = calState.events.filter(e=>calState.showPast||!isPast(e));
  if (calState.selectedDay) {
    events = events.filter((e) => calEventOccursOnDay(e,calState.selectedDay));
    if (logTitle) {
      const d = new Date(calState.selectedDay + "T12:00:00");
      const dayLabel = Number.isNaN(d.getTime())
        ? calState.selectedDay
        : d.toLocaleDateString(calLocale(), { day: "numeric", month: "long", year: "numeric" });
      logTitle.textContent = `${t("cal_day_events")} · ${dayLabel}`;
    }
  } else if (logTitle) {
    logTitle.textContent = t("cal_event_log") + " · " + calState.month.toLocaleDateString(calLocale(),{month:"long",year:"numeric"});
  }

  list.innerHTML = events.map((e) => `
    <li>
      <button type="button" class="msg-item cal-item${isPast(e) ? " is-past" : ""}${e.id === calState.eventID ? " is-active" : ""}" data-ev="${escapeHtml(e.id)}">
        <span class="msg-subject"><span class="calendar-color-dot" style="background:${calendarEventColor(e)}"></span>${escapeHtml(calendarEventLabel(e))}</span>
        <span class="msg-date cal-start">${escapeHtml(e.all_day ? fmtCalEventWhen(e,e.start) : fmtCalShort(e.start))}</span>
        <span class="msg-date cal-end">${escapeHtml(e.all_day ? mailImageText("Весь день","All day") : fmtCalTime(e.end) || fmtCalShort(e.end))}</span>
      </button>
    </li>`).join("") || `<li class="meta msg-empty">${escapeHtml(t("empty_calendar"))}</li>`;
  list.querySelectorAll("[data-ev]").forEach((btn) => {
    btn.addEventListener("click", () => openCalEvent(btn.dataset.ev));
  });
}

function calendarVisibilityKey() { return 'calendar.hidden.' + (state.email || localStorage.getItem('tayga.email') || ''); }
function calendarEventColor(ev) { const c=calState.calendars.find(c=>c.id===ev.calendar_id); return /^#[0-9a-fA-F]{6}$/.test(c?.color)?c.color:'#c77c35'; }
async function refreshCalendar() {
  const folders = $("cal-folder-list");
  const list = $("cal-event-list");
  if (!folders || !list) return;
  try {
    const data = await api("/api/v1/calendar/calendars");
    const subscriptions = await api("/api/v1/calendar/subscriptions");
    calState.calendars = [...(data.calendars || []), ...(subscriptions.calendars || [])];
    try { calState.hiddenCalendars = new Set(JSON.parse(localStorage.getItem(calendarVisibilityKey()) || '[]')); } catch { calState.hiddenCalendars = new Set(); }
    calState.defaultCalendarID=data.default_calendar_id||"";
    if (calState.calendarID && !calState.calendars.some((c) => c.id === calState.calendarID)) {
      calState.calendarID = "";
    }
    if (!calState.calendarID && calState.calendars.length) {
      calState.calendarID = calState.defaultCalendarID || calState.calendars[0].id;
    }
    folders.innerHTML = calState.calendars.map((c) => {
      const label = calendarDisplayLabel(c) + (c.is_default ? " ★" : "") + (c.shared ? " · " + t("cal_shared") : "");
      const del = `<button type="button" class="btn-secondary btn-sm btn-ico calendar-properties" data-cal-properties="${escapeHtml(c.id)}" title="${escapeHtml(t("cal_properties"))}" aria-label="${escapeHtml(t("cal_properties") + ': ' + label)}">⋯</button>`;
      return `<li class="folder-row calendar-folder-row">
        <input type="checkbox" class="calendar-visibility" data-cal-visible="${escapeHtml(c.id)}" aria-label="${escapeHtml(mailImageText('Показывать события: ', 'Show events: ') + label)}" ${calState.hiddenCalendars.has(c.id) ? '' : 'checked'}>
        <button type="button" class="folder-btn${c.id === calState.calendarID ? " is-active" : ""}" data-cal="${escapeHtml(c.id)}" title="${escapeHtml(label)}">
          <span class="calendar-color-dot" style="background:${/^#[0-9a-fA-F]{6}$/.test(c.color)?c.color:"#c77c35"}"></span><span>${escapeHtml(label)}</span>
        </button>
        ${del}
      </li>`;
    }).join("") || `<li class="meta msg-empty">${escapeHtml(t("empty_calendar"))}</li>`;
    folders.querySelectorAll("[data-cal]").forEach((btn) => {
      btn.addEventListener("click", () => {
        calState.calendarID = btn.dataset.cal;
        calState.eventID = "";
        folders.querySelectorAll(".folder-btn").forEach((b) => b.classList.toggle("is-active", b.dataset.cal === calState.calendarID));
        loadCalEvents();
      });
    });
    folders.querySelectorAll('[data-cal-visible]').forEach(input => input.addEventListener('change', () => {
      if (input.checked) calState.hiddenCalendars.delete(input.dataset.calVisible);
      else calState.hiddenCalendars.add(input.dataset.calVisible);
      localStorage.setItem(calendarVisibilityKey(), JSON.stringify([...calState.hiddenCalendars]));
      loadCalEvents();
    }));
    folders.querySelectorAll("[data-cal-properties]").forEach(btn=>btn.addEventListener("click",()=> {
      const cal=calState.calendars.find(c=>c.id===btn.dataset.calProperties);
      if(cal?.external) openCalendarSubscriptions(); else openCalendarProperties(btn.dataset.calProperties);
    }));
    await loadCalEvents();
    await refreshCalInvites();
  } catch (err) {
    setMsg($("cal-msg"), err.message, "err");
  }
}

$("btn-cal-add")?.addEventListener("click", async () => {
  const name = await askPrompt(t("cal_new_prompt"), { value: "", body: t("cal_new") });
  if (name == null || !String(name).trim()) return;
  try {
    const created = await api("/api/v1/calendar/calendars", {
      method: "POST",
      body: JSON.stringify({ display_name: String(name).trim() }),
    });
    if (created?.id) calState.calendarID = created.id;
    await refreshCalendar();
  } catch (err) {
    setMsg($("cal-msg"), err.message, "err");
  }
});

async function loadCalEvents() {
  const sequence = ++calState.loadSequence;
  const list = $("cal-event-list");
  const title = $("cal-folder-title");
  if (!list || !calState.calendarID) {
    calState.events = [];
    renderCalMonth();
    if (list) list.innerHTML = `<li class="meta msg-empty">${escapeHtml(t("empty_calendar"))}</li>`;
    showCalReader(null);
    return;
  }
  const cal = calState.calendars.find((c) => c.id === calState.calendarID);
  $("app-calendar").style.setProperty("--calendar-color", /^#[0-9a-fA-F]{6}$/.test(cal?.color)?cal.color:"#c77c35");
  ["btn-cal-new","btn-cal-new-mobile"].forEach(id=>{if($(id))$(id).disabled=cal?.writable===false;});
  const visible=calState.calendars.filter(c=>!calState.hiddenCalendars.has(c.id));
  if (title) title.textContent = visible.length===1 ? calendarDisplayLabel(visible[0]) : t("calendar_title") + " · " + visible.length;
  try {
    const userID = state.me?.id;
    const month = calMonthStart(calState.month);
    const from = new Date(month.getFullYear(),month.getMonth(),-6);
    const to = new Date(month.getFullYear(),month.getMonth()+1,8);
    const query = new URLSearchParams({expand:'true',from:from.toISOString(),to:to.toISOString()});
    const results = await Promise.all(visible.map(async c => c.external ? {events:c.events || []} : await api("/api/v1/calendar/calendars/" + encodeURIComponent(c.id) + "/events?" + query)));
    if(sequence !== calState.loadSequence || state.me?.id !== userID) return;
    const warnings=results.flatMap(r=>r.warnings || []);
    setMsg($("cal-load-msg"),warnings.length ? mailImageText("Не удалось раскрыть серий: ","Could not expand series: ")+warnings.length+". "+warnings[0].error : "",warnings.length ? "err" : "");
    calState.events = results.flatMap(r=>r.events || []).sort((a,b)=>String(a.start||'').localeCompare(String(b.start||'')));
    if(!calState.events.some(e=>e.id===calState.eventID)) calState.eventID='';
    renderCalMonth();
    renderCalEventLog();
    if (calState.eventID && !$("cal-reader")?.classList.contains("hidden")) openCalEvent(calState.eventID);
    else showCalReader(null);
  } catch (err) {
    if(sequence===calState.loadSequence) setMsg($("cal-load-msg"), err.message, "err");
  }
}

function showCalReader(ev) {
  calState.currentEvent = ev;
  renderCalOccurrenceReply(ev);
  const empty = $("cal-empty");
  const reader = $("cal-reader");
  if (!empty || !reader) return;
  if (!ev) {
    empty.classList.remove("hidden");
    reader.classList.add("hidden");
    setMobilePane("list");
    return;
  }
  empty.classList.add("hidden");
  reader.classList.remove("hidden");
  setMobilePane("read");
  const calendar=calState.calendars.find(c=>c.id===ev.calendar_id);
  if($('btn-cal-delete')) $('btn-cal-delete').disabled=calendar?.writable===false;
  $('cal-attach-upload')?.classList.toggle('hidden', calendar?.writable===false);
  $("cal-subject").textContent = calendarEventLabel(ev);
  $("cal-read-start").textContent = fmtCalEventWhen(ev,ev.start);
  $("cal-read-end").textContent = fmtCalEventWhen(ev,ev.end);
  $("cal-read-location").textContent = ev.location || "—";
  const videoLink = $("cal-read-video-link");
  const guestLink = $("cal-read-guest-link");
  let room, guest;
  if (ev.video_meeting_url && !ev.busy_only && ev.status !== "CANCELLED") {
    try {
      const video = new URL(ev.video_meeting_url);
      if (video.protocol === "https:" && video.pathname === "/" && video.searchParams.get("app") === "vks") {
        room = video.searchParams.get("room");
      } else if (video.protocol === "https:" && video.host === location.host && video.pathname === "/meeting" &&
                 /^#guest=[A-Za-z0-9_-]{43}$/.test(video.hash)) {
        room = video.searchParams.get("room");
        guest = video.hash;
      }
    } catch { /* An imported event may contain an invalid conference URI. */ }
  }
  const videoParams = /^tms-[a-f0-9]{32}$/.test(room || "") ? new URLSearchParams({app:"vks", room}) : null;
  if (videoParams) videoLink.href = "/?" + videoParams;
  else videoLink.removeAttribute("href");
  guestLink.hidden = !videoParams || !guest;
  if (!guestLink.hidden) guestLink.href = "/meeting?" + new URLSearchParams({room}) + guest;
  else guestLink.removeAttribute("href");
  $("cal-read-video-row").classList.toggle("hidden", !videoParams);
  renderCalendarMap(ev.geo);
  $("cal-read-body").textContent = ev.description || "";
  const row = $("cal-read-attendees-row");
  const dd = $("cal-read-attendees");
  const atts = ev.attendees || [];
  if (row && dd) {
    if (!atts.length) {
      row.classList.add("hidden");
      dd.textContent = "";
    } else {
      row.classList.remove("hidden");
      dd.innerHTML = atts.map((a) => {
        const name = String(a.name || "").trim();
        const email = String(a.email || "").trim();
        const label = name && name.toLowerCase() !== email.toLowerCase() ? `${name} <${email}>` : email;
        return `<span class="cal-partstat">${partstatBadge(a.partstat)}<span class="cal-attendee-label">${escapeHtml(label)}</span></span>`;
      }).join("");
    }
  }
  renderCalReadAttachments(ev.attachments || []);
  const recurring = !!ev.recurrence_id;
  const canEdit = calendar?.writable !== false && !ev.busy_only && (!recurring || ev.occurrence_organizer);
  $('btn-cal-edit')?.classList.toggle('hidden',!canEditCalendarEvent(ev));
  $('btn-cal-recurrence')?.classList.toggle('hidden',!canEdit || !ev.recurrence_organizer);
  $('btn-cal-instance-edit')?.classList.toggle('hidden',!recurring || !canEdit);
  $('btn-cal-series-delete')?.classList.toggle('hidden',!recurring || !canEdit);
  if($('btn-cal-delete')) {
    $('btn-cal-delete').disabled = !canEdit;
    const title = recurring ? mailImageText('Отменить повторение','Cancel occurrence') : t('delete');
    $('btn-cal-delete').title=title;
    $('btn-cal-delete').setAttribute('aria-label',title);
  }
  $('cal-attach-upload')?.classList.toggle('hidden', !canEdit || recurring);
  $('cal-read-attachments')?.querySelectorAll('[data-att-del]').forEach(button=>button.disabled=!canEdit || recurring);

}

let calOccurrenceBusy = false;

function openCalOccurrenceEditor() {
  const ev=calState.currentEvent;
  if(!ev?.recurrence_id || !ev.occurrence_organizer || calOccurrenceBusy) return;
  const userID=state.me?.id;
  const dialog=document.createElement('dialog');
  dialog.className='calendar-editor-dialog cal-occurrence-dialog';
  dialog.id='cal-occurrence-dialog';
  dialog.setAttribute('aria-labelledby','cal-occurrence-title');
  const inputType=ev.all_day ? 'date' : 'datetime-local';
  const inputValue=value=>ev.all_day ? String(value).slice(0,10) : calendarLocalInput(value);
  dialog.innerHTML=`<h3 class="heading" id="cal-occurrence-title">${escapeHtml(t('cal_instance_edit'))}</h3>
    <p class="meta">${escapeHtml(mailImageText('Изменится только эта встреча. Остальные повторения останутся на месте. Участники получат уведомление.','Only this occurrence will change. Other occurrences stay in place. Attendees will be notified.'))}</p>
    <form id="form-cal-occurrence">
      <label class="field-label" for="cal-occ-summary">${escapeHtml(t('col_summary'))}</label>
      <input class="field-input" id="cal-occ-summary" required value="${escapeHtml(ev.summary || '')}">
      <div class="event-time-grid">
        <div><label class="field-label" for="cal-occ-start">${escapeHtml(t('col_start'))}</label><input class="field-input" type="${inputType}" id="cal-occ-start" required value="${inputValue(ev.start)}"></div>
        <div><label class="field-label" for="cal-occ-end">${escapeHtml(t('col_end'))}</label><input class="field-input" type="${inputType}" id="cal-occ-end" required value="${inputValue(ev.end)}"></div>
      </div>
      ${ev.all_day ? `<p class="meta">${escapeHtml(mailImageText('Дата окончания не включается в событие.','The end date is exclusive.'))}</p>` : ''}
      <label class="field-label" for="cal-occ-location">${escapeHtml(t('col_location'))}</label>
      <input class="field-input" id="cal-occ-location" value="${escapeHtml(ev.location || '')}">
      <label class="field-label" for="cal-occ-description">${escapeHtml(t('col_description'))}</label>
      <textarea class="field-input" id="cal-occ-description" rows="4">${escapeHtml(ev.description || '')}</textarea>
      <p id="cal-occ-msg" class="msg" role="status"></p>
      <div class="actions"><button class="btn-spray" type="submit">${escapeHtml(t('save'))}</button><button class="btn-secondary" type="button" data-occ-close>${escapeHtml(t('cancel'))}</button></div>
    </form>`;
  document.body.append(dialog);
  dialog.addEventListener('close',()=>dialog.remove());
  dialog.addEventListener('cancel',event=>{if(calOccurrenceBusy)event.preventDefault();});
  dialog.querySelector('[data-occ-close]').onclick=()=>dialog.close();
  dialog.querySelector('form').addEventListener('submit',async event=>{
    event.preventDefault();
    if(calOccurrenceBusy) return;
    if(state.me?.id!==userID) {dialog.close();return;}
    const readTime=id=>ev.all_day ? $(id).value+'T00:00:00.000Z' : localInputToISO($(id).value);
    const start=readTime('cal-occ-start'),end=readTime('cal-occ-end');
    if(!(new Date(end)>new Date(start))) {setMsg($('cal-occ-msg'),mailImageText('Конец должен быть позже начала','End must be after start'),'err');return;}
    const location=$('cal-occ-location').value;
    const request={action:'update',etag:ev.etag,recurrence_id:ev.recurrence_id,start,end,summary:$('cal-occ-summary').value.trim(),location,description:$('cal-occ-description').value,geo:location===(ev.location || '') ? (ev.geo || '') : ''};
    calOccurrenceBusy=true;
    dialog.querySelectorAll('button,input,textarea').forEach(el=>el.disabled=true);
    setMsg($('cal-occ-msg'),mailImageText('Сохранение…','Saving…'));
    try {
      const saved=await api('/api/v1/calendar/events/'+encodeURIComponent(ev.object_id)+'/occurrences',{method:'POST',body:JSON.stringify(request)});
      if(state.me?.id!==userID) {dialog.close();return;}
      dialog.close();
      calState.eventID=saved.id;
      calState.selectedDay=calEventDayKey(saved);
      calState.month=calMonthStart(new Date(calState.selectedDay+'T12:00'));
      await loadCalEvents();
    } catch(err) {
      if(state.me?.id===userID) setMsg($('cal-occ-msg'),calendarRecurrenceError(err.message),'err');
      else dialog.close();
    } finally {
      calOccurrenceBusy=false;
      dialog.querySelectorAll('button,input,textarea').forEach(el=>el.disabled=false);
    }
  });
  dialog.showModal();
}

async function deleteCalEvent(series) {
  const ev=calState.currentEvent;
  if(!ev || calOccurrenceBusy) return;
  const userID=state.me?.id;
  const occurrence=!!ev.recurrence_id && !series;
  const message=occurrence ? mailImageText('Отменить только это повторение встречи? Остальные встречи сохранятся. Участники получат уведомление.','Cancel only this occurrence? Other meetings remain. Attendees will be notified.') : ev.recurrence_id ? mailImageText('Удалить всю серию, включая остальные повторения? Участникам будет отправлена отмена серии.','Delete the entire series, including all other occurrences? Attendees will receive a series cancellation.') : t('delete_confirm');
  calOccurrenceBusy=true;
  try {
    if(!await askConfirm(message+'\n'+(ev.summary || '')+' · '+fmtCalWhen(ev.start),{danger:true})) return;
    if(state.me?.id!==userID) return;
    const path='/api/v1/calendar/events/'+encodeURIComponent(ev.object_id || ev.id);
    if(occurrence) await api(path+'/occurrences',{method:'POST',body:JSON.stringify({action:'cancel',etag:ev.etag,recurrence_id:ev.recurrence_id})});
    else await api(path,{method:'DELETE',headers:{'If-Match':ev.etag}});
    if(state.me?.id!==userID) return;
    calState.eventID='';
    await loadCalEvents();
  } catch(err) {
    if(state.me?.id===userID) setMsg($('cal-load-msg'),err.message,'err');
  } finally {calOccurrenceBusy=false;}
}

async function openCalEvent(id) {
  calState.eventID = id;
  const cached = calState.events.find((e) => e.id === id);
  if (cached) {
    const day = calEventDayKey(cached);
    if (day) calState.selectedDay = day;
    showCalReader(cached);
    const owner=calState.calendars.find(c=>c.id===cached.calendar_id);
    if($('btn-cal-delete')) $('btn-cal-delete').disabled=owner?.writable===false;
    if(owner?.external) return;
  }
  document.querySelectorAll(".cal-item").forEach((el) => {
    el.classList.toggle("is-active", el.dataset.ev === id);
  });
  document.querySelectorAll(".cal-day[data-day]").forEach((el) => {
    el.classList.toggle("is-selected", el.dataset.day === calState.selectedDay);
  });
  try {
    const userID=state.me?.id;
    const query=cached?.recurrence_id ? '?'+new URLSearchParams({recurrence_id:cached.recurrence_id}) : '';
    const d = await api("/api/v1/calendar/events/" + encodeURIComponent(cached?.object_id || id)+query);
    if(calState.eventID===id && state.me?.id===userID) showCalReader(d);
  } catch (err) {
    if (!cached) setMsg($("cal-msg"), err.message, "err");
  }
}

$("btn-cal-refresh")?.addEventListener("click", () => refreshCalendar());
$("btn-cal-prev")?.addEventListener("click", () => shiftCalMonth(-1));
$("btn-cal-next")?.addEventListener("click", () => shiftCalMonth(1));
$("btn-cal-today")?.addEventListener("click", () => goCalToday());
$("btn-cal-new")?.addEventListener("click", () => startNewCalEvent());
$("cal-create-video")?.addEventListener("change", (event) => {
  const enabled = event.target.checked;
  $("cal-video-guest-option").hidden = !enabled;
  if (!enabled) $("cal-video-guests").checked = false;
});
$("btn-cal-close")?.addEventListener("click", () => showCalCompose(false));
$("cal-backdrop")?.addEventListener("click", (e) => {
  if (e.target === $("cal-backdrop")) showCalCompose(false);
});
$("btn-cal-instance-edit")?.addEventListener("click",()=>openCalOccurrenceEditor());
$("btn-cal-edit")?.addEventListener("click",()=>editCalendarRecord(calState.currentEvent));
$("btn-cal-series-delete")?.addEventListener("click",()=>deleteCalEvent(true));
$("btn-cal-delete")?.addEventListener("click",()=>deleteCalEvent(false));
$("btn-cal-attendee-add")?.addEventListener("click", () => addCalAttendeesFromInput());
$("cal-attendee-input")?.addEventListener("keydown", (e) => {
  if (e.key === "Enter" || e.key === ",") {
    e.preventDefault();
    addCalAttendeesFromInput();
  }
});
$("btn-cal-resource-add")?.addEventListener("click", () => {
  const sel = $("cal-resource-select");
  if (!sel?.value) return;
  const opt = sel.selectedOptions?.[0];
  addCalAttendee(sel.value, {
    kind: "resource",
    name: opt?.dataset?.name || "",
  });
});
$("btn-cal-freebusy")?.addEventListener("click", () => loadCalFreeBusy());

$("cal-files")?.addEventListener("change", () => {
  const list = $("cal-file-list");
  const files = $("cal-files")?.files;
  if (!list) return;
  if (!files?.length) {
    list.innerHTML = "";
    return;
  }
  list.innerHTML = Array.from(files).map((f) => `<li>${escapeHtml(f.name)} · ${escapeHtml(fmtBytes(f.size))}</li>`).join("");
});

$("cal-read-files")?.addEventListener("change", async () => {
  const input = $("cal-read-files");
  if (!calState.eventID || !input?.files?.length) return;
  try {
    for (const file of Array.from(input.files)) {
      await uploadCalAttachment(calState.currentEvent?.object_id || calState.eventID, file);
    }
    input.value = "";
    await openCalEvent(calState.eventID);
  } catch (err) {
    setMsg($("cal-msg"), err.message, "err");
  }
});

$("form-cal-event")?.addEventListener("submit", async (e) => {
  e.preventDefault();
  const form=$("form-cal-event"),editing=calState.editingEvent,userID=state.me?.id;
  if(form.dataset.editorUser && form.dataset.editorUser!==userID)return;
  if(editing && !canEditCalendarEvent(editing))return;
  addCalAttendeesFromInput();
  calState.calendarID=editing?.calendar_id || $("event-calendar-choice")?.value || calState.calendarID;
  if(new Date($("cal-end").value)<=new Date($("cal-start").value)){setMsg($("cal-msg"),mailImageText("Конец должен быть позже начала","End must be after start"),"err");return;}
  if (!calState.calendarID) {
    try {
      const data = await api("/api/v1/calendar/calendars");
      calState.calendarID = (data.calendars || [])[0]?.id || "";
    } catch {}
  }
  if (!calState.calendarID) {
    setMsg($("cal-msg"), "no calendar", "err");
    return;
  }
  let recurrence;
  try {if(!editing)recurrence=readRecurrenceFields('cal-new-recurrence');} catch(error) {setMsg($('cal-msg'),error.message,'err');return;}
  if(form.dataset.saving==="true")return;form.dataset.saving="true";
  const saveButton=form.querySelector('[type="submit"]');if(saveButton)saveButton.disabled=true;
  setMsg($("cal-msg"), "…");
  try {
    const created = form.dataset.createdEvent ? {id:form.dataset.createdEvent} : await api("/api/v1/calendar/calendars/" + encodeURIComponent(calState.calendarID) + "/events", {
      method: editing ? "PUT" : "POST",
      body: JSON.stringify({
        id: editing?.id, etag: editing?.etag, all_day: editing?.all_day,
        summary: $("cal-summary").value,
        location: $("cal-location")?.value || "",
 geo: $("cal-location")?.dataset.geo || "",
        description: $("cal-description")?.value || "",
        start: editing?.all_day ? $("cal-start").value+'T00:00:00.000Z' : localInputToISO($("cal-start").value),
        end: editing?.all_day ? $("cal-end").value+'T00:00:00.000Z' : localInputToISO($("cal-end").value),
        recurrence,
        create_video_meeting: !editing && $("cal-create-video").checked,
        allow_video_guests: $("cal-video-guest-option").hidden ? undefined : $("cal-video-guests").checked,
        timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC',
        attendees: calState.attendees.map((a) => ({
          email: a.email,
          name: a.name || "",
          kind: a.kind || "individual",
        })),
      }),
    });
    if(state.me?.id!==userID)return;
    if(created?.id)form.dataset.createdEvent=created.id;
    const files = $("cal-files")?.files;
    if (created?.id && files?.length) {
      for (const file of Array.from(files)) {
        const key=file.name+":"+file.size+":"+file.lastModified;
        if(calState.uploadedFiles?.has(key))continue;
        await uploadCalAttachment(created.id, file);
        if(state.me?.id!==userID)return;
        if(!calState.uploadedFiles)calState.uploadedFiles=new Set();calState.uploadedFiles.add(key);
      }
    }
    setMsg($("cal-msg"), "OK", "ok");
    $("form-cal-event").reset();
    calState.attendees = [];
    calState.editingEvent = null;
    renderCalAttendeeChips();
    delete form.dataset.saving;
    showCalCompose(false);
    await loadCalEvents();
    if (created?.id) openCalEvent(created.id);
  } catch (err) {
    if(state.me?.id!==userID)return;
    setMsg($("cal-msg"), form.dataset.createdEvent ? mailImageText("Событие сохранено, но не все вложения загружены. Повторите сохранение, чтобы дозагрузить файлы: ","Event saved, but some attachments failed. Save again to retry uploads: ")+err.message : calendarRecurrenceError(err.message), "err");
  } finally {delete form.dataset.saving;if(saveButton)saveButton.disabled=false;}
});

/* —— Contacts —— */
function showContactCompose(open) {
  const dialog=mountEditorDialog("contact-backdrop","contact-editor-dialog");
 const title=dialog?.querySelector("h3");if(title){title.removeAttribute("data-i18n");title.textContent=contactState.editing?mailImageText("Редактировать контакт","Edit contact"):mailImageText("Новый контакт","New contact");title.id="contact-editor-title";dialog.setAttribute("aria-labelledby",title.id)}
 if(dialog){if(open&&!dialog.open)dialog.showModal();if(!open&&dialog.open)dialog.close()}
  if (open) {
    setMsg($("contact-msg"), "");
    $("contact-fn")?.focus();
  }
}

function showContactReader(c) {
  const empty = $("contact-empty");
  const reader = $("contact-reader");
  if (!empty || !reader) return;
  if (!c) {
    empty.classList.remove("hidden");
    reader.classList.add("hidden");
    setMobilePane("list");
    return;
  }
  empty.classList.add("hidden");
  reader.classList.remove("hidden");
  setMobilePane("read");
  $("btn-contact-delete").disabled=!!c.readonly;
  $("contact-subject").textContent = c.fn || "—";
  $("contact-read-email").textContent = c.email || "—";
  $("contact-read-tel").textContent = c.tel || "—";
  $("contact-read-org").textContent = c.org || "—";
  $("contact-read-note").textContent = c.note || "";
}

async function refreshContacts() {
  const folders = $("contact-book-list");
  const list = $("contact-list");
  if (!folders || !list) return;
  try {
    const data = await api("/api/v1/contacts/books");
    contactState.books = data.books || [];
    const orgButton=$("btn-org-structure");
    if(orgButton){orgButton.classList.toggle("hidden",!contactState.books.some(b=>b.id==="gal"));orgButton.textContent=mailImageText("Оргструктура","Organization");}
    if (!contactState.bookID && contactState.books.length) {
      contactState.bookID = contactState.books[0].id;
    }
    folders.innerHTML = contactState.books.map((b) => {
      const label = b.display_name || b.name || b.id;
      return `<li>
        <button type="button" class="folder-btn${b.id === contactState.bookID ? " is-active" : ""}" data-book="${escapeHtml(b.id)}">
          <span>${escapeHtml(label)}</span>
        </button>
      </li>`;
    }).join("") || `<li class="meta msg-empty">${escapeHtml(t("empty_contacts"))}</li>`;
    folders.querySelectorAll("[data-book]").forEach((btn) => {
      btn.addEventListener("click", () => {
        contactState.bookID = btn.dataset.book;contactState.page=0;contactState.selected.clear();
        contactState.cardID = "";
        folders.querySelectorAll(".folder-btn").forEach((b) => b.classList.toggle("is-active", b.dataset.book === contactState.bookID));
        loadContactCards();
      });
    });
    await loadContactCards();
  } catch (err) {
    setMsg($("contact-msg"), err.message, "err");
  }
}

async function loadContactCards() {
  const list = $("contact-list");
  const title = $("contact-book-title");
  if (!list || !contactState.bookID) {
    if (list) list.innerHTML = `<li class="meta msg-empty">${escapeHtml(t("empty_contacts"))}</li>`;
    showContactReader(null);
    return;
  }
  const book = contactState.books.find((b) => b.id === contactState.bookID);
  if (title) title.textContent = book?.display_name || book?.name || t("contacts_title");
  try {
    const cards = await api("/api/v1/contacts/books/" + encodeURIComponent(contactState.bookID) + "/cards");
    contactState.cards = cards.cards || [];
    contactState.selected=new Set([...contactState.selected].filter(id=>contactState.cards.some(c=>c.id===id)));
    renderContactCards();
    if (contactState.cardID) openContactCard(contactState.cardID);
    else showContactReader(null);
  } catch (err) {
    setMsg($("contact-msg"), err.message, "err");
  }
}

function contactNameOrder(){try{return localStorage.getItem('tayga.contactNameOrder.'+(state.me?.id||''))||'first'}catch{return 'first'}}
function contactDisplayName(c){
 if(!c.first_name&&!c.last_name)return c.fn||'';
 return (contactNameOrder()==='last'?[c.last_name,c.first_name,c.middle_name]:[c.first_name,c.middle_name,c.last_name]).filter(Boolean).join(' ');
}
function setContactNameOrder(order){if(!['first','last'].includes(order))return;try{localStorage.setItem('tayga.contactNameOrder.'+(state.me?.id||''),order)}catch{}contactState.page=0;renderContactCards();}
$('contact-search')?.addEventListener('input',event=>{contactState.searchQ=event.target.value;contactState.page=0;renderContactCards()});
function renderContactCards(){
 const list=$('contact-list');if(!list)return;
 const readonly=!!contactState.books.find(b=>b.id===contactState.bookID)?.readonly;
 const query=contactState.searchQ.trim().toLocaleLowerCase(lang);
 const cards=contactState.cards.filter(c=>!query||[c.fn,c.first_name,c.last_name,c.middle_name,c.email,c.tel,c.org].some(value=>String(value||'').toLocaleLowerCase(lang).includes(query))).slice().sort((a,b)=>contactDisplayName(a).localeCompare(contactDisplayName(b),lang));
 contactState.page=Math.max(0,Math.min(contactState.page,Math.ceil(cards.length/contactState.pageSize)-1));
 const start=contactState.page*contactState.pageSize,visible=cards.slice(start,start+contactState.pageSize);
 let toolbar=$('contact-list-actions');if(!toolbar){toolbar=document.createElement('div');toolbar.id='contact-list-actions';toolbar.className='contact-list-actions';list.before(toolbar)}
 toolbar.replaceChildren();toolbar.classList.toggle('has-selection',contactState.selected.size>0);const select=document.createElement('input');select.type='checkbox';select.title=mailImageText('Выбрать все на странице','Select page');select.setAttribute('aria-label',select.title);select.checked=visible.length>0&&visible.every(c=>contactState.selected.has(c.id));select.indeterminate=visible.some(c=>contactState.selected.has(c.id))&&!select.checked;select.onchange=()=>{visible.forEach(c=>select.checked?contactState.selected.add(c.id):contactState.selected.delete(c.id));renderContactCards()};
 const count=document.createElement('span');count.textContent=mailImageText('Выбрано: ','Selected: ')+contactState.selected.size;toolbar.append(select,count);
 for(const [action,label] of [['export',mailImageText('Экспорт vCard','Export vCard')],['delete',t('delete')]]){const button=document.createElement('button');button.type='button';button.className='btn-secondary btn-sm';button.innerHTML=designIcon(action==='export'?'download':'delete');button.title=label;button.setAttribute('aria-label',label);button.classList.add('contact-bulk-icon');button.disabled=!contactState.selected.size||(action==='delete'&&readonly);button.onclick=()=>contactBulkAction(action);toolbar.append(button)}
 const pages=document.createElement('div');pages.className='contact-pagination';const prev=document.createElement('button'),next=document.createElement('button'),range=document.createElement('span'),size=document.createElement('select');prev.textContent='‹';next.textContent='›';prev.title=mailImageText('Предыдущая страница','Previous page');next.title=mailImageText('Следующая страница','Next page');for(const button of [prev,next]){button.type='button';button.className='btn-secondary btn-sm';button.setAttribute('aria-label',button.title)}prev.disabled=!contactState.page;next.disabled=start+visible.length>=cards.length;prev.onclick=()=>{contactState.page--;renderContactCards()};next.onclick=()=>{contactState.page++;renderContactCards()};range.textContent=(visible.length?start+1:0)+'–'+(start+visible.length)+' / '+cards.length;size.className='field-input field-input-sm';size.setAttribute('aria-label',mailImageText('Контактов на странице','Contacts per page'));for(const n of [25,50,100]){const option=document.createElement('option');option.value=n;option.textContent=n+' '+mailImageText('на странице','per page');size.append(option)}size.value=contactState.pageSize;size.onchange=()=>{contactState.pageSize=Number(size.value);contactState.page=0;renderContactCards()};pages.append(prev,range,next,size);toolbar.append(pages);
 list.innerHTML=visible.map(c=>`<li class="contact-select-row"><input type="checkbox" data-select-card="${escapeHtml(c.id)}" aria-label="${escapeHtml(mailImageText('Выбрать: ','Select: ')+(contactDisplayName(c)||c.email||''))}" ${contactState.selected.has(c.id)?'checked':''}><button type="button" class="msg-item contact-item${c.id===contactState.cardID?' is-active':''}" data-card="${escapeHtml(c.id)}"><span class="workspace-contact-avatar" aria-hidden="true">${escapeHtml(accountInitials(contactDisplayName(c)||c.email||'?'))}</span><span class="msg-from">${escapeHtml(contactDisplayName(c)||'—')}</span><span class="msg-subject">${escapeHtml(c.email||'—')}</span><span class="msg-date">${escapeHtml(c.tel||'—')}</span></button></li>`).join('')||`<li class="meta msg-empty">${escapeHtml(t('empty_contacts'))}</li>`;
 list.querySelectorAll('[data-card]').forEach(button=>button.onclick=()=>openContactCard(button.dataset.card));list.querySelectorAll('[data-select-card]').forEach(input=>input.onchange=()=>{input.checked?contactState.selected.add(input.dataset.selectCard):contactState.selected.delete(input.dataset.selectCard);renderContactCards()});
}
async function contactBulkAction(action){
 const ids=[...contactState.selected];if(!ids.length)return;if(action==='delete'&&!await askConfirm(mailImageText('Удалить выбранные контакты: ','Delete selected contacts: ')+ids.length+'?',{danger:true}))return;
 try{if(action==='export'){const cards=[];for(const id of ids){const card=await api('/api/v1/contacts/cards/'+encodeURIComponent(id));if(!card.vcard)throw Error(mailImageText('Нет данных vCard','No vCard data'));cards.push(card.vcard.trim())}const url=URL.createObjectURL(new Blob([cards.join('\r\n')+'\r\n'],{type:'text/vcard;charset=utf-8'}));const link=document.createElement('a');link.href=url;link.download='contacts.vcf';link.click();setTimeout(()=>URL.revokeObjectURL(url),1000)}else{let done=0;for(const id of ids){await api('/api/v1/contacts/cards/'+encodeURIComponent(id),{method:'DELETE'});contactState.selected.delete(id);done++}contactState.cardID='';await loadContactCards();setMsg($('contact-msg'),mailImageText('Удалено контактов: ','Contacts deleted: ')+done,'ok')}}catch(error){setMsg($('contact-msg'),error.message,'err');if(action==='delete')await loadContactCards()}
}

async function openContactCard(id) {
  contactState.cardID = id;
  document.querySelectorAll(".contact-item").forEach((el) => {
    el.classList.toggle("is-active", el.dataset.card === id);
  });
  const cached = contactState.cards.find((c) => c.id === id);
  if (cached) showContactReader(cached);
  try {
    if(cached?.readonly){showContactReader(cached);return;}
    const d = await api("/api/v1/contacts/cards/" + encodeURIComponent(id));
    showContactReader(d);
  } catch (err) {
    if (!cached) setMsg($("contact-msg"), err.message, "err");
  }
}

$("btn-contacts-refresh")?.addEventListener("click", () => refreshContacts());
$("btn-contact-new")?.addEventListener("click", () => {contactState.editing=null;if(contactState.books.find(b=>b.id===contactState.bookID)?.readonly)contactState.bookID=contactState.books.find(b=>!b.readonly)?.id||"";$("form-contact")?.reset();showContactCompose(true)});
$("btn-contact-close")?.addEventListener("click", () => showContactCompose(false));
$("contact-backdrop")?.addEventListener("click", (e) => {
  if (e.target === $("contact-backdrop")) showContactCompose(false);
});
$("btn-contact-delete")?.addEventListener("click", async () => {
  if (!contactState.cardID || !await askConfirm(t("delete_confirm"), { danger: true })) return;
  try {
    await api("/api/v1/contacts/cards/" + encodeURIComponent(contactState.cardID), { method: "DELETE" });
    contactState.cardID = "";
    await loadContactCards();
  } catch (err) {
    setMsg($("contact-msg"), err.message, "err");
  }
});
$("form-contact")?.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (!contactState.bookID) {
    try {
      const data = await api("/api/v1/contacts/books");
      contactState.bookID = (data.books || [])[0]?.id || "";
    } catch {}
  }
  if (!contactState.bookID) {
    setMsg($("contact-msg"), "no book", "err");
    return;
  }
  setMsg($("contact-msg"), "…");
  try {
    await api("/api/v1/contacts/books/" + encodeURIComponent(contactState.bookID) + "/cards", {
      method: contactState.editing ? "PUT" : "POST",
      body: JSON.stringify({
        id: contactState.editing?.id,
        uid: contactState.editing?.uid,
        fn: $("contact-fn").value,
        email: $("contact-email").value,
        tel: $("contact-tel").value,
        org: $("contact-org")?.value || "",
        note: $("contact-note")?.value || "",
      }),
    });
    setMsg($("contact-msg"), "OK", "ok");
    $("form-contact").reset();
    contactState.editing=null;
    showContactCompose(false);
    await loadContactCards();
  } catch (err) {
    setMsg($("contact-msg"), err.message, "err");
  }
});

/* —— Files —— */
function joinPath(base, name) {
  if (!base) return name;
  return base.replace(/\/+$/, "") + "/" + name;
}

function showFileReader(entry) {
  const empty = $("files-empty");
  const reader = $("files-reader");
  if (!empty || !reader) return;
  if (!entry) {
    empty.classList.remove("hidden");
    reader.classList.add("hidden");
    setMobilePane("list");
    return;
  }
  empty.classList.add("hidden");
  reader.classList.remove("hidden");
  setMobilePane("read");
  $("files-subject").textContent = entry.name || "—";
  $("files-read-path").textContent = "/" + joinPath(filesState.path, entry.name);
  $("files-read-size").textContent = entry.is_dir ? "—" : fmtBytes(entry.size || 0);
  $("files-read-type").textContent = entry.is_dir ? t("type_folder") : t("type_file");
  $("btn-files-download")?.classList.remove("hidden");
  $("btn-files-open")?.classList.toggle("hidden", !entry.is_dir);
  let preview=$('btn-files-preview');
  if(!preview){preview=document.createElement('button');preview.id='btn-files-preview';preview.type='button';preview.className='btn-secondary btn-sm';$('btn-files-download').after(preview);}
  preview.textContent=mailImageText('Просмотр','Preview');preview.hidden=entry.is_dir||!documentPreviewType(entry.name);
  let share=$('btn-files-share');if(!share){share=document.createElement('button');share.id='btn-files-share';share.type='button';share.className='btn-secondary btn-sm';$('btn-files-download').after(share);}share.hidden=false;share.textContent=mailImageText('Карточка','Details');share.onclick=()=>openFileCard(joinPath(filesState.path,entry.name),filesState.ownerID);
  preview.onclick=()=>openDocumentPreview({url:'/api/v1/files/content?path='+encodeURIComponent(joinPath(filesState.path,entry.name))+(filesState.ownerID?'&owner_id='+encodeURIComponent(filesState.ownerID):''),name:entry.name,size:entry.size});
  mountFileReaderActions(entry);
}

function selectFileEntry(name) {
  const entry = filesState.entries.find((e) => e.name === name) || null;
  filesState.selected = entry;
  document.querySelectorAll(".file-item").forEach((el) => {
    el.classList.toggle("is-active", el.dataset.name === name);
  });
  showFileReader(entry);
}

async function downloadFile(name) {
  const path=joinPath(filesState.path,name),isFolder=!!filesState.entries.find(e=>e.name===name)?.is_dir;
  setMsg($("files-msg"),t("files_preparing"));
  try {
    const headers={};if(state.tokens?.access_token)headers.Authorization="Bearer "+state.tokens.access_token;
    const res=await fetch("/api/v1/files/"+(isFolder?"archive":"content")+"?path="+encodeURIComponent(path)+(filesState.ownerID?"&owner_id="+encodeURIComponent(filesState.ownerID):""),{headers});
    if(!res.ok)throw new Error(t("files_download_error"));
    const blob=await res.blob(),a=document.createElement("a");a.href=URL.createObjectURL(blob);a.download=name+(isFolder?".zip":"");a.click();setTimeout(()=>URL.revokeObjectURL(a.href),1000);setMsg($("files-msg"),"");
  }catch(err){setMsg($("files-msg"),err.message,"err");}
}

function chatBare(jid) {
  return String(jid || "").split("/")[0].toLowerCase();
}

function stopChatLive() {
  if (typeof mmChat !== "undefined") mmChat.stop();
  chatState.historyRevision++;
  chatState.history = null;
  if (chatState.es) {
    try { chatState.es.close(); } catch {}
    chatState.es = null;
  }
}

function startChatLive() { mmChat.start(); }

function appendChatBubble(m) {
  const box = $("chat-messages");
  if (!box) return;
  if(!m.body&&!m.attachment&&!m.encrypted)return;
  const messageKey=m.id?JSON.stringify([chatBare(m.from),String(m.id)]):'';
  const existing=messageKey?Array.from(box.children).find(el=>el.dataset.messageKey===messageKey):null;
  if(existing&&!m.decrypted)return;
  box.querySelector('.chat-empty-hint')?.remove();
  const me = chatBare(chatState.me || state.email);
  const mine = chatBare(m.from) === me;
  const div = existing||document.createElement("div");
  if(messageKey)div.dataset.messageKey=messageKey;
  div.className = "chat-bubble" + (mine ? " is-mine" : "");
  div.innerHTML = `<p>${escapeHtml(m.body || "")}</p><time>${escapeHtml(m.at ? new Date(m.at).toLocaleString() : "")}</time>`;
  if(chatState.roster.find(r=>r.jid===chatState.peer)?.group){const author=document.createElement("strong");author.textContent=String(m.sender_name||'').trim()||(mine?String(state.me?.display_name||'').trim():'')||String(chatState.roster.find(r=>chatBare(r.jid)===chatBare(m.from))?.name||'').trim()||chatBare(m.from);author.title=chatBare(m.from);div.prepend(author)}
  const attachment=m.attachment||chatAttachment(m.body);
  if(m.encrypted){div.querySelector('p').textContent='🔒 OMEMO…';omemoRender(m,div)}
  if(attachment){if(m.body===attachment.url)div.querySelector("p").textContent=attachment.name;const button=document.createElement('button');button.type='button';button.className='btn-secondary btn-sm';button.textContent=mailImageText('Открыть файл: ','Open file: ')+attachment.name;button.onclick=()=>{try{const u=new URL(attachment.url,location.href);if(u.protocol!=='https:'||u.username||u.password)return;if(u.origin===location.origin)openDocumentPreview(attachment);else window.open(u.href,'_blank','noopener,noreferrer')}catch{}};div.append(button);addChatInlinePreview(div,attachment,button)}
  if(m.decrypted){div.dataset.encryption="omemo";div.title="OMEMO";omemoAttachmentBubble(m,div)}
  if(!existing)box.appendChild(div);
  return div;
}

function chatAttachment(body) {
 const lines=String(body||'').split('\n');if(lines.length===1){try{const u=new URL(lines[0]);if(u.protocol==='https:'&&!u.username&&!u.password)return {name:decodeURIComponent(u.pathname.split('/').pop())||'file',url:u.href}}catch{} }if(lines.length!==2)return null;
 try {const url=new URL(lines[1]);if(url.origin!==location.origin||!/^\/s\/[A-Za-z0-9_-]+$/.test(url.pathname)||url.search||url.hash)return null;return {name:lines[0],url:url.href}}catch{return null}
}

function scrollChatBottom() {
  const box = $("chat-messages");
  if (box) box.scrollTop = box.scrollHeight;
}

function chatPresenceValue(value) {
  return ['online','away','dnd','offline'].includes(value) ? value : 'unknown';
}

function chatPresenceDot(value) {
  const presence = chatPresenceValue(value);
  return `<span class="presence-dot" data-presence="${presence}" role="img" aria-label="${escapeHtml(t('presence_'+presence))}" title="${escapeHtml(t('presence_'+presence))}"></span>`;
}

function setChatPresenceMenu(open, returnFocus = false) {
  const menu = $('chat-presence-menu'), button = $('chat-presence-toggle');
  if (!menu || !button) return;
  menu.hidden = !open;
  button.setAttribute('aria-expanded', String(open));
  if (open) menu.querySelector('[aria-checked="true"]')?.focus();
  else if (returnFocus) button.focus();
}

function renderChatSelfPresence() {
  const button = $('chat-presence-toggle'), menu = $('chat-presence-menu');
  if (!button || !menu) return;
  const presence = chatPresenceValue(chatState.presence);
  const focusedChoice = menu.contains(document.activeElement) ? document.activeElement.dataset.presenceChoice : null;
  $('chat-self-name').textContent = state.me?.display_name || chatState.me || state.email;
  $('chat-self-email').textContent = chatState.me || state.email;
  button.querySelector('.presence-dot').dataset.presence = presence;
  button.title = button.ariaLabel = t('presence_label') + ': ' + t('presence_'+presence);
  button.disabled = chatState.presenceSaving;
  menu.setAttribute('aria-label', t('presence_label'));
  menu.innerHTML = ['online','away','dnd','offline'].map(value => `<button type="button" role="menuitemradio" aria-checked="${value===presence}" data-presence-choice="${value}">${chatPresenceDot(value)}<span>${escapeHtml(t('presence_'+value))}</span><span class="presence-check" aria-hidden="true">${value===presence?'✓':''}</span></button>`).join('');
  if (focusedChoice && !menu.hidden) menu.querySelector(`[data-presence-choice="${focusedChoice}"]`)?.focus();
}

function renderChatPeerPresence() {
 const button=$('chat-request-presence');if(!button)return;
 let label=$('chat-peer-presence');if(!label){label=document.createElement('span');label.id='chat-peer-presence';label.className='meta';label.setAttribute('role','status');button.after(label)}
 const peer=chatState.roster.find(r=>chatBare(r.jid)===chatBare(chatState.peer));
 const allowed=peer&&(peer.subscription==='to'||peer.subscription==='both'||(peer.presence&&peer.presence!=='unknown'));
 button.hidden=!!allowed||!chatState.peer||!!peer?.group||!!peer?.self;
 label.hidden=!!peer?.self||(!allowed&&!peer?.group);label.textContent=peer?.group?mailImageText('Групповой чат','Group chat'):(allowed?t('presence_'+(peer.presence||'offline')):'');
}

function renderChatRoster() {
 renderChatSelfPresence();
 renderChatPeerPresence();
 renderOMEMOButton();
  renderChatGroupButton();
  const list = $("chat-roster");
  if (!list) return;
  const peer = chatBare(chatState.peer);
  list.innerHTML = chatState.roster.filter(r=>r.self||r.group||chatBare(r.jid)!==chatBare(chatState.me||state.email)).map((r) => {
    const jid = chatBare(r.jid);
    const label = r.self ? t("chat_self_notes") : r.name || jid;
 const presence=r.group?mailImageText("Группа","Group"):t("presence_"+(r.presence||"unknown"));
    return `<li>
      <button type="button" class="msg-item${jid === peer ? " is-active" : ""}" data-jid="${escapeHtml(jid)}">
        <span class="chat-roster-name"><span class="msg-subject">${escapeHtml(label)}</span>${r.group||r.self?'':chatPresenceDot(r.presence)}</span>
        <span class="msg-date">${escapeHtml(r.group?presence:jid)}</span>
      </button>${r.subscription_request?`<section class="chat-presence-request" aria-label="${escapeHtml(t('presence_request'))}"><strong>${escapeHtml(label)}</strong><span class="meta">${escapeHtml(jid)}</span><p>${escapeHtml(t('presence_request'))}</p><div class="chat-presence-request-actions"><button type="button" class="btn-secondary btn-sm" data-sub-action="accept" data-peer="${escapeHtml(jid)}">${escapeHtml(t('presence_accept'))}</button><button type="button" class="btn-secondary btn-sm" data-sub-action="reject" data-peer="${escapeHtml(jid)}">${escapeHtml(t('presence_reject'))}</button></div></section>`:''}
    </li>`;
  }).join("") || `<li class="meta msg-empty">${escapeHtml(t("chat_select"))}</li>`;
  list.querySelectorAll("[data-jid]").forEach((btn) => {
    btn.addEventListener("click", () => openChatPeer(btn.dataset.jid));
  });
 list.querySelectorAll('[data-sub-action]').forEach(b=>b.onclick=()=>chatSubscription(b.dataset.peer,b.dataset.subAction));

}

function clearRemovedRoom(previousRoster) {
  if (!previousRoster.some(r=>r.group&&chatBare(r.jid)===chatState.peer) || chatState.roster.some(r=>chatBare(r.jid)===chatState.peer)) return;
  chatState.historyRevision++;chatState.history=null;chatState.peer='';chatState.messages=[];
  $('chat-messages')?.replaceChildren();$('chat-thread')?.classList.add('hidden');$('chat-empty')?.classList.remove('hidden');
}

async function refreshChat() { return mmChat.refresh(); }

function chatHistoryButton(history) {
  const button=history.button;
  button.hidden=history.complete;
  button.disabled=history.loading;
  button.textContent=t(history.loading?'chat_history_loading':'chat_history_older');
}

async function loadChatHistory(history) {
  if (history.loading || history.complete || chatState.history!==history) return;
  const box=$('chat-messages'),initial=!history.loaded;
  const current=()=>{history.guard();if(chatState.history!==history||chatState.historyRevision!==history.revision||chatState.peer!==history.peer)throw new Error('stale chat history')};
  history.loading=true;chatHistoryButton(history);
  try {
    const path=history.group?'/api/v1/chat/rooms/history?room='+encodeURIComponent(history.peer)+'&limit=80&before='+encodeURIComponent(history.before):'/api/v1/chat/history?with='+encodeURIComponent(history.peer)+'&limit=80';
    const data=await api(path,{_guard:current});current();
    const messages=data.messages||[],anchor=box.querySelector('.chat-bubble'),height=box.scrollHeight,top=box.scrollTop;
    // Keep live SSE messages received while the page was loading. Existing IDs
    // are skipped by appendChatBubble; older entries go before the live tail.
    for(const message of messages){const bubble=appendChatBubble(message);if(bubble&&anchor)box.insertBefore(bubble,anchor)}
    chatState.messages=[...messages,...chatState.messages];
    history.loaded=true;history.before=data.first||history.before;
    history.complete=!history.group||!!data.complete||messages.length===0;
    history.loading=false;chatHistoryButton(history);
    if(!box.querySelector('.chat-bubble')&&!box.querySelector('.chat-empty-hint')){const hint=document.createElement('p');hint.className='meta chat-empty-hint';hint.textContent=t('chat_empty');box.append(hint)}
    if(initial)scrollChatBottom();else box.scrollTop=top+box.scrollHeight-height;
    setMsg($('chat-msg'),'');
  } catch(err) {
    try{current()}catch{return}
    setMsg($('chat-msg'),err.message,'err');
  } finally {
    if(chatState.history===history){history.loading=false;chatHistoryButton(history)}
  }
}

async function openChatPeer(jid, keepPane) { return mmChat.openPeer(jid); }


function filesGoUp() {
  if (!filesState.path||filesState.listTarget||(filesState.ownerID&&filesState.path===filesState.sharedRoot)) return;
  const parts = filesState.path.split("/").filter(Boolean);
  parts.pop();
  filesState.path = parts.join("/");
  filesState.selected = null;
  refreshFiles();
}

async function refreshFiles() {
  const list = $("files-list");
  if (!list) return;
  if ($("files-path")) $("files-path").textContent = (filesState.spaceID&&filesState.spaceID===filesState.ownerID?filesState.spaceName+" /":"/") + (filesState.path || "");
  $("btn-files-up")?.classList.toggle("hidden", !filesState.path||!!filesState.listTarget||(filesState.ownerID&&filesState.path===filesState.sharedRoot));
  try {
    const requested=filesState.listTarget||filesState.path;const q = requested ? "?path=" + encodeURIComponent(requested) : "";
    const data = await api("/api/v1/files" + q);
    filesState.path=data.path??filesState.path;
    filesState.entries = data.entries || [];
    let html = "";
    if (filesState.path&&!filesState.listTarget&&(!filesState.ownerID||filesState.path!==filesState.sharedRoot)) {
      html += `<li>
        <button type="button" class="file-item is-dir" id="files-up">
          <span class="file-name">..</span>
          <span class="file-size">—</span>
          <span class="file-kind">${escapeHtml(t("type_folder"))}</span>
        </button>
      </li>`;
    }
    html += fileEntriesPage(filesState.entries).map((e) => `
      <li class="file-row">
        <button type="button" draggable="true" class="file-item${e.is_dir ? " is-dir" : ""}${filesState.selected?.name === e.name ? " is-active" : ""}" data-name="${escapeHtml(e.name)}">
          <span class="file-name">${escapeHtml(e.name)}</span>
          <span class="file-size">${e.is_dir ? "—" : escapeHtml(fmtBytes(e.size || 0))}</span>
          <span class="file-kind">${escapeHtml(e.is_dir ? t("type_folder") : t("type_file"))}</span>
        </button><button type="button" class="file-more" data-file-menu="${escapeHtml(e.name)}" aria-label="${escapeHtml(t("files_actions")+": "+e.name)}">⋯</button>
      </li>`).join("") || (!filesState.path ? `<li class="meta msg-empty">${escapeHtml(t("empty_files"))}</li>` : "");
    list.innerHTML = html;
    fileRowsRendered();
    $("files-up")?.addEventListener("click", () => filesGoUp());
    list.querySelectorAll("[data-name]").forEach((btn) => {
      btn.addEventListener("click", () => selectFileEntry(btn.dataset.name));
      btn.addEventListener("contextmenu",event=>{event.preventDefault();openFileContext(btn.dataset.name,event.clientX,event.clientY,btn);});
      btn.addEventListener("keydown",event=>{if(event.key==="ContextMenu"||(event.shiftKey&&event.key==="F10")){event.preventDefault();const rect=btn.getBoundingClientRect();openFileContext(btn.dataset.name,rect.left+20,rect.top+20,btn);}});
      btn.addEventListener("dragstart",event=>{event.dataTransfer.setData("application/x-tayga-file",JSON.stringify({path:joinPath(filesState.path,btn.dataset.name),name:btn.dataset.name}));event.dataTransfer.effectAllowed="move";});
      const entry=filesState.entries.find(item=>item.name===btn.dataset.name);
      if(entry?.is_dir){
        btn.addEventListener("dragover",event=>{event.preventDefault();event.stopPropagation();btn.classList.add("is-drop-target");});
        btn.addEventListener("dragleave",()=>btn.classList.remove("is-drop-target"));
        btn.addEventListener("drop",event=>{event.preventDefault();event.stopPropagation();btn.classList.remove("is-drop-target");handleFileDrop(event,joinPath(filesState.path,entry.name));});
      }
      btn.addEventListener("dblclick", () => {
        const entry = filesState.entries.find((e) => e.name === btn.dataset.name);
        if (entry?.is_dir) {
          filesState.path = joinPath(filesState.path, entry.name);
          filesState.selected = null;
          refreshFiles();
        } else if (entry) {
          downloadFile(entry.name);
        }
      });
    });
    list.querySelectorAll("[data-file-menu]").forEach(button=>button.onclick=()=>{const rect=button.getBoundingClientRect();openFileContext(button.dataset.fileMenu,rect.left,rect.bottom,button);});
    $("files-up")?.addEventListener("dragover",event=>event.preventDefault());
    $("files-up")?.addEventListener("drop",event=>{event.preventDefault();event.stopPropagation();handleFileDrop(event,filesState.path.split("/").slice(0,-1).join("/"));});
    if (filesState.selected) {
      const still = filesState.entries.find((e) => e.name === filesState.selected.name);
      showFileReader(still || null);
      if (!still) filesState.selected = null;
    } else {
      showFileReader(null);
    }
  } catch (err) {
    setMsg($("files-msg"), err.message, "err");
  }
}
$("btn-files-up")?.addEventListener("click", () => filesGoUp());
$("btn-files-refresh")?.addEventListener("click", () => refreshFiles());
$("btn-files-mkdir")?.addEventListener("click", async () => {
  const name = await askPrompt(t("mkdir"), { title: t("mkdir") });
  if (!name || !name.trim()) return;
  try {
    await api("/api/v1/files/mkdir", {
      method: "POST",
      body: JSON.stringify({ path: joinPath(filesState.path, name.trim()) }),
    });
    refreshFiles();
  } catch (err) { setMsg($("files-msg"), err.message, "err"); }
});
$("btn-files-download")?.addEventListener("click", () => {
  if (filesState.selected) downloadFile(filesState.selected.name);
});
$("btn-files-open")?.addEventListener("click", () => {
  if (!filesState.selected?.is_dir) return;
  filesState.path = joinPath(filesState.path, filesState.selected.name);
  filesState.selected = null;
  refreshFiles();
});
$("btn-files-delete")?.addEventListener("click", async () => {
  if (!filesState.selected) return;
  if (!await askConfirm(mailImageText("Переместить в корзину: ","Move to trash: ") + filesState.selected.name + "?")) return;
  try {
    await api("/api/v1/files?path=" + encodeURIComponent(joinPath(filesState.path, filesState.selected.name)), {
      method: "DELETE",
    });
    filesState.selected = null;
    refreshFiles();
  } catch (err) { setMsg($("files-msg"), err.message, "err"); }
});
const fileContext=document.createElement("div");
fileContext.className="files-context-menu hidden";fileContext.setAttribute("role","menu");document.body.append(fileContext);
let fileContextFocus=null;
function closeFileContext(restore=true){fileContext.classList.add("hidden");if(restore&&fileContextFocus?.isConnected)fileContextFocus.focus();}
function openFileContext(name,x,y,focus){
 selectFileEntry(name);fileContextFocus=focus;
 fileContext.innerHTML=[['rename',t('files_rename')],['download',t('download')+(filesState.selected?.is_dir?' · ZIP':'')],['delete',t('delete')]].map(([action,label])=>`<button type="button" role="menuitem" data-file-action="${action}">${escapeHtml(label)}</button>`).join('');
 fileContext.classList.remove("hidden");
 fileContext.style.left=Math.max(8,Math.min(x,innerWidth-fileContext.offsetWidth-8))+"px";
 fileContext.style.top=Math.max(8,Math.min(y,innerHeight-fileContext.offsetHeight-8))+"px";
 fileContext.querySelectorAll('[data-file-action]').forEach(button=>button.onclick=async()=>{
  const action=button.dataset.fileAction;closeFileContext();
  if(action==='download')downloadFile(name);
  else if(action==='delete')$("btn-files-delete").click();
  else {
   const updated=(await askPrompt(t('files_rename'),{value:name}))?.trim();
   if(!updated||updated===name)return;
   if(/[\\/]/.test(updated)||['.','..'].includes(updated)){setMsg($("files-msg"),t('files_name_invalid'),'err');return;}
   try {await api('/api/v1/files/move',{method:'POST',body:JSON.stringify({from:joinPath(filesState.path,name),to:joinPath(filesState.path,updated)})});filesState.selected=null;await refreshFiles();}
   catch(err){setMsg($("files-msg"),err.message,'err');}
  }
 });fileContext.querySelector('button')?.focus();
}
document.addEventListener('pointerdown',event=>{if(!fileContext.contains(event.target))closeFileContext(false);});
fileContext.addEventListener('keydown',event=>{
 if(event.key==='Escape'||event.key==='Tab'){closeFileContext();if(event.key==='Escape')event.preventDefault();return;}
 if(!['ArrowDown','ArrowUp','Home','End'].includes(event.key))return;
 event.preventDefault();const buttons=[...fileContext.querySelectorAll('button')];let i=buttons.indexOf(document.activeElement);
 i=event.key==='Home'?0:event.key==='End'?buttons.length-1:(i+(event.key==='ArrowDown'?1:-1)+buttons.length)%buttons.length;buttons[i].focus();
});
window.addEventListener('resize',()=>closeFileContext(false));
async function droppedFiles(transfer){
 const roots=[...(transfer.items||[])].map(item=>item.webkitGetAsEntry?.()).filter(Boolean);
 const files=[],folders=[];
 async function walk(entry,parent=''){
  const path=joinPath(parent,entry.name);
  if(entry.isFile){const file=await new Promise((resolve,reject)=>entry.file(resolve,reject));files.push({file,relativePath:path});}
  else if(entry.isDirectory){folders.push(path);const reader=entry.createReader();let batch;do{batch=await new Promise((resolve,reject)=>reader.readEntries(resolve,reject));for(const child of batch)await walk(child,path);}while(batch.length);}
 }
 if(roots.length){for(const entry of roots)await walk(entry);}
 else files.push(...Array.from(transfer.files));
 return {files,folders};
}
async function handleFileDrop(event,target){
 $("app-files").classList.remove('is-drag-over');
 const internal=event.dataTransfer.getData('application/x-tayga-file');
 try {
  if(internal){const item=JSON.parse(internal);await api('/api/v1/files/move',{method:'POST',body:JSON.stringify({from:item.path,to:joinPath(target,item.name)})});filesState.selected=null;await refreshFiles();}
  else {setMsg($("files-msg"),t('files_reading_drop'));const items=await droppedFiles(event.dataTransfer);await uploadFiles(items.files,target,items.folders);}
 }catch(err){setMsg($("files-msg"),err.message,'err');}
}
$("app-files")?.addEventListener('dragover',event=>{event.preventDefault();$("app-files").classList.add('is-drag-over');});
$("app-files")?.addEventListener('dragleave',event=>{if(!$("app-files").contains(event.relatedTarget))$("app-files").classList.remove('is-drag-over');});
$("app-files")?.addEventListener('drop',event=>{event.preventDefault();handleFileDrop(event,filesState.path);});

function tFmt(key, vars) {
  let s = t(key);
  for (const [k, v] of Object.entries(vars || {})) {
    s = s.replaceAll("{" + k + "}", String(v));
  }
  return s;
}

function putFileWithProgress(file, path, onProgress) {
  return putFileResumable(file,path,onProgress);
}

function renderUploadPanel(jobs) {
  const panel = $("files-upload-panel");
  const list = $("files-upload-list");
  const summary = $("files-upload-summary");
  const title = $("files-upload-title");
  if (!panel || !list) return;
  const total = jobs.length;
  const done = jobs.filter((j) => j.status === "done" || j.status === "err").length;
  const busy = jobs.some((j) => j.status === "uploading" || j.status === "waiting");
  panel.classList.toggle("hidden", total === 0);
  if (title) title.textContent = busy ? t("upload_progress") : t("upload_done");
  if (summary) summary.textContent = total ? tFmt("upload_summary", { done, total }) : "";
  list.innerHTML = jobs.map((j) => {
    const pct = j.total ? Math.min(100, Math.round((100 * j.loaded) / j.total)) : (j.status === "done" ? 100 : 0);
    const meta = fmtBytes(j.file.size) + (j.status === "uploading" || j.status === "done" ? ` · ${pct}%` : "");
    let status = t("upload_waiting");
    if (j.status === "uploading") status = t("upload_uploading") + ` ${fmtBytes(j.loaded)} / ${fmtBytes(j.total || j.file.size)}`;
    if (j.status === "done") status = t("upload_done");
    if (j.status === "err") status = t("upload_failed") + (j.error ? ": " + j.error : "");
    const cls = j.status === "done" ? " is-done" : (j.status === "err" ? " is-err" : "");
    return `<li class="files-upload-item${cls}" data-id="${escapeHtml(j.id)}">
      <span class="fu-name" title="${escapeHtml(j.relativePath || j.file.name)}">${escapeHtml(j.relativePath || j.file.name)}</span>
      <span class="fu-meta">${escapeHtml(meta)}</span>
      <div class="fu-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${pct}"><span style="width:${pct}%"></span></div>
      <span class="fu-status">${escapeHtml(status)}</span>
    </li>`;
  }).join("");
}

let filesUploading = false;
async function uploadFiles(files, targetPath=filesState.path, folders=[]) {
  if (filesUploading) {setMsg($("files-msg"),t("files_upload_busy"),"err");return;}
  filesUploading=true;
  for(const folder of folders) {
    try{await api("/api/v1/files/mkdir",{method:"POST",body:JSON.stringify({path:joinPath(targetPath,folder)})});}
    catch(err){filesUploading=false;setMsg($("files-msg"),err.message,"err");return;}
  }
  const jobs = files.map((file, i) => ({
    id: "u" + i,
    file: file.file || file,
    relativePath: file.relativePath || file.webkitRelativePath || file.name,
    loaded: 0,
    total: (file.file || file).size || 0,
    status: "waiting",
    error: "",
  }));
  const uploadBtn = $("btn-files-upload");
  uploadBtn?.classList.add("is-busy");
  renderUploadPanel(jobs);
  setMsg($("files-msg"), "");

  let ok = 0;
  let err = 0;
  for (const job of jobs) {
    job.status = "uploading";
    renderUploadPanel(jobs);
    try {
      const path = joinPath(targetPath, job.relativePath);
      await putFileWithProgress(job.file, path, (loaded, total) => {
        job.loaded = loaded;
        job.total = total || job.file.size;
        // Avoid full re-render thrash: update bar in place when possible.
        const row = document.querySelector(`.files-upload-item[data-id="${CSS.escape(job.id)}"]`);
        if (row) {
          const pct = job.total ? Math.min(100, Math.round((100 * job.loaded) / job.total)) : 0;
          const bar = row.querySelector(".fu-bar > span");
          const meta = row.querySelector(".fu-meta");
          const st = row.querySelector(".fu-status");
          const pb = row.querySelector(".fu-bar");
          if (bar) bar.style.width = pct + "%";
          if (pb) pb.setAttribute("aria-valuenow", String(pct));
          if (meta) meta.textContent = fmtBytes(job.file.size) + ` · ${pct}%`;
          if (st) st.textContent = t("upload_uploading") + ` ${fmtBytes(job.loaded)} / ${fmtBytes(job.total || job.file.size)}`;
        } else {
          renderUploadPanel(jobs);
        }
      });
      job.status = "done";
      job.loaded = job.total || job.file.size;
      ok += 1;
    } catch (ex) {
      job.status = "err";
      job.error = ex.message || String(ex);
      err += 1;
    }
    renderUploadPanel(jobs);
  }

  filesUploading=false;
  uploadBtn?.classList.remove("is-busy");
  if (err === 0) {
    setMsg($("files-msg"), tFmt("upload_ok", { n: ok }), "ok");
  } else {
    setMsg($("files-msg"), tFmt("upload_partial", { ok, err }), "err");
  }
  await refreshFiles();
  // Keep the panel visible briefly so the user sees completion, then hide on success-only.
  if (err === 0) {
    setTimeout(() => {
      const panel = $("files-upload-panel");
      if (panel && !uploadBtn?.classList.contains("is-busy")) panel.classList.add("hidden");
    }, 2200);
  }
}
$("files-upload")?.addEventListener("change",event=>{const files=Array.from(event.target.files||[]);event.target.value="";if(files.length)uploadFiles(files);});
$("files-upload-folder")?.addEventListener("change",event=>{const files=Array.from(event.target.files||[]);event.target.value="";if(files.length)uploadFiles(files);});


/* —— Notes —— */
function notePreview(n) {
  const t0 = (n.title || "").trim();
  if (t0) return t0;
  const body = (n.body_text || "").trim().split(/\r?\n/)[0] || t("note_new");
  return body.length > 72 ? body.slice(0, 72) + "…" : body;
}

function noteFolderLabel(f) {return f?.name==='notes'&&f.display_name==='Notes'?t("nav_notes"):(f?.display_name||f?.name||t("nav_notes"));}
async function refreshNotes() {
  const folders = $("note-folder-list");
  if (!folders) return;
  try {
    const data = await api("/api/v1/notes/folders");
    notesState.folders = data.folders || [];
    if (!notesState.folderID && notesState.folders.length) {
      notesState.folderID = notesState.folders[0].id;
    }
    if (notesState.folderID === "__shared__") {
      /* keep virtual shared folder */
    } else if (notesState.folderID && !notesState.folders.some((f) => f.id === notesState.folderID)) {
      notesState.folderID = notesState.folders[0]?.id || "";
    }
    const sharedActive = notesState.folderID === "__shared__";
    folders.innerHTML = notesState.folders.map((f) => {
      const label = (f.shared ? "↗ " : "") + (noteFolderLabel(f) || f.id);
      return `<li>
        <button type="button" class="folder-btn${f.id === notesState.folderID ? " is-active" : ""}" data-note-folder="${escapeHtml(f.id)}">
          <span>${escapeHtml(label)}</span>
        </button>
      </li>`;
    }).join("") + `<li>
      <button type="button" class="folder-btn${sharedActive ? " is-active" : ""}" data-note-folder="__shared__">
        <span>${escapeHtml(t("note_shared_with_me"))}</span>
      </button>
    </li>`;
    folders.querySelectorAll("[data-note-folder]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        if (!await flushNoteSave()) return;
        notesState.folderID = btn.dataset.noteFolder;
        notesState.noteID = "";showNoteEditor(null);
        folders.querySelectorAll(".folder-btn").forEach((b) => b.classList.toggle("is-active", b.dataset.noteFolder === notesState.folderID));
        loadNoteList();
      });
    });
    await loadNoteList();
  } catch (err) {
    console.error(err);
  }
}

async function loadNoteList() {
  const list = $("note-list");
  const title = $("note-folder-title");
  if (!list) return;
  if (!notesState.folderID) {
    list.innerHTML = `<li class="meta msg-empty">${escapeHtml(t("note_empty_list"))}</li>`;
    showNoteEditor(null);
    return;
  }
  const folder = notesState.folders.find((f) => f.id === notesState.folderID);
  if (title) {
    title.textContent = notesState.folderID === "__shared__"
      ? t("note_shared_with_me")
      : noteFolderLabel(folder);
  }
  try {
    const q = notesState.folderID === "__shared__"
      ? "/api/v1/notes?shared=1"
      : "/api/v1/notes?folder_id=" + encodeURIComponent(notesState.folderID);
    const data = await api(q);
    notesState.notes = data.notes || [];
    list.innerHTML = notesState.notes.map((n) => `
      <li>
        <button type="button" class="msg-item note-item${n.id === notesState.noteID ? " is-active" : ""}" data-note="${escapeHtml(n.id)}">
          <span class="msg-from">${escapeHtml(notePreview(n))}</span>
          <span class="msg-subject">${escapeHtml((n.body_text || "").trim().slice(0, 80))}</span>
          <span class="msg-date">${escapeHtml(n.shared || n.user_id !== folder?.owner_id ? "↗" : "")}</span>
        </button>
      </li>`).join("") || `<li class="meta msg-empty">${escapeHtml(t("note_empty_list"))}</li>`;
    list.querySelectorAll("[data-note]").forEach((btn) => {
      btn.addEventListener("click", () => openNote(btn.dataset.note));
    });
    if (notesState.noteID) openNote(notesState.noteID);
    else showNoteEditor(null);
  } catch (err) {
    list.innerHTML = `<li class="meta msg-empty">${escapeHtml(err.message)}</li>`;
  }
}

function showNoteEditor(n) {
  noteOpenGeneration++;notesState.conflictETag="";$("note-conflict-actions")?.classList.add("hidden");
  const empty = $("note-empty");
  const ed = $("note-editor");
  if (!empty || !ed) return;
  if (!n) {
    clearTimeout(notesState.saveTimer);notesState.dirty=false;
    empty.classList.remove("hidden");
    ed.classList.add("hidden");
    return;
  }
  empty.classList.add("hidden");
  ed.classList.remove("hidden");
  notesState.dirty=false;notesState.revision=0;
  notesState.etag = n.etag || "";notesState.etags[n.id]=notesState.etag;
  notesState.rights = n.rights || "write";
  const ro = notesState.rights !== "write";
  $("note-title").value = n.title || "";
  $("note-title").readOnly = ro;
  const body = $("note-body");
  body.innerHTML = n.body_html || "";
  body.contentEditable = ro ? "false" : "true";
  body.querySelectorAll('input[type="checkbox"]').forEach(cb=>{cb.disabled=ro;cb.setAttribute("aria-label",t("note_checklist"));});
  document.querySelector(".note-format-actions")?.classList.toggle("hidden",ro);
  const badge = $("note-shared-badge");
  const folder = notesState.folders.find((f) => f.id === notesState.folderID);
  const isShared = notesState.folderID === "__shared__" || !!folder?.shared
    || !!(n.user_id && state.me?.id && n.user_id !== state.me.id);
  if (badge) badge.classList.toggle("hidden", !isShared);
  $("note-save-status").textContent = "";setMsg($("note-attachment-status"),"");
  $("btn-note-save")?.classList.toggle("hidden", ro);
  $("btn-note-delete")?.classList.toggle("hidden", ro);
  $("btn-note-checklist")?.classList.toggle("hidden", ro);
  $("btn-note-draw")?.classList.toggle("hidden", ro);
  $("note-attach-input")?.closest("label")?.classList.toggle("hidden", ro);
  renderNoteAttachments(n.attachments || []);
  $("note-draw-wrap")?.classList.add("hidden");
}

function renderNoteAttachments(atts) {
  notesState.attachments=atts||[];
  const visible=notesState.attachments.filter(a=>a.kind!=='drawing');
  $('note-attachments').classList.toggle('hidden',!visible.length);$('note-attachment-count').textContent=String(visible.length);
  $('note-attach-list').innerHTML=visible.map(a=>`<li><button type="button" class="note-attachment-download" data-note-download="${escapeHtml(a.id)}" title="${escapeHtml(a.filename)}"><span class="note-attachment-name">${escapeHtml(a.filename)}</span><span class="meta">${fmtBytes(a.size)} · ${t('download')}</span></button>${notesState.rights==='write'?`<button type="button" class="btn-secondary btn-sm btn-ico" data-note-attachment-delete="${escapeHtml(a.id)}" aria-label="${escapeHtml(t('delete')+': '+a.filename)}">×</button>`:''}</li>`).join('');
}
let noteOpenGeneration=0,noteSaveQueue=Promise.resolve();
async function openNote(id) {
 const generation=++noteOpenGeneration;
 if(!await flushNoteSave()||generation!==noteOpenGeneration)return;
 const activeID=notesState.noteID,etagAtStart=notesState.etags[id];
 try {
  const n=await api('/api/v1/notes/'+encodeURIComponent(id));if(generation!==noteOpenGeneration)return;
  // Keep edits made while this read request was in flight.
  if(activeID===id&&(notesState.dirty||notesState.etags[id]!==etagAtStart))return;
  if(!await flushNoteSave()||generation!==noteOpenGeneration)return;
  notesState.noteID=id;
  document.querySelectorAll('#note-list [data-note]').forEach(el=>el.classList.toggle('is-active',el.dataset.note===id));
  showNoteEditor(n);setMobilePane('read');
 }catch(err){if(generation===noteOpenGeneration)setMsg($('note-save-status'),err.message,'err');}
}

function scheduleNoteSave() {
 if(notesState.rights!=='write'||!notesState.noteID)return;
 notesState.dirty=true;notesState.revision++;$('note-save-status').textContent=t('note_unsaved');clearTimeout(notesState.saveTimer);
 notesState.saveTimer=setTimeout(()=>saveNote(false),700);
}
async function flushNoteSave() {clearTimeout(notesState.saveTimer);await noteSaveQueue;if(!notesState.noteID){notesState.dirty=false;return true;}while(notesState.dirty){if(!await saveNote(false))return false;}return true;}
function saveNote(manual) {
 if(!notesState.noteID||notesState.rights!=='write')return Promise.resolve(true);
 clearTimeout(notesState.saveTimer);
 const snapshot={id:notesState.noteID,revision:notesState.revision,title:$('note-title').value,body:$('note-body').innerHTML};
 const operation=async()=>{
  if(notesState.noteID===snapshot.id)$('note-save-status').textContent=t('note_saving');
  try {
   const etag=notesState.etags[snapshot.id]||'';
   const n=await api('/api/v1/notes/'+encodeURIComponent(snapshot.id),{method:'PATCH',headers:{'If-Match':etag},body:JSON.stringify({title:snapshot.title,body_html:snapshot.body,etag})});
   notesState.etags[snapshot.id]=n.etag;
   if(notesState.noteID===snapshot.id){notesState.etag=n.etag;if(notesState.revision===snapshot.revision){notesState.dirty=false;$('note-save-status').textContent=t('note_saved');$('note-conflict-actions').classList.add('hidden');notesState.conflictETag='';}}
   const idx=notesState.notes.findIndex(x=>x.id===n.id);if(idx>=0)notesState.notes[idx]=Object.assign(notesState.notes[idx],n);
   const btn=document.querySelector(`#note-list [data-note="${CSS.escape(n.id)}"]`);if(btn){btn.querySelector('.msg-from').textContent=notePreview(n);btn.querySelector('.msg-subject').textContent=(n.body_text||'').trim().slice(0,80);}
   return true;
  }catch(err){if(notesState.noteID===snapshot.id){notesState.dirty=true;if(err.status===409){notesState.conflictETag=err.data?.etag||err.data?.note?.etag||'';$('note-conflict-actions').classList.remove('hidden');$('note-conflict-overwrite').disabled=!notesState.conflictETag;}$('note-save-status').textContent=err.status===409?t('note_conflict'):t('note_save_error')+' '+err.message;}return false;}
 };
 const result=noteSaveQueue.then(operation);noteSaveQueue=result.catch(()=>false);return result;
}

$('note-conflict-copy')?.addEventListener('click',async()=>{const text=$('note-title').value+'\n\n'+$('note-body').innerText;try{await navigator.clipboard.writeText(text);}catch{const selection=getSelection(),range=document.createRange();range.selectNodeContents($('note-body'));selection.removeAllRanges();selection.addRange(range);}});
$('note-conflict-reload')?.addEventListener('click',async()=>{if(!await askConfirm(t('note_reload_confirm'),{danger:true}))return;const id=notesState.noteID;clearTimeout(notesState.saveTimer);await noteSaveQueue;try{const n=await api('/api/v1/notes/'+encodeURIComponent(id));if(notesState.noteID===id)showNoteEditor(n);}catch(err){setMsg($('note-save-status'),err.message,'err');}});
$('note-conflict-overwrite')?.addEventListener('click',()=>{if(!notesState.conflictETag)return;notesState.etags[notesState.noteID]=notesState.conflictETag;saveNote(true);});

$("btn-note-new")?.addEventListener("click", async () => {
  if(!await flushNoteSave())return;
  let folderID = notesState.folderID;
  if (!folderID || folderID === "__shared__") {
    folderID = notesState.folders.find((f) => !f.shared)?.id || notesState.folders[0]?.id;
  }
  if (!folderID) return;
  try {
    const n = await api("/api/v1/notes", {
      method: "POST",
      body: JSON.stringify({ folder_id: folderID, title: "", body_html: "<p></p>" }),
    });
    notesState.folderID = folderID;
    notesState.noteID = n.id;showNoteEditor(n);
    await refreshNotes();
    await openNote(n.id);
  } catch (err) {
    await askConfirm(err.message, { title: t("nav_notes") });
  }
});

$("btn-note-folder-add")?.addEventListener("click", async () => {
  if(!await flushNoteSave())return;
  const name = await askPrompt(t("note_folder_name"), { title: t("note_folder_new") });
  if (!name || !String(name).trim()) return;
  try {
    const f = await api("/api/v1/notes/folders", {
      method: "POST",
      body: JSON.stringify({ display_name: String(name).trim() }),
    });
    notesState.folderID = f.id;
    await refreshNotes();
  } catch (err) {
    await askConfirm(err.message, { title: t("note_folder_new") });
  }
});

$("btn-notes-refresh")?.addEventListener("click", () => refreshNotes());
$("btn-note-save")?.addEventListener("click", () => saveNote(true));
$("note-title")?.addEventListener("input", scheduleNoteSave);
$("note-body")?.addEventListener("input", scheduleNoteSave);
$("note-body")?.addEventListener("paste",event=>{if(notesState.rights!=="write")return;event.preventDefault();if(event.clipboardData.files.length){uploadNoteAttachments(Array.from(event.clipboardData.files));return;}document.execCommand("insertText",false,event.clipboardData.getData("text/plain"));scheduleNoteSave();});

function makeNoteTask(content='') {
 const li=document.createElement('li');li.dataset.type='taskItem';li.dataset.checked='false';
 const cb=document.createElement('input');cb.type='checkbox';cb.contentEditable='false';cb.setAttribute('aria-label',t('note_checklist'));
 const text=document.createElement('div');text.dataset.taskText='true';text.innerHTML=content||'<br>';li.append(cb,text);return li;
}
function focusNoteTask(li) {const text=li.querySelector('[data-task-text]'),range=document.createRange();range.selectNodeContents(text);range.collapse(true);const selection=getSelection();selection.removeAllRanges();selection.addRange(range);$('note-body').focus();}
document.querySelector('.note-format-actions')?.addEventListener('mousedown',event=>{if(event.target.closest('button'))event.preventDefault();});
document.querySelectorAll('[data-note-command]').forEach(button=>button.addEventListener('click',()=>{
 if(notesState.rights!=='write')return;
 const body=$('note-body'),selection=getSelection(),anchor=selection?.anchorNode;
 const task=anchor&&body.contains(anchor)?(anchor.nodeType===1?anchor:anchor.parentElement).closest('li[data-type="taskItem"]'):null;
 if(task){const old=task.parentElement,list=document.createElement(button.dataset.noteCommand==='insertOrderedList'?'ol':'ul');for(const li of [...old.children]){const text=li.querySelector('[data-task-text]');li.replaceChildren(...text.childNodes);delete li.dataset.type;delete li.dataset.checked;list.append(li);}old.replaceWith(list);const range=document.createRange();range.selectNodeContents(task);range.collapse(false);selection.removeAllRanges();selection.addRange(range);body.focus();}
 else {body.focus();document.execCommand(button.dataset.noteCommand,false);}
 scheduleNoteSave();
}));
$('btn-note-checklist')?.addEventListener('click',()=>{
 const body=$('note-body');if(notesState.rights!=='write')return;
 const selection=getSelection();const anchor=selection?.anchorNode;const inside=anchor&&body.contains(anchor);
 const current=inside?(anchor.nodeType===1?anchor:anchor.parentElement).closest('li[data-type="taskItem"]'):null;
 const li=makeNoteTask();
 if(current)current.after(li);
 else {const ul=document.createElement('ul');ul.dataset.type='checklist';ul.append(li);let block=inside?(anchor.nodeType===1?anchor:anchor.parentElement):null;while(block&&block.parentElement!==body)block=block.parentElement;if(block&&block!==body)block.after(ul);else body.append(ul);}
 focusNoteTask(li);scheduleNoteSave();
});
$('note-body')?.addEventListener('change',event=>{if(event.target.type!=='checkbox'||notesState.rights!=='write')return;const cb=event.target;cb.toggleAttribute('checked',cb.checked);cb.closest('li').dataset.checked=String(cb.checked);scheduleNoteSave();});
$('note-body')?.addEventListener('keydown',event=>{
 if(event.key!=='Enter'||event.shiftKey||event.isComposing||notesState.rights!=='write')return;
 const selection=getSelection(),anchor=selection?.anchorNode;if(!anchor||!$('note-body').contains(anchor))return;
 const li=(anchor.nodeType===1?anchor:anchor.parentElement).closest('li[data-type="taskItem"]');if(!li)return;event.preventDefault();
 const text=li.querySelector('[data-task-text]');
 if(!text.textContent.trim()) {const ul=li.parentElement,p=document.createElement('p');p.innerHTML='<br>';ul.after(p);li.remove();if(!ul.children.length)ul.remove();const range=document.createRange();range.selectNodeContents(p);range.collapse(true);selection.removeAllRanges();selection.addRange(range);}
 else {const next=makeNoteTask();const range=selection.getRangeAt(0).cloneRange();range.deleteContents();range.setEnd(text,text.childNodes.length);const tail=range.extractContents();const nextText=next.querySelector('[data-task-text]');nextText.replaceChildren(tail);if(!nextText.childNodes.length)nextText.innerHTML='<br>';li.after(next);focusNoteTask(next);}
 scheduleNoteSave();
});

$("btn-note-delete")?.addEventListener("click", async () => {
  if (!notesState.noteID) return;
  if (!(await askConfirm(t("delete_confirm"), { danger: true }))) return;
  try {
    clearTimeout(notesState.saveTimer);await noteSaveQueue;
    await api("/api/v1/notes/" + encodeURIComponent(notesState.noteID), { method: "DELETE" });
    notesState.noteID = "";
    await loadNoteList();
  } catch (err) {
    await askConfirm(err.message, { title: t("nav_notes") });
  }
});

let noteUploading=false;
async function uploadNoteAttachments(files) {
 const id=notesState.noteID;if(!id||notesState.rights!=='write'||noteUploading)return;
 noteUploading=true;$('note-attach-input').disabled=true;setMsg($('note-attachment-status'),t('note_uploading'));
 try {
  for(const file of files){if(file.size>32*1024*1024)throw new Error(file.name+': '+t('note_upload_limit'));const fd=new FormData();fd.append('file',file);const headers={};if(state.tokens?.access_token)headers.Authorization='Bearer '+state.tokens.access_token;const res=await fetch('/api/v1/notes/'+encodeURIComponent(id)+'/attachments',{method:'POST',headers,body:fd});if(!res.ok)throw new Error((await res.json().catch(()=>({}))).error||res.statusText);if(notesState.noteID===id){const data=await api('/api/v1/notes/'+encodeURIComponent(id)+'/attachments');if(notesState.noteID===id)renderNoteAttachments(data.attachments);}}
  if(notesState.noteID===id)setMsg($('note-attachment-status'),t('note_upload_done'),'ok');
 }catch(err){if(notesState.noteID===id)setMsg($('note-attachment-status'),err.message,'err');}
 finally {noteUploading=false;$('note-attach-input').disabled=false;}
}
$('note-attach-input')?.addEventListener('change',event=>{const files=Array.from(event.target.files||[]);event.target.value='';if(files.length)uploadNoteAttachments(files);});
$('note-attach-list')?.addEventListener('click',async event=>{
 const button=event.target.closest('[data-note-download],[data-note-attachment-delete]');if(!button)return;
 const id=notesState.noteID,att=notesState.attachments.find(a=>a.id===(button.dataset.noteDownload||button.dataset.noteAttachmentDelete));if(!att)return;
 if(button.dataset.noteAttachmentDelete&&!await askConfirm(t('note_attachment_delete')+'\n'+att.filename,{danger:true}))return;
 button.disabled=true;
 try {
  const path='/api/v1/notes/attachments/'+encodeURIComponent(att.id);
  if(button.dataset.noteDownload&&documentPreviewType(att.filename)){await openDocumentPreview({url:path,name:att.filename,size:att.size});}
  else if(button.dataset.noteDownload){const headers={};if(state.tokens?.access_token)headers.Authorization='Bearer '+state.tokens.access_token;const res=await fetch(path,{headers});if(!res.ok)throw new Error(t('files_download_error'));const blob=await res.blob(),a=document.createElement('a');a.href=URL.createObjectURL(blob);a.download=att.filename;a.click();setTimeout(()=>URL.revokeObjectURL(a.href),1000);}
  else {await api(path,{method:'DELETE'});if(notesState.noteID===id){const data=await api('/api/v1/notes/'+encodeURIComponent(id)+'/attachments');if(notesState.noteID===id)renderNoteAttachments(data.attachments);}}
 }catch(err){if(notesState.noteID===id)setMsg($('note-attachment-status'),err.message,'err');}finally{button.disabled=false;}
});
$('note-body')?.addEventListener('dragover',event=>{if(event.dataTransfer.types.includes('Files')&&notesState.rights==='write'){event.preventDefault();$('note-body').classList.add('is-drop-target');}});
$('note-body')?.addEventListener('dragleave',()=>$('note-body').classList.remove('is-drop-target'));
$('note-body')?.addEventListener('drop',event=>{if(event.dataTransfer.files.length){event.preventDefault();$('note-body').classList.remove('is-drop-target');uploadNoteAttachments(Array.from(event.dataTransfer.files));}});

let noteDrawCtx = null;
let noteDrawing = false;
$("btn-note-draw")?.addEventListener("click", () => {
  const wrap = $("note-draw-wrap");
  const canvas = $("note-draw-canvas");
  if (!wrap || !canvas) return;
  wrap.classList.remove("hidden");$("note-draw-dialog").showModal();
  noteDrawCtx = canvas.getContext("2d");
  noteDrawCtx.clearRect(0,0,canvas.width,canvas.height);
  noteDrawCtx.strokeStyle = "#1a1a1a";
  noteDrawCtx.lineWidth = 2;
  noteDrawCtx.lineCap = "round";
});
function noteDrawPos(e, canvas) {
  const r = canvas.getBoundingClientRect();
  const pt = e.touches ? e.touches[0] : e;
  return { x: (pt.clientX - r.left) * (canvas.width / r.width), y: (pt.clientY - r.top) * (canvas.height / r.height) };
}
["mousedown", "touchstart"].forEach((ev) => {
  $("note-draw-canvas")?.addEventListener(ev, (e) => {
    noteDrawing = true;
    const p = noteDrawPos(e, e.target);
    noteDrawCtx?.beginPath();
    noteDrawCtx?.moveTo(p.x, p.y);
    e.preventDefault();
  }, { passive: false });
});
["mousemove", "touchmove"].forEach((ev) => {
  $("note-draw-canvas")?.addEventListener(ev, (e) => {
    if (!noteDrawing || !noteDrawCtx) return;
    const p = noteDrawPos(e, e.target);
    noteDrawCtx.lineTo(p.x, p.y);
    noteDrawCtx.stroke();
    e.preventDefault();
  }, { passive: false });
});
["mouseup", "mouseleave", "touchend", "touchcancel"].forEach((ev) => {
  $("note-draw-canvas")?.addEventListener(ev, () => { noteDrawing = false; });
});
$("btn-note-draw-cancel")?.addEventListener("click", () => {
  $("note-draw-dialog").close();
  $("note-draw-wrap")?.classList.add("hidden");
});
$("btn-note-draw-save")?.addEventListener("click", async () => {
  if (!notesState.noteID) return;
  const canvas = $("note-draw-canvas");
  try {
    if(!await flushNoteSave())return;
    const result=await api("/api/v1/notes/" + encodeURIComponent(notesState.noteID) + "/drawing", {
      method: "POST",
      body: JSON.stringify({ strokes: "[]", preview_png: canvas.toDataURL("image/png") }),
    });
    $("note-draw-wrap")?.classList.add("hidden");$("note-draw-dialog").close();
    if(result.note)showNoteEditor(result.note);
  } catch (err) {
    await askConfirm(err.message, { title: t("note_draw") });
  }
});

$('btn-note-history')?.addEventListener('click', async () => {
 if (!await flushNoteSave()) return;
 const id = notesState.noteID;
 if (!id) return;
 const dialog = document.createElement('dialog');
 dialog.className = 'migration-dialog'; dialog.setAttribute('aria-label', t('note_history'));
 const title = document.createElement('h3'); title.textContent = t('note_history');
 const close = document.createElement('button'); close.type = 'button'; close.className = 'btn-secondary'; close.textContent = t('close'); close.onclick = () => dialog.close();
 const list = document.createElement('div');
 const status = document.createElement('p'); status.className = 'msg'; status.setAttribute('role', 'status');
 dialog.append(title, list, status, close); document.body.append(dialog);
 dialog.addEventListener('close', () => dialog.remove(), {once:true}); dialog.showModal();
 try {
  const data = await api('/api/v1/notes/' + encodeURIComponent(id) + '/versions');
  if (!dialog.isConnected) return;
  if (!data.versions.length) list.textContent = t('note_history_empty');
  for (const version of data.versions) {
   const row = document.createElement('details');
   const summary = document.createElement('summary'); summary.textContent = new Date(version.saved_at).toLocaleString() + ' · ' + (version.title || t('note_new'));
   const preview = document.createElement('p'); preview.style.whiteSpace = 'pre-wrap'; preview.style.overflowWrap = 'anywhere'; preview.textContent = version.body_text;
   row.append(summary, preview);
   if (notesState.rights === 'write') {
    const restore = document.createElement('button'); restore.type = 'button'; restore.className = 'btn-secondary'; restore.textContent = t('note_restore');
    restore.onclick = async () => {
     if (notesState.noteID !== id || !await flushNoteSave()) return;
     restore.disabled = true;
     try {
      const revision = notesState.revision, etag = notesState.etags[id];
      const note = await api('/api/v1/notes/' + encodeURIComponent(id) + '/versions/' + encodeURIComponent(version.id) + '/restore', {method:'POST', body:JSON.stringify({etag})});
      if (notesState.noteID === id && notesState.revision === revision && !notesState.dirty) showNoteEditor(note);
      await refreshNotes(); dialog.close();
     } catch (err) { setMsg(status, err.message, 'err'); }
     finally { restore.disabled = false; }
    };
    row.append(restore);
   }
   list.append(row);
  }
 } catch (err) { setMsg(status, err.message, 'err'); }
});

async function openNoteShare(kind) {
  notesState.shareTarget = kind; // folder | note
  $("note-share-backdrop")?.classList.remove("hidden");
  setMsg($("note-share-msg"), "");
  await refreshNoteShareACL();
}

async function refreshNoteShareACL() {
  const ul = $("note-share-acl");
  if (!ul) return;
  try {
    let path = "";
    if (notesState.shareTarget === "folder" && notesState.folderID && notesState.folderID !== "__shared__") {
      path = "/api/v1/notes/folders/" + encodeURIComponent(notesState.folderID) + "/acl";
    } else if (notesState.shareTarget === "note" && notesState.noteID) {
      path = "/api/v1/notes/" + encodeURIComponent(notesState.noteID) + "/acl";
    } else {
      ul.innerHTML = "";
      return;
    }
    const data = await api(path);
    ul.innerHTML = (data.acl || []).map((e) => `
      <li class="folder-btn" style="justify-content:space-between">
        <span>${escapeHtml(e.email || e.user_id)} · ${escapeHtml(e.rights)}</span>
        <button type="button" class="btn-secondary btn-sm" data-revoke="${escapeHtml(e.user_id)}">${escapeHtml(t("note_revoke"))}</button>
      </li>`).join("") || `<li class="meta">${escapeHtml(t("note_empty_list"))}</li>`;
    ul.querySelectorAll("[data-revoke]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        await api(path + "?user_id=" + encodeURIComponent(btn.dataset.revoke), { method: "DELETE" });
        await refreshNoteShareACL();
      });
    });
  } catch (err) {
    setMsg($("note-share-msg"), err.message, "err");
  }
}

$("btn-note-folder-share")?.addEventListener("click", () => openNoteShare("folder"));
$("btn-note-share")?.addEventListener("click", () => openNoteShare("note"));
$("btn-note-share-close")?.addEventListener("click", () => $("note-share-backdrop")?.classList.add("hidden"));
$("form-note-share")?.addEventListener("submit", async (e) => {
  e.preventDefault();
  let path = "";
  if (notesState.shareTarget === "folder" && notesState.folderID && notesState.folderID !== "__shared__") {
    path = "/api/v1/notes/folders/" + encodeURIComponent(notesState.folderID) + "/acl";
  } else if (notesState.shareTarget === "note" && notesState.noteID) {
    path = "/api/v1/notes/" + encodeURIComponent(notesState.noteID) + "/acl";
  } else return;
  try {
    await api(path, {
      method: "PUT",
      body: JSON.stringify({
        email: $("note-share-email").value.trim(),
        rights: $("note-share-rights").value || "write",
      }),
    });
    $("note-share-email").value = "";
    setMsg($("note-share-msg"), t("note_saved"), "ok");
    await refreshNoteShareACL();
  } catch (err) {
    setMsg($("note-share-msg"), err.message, "err");
  }
});

/* —— Nav / i18n —— */
document.querySelectorAll(".nav-btn").forEach((btn) => {
  btn.addEventListener("click", () => showApp(btn.dataset.app));
});
document.querySelectorAll("[data-pane-back]").forEach((btn) => {
  btn.addEventListener("click", () => setMobilePane("list"));
});
$("btn-nav-toggle")?.addEventListener("click", () => {
  setNavOpen(!$("view-account")?.classList.contains("nav-open"));
});
$("nav-backdrop")?.addEventListener("click", () => setNavOpen(false));
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape" && $("view-account")?.classList.contains("nav-open")) {
    setNavOpen(false);
  }
});
$("lang-select")?.addEventListener("change", (e) => {
  $("topbar-language").open=false;
  applyLang(e.target.value);
  if (state.email) refreshMail();
  renderThemeGallery(normalizeThemeKey(localStorage.getItem("tayga.theme") || "random"));
  updateNavUser(state.email, !$("nav-admin")?.classList.contains("hidden"));
});
applyLang(lang);
renderThemeGallery(normalizeThemeKey(localStorage.getItem("tayga.theme") || "random"));
updateNavUser(state.email || localStorage.getItem("tayga.email") || "", false);

// Restore session — invalid/expired tokens send user back to login
(async function restoreSession() {
if (mobileWorkspace) {
  if (persistentPWA && !localStorage.getItem("tayga.pwa.locked") && navigator.onLine) {
    $("auth-layout")?.classList.add("hidden");
    try {
      const response = await requestPWASession();
      if (response.ok && !localStorage.getItem("tayga.pwa.locked")) {
        const data = await response.json();
        if (data.tokens?.access_token) {
          enterAccount(data.tokens, data.email);
          return;
        }
      }
    } catch (_) {
      // A network failure leaves the offline workspace entry available.
    }
  }
  showPWALogin();
  return;
}
if (videoGuestPage) {
  $("auth-layout").classList.add("hidden");
  return;
}
try {
  const tok = JSON.parse(localStorage.getItem("tayga.tokens") || "null");
  const email = localStorage.getItem("tayga.email") || "";
    if (!tok?.access_token) {
      show("view-login");
      return;
    }
    state.tokens = tok;
    state.email = email;
    $("auth-layout")?.classList.add("hidden");
    await api("/api/v1/me");
    enterAccount(state.tokens, email || state.email);
  } catch {
    forceLogin(t("session_expired"));
  }
})();

const calendarPropertiesDialog=document.createElement('dialog');
calendarPropertiesDialog.id='calendar-properties-dialog';calendarPropertiesDialog.className='migration-dialog calendar-properties-dialog';
calendarPropertiesDialog.setAttribute('aria-labelledby','calendar-properties-title');document.body.append(calendarPropertiesDialog);
let calendarPropertiesID='',calendarPropertiesBusy=false;
calendarPropertiesDialog.addEventListener('cancel',event=>{if(calendarPropertiesBusy)event.preventDefault();});
calendarPropertiesDialog.addEventListener('close',()=>{calendarPropertiesID='';calendarPropertiesDialog.innerHTML='';});
function calendarPropertiesPath(){return '/api/v1/calendar/calendars/'+encodeURIComponent(calendarPropertiesID);}
async function openCalendarProperties(id) {
 try {
  const props=await api('/api/v1/calendar/calendars/'+encodeURIComponent(id));
  calendarPropertiesID=id;renderCalendarProperties(props);
  calendarPropertiesDialog.showModal();$('calendar-property-name').focus();
  if(props.owned)await loadCalendarAccess();
 }catch(err){setMsg($('cal-msg'),err.message,'err');}
}
function renderCalendarProperties(props) {
 const owned=props.owned,disabled=owned?'':'disabled';
 calendarPropertiesDialog.innerHTML=`<header class="dialog-head"><h2 id="calendar-properties-title">${t('cal_properties')}</h2><button type="button" class="btn-secondary btn-ico" data-cal-action="close" aria-label="${t('close')}">×</button></header>
 <div class="calendar-properties-body"><form id="calendar-property-form"><div class="calendar-property-grid"><div><label class="field-label" for="calendar-property-name">${t('cal_name')}</label><input class="field-input" id="calendar-property-name" required maxlength="200" value="${escapeHtml(props.display_name||'')}" ${disabled}></div><div><label class="field-label" for="calendar-property-color">${t('cal_color')}</label><input type="color" class="field-input" id="calendar-property-color" value="${/^#[0-9a-fA-F]{6}$/.test(props.color)?props.color:'#c77c35'}" ${disabled}></div></div><label class="field-label" for="calendar-property-description">${t('cal_description')}</label><textarea class="field-input" id="calendar-property-description" maxlength="4000" rows="2" ${disabled}>${escapeHtml(props.description||'')}</textarea>${owned?`<button class="btn-spray" type="submit">${t('save')}</button>`:''}</form>
 ${owned?`<section><h3>${t('cal_access')}</h3><p class="meta">${t('cal_access_hint')}</p><ul id="calendar-access-list"></ul><form id="calendar-access-form" class="calendar-access-form"><input class="field-input" id="calendar-access-email" type="email" required placeholder="user@example.com" aria-label="Email"><select class="field-input" id="calendar-access-rights" aria-label="${t('cal_access')}"><option value="read">${t('cal_read')}</option><option value="write">${t('cal_write')}</option></select><button class="btn-secondary" type="submit">${t('cal_grant')}</button></form></section>
 <section><h3>${t('cal_public')}</h3><p class="meta">${t('cal_public_hint')}</p><div id="calendar-public-controls"></div></section>`:''}</div>
 <p id="calendar-properties-msg" class="msg" role="status"></p><footer class="actions">${props.deletable?`<button class="btn-secondary" data-cal-action="delete" type="button">${t('cal_delete')}</button>`:''}<button class="btn-secondary" type="button" data-cal-action="close">${t('close')}</button></footer>`;
 if(owned){renderCalendarPublic(props);
 const section=document.createElement('section'),heading=document.createElement('h3');heading.textContent=mailImageText('Ссылки на календарь','Calendar links');section.append(heading);
 const hint=document.createElement('p');hint.className='meta';hint.textContent=mailImageText('Доступ с авторизацией: CalDAV — синхронизация, ICS — подписка, XML — данные WebDAV.','Authenticated access: CalDAV synchronization, ICS subscription, WebDAV XML data.');section.append(hint);
 for(const [kind,url] of Object.entries(props.links||{})){const row=document.createElement('div');row.className='calendar-link-row';const label=document.createElement('label');label.textContent=({caldav:'CalDAV URL',ics:'WebDAV ICS URL',xml:'WebDAV XML URL'})[kind]||kind;const input=document.createElement('input');input.className='field-input';input.readOnly=true;input.value=url;input.setAttribute('aria-label',label.textContent);const copy=document.createElement('button');copy.className='btn-secondary btn-sm';copy.type='button';copy.textContent=t('cal_copy');copy.onclick=async()=>{try{await navigator.clipboard.writeText(url);setMsg($('calendar-properties-msg'),mailImageText('Ссылка скопирована','Link copied'),'ok')}catch{input.select();setMsg($('calendar-properties-msg'),mailImageText('Скопируйте выделенную ссылку','Copy the selected link'))}};row.append(label,input,copy);section.append(row);}
 calendarPropertiesDialog.querySelector('.calendar-properties-body').append(section);
}
 mountCalendarPropertyTabs(props);
}
function renderCalendarPublic(props) {
 const active=props.public_enabled;
 $('calendar-public-controls').innerHTML=`${active?`<input class="field-input" id="calendar-public-url" readonly value="${escapeHtml(props.public_url)}" aria-label="${t('cal_public')}">`:''}<div class="actions"><button class="btn-secondary" type="button" data-cal-action="${active?'unpublish':'publish'}">${t(active?'cal_unpublish':'cal_publish')}</button>${active?`<button class="btn-secondary" type="button" data-cal-action="copy">${t('cal_copy')}</button><button class="btn-secondary" type="button" data-cal-action="rotate">${t('cal_rotate')}</button>`:''}</div>`;
}
async function loadCalendarAccess() {
 const data=await api(calendarPropertiesPath()+'/acl');
 $('calendar-access-list').innerHTML=(data.acl||[]).map(e=>`<li><span>${escapeHtml(e.email)} · ${t(e.rights==='write'?'cal_write':'cal_read')}</span><button class="btn-secondary btn-sm" type="button" data-cal-revoke="${escapeHtml(e.user_id)}">${t('cal_revoke')}</button></li>`).join('');
}
async function calendarPropertiesOperation(operation) {
 if(calendarPropertiesBusy)return;calendarPropertiesBusy=true;
 calendarPropertiesDialog.querySelectorAll('button').forEach(b=>b.disabled=true);
 try {await operation();}catch(err){setMsg($('calendar-properties-msg'),err.message,'err');}
 finally {calendarPropertiesBusy=false;calendarPropertiesDialog.querySelectorAll('button').forEach(b=>b.disabled=false);}
}
calendarPropertiesDialog.addEventListener('submit',event=>{
 event.preventDefault();
 calendarPropertiesOperation(async()=>{
  if(event.target.id==='calendar-property-form') {
   await api(calendarPropertiesPath(),{method:'PATCH',body:JSON.stringify({display_name:$('calendar-property-name').value.trim(),description:$('calendar-property-description').value,color:$('calendar-property-color').value})});
   await refreshCalendar();setMsg($('calendar-properties-msg'),t('cal_saved'),'ok');
  }else if(event.target.id==='calendar-access-form') {
   await api(calendarPropertiesPath()+'/acl',{method:'PUT',body:JSON.stringify({email:$('calendar-access-email').value.trim(),rights:$('calendar-access-rights').value})});
   $('calendar-access-email').value='';await loadCalendarAccess();setMsg($('calendar-properties-msg'),t('cal_saved'),'ok');
  }
 });
});
calendarPropertiesDialog.addEventListener('click',event=>{
 const button=event.target.closest('[data-cal-action],[data-cal-revoke]');if(!button||calendarPropertiesBusy)return;
 const action=button.dataset.calAction;
 if(action==='close'){calendarPropertiesDialog.close();return;}
 if(action==='delete') {
  const id=calendarPropertiesID,name=$('calendar-property-name').value;
  calendarPropertiesDialog.close();
  (async()=>{if(!await askConfirm(t('cal_delete_confirm')+'\n'+name,{danger:true})){await openCalendarProperties(id);return;}try{await api('/api/v1/calendar/calendars/'+encodeURIComponent(id),{method:'DELETE'});await refreshCalendar();}catch(err){setMsg($('cal-msg'),err.message,'err');}})();return;
 }
 calendarPropertiesOperation(async()=>{
  if(button.dataset.calRevoke){await api(calendarPropertiesPath()+'/acl/'+encodeURIComponent(button.dataset.calRevoke),{method:'DELETE'});await loadCalendarAccess();}
  else if(action==='copy'){try{await navigator.clipboard.writeText($('calendar-public-url').value);setMsg($('calendar-properties-msg'),t('cal_copied'),'ok');}catch{$('calendar-public-url').select();}}
  else if(['publish','unpublish','rotate'].includes(action)){const props=await api(calendarPropertiesPath(),{method:'PATCH',body:JSON.stringify({public_enabled:action!=='unpublish',rotate_link:action==='rotate'})});renderCalendarPublic(props);setMsg($('calendar-properties-msg'),t('cal_saved'),'ok');}
 });
});

function formatCertificateDate(value) {const date=new Date(value);return Number.isNaN(date.getTime())?"—":date.toLocaleDateString(lang==="ru"?"ru-RU":"en-US");}
document.querySelectorAll('[data-ca-open]').forEach(button=>button.addEventListener('click',()=>{const dialog=$('ca-dialog-'+button.dataset.caOpen);setMsg($('ca-msg-'+button.dataset.caOpen),'');dialog.showModal();dialog.querySelector('input')?.focus();}));
document.querySelectorAll('[data-ca-close]').forEach(button=>button.addEventListener('click',()=>button.closest('dialog').close()));
$('ca-dialog-upload')?.addEventListener('close',()=>{$('tls-key').value='';});
document.querySelectorAll('[data-directory]').forEach(button=>button.addEventListener('click',()=>{const level=button.dataset.directory;if(level==='cos')showApp('cos');else if(level==='tenants')refreshTenantNav();else if(level==='domains')refreshTenantDomains();else refreshAdminUsers();}));
$('profile-form')?.addEventListener('submit',async event=>{event.preventDefault();try{await api('/api/v1/me',{method:'PATCH',body:JSON.stringify({display_name:$('profile-name').value.trim()})});await loadMe();setMsg($('profile-msg'),t('saved'),'ok');}catch(err){setMsg($('profile-msg'),err.message,'err');}});
const signatureState={text:'',new_messages:false,replies:false};
async function refreshSignature(){try{const data=await api('/api/v1/mail/signature');Object.assign(signatureState,data);if(document.activeElement!==$('profile-signature')){$('profile-signature').value=data.text||'';$('signature-new').checked=!!data.new_messages;$('signature-reply').checked=!!data.replies;renderSignaturePreview();}}catch(err){setMsg($('signature-msg'),err.message,'err');}}
function renderSignaturePreview(){$('signature-preview').textContent=$('profile-signature').value||t('signature_empty');}
$('profile-signature')?.addEventListener('input',renderSignaturePreview);
$('signature-form')?.addEventListener('submit',async event=>{event.preventDefault();try{const data=await api('/api/v1/mail/signature',{method:'PUT',body:JSON.stringify({text:$('profile-signature').value,new_messages:$('signature-new').checked,replies:$('signature-reply').checked})});Object.assign(signatureState,data);setMsg($('signature-msg'),t('saved'),'ok');}catch(err){setMsg($('signature-msg'),err.message,'err');}});
document.addEventListener('click',event=>{if(!$('topbar-language')?.contains(event.target))$('topbar-language').open=false;});
document.addEventListener('keydown',event=>{if(event.key==='Escape'&&$('topbar-language')?.open){$('topbar-language').open=false;$('topbar-language').querySelector('summary').focus();}});

let taskRows = [];
let taskSession = 0, taskListRequest = 0;
let editingTask = null;
function taskStatus(task) { return task.status || (task.completed ? 'Completed' : 'NotStarted'); }
async function refreshTasks() {
  const request = ++taskListRequest;
  try {
    const data = await api('/api/v1/tasks');
    if (request !== taskListRequest) return;
    taskRows = data.tasks || [];
    const showDone = $('tasks-completed').checked;
    $('tasks-list').innerHTML = taskRows.filter(x => showDone || !x.completed).map(x => `
      <li class="list-row task-row ${x.completed ? 'task-row-completed' : ''}">
        <input type="checkbox" data-task-toggle="${escapeHtml(x.id)}" ${x.completed ? 'checked' : ''} ${x.can_update === false || x.recurring ? 'disabled' : ''} aria-label="${escapeHtml(t('task_complete') + ': ' + x.title)}">
        <button class="btn-secondary task-row-edit" data-task-edit="${escapeHtml(x.id)}">
          <span class="task-row-title">${escapeHtml(x.title)}${x.source_message_id ? ' <span aria-label="Mail">✉</span>' : ''}</span>
          <span class="meta task-row-detail">${escapeHtml(t('task_status_' + taskStatus(x)))} · ${Number(x.percent_complete ?? (x.completed ? 100 : 0))}%${x.due ? ' · ' + escapeHtml(new Date(x.due).toLocaleDateString()) : ''}</span><span class="meta task-row-detail">${escapeHtml(x.recurring ? t('task_recurring_hint') : taskPeople(x))}</span>
        </button>
        ${x.can_manage === false ? '' : `<button class="btn-secondary btn-ico task-row-delete" data-task-delete="${escapeHtml(x.id)}" title="${escapeHtml(t('delete'))}" aria-label="${escapeHtml(t('delete') + ': ' + x.title)}">×</button>`}
      </li>`).join('') || `<li class="meta" style="padding:16px">${escapeHtml(t('tasks_empty'))}</li>`;
    $('tasks-list').querySelectorAll('[data-task-toggle]').forEach(el => el.onchange = async () => {
      el.disabled = true;
      const task = taskRows.find(x => x.id === el.dataset.taskToggle);
      try {
        await api('/api/v1/tasks/' + encodeURIComponent(task.id), {method: 'PUT', body: JSON.stringify({...task, completed: el.checked, status: el.checked ? 'Completed' : 'NotStarted', percent_complete: el.checked ? 100 : 0})});
        await refreshTasks();
      } catch (e) {
        el.checked = !el.checked;
        setMsg($('tasks-msg'), e.message, 'err');
      } finally { el.disabled = false; }
    });
    $('tasks-list').querySelectorAll('[data-task-edit]').forEach(el => el.onclick = () => editTask(taskRows.find(x => x.id === el.dataset.taskEdit)));
    $('tasks-list').querySelectorAll('[data-task-delete]').forEach(el => el.onclick = async () => {
      if (!confirm(t(taskRows.find(x => x.id === el.dataset.taskDelete)?.recurring ? 'task_series_delete_confirm' : 'task_delete_confirm'))) return;
      try {
        await api('/api/v1/tasks/' + encodeURIComponent(el.dataset.taskDelete), {method: 'DELETE'});
        await refreshTasks();
      } catch (e) { setMsg($('tasks-msg'), e.message, 'err'); }
    });
    setMsg($('tasks-msg'), '', '');
    await refreshTaskNotifications();
  } catch (e) { if (request === taskListRequest) setMsg($('tasks-msg'), e.message, 'err'); }
}
function editTask(task = null) {
  if (taskAssignmentBusy) return;
  editingTask = task;
  $('task-title').value = task?.title || '';
  $('task-body').value = task?.body || '';
  $('task-due').value = task?.due ? task.due.slice(0, 10) : '';
  $('task-status').value = taskStatus(task || {});
  $('task-percent').value = task?.percent_complete ?? (task?.completed ? 100 : 0);
  setMsg($('task-edit-msg'), '', '');
  $('task-dialog').showModal();
  taskAssigneeOffset=0; taskHistoryOffset=0;
  $('task-assignee-query').value='';
  $('task-assignee').innerHTML=`<option value="">${escapeHtml(t('task_assignee_choose'))}</option>`;
  $('task-history-section').open=false;
  renderTaskPermissions();
  if(!task?.recurring && task?.can_manage !== false) loadTaskAssignees();
  loadTaskHistory();
  (task?.recurring ? $('task-cancel') : task?.can_manage === false ? $('task-status') : $('task-title')).focus();
}
$('task-status')?.addEventListener('change', () => {
  const status = $('task-status').value;
  if (status === 'Completed') $('task-percent').value = 100;
  else if (status === 'NotStarted' || Number($('task-percent').value) === 100) $('task-percent').value = 0;
});
$('task-percent')?.addEventListener('input', () => {
  if (!$('task-percent').validity.valid || $('task-percent').value === '') return;
  const percent = Number($('task-percent').value);
  if (percent === 100) $('task-status').value = 'Completed';
  else if (['NotStarted', 'Completed'].includes($('task-status').value)) $('task-status').value = percent > 0 ? 'InProgress' : 'NotStarted';
});
$('tasks-new')?.addEventListener('click', () => editTask());
$('tasks-refresh')?.addEventListener('click', refreshTasks);
$('tasks-completed')?.addEventListener('change', refreshTasks);
$('task-cancel')?.addEventListener('click', () => $('task-dialog').close());
$('task-form')?.addEventListener('submit', async e => {
  e.preventDefault();
  const button = $('task-save');
  if (button.disabled || taskAssignmentBusy) return;
  const session = taskSession;
  taskAssignmentBusy = true; renderTaskPermissions();
  try {
    const status = $('task-status').value;
    await api('/api/v1/tasks' + (editingTask ? '/' + encodeURIComponent(editingTask.id) : ''), {
      method: editingTask ? 'PUT' : 'POST',
      body: JSON.stringify({...editingTask, assignee_id:editingTask?.assignee_id || $('task-assignee').value, title: $('task-title').value, body: $('task-body').value, status, percent_complete: Number($('task-percent').value), completed: status === 'Completed', due: editingTask?.can_manage === false ? editingTask.due : ($('task-due').value ? $('task-due').value + 'T12:00:00Z' : '')})
    });
    if (session !== taskSession) return;
    $('task-dialog').close();
    await refreshTasks();
  } catch (err) { if(session === taskSession) setMsg($('task-edit-msg'), err.message, 'err'); }
  finally { if(session === taskSession) { taskAssignmentBusy = false; renderTaskPermissions(); } }
});

let taskAssigneeOffset = 0, taskHistoryOffset = 0, taskNoticeOffset = 0;
let taskCandidateRequest = 0, taskHistoryRequest = 0, taskNoticeRequest = 0, taskSearchTimer;
let taskAssignmentBusy = false;
function resetTasks() {
  ++taskSession; ++taskListRequest; ++taskCandidateRequest; ++taskHistoryRequest; ++taskNoticeRequest;
  clearTimeout(taskSearchTimer);
  taskRows=[]; editingTask=null; taskAssignmentBusy=false;
  taskAssigneeOffset=0; taskHistoryOffset=0; taskNoticeOffset=0;
  $('task-dialog')?.close(); $('task-form')?.reset();
  for(const id of ['tasks-list','task-notifications-list','task-history-list','task-people','tasks-msg','task-edit-msg']) $(id)?.replaceChildren();
  if($('task-notifications-summary')) $('task-notifications-summary').textContent=t('task_notifications');
}
function taskPeople(task) {
  const text = [];
  if (task?.owner_name || task?.owner_email) text.push(t('task_owner') + ': ' + (task.owner_name || task.owner_email));
  if (task?.assignee_id) text.push(t('task_assignee') + ': ' + (task.assignee_name || task.assignee_email || task.assignee_id) + ' · ' + t('task_assignment_' + task.assignment_state));
  return text.join(' · ');
}
function taskPager(prefix, offset, total, size = 10) {
  $(prefix + '-prev').disabled = offset === 0;
  $(prefix + '-next').disabled = offset + size >= total;
  $(prefix + '-count').textContent = total ? `${Math.min(offset + 1, total)}–${Math.min(offset + size, total)} / ${total}` : '0';
}
function renderTaskPermissions() {
  const task = editingTask, manage = task?.can_manage !== false && !task?.recurring, update = task?.can_update !== false && !task?.recurring;
  $('task-people').textContent = taskPeople(task);
  $('task-permissions').textContent = task?.recurring ? t('task_recurring_hint') : manage ? '' : t(update ? 'task_progress_only' : 'task_pending_hint');
  for (const field of ['task-title','task-body','task-due']) $(field).disabled = !manage;
  for (const field of ['task-status','task-percent','task-save']) $(field).disabled = !update || taskAssignmentBusy;
  $('task-assignment-controls').hidden = !manage;
  $('task-response').hidden = !!task?.recurring || manage || task?.assignment_state !== 'pending' || task.completed;
  for (const field of ['task-accept','task-decline','task-assign','task-revoke']) $(field).disabled = taskAssignmentBusy;
  $('task-cancel').disabled = taskAssignmentBusy;
  $('task-assign').hidden = !task;
  $('task-assign').disabled ||= !$('task-assignee').value || !!task?.completed;
  $('task-revoke').hidden = !task?.assignee_id;
  $('task-history-section').hidden = !task;
}
async function loadTaskAssignees() {
  const request = ++taskCandidateRequest;
  $('task-assignee').innerHTML = `<option value="">${escapeHtml(t('task_assignee_choose'))}</option>`;
  renderTaskPermissions();
  try {
    const data = await api('/api/v1/tasks/assignees?limit=10&offset=' + taskAssigneeOffset + '&q=' + encodeURIComponent($('task-assignee-query').value));
    if (request !== taskCandidateRequest || !$('task-dialog').open) return;
    for (const user of data.users || []) {
      const option = document.createElement('option'); option.value = user.id; option.textContent = `${user.name || user.email} · ${user.email}`; $('task-assignee').append(option);
    }
    taskPager('task-assignees', taskAssigneeOffset, data.total || 0);
    setMsg($('task-assignment-msg'), '', '');
  } catch (e) { if (request === taskCandidateRequest) setMsg($('task-assignment-msg'), e.message, 'err'); }
}
async function loadTaskHistory() {
  const request = ++taskHistoryRequest, id = editingTask?.id;
  $('task-history-list').replaceChildren();
  setMsg($('task-history-msg'), '', '');
  if (!id) return;
  try {
    const data = await api('/api/v1/tasks/' + encodeURIComponent(id) + '/history?limit=10&offset=' + taskHistoryOffset);
    if (request !== taskHistoryRequest || id !== editingTask?.id) return;
    $('task-history-list').innerHTML = (data.events || []).map(e => `<li><strong>${escapeHtml(t('task_action_' + e.action))}</strong><span class="meta">${escapeHtml(e.actor_name)} · ${escapeHtml(new Date(e.created_at).toLocaleString())}</span><span class="meta">${escapeHtml((e.detail.changes || []).map(c => t('task_change_' + c)).join(', '))} · ${escapeHtml(t('task_status_' + e.detail.status))} · ${Number(e.detail.percent_complete)}%${e.detail.assignee_id ? ' · ' + escapeHtml(t('task_assignee') + ': ' + (e.detail.assignee_name || e.detail.assignee_email || e.detail.assignee_id)) : ''}${e.detail.changes?.includes('title') ? ' · ' + escapeHtml(e.detail.title) : ''}${e.detail.due ? ' · ' + escapeHtml(new Date(e.detail.due).toLocaleDateString()) : ''}</span></li>`).join('') || `<li class="meta">${escapeHtml(t('task_history_empty'))}</li>`;
    taskPager('task-history', taskHistoryOffset, data.total || 0);
  } catch (e) { if (request === taskHistoryRequest) setMsg($('task-history-msg'), e.message, 'err'); }
}
async function changeTaskAssignment(action) {
  if (!editingTask || taskAssignmentBusy) return;
  if (action === 'revoke' && !confirm(t('task_revoke_confirm'))) return;
  const session = taskSession;
  taskAssignmentBusy = true; renderTaskPermissions();
  try {
    const data = await api('/api/v1/tasks/' + encodeURIComponent(editingTask.id) + '/assignment', {method:'POST',body:JSON.stringify({action, assignee_id:$('task-assignee').value, revision:editingTask.revision})});
    if (session !== taskSession) return;
    if (data.task) { editingTask = data.task; $('task-assignee').value = ''; taskHistoryOffset = 0; await loadTaskHistory(); }
    else $('task-dialog').close();
    setMsg($('task-edit-msg'), '', '');
    await refreshTasks();
  } catch (e) { if(session === taskSession) setMsg($('task-edit-msg'), e.message, 'err'); }
  finally { if(session === taskSession) { taskAssignmentBusy = false; renderTaskPermissions(); } }
}
async function refreshTaskNotifications() {
  const request = ++taskNoticeRequest;
  try {
    const data = await api('/api/v1/tasks/notifications?limit=10&offset=' + taskNoticeOffset);
    if (request !== taskNoticeRequest) return;
    $('task-notifications-summary').textContent = t('task_notifications') + (data.unread ? ` · ${data.unread} ${t('task_unread')}` : '');
    $('task-notifications-list').innerHTML = (data.notifications || []).map(n => `<li><button type="button" class="btn-secondary task-notice ${n.read_at ? '' : 'is-unread'}" data-task-notice="${escapeHtml(n.id)}" data-task-id="${escapeHtml(n.task_id)}"><span>${escapeHtml(t('task_action_' + n.action))}${taskRows.find(x=>x.id===n.task_id) ? ' · ' + escapeHtml(taskRows.find(x=>x.id===n.task_id).title) : ''}</span><span class="meta">${escapeHtml(new Date(n.created_at).toLocaleString())}</span></button></li>`).join('') || `<li class="meta">${escapeHtml(t('task_notifications_empty'))}</li>`;
    taskPager('task-notices', taskNoticeOffset, data.total || 0);
    $('task-notifications-list').querySelectorAll('[data-task-notice]').forEach(el => el.onclick = async () => {
      el.disabled = true;
      try {
        await api('/api/v1/tasks/notifications', {method:'POST',body:JSON.stringify({id:el.dataset.taskNotice})});
        await refreshTaskNotifications();
        const task = await api('/api/v1/tasks/' + encodeURIComponent(el.dataset.taskId)); editTask(task);
      } catch (_) { setMsg($('tasks-msg'), t('task_unavailable'), 'err'); }
      finally { el.disabled = false; }
    });
  } catch (e) { if (request === taskNoticeRequest) setMsg($('tasks-msg'), e.message, 'err'); }
}
$('task-assignee')?.addEventListener('change', renderTaskPermissions);
$('task-assignee-query')?.addEventListener('input', () => {
  clearTimeout(taskSearchTimer); ++taskCandidateRequest;
  // Discard a choice from the previous search immediately, before debounce.
  $('task-assignee').value = ''; renderTaskPermissions();
  taskSearchTimer = setTimeout(() => { taskAssigneeOffset=0; loadTaskAssignees(); },250);
});
for (const [prefix, load, getOffset, setOffset] of [
  ['task-assignees',loadTaskAssignees,()=>taskAssigneeOffset,v=>taskAssigneeOffset=v],
  ['task-history',loadTaskHistory,()=>taskHistoryOffset,v=>taskHistoryOffset=v],
  ['task-notices',refreshTaskNotifications,()=>taskNoticeOffset,v=>taskNoticeOffset=v]
]) {
  $(prefix+'-prev')?.addEventListener('click',()=>{setOffset(Math.max(0,getOffset()-10));load();});
  $(prefix+'-next')?.addEventListener('click',()=>{setOffset(getOffset()+10);load();});
}
for (const action of ['assign','revoke','accept','decline']) $('task-'+action)?.addEventListener('click',()=>changeTaskAssignment(action));
$('task-dialog')?.addEventListener('cancel',e=>{if(taskAssignmentBusy)e.preventDefault();});
$('task-dialog')?.addEventListener('close',()=>{clearTimeout(taskSearchTimer);++taskCandidateRequest;++taskHistoryRequest;});

function directoryMatches(tenant,domain,query) {
 return (String(tenant||'')+' '+String(domain||'')).toLocaleLowerCase().includes(String(query||'').trim().toLocaleLowerCase());
}

{const attach=$('chat-attach');if(attach){const mode=document.createElement('select');mode.id='chat-file-mode';mode.setAttribute('aria-label','Способ отправки файла');mode.style.cssText='width:130px;flex:0 0 130px;min-height:40px;font-size:12px';mode.innerHTML='<option value="attachment">Вложение</option><option value="link">Ссылка</option>';attach.before(mode)}}

function addChatInlinePreview(container,attachment,button) {
 let url;try{url=new URL(attachment.url,location.href)}catch{return}
 if(url.origin!==location.origin||!/^\/(?:s|chat-download)\//.test(url.pathname))return;
 const type=documentPreviewType(attachment.name);if(!type)return;
 const preview=document.createElement('button');preview.type='button';preview.className='chat-attachment-preview';preview.setAttribute('aria-label',mailImageText('Открыть: ','Open: ')+attachment.name);preview.textContent=mailImageText('Загрузка предпросмотра…','Loading preview…');preview.onclick=()=>button.click();container.insertBefore(preview,button);
 const load=async()=>{try{
  const response=await fetch(url.href,{credentials:'omit',referrerPolicy:'no-referrer'});if(!response.ok)throw Error('unavailable');
  const blob=await boundedPreviewBlob(response,16*1024*1024);if(!preview.isConnected)return;
  if(type.startsWith('image/')){const objectURL=URL.createObjectURL(new Blob([blob],{type}));const image=document.createElement('img');image.alt=attachment.name;image.onload=()=>URL.revokeObjectURL(objectURL);image.onerror=()=>{URL.revokeObjectURL(objectURL);preview.remove()};image.src=objectURL;preview.replaceChildren(image)}
  else if(type==='application/pdf'){const pdfjs=await import('/assets/pdfjs/pdf.mjs');pdfjs.GlobalWorkerOptions.workerSrc='/assets/pdfjs/pdf.worker.mjs';const loading=pdfjs.getDocument({data:new Uint8Array(await blob.arrayBuffer()),isEvalSupported:false}),pdf=await loading.promise;try{const page=await pdf.getPage(1);const original=page.getViewport({scale:1});const viewport=page.getViewport({scale:Math.min(1,280/original.width,320/original.height)});const canvas=document.createElement('canvas');canvas.width=Math.ceil(viewport.width);canvas.height=Math.ceil(viewport.height);await page.render({canvasContext:canvas.getContext('2d'),viewport}).promise;if(preview.isConnected)preview.replaceChildren(canvas)}finally{await loading.destroy()}}
 }catch{preview.remove()}};
 const observer=new IntersectionObserver(entries=>{if(entries.some(e=>e.isIntersecting)){observer.disconnect();load()}},{rootMargin:'100px'});observer.observe(preview);
}

$("ca-sip-form")?.addEventListener("submit", async event => {
  event.preventDefault();
  const button = $("btn-ca-sip");
  if (button.disabled) return;
  button.disabled = true;
  try {
    await api("/api/v1/admin/certs/sip", {method:"POST", body:JSON.stringify({days:$("ca-sip-days").valueAsNumber})});
    $("ca-dialog-sip").close();
    setMsg($("tls-msg"), t("ca_sip_done"), "ok");
    await refreshTLS();
  } catch (error) {
    setMsg($("ca-msg-sip"), error.message, "err");
  } finally { button.disabled = false; }
});
$("ca-sip-download")?.addEventListener("click", async () => {
  const button = $("ca-sip-download");
  button.disabled = true;
  try {
    const response = await fetch("/api/v1/admin/certs/sip", {headers:{Authorization:"Bearer " + state.tokens.access_token}});
    if (!response.ok) throw new Error(t("sip_error"));
    const url = URL.createObjectURL(await response.blob());
    const link = document.createElement("a");
    link.href = url;
    link.download = "tayga-sip.pem";
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  } catch (error) { setMsg($("tls-msg"), error.message, "err"); }
  finally { button.disabled = false; }
});
