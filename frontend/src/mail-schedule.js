function createMailScheduleDialog(title) {
  const dialog = document.createElement('dialog');
  dialog.className = 'recipient-dialog';
  dialog.setAttribute('aria-label', title);

  const header = document.createElement('header');
  const label = document.createElement('strong');
  label.textContent = title;
  const close = document.createElement('button');
  close.type = 'button';
  close.className = 'btn-secondary btn-sm';
  close.textContent = t('close');
  close.onclick = () => dialog.close();
  header.append(label, close);
  dialog.append(header);
  dialog.addEventListener('close', () => dialog.remove(), {once: true});
  document.body.append(dialog);
  return dialog;
}

function mailScheduleTime(title) {
  const dialog = createMailScheduleDialog(title);
  const form = document.createElement('form');
  const label = document.createElement('label');
  label.textContent = mailImageText('Дата и время', 'Date and time');
  const input = document.createElement('input');
  input.type = 'datetime-local';
  input.className = 'field-input';
  input.min = calendarLocalInput(Date.now() + 60000);
  input.value = calendarLocalInput(Date.now() + 3600000);
  input.required = true;
  label.append(input);
  const footer = document.createElement('footer');
  const submit = document.createElement('button');
  submit.className = 'btn-spray';
  submit.textContent = t('ok');
  footer.append(submit);
  form.append(label, footer);
  dialog.append(form);
  return new Promise(resolve => {
    let result = null;
    form.addEventListener('submit', event => {
      event.preventDefault();
      const when = new Date(input.value);
      if (Number.isNaN(when.getTime()) || when <= new Date()) {
        input.setCustomValidity(mailImageText('Выберите время в будущем.', 'Choose a future time.'));
        input.reportValidity();
        return;
      }
      result = when;
      dialog.close();
    });
    input.addEventListener('input', () => input.setCustomValidity(''));
    dialog.addEventListener('close', () => resolve(result), {once: true});
    dialog.showModal();
  });
}

function mailSnoozeAction(message, readerDialog) {
  const folder = mailState.mailboxes.find(item => item.id === message.mailbox_id);
  if (message.owner_id !== state.me?.id || !['INBOX', 'Scheduled'].includes(folder?.name)) return null;

  const wake = folder.name === 'Scheduled';
  if (wake && !message.snoozed_until) return null;
  const label = wake ? mailImageText('Вернуть во «Входящие»', 'Return to Inbox') : mailImageText('Отложить письмо', 'Snooze message');
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'btn-secondary btn-sm';
  button.dataset.mailAction = 'snooze';
  button.textContent = label;
  button.setAttribute('aria-label', label);
  if (wake) button.title = mailImageText('Запланированный возврат: ', 'Scheduled return: ') + new Date(message.snoozed_until).toLocaleString(calLocale());
  button.onclick = async () => {
    const identity = state.me?.id;
    const when = wake ? null : await mailScheduleTime(label);
    if (state.me?.id !== identity || (!wake && !when)) return;
    button.disabled = true;
    try {
      await api('/api/v1/mail/messages/' + encodeURIComponent(message.id) + '/snooze', wake ? {method: 'DELETE'} : {
        method: 'POST', body: JSON.stringify({until: when.toISOString()}),
      });
      if (readerDialog?.open) readerDialog.close();
      if (mailState.messageID === message.id) mailState.messageID = '';
      await refreshMail();
    } catch (error) {
      button.disabled = false;
      if (readerDialog?.open) readerDialog.close();
      await askAlert(error.message);
    }
  };
  return button;
}

$('btn-mail-scheduled')?.addEventListener('click', async () => {
  const dialog = createMailScheduleDialog(t('mail_scheduled_send'));
  const list = document.createElement('div');
  list.className = 'recipient-list';
  const status = document.createElement('p');
  status.className = 'meta';
  status.setAttribute('role', 'status');
  status.textContent = mailImageText('Загрузка…', 'Loading…');
  dialog.append(status, list);
  dialog.showModal();

  async function refresh() {
    try {
      const result = await api('/api/v1/mail/scheduled');
      if (!dialog.open) return;
      list.replaceChildren();
      status.textContent = result.messages.length ? '' : mailImageText('Запланированных писем нет.', 'No scheduled messages.');
      for (const job of result.messages) {
        const row = document.createElement('div');
        row.className = 'actions';
        const subject = document.createElement('strong');
        subject.textContent = job.subject || mailImageText('Без темы', 'No subject');
        const when = document.createElement('time');
        when.dateTime = job.send_at;
        when.textContent = new Date(job.send_at).toLocaleString(calLocale());
        const cancel = document.createElement('button');
        cancel.type = 'button';
        cancel.className = 'btn-secondary btn-sm';
        cancel.textContent = mailImageText('Отменить отправку', 'Cancel send');
        cancel.onclick = async () => {
          cancel.disabled = true;
          try {
            await api('/api/v1/mail/scheduled/' + encodeURIComponent(job.id), {method: 'DELETE'});
            await refresh();
          } catch (error) {
            status.textContent = error.message;
            cancel.disabled = false;
          }
        };
        row.append(subject, when, cancel);
        list.append(row);
      }
    } catch (error) {
      if (dialog.open) status.textContent = error.message;
    }
  }
  await refresh();
});
