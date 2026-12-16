// Server-managed online backups are separate from the tenant archive importer.
window.TaygaBackups = (() => {
  const base = "/api/v1/admin/backups";
  const center = $("backup-center"), refresh = $("backup-refresh"), form = $("backup-form");
  const fields = form.elements, target = $("backup-target"), history = $("backup-history"), more = $("backup-more");
  const localZone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  const tr = mailImageText;
  let view;

  function active(v) {
    return v && v === view && state.tokens?.access_token && state.me?.is_global_admin &&
      v.actor === state.me.id && !$("app-backups").classList.contains("hidden");
  }

  function close() {
    if (!view) return;
    clearTimeout(view.timer);
    view = null;
    center.hidden = refresh.hidden = $("backup-data").hidden = true;
    form.reset();
    for (const node of [history, target, fields.target, $("backup-status"), $("backup-latest"), $("backup-next")]) {
      node.replaceChildren();
    }
    center.querySelectorAll(".msg").forEach(el => setMsg(el, ""));
    more.setAttribute("aria-expanded", "false");
  }

  function sync() {
    if (active(view)) return;
    close();
    if (!state.me?.is_global_admin || !state.tokens?.access_token || $("app-backups").classList.contains("hidden")) return;
    center.hidden = refresh.hidden = false;
    view = {actor:state.me.id, request:0};
    setMsg($("backup-alert"), tr("Загрузка…", "Loading…"));
    return load(view);
  }

  function timestamp(value, zone = localZone, seconds = false) {
    const date = new Date(value);
    if (!value || !Number.isFinite(date.getTime())) return "—";
    try {
      return date.toLocaleString(lang === "en" ? "en-GB" : "ru-RU", {
        dateStyle:"medium", timeStyle:seconds ? "medium" : "short", timeZone:zone
      });
    } catch { return date.toISOString(); }
  }

  function targetName(item) {
    return item.id === "local" ? tr("Локальный диск", "Local disk") : item.name;
  }

  function populate(v) {
    const {schedule, targets, minimum} = v.data;
    const manual = target.value;
    for (const select of [target, fields.target]) {
      const current = select.value;
      select.replaceChildren(...targets.map(item => new Option(item.name + " · " +
        (item.kind === "mounted" ? tr("подключённое", "mounted") : tr("локальное", "local")), item.id)));
      if (current) select.value = current;
    }
    target.value = manual || schedule.target || targets[0]?.id || "";
    const weekday = fields.weekday.value;
    fields.weekday.replaceChildren(...[1,2,3,4,5,6,0].map(day =>
      new Option(new Date(2023, 0, 1 + day).toLocaleDateString(lang, {weekday:"long"}), day)));
    if (weekday) fields.weekday.value = weekday;
    const zones = new Set([localZone, "UTC", schedule.timezone, ...(Intl.supportedValuesOf?.("timeZone") || [])]);
    $("backup-zones").replaceChildren(...Array.from(zones).filter(Boolean).map(zone => new Option(zone, zone)));
    fields.keep_last.min = Math.max(1, minimum.keep_last);
    fields.keep_days.min = Math.max(0, minimum.keep_days);
    $("backup-minimum").textContent = tr("Минимум копий", "Minimum backups") + " · " + fields.keep_last.min +
      "   /   " + tr("Минимум дней", "Minimum days") + " · " + fields.keep_days.min +
      (fields.keep_days.min === "0" ? tr(". При нуле учитывается только число копий.", ". Zero uses the count only.") : "");
    if (!v.dirty) resetSchedule(v);
  }

  function resetSchedule(v) {
    const s = v.data.schedule;
    fields.enabled.checked = !!s.enabled;
    fields.rotate.checked = !!s.enabled && !!s.rotate;
    fields.target.value = s.target || v.data.targets[0]?.id || "";
    fields.frequency.value = s.frequency || "daily";
    fields.weekday.value = s.weekday ?? 1;
    fields.time.value = s.time || "02:00";
    fields.timezone.value = s.timezone || localZone;
    fields.timezone.setCustomValidity("");
    fields.keep_last.value = Math.max(+fields.keep_last.min, s.keep_last ?? 7);
    fields.keep_days.value = Math.max(+fields.keep_days.min, s.keep_days ?? 30);
    v.dirty = false;
  }

  function controls(v) {
    const locked = v.busy || v.stale || !v.data;
    const running = locked || v.data.running;
    const unavailable = !v.data?.available;
    refresh.disabled = !!(v.busy || v.loading);
    target.disabled = running || unavailable;
    $("backup-run").disabled = running || unavailable || !target.value;
    fields.enabled.disabled = locked || (unavailable && !v.data.schedule.enabled);
    const enabled = fields.enabled.checked, rotating = fields.rotate.checked;
    $("backup-settings").hidden = !enabled;
    $("backup-settings").disabled = locked || unavailable || !enabled;
    $("backup-weekday").hidden = fields.frequency.value !== "weekly";
    $("backup-retention").hidden = !rotating;
    $("backup-retention").disabled = !rotating;
    $("backup-save").disabled = running || !v.dirty || (unavailable && enabled);
    $("backup-revert").hidden = !v.dirty;
    $("backup-revert").disabled = !!locked;
    for (const button of history.querySelectorAll("button")) button.disabled = running || unavailable;
  }

  function jobLabel(job) {
    if (job.kind === "verify") return tr("Проверка восстановления", "Restore test");
    if (job.kind === "rotate") return tr("Ротация", "Rotation");
    return tr("Создание копии", "Backup");
  }

  function result(job) {
    if (job.state === "running") return tr("Выполняется", "Running");
    if (job.state === "interrupted") return tr("Прервано", "Interrupted");
    if (job.state === "failed") return tr("Ошибка", "Failed");
    if (job.kind === "rotate") return tr("Удалено копий", "Removed") + " · " + job.removed;
    if (job.verified) return tr("Восстановление проверено", "Restore verified");
    return tr("Завершено", "Completed");
  }

  function failure(code) {
    switch (code) {
      case "space": return tr("Недостаточно места.", "Insufficient space.");
      case "storage": return tr("Проверьте доступ к хранилищу.", "Check storage access.");
      case "snapshot": return tr("Не удалось создать снимок.", "Could not create the snapshot.");
      case "verification": return tr("Не удалось проверить восстановление.", "Restore test failed.");
      case "rotation": return tr("Не удалось удалить старые копии.", "Could not remove old backups.");
      case "interrupted": return tr("Запустите операцию повторно.", "Run the operation again.");
      default: return "";
    }
  }

  function renderHistory(v) {
    const {data} = v, jobs = data.history;
    const focused = document.activeElement?.dataset.verify;
    const expanded = more.getAttribute("aria-expanded") === "true";
    const nodes = [];
    function part(parent, tag, text, style) {
      const node = document.createElement(tag);
      node.textContent = text;
      if (style) node.className = style;
      parent.append(node);
      return node;
    }
    for (const job of jobs.slice(0, expanded ? jobs.length : 5)) {
      const row = document.createElement("li");
      const action = part(row, "div", jobLabel(job), "backup-kind");
      const source = job.source_id && jobs.find(entry => entry.id === job.source_id);
      const trigger = job.trigger === "schedule" ? tr("По расписанию", "Scheduled") : tr("Вручную", "Manual");
      part(action, "p", source ? tr("Копия от ", "Backup from ") + timestamp(source.started_at) : trigger, "meta");
      if (job.kind === "create" && job.state === "ok") {
        const details = part(action, "details", "", "backup-reference");
        part(details, "summary", tr("ID копии", "Backup ID"));
        part(details, "code", job.id);
      }
      const start = part(row, "div", timestamp(job.started_at, localZone, true));
      if (job.finished_at) part(start, "p", tr("Конец · ", "End · ") + timestamp(job.finished_at, localZone, true), "meta");
      const destination = data.targets.find(t => t.id === job.target);
      const storage = part(row, "div", destination ? targetName(destination) : job.target);
      if (job.bytes > 0) part(storage, "p", fmtBytes(job.bytes), "meta");
      const status = part(row, "div", "");
      part(status, "span", result(job), "badge backup-" + job.state);
      if (job.error) part(status, "p", failure(job.error), "meta");
      if (job.can_verify && job.kind === "create" && job.state === "ok" && data.available) {
        const button = part(row, "button", tr("Проверить ещё раз", "Test restore again"), "btn-secondary");
        button.type = "button";
        button.dataset.verify = job.id;
        button.setAttribute("aria-label", button.textContent + " · " + storage.firstChild?.textContent + " · " + start.firstChild.textContent);
        button.onclick = () => {
          if (button.isConnected) submit(v, "verify", {id:job.id});
        };
      }
      nodes.push(row);
    }
    history.replaceChildren(...nodes);
    if (!jobs.length) part(history, "li", tr("Операций пока нет.", "No activity yet."), "meta");
    more.hidden = jobs.length <= 5;
    more.textContent = expanded ? tr("Свернуть", "Show less") : tr("Показать все", "Show all") + " (" + jobs.length + ")";
    if (focused) Array.from(history.querySelectorAll("button")).find(b => b.dataset.verify === focused)?.focus({preventScroll:true});
  }

  function unavailable(reason) {
    switch (reason) {
      case "not_configured": return tr("Укажите хранилище резервных копий в конфигурации сервера.", "Configure backup storage on the server.");
      case "tools_missing": return tr("На сервере нет необходимых утилит для работы с базой данных.", "Required database tools are missing from the server.");
      case "unsupported_topology": return tr("В этой конфигурации узлов копирование без остановки сервера недоступно.", "Online backups are unavailable for this server topology.");
      case "unsupported_storage": return tr("Для этого типа хранилища копирование недоступно.", "This storage type does not support backups.");
      default: return tr("Создание копий недоступно.", "Backups are unavailable.");
    }
  }

  function render(v) {
    const data = v.data, s = data.schedule, jobs = data.history;
    setMsg($("backup-alert"), data.available ? "" : unavailable(data.reason), "err");
    $("backup-data").hidden = false;
    // The operator may need to stop a saved schedule after a mount is removed.
    $("backup-actions").hidden = !data.available && !s.enabled;
    const driver = data.driver === "postgres" ? "PostgreSQL" : "SQLite";
    $("backup-scope").textContent = tr("Тайга копирует базу " + driver + " и локальные файлы почты без остановки сервера.",
      "Tayga copies the " + driver + " database and local mail files while the server is running.");
    const latest = jobs.find(job => job.kind === "create" && job.state === "ok");
    const current = data.running ? jobs.find(job => job.state === "running") : jobs[0];
    const status = $("backup-status");
    // Avoid repeating announcements in this live region on every poll.
    function update(el, value) {
      if (el.textContent !== value) el.textContent = value;
    }
    if (!data.running && v.pending) {
      setMsg(v.pending, "");
      v.pending = null;
    }
    update(status, current ? (current.kind === "verify" && current.state === "ok" ? result(current) : jobLabel(current) + " · " + result(current)) :
      data.running ? tr("Выполняется", "Running") : tr("Нет операций", "No activity"));
    status.className = "backup-" + (current?.state || (data.running ? "running" : "idle"));
    update($("backup-latest"), latest ? timestamp(latest.started_at) + " · " + fmtBytes(latest.bytes) : tr("Нет в истории", "None in history"));
    update($("backup-next"), !s.enabled ? tr("Расписание выключено", "Schedule off") :
      data.next_run ? timestamp(data.next_run, s.timezone) + " · " + s.timezone : tr("Не назначен", "Not scheduled"));
    $("backup-local").textContent = tr("Местное время", "Local time") + " · " + localZone;
    const key = JSON.stringify([lang, data.targets, s, data.minimum]);
    if (v.config !== key) {
      populate(v);
      v.config = key;
    }
    const rows = JSON.stringify([lang, data.targets, data.available, jobs]);
    if (rows !== v.rows) {
      renderHistory(v);
      v.rows = rows;
    }
    controls(v);
  }

  function guard(v) {
    return () => { if (!active(v)) throw Error("Session ended"); };
  }

  async function load(v) {
    if (!active(v) || v.busy) return;
    clearTimeout(v.timer);
    const request = ++v.request;
    v.loading = true;
    controls(v);
    try {
      const data = await api(base, {cache:"no-store", _guard:guard(v)});
      if (!active(v) || v.request !== request) return;
      data.history ||= [];
      data.targets ||= [];
      v.data = data;
      v.stale = false;
      render(v);
    } catch (error) {
      if (!active(v) || v.request !== request) return;
      if (error.status === 403) return close();
      v.stale = true;
      setMsg($("backup-alert"), tr("Не удалось обновить состояние. Проверьте соединение и нажмите «Обновить».",
        "Status update failed. Check your connection and select Refresh."), "err");
    } finally {
      if (active(v) && v.request === request) {
        v.loading = false;
        controls(v);
        v.timer = setTimeout(() => load(v), !v.stale && v.data?.running ? 3000 : 30000);
      }
    }
  }

  async function submit(v, operation, payload) {
    const message = $("backup-" + operation + "-msg"), save = operation === "schedule";
    if (!active(v) || v.busy || v.stale || !v.data || v.data.running) return;
    if (!v.data.available && !(save && !payload.enabled && v.data.schedule.enabled)) return;
    clearTimeout(v.timer);
    v.request++;
    v.busy = true;
    controls(v);
    setMsg(message, tr("Отправка запроса…", "Sending request…"));
    try {
      await api(base + "/" + operation, {
        method:save ? "PUT" : "POST", body:JSON.stringify(payload), _guard:guard(v)
      });
      if (!active(v)) return;
      if (save) {
        v.dirty = false;
        v.config = null;
      }
      if (!save) v.pending = message;
      setMsg(message, save ? tr("Расписание сохранено.", "Schedule saved.") :
        tr("Запрос принят. Результат появится в истории.", "Request accepted. Check the history for results."), "ok");
    } catch (error) {
      if (!active(v)) return;
      if (error.status === 403) return close();
      const reason = error.status === 409 ? tr("Другая операция уже выполняется.", "Another operation is in progress.") :
        error.status === 503 ? tr("Служба резервного копирования недоступна.", "Backup service unavailable.") :
        error.status === 400 && save ? tr("Проверьте время, часовой пояс и срок хранения.", "Check the time, time zone and retention limits.") :
        failure(error.data?.error) || tr("Не удалось выполнить запрос. Проверьте состояние перед повторной попыткой.", "Request failed. Check the current status before retrying.");
      setMsg(message, reason, "err");
    } finally {
      if (active(v)) {
        v.busy = false;
        v.stale = true;
        await load(v);
      }
    }
  }

  refresh.onclick = () => load(view);
  target.onchange = () => controls(view);
  $("backup-run").onclick = () => {
    if (target.value) submit(view, "run", {target:target.value});
  };
  more.onclick = () => {
    more.setAttribute("aria-expanded", String(more.getAttribute("aria-expanded") !== "true"));
    renderHistory(view);
    controls(view);
  };
  form.oninput = () => {
    if (!active(view)) return;
    view.dirty = true;
    fields.timezone.setCustomValidity("");
    if (!fields.enabled.checked) fields.rotate.checked = false;
    setMsg($("backup-schedule-msg"), "");
    controls(view);
  };
  $("backup-revert").onclick = () => {
    resetSchedule(view);
    controls(view);
    setMsg($("backup-schedule-msg"), "");
    fields.enabled.focus();
  };
  form.onsubmit = event => {
    event.preventDefault();
    if (!active(view) || !view.dirty) return;
    const enabled = fields.enabled.checked, rotate = enabled && fields.rotate.checked;
    const saved = view.data.schedule;
    const timezone = enabled ? fields.timezone.value.trim() : saved.timezone || localZone;
    if (enabled) {
      try {
        new Intl.DateTimeFormat("en", {timeZone:timezone});
      } catch {
        fields.timezone.setCustomValidity(tr("Выберите часовой пояс IANA.", "Choose an IANA time zone."));
        fields.timezone.reportValidity();
        return;
      }
    }
    submit(view, "schedule", {
      enabled, rotate,
      target:enabled ? fields.target.value : saved.target,
      frequency:enabled ? fields.frequency.value : saved.frequency,
      weekday:enabled ? Number(fields.weekday.value) : saved.weekday,
      time:enabled ? fields.time.value : saved.time,
      timezone,
      keep_last:rotate ? fields.keep_last.valueAsNumber : Math.max(saved.keep_last, +fields.keep_last.min),
      keep_days:rotate ? fields.keep_days.valueAsNumber : Math.max(saved.keep_days, +fields.keep_days.min)
    });
  };
  $("lang-select")?.addEventListener("change", () => {
    if (active(view) && view.data && !view.stale) render(view);
  });
  return {sync, close};
})();
