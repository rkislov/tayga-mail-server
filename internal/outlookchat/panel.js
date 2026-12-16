(() => {
  'use strict';
  const byID = id => document.getElementById(id);
  const english = () => /^en/i.test(window.Office?.context?.displayLanguage || navigator.language);
  const label = (ru, en) => english() ? en : ru;
  const status = text => { byID('status').textContent = text; };

  function address(value) {
    const email = String(value || '').trim().toLowerCase();
    const [local, domain, extra] = email.split('@');
    if (extra !== undefined || email.length > 254 || local.length > 64 || !domain?.includes('.')) return '';
    if (!/^[a-z0-9!#$%&'*+\/=?^_`{|}~-]+(?:\.[a-z0-9!#$%&'*+\/=?^_`{|}~-]+)*$/i.test(local)) return '';
    return domain.split('.').every(part => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/i.test(part)) ? email : '';
  }

  function browserLink(link) {
    link.addEventListener('click', event => {
      try {
        const ui = window.Office?.context?.ui;
        if (typeof ui?.openBrowserWindow !== 'function') return;
        ui.openBrowserWindow(link.href);
        event.preventDefault();
      } catch { /* A regular link works in clients without OpenBrowserWindow. */ }
    });
  }

  const organization = byID('organization');
  browserLink(organization);

  // The host can replace the Office object while loading its platform script.
  // Read the live context on each attempt and never reuse a previous message.
  function render() {
    const people = byID('people');
    people.replaceChildren();
    byID('title').textContent = label('Чат в Тайге', 'Tayga Chat');
    byID('notice').textContent = label('Откроется личный диалог в Mattermost. Текст письма останется в Outlook.',
      'Opens a direct message in Mattermost. The email stays in Outlook.');
    organization.textContent = label('Справочник и оргструктура ↗', 'Directory and organization ↗');
    const mailbox = window.Office?.context?.mailbox;
    const item = mailbox?.item;
    if (!item) {
      status(label('Откройте письмо в Outlook или выберите коллегу в справочнике.', 'Open an email in Outlook or choose a colleague in the directory.'));
      return false;
    }
    const account = address(mailbox.userProfile?.emailAddress);
    if (!account) {
      status(label('Outlook не передал адрес вашего ящика. Выберите коллегу в справочнике.',
        'Open an email under your own Outlook account, or choose a colleague in the directory.'));
      return false;
    }
    const seen = new Set([account]);
    const domain = account.split('@')[1];
    // Never inspect the subject, message body, attachments or blind recipients.
    for (const person of [item.from, item.sender, ...Array.from(item.to || []), ...Array.from(item.cc || [])]) {
      const peer = address(person?.emailAddress);
      if (!peer || seen.has(peer) || peer.split('@')[1] !== domain) continue;
      seen.add(peer);
      const li = document.createElement('li');
      const link = document.createElement('a');
      const url = new URL('/', window.location.origin);
      url.hash = 'chat?' + new URLSearchParams({peer, account}).toString();
      link.href = url.href;
      link.target = '_blank';
      link.rel = 'noopener noreferrer';
      const name = document.createElement('strong');
      name.textContent = person.displayName || peer;
      const email = document.createElement('span');
      email.textContent = peer;
      const action = document.createElement('i');
      action.textContent = label('В чат ↗', 'Chat ↗');
      link.append(name, email, action);
      browserLink(link);
      li.append(link);
      people.append(li);
    }
    status(people.childElementCount ?
      label('С кем хотите обсудить письмо?', 'Who would you like to chat with?') :
      label('В письме нет других участников из вашего домена.', 'No other participants belong to your domain.'));
    return true;
  }

  let pending;
  let attempt = 0;
  function refresh() {
    clearTimeout(pending);
    try {
      if (render()) return;
    } catch {
      byID('people').replaceChildren();
      status(label('Outlook не передал участников письма. Откройте справочник ниже.',
        'Outlook could not provide the participants. Open the directory below.'));
    }
    if (attempt < 5) pending = setTimeout(refresh, 250 * 2 ** attempt++);
  }

  function unavailable() {
    status(navigator.language?.startsWith('en') ?
      'Office.js could not load. Choose a colleague in the directory.' :
      'Не удалось загрузить Office.js. Выберите коллегу в справочнике.');
  }

  const office = window.Office;
  if (!office?.onReady) {
    unavailable();
    return;
  }
  // Some Mac clients expose mailbox.item before the onReady promise settles.
  // Do not leave an inert panel if the host never completes initialization.
  let ready = false;
  const deadline = setTimeout(() => {
    if (ready) return;
    try {
      if (window.Office?.context?.mailbox) return refresh();
    } catch { /* No mailbox context. The directory is still usable. */ }
    status(label('Outlook не подключил надстройку к письму. Откройте справочник ниже.',
      'Outlook did not connect this add-in to your message. Open the directory below.'));
  }, 6000);
  function connected() {
    if (ready) return;
    ready = true;
    clearTimeout(deadline);
    refresh();
  }
  try {
    office.onReady(connected)?.catch?.(() => {
      if (!ready) { clearTimeout(deadline); unavailable(); }
    });
  } catch {
    clearTimeout(deadline);
    unavailable();
  }
})();
