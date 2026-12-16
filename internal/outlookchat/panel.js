(() => {
  'use strict';
  const byID = id => document.getElementById(id);
  const outlook = window.Office;
  const english = () => /^en/i.test(outlook?.context?.displayLanguage || navigator.language);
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
      if (typeof outlook.context.ui?.openBrowserWindow !== 'function') return;
      try {
        outlook.context.ui.openBrowserWindow(link.href);
        event.preventDefault();
      } catch { /* A regular link works in clients without OpenBrowserWindow. */ }
    });
  }

  function render() {
    const mailbox = outlook?.context?.mailbox;
    const account = address(mailbox?.userProfile?.emailAddress);
    const item = mailbox?.item;
    const people = byID('people');
    people.replaceChildren();
    byID('title').textContent = label('Чат в Тайге', 'Tayga Chat');
    byID('notice').textContent = label('Откроется личный диалог в Mattermost. Текст письма останется в Outlook.',
      'Opens a direct message in Mattermost. The email stays in Outlook.');
    if (!account || !item) {
      status(label('Откройте письмо в Outlook, чтобы выбрать собеседника.', 'Open an email in Outlook to choose a colleague.'));
      return;
    }
    const organization = byID('organization');
    organization.textContent = label('Справочник и оргструктура ↗', 'Directory and organization ↗');
    browserLink(organization);
    organization.hidden = false;
    const seen = new Set([account]);
    const domain = account.split('@')[1];
    // Never inspect the subject, message body, attachments or blind recipients.
    for (const person of [item.from, item.sender, ...(item.to || []), ...(item.cc || [])]) {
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
  }

  if (outlook?.onReady) outlook.onReady(render);
  else status(navigator.language?.startsWith('en') ? 'Office.js could not load. Reopen this pane in Outlook.' :
    'Не удалось загрузить Office.js. Откройте панель в Outlook ещё раз.');
})();
