function mailSMIMEField(labelText, type, accept) {
  const label = document.createElement('label');
  label.className = 'field';
  const input = document.createElement('input');
  input.className = 'field-input';
  input.type = type;
  if (accept) input.accept = accept;
  if (type === 'password') {
    input.autocomplete = 'new-password';
    input.maxLength = 1024;
  }
  label.append(labelText, input);
  return {label, input};
}

function mailSMIMEFile(file) {
  if (!file || file.size === 0 || file.size > 1024 * 1024) {
    throw new Error(t('smime_file_required'));
  }
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result).split(',', 2)[1]);
    reader.onerror = () => reject(new Error(t('smime_file_error')));
    reader.readAsDataURL(file);
  });
}

function syncComposeSMIME(mode = $('compose-smime-mode').value) {
  $('compose-smime-mode').value = mode;
  $('compose-smime-fields').hidden = !mode;
  $('compose-smime-recipients-label').hidden = mode !== 'sign_encrypt';
  $('compose-smime').open = !!mode;
}

function resetComposeSMIME(mode = '') {
  $('compose-smime-pkcs12').value = '';
  $('compose-smime-password').value = '';
  $('compose-smime-recipients').value = '';
  syncComposeSMIME(mode);
}

async function composeSMIMEOptions() {
  const mode = $('compose-smime-mode').value;
  if (!mode) return null;
  if (!window.isSecureContext) throw new Error(t('smime_https'));
  const passwordInput = $('compose-smime-password');
  const password = passwordInput.value;
  passwordInput.value = '';
  const file = $('compose-smime-pkcs12').files[0];
  const recipients = mode === 'sign_encrypt' ? [...$('compose-smime-recipients').files] : [];
  if (recipients.length > 100) throw new Error(t('smime_recipient_limit'));
  return {mode, pkcs12: await mailSMIMEFile(file), password,
    recipients: await Promise.all(recipients.map(mailSMIMEFile))};
}

$('compose-smime-mode')?.addEventListener('change', () => syncComposeSMIME());
new MutationObserver(() => {
  if ($('compose-backdrop').classList.contains('hidden')) resetComposeSMIME();
}).observe($('compose-backdrop'), {attributes:true, attributeFilter:['class']});

function renderMailSMIME(message, host) {
  if (!message.smime) return false;
  const {encrypted, signature, unsupported} = message.smime;
  const locked = encrypted && !message.smime_open;
  const panel = document.createElement('section');
  panel.className = 'reader-headers';
  const status = document.createElement('p');
  status.className = 'msg';
  status.setAttribute('role','status');
  const label = unsupported ? 'smime_unsupported' : locked ? 'smime_locked' : encrypted ? 'smime_unlocked' : '';
  const signatureLabel = signature ? 'smime_signature_' + signature : encrypted && !locked ? 'smime_signature_missing' : '';
  status.textContent = [label, signatureLabel].filter(Boolean).map(t).join(' · ');
  panel.append(status);
  host.append(panel);
  if (!locked || unsupported) return !!unsupported;
  if (!window.isSecureContext) {
    status.textContent = t('smime_https');
    return true;
  }

  const details = document.createElement('details');
  const summary = document.createElement('summary');
  summary.textContent = t('smime_decrypt');
  const form = document.createElement('form');
  const key = mailSMIMEField(t('smime_identity'), 'file', '.p12,.pfx');
  const password = mailSMIMEField(t('smime_password'), 'password');
  const unlock = document.createElement('button');
  unlock.type = 'submit';
  unlock.className = 'btn-primary';
  unlock.textContent = t('smime_decrypt');
  const hint = document.createElement('p');
  hint.className = 'meta';
  hint.textContent = t('smime_key_use');
  form.append(hint, key.label, password.label, unlock);
  details.append(summary, form);
  panel.append(details);
  form.onsubmit = async event => {
    event.preventDefault();
    if (unlock.disabled) return;
    unlock.disabled = true;
    const owner = state.me?.id;
    const passphrase = password.input.value;
    password.input.value = '';
    try {
      const pkcs12 = await mailSMIMEFile(key.input.files[0]);
      key.input.value = '';
      if (state.me?.id !== owner || !form.isConnected) return;
      const decoded = await api('/api/v1/mail/messages/' + encodeURIComponent(message.id) + '/smime', {
        method:'POST', body:JSON.stringify({pkcs12,password:passphrase}),
      });
      if (form.isConnected && state.me?.id === owner && mailState.messageID === message.id) {
        showMailReader({...message,...decoded,smime_open:true});
      }
    } catch (error) {
      if (form.isConnected) setMsg(status,error.message,'err');
    } finally { unlock.disabled = false; }
  };
  return true;
}

function downloadDecryptedAttachment(encoded, filename) {
  const bytes = Uint8Array.from(atob(encoded), character => character.charCodeAt(0));
  const object = URL.createObjectURL(new Blob([bytes], {type:'application/octet-stream'}));
  const link = document.createElement('a');
  link.href = object;
  link.download = filename;
  link.click();
  setTimeout(() => URL.revokeObjectURL(object), 1000);
}
