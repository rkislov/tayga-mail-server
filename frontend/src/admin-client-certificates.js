function canManageUserClientCertificates(user) {
  if (user.auth_source && user.auth_source !== 'local') return false;
  const roles = user.roles || [];
  const privileged = user.is_global_admin || roles.includes('tenant_admin') || roles.includes('domain_admin');
  return state.me?.is_global_admin || user.id === state.me?.id || !privileged;
}

function openUserClientCertificates(user) {
  if (!user) return;
  const label = mailImageText;
  const actor = state.me?.id;
  const endpoint = '/api/v1/admin/users/' + encodeURIComponent(user.id) + '/client-certificates';
  const dialog = directoryDialog(label('Клиентские сертификаты', 'Client certificates') + ' · ' + user.email);
  const panel = document.createElement('section');
  const status = document.createElement('p');
  status.className = 'msg';
  status.setAttribute('role', 'status');
  const delivery = document.createElement('section');
  dialog.append(panel, delivery, status);
  const active = () => dialog.open && actor === state.me?.id;
  const guard = () => { if (!active()) throw new Error(t('session_expired')); };
  let confirmation;
  const close = () => {
    confirmation?.close();
    dialog.close();
  };
  window.addEventListener('tms-products-session-ended', close, {once:true});
  dialog.addEventListener('close', () => {
    window.removeEventListener('tms-products-session-ended', close);
    delivery.replaceChildren();
  }, {once:true});
  let busy = false;

  function paragraph(text) {
    const element = document.createElement('p');
    element.className = 'meta';
    element.textContent = text;
    return element;
  }
  function field(text, control) {
    const element = document.createElement('label');
    element.className = 'field';
    control.className = 'field-input';
    element.append(text, control);
    return element;
  }
  function actionRow(...controls) {
    const row = document.createElement('div');
    row.className = 'communications-actions';
    row.append(...controls);
    return row;
  }

  function confirmChange(message) {
    confirmation = directoryDialog(label('Подтвердите действие', 'Confirm action'));
    const prompt = confirmation;
    return new Promise(resolve => {
      prompt.append(paragraph(message), actionRow(
        directoryButton(t('cancel'), () => prompt.close()),
        directoryButton(label('Подтвердить', 'Confirm'), () => prompt.close('confirm'), true),
      ));
      prompt.addEventListener('close', () => {
        confirmation = undefined;
        resolve(prompt.returnValue === 'confirm');
      }, {once:true});
    });
  }

  async function load() {
    render(await api(endpoint, {_guard:guard}));
  }
  async function act(work) {
    if (busy || !active()) return;
    busy = true;
    panel.inert = true;
    setMsg(status, '');
    try {
      await work();
      await load();
    } catch (error) {
      if (active()) setMsg(status, error.message, 'err');
    } finally {
      busy = false;
      panel.inert = false;
    }
  }
  function saveAuthorization(enabled) {
    return act(async () => {
      await api(endpoint, {_guard:guard, method:'PATCH', body:JSON.stringify({enabled})});
      delivery.replaceChildren();
    });
  }

  function showBundle(bundle) {
    const password = document.createElement('input');
    password.type = 'text';
    password.value = bundle.password;
    password.readOnly = true;
    password.autocomplete = 'off';
    const copy = directoryButton(label('Скопировать пароль', 'Copy password'), async () => {
      if (!active()) return;
      try {
        await navigator.clipboard.writeText(password.value);
        if (active()) setMsg(status, label('Пароль скопирован.', 'Password copied.'), 'ok');
      } catch {
        password.select();
      }
    });
    const download = directoryButton(label('Скачать комплект', 'Download bundle'), () => {
      if (!active()) return;
      const bytes = Uint8Array.from(atob(bundle.content), character => character.charCodeAt(0));
      const url = URL.createObjectURL(new Blob([bytes], {type:bundle.mime_type}));
      const link = document.createElement('a');
      link.href = url;
      link.download = bundle.filename;
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    }, true);
    delivery.replaceChildren(
      paragraph(label('Сохраните комплект и передайте пароль отдельно. После закрытия окна скачивание недоступно.',
        'Save the bundle and send the password separately. Download is available until you close this window.')),
      field(label('Пароль импорта', 'Import password'), password),
      actionRow(download, copy),
    );
  }

  function render(view) {
    guard();
    panel.replaceChildren();
    const enabled = view.enabled || view.legacy_enrollment;
    const toggle = directoryButton(
      enabled ? label('Отключить вход по сертификату', 'Disable certificate login') :
        label('Включить вход по сертификату', 'Enable certificate login'),
      async () => {
        if (enabled && !await confirmChange(label('Отключить вход по сертификату и отозвать выпущенные комплекты?',
          'Disable certificate login and revoke issued bundles?'))) return;
        saveAuthorization(!enabled);
      },
    );
    toggle.disabled = !enabled && !view.account_active;
    panel.append(paragraph(enabled ? label('Вход по сертификату включён', 'Certificate login enabled') :
      label('Вход по сертификату выключен', 'Certificate login disabled')), actionRow(toggle));

    if (!view.issuer_ready) {
      panel.append(paragraph(label('Для выпуска мобильных комплектов настройте выпускающий УЦ на сервере.',
        'Configure the issuing CA on the server to issue mobile bundles.')));
    } else if (view.legacy_enrollment && !view.enabled && view.account_active) {
      panel.append(actionRow(directoryButton(label('Разрешить выпуск для устройств', 'Allow device issuance'), () => saveAuthorization(true))));
    } else if (view.enabled && view.account_active) {
      const form = document.createElement('form');
      const device = document.createElement('input');
      device.required = true;
      device.maxLength = 80;
      device.placeholder = label('Например, рабочий телефон', 'For example, work phone');
      const platform = document.createElement('select');
      platform.append(new Option('iPhone / iPad', 'ios'), new Option('Android', 'android'));
      const issue = document.createElement('button');
      issue.className = 'btn-spray';
      issue.type = 'submit';
      issue.textContent = label('Выпустить комплект', 'Issue bundle');
      form.append(field(label('Имя устройства', 'Device name'), device),
        field(label('Платформа', 'Platform'), platform), actionRow(issue));
      form.onsubmit = event => {
        event.preventDefault();
        act(async () => {
          const bundle = await api(endpoint, {_guard:guard, method:'POST',
            body:JSON.stringify({label:device.value, platform:platform.value})});
          showBundle(bundle);
        });
      };
      panel.append(form);
    }

    if (view.certificates.length === 0) return;
    const heading = document.createElement('h3');
    heading.textContent = label('Выпущенные сертификаты', 'Issued certificates');
    const list = document.createElement('ul');
    for (const certificate of view.certificates) {
      const item = document.createElement('li');
      const expires = new Date(certificate.expires_at * 1000);
      const platform = certificate.platform === 'ios' ? 'iPhone / iPad' : 'Android';
      const text = document.createElement('strong');
      text.textContent = certificate.label + ' · ' + platform;
      const date = formatCertificateDate(expires);
      const expired = expires.getTime() <= Date.now();
      item.append(text, paragraph(certificate.revoked ? label('Отозван', 'Revoked') :
        expired ? label('Истёк', 'Expired') + ' · ' + date :
          label('Действует до', 'Valid through') + ' ' + date));
      if (!certificate.revoked && !expired) {
        const revoke = directoryButton(label('Отозвать', 'Revoke'), async () => {
          if (!await confirmChange(label('Отозвать этот сертификат?', 'Revoke this certificate?'))) return;
          act(async () => {
            await api(endpoint + '/' + certificate.fingerprint, {_guard:guard, method:'DELETE'});
            delivery.replaceChildren();
          });
        });
        item.append(revoke);
      }
      list.append(item);
    }
    panel.append(heading, list);
  }
  load().catch(error => { if (active()) setMsg(status, error.message, 'err'); });
}
