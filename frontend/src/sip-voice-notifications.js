async function wavForSIPVoiceNotification(file, maxSeconds = 30, minSeconds = 0) {
  const sizeLimit = 15 * 1024 * 1024;
  if (!file.size || file.size > sizeLimit) {
    throw new Error(mailImageText('Выберите аудиофайл размером до 15 МБ.', 'Choose an audio file of up to 15 MB.'));
  }
  const AudioDecoder = window.AudioContext || window.webkitAudioContext;
  const AudioRenderer = window.OfflineAudioContext || window.webkitOfflineAudioContext;
  if (!AudioDecoder || !AudioRenderer) throw new Error(mailImageText('В браузере недоступна обработка аудио.', 'Audio processing is unavailable in this browser.'));
  const decoder = new AudioDecoder();
  try {
    let sourceBuffer;
    try { sourceBuffer = await decoder.decodeAudioData(await file.arrayBuffer()); }
    catch { throw new Error(mailImageText('Браузер не смог открыть этот аудиофайл. Попробуйте WAV или MP3.', 'This browser could not open the file. Try WAV or MP3.')); }
    if (!sourceBuffer.length || sourceBuffer.duration > maxSeconds || sourceBuffer.duration < minSeconds) {
      throw new Error(minSeconds ? t('sip_hold_duration') :
        mailImageText('Длительность записи должна быть до 30 секунд.', 'A recording must be up to 30 seconds long.'));
    }
    const rate = 8000, frames = Math.max(1, Math.round(sourceBuffer.duration * rate));
    const renderer = new AudioRenderer(1, frames, rate);
    const source = renderer.createBufferSource();
    source.buffer = sourceBuffer;
    source.connect(renderer.destination);
    source.start();
    const samples = (await renderer.startRendering()).getChannelData(0);
    const wav = new ArrayBuffer(44 + samples.length * 2);
    const view = new DataView(wav);
    for (const [offset, word] of [[0,'RIFF'],[8,'WAVE'],[12,'fmt '],[36,'data']]) {
      for (let i = 0; i < word.length; i++) view.setUint8(offset+i, word.charCodeAt(i));
    }
    view.setUint32(4, wav.byteLength-8, true);
    view.setUint32(16, 16, true);
    view.setUint16(20, 1, true);
    view.setUint16(22, 1, true);
    view.setUint32(24, rate, true);
    view.setUint32(28, rate*2, true);
    view.setUint16(32, 2, true);
    view.setUint16(34, 16, true);
    view.setUint32(40, samples.length*2, true);
    for (let i = 0; i < samples.length; i++) {
      const sample = Math.max(-1, Math.min(1, samples[i]));
      view.setInt16(44 + i*2, sample * (sample < 0 ? 32768 : 32767), true);
    }
    return wav;
  } finally { await decoder.close(); }
}

function openSIPVoiceNotifications(tenant) {
  const label = mailImageText;
  const account = state.me?.id;
  const endpoint = '/api/v1/admin/tenants/' + encodeURIComponent(tenant.id) + '/sip/notifications';
  const dialog = directoryDialog(t('sip_voice_notifications') + ' · ' + tenant.name, 'sip-notification-dialog');
  const panel = document.createElement('div');
  panel.className = 'sip-notification-panel';
  const preferences = document.createElement('form');
  preferences.className = 'sip-notification-preferences';
  const status = document.createElement('p');
  status.className = 'msg';
  status.setAttribute('role','status');
  const liveProfile = document.createElement('p');
  liveProfile.className = 'meta';
  const player = document.createElement('audio');
  player.controls = true;
  player.hidden = true;
  const nowPlaying = document.createElement('p');
  nowPlaying.className = 'meta';
  const items = document.createElement('div');
  items.className = 'sip-notification-items';
  const save = document.createElement('button');
  save.className = 'btn-primary';
  save.type = 'submit';
  save.textContent = t('save');
  let settings, objectURL, previewRequest = 0;
  let busy = false;

  function selector(text, choices) {
    const field = document.createElement('label');
    field.className = 'field';
    const select = document.createElement('select');
    select.className = 'field-input';
    select.setAttribute('aria-label',text);
    for (const [value,name] of choices) select.append(new Option(name,value));
    field.append(text,select);
    return {field,select};
  }
  const languages = [['ru','Русский'],['en','English']];
  const voices = [['female',label('Женский','Female')],['male',label('Мужской','Male')]];
  const language = selector(label('Язык уведомлений','Notification language'),languages);
  const voice = selector(label('Голос','Voice'),voices);
  preferences.append(language.field, voice.field, save);
  panel.append(preferences, liveProfile, items, nowPlaying, player);
  dialog.append(panel,status);
  const titles = {
    voicemail: label('Приветствие голосовой почты','Voicemail greeting'),
    queue_wait: label('Ожидание в очереди','Queue welcome and hold'),
    queue_timeout: label('Истекло время ожидания','Queue timeout'),
    callback_success: label('Обратный звонок принят','Callback confirmed'),
    callback_failure: label('Ошибка обратного звонка','Callback request failed'),
    ivr_welcome: label('Стандартное приветствие IVR','Default IVR greeting'),
    language_menu: label('Выбор языка во входящем IVR','Inbound IVR language selection'),
    ivr_extension: label('Подсказка для набора добавочного','Extension dialing prompt'),
    ivr_operator: label('Подсказка для связи с оператором','Operator prompt'),
    ivr_invalid: label('Добавочный недоступен','Extension unavailable'),
  };

  function guard() {
    if (!dialog.open || state.me?.id !== account) throw new Error(label('Учётная запись изменилась.','The account has changed.'));
  }
  function stopPreview() {
    previewRequest++;
    player.pause();
    player.hidden = true;
    player.removeAttribute('src');
    player.load();
    nowPlaying.textContent = '';
    if (objectURL) URL.revokeObjectURL(objectURL);
    objectURL = null;
  }
  async function preview(kind, builtin) {
    stopPreview();
    const request = previewRequest;
    setMsg(status,'');
    try {
      guard();
      const query = new URLSearchParams({voice:voice.select.value});
      if (builtin) query.set('builtin','1');
      const response = await fetch(promptPath(language.select.value,kind)+'?'+query, {
        headers:{Authorization:'Bearer '+state.tokens.access_token}, credentials:'omit',
      });
      if (!response.ok) throw new Error(label('Не удалось загрузить запись.','Could not load the recording.'));
      const data = await response.blob();
      guard();
      if (request !== previewRequest) return;
      objectURL = URL.createObjectURL(data);
      nowPlaying.textContent = titles[kind] || kind;
      player.src = objectURL;
      player.hidden = false;
      player.play().catch(() => {});
    } catch (error) {
      if (request === previewRequest && dialog.open) setMsg(status,error.message,'err');
    }
  }
  function promptPath(lang,kind) { return endpoint+'/'+encodeURIComponent(lang)+'/'+encodeURIComponent(kind); }

  function render() {
    if (!settings) return;
    const lang = language.select.value;
    const currentVoice = voices.find(([key])=>key===settings.voice)?.[1];
    const currentLang = languages.find(([key])=>key===settings.language)?.[1];
    liveProfile.textContent = label('Используется в звонках','Used in calls')+' · '+currentLang+' · '+currentVoice;
    save.disabled = language.select.value === settings.language && voice.select.value === settings.voice;
    items.replaceChildren(...settings.prompts.map(kind=>{
      const custom = settings.custom[lang]?.includes(kind);
      const item = document.createElement('section');
      item.className = 'sip-notification-item';
      const title = document.createElement('strong');
      title.textContent = titles[kind] || kind;
      const source = document.createElement('p');
      source.className = 'meta';
      source.textContent = custom ? label('Своя запись','Custom recording') : label('Стандартная запись','Built-in recording');
      const actions = document.createElement('div');
      actions.className = 'sip-notification-actions';
      const play = directoryButton(label('Прослушать','Preview'),()=>preview(kind,false));
      const file = document.createElement('input');
      file.type = 'file';
      file.accept = 'audio/*,.wav,.mp3,.ogg,.m4a,.flac';
      file.hidden = true;
      const upload = directoryButton(label('Загрузить запись','Upload recording'),()=>file.click());
      file.onchange = () => {
        const picked = file.files[0];
        if (!picked) return;
        mutate(async () => {
          const wav = await wavForSIPVoiceNotification(picked);
          guard();
          return api(promptPath(lang,kind),{method:'PUT',body:wav,headers:{'Content-Type':'audio/wav','If-Match':String(settings.revision)},_guard:guard});
        });
      };
      actions.append(play, upload, file);
      if (custom) {
        actions.append(directoryButton(label('Стандартная запись','Preview built-in'),()=>preview(kind,true)),
          directoryButton(label('Вернуть стандартную','Restore built-in'),async()=>{
            if (!await askConfirm(label('Удалить свою запись для этой фразы?', 'Remove the custom recording for this prompt?'),{danger:true})) return;
            mutate(()=>api(promptPath(lang,kind),{method:'DELETE',headers:{'If-Match':String(settings.revision)},_guard:guard}));
          }));
      }
      item.append(title,source,actions);
      return item;
    }));
  }
  async function mutate(action) {
    if (!settings || busy) return;
    busy = panel.inert = true;
    setMsg(status, '');
    try {
      guard();
      settings = await action();
      stopPreview();
      render();
      setMsg(status,t('saved'),'ok');
    } catch (error) {
      if (error.status === 409 && dialog.open) {
        try { settings = await api(endpoint,{_guard:guard}); render(); } catch (_) {}
      }
      if (dialog.open) setMsg(status,error.message,'err');
    } finally { busy = panel.inert = false; }
  }
  preferences.onsubmit = event => {
    event.preventDefault();
    mutate(()=>api(endpoint,{method:'PUT',body:JSON.stringify({revision:settings.revision,language:language.select.value,voice:voice.select.value}),_guard:guard}));
  };
  language.select.onchange = voice.select.onchange = () => { stopPreview(); render(); };
  dialog.addEventListener('close',stopPreview,{once:true});
  panel.inert = true;
  api(endpoint,{_guard:guard}).then(result=>{
    settings = result;
    language.select.value = settings.language;
    voice.select.value = settings.voice;
    render();
  }).catch(error=>{if (dialog.open) setMsg(status,error.message,'err');}).finally(()=>{panel.inert = false;});
}

function openSIPHoldMusic(tenant, domain) {
  const account = state.me?.id;
  const dialog = directoryDialog(t(domain ? 'sip_hold_music' : 'sip_queue_hold_music') + ' · ' + (domain || tenant).name, 'sip-notification-dialog');
  const panel = document.createElement('form');
  panel.className = 'sip-notification-panel';
  const status = document.createElement('p');
  status.className = 'msg';
  status.setAttribute('role','status');
  const audio = document.createElement('audio');
  audio.controls = true;
  audio.hidden = true;

  function field(text, control) {
    const label = document.createElement('label');
    label.className = 'field';
    label.append(text, control);
    return label;
  }
  const track = document.createElement('select');
  track.className = 'field-input';
  const queues = document.createElement('select');
  queues.className = 'field-input';
  const announcement = document.createElement('input');
  announcement.type = 'checkbox';
  const announcementLabel = document.createElement('label');
  announcementLabel.className = 'field-check';
  const caption = document.createElement('span');
  caption.textContent = t('sip_hold_announce');
  announcementLabel.append(announcement, caption);
  let generation = 0, previewGeneration = 0, settings, busy = false, objectURL;
  const alive = () => dialog.open && account === state.me?.id;
  const tenantSIP = '/api/v1/admin/tenants/' + encodeURIComponent(tenant.id) + '/sip';
  const endpoint = () => domain
    ? '/api/v1/admin/domains/' + encodeURIComponent(domain.id) + '/sip/hold-music'
    : tenantSIP + '/queue-music/' + encodeURIComponent(queues.value);

  function stopPreview() {
    previewGeneration++;
    audio.pause();
    audio.removeAttribute('src');
    audio.load();
    audio.hidden = true;
    if (objectURL) URL.revokeObjectURL(objectURL);
    objectURL = undefined;
  }
  function apply(next) {
    settings = next;
    const available = ['inherit', ...next.tracks, ...(next.has_custom ? ['custom'] : [])];
    track.replaceChildren(...available.map(id => new Option(
      id === 'inherit' && domain ? t('sip_hold_default') : t('sip_hold_track_' + id), id)));
    track.value = next.track;
    announcement.checked = next.announce_wait;
    panel.hidden = false;
  }
  async function load() {
    const ticket = ++generation;
    stopPreview();
    panel.hidden = true;
    setMsg(status,'');
    try {
      const result = await api(endpoint());
      if (alive() && ticket === generation) apply(result);
    } catch (error) {
      if (alive() && ticket === generation) setMsg(status,error.message,'err');
    }
  }
  async function change(work) {
    if (!settings || busy || !alive()) return;
    busy = true;
    stopPreview();
    panel.inert = true;
    queues.disabled = true;
    const ticket = generation;
    setMsg(status,'');
    try {
      const result = await work();
      if (alive() && ticket === generation) {
        apply(result);
        setMsg(status,t('saved'),'ok');
      }
    } catch (error) {
      if (alive() && ticket === generation) setMsg(status,error.message,'err');
    } finally {
      busy = false;
      panel.inert = false;
      queues.disabled = false;
    }
  }

  const preview = directoryButton(t('sip_hold_preview'), async () => {
    stopPreview();
    const ticket = previewGeneration;
    try {
      const query = new URLSearchParams({track:track.value});
      const response = await fetch(endpoint() + '/audio?' + query, {
        headers:{Authorization:'Bearer ' + state.tokens.access_token}, credentials:'omit',
      });
      if (!response.ok) throw new Error(t('sip_hold_preview_error'));
      const blob = await response.blob();
      if (!alive() || ticket !== previewGeneration) return;
      objectURL = URL.createObjectURL(blob);
      audio.src = objectURL;
      audio.hidden = false;
      audio.play().catch(() => {});
    } catch (error) {
      if (alive() && ticket === previewGeneration) setMsg(status,error.message,'err');
    }
  });
  const file = document.createElement('input');
  file.type = 'file';
  file.accept = 'audio/*,.wav,.mp3,.ogg,.m4a,.flac';
  file.hidden = true;
  const upload = directoryButton(t('sip_hold_upload'), () => file.click());
  file.onchange = () => {
    const selected = file.files[0];
    file.value = '';
    if (selected) change(async () => {
      const wav = await wavForSIPVoiceNotification(selected, 120, 1);
      if (!alive()) throw new Error(t('sip_hold_preview_error'));
      return api(endpoint() + '/audio?revision=' + settings.revision, {method:'PUT',body:wav,
        headers:{'Content-Type':'audio/wav'}});
    });
  };
  const save = document.createElement('button');
  save.type = 'submit';
  save.className = 'btn-primary';
  save.textContent = t('save');
  panel.onsubmit = event => {
    event.preventDefault();
    change(() => api(endpoint(), {method:'PUT',body:JSON.stringify({
      revision:settings.revision, track:track.value,
      ...(!domain ? {announce_wait:announcement.checked} : {}),
    })}));
  };
  const actions = document.createElement('div');
  actions.className = 'communications-actions';
  actions.append(save, preview, upload, file);
  panel.append(field(t('sip_hold_music'), track));
  if (!domain) panel.append(announcementLabel);
  panel.append(actions, audio);
  panel.hidden = true;
  if (!domain) dialog.append(field(t('sip_hold_queue'), queues));
  dialog.append(panel,status);
  dialog.addEventListener('close',stopPreview,{once:true});
  queues.onchange = () => load();
  track.onchange = stopPreview;

  if (domain) load();
  else api(tenantSIP).then(result => {
    if (!alive()) return;
    queues.replaceChildren(...(result.voice?.queues || []).map(queue => new Option(queue.extension,queue.extension)));
    queues.disabled = !queues.options.length;
    if (queues.options.length) load();
    else setMsg(status,t('sip_hold_no_queues'));
  }).catch(error => { if (alive()) setMsg(status,error.message,'err'); });
}
