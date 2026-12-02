(() => {
  const uri = "/api/v1/sip/web";
  const queueURI = "/api/v1/sip/queues";
  const dialog = $("sip-phone-dialog");
  if (!dialog) return;

  let webAvailable = false;
  let queues = [];
  let queueRevision = 0;
  let queuePending = false;
  let session = "";
  let extension = "";
  let call = null;
  let error = "";
  let pending = false;
  let generation = 0;
  let actionRevision = 0;
  let timer;
  let pc;
  let microphone;
  const browserSupportsWebRTC = () => !!(window.RTCPeerConnection && navigator.mediaDevices?.getUserMedia);

  function closeMedia() {
    pc?.close();
    microphone?.getTracks().forEach(track => track.stop());
    pc = microphone = null;
    const audio = $("sip-phone-audio");
    audio.srcObject = null;
    audio.classList.add("hidden");
  }

  function render() {
    const live = call && call.state !== "ended";
    const ringing = live && call.direction === "inbound" && call.state === "ringing";
    $("sip-phone-extension").textContent = extension ? `${t("sip_extension")} ${extension}` : "";
    const phoneEnabled = !!state.me?.sip_web_enabled;
    let status = t(session ? "sip_ready" : webAvailable ? "sip_offline"
      : phoneEnabled ? (browserSupportsWebRTC() ? "sip_extension_required" : "sip_browser_required") : "sip_offline");
    if (call) {
      const label = call.state === "ended" ? "sip_ended" : call.state === "active" ? "sip_active"
        : call.state === "connecting" ? "sip_connecting" : call.direction === "inbound" ? "sip_incoming" : "sip_outgoing";
      status = [t(label), call.name, call.number].filter(Boolean).join(" · ");
      if (call.state === "ended" && call.sip_status && call.sip_status !== 200) status += ` (${call.sip_status})`;
    }
    $("sip-phone-status").textContent = error || status;
    $("sip-phone-status").classList.toggle("hidden", !webAvailable && !phoneEnabled);
    $("sip-phone-open").classList.toggle("hidden", !webAvailable && !phoneEnabled && !queues.length);
    $("sip-phone-queues").classList.toggle("hidden", !queues.length);
    $("sip-phone-enable").classList.toggle("hidden", !webAvailable || !!session);
    $("sip-phone-disable").classList.toggle("hidden", !session);
    $("sip-phone-dial").classList.toggle("hidden", !session || !!live);
    $("sip-phone-answer").classList.toggle("hidden", !ringing);
    $("sip-phone-hangup").classList.toggle("hidden", !live);
    $("sip-phone-dtmf-wrap")?.classList.toggle("hidden", call?.state !== "active" || call?.direction !== "outbound");
    dialog.querySelectorAll("button:not(#sip-phone-close), input").forEach(control => {
      if (!control.closest("#sip-phone-queues, #sip-phone-wrapups")) control.disabled = pending;
    });
  }

  function apply(result) {
    if (!result?.available) {
      disconnect();
      refreshQueues();
      return;
    }
    const incoming = result.call?.direction === "inbound" && result.call.state === "ringing" && call?.id !== result.call.id;
    session = result.session || session;
    extension = result.extension || extension;
    call = result.call || null;
    if (call?.state === "ended") closeMedia();
    if (incoming && !dialog.open) dialog.showModal();
    render();
  }

  function command(action, fields = {}) {
    return api(uri, { method: "POST", body: JSON.stringify({ action, session, ...fields }) });
  }

  function disconnect() {
    if (session && state.tokens?.access_token) {
      fetch(uri, {
        method: "POST", keepalive: true,
        headers: { "Content-Type": "application/json", Authorization: `Bearer ${state.tokens.access_token}` },
        body: JSON.stringify({ action: "stop", session }),
      }).catch(() => {});
    }
    generation++;
    clearTimeout(timer);
    webAvailable = false;
    queues = [];
    queuePending = false;
    $("sip-phone-queues").open = false;
    clearWrapups();
    $("sip-phone-queues-list").replaceChildren();
    $("sip-phone-queues-status").textContent = "";
    session = "";
    extension = "";
    call = null;
    error = "";
    pending = false;
    closeMedia();
    if (dialog.open) dialog.close();
    render();
  }

  async function check() {
    const ticket = generation;
    refreshQueues();
    if (!browserSupportsWebRTC()) { render(); return; }
    try {
      const status = await api(uri);
      if (ticket !== generation) return;
      webAvailable = status.available;
      extension = status.extension || "";
      render();
      const link = new URL(location.href);
      const target = link.searchParams.get("sip_call");
      if (webAvailable && /^[0-9]{2,8}$/.test(target || "")) {
        $("sip-phone-number").value = target;
        if (!dialog.open) dialog.showModal();
        link.searchParams.delete("sip_call");
        history.replaceState(history.state, "", link);
      }
    } catch { /* Phone availability never interrupts opening mail. */ }
  }

  async function poll(ticket) {
    if (!session || ticket !== generation) return;
    const revision = actionRevision;
    try {
      const status = await api(uri, { headers: { "X-Tayga-SIP-Session": session } });
      if (ticket === generation && revision === actionRevision && !pending) apply(status);
    } catch (failure) {
      if (ticket !== generation) return;
      if (failure.status === 404) {
        disconnect();
        check();
        return;
      }
      error = t("sip_error");
      render();
    }
    if (session && ticket === generation) timer = setTimeout(() => poll(ticket), 1000);
  }

  async function offer(ticket) {
    closeMedia();
    const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
    if (ticket !== generation) {
      stream.getTracks().forEach(track => track.stop());
      throw new Error(t("sip_error"));
    }
    microphone = stream;
    const peer = new RTCPeerConnection();
    pc = peer;
    peer.ontrack = event => {
      if (peer !== pc) return;
      const audio = $("sip-phone-audio");
      audio.srcObject = event.streams[0] || new MediaStream([event.track]);
      audio.classList.remove("hidden");
      audio.play().catch(() => {});
    };
    stream.getAudioTracks().forEach(track => peer.addTrack(track, stream));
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
    if (ticket !== generation || pc !== peer) throw new Error(t("sip_error"));
    return peer.localDescription.sdp;
  }

  async function run(work) {
    if (pending) return;
    const ticket = generation;
    actionRevision++;
    pending = true;
    error = "";
    render();
    try {
      await work(ticket);
    } catch (failure) {
      if (ticket !== generation) return;
      closeMedia();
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
    const sdp = await offer(ticket);
    const peer = pc;
    const result = await command(action, { ...fields, offer: sdp });
    if (ticket !== generation || peer !== pc) return;
    try {
      await peer.setRemoteDescription({ type: "answer", sdp: result.answer });
    } catch (failure) {
      if (result.call?.id) command("hangup", { call_id: result.call.id }).catch(() => {});
      throw failure;
    }
    apply(result);
  }

  $("sip-phone-open").addEventListener("click", () => { if (!dialog.open) dialog.showModal(); });
  $("sip-phone-close").addEventListener("click", () => dialog.close());
  $("sip-phone-disable").addEventListener("click", () => { disconnect(); check(); });
  $("sip-phone-enable").addEventListener("click", () => run(async ticket => {
    const result = await command("start");
    if (ticket !== generation) return;
    apply(result);
    if (session) poll(ticket);
  }));
  $("sip-phone-dial").addEventListener("submit", event => {
    event.preventDefault();
    const number = $("sip-phone-number").value.replace(/[\s()-]/g, "");
    run(ticket => connect(ticket, "dial", { number }));
  });
  $("sip-phone-answer").addEventListener("click", () => run(ticket => connect(ticket, "answer", { call_id: call?.id })));
  $("sip-phone-hangup").addEventListener("click", () => run(async ticket => {
    const result = await command("hangup", { call_id: call?.id });
    if (ticket === generation) { closeMedia(); apply(result); }
  }));
  $("sip-phone-dtmf").onchange = async event => {
    const digit=event.target.value;
    event.target.value='';
    if(digit && call?.id) {try{await command('dtmf',{call_id:call.id,digit});}catch(failure){error=failure.message;render();}}
  };
  let directory = [];
  const search = $("sip-phone-search");
  function renderDirectory() {
    const query=search.value.toLocaleLowerCase().trim();
    const list=$("sip-phone-directory-list");list.replaceChildren();
    for(const entry of directory.filter(entry=>`${entry.name} ${entry.email} ${entry.extension}`.toLocaleLowerCase().includes(query))){
      const row=directoryButton(`${entry.extension} · ${entry.name||entry.email}`,()=>{
        $("sip-phone-number").value=entry.extension;
        if(session && (!call || call.state==='ended')) $("sip-phone-number").focus();
      });
      list.append(row);
    }
  }
  search.oninput=renderDirectory;
  $("sip-phone-directory").ontoggle=async event=>{
    if(!event.target.open)return;
    try {directory=(await api('/api/v1/sip/directory')).entries;renderDirectory();}
    catch(failure){$("sip-phone-directory-list").textContent=failure.message;}
  };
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
      queues = result.queues;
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
  dialog.addEventListener("close", () => { $("sip-phone-queues").open = false; });
  window.addEventListener("pagehide", disconnect);
  window.TaygaPhone = { check, disconnect };
  if (state.tokens?.access_token && !$("view-account").classList.contains("hidden")) check();
})();
