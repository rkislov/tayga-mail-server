const mmProfileSessions = (() => {
  const list = $('mm-sessions-list');
  const status = $('mm-sessions-status');
  const reload = $('mm-sessions-refresh');
  let generation = 0;
  const addinCard = $('outlook-chat-card');
  const addinAction = $('outlook-chat-action');
  const addinStatus = $('outlook-chat-status');
  const addinPath = '/api/v1/me/outlook-chat';

  function hideAddin() {
    if (!addinCard) return;
    addinCard.hidden = true;
    addinAction.onclick = null;
    setMsg(addinStatus, '');
  }

  async function loadAddin(revision, guard) {
    if (!addinCard) return;
    try {
      const current = await api(addinPath, {_guard: guard});
      guard();
      if (!current.available && !current.installed && !current.conflict) return;
      const installed = current.installed;
      $('outlook-chat-title').textContent = mailImageText('Чат в Тайге для Outlook', 'Tayga Chat for Outlook');
      $('outlook-chat-description').textContent = mailImageText(
        'При чтении письма выберите коллегу, чтобы открыть личный диалог в Mattermost. Outlook запрашивает доступ к открытому письму. Надстройка использует только имена и адреса участников.',
        'Open a direct message in Mattermost while reading email. Outlook asks for permission to read the current item. The add-in uses only participant names and email addresses.');
      addinAction.hidden = !!current.conflict;
      if (current.conflict) {
        setMsg(addinStatus, mailImageText('Другая надстройка использует этот идентификатор. Проверьте надстройки в Outlook.', 'Another add-in uses this ID. Review your add-ins in Outlook.'), 'err');
        addinCard.hidden = false;
        return;
      }
      addinAction.textContent = installed ? mailImageText('Удалить надстройку', 'Remove add-in') : mailImageText('Добавить в Outlook', 'Add to Outlook');
      addinAction.disabled = false;
      setMsg(addinStatus, !installed ? '' : !current.available ? mailImageText('Чат недоступен для этого профиля.', 'Chat is unavailable for this profile.') :
        current.stale ? mailImageText('Адрес сервера изменился. Удалите надстройку и добавьте её заново.', 'The server address has changed. Remove and reinstall the add-in.') :
        current.enabled ? mailImageText('Надстройка добавлена в ящик. Откройте письмо и выберите «Чат в Тайге».', 'Added to this mailbox. Open a message and choose Tayga Chat.') :
        mailImageText('Отключено в Outlook. Для повторной установки удалите надстройку.', 'Disabled in Outlook. Remove to reinstall.'));
      addinAction.onclick = async () => {
        if (generation !== revision || addinAction.disabled) return;
        const prompt = installed ? mailImageText('Удалить «Чат в Тайге» из этого ящика Outlook?', 'Remove Tayga Chat from this Outlook mailbox?') :
          mailImageText('Установить «Чат в Тайге» для этого ящика и разрешить чтение открытого письма в Outlook?', 'Install Tayga Chat for this mailbox and allow reading the open Outlook item?');
        if (!window.confirm(prompt)) return;
        addinAction.disabled = true;
        try {
          await api(addinPath, {method: installed ? 'DELETE' : 'POST', _guard: guard});
          guard();
          await refresh();
        } catch (error) {
          if (revision !== generation) return;
          setMsg(addinStatus, mailImageText('Не удалось изменить надстройку. Обновите профиль и повторите попытку.', 'Could not change the add-in. Refresh the profile and try again.'), 'err');
          addinAction.disabled = false;
        }
      };
      addinCard.hidden = false;
    } catch (error) {
      if (revision === generation) hideAddin();
    }
  }

  function reset() {
    generation++;
    hideAddin();
    list?.replaceChildren();
    if (status) setMsg(status, '');
    if (reload) reload.disabled = false;
  }

  function formatDate(value) {
    return new Date(value).toLocaleString(lang === 'en' ? 'en' : 'ru', {
      dateStyle: 'medium', timeStyle: 'short',
    });
  }

  async function refresh() {
    if (!list || !state.tokens?.access_token) return;
    const revision = ++generation;
    const guard = () => {
      if (revision !== generation || !state.tokens?.access_token) {
        throw new Error('Session changed');
      }
    };
    hideAddin();
    void loadAddin(revision, guard);
    reload.disabled = true;
    list.replaceChildren();
    setMsg(status, mailImageText('Загрузка…', 'Loading…'));
    try {
      const sessions = await api('/api/v4/users/me/sessions', {_guard: guard});
      guard();
      for (const session of sessions) {
        // The profiled web login also appears in the Mattermost session list.
        // Do not offer to revoke it or any entry from an older API without the flag.
        if (session.is_current === true) continue;
        const row = document.createElement('li');
        row.className = 'mm-session-row';
        const details = document.createElement('span');
        details.textContent = mailImageText('Последняя активность: ', 'Last active: ') +
          formatDate(session.last_activity_at) + ' · ' +
          mailImageText('Действует до: ', 'Expires: ') + formatDate(session.expires_at);
        row.append(details);
        if (session.is_current === false) {
          const revoke = document.createElement('button');
          revoke.type = 'button';
          revoke.className = 'btn-secondary';
          revoke.textContent = mailImageText('Завершить', 'End session');
          revoke.addEventListener('click', async () => {
            if (generation !== revision) return;
            if (!window.confirm(mailImageText('Завершить эту сессию Mattermost? На устройстве потребуется повторный вход.',
              'End this Mattermost session? The device will need to sign in again.'))) return;
            revoke.disabled = true;
            try {
              await api('/api/v4/users/sessions/revoke', {
                method: 'POST', body: JSON.stringify({session_id: session.id}), _guard: guard,
              });
              guard();
              await refresh();
            } catch (error) {
              if (revision !== generation) return;
              revoke.disabled = false;
              setMsg(status, error.data?.message || error.message, 'err');
            }
          });
          row.append(revoke);
        }
        list.append(row);
      }
      setMsg(status, list.childElementCount ? '' : mailImageText('Других активных сессий нет.', 'No other active sessions.'));
    } catch (error) {
      if (revision !== generation) return;
      const unavailable = [403, 404, 501].includes(error.status);
      setMsg(status, unavailable ? mailImageText('Mattermost недоступен для этой учётной записи.',
        'Mattermost is unavailable for this account.') : error.data?.message || error.message, unavailable ? '' : 'err');
    } finally {
      if (revision === generation) reload.disabled = false;
    }
  }

  reload?.addEventListener('click', refresh);
  return {refresh, reset};
})();
