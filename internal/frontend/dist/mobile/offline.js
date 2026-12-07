(() => {
  const storageKey = "tayga.workspace.offline.v1";
  const mobileText = (ru, en) => lang === "en" ? en : ru;
  const encoder = new TextEncoder();
  const decoder = new TextDecoder();
  const maxMessages = 20;
  const maxBody = 32000;
  let unlocked = null;
  let pending = Promise.resolve();
  let installation;

  function stored() {
    return localStorage.getItem(storageKey);
  }

  async function derive(passphrase, salt) {
    const source = await crypto.subtle.importKey("raw", encoder.encode(passphrase), "PBKDF2", false, ["deriveKey"]);
    return crypto.subtle.deriveKey({name: "PBKDF2", hash: "SHA-256", salt, iterations: 600000},
      source, {name: "AES-GCM", length: 256}, false, ["encrypt", "decrypt"]);
  }

  async function read(key, box) {
    const plaintext = await crypto.subtle.decrypt({name: "AES-GCM", iv: b64urlToBuf(box.iv)}, key, b64urlToBuf(box.data));
    return JSON.parse(decoder.decode(plaintext));
  }

  async function seal(key, salt, value) {
    const iv = crypto.getRandomValues(new Uint8Array(12));
    const data = await crypto.subtle.encrypt({name: "AES-GCM", iv}, key, encoder.encode(JSON.stringify(value)));
    return JSON.stringify({salt, iv: bufToB64url(iv), data: bufToB64url(data)});
  }

  function sameOwner(owner) {
    return !state.tokens || (state.me?.id && state.me.id === owner);
  }

  function update(change) {
    const current = unlocked;
    if (!current || !sameOwner(current.value.owner)) return Promise.reject(Error(mobileText("Офлайн-почта заблокирована.", "Offline mail is locked.")));
    const write = async () => {
      for (let attempt = 0; attempt < 4; attempt++) {
        const original = stored();
        const box = JSON.parse(original);
        if (!box || box.salt !== current.salt || unlocked !== current || !sameOwner(current.value.owner)) break;
        const value = await read(current.key, box);
        change(value);
        const next = await seal(current.key, current.salt, value);
        if (unlocked !== current || !sameOwner(current.value.owner)) break;
        if (stored() !== original) continue;
        localStorage.setItem(storageKey, next);
        current.value = value;
        return;
      }
      throw Error(mobileText("Локальная копия изменилась. Откройте офлайн-почту снова.", "The local copy changed. Open offline mail again."));
    };
    const next = pending.then(() => navigator.locks ? navigator.locks.request(storageKey, write) : write());
    pending = next.catch(() => {});
    return next;
  }

  function prepareShell() {
    if (!("serviceWorker" in navigator)) return Promise.reject(Error(mobileText("Этот браузер не поддерживает автономный запуск.", "This browser does not support offline launch.")));
    installation ||= navigator.serviceWorker.register("/mobile/sw.js", {scope: "/mobile/", updateViaCache: "none"})
      .then(registration => new Promise((resolve, reject) => {
        if (registration.active) { resolve(registration); return; }
        const worker = registration.installing || registration.waiting;
        if (!worker) { reject(Error(mobileText("Офлайн-оболочка не установлена.", "Offline shell was not installed."))); return; }
        const finish = () => {
          if (worker.state === "activated") resolve(registration);
          if (worker.state === "redundant") reject(Error(mobileText("Не удалось сохранить приложение для офлайн-запуска.", "Could not save the app for offline launch.")));
        };
        worker.addEventListener("statechange", finish);
        finish();
      })).catch(error => { installation = null; throw error; });
    return installation;
  }

  const dialog = document.createElement("dialog");
  dialog.className = "mobile-offline";
  dialog.setAttribute("aria-labelledby", "mobile-offline-title");
  const header = make("header");
  const title = make("h2", mobileText("Офлайн-почта", "Offline mail"));
  title.id = "mobile-offline-title";
  header.append(title, button(mobileText("Закрыть", "Close"), () => dialog.close()));
  const content = make("section");
  const status = make("p");
  status.setAttribute("role", "status");
  dialog.append(header, content, status);
  document.body.append(dialog);

  function make(tag, text = "") {
    const element = document.createElement(tag);
    element.textContent = text;
    return element;
  }

  function button(label, action, primary = false) {
    const control = make("button", label);
    control.type = "button";
    control.className = primary ? "btn-spray" : "btn-secondary";
    control.addEventListener("click", async () => {
      try { await action(); } catch (error) { status.textContent = error.message; }
    });
    return control;
  }

  function field(form, label, name, multiline = false) {
    const group = make("label", label);
    const input = make(multiline ? "textarea" : "input");
    input.name = name;
    input.className = "field-input";
    group.append(input);
    form.append(group);
    return input;
  }

  function lock() {
    unlocked = null;
    content.replaceChildren();
    status.textContent = "";
  }

  function clearStore() {
    lock();
    localStorage.removeItem(storageKey);
    loginLink.hidden = true;
  }

  function renderAccess() {
    status.textContent = "";
    content.replaceChildren();
    const existing = stored();
    if (!existing && (!state.me?.id || !navigator.onLine)) {
      content.append(make("p", mobileText("Войдите на сервер и включите офлайн-почту на этом устройстве.",
        "Sign in to the server and enable offline mail on this device.")));
      return;
    }
    const form = make("form");
    const help = existing
      ? mobileText("Введите локальную парольную фразу.", "Enter your local passphrase.")
      : mobileText("Уже открытые личные письма и текст черновика будут храниться зашифрованными в этом браузере. Задайте отдельную парольную фразу.",
        "Previously opened personal mail and your draft text will be stored encrypted in this browser. Choose a separate passphrase.");
    content.append(make("p", help), form);
    const pass = field(form, mobileText("Локальная парольная фраза", "Local passphrase"), "passphrase");
    pass.type = "password";
    pass.autocomplete = existing ? "current-password" : "new-password";
    pass.required = true;
    if (!existing) pass.minLength = 12;
    const submit = make("button", existing ? mobileText("Разблокировать", "Unlock") : mobileText("Включить офлайн-почту", "Enable offline mail"));
    submit.className = "btn-spray";
    submit.type = "submit";
    form.append(submit);
    form.addEventListener("submit", async event => {
      event.preventDefault();
      submit.disabled = true;
      status.textContent = "";
      try {
        const account = state.me?.id;
        const onlineSession = Boolean(state.tokens);
        if (stored() !== existing) throw Error(mobileText("Локальная копия изменилась.", "The local copy changed."));
        const box = JSON.parse(existing) || {salt: bufToB64url(crypto.getRandomValues(new Uint8Array(16)))};
        const key = await derive(pass.value, b64urlToBuf(box.salt));
        let value;
        if (existing) {
          try { value = await read(key, box); }
          catch { throw Error(mobileText("Не удалось открыть хранилище. Проверьте парольную фразу.", "Could not unlock storage. Check your passphrase.")); }
        } else {
          await prepareShell();
          value = {owner: account, messages: [], draft: null};
          const next = await seal(key, box.salt, value);
          if (state.me?.id !== account || !state.tokens || stored() !== existing) return;
          localStorage.setItem(storageKey, next);
        }
        if (!dialog.open || Boolean(state.tokens) !== onlineSession || state.me?.id !== account || !sameOwner(value.owner)) {
          if (dialog.open) status.textContent = mobileText("Эта копия принадлежит другой учётной записи.", "This copy belongs to a different account.");
          return;
        }
        unlocked = {key, salt: box.salt, value};
        loginLink.hidden = false;
        renderMailbox();
      } catch (error) {
        status.textContent = error.message;
      } finally {
        pass.value = "";
        submit.disabled = false;
      }
    });
  }

  function renderMessage(message) {
    const heading = make("h3", message.subject || mobileText("Без темы", "No subject"));
    const from = make("p", [message.from, message.date].filter(Boolean).join(" · "));
    const body = make("pre", message.text);
    content.replaceChildren(button(mobileText("К письмам", "Back to mail"), renderMailbox), heading, from, body);
    if (message.truncated) content.append(make("p", mobileText("Текст сокращён. Полное письмо открывается через сервер.", "This copy is shortened. Open the full message online.")));
  }

  function renderDraft() {
    const draft = unlocked.value.draft;
    const form = make("form");
    const to = field(form, mobileText("Кому", "To"), "to");
    const subject = field(form, mobileText("Тема", "Subject"), "subject");
    const text = field(form, mobileText("Письмо", "Message"), "text", true);
    to.maxLength = 4000;
    subject.maxLength = 2000;
    text.maxLength = maxBody;
    text.rows = 7;
    to.value = draft?.to || "";
    subject.value = draft?.subject || "";
    text.value = draft?.text || "";
    const saveDraft = async () => {
      await update(value => { value.draft = {to: to.value, subject: subject.value, text: text.value}; });
      status.textContent = mobileText("Черновик сохранён на устройстве.", "Draft saved on this device.");
    };
    form.append(button(mobileText("Сохранить черновик", "Save draft"), saveDraft, true));
    if (state.me?.id === unlocked.value.owner && navigator.onLine) form.append(button(mobileText("Открыть для отправки", "Open to send"), async () => {
      await saveDraft();
      dialog.close();
      showApp("mail");
      openCompose({to: to.value, subject: subject.value, body: text.value});
    }));
    if (draft) form.append(button(mobileText("Удалить черновик", "Delete draft"), async () => {
      if (!confirm(mobileText("Удалить локальный черновик?", "Delete the local draft?"))) return;
      await update(value => { value.draft = null; });
      renderMailbox();
    }));
    content.replaceChildren(button(mobileText("К письмам", "Back to mail"), renderMailbox), make("h3", mobileText("Локальный черновик", "Local draft")), form);
  }

  function renderMailbox() {
    if (!unlocked || !sameOwner(unlocked.value.owner)) { renderAccess(); return; }
    const {messages, draft} = unlocked.value;
    status.textContent = "";
    const startDraft = button(draft ? mobileText("Продолжить черновик", "Resume draft") : mobileText("Написать черновик", "Write draft"), renderDraft, true);
    content.replaceChildren(startDraft, make("h3", mobileText("Сохранённые письма", "Saved messages")));
    if (!messages.length) content.append(make("p", mobileText("Здесь будут личные письма, открытые после включения офлайн-почты.", "Personal messages opened after enabling offline mail will appear here.")));
    const list = make("ul");
    for (const message of messages) {
      const row = make("li");
      const control = button(message.subject || mobileText("Без темы", "No subject"), () => renderMessage(message));
      control.append(make("small", message.from));
      row.append(control);
      list.append(row);
    }
    content.append(list);
    content.append(button(mobileText("Очистить офлайн-почту", "Clear offline mail"), () => {
      if (confirm(mobileText("Удалить локальные письма и черновик с этого устройства?", "Remove saved messages and draft from this device?"))) {
        clearStore();
        renderAccess();
      }
    }));
  }

  function open() {
    if (dialog.open) return;
    renderMailbox();
    dialog.showModal();
  }
  const loginLink = button(mobileText("Офлайн-почта", "Offline mail"), open);
  loginLink.hidden = !stored();
  $("form-login").after(loginLink);
  dialog.addEventListener("close", () => { if (!state.tokens) lock(); });
  $("btn-logout").addEventListener("click", clearStore, {capture: true});
  document.addEventListener("tayga:workspace-session", ({detail}) => { if (!detail) lock(); });
  window.addEventListener("storage", event => {
    if (event.key !== storageKey) return;
    loginLink.hidden = !event.newValue;
    if (!event.newValue || (unlocked && JSON.parse(event.newValue).salt !== unlocked.salt)) {
      lock();
      if (dialog.open) renderAccess();
    }
  });

  window.TaygaOfflineMail = {
    open,
    remember(message) {
      if (!unlocked || !state.me?.id || message.owner_id !== state.me.id || message.smime?.encrypted || message.smime_open) return;
      const template = document.createElement("template");
      if (!message.text && message.html) {
        template.innerHTML = message.html;
        template.content.querySelectorAll("script,style").forEach(element => element.remove());
      }
      const text = message.text || template.content.textContent || "";
      const record = {
        id: message.id,
        subject: String(message.subject || "").slice(0, 1000),
        from: String(message.from || "").slice(0, 1000),
        date: String(message.date || message.internal_date || "").slice(0, 80),
        text: text.slice(0, maxBody),
        truncated: text.length > maxBody,
      };
      void update(value => {
        value.messages = [record, ...value.messages.filter(item => item.id !== record.id)].slice(0, maxMessages);
      }).catch(() => {
        showToast({kind: "system", title: mobileText("Письмо не сохранено для офлайн-доступа", "Message could not be saved for offline access")});
      });
    },
  };
  if (navigator.onLine && "serviceWorker" in navigator) void prepareShell().catch(() => {});
})();
