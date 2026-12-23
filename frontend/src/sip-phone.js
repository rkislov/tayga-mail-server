(() => {
  const uri = "/api/v1/sip/web";
  const queueURI = "/api/v1/sip/queues";
  const dialog = $("sip-phone-dialog");
  if (!dialog) return;
  const power = $("sip-phone-power");
  const numberInput = $("sip-phone-number");
  const ringtoneButton = $("sip-phone-enable-ringtone");
  const PhoneAudioContext = window.AudioContext || window.webkitAudioContext;

  let webAvailable = false;
  let registered = false, otherBrowser = false, lineFresh = false;
  let lineTimer, lineRevision = 0;
  let queues = [];
  let queueRevision = 0;
  let queuePending = false;
  let session = "";
  let extension = "";
  let call = null;
  let error = "";
  let pending = false;
  let stoppingPhone = false;
  let generation = 0;
  let actionRevision = 0;
  let timer;
  let otherCall = null;
  let callStatusFresh = false;
  let invitedVideoRoom = "";
  let ringtoneContext = null;
  let ringtoneSource = null;
  let ringtoneKey = "";
  const callMedia = new Map();
  const browserSupportsWebRTC = () => !!(window.RTCPeerConnection && navigator.mediaDevices?.getUserMedia);

  function disposeMedia(media) {
    media.peer?.close();
    media.stream.getTracks().forEach(track => track.stop());
  }

  function closeCallMedia(id) {
    const media = callMedia.get(id);
    if (!media) return;
    callMedia.delete(id);
    disposeMedia(media);
  }

  function stopRingtone() {
    if (!ringtoneSource) return;
    ringtoneSource.stop();
    ringtoneSource.disconnect();
    ringtoneSource = null;
    ringtoneKey = "";
  }

  function enableRingtone() {
    if (!PhoneAudioContext) return;
    try {
      if (!ringtoneContext) {
        ringtoneContext = new PhoneAudioContext();
        ringtoneContext.onstatechange = syncRingtone;
      }
      if (ringtoneContext.state !== "running") ringtoneContext.resume().catch(() => {});
    } catch { /* A blocked audio device must not prevent registration. */ }
    syncRingtone();
  }

  function ringtoneBuffer(waiting) {
    const sampleRate = 8000;
    const buffer = ringtoneContext.createBuffer(1, (waiting ? 6 : 3) * sampleRate, sampleRate);
    const samples = buffer.getChannelData(0);
    const duration = waiting ? .18 : .28;
    const volume = waiting ? .045 : .13;
    for (const start of waiting ? [0] : [0, .45]) {
      const offset = Math.round(start * sampleRate);
      for (let i = 0; i < Math.round(duration * sampleRate); i++) {
        const time = i / sampleRate;
        const fade = Math.min(1, time / .015, (duration - time) / .025);
        const tone = .65 * Math.sin(2 * Math.PI * 440 * time) + .35 * Math.sin(2 * Math.PI * 554 * time);
        samples[offset + i] = volume * fade * tone;
      }
    }
    return buffer;
  }

  function syncRingtone() {
    const calls = [call, otherCall];
    const ringing = session && callStatusFresh && !pending &&
      calls.find(item => item?.direction === "inbound" && item.state === "ringing");
    const ready = ringtoneContext?.state === "running";
    ringtoneButton.classList.toggle("hidden", !ringing || ready || !PhoneAudioContext);
    if (!ringing || !ready) {
      stopRingtone();
      return;
    }
    const waiting = calls.some(item => item?.state === "active");
    const key = ringing.id + (waiting ? ":waiting" : "");
    if (ringtoneKey === key) return;
    stopRingtone();
    const source = ringtoneContext.createBufferSource();
    source.buffer = ringtoneBuffer(waiting);
    source.loop = true;
    source.connect(ringtoneContext.destination);
    source.start();
    ringtoneSource = source;
    ringtoneKey = key;
  }

  function syncAudio() {
    const current = callMedia.get(call?.id);
    for (const media of callMedia.values()) {
      if (media === current) continue;
      for (const track of media.stream.getAudioTracks()) track.enabled = false;
    }
    for (const track of current?.stream.getAudioTracks() || []) track.enabled = !current.muted;
    const audio = $("sip-phone-audio");
    const remote = current?.remote || null;
    if (audio.srcObject === remote) return;
    audio.srcObject = remote;
    audio.classList.toggle("hidden", !remote);
    if (remote) audio.play().catch(() => {});
  }

  const layout = dialog.querySelector(".sip-phone-layout");
  const sections = $("sip-phone-sections");
  function selectSection(section) {
    layout.dataset.section = section;
    for (const button of sections.querySelectorAll("[data-phone-section]")) {
      button.setAttribute("aria-pressed", String(button.dataset.phoneSection === section));
    }
    if (["directory", "history", "voicemail"].includes(section)) {
      $("sip-phone-" + section).open = true;
    }
  }
  sections.addEventListener("click", event => {
    const button = event.target.closest("[data-phone-section]");
    if (button) selectSection(button.dataset.phoneSection);
  });

  function readLine(result) {
    registered = !!result.sip_registered;
    otherBrowser = !session && !!result.web_registered;
    lineFresh = true;
  }

  function renderLine() {
    const button = $("sip-phone-open");
    const mode = stoppingPhone || (pending && !session) ? "waiting" : !session && error ? "error" :
      !lineFresh ? "unknown" : session ? "on" : otherBrowser ? "other" : "off";
    const desk = lineFresh && registered;
    const close = $("sip-phone-close");
    close.dataset.i18n = session ? "sip_minimize" : "close";
    const closeText = t(close.dataset.i18n);
    if (close.textContent !== closeText) close.textContent = closeText;
    power.setAttribute("aria-label", t("sip_switch"));
    power.setAttribute("aria-checked", String(!!session));
    power.setAttribute("aria-busy", String(mode === "waiting"));
    power.title = t(session ? "sip_disable" : "sip_enable");
    const value = power.querySelector(".sip-phone-value");
    const text = mode === "waiting" ? "…" : t(session ? "sip_switch_on" : "sip_switch_off");
    if (value.textContent !== text) value.textContent = text;
    const title = [t("sip_phone"), extension, t("sip_web_" + mode), desk && t("sip_device_registered")].filter(Boolean).join(" · ");
    if (button.dataset.line !== mode) button.dataset.line = mode;
    if (button.dataset.desk !== String(desk)) button.dataset.desk = String(desk);
    if (button.title !== title) {
      button.title = title;
      button.setAttribute("aria-label", title);
    }
    const device = $("sip-phone-device");
    if (device) {
      device.hidden = !desk;
      device.textContent = desk ? t("sip_device_registered") : "";
    }
  }

  function render() {
    renderLine();
    syncRingtone();
    const live = call && call.state !== "ended";
    const ringing = live && call.direction === "inbound" && call.state === "ringing";
    $("sip-phone-extension").textContent = extension ? `${t("sip_extension")} ${extension}` : "";
    const phoneEnabled = !!state.me?.sip_web_enabled;
    let status = t(session ? "sip_ready" : webAvailable ? (pending ? "sip_connecting" : "sip_offline")
      : phoneEnabled ? (browserSupportsWebRTC() ? "sip_extension_required" : "sip_browser_required") : "sip_offline");
    if (!session && otherBrowser && lineFresh) status = t("sip_web_other");
    if (!session && pending) status = t("sip_connecting");
    if (call) {
      let label = call.state === "ended" ? "sip_ended" : call.state === "active" ? "sip_active"
        : call.state === "connecting" ? "sip_connecting" : call.direction === "inbound" ? "sip_incoming" : "sip_outgoing";
      if (call.state === "ended") {
        if (call.number === "*8" && call.sip_status === 403) label = "sip_pickup_group_required";
        if (call.sip_status === 480) label = call.number === "*8" ? "sip_pickup_no_ringing" : "sip_unavailable_target";
      }
      status = [t(label), call.name, call.number].filter(Boolean).join(" · ");
      if (call.state === "ended" && call.sip_status && call.sip_status !== 200) status += ` · SIP ${call.sip_status}`;
    }
    if (stoppingPhone) status = t("sip_stopping");
    const statusLine = $("sip-phone-status");
    if (statusLine.textContent !== (error || status)) statusLine.textContent = error || status;
    $("sip-phone-status").classList.toggle("is-warning", !!error || (call?.state === "ended" && call.sip_status >= 300));
    $("sip-phone-status").classList.toggle("hidden", !webAvailable && !phoneEnabled && !error);
    $("sip-phone-open").classList.toggle("hidden", !webAvailable && !phoneEnabled && !queues.length && !registered);
    $("sip-phone-queues").classList.toggle("hidden", !queues.length);
    const canStart = webAvailable || phoneEnabled && browserSupportsWebRTC();
    power.hidden = !canStart && !session;
    const tones = call?.state === "active" && call.direction === "outbound";
    $("sip-phone-dial").classList.toggle("hidden", !webAvailable || (!!live && !tones));
    $("sip-phone-dial").classList.toggle("is-tones", !!tones);
    $("sip-phone-call-button").hidden = !!tones;
    numberInput.required = !tones;
    $("sip-phone-answer").classList.toggle("hidden", !ringing);
    const canVideo = call?.state === "active" && call.video_room && state.me?.can_create_tayga_meeting;
    $("sip-phone-video").classList.toggle("hidden", !canVideo);
    $("sip-phone-video-invite").classList.toggle("hidden", !canVideo || call.video_room !== invitedVideoRoom);
    $("sip-phone-hangup").classList.toggle("hidden", !live);
    const mute = $("sip-phone-mute");
    const media = callMedia.get(call?.id);
    const microphoneMuted = !!media?.muted;
    mute.classList.toggle("hidden", call?.state !== "active" || !media);
    mute.setAttribute("aria-pressed", String(microphoneMuted));
    mute.dataset.i18n = microphoneMuted ? "sip_unmute" : "sip_mute";
    mute.textContent = t(mute.dataset.i18n);
    $("sip-phone-other").classList.toggle("hidden", !otherCall);
    $("sip-phone-other-status").textContent = otherCall
      ? [t("sip_waiting"), otherCall.name, otherCall.number].filter(Boolean).join(" · ") : "";
    $("sip-phone-other-answer").classList.toggle("hidden", otherCall?.state !== "ringing");
    $("sip-phone-other-switch").classList.toggle("hidden", otherCall?.state !== "active");
    const otherEnd = $("sip-phone-other-end");
    otherEnd.dataset.i18n = otherCall?.state === "ringing" ? "sip_decline_call" : "sip_hangup";
    otherEnd.textContent = t(otherEnd.dataset.i18n);
    const onlyTools = !session && !canStart;
    layout.classList.toggle("is-tools-only", onlyTools);
    sections.querySelector('[data-phone-section="dial"]').hidden = onlyTools;
    if (onlyTools && layout.dataset.section === "dial") selectSection("tools");
    dialog.querySelectorAll("button:not(#sip-phone-close), input").forEach(control => {
      if (control.closest("#sip-phone-queues, #sip-phone-wrapups")) return;
      const dialing = control.closest("#sip-phone-keys, .sip-phone-number-row");
      control.disabled = pending && (!dialing || live);
    });
    power.disabled = pending || !!live;
    $("sip-phone-call-button").disabled = pending || !session;
  }

  function apply(result, selectedID = call?.id) {
    if (!result?.available) {
      disconnect(true);
      error = t("sip_web_lost");
      render();
      check();
      return;
    }
    const previous = [call, otherCall].filter(item => item && item.state !== "ended");
    const next = [result.call, result.waiting].filter(item => item && item.state !== "ended");
    const incoming = next.some(item => item.direction === "inbound" && item.state === "ringing"
      && !previous.some(old => old.id === item.id));
    const ended = previous.some(item => !next.some(live => live.id === item.id));
    callStatusFresh = true;
    session = result.session || session;
    webAvailable = true;
    readLine(result);
    extension = result.extension || extension;
    call = next.find(item => item.id === selectedID) || next[0] || result.call || null;
    otherCall = next.find(item => item.id !== call?.id) || null;
    for (const id of callMedia.keys()) {
      if (!next.some(item => item.id === id)) closeCallMedia(id);
    }
    syncAudio();
    if (ended && $("sip-phone-history").open) loadHistory();
    if (call?.direction === "inbound" && call.state === "ringing") selectSection("dial");
    if (incoming && !dialog.open) dialog.showModal();
    render();
  }

  function command(action, fields = {}) {
    return api(uri, { method: "POST", body: JSON.stringify({ action, session, ...fields }) });
  }

  function disconnect(keepOpen = false) {
    let stopping;
    if (session && state.tokens?.access_token) {
      stopping = fetch(uri, {
        method: "POST", keepalive: true,
        headers: { "Content-Type": "application/json", Authorization: `Bearer ${state.tokens.access_token}` },
        body: JSON.stringify({ action: "stop", session }),
      }).catch(() => {});
    }
    generation++;
    clearTimeout(timer);
    clearTimeout(lineTimer);
    lineRevision++;
    registered = otherBrowser = lineFresh = false;
    webAvailable = false;
    queues = [];
    directory = [];
    queuePending = false;
    $("sip-phone-queues").open = false;
    $("sip-phone-service-codes").open = false;
    $("sip-phone-service-code-list").replaceChildren();
    clearWrapups();
    $("sip-phone-queues-list").replaceChildren();
    $("sip-phone-directory-list").replaceChildren();
    $("sip-phone-history-list").replaceChildren();
    search.value = numberInput.value = "";
    $("sip-phone-queues-status").textContent = "";
    session = "";
    extension = "";
    call = otherCall = null;
    invitedVideoRoom = "";
    callStatusFresh = false;
    stopRingtone();
    if (ringtoneContext) {
      ringtoneContext.onstatechange = null;
      ringtoneContext.close().catch(() => {});
      ringtoneContext = null;
    }
    error = "";
    pending = stoppingPhone = false;
    for (const id of callMedia.keys()) closeCallMedia(id);
    syncAudio();
    if (dialog.open && !keepOpen) dialog.close();
    render();
    return stopping;
  }

  function check() {
    refreshQueues();
    return checkLine();
  }

  // Session polling already supplies both statuses. While idle only refresh
  // the current extension, without activating the browser phone or microphone.
  async function checkLine() {
    clearTimeout(lineTimer);
    if (session || pending || !state.tokens?.access_token) return;
    const revision = ++lineRevision;
    try {
      const status = await api(uri);
      if (revision !== lineRevision || session) return;
      readLine(status);
      webAvailable = !!status.available && browserSupportsWebRTC();
      extension = status.extension || "";
      render();
      const link = new URL(location.href);
      const target = link.searchParams.get("sip_call");
      if (webAvailable && /^[0-9]{2,8}$/.test(target || "")) {
        openPhone(target);
        link.searchParams.delete("sip_call");
        history.replaceState(history.state, "", link);
      }
    } catch {
      if (revision !== lineRevision || session) return;
      lineFresh = false;
      render();
    } finally {
      if (revision === lineRevision && !session && !document.hidden &&
          (extension || !lineFresh && state.me?.sip_web_enabled)) {
        lineTimer = setTimeout(checkLine, 30000);
      }
    }
  }

  document.addEventListener("visibilitychange", () => {
    if (document.hidden) clearTimeout(lineTimer);
    else if (!session && (extension || state.me?.sip_web_enabled)) void checkLine();
  });
  new MutationObserver(renderLine).observe(document.documentElement, {attributes:true, attributeFilter:["lang"]});

  async function poll(ticket) {
    if (!session || ticket !== generation) return;
    const revision = actionRevision;
    try {
      const status = await api(uri, { headers: { "X-Tayga-SIP-Session": session } });
      if (ticket === generation && revision === actionRevision && !pending) {
        if (!callStatusFresh && error === t("sip_error")) error = "";
        apply(status);
      }
    } catch (failure) {
      if (ticket !== generation) return;
      if (failure.status === 404 && revision === actionRevision && !pending) {
        disconnect(true);
        error = t("sip_web_lost");
        render();
        check();
        return;
      }
      if (revision === actionRevision && !pending) {
        callStatusFresh = lineFresh = false;
        error = t("sip_error");
        render();
      }
    }
    if (session && ticket === generation) timer = setTimeout(() => poll(ticket), 1000);
  }

  async function offer(peer) {
    await peer.setLocalDescription(await peer.createOffer());
    if (peer.iceGatheringState !== "complete") {
      await new Promise(resolve => {
        const done = () => {
          clearTimeout(limit);
          peer.removeEventListener("icegatheringstatechange", change);
          resolve();
        };
        const change = () => { if (peer.iceGatheringState === "complete") done(); };
        const limit = setTimeout(done, 4000);
        peer.addEventListener("icegatheringstatechange", change);
        change();
      });
    }
    return peer.localDescription.sdp;
  }

  async function run(work) {
    if (pending) return;
    const ticket = generation;
    actionRevision++;
    pending = true;
    error = "";
    try {
      render();
      await work(ticket);
    } catch (failure) {
      if (ticket !== generation) return;
      error = failure.name === "NotAllowedError" || failure.name === "NotFoundError"
        ? t("sip_microphone") : failure.message || t("sip_error");
    } finally {
      if (ticket === generation) {
        actionRevision++;
        pending = false;
        render();
      }
    }
  }

  async function connect(ticket, action, fields) {
    const existing = callMedia.get(call?.id)?.stream;
    const stream = existing ? existing.clone() : await navigator.mediaDevices.getUserMedia({ audio: true });
    const media = { stream, peer: null, remote: null, muted: false };
    let id;
    let connected = false;
    try {
      if (ticket !== generation) return;
      const peer = media.peer = new RTCPeerConnection();
      peer.ontrack = event => {
        media.remote = event.streams[0] || new MediaStream([event.track]);
        if (callMedia.get(id) === media && call?.id === id) syncAudio();
      };
      for (const track of stream.getAudioTracks()) {
        track.enabled = false;
        peer.addTrack(track, stream);
      }
      const sdp = await offer(peer);
      if (ticket !== generation) return;
      const result = await command(action, { ...fields, hd_voice: true, offer: sdp });
      if (ticket !== generation) return;
      id = fields.call_id || result.call?.id;
      await peer.setRemoteDescription({ type: "answer", sdp: result.answer });
      if (ticket !== generation) return;
      callMedia.set(id, media);
      connected = true;
      apply(result, id);
    } catch (failure) {
      if (id && ticket === generation) command("hangup", { call_id: id }).catch(() => {});
      throw failure;
    } finally {
      if (!connected) disposeMedia(media);
    }
  }

  function setNumber(value) {
    numberInput.value = value;
    if (session && (!call || call.state === "ended")) numberInput.focus();
  }

  function openPhone(number) {
    if (!dialog.open) dialog.showModal();
    if (webAvailable || session || state.me?.sip_web_enabled && browserSupportsWebRTC()) {
      selectSection("dial");
      if (!session && (!lineFresh || otherBrowser)) void checkLine();
      if (!session && !power.hidden) power.focus({preventScroll:true});
      else if (!mobileWorkspace && !isMobilePane() && (!call || call.state === "ended")) {
        numberInput.focus({preventScroll:true});
      }
    } else {
      render();
    }
    if (number) setNumber(number);
  }

  // Opening or minimizing the dialer never changes the registration.
  function togglePhone() {
    if (pending || (call && call.state !== "ended")) return;
    if (!session && (!browserSupportsWebRTC() || (!webAvailable && !state.me?.sip_web_enabled))) return;
    if (!session) enableRingtone();
    const stopping = !!session;
    stoppingPhone = stopping;
    // The idle GET is just an indicator. A click must work while it is in
    // flight, or after a stale registration in another tab has expired.
    clearTimeout(lineTimer);
    ++lineRevision;
    const login = state.login;
    return run(async ticket => {
      const current = () => ticket === generation && state.login === login;
      const controller = new AbortController();
      const timeout = setTimeout(() => controller.abort(), 12000);
      try {
        const result = await api(uri, {
          method: "POST", body: JSON.stringify({action:stopping ? "stop" : "start",session}),
          signal: controller.signal,
          _guard() { if (!current()) throw new DOMException("Inactive phone", "AbortError"); }
        });
        if (!current()) return;
        if (stopping) {
          if (!result || result.session) throw new Error(t("sip_stop_failed"));
          finishStop();
          return;
        }
        if (!result?.available || !result.session) {
          error = t(result?.available ? "sip_web_retry" : result?.extension ? "sip_web_disabled" : "sip_extension_required");
          return;
        }
        apply(result);
        selectSection("dial");
        poll(ticket);
      } catch (failure) {
        if (!current()) return;
        if (stopping) {
          if (failure.status === 404) finishStop();
          else error = t("sip_stop_failed");
        } else if (failure.status === 409) {
          otherBrowser = lineFresh = true;
        } else {
          error = t(failure.status === 404 ? "sip_web_disabled" : "sip_web_retry");
        }
      } finally {
        clearTimeout(timeout);
        if (current()) stoppingPhone = false;
        if (current() && !session && !document.hidden) lineTimer = setTimeout(checkLine, 30000);
      }
    });
  }

  function finishStop() {
    // The server already stopped the session. Avoid a second stop on teardown.
    session = "";
    disconnect(true);
    check();
  }

  $("sip-phone-open").addEventListener("click", () => openPhone());
  $("sip-phone-close").addEventListener("click", () => dialog.close());
  ringtoneButton.addEventListener("click", enableRingtone);
  power.addEventListener("click", togglePhone);
  $("sip-phone-dial").addEventListener("submit", event => {
    event.preventDefault();
    if (!session || (call && call.state !== "ended")) return;
    const number = numberInput.value.replace(/[\s()-]/g, "");
    run(ticket => connect(ticket, "dial", { number }));
  });
  $("sip-phone-answer").addEventListener("click", () => run(ticket => connect(ticket, "answer", { call_id: call?.id })));
  function hangup(id) {
    run(async ticket => {
      const result = await command("hangup", { call_id: id });
      if (ticket !== generation) return;
      closeCallMedia(id);
      apply(result);
    });
  }

  $("sip-phone-video").addEventListener("click", () => {
    const active = call;
    if (active?.state !== "active" || !active.video_room) return;
    run(async ticket => {
      const result = await command("video", {call_id: active.id});
      if (ticket === generation && result.room === active.video_room) {
        await window.TaygaMeetings.open(result.room);
      }
    });
  });
  $("sip-phone-hangup").addEventListener("click", () => hangup(call?.id));
  $("sip-phone-other-answer").addEventListener("click", () => run(ticket => connect(ticket, "answer", { call_id: otherCall?.id })));
  $("sip-phone-other-end").addEventListener("click", () => hangup(otherCall?.id));
  $("sip-phone-other-switch").addEventListener("click", () => {
    if (otherCall?.state !== "active") return;
    [call, otherCall] = [otherCall, call];
    syncAudio();
    render();
  });
  $("sip-phone-mute").addEventListener("click", () => {
    const media = callMedia.get(call?.id);
    if (!media) return;
    media.muted = !media.muted;
    syncAudio();
    render();
  });
  function dialDigit(digit) {
    if (call?.state === "active" && call.direction === "outbound") {
      command("dtmf", {call_id:call.id, digit}).catch(failure => { error = failure.message; render(); });
    } else if (numberInput.value.length < numberInput.maxLength) {
      numberInput.value += digit;
    }
  }
  $("sip-phone-keys").addEventListener("click", event => {
    const digit = event.target.closest("button[data-digit]")?.dataset.digit;
    if (digit) dialDigit(digit);
  });
  dialog.addEventListener("keydown", event => {
    if (layout.dataset.section !== "dial" || $("sip-phone-dial").classList.contains("hidden")
        || event.ctrlKey || event.altKey || event.metaKey || event.target === numberInput) return;
    if (!/^[0-9*#]$/.test(event.key)) return;
    event.preventDefault();
    dialDigit(event.key);
  });
  $("sip-phone-erase").addEventListener("click", () => setNumber(numberInput.value.slice(0, -1)));
  let directory = [];
  const search = $("sip-phone-search");
  function phoneListItem(title, detail, number) {
    const row = document.createElement("li"), info = document.createElement("span");
    const name = document.createElement("strong"), subtitle = document.createElement("small");
    name.textContent = title;
    subtitle.textContent = detail;
    info.append(name, subtitle);
    row.append(info);
    if (number === "*8" || /^[+*]?[0-9]{2,24}$/.test(number)) {
      row.append(directoryButton(mailImageText("Набрать", "Dial"), () => { selectSection("dial"); setNumber(number); }));
    }
    return row;
  }

  function phoneListMessage(list, text) {
    const item = document.createElement("li");
    item.className = "meta";
    item.textContent = text;
    list.replaceChildren(item);
  }

  function renderDirectory() {
    const query=search.value.toLocaleLowerCase().trim();
    const list=$("sip-phone-directory-list");list.replaceChildren();
    for(const entry of directory.filter(entry=>`${entry.name} ${entry.email} ${entry.extension}`.toLocaleLowerCase().includes(query))){
      list.append(phoneListItem(entry.name || entry.email, entry.extension, entry.extension));
    }
    if (!list.childElementCount) phoneListMessage(list, t("sip_directory_empty"));
  }
  search.oninput=renderDirectory;
  $("sip-phone-directory").ontoggle=async event=>{
    if(!event.target.open)return;
    const ticket = generation;
    try {
      const {entries} = await api('/api/v1/sip/directory');
      if (ticket !== generation) return;
      directory = entries || [];
      renderDirectory();
    } catch (failure) {
      if (ticket === generation) phoneListMessage($("sip-phone-directory-list"), failure.message);
    }
  };
  const serviceCodes = $("sip-phone-service-codes");
  serviceCodes.ontoggle = async () => {
    if (!serviceCodes.open) return;
    const ticket = generation, list = $("sip-phone-service-code-list");
    list.replaceChildren();
    try {
      const codes = await api('/api/v1/sip/service-codes');
      if (ticket !== generation || !serviceCodes.open) return;
      if (codes.time.enabled) {
        list.append(phoneListItem(t('sip_time_service'), codes.time.code + ' · ' + codes.time.time_zone, codes.time.code));
      }
      for (const service of codes.services || []) {
        const detail = (service.action.startsWith('forward_') && service.action.endsWith('_enable')) ? service.code + ' · ' + t('sip_forward_dial_hint') : service.code;
        list.append(phoneListItem(t('sip_' + service.action), detail, service.code));
      }
      for (const extension of codes.queue_extensions) {
        for (const entry of codes.queue) {
          const number = entry.prefix + extension;
          list.append(phoneListItem(t('sip_queue_' + entry.action) + ' · ' + t('sip_queue_number') + ' ' + extension, number, number));
        }
      }
      if (!list.childElementCount) phoneListMessage(list, t('sip_service_codes_empty'));
    } catch (failure) {
      if (ticket === generation && serviceCodes.open) phoneListMessage(list, failure.message);
    }
  };
  async function loadHistory() {
    const ticket = generation, list = $("sip-phone-history-list");
    try {
      const {calls} = await api('/api/v1/sip/calls');
      if (ticket !== generation) return;
      if (!calls?.length) {
        phoneListMessage(list, t("sip_history_empty"));
        return;
      }
      list.replaceChildren(...calls.slice(0, 20).map(item => {
        const inbound = item.direction === "inbound" || (!item.direction && item.callee_id === state.me?.id);
        const number = inbound ? item.caller_extension : item.callee_extension;
        const detail = `${t(inbound ? "sip_incoming" : "sip_outgoing")} · ${new Date(item.started_at * 1000).toLocaleString(lang)} · SIP ${item.sip_status}`;
        return phoneListItem(number || "—", detail, number || "");
      }));
    } catch (failure) {
      if (ticket === generation) phoneListMessage(list, failure.message);
    }
  }
  $("sip-phone-history").ontoggle = event => { if (event.target.open) loadHistory(); };
  $("sip-phone-voicemail").ontoggle=event=>{
    if(event.target.open)loadSIPAudioList('/api/v1/sip/voicemail',$("sip-phone-voicemail-list"),t('sip_voicemail_empty'));
  };

  function queueStatus(queue) {
    const key = queue.paused ? "sip_queue_paused" : queue.joined ? "sip_queue_joined" : "sip_queue_left";
    return `${t("sip_queue_number")} ${queue.extension} · ${t(key)}`;
  }

  function renderQueues(focusExtension, focusAction) {
    const list = $("sip-phone-queues-list");
    list.replaceChildren();
    for (const queue of queues) {
      const row = document.createElement("div");
      row.className = "org-toolbar";
      const status = document.createElement("span");
      status.textContent = queueStatus(queue);
      row.append(status);
      const actions = [["joined", queue.joined ? "sip_queue_leave" : "sip_queue_join"]];
      if (queue.joined) actions.push(["paused", queue.paused ? "sip_queue_resume" : "sip_queue_pause"]);
      list.append(row);
      for (const [action, label] of actions) {
        const button = directoryButton(t(label), () => changeQueue(queue, action));
        button.setAttribute("aria-label", `${button.textContent} · ${t("sip_queue_number")} ${queue.extension}`);
        row.append(button);
        if (queue.extension === focusExtension && action === focusAction) button.focus({ preventScroll: true });
      }
    }
    render();
  }

  async function refreshQueues() {
    if (queuePending) return;
    const ticket = generation;
    const revision = ++queueRevision;
    const status = $("sip-phone-queues-status");
    status.textContent = "";
    status.classList.remove("sr-only");
    try {
      const result = await api(queueURI);
      if (ticket !== generation || revision !== queueRevision) return;
      queues = Array.isArray(result?.queues) ? result.queues : [];
      renderQueues();
    } catch {
      if (ticket === generation && revision === queueRevision) status.textContent = t("sip_queue_error");
    }
  }

  async function changeQueue(queue, action) {
    if (queuePending) return;
    const ticket = generation;
    queueRevision++;
    queuePending = true;
    const status = $("sip-phone-queues-status");
    status.textContent = "";
    status.classList.remove("sr-only");
    $("sip-phone-queues-list").querySelectorAll("button").forEach(button => { button.disabled = true; });
    try {
      const updated = await api(queueURI, {
        method: "PUT", body: JSON.stringify({ extension: queue.extension, [action]: !queue[action] }),
      });
      if (ticket === generation) {
        Object.assign(queue, updated);
        status.classList.add("sr-only");
        status.textContent = queueStatus(queue);
      }
    } catch {
      if (ticket === generation) status.textContent = t("sip_queue_error");
    } finally {
      if (ticket === generation) {
        queuePending = false;
        renderQueues(queue.extension, action);
      }
    }
  }

  $("sip-phone-download-book").onclick = async () => {
    const button = $("sip-phone-download-book");
    button.disabled = true;
    try {
      const response = await fetch('/api/v1/sip/phonebook', {
        headers: { Authorization: 'Bearer ' + state.tokens.access_token },
      });
      if (!response.ok) throw Error(t('sip_error'));
      const url = URL.createObjectURL(await response.blob());
      const download = document.createElement('a');
      download.href = url;
      download.download = 'tayga-phonebook.vcf';
      download.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch {
      error = t('sip_error');
      render();
    } finally { button.disabled = false; }
  };

  let wrapCallID = '';
  let wrapPending = false;
  function clearWrapups() {
    wrapCallID = '';
    wrapPending = false;
    $("sip-phone-wrapups").open = false;
    $("sip-phone-wrapups").classList.add("hidden");
    $("sip-phone-wrapups-form").replaceChildren();
    setMsg($("sip-phone-wrapups-status"), '');
  }

  async function loadWrapups() {
    if (!dialog.open || wrapPending || !state.tokens?.access_token) return;
    const ticket = generation;
    try {
      const { calls } = await api('/api/v1/sip/wrapups');
      if (ticket !== generation || wrapPending || !dialog.open) return;
      const pendingCalls = calls.filter(item => !item.completed_ms);
      const call = pendingCalls.find(item => item.call_id === wrapCallID) || pendingCalls[0];
      if (!call) {
        clearWrapups();
        return;
      }
      const host = $("sip-phone-wrapups");
      const status = $("sip-phone-wrapups-status");
      const seconds = Math.max(0, Math.ceil((call.until_ms - Date.now()) / 1000));
      setMsg(status, seconds ? t('sip_wrap_seconds') + ' ' + seconds : t('sip_wrap_pending'));
      if (call.call_id === wrapCallID) return;
      wrapCallID = call.call_id;
      host.classList.remove("hidden");
      if (seconds) host.open = true;
      const form = document.createElement('form');
      form.className = 'migration-form';
      const label = document.createElement('p');
      label.textContent = [call.caller, t('sip_queue_number') + ' ' + call.queue].filter(Boolean).join(' · ');
      const outcomeLabel = document.createElement('label');
      outcomeLabel.className = 'field';
      const outcome = document.createElement('select');
      outcome.className = 'field-input';
      outcome.setAttribute('aria-label',t('sip_wrap_outcome'));
      outcome.required = true;
      outcome.append(new Option(t('sip_wrap_choose'), ''));
      for (const value of sipWrapupOutcomes) outcome.append(new Option(t('sip_wrap_' + value), value));
      outcomeLabel.append(t('sip_wrap_outcome'),outcome);
      const noteLabel = document.createElement('label');
      noteLabel.className = 'field';
      const note = document.createElement('textarea');
      note.className = 'field-input';
      note.maxLength = 1000;
      note.rows = 2;
      noteLabel.append(t('sip_wrap_note'),note);
      const save = document.createElement('button');
      save.type = 'submit';
      save.className = 'btn-spray';
      save.textContent = t('save');
      form.append(label,outcomeLabel,noteLabel,save);
      form.onsubmit = async event => {
        event.preventDefault();
        if (wrapPending) return;
        wrapPending = save.disabled = true;
        try {
          await api('/api/v1/sip/wrapups', {
            method:'PUT',body:JSON.stringify({call_id:call.call_id,outcome:outcome.value,note:note.value}),
          });
          if (ticket === generation) {
            clearWrapups();
            loadWrapups();
          }
        } catch {
          if (ticket === generation) setMsg(status,t('sip_wrap_error'),'err');
        } finally { wrapPending = save.disabled = false; }
      };
      $("sip-phone-wrapups-form").replaceChildren(form);
    } catch { /* The phone can still place calls if its results fail to load. */ }
  }

  const wrapTimer = setInterval(loadWrapups, 2000);
  window.addEventListener("pagehide", event => { if (!event.persisted) clearInterval(wrapTimer); });

  $("sip-phone-queues").ontoggle = event => {
    if (event.target.open) refreshQueues();
  };
  dialog.addEventListener("close", () => {
    $("sip-phone-queues").open = false;
    serviceCodes.open = false;
  });
  window.addEventListener("pagehide", () => disconnect());
  function inviteVideo(room) {
    invitedVideoRoom = room;
    render();
  }

  function continueInVideo(room) {
    const match = [call, otherCall].find(item => item?.state === "active" && item.video_room === room);
    if (match) hangup(match.id);
  }

  window.TaygaPhone = { check, disconnect, open: openPhone, inviteVideo, continueInVideo };
  if (state.tokens?.access_token && !$("view-account").classList.contains("hidden")) check();
})();
