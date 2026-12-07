(() => {
  const anchor = document.querySelector("#app-monitor .btn-secondary");
  if (!anchor) return;

  const path = "/api/v1/admin/android-devices";
  const label = mailImageText;
  const entry = make("button", label("Тайга для Android", "Tayga for Android"), "btn-secondary");
  entry.type = "button";
  entry.onclick = openAndroidDevices;
  anchor.after(entry);

  function make(tag, text = "", className = "") {
    const node = document.createElement(tag);
    node.textContent = text;
    node.className = className;
    return node;
  }

  function field(form, title, type) {
    const caption = make("label", title);
    const input = make("input");
    input.type = type;
    caption.append(input);
    form.append(caption);
    return input;
  }

  function button(text, handler) {
    const result = make("button", text, "btn-secondary");
    result.type = "button";
    result.onclick = handler;
    return result;
  }

  function date(seconds) {
    return seconds ? new Date(seconds * 1000).toLocaleString(lang === "en" ? "en" : "ru") : "—";
  }

  function openAndroidDevices() {
    const dialog = make("dialog", "", "document-preview admin-sessions-dialog admin-devices-dialog");
    dialog.style.width = "min(960px, 94vw)";
    const header = make("header");
    const title = make("strong", entry.textContent);
    title.id = "android-devices-title";
    dialog.setAttribute("aria-labelledby", title.id);
    const refresh = button(label("Обновить", "Refresh"), load);
    header.append(title, refresh, button(label("Закрыть", "Close"), () => dialog.close()));
    const body = make("div", "", "document-preview-content");
    const feedback = make("p", "", "meta");
    feedback.setAttribute("aria-live", "polite");
    const form = make("form", "", "android-invite");
    const email = field(form, label("Почта сотрудника", "Employee email"), "email");
    email.required = true;
    const name = field(form, label("Название устройства", "Device name"), "text");
    name.required = true;
    name.maxLength = 80;
    const create = make("button", label("Выдать код регистрации", "Create enrollment code"), "btn-primary");
    form.append(create);
    const invitation = make("div");
    invitation.hidden = true;
    const list = make("div");
    body.append(form, invitation, feedback, list);
    dialog.append(header, body);
    dialog.addEventListener("close", () => dialog.remove(), {once: true});
    document.body.append(dialog);
    let request = 0;
    dialog.showModal();
    load();

    form.onsubmit = async event => {
      event.preventDefault();
      create.disabled = true;
      invitation.hidden = true;
      invitation.replaceChildren();
      try {
        const data = await api(path, {method: "POST", body: JSON.stringify({email: email.value.trim(), label: name.value.trim()})});
        const code = field(invitation, label("Одноразовый код", "One-time code"), "text");
        code.readOnly = true;
        code.value = data.invite;
        code.autocomplete = "off";
        invitation.append(make("p", label("Действует до ", "Expires ") + date(data.expires_at), "meta"));
        invitation.hidden = false;
        code.focus();
        code.select();
        form.reset();
        await load();
      } catch (error) {
        setMsg(feedback, error.message, "err");
      } finally {
        create.disabled = false;
      }
    };

    async function load() {
      const current = ++request;
      refresh.disabled = true;
      try {
        const result = await api(path);
        if (current !== request || !dialog.open) return;
        feedback.textContent = "";
        list.replaceChildren(...result.devices.map(render));
        if (!result.devices.length) {
          list.append(make("p", label("Устройств пока нет.", "No devices yet."), "meta"));
        }
      } catch (error) {
        if (current === request) setMsg(feedback, error.message, "err");
      } finally {
        if (current === request) refresh.disabled = false;
      }
    }

    async function change(device, action, values = {}) {
      try {
        await api(path + "/" + encodeURIComponent(device.id), {method: "POST", body: JSON.stringify({action, ...values})});
        await load();
      } catch (error) {
        setMsg(feedback, error.message, "err");
      }
    }

    function render(device) {
      const status = {
        invited: device.invite_expires_at * 1000 < Date.now()
          ? label("Код истёк", "Code expired") : label("Ожидает регистрации", "Awaiting enrollment"),
        active: label("Подключено", "Active"),
        blocked: label("Заблокировано", "Blocked"),
        wipe_pending: label("Очистка в очереди", "Wipe queued"),
        wipe_sent: label("Команда выдана, очистка не подтверждена", "Wipe issued, deletion unconfirmed"),
        revoked: label("Код отозван", "Code revoked")
      }[device.status];
      const card = make("section", "", "android-device");
      const heading = make("h3", device.label + " · " + device.email);
      const info = [status, device.model, device.os_version && "Android API " + device.os_version,
        device.app_version && label("Клиент ", "Client ") + device.app_version].filter(Boolean).join(" · ");
      card.append(heading, make("p", info, "meta"),
        make("p", label("Последняя связь", "Last check-in") + " · " + date(device.last_seen), "meta"),
        make("p", label("Последнее изменение", "Last changed by") + " · " + device.updated_by, "meta"),
        make("p", device.allow_screen_capture
          ? label("Снимки экрана разрешены классом обслуживания", "Screen capture allowed by service class")
          : label("Снимки экрана запрещены классом обслуживания", "Screen capture blocked by service class"), "meta"));
      const actions = make("div", "", "android-device-actions");
      card.append(actions);
      if (device.status === "active") actions.append(button(label("Заблокировать", "Block"), () => change(device, "block")));
      if (device.status === "blocked") actions.append(button(label("Разблокировать", "Unblock"), () => change(device, "unblock")));
      if (device.status === "invited") actions.append(button(label("Отозвать код", "Revoke code"), () => change(device, "revoke_invite")));
      if (device.status === "wipe_pending") actions.append(button(label("Отменить очистку", "Cancel wipe"), () => change(device, "cancel_wipe")));
      if (["active", "blocked"].includes(device.status)) {
        actions.append(button(label("Очистить Тайгу", "Wipe Tayga"), async function () {
          if (await askConfirm(label(
            "Удалить локальные данные Тайги с устройства «" + device.label + "»? Для нового подключения понадобится код.",
            "Delete local Tayga data from “" + device.label + "”? Reconnecting requires a new enrollment code."
          ), {danger: true})) {
            await change(device, "wipe", {confirm_device_id: device.id});
          }
        }));
      }
      if (["active", "blocked", "invited"].includes(device.status)) {
        const settings = make("form", "", "android-device-actions");
        const idle = field(settings, label("Блокировка через, сек.", "Lock after, seconds"), "number");
        idle.required = true;
        idle.min = 30;
        idle.max = 1800;
        idle.value = device.idle_seconds;
        const camera = field(settings, label("Камера", "Camera"), "checkbox");
        camera.checked = device.allow_camera;
        const microphone = field(settings, label("Микрофон", "Microphone"), "checkbox");
        microphone.checked = device.allow_microphone;
        const save = make("button", label("Сохранить политику", "Save policy"), "btn-secondary");
        settings.append(save);
        settings.onsubmit = async event => {
          event.preventDefault();
          save.disabled = true;
          await change(device, "policy", {policy: {
            idle_seconds: idle.valueAsNumber, allow_camera: camera.checked, allow_microphone: microphone.checked
          }});
          save.disabled = false;
        };
        card.append(settings);
      }
      return card;
    }
  }
})();
