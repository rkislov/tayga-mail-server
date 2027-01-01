(() => {
  const dialog = $('meeting-dialog');
  if (!dialog) return;
  const roomPanel = $('meeting-room');
  const watermarkLayer = $('meeting-watermark');
  const fullscreenButton = $('meeting-fullscreen');
  const kinds = ['audio', 'video', 'video'];
  const legacyStageSize = 6;
  const speakerWindows = 6;
  const gridWindows = 100;
  const layouts = $('meeting-layouts').querySelectorAll('button');
  const roster = $('meeting-person');
  const endpoint = videoGuestPage ? '/api/v1/vks/guest' : '/api/v1/vks/sfu';
  const guestName = $('meeting-guest-display-name');
  const pinForm = $('meeting-guest-pin-form');
  const pinInput = $('meeting-guest-pin');
  const pinSubmit = $('meeting-guest-pin-submit');
  const guestLink = videoGuestPage ? new URL(location.href) : null;
  const guestParams = guestLink && new URLSearchParams(guestLink.hash.slice(1));
  const guestInvite = guestParams?.get('guest');
  const guestPinLink = guestParams?.get('guest_pin');
  const guestHeaders = guestInvite ? {'X-Tayga-Guest-Invite': guestInvite} : {};
  const validGuestToken = value => typeof value === 'string' && /^[A-Za-z0-9_-]{43}$/.test(value);
  const controls = ['meeting-mic', 'meeting-camera', 'meeting-screen'].map($);
  let room;
  let connection;
  let lobby;
  let viewVersion = 0;

  const drawer = $('meeting-drawer');
  const more = $('meeting-more');
  const header = dialog.querySelector('.meeting-header');
  const viewport = document.querySelector('meta[name=viewport]');
  const initialViewport = viewport?.content;

  // List/preview decoration remains personal. Live rooms follow the organizer.
  const winterKey = 'tayga.meeting.winter';
  const winterButtons = document.querySelectorAll('.meeting-winter-toggle:not(#meeting-effect-visible)');
  function winterMode(value) {
    document.documentElement.dataset.meetingWinter = value;
    for (const button of winterButtons) button.setAttribute('aria-pressed', String(value === 'on'));
  }
  const today = new Date();
  const season = today.getMonth() === 11 || (today.getMonth() === 0 && today.getDate() <= 14);
  let winter;
  try { winter = localStorage.getItem(winterKey); } catch { /* Optional in private browser windows. */ }
  winterMode(winter === 'on' || winter === 'off' ? winter : season ? 'on' : 'off');
  for (const button of winterButtons) {
    button.onclick = () => {
      const value = button.getAttribute('aria-pressed') === 'true' ? 'off' : 'on';
      winterMode(value);
      try { localStorage.setItem(winterKey, value); } catch { /* Keep this tab's setting. */ }
    };
  }

  const effectField = $('meeting-effect-field');
  const effectSelect = $('meeting-effect');
  const effectStatus = $('meeting-effect-status');
  const effectVisible = $('meeting-effect-visible');
  const personalEffectKey = 'tayga.meeting.effects.hidden';
  let hideEffects = false;
  try { hideEffects = localStorage.getItem(personalEffectKey) === '1'; } catch { /* Optional. */ }

  function displayEffect(effect = 'off') {
    // All decoration is CSS on the room, never on a camera or recorded track.
    effectVisible.hidden = effect === 'off';
    effectVisible.setAttribute('aria-pressed', String(!hideEffects));
    roomPanel.dataset.effect = hideEffects ? 'off' : effect;
  }

  function renderEffect(current, report) {
    current.manageEffects = report.can_manage_effects === true && !videoGuestPage;
    const value = report.room?.effect;
    current.effect = ['winter','spring','summer','autumn'].includes(value) ? value : 'off';
    effectField.hidden = !current.manageEffects;
    if (!current.nextEffect) {
      effectSelect.value = current.effect;
      effectSelect.disabled = false;
    }
    displayEffect(current.effect);
  }

  effectVisible.onclick = () => {
    if (!connection) return;
    hideEffects = !hideEffects;
    try { localStorage.setItem(personalEffectKey, hideEffects ? '1' : '0'); } catch { /* Per tab. */ }
    displayEffect(connection.effect);
  };
  effectSelect.onchange = () => {
    if (!connection?.manageEffects || effectSelect.disabled) return;
    connection.nextEffect = effectSelect.value;
    effectSelect.disabled = true;
    effectStatus.textContent = '';
    sync(connection);
  };

  function showDrawer(open, restoreFocus = false) {
    drawer.hidden = !open;
    more.setAttribute('aria-expanded', String(open));
    if (open) $('meeting-drawer-close').focus();
    else if (restoreFocus) more.focus();
  }
  more.onclick = () => showDrawer(drawer.hidden);
  $('meeting-drawer-close').onclick = () => showDrawer(false, true);
  roomPanel.addEventListener('click', event => {
    if (!drawer.hidden && !drawer.contains(event.target) && !more.contains(event.target)) showDrawer(false);
  });
  document.addEventListener('keydown', event => {
    if (event.key === 'Escape' && dialog.open && !drawer.hidden) {
      event.preventDefault();
      showDrawer(false, true);
    }
  });

  // Keep the title, error messages and controls inside the element that is
  // promoted to the top layer by the browser's Fullscreen API.
  function liveView(active) {
    const title = $('meeting-title');
    const status = $('meeting-status');
    if (active) {
      $('meeting-heading').append(title, status);
      if (initialViewport && !initialViewport.includes('viewport-fit')) viewport.content = initialViewport + ', viewport-fit=cover';
    } else {
      showDrawer(false);
      header.prepend(title);
      header.after(status);
      if (initialViewport) viewport.content = initialViewport;
    }
    header.hidden = active;
    dialog.classList.toggle('meeting-live', active);
  }

  function notice(message, kind) {
    setMsg($('meeting-status'), message, kind);
  }

  function displayError(error) {
    const key = String(error.message || '');
    notice(/^meeting_/.test(key) ? t(key) : t('meeting_error'), 'err');
  }

  async function meetingRequest(path, opts = {}) {
    if (!videoGuestPage) return api(path, opts);
    const headers = {...guestHeaders, ...opts.headers};
    if (opts.body) headers['Content-Type'] = 'application/json';
    const response = await fetch(path, {...opts, headers, credentials:'omit', cache:'no-store'});
    const data = await response.json().catch(() => null);
    if (!response.ok) {
      const error = new Error(data?.error || 'meeting_error');
      error.status = response.status;
      throw error;
    }
    return data;
  }

  function show(view) {
    for (const id of ['guest-pin-form', 'preview', 'lobby', 'room']) $('meeting-' + id).hidden = view !== id;
    $('meeting-close').hidden = view === 'room';
    const title = $('meeting-title');
    if (room) {
      title.removeAttribute('data-i18n');
      title.textContent = room.title;
    } else {
      const key = videoGuestPage ? 'meetings_guest_title' : 'meetings_title';
      title.setAttribute('data-i18n', key);
      title.textContent = t(key);
    }
  }

  function updateFullscreenButton() {
    fullscreenButton.setAttribute('aria-pressed',
      String(document.fullscreenElement === roomPanel || dialog.classList.contains('meeting-expanded')));
  }

  function leaveFullscreen() {
    dialog.classList.remove('meeting-expanded');
    if (document.fullscreenElement === roomPanel) document.exitFullscreen().catch(() => {});
    updateFullscreenButton();
  }

  async function drawWatermark(current, source) {
    if (typeof source !== 'string' || !/^data:image\/(png|jpeg);base64,/.test(source)) return;
    const logo = new Image();
    logo.src = source;
    try { await logo.decode(); } catch { return; }
    if (connection !== current) return;
    const tile = document.createElement('canvas');
    tile.width = 480;
    tile.height = 300;
    const canvas = tile.getContext('2d');
    if (!canvas) return;
    const scale = Math.min(290 / logo.naturalWidth, 110 / logo.naturalHeight);
    const width = logo.naturalWidth * scale, height = logo.naturalHeight * scale;
    canvas.translate(tile.width / 2, tile.height / 2);
    canvas.rotate(-Math.PI / 10);
    canvas.shadowBlur = 7;
    canvas.shadowColor = '#fffd';
    canvas.drawImage(logo, -width / 2, -height / 2, width, height);
    watermarkLayer.style.backgroundImage = 'url("' + tile.toDataURL('image/png') + '")';
    watermarkLayer.hidden = false;
  }

  function inviteURL(id) {
    const link = new URL('/', location.origin);
    link.searchParams.set('app', 'vks');
    link.searchParams.set('room', id);
    return link.href;
  }

  function openDialog() {
    if (!dialog.open) dialog.showModal();
  }

  function showPreview(entry) {
    room = entry;
    if (!videoGuestPage) $('meeting-link').value = inviteURL(room.id);
    show('preview');
    notice('');
    if (videoGuestPage) {
      const key = room.direct_entry ? 'meetings_join' : 'meetings_lobby_request';
      $('meeting-join').dataset.i18n = key;
      $('meeting-join').textContent = t(key);
      $('meeting-guest-name').hidden = false;
      guestName.disabled = false;
      guestName.focus();
    }
  }

  async function verifyGuestPin(event) {
    event.preventDefault();
    if (!dialog.open || pinForm.hidden || pinInput.disabled || !/^[0-9]{6}$/.test(pinInput.value)) return;
    const version = viewVersion;
    const id = guestLink.searchParams.get('room');
    const body = JSON.stringify({link:guestPinLink, pin:pinInput.value});
    pinInput.value = '';
    pinInput.disabled = pinSubmit.disabled = true;
    notice(t('meetings_guest_pin_checking'));
    try {
      const data = await meetingRequest('/api/v1/vks/guest-pin/' + id, {method:'POST', body});
      if (version !== viewVersion || !dialog.open) return;
      if (!validGuestToken(data?.invite)) throw new Error('meeting_guest_pin_error');
      guestHeaders['X-Tayga-Guest-Invite'] = data.invite;
      preview(id);
    } catch (error) {
      if (version !== viewVersion || !dialog.open) return;
      if (error.status === 404) {
        show('expired');
        notice(t('meeting_guest_pin_expired'), 'err');
        $('meeting-close').focus();
        return;
      }
      const key = error.status === 403 ? 'meeting_guest_pin_invalid' :
        error.status === 429 ? 'meeting_guest_pin_limit' : 'meeting_guest_pin_error';
      notice(t(key), 'err');
      pinInput.disabled = pinSubmit.disabled = false;
      pinInput.focus();
    }
  }

  async function preview(id, {direct = false} = {}) {
    stopLobby();
    stopConnection();
    const version = ++viewVersion;
    openDialog();
    room = null;
    show('loading');
    notice(t('meetings_loading'));
    try {
      if (videoGuestPage) {
        if (!/^tms-[a-f0-9]{32}$/.test(id) || id !== guestLink.searchParams.get('room') ||
            !validGuestToken(guestPinLink ?? guestInvite) || (guestPinLink && guestInvite !== null)) {
          throw new Error('meeting_not_found');
        }
        if (guestPinLink && !guestHeaders['X-Tayga-Guest-Invite']) {
          show('guest-pin-form');
          notice('');
          pinInput.disabled = pinSubmit.disabled = false;
          pinInput.focus();
          return;
        }
      }
      const entry = await meetingRequest(endpoint + '/' + encodeURIComponent(id));
      if (version !== viewVersion || !dialog.open) return;
      if (!direct || videoGuestPage) {
        showPreview(entry);
        return;
      }
      room = entry;
      show('loading');
      if (!checkWebRTC()) {
        showPreview(entry);
        notice(t('meetings_secure'), 'err');
        return;
      }
      await join();
    } catch (error) {
      if (version === viewVersion && dialog.open) displayError(error);
    }
  }

  function leaveRemote(path, guestSessionHeaders) {
    const token = state.tokens?.access_token;
    if (path && (videoGuestPage || token)) {
      const headers = videoGuestPage ? {...guestHeaders, ...guestSessionHeaders} : {Authorization:'Bearer ' + token};
      fetch(path, {method:'DELETE', keepalive:true, headers, credentials:'omit'}).catch(() => {});
    }
  }

  function stopLobby(withdraw = true) {
    if (!lobby) return;
    const pending = lobby;
    lobby = null;
    clearTimeout(pending.timer);
    closePlayback(pending.playback);
    if (withdraw) leaveRemote(pending.path, pending.headers);
  }

  async function pollLobby(pending, opts) {
    try {
      const report = await meetingRequest(pending.path, {...opts, headers:pending.headers});
      if (lobby !== pending) {
        if (opts?.method === 'POST') leaveRemote(pending.path, pending.headers);
        return;
      }
      switch (report.status) {
        case 'waiting':
          if ($('meeting-lobby').hidden) {
            show('lobby');
            notice('');
            $('meeting-lobby-cancel').focus();
          }
          pending.lastReport = Date.now();
          pending.timer = setTimeout(() => pollLobby(pending), 2000);
          return;
        case 'admitted': {
          const playback = pending.playback;
          pending.playback = null;
          stopLobby(false);
          show('loading');
          join(pending.headers, playback);
          return;
        }
        case 'declined':
          stopLobby(false);
          show('declined');
          notice(t('meeting_guest_declined'), 'err');
          $('meeting-close').focus();
          return;
        default:
          throw new Error('meeting_error');
      }
    } catch (error) {
      if (lobby !== pending) return;
      if (!opts && (!error.status || error.status >= 500) && Date.now() - pending.lastReport < 16000) {
        pending.timer = setTimeout(() => pollLobby(pending), 2000);
        return;
      }
      stopLobby();
      showPreview(room);
      displayError(error);
    }
  }

  function requestGuestAdmission() {
    if (!room || connection || lobby || !checkWebRTC()) return;
    const path = endpoint + '/' + room.id + '/waiting';
    const headers = {'X-Tayga-Guest-Session':bufToB64url(crypto.getRandomValues(new Uint8Array(32)))};
    const pending = lobby = {path, headers, lastReport:Date.now(), playback:preparePlayback()};
    show(room.direct_entry ? 'loading' : 'lobby');
    notice(room.direct_entry ? t('meetings_connecting') : '');
    if (!room.direct_entry) $('meeting-lobby-cancel').focus();
    pollLobby(pending, {method:'POST', body:JSON.stringify({name:guestName.value.trim()})});
  }

  function renderHostLobby(current, guests) {
    if (!current.canModerateGuests) return;
    const key = guests.map(guest => guest.id).join(',');
    if (key === current.lobbyKey) return;
    current.lobbyKey = key;
    $('meeting-host-lobby').hidden = !guests.length;
    $('meeting-host-lobby-count').textContent = guests.length;
    const rows = guests.map(guest => {
      const row = document.createElement('li');
      const name = document.createElement('strong');
      name.textContent = guest.name;
      const actions = document.createElement('span');
      for (const [decision, label, style] of [
        ['admitted', 'meetings_lobby_admit', 'btn-primary'],
        ['declined', 'meetings_lobby_decline', 'btn-secondary'],
      ]) {
        const button = document.createElement('button');
        button.type = 'button';
        button.className = style + ' btn-sm';
        button.setAttribute('data-i18n', label);
        button.textContent = t(label);
        button.onclick = async () => {
          const buttons = [...actions.children];
          buttons.forEach(control => { control.disabled = true; });
          try {
            await meetingRequest(endpoint + '/' + current.room.id + '/waiting/' + guest.id, {
              method:'POST', body:JSON.stringify({decision}), signal:current.controller.signal,
            });
            if (connection === current) sync(current);
          } catch (error) {
            if (connection !== current) return;
            buttons.forEach(control => { control.disabled = false; });
            displayError(error);
            sync(current);
          }
        };
        actions.append(button);
      }
      row.append(name, actions);
      return row;
    });
    $('meeting-host-lobby-list').replaceChildren(...rows);
  }

  function stopConnection(withdraw = true) {
    const current = connection;
    if (!current) return;
    connection = null;
    leaveFullscreen();
    liveView(false);
    displayEffect();
    effectField.hidden = true;
    effectStatus.textContent = '';
    effectSelect.value = 'off';
    effectSelect.disabled = false;
    watermarkLayer.hidden = true;
    watermarkLayer.style.removeProperty('background-image');
    clearInterval(current.timer);
    clearTimeout(current.disconnectTimer);
    clearTimeout(current.recoveryTimer);
    current.clearCaptions?.();
    current.controller.abort();
    current.tracks.forEach(track => track?.stop());
    current.pc?.close();
    for (const slot of current.seats.keys()) discardSeat(current, slot);
    detachMix(current);
    closePlayback(current.playback);
    clearInterval(current.clock);
    $('meeting-elapsed').hidden = true;
    clearChannels(current);
    $('meeting-active').hidden = true;
    $('meeting-active').textContent = '';
    $('meeting-shares').hidden = true;
    $('meeting-audio').hidden = true;
    $('meeting-role').hidden = true;
    $('meeting-pages').hidden = true;
    roster.replaceChildren();
    pin.replaceChildren();
    $('meeting-map').replaceChildren();
    $('meeting-templates').replaceChildren();
    $('meeting-tiles').replaceChildren();
    clearRecorder(current);
    current.closeDialer?.();
    archives.get(current.archive)?.close();
    $('meeting-host-lobby').hidden = true;
    $('meeting-host-lobby-list').replaceChildren();
    if (withdraw) leaveRemote(current.path, current.headers);
  }

  function gather(pc, signal) {
    return new Promise((resolve, reject) => {
      const done = error => {
        clearTimeout(timeout);
        pc.removeEventListener('icegatheringstatechange', change);
        signal.removeEventListener('abort', abort);
        if (error) reject(error); else resolve();
      };
      const change = () => { if (pc.iceGatheringState === 'complete') done(); };
      const abort = () => done(new Error('meeting_connect_failed'));
      const timeout = setTimeout(() => {
        if (pc.localDescription?.sdp.includes('a=candidate:')) done();
        else abort();
      },10000);
      pc.addEventListener('icegatheringstatechange', change);
      signal.addEventListener('abort', abort, {once:true});
      if (signal.aborted) abort(); else change();
    });
  }

  function selectCodec(transceiver, kind) {
    const mime = kind === 'audio' ? 'audio/opus' : 'video/vp8';
    const codecs = RTCRtpReceiver.getCapabilities?.(kind)?.codecs.filter(codec => codec.mimeType.toLowerCase() === mime);
    if (codecs?.length && transceiver.setCodecPreferences) transceiver.setCodecPreferences(codecs);
  }

  function mediaElement(tag) {
    const media = document.createElement(tag);
    media.autoplay = tag === 'video';
    if (tag === 'video') {
      media.playsInline = true;
      media.muted = true;
    }
    return media;
  }

  function seatFor(current, slot) {
    if (current.seats.has(slot)) return current.seats.get(slot);
    const tile = document.createElement('figure');
    tile.className = 'meeting-tile';
    tile.dataset.slot = slot;
    tile.style.order = slot === current.slot ? -1 : slot;
    if (slot === current.slot) tile.classList.add('is-local');
    const avatar = document.createElement('span');
    avatar.className = 'meeting-avatar';
    avatar.setAttribute('aria-hidden', 'true');
    const name = document.createElement('figcaption');
    const audio = !current.large && slot !== current.slot ? mediaElement('audio') : null;
    const camera = mediaElement('video');
    tile.append(avatar, camera, name);
    tile.hidden = true;
    $('meeting-tiles').append(tile);
    if (audio) {
      audio.hidden = true;
      $('meeting-room').append(audio);
    }
    const seat = {tile, avatar, name, elements:[audio, camera]};
    current.seats.set(slot, seat);
    return seat;
  }

  function mediaFor(seat, medium) {
    if (medium === 2 && !seat.presentation) {
      seat.presentation = document.createElement('figure');
      seat.presentation.className = 'meeting-presentation';
      seat.presentation.dataset.slot = seat.tile.dataset.slot;
      seat.presentation.hidden = true;
      seat.elements[2] = mediaElement('video');
      seat.sharer = document.createElement('figcaption');
      seat.presentation.append(seat.elements[2], seat.sharer);
      $('meeting-shares').append(seat.presentation);
    }
    return seat.elements[medium];
  }

  function detachMix(current) {
    if (current.mix) {
      detachPlayback(current.mix, current);
      current.mix.srcObject = null;
      current.mix.remove();
      current.mix = null;
    }
  }

  // Capture the entry gesture before the lobby / SDP round trips. Prefer the
  // browser's native peer audio, keeping one playback-only context as fallback.
  function preparePlayback() {
    const Context = window.AudioContext || window.webkitAudioContext;
    let context;
    try {
      if (Context) {
        context = new Context();
        context.resume().catch(() => {});
      }
    } catch { /* HTML media can still play on its own. */ }
    const playback = {context, blocked:new Set(), sources:new Map()};
    if (context) context.onstatechange = () => {
      if (connection?.playback === playback) updatePlayback(connection);
    };
    return playback;
  }

  function closePlayback(playback) {
    if (!playback) return;
    const {context, sources, blocked} = playback;
    for (const node of sources.values()) node.disconnect();
    sources.clear();
    blocked.clear();
    if (context) {
      context.onstatechange = null;
      context.close().catch(() => {});
    }
  }

  function updatePlayback(current) {
    if (current !== connection) return;
    const {context, blocked, sources} = current.playback;
    if (context?.state === 'running') {
      for (const audio of blocked) {
        try {
          const source = context.createMediaStreamSource(audio.srcObject);
          source.connect(context.destination);
          sources.set(audio, source);
          blocked.delete(audio);
        } catch { /* Keep the native retry available. */ }
      }
    }
    $('meeting-audio').hidden = !blocked.size && (!sources.size || context.state === 'running');
  }

  function detachPlayback(audio, current) {
    if (!audio) return;
    const {sources, blocked} = current.playback;
    sources.get(audio)?.disconnect();
    sources.delete(audio);
    blocked.delete(audio);
    updatePlayback(current);
  }

  async function playRemoteAudio(audio, current) {
    const stream = audio.srcObject;
    try {
      await audio.play();
    } catch (error) {
      if (error.name !== 'NotAllowedError' || current !== connection || audio.srcObject !== stream) return;
      current.playback.blocked.add(audio);
      updatePlayback(current);
    }
  }

  function discardSeat(current, slot) {
    const seat = current.seats.get(slot);
    if (!seat) return;
    current.seats.delete(slot);
    detachPlayback(seat.elements[0], current);
    for (const element of seat.elements) if (element) element.srcObject = null;
    seat.elements[0]?.remove();
    seat.tile.remove();
    seat.presentation?.remove();
  }

  function showTrack(current, slot, medium, track) {
    const seat = seatFor(current, slot);
    const element = mediaFor(seat, medium);
    if (element.srcObject?.getTracks()[0] === track) return;
    if (medium === 0) detachPlayback(element, current);
    element.srcObject = new MediaStream([track]);
    if (medium === 0) {
      playRemoteAudio(element, current);
      return;
    }
    if (!current.large) return;
    // A receiver can be reused for a different participant. Never expose a
    // previously decoded frame while waiting for the new source's keyframe.
    const since = performance.now();
    element.hidden = element.waitingForFrame = true;
    const reveal = (_, frame) => {
      if (connection !== current || current.seats.get(slot) !== seat ||
          element.srcObject?.getTracks()[0] !== track) return;
      if (frame?.receiveTime < since) {
        element.requestVideoFrameCallback(reveal);
        return;
      }
      element.waitingForFrame = false;
      if (medium === 2) paint(current);
      else element.hidden = !current.participants.some(person => person.slot === slot && person.camera);
    };
    if (element.requestVideoFrameCallback) element.requestVideoFrameCallback(reveal);
    else element.addEventListener('loadeddata', reveal, {once:true});
    element.play().catch(() => {});
  }

  // Geometry uses one-based CSS grid coordinates. Each template specifies its
  // larger rectangles; the remaining unit cells are independent video tiles.
  const patterns = [
    [3,2], [3,3], [4,3], [4,4], [5,4], [5,5], [6,6], [8,8],
    [4,4,[1,1,3,3]], [4,4,[2,1,3,3]], [4,4,[1,2,3,3]], [4,4,[2,2,3,3]],
    [5,3,[1,1,5,2]], [5,3,[1,2,5,2]], [4,5,[1,1,3,5]], [4,5,[2,1,3,5]],
    [5,5,[2,2,3,3]], [6,4,[1,1,3,3],[4,1,3,3]],
    [6,3,[1,1,2,2],[3,1,2,2],[5,1,2,2]], [5,4,[1,1,3,3],[4,1,2,2],[4,3,2,2]],
  ];
  const layoutKey = 'tayga.meeting.layout.v1';
  const geometryFields = ['x','y','w','h'].map(id => $('meeting-' + id));
  const pin = $('meeting-pin');
  const reserve = $('meeting-reserve');
  const boardNotice = $('meeting-layout-notice');
  const builder = $('meeting-builder');

  function overlaps([x,y,w,h], [a,b,c,d]) {
    return x < a + c && a < x + w && y < b + d && b < y + h;
  }

  function buildBoard(pattern, cells, exclude, center) {
    if (!Number.isInteger(pattern) || !patterns[pattern] || !Array.isArray(cells)) return null;
    const [columns, rows] = patterns[pattern];
    if (cells.length > columns * rows) return null;
    const filled = [];
    for (const cell of cells) {
      if (!Array.isArray(cell) || cell.length !== 5 || !cell.every(Number.isInteger)) return null;
      const [x,y,w,h,empty] = cell;
      if (Math.min(x,y,w,h) < 1 || x + w > columns + 1 || y + h > rows + 1 ||
          (empty !== 0 && empty !== 1) || filled.some(other => overlaps(cell, other))) return null;
      filled.push(cell);
    }
    for (let y = 1; y <= rows; y++) {
      for (let x = 1; x <= columns; x++) {
        const unit = [x,y,1,1,0];
        if (!filled.some(cell => overlaps(unit, cell))) filled.push(unit);
      }
    }
    const available = filled.filter(cell => !cell[4]);
    if (available.length < 4) return null;
    return {pattern, columns, rows, cells:filled, available, exclude:exclude === true, center:center === true};
  }

  function template(index) {
    return buildBoard(index, patterns[index].slice(2).map(rect => [...rect,0]), true, true);
  }

  function storedBoard() {
    try {
      const data = JSON.parse(localStorage.getItem(layoutKey));
      return data && buildBoard(data.pattern, data.cells, data.exclude, data.center);
    } catch { return null; }
  }

  function place(element, cell) {
    element.style.gridArea = cell ? cell[1] + ' / ' + cell[0] + ' / span ' + cell[3] + ' / span ' + cell[2] : '';
  }

  function sizeGrid(element, board) {
    element.style.gridTemplateColumns = board ? 'repeat(' + board.columns + ', minmax(0,1fr))' : '';
    element.style.gridTemplateRows = board ? 'repeat(' + board.rows + ', minmax(0,1fr))' : '';
  }

  function drawMap(current) {
    const {board, cell} = current;
    const map = $('meeting-map');
    sizeGrid(map, board);
    map.replaceChildren(...board.cells.map((rect, index) => {
      const item = document.createElement('button');
      item.type = 'button';
      item.textContent = rect[4] ? '—' : (current.pin?.cell === rect ? '◆ ' : '') + (index + 1);
      item.setAttribute('aria-pressed', String(cell === rect));
      item.onclick = () => {
        current.cell = rect;
        drawMap(current);
        map.children[index].focus();
      };
      place(item, rect);
      return item;
    }));
    geometryFields.forEach((field, index) => {
      field.value = cell[index];
      field.max = index % 2 ? board.rows : board.columns;
    });
    reserve.checked = pin.disabled = !!cell[4];
    pin.value = current.pin?.cell === cell ? current.pin.id : '';
    $('meeting-exclude').checked = board.exclude;
    $('meeting-center').checked = board.center;
    boardNotice.textContent = '';
    Array.from($('meeting-templates').children).forEach((item, index) => {
      item.setAttribute('aria-pressed', String(index === board.pattern));
    });
  }

  function startBuilder(current) {
    builder.open = false;
    current.board = storedBoard();
    if (current.board) current.layout = 'custom';
    else current.board = template(16);
    current.cell = current.board.cells[0];
    const labels = t('meetings_patterns').split('|');
    $('meeting-templates').replaceChildren(...patterns.map((_, index) => {
      const board = template(index);
      const button = document.createElement('button');
      button.type = 'button';
      const preview = document.createElement('span');
      preview.setAttribute('aria-hidden','true');
      sizeGrid(preview, board);
      for (const cell of board.cells) {
        const tile = document.createElement('i');
        place(tile, cell);
        preview.append(tile);
      }
      button.append(preview, labels[index - 8] || board.columns + ' × ' + board.rows);
      button.onclick = () => {
        current.pin = null;
        current.board = template(index);
        current.cell = current.board.cells[0];
        drawMap(current);
        changePage(0, '', 'custom');
      };
      return button;
    }));
    drawMap(current);
  }

  reserve.onchange = () => { pin.disabled = reserve.checked; };
  $('meeting-layout-apply').onclick = () => {
    const current = connection;
    if (!current) return;
    const {board, cell} = current;
    const next = [...geometryFields.map(field => field.valueAsNumber), Number(reserve.checked)];
    // Merge overlapped tiles and fill vacated space. Never silently consume
    // someone else's pin or a reserved area while editing this tile.
    const conflicts = rect => rect !== cell && overlaps(next, rect);
    const protectedCell = board.cells.some(rect => conflicts(rect) && (rect[4] || current.pin?.cell === rect));
    const cells = board.cells.filter(rect => !conflicts(rect)).map(rect => rect === cell ? next : rect);
    const revised = buildBoard(board.pattern, cells, $('meeting-exclude').checked, $('meeting-center').checked);
    if (!revised || protectedCell) {
      boardNotice.textContent = t('meetings_layout_invalid');
      return;
    }
    current.board = revised;
    current.cell = next;
    if (current.pin?.cell === cell) current.pin = null;
    if (!next[4] && pin.value && current.remote.some(p => p.id === pin.value)) {
      current.pin = {id:pin.value, cell:next};
    }
    drawMap(current);
    changePage(0, '', 'custom');
    try {
      // Only numeric geometry, reserved places and two display switches.
      const {pattern, cells, center, exclude} = revised;
      localStorage.setItem(layoutKey, JSON.stringify({pattern, cells, center, exclude}));
      boardNotice.textContent = t('meetings_layout_saved');
    } catch { boardNotice.textContent = t('meetings_layout_local'); }
  };

  $('meeting-layout-reset').onclick = () => {
    const current = connection;
    if (!current) return;
    try { localStorage.removeItem(layoutKey); } catch { /* Restricted browsing. */ }
    current.board = template(16);
    current.pin = null;
    current.cell = current.board.cells[0];
    drawMap(current);
    changePage(0, '', 'speaker');
  };

  function positions(current) {
    const board = current.layout === 'custom' ? current.board : null;
    const tiles = $('meeting-tiles');
    if (current.drawn !== board) {
      current.drawn = board;
      sizeGrid(tiles, board);
      tiles.querySelectorAll('.meeting-reserved').forEach(tile => tile.remove());
      for (const cell of board?.cells || []) {
        if (!cell[4]) continue;
        const tile = document.createElement('span');
        tile.className = 'meeting-reserved';
        tile.textContent = t('meetings_reserved');
        place(tile, cell);
        tiles.append(tile);
      }
    }
    if (!board) return null;
    const available = board.available.slice();
    const people = pagePeople(current);
    const mine = current.participants.find(p => p.slot === current.slot);
    if (!board.exclude && mine) people.push(mine);
    const result = new Map();
    if (current.pin && people.some(p => p.id === current.pin.id)) {
      result.set(current.pin.id, current.pin.cell);
      available.splice(available.indexOf(current.pin.cell), 1);
    }
    if (board.center && current.active && !result.has(current.active.id) && people.some(p => p.id === current.active.id)) {
      const distance = ([x,y,w,h]) => Math.hypot((2*x+w-2)/board.columns-1, (2*y+h-2)/board.rows-1);
      const center = available.reduce((a,b) => distance(a) <= distance(b) ? a : b);
      result.set(current.active.id, center);
      available.splice(available.indexOf(center), 1);
    }
    for (const person of people) if (!result.has(person.id)) result.set(person.id, available.shift());
    return result;
  }

  // Screens, pinned people and the current speaker occupy the same positions
  // across pages. Paginate only the remaining people to avoid skipped seats.
  function pageModel(current) {
    const fixed = [];
    const custom = current.layout === 'custom';
    const limit = custom ? current.board.available.length - Number(!current.board.exclude && current.slot >= 0)
      : current.layout === 'speaker' ? speakerWindows : Number(current.layout);
    if (current.layout === 'speaker' || custom) {
      const screen = current.remote.find(p => p.screen && p.id === current.selected) ||
        current.remote.find(p => p.screen);
      const speaker = current.remote.find(p => p.id === current.active?.id);
      if (screen) fixed.push(screen);
      const pinned = custom && current.remote.find(p => p.id === current.pin?.id);
      if (pinned && pinned !== screen) fixed.push(pinned);
      if (speaker && (!custom || current.board.center) && !fixed.includes(speaker) &&
          (fixed.length < limit - 1 || current.remote.length <= limit)) fixed.push(speaker);
    }
    const size = Math.max(1, limit - fixed.length);
    const pool = fixed.length ? current.remote.filter(p => !fixed.includes(p)) : current.remote;
    return {fixed, size, pool};
  }

  function pagePeople(current) {
    const {fixed, size, pool} = pageModel(current);
    const people = pool.slice(current.page * size, (current.page + 1) * size);
    if (current.layout !== 'speaker') {
      // Only receiver 0 carries a screen. Reorder subscriptions, not grid tiles.
      const share = people.find(p => p.screen && p.id === current.selected) || people.find(p => p.screen);
      if (share) people.unshift(...people.splice(people.indexOf(share), 1));
    }
    return fixed.concat(people);
  }

  function samePerson(a, b) {
    return a && b && a.id === b.id && a.slot === b.slot;
  }

  // Unbind before asking the SFU to switch streams. An in-flight answer
  // may refer to a page the user has left, or a slot may have changed owner.
  function unbindChanged(current, people) {
    current.bound.forEach((previous, index) => {
      if (previous && !samePerson(previous, people[index])) {
        discardSeat(current, previous.slot);
        current.bound[index] = null;
      }
    });
    current.participants = current.participants.filter(person =>
      person.slot === current.slot || current.bound.some(bound => samePerson(bound, person)));
  }

  function showPage(current) {
    const {size, pool} = pageModel(current);
    const count = pool.length;
    const selected = pool.findIndex(person => person.id === current.selected);
    current.page = selected >= 0 ? Math.floor(selected / size)
      : Math.min(current.page, Math.max(0, Math.ceil(count / size) - 1));
    const start = current.page * size;
    $('meeting-pages').hidden = !current.remote.length || (!current.large && current.layout !== 'custom');
    $('meeting-layouts').hidden = !current.large;
    layouts.forEach(button => button.setAttribute('aria-pressed', String(current.layout === button.dataset.layout)));
    $('meeting-prev').disabled = start === 0;
    $('meeting-next').disabled = start + size >= count;
    $('meeting-range').textContent = count ? (start + 1) + '–' + Math.min(start + size, count) + ' ' + t('meetings_of') + ' ' + count : '';
    $('meeting-show-screen').hidden = !current.remote.some(person => person.screen);
    roster.value = current.selected;
  }

  function changePage(page, selected = '', layout = connection.layout) {
    const current = connection;
    if (!current || page < 0) return;
    current.page = page;
    current.selected = selected;
    current.layout = layout;
    showPage(current);
    if (current.large) unbindChanged(current, pagePeople(current));
    paint(current);
    sync(current);
  }

  layouts.forEach(button => {
    button.onclick = () => changePage(0, connection.selected, button.dataset.layout);
  });
  $('meeting-prev').onclick = () => changePage(connection.page - 1);
  $('meeting-next').onclick = () => changePage(connection.page + 1);
  roster.onchange = () => changePage(connection.page, roster.value);
  $('meeting-show-screen').onclick = () => {
    const shares = connection.remote.filter(person => person.screen);
    if (!shares.length) return;
    const next = (shares.findIndex(person => person.id === connection.selected) + 1) % shares.length;
    changePage(connection.page, shares[next].id);
  };

  function updateRoster(current, people) {
    const slots = new Set([current.slot]);
    current.remote = people.filter(person => {
      if (!Number.isInteger(person.slot) || person.slot < 0 || person.slot >= current.stageSize ||
          slots.has(person.slot) || !person.id) return false;
      slots.add(person.slot);
      return true;
    }).sort((a, b) => a.slot - b.slot);
    const key = JSON.stringify(current.remote.map(person => [person.id, person.name, !!person.screen]));
    if (current.rosterKey !== key) {
      current.rosterKey = key;
      const options = current.remote.map(person =>
        new Option((person.screen ? '▣ ' : '') + (person.name || '—'), person.id));
      roster.replaceChildren(new Option(t('meetings_person'), ''), ...options);
      if (current.pin && !current.remote.some(person => person.id === current.pin.id)) {
        current.pin = null;
        drawMap(current);
      }
      const choice = pin.value || (current.pin?.cell === current.cell ? current.pin.id : '');
      pin.replaceChildren(new Option(t('meetings_unpinned'), ''), ...current.remote.map(person =>
        new Option((person.name || '—') + ' · ' + (person.slot + 1), person.id)));
      pin.value = current.remote.some(p => p.id === choice) ? choice : '';
      if (!current.remote.some(person => person.id === current.selected)) current.selected = '';
    }
    showPage(current);
  }

  function updatePage(current, people, requested) {
    const desired = pagePeople(current);
    unbindChanged(current, desired);
    current.bound = desired.map((person, index) => {
      if (!samePerson(person, requested[index])) return null;
      current.receivers[index].forEach((track, medium) => showTrack(current, person.slot, medium, track));
      return person;
    });
    const mine = people.find(person => person.slot === current.slot);
    current.participants = [mine, ...current.bound].filter(Boolean);
    return requested.length !== desired.length || current.bound.includes(null);
  }

  function paint(current) {
    if (connection !== current) return;
    const flags = current.tracks.map(Boolean);
    const activeSeats = new Set();
    const placement = positions(current);
    const speaker = current.large && current.layout === 'speaker';
    const focus = current.active || current.participants.find(p => p.id === current.selected) ||
      current.participants.find(p => p.slot !== current.slot) || current.participants[0];
    const tiles = $('meeting-tiles');
    tiles.dataset.layout = current.large || placement ? current.layout : 'small';
    // Empty and stale slots stay mounted for WebRTC. Size the grid by the
    // currently displayed people, without moving or recreating their videos.
    const count = current.participants.length;
    tiles.dataset.count = String(count);
    tiles.style.setProperty('--thumb-cols', Math.max(1,count-1));
    tiles.style.setProperty('--grid-cols', count <= 2 ? Math.max(1,count) : count === 3 ? 3 : Math.ceil(Math.sqrt(count)));
    const lastRow = count === 3 && (current.participants.find(p => p.slot === current.slot) || current.participants[2]);
    $('meeting-active').hidden = !current.active;
    $('meeting-active').textContent = current.active
      ? t('meetings_speaking') + ' · ' + (current.active.name || '—') : '';
    let sharing = false;
    for (const person of current.participants) {
      const seat = seatFor(current, person.slot);
      const mine = person.slot === current.slot;
      const name = person.name || '—';
      const showCamera = mine ? flags[1] : person.camera;
      const showScreen = mine ? flags[2] : person.screen;
      const showMic = mine ? flags[0] : person.mic;
      activeSeats.add(person.slot);
      const speaking = !!current.active && current.active.id === person.id;
      const centered = speaker && focus?.id === person.id;
      // The grid has exactly N equal spaces. Show local preview when it fits.
      seat.tile.hidden = placement ? !placement.has(person.id) :
        mine && current.large && !speaker && current.remote.length >= Number(current.layout);
      place(seat.tile, placement?.get(person.id));
      seat.tile.classList.toggle('is-pinned', !!placement && person.id === current.pin?.id);
      seat.tile.classList.toggle('last-row', person === lastRow);
      seat.tile.classList.toggle('is-speaking', speaking);
      seat.tile.classList.toggle('is-featured', centered);
      seat.tile.classList.toggle('is-selected', !!current.selected && person.id === current.selected);
      seat.avatar.textContent = name.split(/\s+/).slice(0, 2).map(word => Array.from(word)[0] || '').join('').toUpperCase();
      seat.name.textContent = (centered && speaking ? t('meetings_speaking') + ' · ' : '') +
        name + (person.guest ? ' · ' + t('meetings_guest_badge') : '') +
        (mine ? ' · ' + t('meetings_you') : '') + (showMic ? '' : ' · 🔇') +
        (centered && !showCamera ? ' · ' + t('meetings_video_off') : '') +
        (centered && showScreen ? ' · ' + t('meetings_sharing') : '');
      seat.tile.title = seat.name.textContent;
      seat.elements[1].hidden = !showCamera || !seat.elements[1].srcObject || !!seat.elements[1].waitingForFrame;
      if (seat.presentation) {
        seat.sharer.textContent = name;
        seat.presentation.hidden = !showScreen || !seat.elements[2].srcObject || !!seat.elements[2].waitingForFrame;
        sharing = sharing || !seat.presentation.hidden;
      }
    }
    for (const [slot, seat] of current.seats) {
      if (activeSeats.has(slot)) continue;
      seat.tile.hidden = true;
      seat.tile.classList.remove('is-speaking', 'is-featured');
      if (seat.presentation) seat.presentation.hidden = true;
    }
    $('meeting-shares').hidden = !sharing;
    controls.forEach((button, index) => {
      button.setAttribute('aria-pressed', flags[index] ? 'true' : 'false');
    });
  }

  const channels = $('meeting-channels');
  const channelForm = $('meeting-channel-form');
  const channelTarget = $('meeting-channel-target');
  const channelApply = $('meeting-channel-apply');
  const channelNotice = $('meeting-channel-notice');
  const channelBoxes = {};
  for (const direction of ['send', 'listen']) {
    channelBoxes[direction] = Array.from({length:10}, (_, index) => {
      const label = document.createElement('label');
      const box = document.createElement('input');
      box.type = 'checkbox';
      box.onchange = () => {
        if (connection) connection.channelsEdited = true;
        channelNotice.textContent = '';
      };
      label.append(String(index + 1), box);
      $('meeting-channel-' + direction).append(label);
      return box;
    });
  }

  function clearChannels(current) {
    channels.open = false;
    channels.hidden = true;
    channelForm.disabled = true;
    channelApply.disabled = true;
    channelTarget.replaceChildren();
    channelNotice.textContent = '';
    current.channelPeople = current.channelKey = current.assignment = null;
    current.channelsEdited = false;
  }

  function loadChannels(current) {
    const target = channelTarget.value;
    const person = current.channelPeople?.find(person => person.id === target);
    const valid = target === '*' || !!person;
    channelApply.disabled = !valid;
    for (const [direction, boxes] of Object.entries(channelBoxes)) {
      const mask = person?.audio_channels?.[direction] ?? 1;
      boxes.forEach((box, index) => {
        box.disabled = !valid;
        box.checked = valid && !!(mask & (1 << index));
      });
    }
  }

  function renderChannels(current, report) {
    if (!report.can_manage_audio || current.webinar || videoGuestPage) {
      if (!channels.hidden) clearChannels(current);
      return;
    }
    channels.hidden = false;
    channelForm.disabled = !!current.assignment;
    current.channelPeople = report.participants;
    const key = JSON.stringify(report.participants.map(person => [person.id, person.name]));
    if (current.channelKey !== key) {
      current.channelKey = key;
      const previous = channelTarget.value;
      channelTarget.replaceChildren(new Option(t('meetings_channel_target'), ''),
        new Option(t('meetings_channel_all'), '*'), ...report.participants.map(person =>
          new Option((person.name || '—') + ' · ' + (person.slot + 1), person.id)));
      if (previous === '*' || report.participants.some(person => person.id === previous)) channelTarget.value = previous;
      else current.channelsEdited = false;
    }
    if (!current.channelsEdited) loadChannels(current);
  }

  channelTarget.onchange = () => {
    if (!connection) return;
    channelNotice.textContent = '';
    connection.channelsEdited = false;
    loadChannels(connection);
  };

  channelApply.onclick = () => {
    const current = connection;
    const target = channelTarget.value;
    if (!current || channels.hidden || channelForm.disabled ||
        (target !== '*' && !current.channelPeople?.some(person => person.id === target))) return;
    const assignment = {target};
    for (const [direction, boxes] of Object.entries(channelBoxes)) {
      assignment[direction] = boxes.reduce((mask, box, index) => mask | (Number(box.checked) << index), 0);
    }
    current.assignment = assignment;
    channelForm.disabled = true;
    channelNotice.textContent = '';
    sync(current);
  };

  const recordID = /^(?!0{8}-(?:0{4}-){3}0{12}$)[a-f\d]{8}-(?:[a-f\d]{4}-){3}[a-f\d]{12}$/;
  const transfers = new Map();
  const archives = new WeakMap();

  function archiveElement(tag, className = '', caption = '') {
    const element = document.createElement(tag);
    element.className = className;
    element.textContent = caption;
    if (tag === 'button') element.type = 'button';
    return element;
  }

  function archiveGuard(owner, signal) {
    if (signal.aborted || videoGuestPage || !owner || state.me?.id !== owner || !state.tokens?.access_token) {
      throw new DOMException('Session ended', 'AbortError');
    }
  }

  function transferProgress(job) {
    const rows = [];
    let updated = 0;
    for (const id of ['vks-transfers', 'meeting-transfers']) {
      const area = $(id);
      if (!area) continue;
      const row = archiveElement('div', 'meeting-transfer');
      const name = archiveElement('span', '', job.name);
      const progress = archiveElement('progress');
      progress.max = job.size;
      progress.value = 0;
      progress.setAttribute('aria-label', job.name);
      const cancel = archiveElement('button', 'btn-secondary btn-sm', t('meetings_cancel'));
      cancel.onclick = () => job.controller.abort();
      row.append(name, progress, cancel);
      area.append(row);
      area.hidden = false;
      rows.push({area, row, progress});
    }
    return {
      update(written) {
        const now = performance.now();
        if (written === job.size || now - updated >= 100) {
          updated = now;
          rows.forEach(({progress}) => { progress.value = written; });
        }
      },
      remove() {
        for (const {area, row} of rows) {
          row.remove();
          area.hidden = !area.childElementCount;
        }
      },
    };
  }

  // Await each disk write. Discard the temporary file if any range is
  // missing, truncated or supplied out of order.
  async function streamRecording(job) {
    const {path, size, owner, controller:{signal}} = job;
    const guard = () => archiveGuard(owner, signal);
    const handle = await window.showSaveFilePicker({suggestedName:job.name});
    guard();
    const writer = await handle.createWritable();
    try {
      let offset = 0;
      while (offset < size) {
        const end = Math.min(size, offset + 16 * 1024 * 1024) - 1;
        const request = () => {
          guard();
          return fetch(path, {signal, credentials:'omit', cache:'no-store', redirect:'error', referrerPolicy:'no-referrer',
            headers:{Authorization:'Bearer ' + state.tokens.access_token, Range:'bytes=' + offset + '-' + end}});
        };
        let response = await request();
        if (response.status === 401) {
          await response.body?.cancel();
          guard();
          if (!await refreshAccessToken()) throw Error('session_expired');
          response = await request();
        }
        guard();
        const range = response.headers.get('Content-Range');
        const full = response.status === 200 && offset === 0 && !range;
        const expected = full ? size : end + 1;
        const length = response.headers.get('Content-Length');
        if ((!full && (response.status !== 206 || range !== 'bytes ' + offset + '-' + end + '/' + size)) ||
            (length !== null && Number(length) !== expected - offset) || !response.body) {
          await response.body?.cancel();
          throw Error('invalid_recording_range');
        }
        const reader = response.body.getReader();
        try {
          while (true) {
            const {done, value} = await reader.read();
            guard();
            if (done) break;
            if (offset + value.byteLength > expected) throw Error('invalid_recording_size');
            await writer.write(value);
            offset += value.byteLength;
            job.progress.update(offset);
          }
        } finally {
          await reader.cancel().catch(() => {});
        }
        if (offset !== expected) throw Error('incomplete_recording');
      }
      guard();
      await writer.close();
    } catch (error) {
      await writer.abort().catch(() => {});
      throw error;
    }
  }

  async function browserRecording(job) {
    const {path, owner, controller:{signal}} = job;
    const guard = () => archiveGuard(owner, signal);
    // Browsers without streaming save use a short-lived HttpOnly cookie,
    // scoped by the server to this exact file. The link carries no secrets.
    await api(path + '/ticket', {method:'POST', credentials:'same-origin', cache:'no-store',
      redirect:'error', signal, _guard:guard});
    guard();
    const link = document.createElement('a');
    link.href = path;
    link.download = job.name;
    link.referrerPolicy = 'no-referrer';
    document.body.append(link);
    link.click();
    link.remove();
  }

  async function downloadRecording(button, path, owner, name, size) {
    if (transfers.has(path)) return;
    const job = {path, owner, name, size, controller:new AbortController()};
    const stream = typeof window.showSaveFilePicker === 'function';
    transfers.set(path, job);
    button.disabled = true;
    button.textContent = t('meetings_saving');
    try {
      archiveGuard(owner, job.controller.signal);
      job.progress = transferProgress(job);
      if (stream) await streamRecording(job);
      else await browserRecording(job);
      button.textContent = t(stream ? 'meetings_saved' : 'meetings_in_downloads');
    } catch (error) {
      button.textContent = t(error.name === 'AbortError' || job.controller.signal.aborted
        ? 'meetings_download' : 'meetings_save_failed');
    } finally {
      button.disabled = false;
      job.progress?.remove();
      if (transfers.get(path) === job) transfers.delete(path);
    }
  }

  function recordingFile(base, owner, entry, file, label) {
    const row = archiveElement('div', 'meeting-file');
    const title = archiveElement('span', '', label);
    title.title = file.name;
    const size = archiveElement('small', 'meta', file.name.split('.').pop().toUpperCase() + ' · ' + fmtBytes(file.size));
    const button = archiveElement('button', 'btn-secondary btn-sm', t('meetings_download'));
    const name = 'Tayga-' + entry.id + '-' + entry.part + '-' + file.name;
    button.onclick = () => downloadRecording(button, base + '/' + entry.id + '/' + file.name, owner, name, file.size);
    row.append(title, size, button);
    return row;
  }

  function renderArchive(area, status, data, base, owner) {
    if (!Array.isArray(data?.recordings)) throw Error('invalid_recordings');
    const groups = new Map(), seen = new Set();
    let partial = !!data.partial;
    const labels = new Map([['conference.mp4','meetings_record_main'], ['screen.mp4','meetings_record_screen'],
      ['minutes.txt','meetings_minutes'], ['transcript.txt','meetings_transcript'],
      ['mix.m4a','meetings_record_mix'], ['mix.wav','meetings_record_mix']]);
    for (const entry of data.recordings) {
      if (typeof entry?.id !== 'string' || !recordID.test(entry.id) || !Array.isArray(entry.files) ||
          !Number.isSafeInteger(entry.part) || entry.part < 1 || !Number.isFinite(Date.parse(entry.started)) ||
          !Number.isSafeInteger(entry.duration_ms) || entry.duration_ms < 0 || seen.has(entry.id)) {
        partial = true;
        continue;
      }
      seen.add(entry.id);
      const key = recordID.test(entry.group_id) ? entry.group_id : entry.id;
      const group = groups.get(key) || {started:Date.parse(entry.started), entries:[]};
      group.started = Math.min(group.started, Date.parse(entry.started));
      group.entries.push(entry);
      groups.set(key, group);
    }
    const rows = [];
    for (const group of [...groups.values()].sort((a,b) => b.started - a.started)) {
      const section = archiveElement('section', 'meeting-record-group');
      const date = new Date(group.started).toLocaleString(document.documentElement.lang || 'ru', {dateStyle:'medium',timeStyle:'short'});
      const auto = group.entries.some(entry => entry.automatic === true);
      section.append(archiveElement('strong', '', date + (auto ? ' · ' + t('meetings_record_auto') : '')));
      for (const entry of group.entries.sort((a,b) => a.part - b.part)) {
        const files = new Map();
        const mics = [];
        for (const file of entry.files) {
          const name = file?.name;
          if (!Number.isSafeInteger(file?.size) || file.size <= 0 || typeof name !== 'string' || files.has(name)) {
            partial = true;
            continue;
          }
          if (name.startsWith('mic-') && (name.endsWith('.wav') || name.endsWith('.m4a')) && recordID.test(name.slice(4,-4))) mics.push(file);
          else if (!labels.has(name)) { partial = true; continue; }
          files.set(name, file);
        }
        if (!files.size) continue;
        const seconds = Math.floor(entry.duration_ms / 1000);
        const duration = [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
          .map(n => String(n).padStart(2,'0')).join(':');
        const part = archiveElement('div', 'meeting-record-part');
        part.append(archiveElement('span', 'meta', t('meetings_part') + ' ' + entry.part + ' · ' + duration));
        if (entry.salvaged === true) {
          part.append(archiveElement('div', 'meta', t('meetings_salvaged')));
        } else if (entry.replica === 'verified' || entry.replica === 'pending') {
          part.append(archiveElement('div', 'meta', t('meetings_replica_' + entry.replica)));
        }
        for (const [name, key] of labels) {
          if (files.has(name)) part.append(recordingFile(base, owner, entry, files.get(name), t(key)));
        }
        if (mics.length) {
          const tracks = archiveElement('details', 'meeting-record-mics');
          tracks.append(archiveElement('summary','',t('meetings_record_mics') + ' · ' + mics.length));
          tracks.ontoggle = () => {
            if (!tracks.open || tracks.childElementCount > 1) return;
            mics.forEach(file => tracks.append(recordingFile(base, owner, entry, file,
              t('meetings_record_mic') + ' · ' + file.name.slice(4,12))));
          };
          part.append(tracks);
        }
        section.append(part);
      }
      if (section.childElementCount > 1) rows.push(section);
    }
    area.replaceChildren(...rows);
    status.textContent = partial ? t('meetings_record_partial') : rows.length ? '' : t('meetings_record_empty');
  }

  function archive(id, owner) {
    if (videoGuestPage || !owner || state.me?.id !== owner || typeof id !== 'string' || !/^tms-[a-f0-9]{32}$/.test(id)) return null;
    const base = '/api/v1/vks/recordings/' + id;
    const panel = archiveElement('details','meeting-options meeting-archive');
    const summary = archiveElement('summary','',t('meetings_recordings'));
    const toolbar = archiveElement('div','meeting-form-row');
    const status = archiveElement('span','meta');
    status.setAttribute('role','status');
    const reload = archiveElement('button','btn-secondary btn-sm', t('meetings_record_reload'));
    toolbar.append(reload, status);
    const area = archiveElement('div','meeting-record-list');
    panel.append(summary, toolbar, area);
    let request;
    const refresh = async () => {
      if (!panel.open || !panel.isConnected) return;
      request?.abort();
      const controller = request = new AbortController();
      const guard = () => {
        if (!panel.isConnected || !panel.open) throw new DOMException('Panel closed', 'AbortError');
        archiveGuard(owner, controller.signal);
      };
      reload.disabled = true;
      status.textContent = t('meetings_loading');
      try {
        guard();
        const data = await api(base, {cache:'no-store', redirect:'error', signal:controller.signal, _guard:guard});
        guard();
        renderArchive(area, status, data, base, owner);
      } catch (error) {
        if (controller.signal.aborted) return;
        area.replaceChildren();
        status.textContent = t(error.status === 404 ? 'meetings_record_unavailable' : 'meetings_record_list_error');
      } finally {
        if (request === controller) reload.disabled = false;
      }
    };
    panel.ontoggle = () => {
      if (panel.open) refresh();
      else request?.abort();
    };
    reload.onclick = refresh;
    archives.set(panel, {refresh, close() { request?.abort(); panel.remove(); }});
    return panel;
  }

  function cancelTransfers() {
    for (const job of transfers.values()) {
      job.controller.abort();
      job.progress?.remove();
    }
    transfers.clear();
  }

  window.addEventListener('tms-products-session-ended', () => {
    cancelTransfers();
    document.querySelectorAll('.meeting-archive').forEach(panel => archives.get(panel)?.close());
  });
  window.addEventListener('pagehide', cancelTransfers);

  const recorder = $('meeting-recorder');
  const recordBadge = $('meeting-recording');
  const recordConfirm = $('meeting-record-confirm');
  const recordToggle = $('meeting-record-toggle');
  const recordSettings = $('meeting-record-settings');
  const recordState = $('meeting-record-state');
  const recordStates = ['recording','processing','ready','error','unavailable'];

  function clearRecorder(current, keepBadge = false) {
    recorder.open = false;
    recorder.hidden = true;
    recordConfirm.checked = false;
    recordToggle.disabled = true;
    recordSettings.disabled = true;
    recordState.textContent = '';
    current.recordCommand = null;
    current.recordActive = false;
    if (!keepBadge) recordBadge.hidden = true;
  }

  function renderRecorder(current, report) {
    const active = report.recording === true;
    const automatic = report.recording_automatic === true;
    const part = Number.isSafeInteger(report.recording_part) && report.recording_part > 0
      ? t('meetings_part') + ' ' + report.recording_part : '';
    const badge = [t(automatic ? 'meetings_record_auto' : 'meetings_recording'), report.recording_speech === true ? t('meetings_speech') : '', part].filter(Boolean).join(' · ');
    recordBadge.removeAttribute('data-i18n');
    if (recordBadge.textContent !== badge) recordBadge.textContent = badge;
    recordBadge.hidden = !active;
    const owner = !videoGuestPage && current.slot >= 0 && current.account && current.account === state.me?.id &&
      (report.can_record === true || (!current.webinar && report.can_manage_audio === true));
    if (owner && !current.webinar && !current.closeDialer) current.closeDialer = window.TaygaGateways?.dialer(current);
    if (!owner && current.closeDialer) { current.closeDialer(); current.closeDialer = null; }
    if (owner && !current.archive) {
      current.archive = archive(current.room.id, current.account);
      if (current.archive) $('meeting-tools').append(current.archive);
    } else if (!owner && current.archive) {
      archives.get(current.archive)?.close();
      current.archive = null;
    }
    const revision = [report.recording_id, report.recording_status, part].join('/');
    if (current.archive && current.archiveRevision !== revision) {
      current.archiveRevision = revision;
      archives.get(current.archive).refresh();
    }
    if (!owner || report.can_record !== true) {
      if (!recorder.hidden) clearRecorder(current, true);
      return;
    }
    recorder.hidden = false;
    if (current.recordActive !== active) recordConfirm.checked = false;
    current.recordActive = active;
    const status = recordStates.includes(report.recording_status) ? report.recording_status : '';
    const label = status && status !== 'recording' ? t('meetings_record_' + status) : '';
    const id = recordID.test(report.recording_id) ? report.recording_id : '';
    recordState.textContent = [active ? badge : part, label, id].filter(Boolean).join(' · ');
    recordSettings.hidden = active;
    recordSettings.disabled = active || !!current.recordCommand || status === 'processing';
    recordToggle.removeAttribute('data-i18n');
    recordToggle.textContent = t(active ? 'meetings_record_stop' : 'meetings_record_start');
    recordToggle.disabled = !!current.recordCommand || (!active && (recordSettings.disabled || !recordConfirm.checked));
  }

  recordConfirm.onchange = () => {
    if (!recordSettings.disabled) recordToggle.disabled = !recordConfirm.checked;
  };

  recordToggle.onclick = () => {
    const current = connection;
    if (!current || recorder.hidden || recordToggle.disabled || current.recordCommand) return;
    if (current.recordActive) current.recordCommand = {recording_action:'stop'};
    else {
      if (!recordConfirm.checked || recordSettings.disabled) return;
      current.recordCommand = {recording_action:'start',
        recording_layout:$('meeting-record-layout').value, recording_screen:$('meeting-record-screen').value};
    }
    recordConfirm.checked = false;
    recordSettings.disabled = recordToggle.disabled = true;
    sync(current);
  };

  function mediaFailed(current, message) {
    if (connection !== current) return;
    // A failed call does not authorize deleting a recovered session or
    // withdrawing a guest. Only an explicit leave sends DELETE.
    stopConnection(false);
    if (dialog.open && room) {
      show('preview');
      notice(message, 'err');
    }
  }

  function recovering(current) {
    if (current.recoveryTimer) return;
    notice(t('meetings_reconnecting'));
    current.recoveryTimer = setTimeout(() => mediaFailed(current, t('meetings_disconnected')), 24000);
  }

  // Timed text is ephemeral. It never goes to the room snapshot, chat,
  // analytics, localStorage or the 2–6 second coordinator poll.
  function setupCaptions(current, pc) {
    if (!current.captionChannel || !pc.createDataChannel) return;
    let dc;
    try { dc = pc.createDataChannel('tayga-captions-v1'); } catch { return; }
    const root = document.createElement('label');
    root.className = 'meeting-captions';
    root.hidden = true;
    const caption = document.createElement('span');
    caption.textContent = t('meetings_captions');
    const select = document.createElement('select');
    select.id = 'meeting-caption-language';
    select.setAttribute('aria-label', caption.textContent);
    const labels = {off:t('meetings_captions_off'),ru:'Русский',en:'English',zh:'中文',ar:'العربية'};
    for (const [lang, text] of Object.entries(labels)) {
      const o = document.createElement('option');
      o.value = lang;
      o.textContent = text;
      if (lang !== 'off') o.lang = lang;
      select.append(o);
    }
    const status = document.createElement('small');
    status.setAttribute('role','status');
    const line = document.createElement('div');
    line.id = 'meeting-caption-line';
    line.className = 'meeting-caption-line';
    line.hidden = true;
    line.setAttribute('aria-live','polite');
    line.setAttribute('aria-atomic','false');
    const toggle = archiveElement('button','meeting-transcript-toggle',t('meetings_transcript'));
    toggle.type = 'button';
    const panel = archiveElement('aside','meeting-live-transcript');
    panel.id = 'meeting-live-transcript';
    panel.setAttribute('aria-label',t('meetings_transcript'));
    toggle.setAttribute('aria-controls',panel.id);
    const heading = archiveElement('header');
    const close = archiveElement('button','', '×');
    close.type = 'button';
    close.setAttribute('aria-label',t('meetings_hide_transcript'));
    heading.append(archiveElement('strong','',t('meetings_transcript')),close);
    const summary = archiveElement('section','meeting-live-summary');
    const recap = archiveElement('p');
    summary.append(archiveElement('strong','',t('meetings_live_summary')),recap);
    const history = archiveElement('ol','meeting-live-lines');
    const hint = archiveElement('small','',t('meetings_live_hint'));
    panel.append(heading,summary,history,hint);
    const show = open => {
      panel.hidden = !open;
      toggle.setAttribute('aria-expanded',String(open));
      if (open) history.scrollTop = history.scrollHeight;
    };
    const reset = () => {
      history.replaceChildren();
      recap.textContent = t('meetings_summary_pending');
    };
    reset();
    show(false);
    close.onclick = () => {show(false); (drawer.hidden ? more : toggle).focus();};
    toggle.onclick = () => {
      if (dc.readyState !== 'open') return;
      if (panel.hidden && select.value === 'off') {
        select.value = 'ru';
        select.onchange();
      }
      show(panel.hidden);
      if (!panel.hidden) {
        showDrawer(false);
        close.focus();
      }
    };
    const stamp = ms => new Date(Math.min(86399999,Math.max(0,Number(ms)||0))).toISOString().slice(11,19);
    const speaker = id => {
      if (!id) return '';
      const name = current.participants.find(p => p.id === id)?.name;
      if (name) return name;
      // Relayed stage slots may change owners. Never assign a current name to an old slot.
      if (/^slot-\d+$/.test(id)) return t('meetings_live_mic') + ' ' + (Number(id.slice(5))+1);
      return t('meetings_live_mic') + ' ' + id.slice(0,6);
    };
    root.append(caption,select,toggle,status);
    $('meeting-tools').append(root);
    roomPanel.querySelector('.meeting-stage').append(line,panel);
    let initial = true, live = false;
    // Drafts and finals share a microphone ID, even when only the final
    // includes a voice label. Never let a revision erase another microphone.
    const speakers = new Map();
    const remove = id => {
      const row = speakers.get(id);
      if (!row) return;
      clearTimeout(row.timer);
      row.element.remove();
      speakers.delete(id);
      line.hidden = !speakers.size;
    };
    const clear = () => {
      for (const id of speakers.keys()) remove(id);
    };
    const display = (e, name) => {
      // Announcements have no microphone. Reserve a separate slot so that
      // new speech does not immediately hide the recovery warning.
      const id = typeof e.speaker === 'string' && e.speaker ? e.speaker : name;
      let row = speakers.get(id);
      if (!row) {
        const element = id ? archiveElement('div','meeting-caption-row') : document.createTextNode('');
        row = {element};
        if (id) {
          const active = [...speakers.keys()].filter(Boolean);
          if (active.length >= 3) remove(active[0]);
          row.name = archiveElement('bdi','meeting-caption-speaker');
          row.text = archiveElement('span','meeting-caption-text');
          element.append(row.name,row.text);
          element.setAttribute('aria-atomic','true');
        }
        line.append(element);
      }
      clearTimeout(row.timer);
      // Refresh eviction order without moving the visible rows.
      speakers.delete(id);
      speakers.set(id,row);
      if (row.name) row.name.textContent = name;
      (row.text || row.element).textContent = e.text.slice(-640);
      line.lang = e.lang;
      line.dir = e.lang === 'ar' ? 'rtl' : 'ltr';
      line.hidden = false;
      row.timer = setTimeout(() => remove(id),e.final ? 4500 : 6500);
    };
    const cleanup = () => {
      clear();
      root.remove();
      reset();
      panel.remove();
      line.remove();
      select.onchange = dc.onmessage = dc.onclose = null;
      if (dc.readyState === 'open') dc.close();
      if (current.clearCaptions === cleanup) current.clearCaptions = null;
    };
    current.clearCaptions = cleanup;
    dc.onclose = cleanup;
    select.onchange = () => {
      if (connection !== current || current.pc !== pc || dc.readyState !== 'open') return;
      clear();
      live = false;
      if (select.value === 'off') { reset(); show(false); }
      current.captionLang = select.value;
      status.textContent = '';
      try { dc.send(select.value); } catch { cleanup(); }
    };
    dc.onmessage = event => {
      if (current.pc !== pc || connection !== current || typeof event.data !== 'string' || event.data.length > 8192) return;
      let e;
      try { e = JSON.parse(event.data); } catch { return; }
      if (!e || typeof e !== 'object') return;
      if (e.state && ['off','loading','ready','denied','error','busy'].includes(e.state)) {
        root.hidden = false;
        const resume = initial && current.captionLang;
        initial = false;
        const lang = Object.hasOwn(labels,e.lang) ? e.lang : 'off';
        if (lang !== select.value) clear();
        if (lang === 'off') { reset(); show(false); live = false; }
        select.value = lang;
        current.captionLang = lang;
        if (e.state === 'ready') live = true;
        if (e.state === 'loading' && live) {
          status.textContent = t('meetings_captions_recovering');
        } else if (['busy','error','denied','loading'].includes(e.state)) {
          status.textContent = t('meetings_captions_' + e.state);
        } else {
          status.textContent = e.active ? t('meetings_captions_live') : '';
        }
        if (resume && resume !== 'off' && e.state === 'off') {
          select.value = resume;
          select.onchange();
        }
        return;
      }
      if (select.value === 'off' || e.lang !== select.value) return;
      if (typeof e.summary === 'string') {
        recap.textContent = e.summary.slice(0,3000);
        return;
      }
      if (typeof e.text !== 'string' || !e.text.trim()) return;
      const mic = typeof e.name === 'string' && e.name ? e.name.slice(0,96) : speaker(typeof e.speaker === 'string' ? e.speaker : '');
      const name = Number.isInteger(e.voice) && e.voice > 0 ? mic + ' · ' + t('meetings_live_voice') + ' ' + e.voice : mic;
      display(e,name);
      if (e.final) {
        const follow = history.scrollHeight-history.scrollTop-history.clientHeight < 60;
        const row = archiveElement('li');
        const text = archiveElement('p','',e.text.slice(0,2048));
        text.lang = e.lang;
        text.dir = 'auto';
        row.append(archiveElement('small','',stamp(e.ms) + (name ? ' · ' + name : '')),text);
        history.append(row);
        while (history.childElementCount > 500) history.firstChild.remove();
        if (follow) history.scrollTop = history.scrollHeight;
      }
    };
  }

  function retirePeer(current) {
    current.clearCaptions?.();
    clearTimeout(current.disconnectTimer);
    detachMix(current);
    clearChannels(current);
    clearRecorder(current, true);
    current.active = null;
    current.quality = null;
    const pc = current.pc;
    if (pc) {
      pc.ontrack = pc.onconnectionstatechange = null;
      pc.close();
    }
    for (const slot of current.seats.keys()) {
      if (slot !== current.slot) discardSeat(current, slot);
    }
    current.participants = current.participants.filter(person => person.slot === current.slot);
    current.remote = [];
    current.bound = [];
    current.rosterKey = null;
    $('meeting-pages').hidden = true;
    paint(current);
  }

  async function negotiate(current, iceServers) {
    const pc = current.pc = new RTCPeerConnection({bundlePolicy:'max-bundle', iceServers});
    const receive = new Map();
    const count = current.large ? gridWindows : current.stageSize;
    current.receivers = Array.from({length:count}, () => []);
    current.sends = [];
    if (current.slot >= 0) {
      for (const kind of kinds) {
        const media = pc.addTransceiver(kind, {direction:'sendonly'});
        selectCodec(media, kind);
        current.sends.push(media.sender);
      }
    }
    for (let index = 0; index < count; index++) {
      if (!current.large && index === current.slot) continue;
      kinds.forEach((kind, medium) => {
        // One mixed audio, camera 0, screen 0, then cameras 1 through N-1.
        if (current.large && index > 0 && medium !== 1) return;
        const transceiver = pc.addTransceiver(kind, {direction:'recvonly'});
        selectCodec(transceiver, kind);
        receive.set(transceiver, {index, medium});
      });
    }
    pc.ontrack = event => {
      if (connection !== current || current.pc !== pc) return;
      const position = receive.get(event.transceiver);
      if (!position) return;
      const {index, medium} = position;
      if (current.large && medium === 0) {
        detachMix(current);
        current.mix = mediaElement('audio');
        current.mix.hidden = true;
        current.mix.srcObject = new MediaStream([event.track]);
        roomPanel.append(current.mix);
        playRemoteAudio(current.mix, current);
        return;
      }
      current.receivers[index][medium] = event.track;
      const slot = current.large ? current.bound[index]?.slot : index;
      if (slot == null) return;
      showTrack(current, slot, medium, event.track);
      paint(current);
    };
    pc.onconnectionstatechange = () => {
      if (connection !== current || current.pc !== pc) return;
      clearTimeout(current.disconnectTimer);
      if (pc.connectionState === 'failed') {
        recovering(current);
        sync(current);
      } else if (pc.connectionState === 'disconnected') {
        current.disconnectTimer = setTimeout(() => {
          if (connection !== current || current.pc !== pc || pc.connectionState !== 'disconnected') return;
          recovering(current);
          retirePeer(current);
          sync(current);
        }, 8000);
      } else if (pc.connectionState === 'connected') sync(current);
    };
    // A replacement connection reuses the already authorized local tracks.
    await Promise.all(current.sends.map((sender, i) => current.tracks[i] && sender.replaceTrack(current.tracks[i])));
    if (connection !== current) return;
    setupCaptions(current,pc);
    await pc.setLocalDescription(await pc.createOffer());
    await gather(pc, current.controller.signal);
    const offer = {sdp:pc.localDescription.sdp};
    if (current.large) offer.video_windows = count;
    const answer = await meetingRequest(current.path + '/offer', {method:'POST',
      body:JSON.stringify(offer), signal:current.controller.signal, headers:current.headers});
    if (connection === current && current.pc === pc) await pc.setRemoteDescription({type:'answer', sdp:answer.sdp});
  }

  // Levels are a ceiling on the existing camera track, never a request to
  // reopen a device. Leave audio, screen and any simulcast setup untouched.
  const cameraProfiles = [
    {maxBitrate:150000, maxFramerate:10, scaleResolutionDownBy:4},
    {maxBitrate:300000, maxFramerate:15, scaleResolutionDownBy:3},
    {maxBitrate:600000, maxFramerate:20, scaleResolutionDownBy:2},
    {maxBitrate:1100000, maxFramerate:24, scaleResolutionDownBy:1.5},
    {maxBitrate:1900000, maxFramerate:30, scaleResolutionDownBy:1},
  ];

  function cameraLimit(current) {
    const count = current.layout === 'custom' ? current.board.available.length :
      !current.large ? current.participants.length : current.layout === 'speaker' ? speakerWindows : Number(current.layout);
    return count > 50 ? 1 : count > 16 ? 2 : count > 6 ? 3 : 4;
  }

  async function adaptCamera(current) {
    const sender = current.sends[1], track = current.tracks[1];
    if (!track || sender?.track !== track || !sender.getStats || !sender.getParameters || !sender.setParameters) return;
    if (current.quality?.sender !== sender || current.quality.track !== track) {
      current.quality = {sender, track, level:2, healthy:0};
    }
    const policy = current.quality;
    const now = Date.now();
    if (policy.busy || now - policy.last < 1800) return;
    policy.busy = true;
    policy.last = now;
    try {
      // Sender-scoped stats prevent a presentation's loss or encoder load
      // from being mistaken for the camera's. The selected ICE pair is shared.
      const stats = await sender.getStats();
      if (connection !== current || current.sends[1] !== sender || current.tracks[1] !== track ||
          current.pc.connectionState !== 'connected') return;
      const reports = Array.from(stats.values());
      const out = reports.find(s => s.type === 'outbound-rtp' && (s.kind || s.mediaType) === 'video' && !s.isRemote);
      if (!out) return;
      const remote = stats.get(out.remoteId) || reports.find(s => s.type === 'remote-inbound-rtp' && s.localId === out.id);
      const pair = stats.get(stats.get(out.transportId)?.selectedCandidatePairId) ||
        reports.find(s => s.type === 'candidate-pair' && s.nominated && s.state === 'succeeded');
      const bandwidth = pair?.availableOutgoingBitrate;
      const rtt = remote?.roundTripTime ?? pair?.currentRoundTripTime;
      const prev = policy.previous;
      const sent = out.packetsSent - prev?.sent;
      const lost = remote?.packetsLost - prev?.lost;
      const loss = remote?.fractionLost ?? (sent > 0 && lost >= 0 ? lost / sent : undefined);
      const frames = out.framesEncoded - prev?.frames;
      const encode = frames > 0 ? (out.totalEncodeTime - prev?.time) / frames : 0;
      policy.previous = {sent:out.packetsSent, lost:remote?.packetsLost, frames:out.framesEncoded, time:out.totalEncodeTime};
      const profile = cameraProfiles[policy.level];
      const limit = cameraLimit(current);
      const overloaded = ['cpu','bandwidth'].includes(out.qualityLimitationReason) || encode * profile.maxFramerate > .85;
      const poor = loss >= .04 || rtt >= .38 || bandwidth < profile.maxBitrate * 1.15 || overloaded;
      let next = policy.level;
      if (poor || next > limit) {
        next = Math.max(0, next - 1);
        policy.healthy = 0;
      } else {
        const good = sent > 0 && loss <= .012 && rtt < .22 && next < limit &&
          bandwidth > cameraProfiles[next+1].maxBitrate * 1.35;
        policy.healthy = good ? policy.healthy + 1 : 0;
        if (policy.healthy >= 3) {
          next++;
          policy.healthy = 0;
        }
      }
      if (policy.applied === next) return;
      const parameters = sender.getParameters();
      if (parameters.encodings?.length !== 1) return;
      Object.assign(parameters.encodings[0], cameraProfiles[next]);
      await sender.setParameters(parameters);
      policy.level = policy.applied = next;
    } catch { /* Optional sender controls must never interrupt a call. */ }
    finally { policy.busy = false; }
  }

  function expired(error) {
    return [401, 403, 404, 410].includes(error.status);
  }

  async function sync(current, followup = false) {
    if (connection !== current || !current.ready) return;
    if (current.polling) {
      current.pollAgain = true;
      return;
    }
    current.polling = true;
    const [mic,camera,screen] = current.tracks.map(Boolean);
    const input = {mic,camera,screen};
    if (['failed','closed'].includes(current.pc.connectionState)) input.restart = true;
    if (current.nextEffect && !input.restart) {
      input.effect = current.nextEffect;
      current.nextEffect = null;
    }
    if (current.recordCommand) {
      if (!input.restart) Object.assign(input, current.recordCommand);
      current.recordCommand = null;
    }
    // A one-shot assignment must never be replayed automatically, in
    // particular a broadcast after the membership of the room has changed.
    if (current.assignment && input.recording_action) {
      // These moderator commands are mutually exclusive on the server.
      current.pollAgain = true;
    } else if (current.assignment) {
      if (input.restart) {
        channelNotice.textContent = t('meetings_channel_error');
        channelForm.disabled = false;
      } else input.audio_assignment = current.assignment;
      current.assignment = null;
    }
    const requested = current.large ? pagePeople(current) : [];
    if (current.large) input.subscriptions = requested.map(person => person.slot);
    try {
      const report = await meetingRequest(current.path + '/state', {
        method:'POST', body:JSON.stringify(input), signal:current.controller.signal, headers:current.headers,
      });
      if (connection !== current) return;
      current.lastPoll = Date.now();
      if (report.reconnect) {
        recovering(current);
        if (++current.attempts > 3) {
          mediaFailed(current, t('meetings_disconnected'));
          return;
        }
        retirePeer(current);
        try {
          await negotiate(current, report.ice_servers || []);
        } catch (error) {
          // A lost SDP answer may leave the server believing the peer is
          // ready. The next state poll requests a fresh negotiation in place.
          if (connection === current) retirePeer(current);
          throw error;
        }
        current.pollAgain = true;
        return;
      }
      if (!Array.isArray(report.participants)) throw new Error('meeting_error');
      renderEffect(current, report);
      updateMeetingClock(current, report.room?.elapsed_seconds);
      renderRecorder(current, report);
      renderChannels(current, report);
      if (input.audio_assignment && !channels.hidden) {
        current.channelsEdited = false;
        channelNotice.textContent = t('meetings_channel_saved');
      }
      current.active = report.active_speaker && report.participants.find(person => person.id === report.active_speaker);
      updateRoster(current, report.participants);
      if (current.large) {
        // Alternate speakers can otherwise drive an unbounded chain of polls.
        if (updatePage(current, report.participants, requested) && (!followup || !requested.length)) current.pollAgain = true;
      } else current.participants = report.participants;
      const connected = current.pc.connectionState === 'connected';
      if (connected) {
        adaptCamera(current);
        clearTimeout(current.recoveryTimer);
        current.recoveryTimer = null;
        current.attempts = 0;
      }
      // Preserve the phone conversation until both people have audio in the meeting.
      if (!videoGuestPage && mic && connected &&
          report.participants.some(person => person.slot !== current.slot && person.mic)) {
        window.TaygaPhone?.continueInVideo(current.room.id);
      }
      paint(current);
      renderHostLobby(current, report.waiting_guests || []);
      const message = connected
        ? t('meetings_participants') + ' ' + report.room.participants + ' / ' + report.room.capacity
        : t(current.recoveryTimer ? 'meetings_reconnecting' : 'meetings_connecting');
      if (!$('meeting-status').classList.contains('err')) notice(message);
      if (current.tracks.some((track, i) => !!track !== [mic,camera,screen][i])) current.pollAgain = true;
    } catch (error) {
      if (connection !== current) return;
      current.pollAgain = false;
      if (input.effect) {
        effectSelect.value = current.effect;
        effectSelect.disabled = false;
        effectStatus.textContent = t('meetings_effect_error');
      }
      if (input.recording_action && !recorder.hidden) {
        recordState.textContent = t('meetings_record_unknown');
      }
      if (input.audio_assignment && !channels.hidden) {
        channelForm.disabled = false;
        current.channelsEdited = false;
        channelNotice.textContent = t('meetings_channel_error');
      }
      if (expired(error) || Date.now() - current.lastPoll > 18000) {
        mediaFailed(current, error.message === 'meeting_guest_schedule' ? t(error.message) :
          [404,410].includes(error.status) ? t('meeting_not_found') : t('meetings_disconnected'));
      }
    } finally {
      current.polling = false;
      if (connection === current && current.pollAgain) {
        current.pollAgain = false;
        queueMicrotask(() => sync(current, true));
      }
    }
  }

  function checkWebRTC() {
    if (window.isSecureContext && window.RTCPeerConnection && navigator.mediaDevices) return true;
    notice(t('meetings_secure'), 'err');
    return false;
  }

  function updateMeetingClock(current, elapsed) {
    if (!Number.isSafeInteger(elapsed) || elapsed < 0) return;
    const clock = $('meeting-elapsed');
    current.started = performance.now() - elapsed * 1000;
    const tick = () => {
      const seconds = Math.max(0, Math.floor((performance.now() - current.started) / 1000));
      clock.hidden = false;
      clock.textContent = [Math.floor(seconds/3600), Math.floor(seconds/60)%60, seconds%60]
        .map(n => String(n).padStart(2,'0')).join(':');
    };
    tick();
    current.clock ??= setInterval(tick, 1000);
  }

  async function join(headers, playback) {
    if (!room || connection || !checkWebRTC()) { closePlayback(playback); return; }
    const current = {playback:playback || preparePlayback(), controller:new AbortController(), room, headers, account:state.me?.id, tracks:[null,null,null], seats:new Map(),
      sends:[], participants:[], remote:[], bound:[], page:0, layout:'speaker', selected:'', attempts:0, lastPoll:Date.now()};
    connection = current;
    const joinButton = $('meeting-join');
    joinButton.disabled = true;
    notice(t('meetings_connecting'));
    try {
      const data = await meetingRequest(endpoint + '/' + current.room.id + '/join', {method:'POST', headers});
      current.canModerateGuests = data.can_moderate_guests === true;
      current.path = endpoint + '/' + current.room.id + '/participants/' + data.session;
      if (connection !== current) { leaveRemote(current.path, current.headers); return; }
      current.captionChannel = data.caption_channel === true;
      current.slot = data.slot;
      current.stageSize = data.room?.stage_size ?? legacyStageSize;
      current.webinar = !!data.room?.webinar;
      const summary = recorder.querySelector('summary');
      summary.dataset.i18n = current.webinar ? 'meetings_record_webinar' : 'meetings_record';
      summary.textContent = t(summary.dataset.i18n);
      const consent = recordConfirm.nextElementSibling;
      consent.dataset.i18n = current.webinar ? 'meetings_record_webinar_consent' : 'meetings_record_consent';
      consent.textContent = t(consent.dataset.i18n);
      current.large = current.stageSize > 20 && !current.webinar;
      startBuilder(current);
      try {
        await negotiate(current, data.ice_servers || []);
      } catch (error) {
        if (connection !== current) return;
        if (!current.pc || expired(error) || error.status === 400) throw error;
        recovering(current);
        retirePeer(current);
      }
      if (connection !== current) return;
      current.ready = true;
      controls.forEach(button => {button.hidden = current.slot < 0;});
      $('meeting-role').hidden = current.slot >= 0;
      $('meeting-screen').hidden = current.slot < 0 || !navigator.mediaDevices.getDisplayMedia;
      show('room');
      liveView(true);
      drawWatermark(current, data.watermark);
      paint(current);
      (current.slot >= 0 ? controls[0] : $('meeting-leave')).focus();
      current.timer = setInterval(() => sync(current), current.slot < 0 ? 6000 : 2000);
      sync(current);
    } catch (error) {
      if (connection === current) {
        stopConnection(false);
        showPreview(room);
        displayError(error);
      }
    } finally { joinButton.disabled = false; }
  }

  async function toggle(medium, endedTrack) {
    const current = connection;
    if (!current?.ready || current.slot < 0 || (endedTrack && endedTrack !== current.tracks[medium])) return;
    const button = controls[medium];
    if (button.disabled) return;
    button.disabled = true;
    notice('');
    let acquired;
    try {
      const existing = current.tracks[medium];
      if (existing) {
        // A sender may have been closed during recovery. Stop capture even
        // then, before any replacement peer can attach the track again.
        current.tracks[medium] = null;
        if (medium === 1) current.quality = null;
        existing.stop();
        await current.sends[medium].replaceTrack(null).catch(() => {});
      } else {
        const stream = medium === 2 ? await navigator.mediaDevices.getDisplayMedia({video:{frameRate:{max:30}}}) :
          await navigator.mediaDevices.getUserMedia(medium === 0 ? {audio:true} :
            {video:{width:{ideal:1280},height:{ideal:720},frameRate:{max:30}}});
        acquired = stream.getTracks()[0];
        if (connection !== current) return;
        current.tracks[medium] = acquired;
        const peer = current.pc;
        try {
          if (peer.connectionState !== 'closed') await current.sends[medium].replaceTrack(acquired);
        } catch (error) {
          if (current.pc === peer && peer.connectionState !== 'closed') {
            current.tracks[medium] = null;
            throw error;
          }
        }
        if (connection !== current) return;
        acquired.addEventListener('ended', () => toggle(medium, acquired), {once:true});
        if (acquired.readyState === 'ended') queueMicrotask(() => toggle(medium, acquired));
      }
      if (connection !== current) return;
      if (medium !== 0) {
        const element = mediaFor(seatFor(current,current.slot), medium);
        element.srcObject = existing ? null : new MediaStream([acquired]);
      }
      paint(current);
      sync(current);
    } catch (_) {
      if (connection === current) notice(t('meetings_media_error'), 'err');
    } finally {
      if (acquired && (connection !== current || current.tracks[medium] !== acquired)) acquired.stop();
      button.disabled = false;
    }
  }

  async function copyInvite() {
    if (!room) return;
    try {
      await navigator.clipboard.writeText(inviteURL(room.id));
      notice(t('meetings_copied'), 'ok');
    } catch (_) {
      if (!connection) $('meeting-link').select();
      else notice(inviteURL(room.id));
    }
  }

  $('meeting-join-form').onsubmit = event => {
    event.preventDefault();
    if (videoGuestPage) requestGuestAdmission();
    else join();
  };
  $('meeting-lobby-cancel').onclick = () => {
    stopLobby();
    showPreview(room);
  };
  $('meeting-copy').onclick = copyInvite;
  $('meeting-copy-live').onclick = copyInvite;
  fullscreenButton.onclick = async () => {
    if (fullscreenButton.getAttribute('aria-pressed') === 'true') {
      leaveFullscreen();
      return;
    }
    const current = connection;
    if (document.fullscreenEnabled && roomPanel.requestFullscreen) {
      try {
        await roomPanel.requestFullscreen();
        if (connection !== current) leaveFullscreen();
        return;
      } catch { /* Expand to the viewport when the browser denies native fullscreen. */ }
    }
    if (connection === current && current?.ready) {
      dialog.classList.add('meeting-expanded');
      updateFullscreenButton();
    }
  };
  document.addEventListener('fullscreenchange', updateFullscreenButton);
  dialog.addEventListener('cancel', event => {
    if (!drawer.hidden) {
      event.preventDefault();
      showDrawer(false, true);
    } else if (dialog.classList.contains('meeting-expanded')) {
      event.preventDefault();
      leaveFullscreen();
    }
  });
  $('meeting-close').onclick = () => dialog.close();
  $('meeting-leave').onclick = () => {
    stopConnection();
    dialog.close();
  };
  $('meeting-audio').onclick = () => {
    if (!connection) return;
    const {context, sources, blocked} = connection.playback;
    context?.resume().catch(() => {});
    for (const audio of [...blocked, ...sources.keys()]) {
      detachPlayback(audio, connection);
      playRemoteAudio(audio, connection);
    }
  };
  controls.forEach((button,index) => { button.onclick = () => toggle(index); });
  dialog.addEventListener('close', () => {
    viewVersion++;
    stopLobby();
    stopConnection();
    const url = new URL(location.href);
    if (!videoGuestPage && room && url.searchParams.get('room') === room.id) {
      url.searchParams.delete('room');
      url.searchParams.delete('join');
      history.replaceState(history.state, '', url);
    }
    room = null;
    if (guestPinLink) {
      delete guestHeaders['X-Tayga-Guest-Invite'];
      pinInput.value = guestName.value = '';
      guestName.disabled = $('meeting-guest-name').hidden = true;
      show('closed');
    }
  });
  window.addEventListener('pagehide', () => {
    pinInput.value = '';
    if (!connection && !lobby) return;
    stopLobby();
    stopConnection();
    show('preview');
  });
  window.TaygaMeetings = {open: preview, close: () => dialog.close(), archive};
  if (videoGuestPage) {
    document.title = t('meetings_guest_title');
    $('meeting-guest-page').hidden = false;
    $('meeting-invite').hidden = true;
    $('meeting-copy-live').hidden = true;
    pinInput.oninput = () => {
      pinInput.value = pinInput.value.replace(/\D/g, '');
    };
    pinInput.onpaste = event => {
      const code = event.clipboardData?.getData('text').replace(/[\s-]/g, '');
      if (!/^[0-9]{6}$/.test(code)) return;
      event.preventDefault();
      pinInput.value = code;
    };
    pinForm.onsubmit = verifyGuestPin;
    const reopen = () => preview(guestLink.searchParams.get('room'));
    $('meeting-guest-reopen').onclick = reopen;
    reopen();
  }
})();
