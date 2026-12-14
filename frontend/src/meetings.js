(() => {
  const dialog = $('meeting-dialog');
  if (!dialog) return;
  const roomPanel = $('meeting-room');
  const watermarkLayer = $('meeting-watermark');
  const fullscreenButton = $('meeting-fullscreen');
  const kinds = ['audio', 'video', 'video'];
  const legacyStageSize = 6;
  const endpoint = videoGuestPage ? '/api/v1/vks/guest' : '/api/v1/vks/sfu';
  const guestName = $('meeting-guest-display-name');
  const guestLink = videoGuestPage ? new URL(location.href) : null;
  const guestInvite = guestLink && new URLSearchParams(guestLink.hash.slice(1)).get('guest');
  const guestHeaders = videoGuestPage ? {
    'X-Tayga-Guest-Invite': guestInvite || '',
  } : null;
  const controls = ['meeting-mic', 'meeting-camera', 'meeting-screen'].map($);
  let room;
  let connection;
  let lobby;
  let viewVersion = 0;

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
    for (const id of ['preview', 'lobby', 'room']) $('meeting-' + id).hidden = view !== id;
    $('meeting-close').hidden = view === 'room';
    const title = $('meeting-title');
    if (room) {
      title.removeAttribute('data-i18n');
      title.textContent = room.title;
    } else {
      title.setAttribute('data-i18n', 'meetings_title');
      title.textContent = t('meetings_title');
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
    if (videoGuestPage) guestName.focus();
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
      if (videoGuestPage && !(/^tms-[a-f0-9]{32}$/.test(id || '') && /^[A-Za-z0-9_-]{43}$/.test(guestInvite || ''))) {
        throw new Error('meeting_not_found');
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
          pending.lastReport = Date.now();
          pending.timer = setTimeout(() => pollLobby(pending), 2000);
          return;
        case 'admitted':
          stopLobby(false);
          show('loading');
          join(pending.headers);
          return;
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
    const pending = lobby = {path, headers, lastReport:Date.now()};
    show('lobby');
    notice('');
    $('meeting-lobby-cancel').focus();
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

  function stopConnection() {
    const current = connection;
    if (!current) return;
    connection = null;
    leaveFullscreen();
    watermarkLayer.hidden = true;
    watermarkLayer.style.removeProperty('background-image');
    clearInterval(current.timer);
    clearTimeout(current.disconnectTimer);
    current.controller.abort();
    current.tracks.forEach(track => track?.stop());
    current.pc?.close();
    for (const seat of current.seats.values()) {
      for (const element of seat.elements) {
        element.srcObject = null;
        if (element.tagName === 'AUDIO') element.remove();
      }
    }
    $('meeting-tiles').replaceChildren();
    $('meeting-shares').replaceChildren();
    $('meeting-shares').hidden = true;
    $('meeting-audio').hidden = true;
    $('meeting-role').hidden = true;
    $('meeting-host-lobby').hidden = true;
    $('meeting-host-lobby-list').replaceChildren();
    leaveRemote(current.path, current.headers);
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
    media.autoplay = true;
    if (tag === 'video') {
      media.playsInline = true;
      media.muted = true;
    }
    return media;
  }

  function seatFor(current, slot) {
    if (current.seats.has(slot)) return current.seats.get(slot);
    const tile = document.createElement('figure');
    const presentation = document.createElement('figure');
    tile.className = 'meeting-tile';
    presentation.className = 'meeting-presentation';
    tile.dataset.slot = presentation.dataset.slot = slot;
    tile.style.order = slot === current.slot ? -1 : slot;
    if (slot === current.slot) tile.classList.add('is-local');
    const avatar = document.createElement('span');
    avatar.className = 'meeting-avatar';
    avatar.setAttribute('aria-hidden', 'true');
    const name = document.createElement('figcaption');
    const sharer = document.createElement('figcaption');
    const audio = mediaElement('audio');
    const camera = mediaElement('video');
    const screen = mediaElement('video');
    tile.append(avatar, camera, name);
    presentation.append(screen, sharer);
    tile.hidden = presentation.hidden = true;
    $('meeting-tiles').append(tile);
    $('meeting-shares').append(presentation);
    if (slot !== current.slot) {
      audio.hidden = true;
      $('meeting-room').append(audio);
    }
    const seat = {tile, presentation, avatar, name, sharer, elements:[audio, camera, screen]};
    current.seats.set(slot, seat);
    return seat;
  }

  function playRemoteAudio(audio, current) {
    return audio.play().catch(error => {
      if (error.name === 'NotAllowedError' && connection === current) $('meeting-audio').hidden = false;
    });
  }

  function paint(current) {
    if (connection !== current) return;
    const flags = current.tracks.map(Boolean);
    const activeSeats = new Set();
    let sharing = false;
    for (const person of current.participants) {
      const seat = seatFor(current, person.slot);
      const mine = person.slot === current.slot;
      const name = person.name || '—';
      const showCamera = mine ? flags[1] : person.camera;
      const showScreen = mine ? flags[2] : person.screen;
      const showMic = mine ? flags[0] : person.mic;
      activeSeats.add(person.slot);
      seat.tile.hidden = false;
      seat.avatar.textContent = name.split(/\s+/).slice(0, 2).map(word => Array.from(word)[0] || '').join('').toUpperCase();
      seat.name.textContent = name + (person.guest ? ' · ' + t('meetings_guest_badge') : '') + (mine ? ' · ' + t('meetings_you') : '') + (showMic ? '' : ' · 🔇');
      seat.sharer.textContent = name;
      seat.elements[1].hidden = !showCamera || !seat.elements[1].srcObject;
      seat.presentation.hidden = !showScreen || !seat.elements[2].srcObject;
      sharing = sharing || !seat.presentation.hidden;
    }
    for (const [slot, seat] of current.seats) {
      if (activeSeats.has(slot)) continue;
      seat.tile.hidden = seat.presentation.hidden = true;
    }
    $('meeting-shares').hidden = !sharing;
    controls.forEach((button, index) => {
      button.setAttribute('aria-pressed', flags[index] ? 'true' : 'false');
    });
  }

  function mediaFailed(current, message) {
    if (connection !== current) return;
    stopConnection();
    if (dialog.open && room) {
      show('preview');
      notice(message, 'err');
    }
  }

  async function sync(current) {
    if (connection !== current || current.polling || !current.ready) return;
    current.polling = true;
    const [mic,camera,screen] = current.tracks.map(Boolean);
    try {
      const report = await meetingRequest(current.path + '/state', {
        method:'POST', body:JSON.stringify({mic,camera,screen}), signal:current.controller.signal, headers:current.headers,
      });
      if (connection !== current) return;
      current.lastPoll = Date.now();
      current.participants = report.participants;
      // Preserve the phone conversation until both people have audio in the meeting.
      if (!videoGuestPage && mic && current.pc.connectionState === 'connected' &&
          report.participants.some(person => person.slot !== current.slot && person.mic)) {
        window.TaygaPhone?.continueInVideo(current.room.id);
      }
      paint(current);
      renderHostLobby(current, report.waiting_guests || []);
      const message = current.pc.connectionState === 'connected'
        ? `${t('meetings_participants')} ${report.room.participants} / ${report.room.capacity}` : t('meetings_connecting');
      if (!$('meeting-status').classList.contains('err')) notice(message);
      if (current.tracks.some((track, i) => !!track !== [mic,camera,screen][i])) {
        queueMicrotask(() => sync(current));
      }
    } catch (error) {
      if (connection === current && (error.status === 401 || error.status === 403 || error.status === 404 || Date.now() - current.lastPoll > 18000)) {
        mediaFailed(current, error.message === 'meeting_guest_schedule' ? t(error.message) :
          error.status === 404 ? t('meeting_not_found') : t('meetings_disconnected'));
      }
    } finally { current.polling = false; }
  }

  function checkWebRTC() {
    if (window.isSecureContext && window.RTCPeerConnection && navigator.mediaDevices) return true;
    notice(t('meetings_secure'), 'err');
    return false;
  }

  async function join(headers) {
    if (!room || connection || !checkWebRTC()) return;
    const current = {controller:new AbortController(), room, headers, tracks:[null,null,null], seats:new Map(),
      sends:[], participants:[], lastPoll:Date.now()};
    connection = current;
    const joinButton = $('meeting-join');
    joinButton.disabled = true;
    notice(t('meetings_connecting'));
    try {
      const data = await meetingRequest(endpoint + '/' + current.room.id + '/join', {method:'POST', headers});
      current.canModerateGuests = data.can_moderate_guests === true;
      current.path = endpoint + '/' + current.room.id + '/participants/' + data.session;
      if (connection !== current) { leaveRemote(current.path, current.headers); return; }
      current.slot = data.slot;
      const stageSize = data.room?.stage_size ?? legacyStageSize;
      const pc = current.pc = new RTCPeerConnection({bundlePolicy:'max-bundle', iceServers:data.ice_servers || []});
      const receive = new Map();
      if (current.slot >= 0) {
        for (const kind of kinds) {
          const media = pc.addTransceiver(kind, {direction:'sendonly'});
          selectCodec(media, kind);
          current.sends.push(media.sender);
        }
      }
      for (let slot = 0; slot < stageSize; slot++) {
        if (slot === current.slot) continue;
        kinds.forEach((kind, medium) => {
          const transceiver = pc.addTransceiver(kind, {direction:'recvonly'});
          selectCodec(transceiver, kind);
          receive.set(transceiver, {slot,medium});
        });
      }
      pc.ontrack = event => {
        if (connection !== current) return;
        const position = receive.get(event.transceiver);
        if (!position) return;
        const media = seatFor(current, position.slot).elements[position.medium];
        media.srcObject = new MediaStream([event.track]);
        if (position.medium === 0) playRemoteAudio(media, current);
        paint(current);
      };
      pc.onconnectionstatechange = () => {
        clearTimeout(current.disconnectTimer);
        if (pc.connectionState === 'failed') mediaFailed(current, t('meetings_disconnected'));
        else if (pc.connectionState === 'disconnected') {
          current.disconnectTimer = setTimeout(() => mediaFailed(current, t('meetings_disconnected')), 8000);
        } else if (pc.connectionState === 'connected') sync(current);
      };
      await pc.setLocalDescription(await pc.createOffer());
      await gather(pc, current.controller.signal);
      const answer = await meetingRequest(current.path + '/offer', {method:'POST',
        body:JSON.stringify({sdp:pc.localDescription.sdp}), signal:current.controller.signal, headers});
      await pc.setRemoteDescription({type:'answer', sdp:answer.sdp});
      if (connection !== current) return;
      current.ready = true;
      controls.forEach(button => {button.hidden = current.slot < 0;});
      $('meeting-role').hidden = current.slot >= 0;
      show('room');
      drawWatermark(current, data.watermark);
      paint(current);
      (current.slot >= 0 ? controls[0] : $('meeting-leave')).focus();
      current.timer = setInterval(() => sync(current), current.slot < 0 ? 6000 : 2000);
      sync(current);
    } catch (error) {
      if (connection === current) {
        stopConnection();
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
        await current.sends[medium].replaceTrack(null);
        existing.stop();
        current.tracks[medium] = null;
      } else {
        const stream = medium === 2 ? await navigator.mediaDevices.getDisplayMedia({video:{frameRate:{max:30}}}) :
          await navigator.mediaDevices.getUserMedia(medium === 0 ? {audio:true} :
            {video:{width:{ideal:1280},height:{ideal:720},frameRate:{max:30}}});
        acquired = stream.getTracks()[0];
        if (connection !== current) return;
        await current.sends[medium].replaceTrack(acquired);
        if (connection !== current) return;
        current.tracks[medium] = acquired;
        acquired.addEventListener('ended', () => toggle(medium, acquired), {once:true});
      }
      if (connection !== current) return;
      if (medium !== 0) {
        const element = seatFor(current,current.slot).elements[medium];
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
    if (dialog.classList.contains('meeting-expanded')) {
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
    $('meeting-audio').hidden = true;
    for (const seat of connection.seats.values()) {
      if (seat.elements[0].srcObject) playRemoteAudio(seat.elements[0], connection);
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
  });
  window.addEventListener('pagehide', () => {
    if (!connection && !lobby) return;
    stopLobby();
    stopConnection();
    show('preview');
  });
  window.TaygaMeetings = {open: preview, close: () => dialog.close()};
  if (videoGuestPage) {
    document.title = t('meetings_guest_title');
    $('meeting-guest-page').hidden = false;
    $('meeting-guest-name').hidden = false;
    $('meeting-invite').hidden = true;
    $('meeting-copy-live').hidden = true;
    guestName.disabled = false;
    const joinButton = $('meeting-join');
    joinButton.dataset.i18n = 'meetings_lobby_request';
    joinButton.textContent = t('meetings_lobby_request');
    const reopen = () => preview(guestLink.searchParams.get('room'));
    $('meeting-guest-reopen').onclick = reopen;
    reopen();
  }
})();
