function sipPhoneModel(model) {
  return {
    'eltex-vp17': 'Eltex VP-17',
    'siemens-openstage': 'Siemens OpenStage (DLS)',
    'yealink': 'Yealink',
    'grandstream': 'Grandstream',
    'cisco-mpp': 'Cisco MPP',
    'poly-uc': 'Poly UC',
    'snom-d': 'Snom D',
    'audiocodes-400hd': 'AudioCodes 400HD',
  }[model] || model;
}

function openSIPProvisioning(domain) {
  const title = t('sip_provisioning');
  const label = mailImageText;
  const dialog = directoryDialog(title + ' · ' + domain.name, 'org-editor sip-provisioning');
  const endpoint = '/api/v1/admin/domains/' + encodeURIComponent(domain.id) + '/sip/provisioning';
  const form = document.createElement('form');
  form.className = 'sip-provisioning-editor';
  const config = document.createElement('div'), deviceList = document.createElement('div');
  config.className = deviceList.className = 'sip-provisioning-editor';
  const footer = document.createElement('div');
  footer.className = 'communications-actions';
  const save = directoryButton(t('save'), null, true);
  save.type = 'submit';
  const reload = directoryButton(t('refresh'), () => load());
  const status = document.createElement('p');
  status.className = 'msg';
  status.setAttribute('role', 'status');
  footer.append(save, reload);
  form.append(config, deviceList, footer, status);
  dialog.append(form);
  let plan;

  function field(caption, control) {
    const field = document.createElement('label');
    field.className = 'field-label';
    control.className = 'field-input';
    field.append(caption, control);
    return field;
  }

  function input(caption, model, key, options = {}) {
    const control = document.createElement('input');
    control.type = options.type || 'text';
    control.value = model[key] || '';
    control.required = !!options.required;
    control.placeholder = options.placeholder || '';
    control.autocomplete = options.type === 'password' ? 'new-password' : 'off';
    control.oninput = () => { model[key] = control.value; };
    return field(caption, control);
  }

  function checkbox(caption, model, key) {
    const element = document.createElement('label');
    element.className = 'field-check';
    const control = document.createElement('input');
    control.type = 'checkbox';
    control.checked = !!model[key];
    control.onchange = () => { model[key] = control.checked; };
    element.append(control, caption);
    return element;
  }

  function render() {
    const enabled = checkbox(label('Разрешить выдачу профилей', 'Allow profile delivery'), plan, 'enabled');
    const networks = document.createElement('textarea');
    networks.rows = 3;
    networks.placeholder = '192.168.10.0/24';
    networks.value = (plan.allowed_networks || []).join('\n');
    networks.required = plan.enabled;
    enabled.firstElementChild.addEventListener('change', () => { networks.required = plan.enabled; });
    networks.oninput = () => { plan.allowed_networks = networks.value.split(/[\s,]+/).filter(Boolean); };
    const mode = document.createElement('p');
    mode.className = 'meta';
    mode.textContent = plan.tftp
      ? label('TFTP включён. Для выдачи по сети укажите IP телефона в разрешённой подсети.', 'TFTP is active. For network delivery, enter an IP in an allowed network.')
      : label('TFTP не запущен. Пользователи могут скачать пакеты из профиля.', 'TFTP is inactive. Users can download packages from their profiles.');
    const settings = document.createElement('div');
    settings.className = 'communications-fields';
    settings.append(
      field(label('Разрешённые подсети IPv4', 'Allowed IPv4 networks'), networks),
      input(label('SIP-регистратор · адрес:порт', 'SIP registrar · address:port'), plan, 'registrar', {placeholder:'sip.example.org:5061'}),
    );
    config.replaceChildren(enabled, settings, mode);
    const heading = document.createElement('h4');
    heading.textContent = label('Назначенные телефоны', 'Assigned phones');
    deviceList.replaceChildren(heading);
    for (const [index, device] of plan.devices.entries()) {
      const card = document.createElement('section'), fields = document.createElement('div');
      card.className = 'communications-card';
      fields.className = 'communications-fields';
      const model = document.createElement('select');
      for (const name of plan.models) model.add(new Option(sipPhoneModel(name), name));
      model.value = device.profile;
      const vpn = input(label('Архив OpenVPN по HTTPS', 'OpenVPN archive over HTTPS'), device, 'openvpn_url', {
        type:'url', placeholder:'https://vpn.example.org/device.tar',
      });
      const setVPN = () => { vpn.hidden = device.profile !== 'yealink'; };
      model.onchange = () => {
        device.profile = model.value;
        if (device.profile !== 'yealink') device.openvpn_url = vpn.lastElementChild.value = '';
        setVPN();
      };
      setVPN();
      fields.append(
        input(label('Пользователь', 'User'), device, 'user', {type:'email', required:true}),
        field(label('Модель телефона', 'Phone model'), model),
        input(label('MAC-адрес', 'MAC address'), device, 'mac', {required:true, placeholder:'02:00:00:00:00:01'}),
        input(label('Локальный IP для автонастройки', 'Local IP for provisioning'), device, 'ip', {placeholder:'192.168.10.15'}),
        input(label('Текущий SIP-пароль', 'Current SIP password'), device, 'password', {
          type:'password', required:!device.password_set,
          placeholder:device.password_set ? label('Пароль сохранён','Password is saved') : '',
        }),
        vpn,
      );
      const actions = document.createElement('div');
      actions.className = 'communications-actions';
      actions.append(checkbox('SIP TLS', device, 'secure'), directoryButton(t('delete'), () => {
        plan.devices.splice(index, 1);
        render();
      }));
      card.append(fields, actions);
      deviceList.append(card);
    }
    const add = directoryButton(label('Назначить телефон', 'Assign a phone'), () => {
      plan.devices.push({profile:'yealink', secure:false});
      render();
    });
    deviceList.append(add);
  }

  async function load() {
    save.disabled = reload.disabled = true;
    try {
      const current = await api(endpoint);
      if (!dialog.open) return;
      plan = current;
      render();
      setMsg(status, '');
    } catch (error) {
      if (dialog.open) setMsg(status, error.message, 'err');
    } finally { save.disabled = !plan; reload.disabled = false; }
  }

  form.onsubmit = async event => {
    event.preventDefault();
    if (!plan || save.disabled) return;
    save.disabled = reload.disabled = true;
    const devices = plan.devices.map(({password, ...device}) => ({...device, ...(password ? {password} : {})}));
    try {
      const saved = await api(endpoint, {method:'PUT', body:JSON.stringify({...plan, devices})});
      if (!dialog.open) return;
      plan = saved;
      render();
      setMsg(status, label('Настройки сохранены. Пакеты доступны в профилях пользователей.', 'Settings saved. Packages are available from user profiles.'), 'ok');
    } catch (error) {
      if (dialog.open) setMsg(status, error.status === 409
        ? label('Настройки уже изменились. Обновите их перед сохранением.', 'Settings changed. Reload before saving.')
        : error.message, 'err');
    } finally { save.disabled = reload.disabled = false; }
  };
  load();
}

$('sip-admin-provisioning').addEventListener('click', () => {
  const domain = sipAdminDomains.find(item => item.id === sipAdminDomain.value);
  if (domain) openSIPProvisioning(domain);
});

let sipProfileAssignmentRequest = 0;
async function refreshPhoneAssignments() {
  const request = ++sipProfileAssignmentRequest;
  const card = $('sip-profile-devices');
  const list = $('sip-profile-device-list');
  const account = state.me;
  card.hidden = true;
  list.replaceChildren();
  if (!account?.features?.sip || !state.tokens?.access_token) return;
  try {
    const {devices} = await api('/api/v1/sip/provisioning');
    if (request !== sipProfileAssignmentRequest || state.me?.id !== account.id || !devices.length) return;
    for (const device of devices) {
      const item = document.createElement('li'), info = document.createElement('span');
      const name = document.createElement('strong');
      const mac = document.createElement('small');
      name.textContent = sipPhoneModel(device.profile);
      mac.textContent = device.mac.match(/../g).join(':');
      info.append(name, mac);
      const download = directoryButton(mailImageText('Скачать ZIP','Download ZIP'), async () => {
        download.disabled = true;
        const status = $('sip-profile-device-status');
        const url = '/api/v1/sip/provisioning/' + encodeURIComponent(device.mac);
        const getPackage = () => fetch(url, {headers:{Authorization:'Bearer ' + state.tokens.access_token}});
        try {
          let response = await getPackage();
          if (state.me?.id !== account.id) return;
          if (response.status === 401 && await refreshAccessToken() && state.me?.id === account.id) {
            response = await getPackage();
          }
          if (!response.ok) throw new Error(mailImageText('Пакет недоступен. Проверьте назначение и SIP-пароль у администратора.',
            'The package is unavailable. Ask an administrator to check the assignment and SIP password.'));
          const archive = await response.blob();
          if (state.me?.id !== account.id) return;
          const link = document.createElement('a');
          link.href = URL.createObjectURL(archive);
          link.download = 'tayga-phone-' + device.mac + '.zip';
          link.click();
          setTimeout(() => URL.revokeObjectURL(link.href), 1000);
          setMsg(status, '');
        } catch (error) {
          if (state.me?.id === account.id) setMsg(status, error.message, 'err');
        } finally { download.disabled = false; }
      });
      item.append(info, download);
      list.append(item);
    }
    setMsg($('sip-profile-device-status'), '');
    card.hidden = false;
  } catch { /* An unavailable phone package must not interrupt the user profile. */ }
}
