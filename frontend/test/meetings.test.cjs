const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {JSDOM} = require('jsdom');

const root = path.join(__dirname, '../..');
const shell = fs.readFileSync(path.join(root, 'internal/frontend/dist/index.html'), 'utf8');
const source = fs.readFileSync(path.join(root, 'frontend/src/meetings.js'), 'utf8');
const tick = () => new Promise(resolve => setImmediate(resolve));
const roomID = 'tms-' + 'a'.repeat(32);
const invite = 'x'.repeat(43);
const pinLink = 'y'.repeat(43);

async function fixture(t, {size = 500, slot = 2, guest = false, webinar = false, saved, captions = false,
                           guestHash = 'guest=' + invite, autoJoin = true} = {}) {
  const url = 'https://meeting.test/' + (guest ? 'meeting?room=' + roomID + '#' + guestHash : '');
  const dom = new JSDOM(shell, {url, runScripts: 'outside-only', pretendToBeVisual: true});
  const w = dom.window;
  if (saved) w.localStorage.setItem('tayga.meeting.layout.v1',saved);
  const el = name => w.document.getElementById('meeting-' + name);
  const model = {room: {id:roomID, stage_size:size, webinar, title:'Test', participants:size, capacity:size},
    people: Array.from({length:size}, (_,slot) => ({id:'id'+slot, name:'Member '+slot, slot, mic:true, camera:true})),
    requests:[], pcs:[], local:[], responses:[]};
  const calls = suffix => model.requests.filter(request => request.path.endsWith(suffix));
  const last = suffix => calls(suffix).at(-1);
  const submit = () => el('join-form').dispatchEvent(new w.Event('submit',{cancelable:true}));
  w.HTMLDialogElement.prototype.showModal = function() { this.open = true; };
  w.HTMLDialogElement.prototype.close = function() { this.open = false; this.dispatchEvent(new w.Event('close')); };
  w.HTMLMediaElement.prototype.play = async function() {};
  w.HTMLVideoElement.prototype.requestVideoFrameCallback = function(callback) { this.frame = callback; };
  w.setInterval = fn => { model.poll = fn; return 1; };
  w.clearInterval = () => { model.poll = null; };
  w.isSecureContext = true;
  w.t = key => key;
  w.$ = id => w.document.getElementById(id);
  w.state = {tokens:{access_token:'token'}, me:guest ? null : {id:'owner'}};
  w.fmtBytes = n => String(n)+' B';
  w.videoGuestPage = guest;
  w.bufToB64url = () => 's'.repeat(43);
  w.setMsg = (element, text, kind) => {
    element.textContent = text;
    element.classList.toggle('err', kind === 'err');
  };
  w.MediaStream = class {
    constructor(tracks) { this.tracks = tracks; }
    getTracks() { return this.tracks; }
  };
  const capture = async () => {
    const track = new w.EventTarget();
    track.stop = () => { track.stopped = true; };
    model.local.push(track);
    return new w.MediaStream([track]);
  };
  w.navigator.mediaDevices = {getUserMedia:capture, getDisplayMedia:capture};
  w.RTCRtpReceiver = {};
  w.RTCPeerConnection = class extends w.EventTarget {
    constructor(options) {
      super();
      this.options = options;
      this.iceGatheringState = 'complete';
      this.connectionState = 'new';
      this.tx = [];
      model.pcs.push(this);
    }
    addTransceiver(kind, {direction}) {
      const sender = {async replaceTrack(track) { sender.track = track; }};
      const tx = {kind, direction, sender, track: {kind}};
      this.tx.push(tx);
      return tx;
    }
    createDataChannel(label) {
      this.caption = {label,readyState:'open',sent:[],send(code){this.sent.push(code);},close(){this.readyState='closed';}};
      return this.caption;
    }
    async createOffer() { return {type:'offer', sdp:'test'}; }
    async setLocalDescription(description) { this.localDescription = description; }
    async setRemoteDescription(answer) {
      assert.equal(answer.sdp, 'answer');
      for (const tx of this.tx) if (tx.direction === 'recvonly') this.ontrack({transceiver:tx, track:tx.track});
      this.connectionState = 'connected';
      this.onconnectionstatechange();
    }
    close() { this.connectionState = 'closed'; }
  };
  const request = async (path, opts = {}) => {
    const body = opts.body && JSON.parse(opts.body);
    model.requests.push({path, ...opts, body});
    if (model.requests.length > 50) throw Error('unbounded polling');
    if (opts.method === 'DELETE') return null;
    if (path === '/api/v1/vks/meetings') return model.list;
    if (path.startsWith('/api/v1/vks/recordings/')) return model.archive;
    if (path === '/api/v1/vks/guest-pin/' + roomID) return model.checkPIN();
    if (path.endsWith('/waiting')) return {status:model.admission || 'admitted'};
    if (path.endsWith('/join')) return {session:'session', slot, room:model.room, ice_servers:[], caption_channel:captions};
    if (path.endsWith('/offer')) {
      if (model.offerError) {
        const status = model.offerError;
        model.offerError = 0;
        throw Object.assign(Error('meeting_conflict'), {status});
      }
      return {sdp:'answer'};
    }
    if (path.endsWith('/state')) {
      if (model.responses.length) return model.responses.shift()();
      return {participants:model.people, room:model.room, active_speaker:model.speaking, can_manage_audio:model.manage,
        ...model.record};
    }
    return model.room;
  };
  w.api = request;
  w.fetch = async (...args) => {
    try {
      const out = await request(...args);
      return {ok:true, json:async () => out};
    } catch (error) {
      return {ok:false, status:error.status, json:async () => ({error:error.message})};
    }
  };
  t.after(() => w.close());
  w.eval(source);
  if (!guest) await w.TaygaMeetings.open(roomID);
  else await tick();
  if (!autoJoin) return {w, model, el, calls, last, submit};
  el('guest-display-name').value = 'Guest';
  submit();
  await tick();
  assert.equal(el('room').hidden, false, el('status').textContent);
  return {w, model, el, calls, last, pc:model.pcs[0]};
}

test('email guest invitations open the preview directly without asking for a PIN', async t => {
  const {model, el} = await fixture(t, {guest:true, autoJoin:false});
  assert.ok(el('guest-pin-form').hidden);
  assert.ok(!el('preview').hidden && !el('guest-display-name').disabled);
  assert.equal(model.requests.length, 1);
  assert.equal(model.requests[0].path, '/api/v1/vks/guest/' + roomID);
  assert.equal(model.requests[0].headers['X-Tayga-Guest-Invite'], invite);
});

const pinGuest = (t, guestHash = 'guest_pin=' + pinLink) => fixture(t, {guest:true, guestHash, autoJoin:false});

test('PIN guest exchanges a leading-zero code before preview, then still needs admission', async t => {
  const {w, model, el, submit, calls, last} = await pinGuest(t);
  const input = el('guest-pin');
  const url = w.location.href;
  assert.equal(input.type, 'password');
  assert.equal(input.inputMode, 'numeric');
  assert.equal(w.document.activeElement, input);
  assert.ok(el('preview').hidden && el('guest-display-name').disabled);
  assert.notEqual(el('title').textContent, model.room.title);
  input.value = '01234';
  el('guest-pin-submit').click();
  submit();
  assert.equal(model.requests.length, 0);
  const paste = new w.Event('paste', {cancelable:true});
  paste.clipboardData = {getData: () => ' 012 345 '};
  input.dispatchEvent(paste);
  assert.equal(input.value, '012345');
  const pending = Promise.withResolvers();
  model.checkPIN = () => pending.promise;
  el('guest-pin-submit').click();
  el('guest-pin-submit').click();
  assert.equal(input.value, '');
  assert.ok(input.disabled && el('guest-pin-submit').disabled);
  assert.equal(model.requests.length, 1);
  const exchange = model.requests[0];
  assert.equal(exchange.path, '/api/v1/vks/guest-pin/' + roomID);
  assert.equal(exchange.method, 'POST');
  assert.deepEqual(exchange.body, {link:pinLink, pin:'012345'});
  assert.deepEqual({...exchange.headers}, {'Content-Type':'application/json'});
  assert.equal(model.pcs.length + model.local.length, 0);
  pending.resolve({invite});
  await tick();
  assert.equal(model.requests[1].path, '/api/v1/vks/guest/' + roomID);
  assert.ok(el('guest-pin-form').hidden && !el('preview').hidden);
  assert.equal(el('title').textContent, model.room.title);
  assert.equal(w.document.activeElement, el('guest-display-name'));
  model.admission = 'waiting';
  el('guest-display-name').value = 'Visitor';
  submit();
  await tick();
  assert.deepEqual(last('/waiting').body, {name:'Visitor'});
  assert.ok(!el('lobby').hidden);
  assert.equal(calls('/join').length + model.pcs.length + model.local.length, 0);
  el('lobby-cancel').click();
  model.admission = 'admitted';
  submit();
  await tick();
  assert.ok(!el('room').hidden);
  el('leave').click();
  assert.ok(model.requests.every(r => r.credentials === 'omit' && !r.headers.Authorization));
  assert.ok(model.requests.filter(r => r.method !== 'DELETE').every(r => r.cache === 'no-store'));
  assert.ok(model.requests.slice(1).every(r => r.headers['X-Tayga-Guest-Invite'] === invite));
  assert.doesNotMatch(JSON.stringify(model.requests.slice(1)), new RegExp('012345|' + pinLink));
  assert.equal(w.location.href, url);
  assert.equal(w.localStorage.length + w.sessionStorage.length, 0);
  el('guest-reopen').click();
  assert.ok(!el('guest-pin-form').hidden && el('preview').hidden);
  assert.equal(el('guest-display-name').value, '');
  assert.equal(input.value, '');
});

test('invalid PIN, rate limit, failed exchange and expired link never reveal the meeting', async t => {
  const {model, el} = await pinGuest(t);
  for (const [status, key] of [[403,'invalid'], [429,'limit'], [500,'error'], [200,'error'], [404,'expired']]) {
    model.checkPIN = () => {
      if (status === 200) return {invite:'invalid'};
      throw Object.assign(Error('meeting_guest_pin_' + key), {status});
    };
    el('guest-pin').value = '000000';
    el('guest-pin-submit').click();
    await tick();
    assert.equal(el('status').textContent, 'meeting_guest_pin_' + key);
    assert.equal(el('guest-pin').value, '');
    assert.equal(el('guest-pin-form').hidden, status === 404);
    assert.ok(el('preview').hidden && el('guest-display-name').disabled);
    assert.notEqual(el('title').textContent, model.room.title);
  }
  assert.ok(model.requests.every(r => r.path === '/api/v1/vks/guest-pin/' + roomID));
});

test('closing a pending PIN exchange discards late responses, malformed links fail locally', async t => {
  const {model, el} = await pinGuest(t);
  const pending = Promise.withResolvers();
  model.checkPIN = () => pending.promise;
  el('guest-pin').value = '012345';
  el('guest-pin-submit').click();
  el('close').click();
  el('guest-reopen').click();
  pending.resolve({invite});
  await tick();
  assert.equal(model.requests.length, 1);
  assert.ok(!el('guest-pin-form').hidden && !el('guest-pin').disabled);
  for (const hash of ['guest_pin=bad', 'guest_pin=' + pinLink + '&guest=' + invite]) {
    const invalid = await pinGuest(t, hash);
    assert.equal(invalid.model.requests.length, 0);
    assert.equal(invalid.el('status').textContent, 'meeting_not_found');
  }
});

test('500 seats negotiate 100 cameras and keep the shared audio independent of speaker pages', async t => {
  const {w, model, el, calls, last, pc} = await fixture(t);
  const tiles = () => Array.from(el('tiles').children, tile => +tile.dataset.slot);
  assert.deepEqual(pc.tx.map(tx => tx.direction), [...Array(3).fill('sendonly'), ...Array(102).fill('recvonly')]);
  assert.deepEqual(pc.tx.slice(3).map(tx => tx.kind), ['audio', ...Array(101).fill('video')]);
  assert.equal(last('/offer').body.video_windows, 100);
  assert.deepEqual(calls('/state').map(r => r.body.subscriptions), [[], [0,1,3,4,5,6]]);
  assert.deepEqual(tiles(), [2,0,1,3,4,5,6]);
  const mix = el('room').querySelector('audio');
  assert.equal(mix.srcObject.getTracks()[0], pc.tx[3].track);
  assert.equal(el('tiles').querySelector('[data-slot="3"] video').srcObject.getTracks()[0], pc.tx[7].track);
  const previous = el('tiles').querySelector('[data-slot="0"] video');
  el('next').click();
  assert.equal(previous.srcObject, null);
  assert.equal(previous.isConnected, false);
  await tick();
  assert.deepEqual(last('/state').body.subscriptions, [7,8,9,10,11,12]);
  const video = el('tiles').querySelector('[data-slot="7"] video');
  assert.ok(video.hidden);
  video.frame(0, {receiveTime:0});
  assert.ok(video.hidden);
  video.frame(1, {receiveTime:Infinity});
  assert.equal(video.hidden, false);
  el('person').value = 'id499';
  el('person').dispatchEvent(new w.Event('change'));
  await tick();
  assert.deepEqual(last('/state').body.subscriptions, [499]);
  assert.deepEqual(tiles(), [2,499]);
  assert.ok(el('next').disabled);
  model.people[100].screen = true;
  await model.poll();
  el('show-screen').click();
  await tick();
  assert.equal(last('/state').body.subscriptions[0],100);
  assert.equal(el('shares').querySelector('[data-slot="100"] video').srcObject.getTracks()[0], pc.tx[5].track);
  assert.equal(el('tiles').querySelector('.is-selected').dataset.slot, '100');
  assert.equal(el('room').querySelectorAll('audio').length, 1);
  assert.equal(el('room').querySelector('audio'), mix);
});

test('out-of-order page changes and a reused slot never keep the preceding media elements', async t => {
  const {model, el, last} = await fixture(t, {slot:499});
  const delayed = Promise.withResolvers();
  model.responses.push(() => delayed.promise);
  el('next').click();
  el('next').click();
  delayed.resolve({room:model.room, participants:model.people});
  await tick();
  assert.deepEqual(last('/state').body.subscriptions, [12,13,14,15,16,17]);
  const before = el('tiles').querySelector('[data-slot="12"] video');
  model.people[12] = {...model.people[12], id:'other', name:'New participant'};
  await model.poll();
  await tick();
  assert.equal(before.srcObject, null);
  assert.equal(before.isConnected, false);
  const tile = el('tiles').querySelector('[data-slot="12"]');
  assert.match(tile.textContent, /New participant/);
  assert.ok(tile.querySelector('video').hidden);
  assert.equal(el('tiles').children.length, 7);
});

test('guest retains admission, local tracks and identity through SFU loss and a failed offer', async t => {
  const {model, el, calls, last, pc} = await fixture(t, {guest:true});
  for (const id of ['mic','camera','screen']) { el(id).click(); await tick(); }
  const ice = [{urls:['turn:turn.test'], username:'new', credential:'token'}];
  model.responses.push(() => ({reconnect:true, ice_servers:ice}), () => ({reconnect:true, ice_servers:ice}));
  model.offerError = 409;
  pc.connectionState = 'failed';
  pc.onconnectionstatechange();
  await tick();
  assert.ok(last('/state').body.restart);
  assert.equal(model.pcs.length, 2);
  assert.ok(!el('room').hidden);
  await model.poll();
  await tick();
  assert.equal(model.pcs.length, 3);
  assert.equal(calls('/waiting').length, 1);
  assert.equal(calls('/join').length, 1);
  assert.equal(calls('/offer').length, 3);
  assert.ok(calls('/offer').every(r => r.path.endsWith('/participants/session/offer')));
  assert.ok(calls('/state').every(r => r.headers['X-Tayga-Guest-Invite'] === invite &&
    r.headers['X-Tayga-Guest-Session'] === 's'.repeat(43) && r.credentials === 'omit'));
  assert.ok(!model.requests.some(r => r.method === 'DELETE'));
  const replacement = model.pcs.at(-1);
  assert.equal(replacement.options.iceServers, ice);
  assert.equal(model.local.length, 3);
  model.local.forEach((track, i) => {
    assert.equal(replacement.tx[i].sender.track, track);
    assert.ok(!track.stopped);
  });
  assert.equal(last('/state').body.restart, undefined);
  assert.deepEqual(last('/state').body.subscriptions, [0,1,3,4,5,6]);
  el('leave').click();
  assert.ok(model.local.every(track => track.stopped));
  assert.equal(model.requests.filter(r => r.method === 'DELETE').length, 1);
});

test('small meetings and webinars keep the previous SDP and state format', async t => {
  for (const [size, slot, webinar, count] of [[20,2,false,60],[6,0,true,18],[6,-1,true,18]]) {
    const {el, pc, last, model} = await fixture(t, {size,slot,webinar});
    assert.equal(pc.tx.length, count);
    assert.equal(pc.tx.filter(tx => tx.direction === 'sendonly').length, slot < 0 ? 0 : 3);
    assert.deepEqual(last('/state').body, {mic:false,camera:false,screen:false});
    assert.deepEqual(last('/offer').body, {sdp:'test'});
    assert.ok(el('pages').hidden);
    model.speaking = 'id4';
    await model.poll();
    assert.equal(el('tiles').querySelector('.is-speaking').dataset.slot, '4');
  }
});

test('expiry and bounded recovery failures never issue a guest withdrawal or a second join', async t => {
  for (const expired of [true,false]) {
    const {model, el, calls} = await fixture(t, {guest:true});
    const fail = () => { throw Object.assign(Error('meeting_not_found'), {status:410}); };
    model.responses = expired ? [fail] : Array(4).fill(() => ({reconnect:true}));
    await model.poll();
    await tick();
    assert.equal(model.pcs.length, expired ? 1 : 4);
    assert.equal(calls('/join').length, 1);
    assert.ok(!model.requests.some(r => r.method === 'DELETE'));
    assert.equal(model.poll, null);
    assert.ok(el('room').hidden);
  }
});

test('50 and 100 equal video tiles use distinct negotiated cameras, exact pages, and no new offer', async t => {
  const {model, el, pc, calls, last} = await fixture(t, {slot:499});
  const mix = el('room').querySelector('audio');
  const layout = mode => el('layouts').querySelector('[data-layout="'+mode+'"]');
  for (const size of [50,100]) {
    layout(size).click();
    await tick();
    assert.equal(el('tiles').dataset.layout, String(size));
    assert.equal(layout(size).getAttribute('aria-pressed'),'true');
    const slots = Array.from({length:size}, (_,i)=>i);
    assert.deepEqual(last('/state').body.subscriptions, slots);
    const videos = Array.from(el('tiles').querySelectorAll('figure:not([hidden]) video'));
    assert.equal(videos.length, size);
    const tracks = videos.map(video=>video.srcObject.getTracks()[0]);
    assert.equal(new Set(tracks).size, size);
    assert.ok(tracks.includes(pc.tx[4].track));
    assert.ok(tracks.includes(pc.tx[4+size].track));
    assert.ok(!tracks.includes(pc.tx[5].track));
    el('next').click();
    await tick();
    assert.deepEqual(last('/state').body.subscriptions, slots.map(i=>i+size));
    model.speaking = 'id'+(size+12);
    await model.poll();
    assert.equal(el('tiles').querySelector('.is-speaking').dataset.slot, String(size+12));
    assert.ok(!el('tiles').querySelector('.is-featured'));
    assert.equal(el('room').querySelector('audio'), mix);
  }
  assert.equal(calls('/offer').length, 1);
});

test('speaker follows the active session alongside a screen on receiver zero and ignores invalid IDs', async t => {
  const {model, el, last} = await fixture(t);
  model.speaking = 'id431';
  model.people[431].guest = true;
  model.people[433].screen = true;
  await model.poll();
  await tick();
  assert.deepEqual(last('/state').body.subscriptions,[433,431,0,1,3,4]);
  const centered = el('tiles').querySelector('.is-featured.is-speaking');
  assert.equal(centered.dataset.slot,'431');
  assert.match(centered.textContent,/meetings_speaking · Member 431 · meetings_guest_badge/);
  el('next').click();
  await tick();
  assert.deepEqual(last('/state').body.subscriptions,[433,431,5,6,7,8]);
  model.speaking = 'id432';
  await model.poll();
  await tick();
  assert.ok(!centered.isConnected);
  assert.equal(el('tiles').querySelector('.is-featured').dataset.slot,'432');
  model.speaking = 'forged';
  await model.poll();
  await tick();
  assert.ok(el('active').hidden);
  assert.equal(el('tiles').querySelector('.is-speaking'), null);
});

test('organizer assigns ten independent channels to a participant or the room exactly once', async t => {
  const {w, model, el, last, calls} = await fixture(t);
  assert.ok(el('channels').hidden);
  model.manage = true;
  model.people[38].audio_channels = {send:513, listen:0};
  await model.poll();
  assert.ok(!el('channels').hidden);
  const target = el('channel-target');
  const select = id => { target.value = id; target.dispatchEvent(new w.Event('change')); };
  const boxes = direction => Array.from(el('channel-'+direction).querySelectorAll('input'));
  const send = boxes('send');
  const listen = boxes('listen');
  assert.equal(send.length,10);
  assert.equal(listen.length,10);
  assert.ok(el('channel-apply').disabled);
  select('id38');
  assert.deepEqual(send.map(box=>box.checked), [true,false,false,false,false,false,false,false,false,true]);
  assert.ok(listen.every(box=>!box.checked));
  send[0].click(); send[9].click();
  listen.forEach(box=>box.click());
  await model.poll();
  el('channel-apply').click();
  await tick();
  assert.deepEqual(last('/state').body.audio_assignment, {target:'id38',send:0,listen:1023});
  assert.equal(el('channel-notice').textContent,'meetings_channel_saved');
  await model.poll();
  assert.equal(last('/state').body.audio_assignment, undefined);
  select('*');
  send[1].click();
  el('channel-apply').click();
  await tick();
  assert.deepEqual(last('/state').body.audio_assignment, {target:'*',send:3,listen:1});
  assert.ok(calls('/state').every(request=>!request.body.mic));
  assert.equal(model.local.length,0);
  model.manage = false;
  await model.poll();
  assert.ok(el('channels').hidden);
  assert.equal(target.options.length,0);
});

test('queued assignment survives a poll, cannot be replayed after lost response or enabled for guests and webinars', async t => {
  const {w, model, el, calls} = await fixture(t, {size:12});
  model.manage = true;
  await model.poll();
  el('channel-target').value = 'id11';
  el('channel-target').dispatchEvent(new w.Event('change'));
  const delayed = Promise.withResolvers();
  model.responses.push(() => delayed.promise, () => { throw Error('timeout'); });
  const pending = model.poll();
  el('channel-apply').click();
  delayed.resolve({room:model.room, participants:model.people, can_manage_audio:true});
  await pending;
  await tick();
  assert.equal(el('channel-notice').textContent,'meetings_channel_error');
  await model.poll();
  assert.equal(calls('/state').filter(call=>call.body.audio_assignment).length, 1);
  model.pcs[0].connectionState = 'failed';
  el('channel-apply').click();
  await tick();
  assert.ok(calls('/state').at(-1).body.restart);
  assert.equal(calls('/state').at(-1).body.audio_assignment, undefined);
  assert.equal(el('channel-notice').textContent,'meetings_channel_error');
  for (const options of [{guest:true}, {webinar:true,size:6}]) {
    const view = await fixture(t, options);
    view.model.manage = true;
    await view.model.poll();
    assert.ok(view.el('channels').hidden);
  }
});

test('all twenty templates produce different real tile geometry without reopening the peer', async t => {
  const {el, calls, last} = await fixture(t);
  const seen = new Set();
  const chooser = el('templates').children;
  assert.equal(chooser.length, 20);
  for (const button of chooser) {
    button.click();
    await tick();
    const tiles = el('tiles');
    const areas = Array.from(tiles.querySelectorAll('figure:not([hidden])'), tile=>tile.style.gridArea).sort();
    assert.equal(new Set(areas).size, areas.length);
    assert.ok(areas.length > 3 && !areas.includes(''));
    assert.equal(last('/state').body.subscriptions.length, areas.length);
    seen.add([tiles.style.gridTemplateColumns, tiles.style.gridTemplateRows, ...areas].join('|'));
  }
  assert.equal(seen.size, 20);
  assert.equal(calls('/offer').length,1);
});

test('layout edit pins one session, reserves space, centers speakers and persists only geometry', async t => {
  const {model, el, w, last} = await fixture(t);
  model.speaking = 'id333';
  el('templates').children[3].click();
  await tick();
  el('pin').value='id455';
  el('x').value='2'; el('y').value='2'; el('w').value='2'; el('h').value='2';
  el('layout-apply').click();
  await tick();
  const pinned=()=>el('tiles').querySelector('.is-pinned');
  assert.equal(pinned().dataset.slot,'455');
  assert.match(pinned().style.gridArea,/^2\s*\/\s*2\s*\/\s*span 2\s*\/\s*span 2/);
  assert.ok(el('tiles').querySelector('.is-local').hidden);
  assert.equal(el('tiles').querySelector('.is-speaking').dataset.slot,'333');
  el('map').children[1].click();
  el('reserve').click();
  el('layout-apply').click();
  await tick();
  assert.ok(el('tiles').querySelector('.meeting-reserved'));
  el('next').click();
  await tick();
  assert.ok(last('/state').body.subscriptions.includes(455));
  assert.ok(last('/state').body.subscriptions.includes(333));
  assert.equal(pinned().dataset.slot,'455');
  const saved=w.localStorage.getItem('tayga.meeting.layout.v1');
  assert.deepEqual(Object.keys(JSON.parse(saved)).sort(),['cells','center','exclude','pattern']);
  assert.doesNotMatch(saved,/id455|Member|id333|session|token/);
  const restored=await fixture(t,{saved});
  assert.equal(restored.el('tiles').dataset.layout,'custom');
  assert.equal(restored.el('tiles').querySelector('.is-pinned'),null);
  assert.ok(restored.el('tiles').querySelector('.meeting-reserved'));
  el('layout-reset').click();
  await tick();
  assert.equal(w.localStorage.getItem('tayga.meeting.layout.v1'),null);
  assert.equal(el('tiles').dataset.layout,'speaker');
  assert.equal(el('tiles').querySelector('.meeting-reserved'),null);
  assert.equal(el('tiles').style.gridTemplateColumns,'');
});

test('custom layout keeps small-room audio, centers the current speaker and rejects invalid geometry', async t => {
  const {model, el, w, last} = await fixture(t,{size:20,saved:'{"pattern":1,"cells":[[1,2,500,500,0]]}'});
  assert.equal(el('tiles').dataset.layout,'small');
  model.speaking='id19';
  el('templates').children[16].click();
  await tick();
  assert.equal(el('room').querySelectorAll('audio').length,19);
  assert.ok(!last('/state').body.subscriptions);
  assert.match(el('tiles').querySelector('.is-speaking').style.gridArea,/^2\s*\/\s*2\s*\/\s*span 3/);
  el('w').value=900;
  el('layout-apply').click();
  assert.equal(el('layout-notice').textContent,'meetings_layout_invalid');
  el('w').value=3;
  el('exclude').click();
  el('layout-apply').click();
  await tick();
  assert.ok(!el('tiles').querySelector('.is-local').hidden);
  assert.ok(!JSON.parse(w.localStorage.getItem('tayga.meeting.layout.v1')).exclude);
});

test('recording requires explicit notice and moderator, sends start and stop only once and keeps status visible to guests', async t => {
  const {model, el, calls, last} = await fixture(t);
  const id='53421e0e-1111-2222-3333-448765432123';
  assert.ok(el('recorder').hidden);
  model.record={can_record:true};
  await model.poll();
  assert.ok(!el('recorder').hidden);
  assert.ok(el('record-toggle').disabled);
  el('record-layout').value='speaker';
  el('record-screen').value='combined';
  el('record-confirm').click();
  model.record={can_record:true,recording:true,recording_id:id,recording_status:'recording'};
  el('record-toggle').click();
  await tick();
  assert.deepEqual(last('/state').body,{mic:false,camera:false,screen:false,subscriptions:[0,1,3,4,5,6],
    recording_action:'start',recording_layout:'speaker',recording_screen:'combined'});
  assert.ok(!el('recording').hidden);
  assert.ok(el('record-state').textContent.includes(id));
  assert.ok(!el('record-confirm').checked);
  await model.poll();
  assert.equal(last('/state').body.recording_action,undefined);
  model.record={can_record:true,recording:false,recording_status:'processing'};
  el('record-toggle').click();
  await tick();
  assert.equal(last('/state').body.recording_action,'stop');
  assert.equal(last('/state').body.recording_layout,undefined);
  assert.ok(el('recording').hidden);
  assert.equal(el('record-state').textContent,'meetings_record_processing');
  model.record.recording_status='ready';
  await model.poll();
  assert.ok(el('record-toggle').disabled);
  assert.equal(calls('/state').filter(x=>x.body.recording_action).length,2);
  const guest=await fixture(t,{guest:true});
  guest.model.record={recording:true,can_record:true,recording_id:id};
  await guest.model.poll();
  assert.ok(!guest.el('recording').hidden);
  assert.ok(guest.el('recorder').hidden);
  assert.ok(!guest.el('record-state').textContent.includes(id));
});

test('recording archive failure, lost response and media restart do not repeat actions or drop admission', async t => {
  const {model, el, calls, pc, last} = await fixture(t);
  model.record={can_record:true,recording_status:'error'};
  await model.poll();
  assert.equal(el('record-state').textContent,'meetings_record_error');
  el('record-confirm').click();
  model.responses.push(()=>{throw Error('timeout');});
  el('record-toggle').click();
  await tick();
  assert.equal(el('record-state').textContent,'meetings_record_unknown');
  model.record.recording_status='unavailable';
  await model.poll();
  assert.ok(el('record-toggle').disabled);
  assert.equal(el('record-state').textContent,'meetings_record_unavailable');
  model.record.recording=true;
  await model.poll();
  assert.ok(!el('recording').hidden);
  assert.match(el('record-state').textContent,/meetings_record_unavailable/);
  model.record.recording=false;
  model.record.recording_status='';
  await model.poll();
  pc.connectionState='failed';
  el('record-confirm').click();
  el('record-toggle').click();
  await tick();
  assert.ok(last('/state').body.restart);
  assert.equal(calls('/state').filter(x=>x.body.recording_action).length,1);
  assert.ok(!el('room').hidden);
  assert.equal(calls('/join').length,1);
});

test('moderation commands queued in a single poll are delivered separately and once', async t => {
  const {w, model, el, calls} = await fixture(t);
  model.manage = true;
  model.record={can_record:true};
  await model.poll();
  const delayed=Promise.withResolvers();
  model.responses.push(()=>delayed.promise);
  const pending=model.poll();
  el('channel-target').value='id450';
  el('channel-target').dispatchEvent(new w.Event('change'));
  el('channel-apply').click();
  el('record-confirm').click();
  el('record-toggle').click();
  delayed.resolve({room:model.room,participants:model.people,can_manage_audio:true,can_record:true});
  await pending;
  await tick();
  const sent=calls('/state').filter(x=>x.body.recording_action||x.body.audio_assignment);
  assert.deepEqual(sent.map(x=>[x.body.recording_action,x.body.audio_assignment?.target]),
    [['start',undefined],[undefined,'id450']]);
});

test('camera sender adapts one step per interval using loss, CPU, bandwidth, RTT and layout, never controls screen', async t => {
  const {model, el, pc, w}=await fixture(t);
  let now=w.Date.now();
  w.Date.now=()=>now;
  const camera=pc.tx[1].sender;
  const applied=[];
  const out={id:'video',type:'outbound-rtp',kind:'video',transportId:'tx',remoteId:'remote',packetsSent:100,framesEncoded:15,totalEncodeTime:.05};
  const remote={type:'remote-inbound-rtp',fractionLost:0,roundTripTime:.08};
  const pair={type:'candidate-pair',availableOutgoingBitrate:5000000};
  camera.getStats=async()=>new Map([['video',out],['remote',remote],['tx',{selectedCandidatePairId:'pair'}],['pair',pair]]);
  camera.getParameters=()=>({encodings:[{active:true}],transactionId:'seq'});
  camera.setParameters=async p=>{applied.push(p);};
  let screenCalls=0;
  pc.tx[2].sender.getStats=async()=>{screenCalls++;return new Map();};
  pc.tx[2].sender.setParameters=async()=>{screenCalls++;};
  const sample=async()=>{now+=2000;out.packetsSent+=80;await model.poll();await tick();};
  el('screen').click();await tick();
  el('camera').click();await tick();
  assert.equal(applied.at(-1).encodings[0].maxBitrate,600000);
  remote.fractionLost=.12; await sample();
  remote.fractionLost=0;out.qualityLimitationReason='cpu';await sample();
  assert.deepEqual(applied.map(p=>p.encodings[0].maxBitrate), [600000,300000,150000]);
  out.qualityLimitationReason='none';
  el('layouts').querySelector('[data-layout="100"]').click();await tick();
  for(let i=0;i<6;i++)await sample();
  assert.equal(applied.at(-1).encodings[0].maxBitrate,300000);
  el('layouts').querySelector('[data-layout="speaker"]').click();await tick();
  for(let i=0;i<6;i++)await sample();
  assert.equal(applied.at(-1).encodings[0].maxBitrate,1100000);
  pair.availableOutgoingBitrate=180000;await sample();
  assert.equal(applied.at(-1).encodings[0].maxBitrate,600000);
  pair.availableOutgoingBitrate=5000000;remote.roundTripTime=.52;await sample();
  assert.equal(applied.at(-1).encodings[0].maxBitrate,300000);
  assert.ok(applied.every(p=>p.transactionId==='seq'&&p.encodings[0].active));
  assert.equal(screenCalls,0);
  assert.equal(model.local.length,2);
});

const archiveBase = '/api/v1/vks/recordings/'+roomID;
const groupID = '61deafed-0000-4444-9999-0123456789ab';
const partID = '4b8db218-0000-4444-9999-bcc2561397ab';
const recordingPath = archiveBase+'/'+groupID+'/conference.mp4';
const part = (id,number,size=4096) => ({id,group_id:groupID,part:number,started:'2026-12-16T12:00:00Z',
  duration_ms:63000,automatic:true,files:[{name:'conference.mp4',size}]});
const openDetails = async node => {
  node.open=true;
  await new Promise(resolve=>setTimeout(resolve,10));
};
async function roomArchive(t,size=4096) {
  const view=await fixture(t);
  const {el,model}=view;
  model.archive={recordings:[part(groupID,1,size)]};
  model.record={can_record:true};
  await model.poll();
  const panel=el('tools').querySelector('.meeting-archive');
  await openDetails(panel);
  const save=panel.querySelector('.meeting-file button');
  assert.ok(save);
  return {...view,panel,save};
}

test('automatic recording and restored part are visible to everyone but only the owner sees files', async t=>{
  for (const guest of [true,false]) {
    const {w,model,el,calls}=await fixture(t,{guest});
    model.record={recording:true,recording_automatic:true,recording_part:2,can_record:false};
    await model.poll();
    assert.equal(el('recording').textContent,'meetings_record_auto · meetings_part 2');
    assert.ok(!el('recording').hidden);
    assert.ok(!el('tools').querySelector('.meeting-archive'));
    assert.equal(calls(archiveBase).length,0);
    if(guest) {
      assert.equal(w.TaygaMeetings.archive(roomID,'owner'),null);
      continue;
    }
    const first=part(groupID,1), second=part(partID,2);
    first.files.push({name:'screen.mp4',size:8192},{name:'mix.wav',size:20},
      {name:'mic-'+partID+'.wav',size:64},{name:'../../private',size:20},{name:'invalid.html',size:10});
    model.archive={recordings:[second,first,{...first,id:'../unsafe'}],partial:true};
    model.record.can_record=true;
    await model.poll();
    const panel=el('tools').querySelector('.meeting-archive');
    await openDetails(panel);
    assert.match(panel.textContent,/meetings_record_partial/);
    assert.equal(panel.querySelectorAll('.meeting-record-group').length,1);
    assert.match(panel.querySelector('strong').textContent,/meetings_record_auto/);
    assert.deepEqual(Array.from(panel.querySelectorAll('.meeting-record-part > .meta'),node=>node.textContent),
      ['meetings_part 1 · 00:01:03','meetings_part 2 · 00:01:03']);
    assert.equal(panel.querySelectorAll('.meeting-file').length,4);
    await openDetails(panel.querySelector('.meeting-record-mics'));
    assert.equal(panel.querySelectorAll('.meeting-file').length,5);
    assert.doesNotMatch(panel.innerHTML,/private|unsafe|invalid.html|token/);
    assert.equal(el('record-toggle').textContent,'meetings_record_stop');
    el('record-toggle').click();
    await tick();
    assert.equal(calls('/state').at(-1).body.recording_action,'stop');
  }
});

test('only the webinar organizer can start or stop recording, speakers and viewers still see the indicator', async t=>{
  for (const slot of [0, 1, -1]) {
    const {el,model,calls,last}=await fixture(t,{size:6,webinar:true,slot});
    model.record={can_record:slot === 0,recording:true,recording_automatic:true,recording_part:2,recording_speech:true};
    await model.poll();
    assert.equal(el('recording').textContent,'meetings_record_auto · meetings_speech · meetings_part 2');
    assert.ok(!el('recording').hidden);
    if(slot !== 0) {
      assert.ok(el('recorder').hidden);
      assert.ok(!el('tools').querySelector('.meeting-archive'));
      assert.equal(calls(archiveBase).length,0);
      el('record-toggle').click();
      assert.ok(!calls('/state').some(req=>req.body.recording_action));
      continue;
    }
    assert.ok(!el('recorder').hidden);
    assert.equal(el('recorder').querySelector('summary').textContent,'meetings_record_webinar');
    assert.equal(el('record-toggle').textContent,'meetings_record_stop');
    model.record={can_record:true,recording_status:'ready'};
    el('record-toggle').click();
    await tick();
    assert.equal(last('/state').body.recording_action,'stop');
    assert.ok(el('record-toggle').disabled);
    el('record-confirm').click();
    el('record-toggle').click();
    await tick();
    assert.equal(last('/state').body.recording_action,'start');
    assert.equal(calls('/state').filter(x=>x.body.recording_action).length,2);
  }
});

test('webinar archives show verified and pending copies per part, with AAC, WAV and safe downloads',async t=>{
  const {w,model,el,calls}=await fixture(t,{size:6,slot:0,webinar:true});
  const first=part(groupID,1), second=part(partID,2);
  first.replica='verified';
  second.replica='pending';
  const mic='mic-'+partID+'.m4a';
  first.files.push({name:'mix.m4a',size:10},{name:mic,size:12},
    {name:'minutes.txt',size:16},{name:'transcript.txt',size:28},{name:'../minutes.txt',size:4},{name:'mic-../unsafe.m4a',size:1},{name:'mix.m4a?token=1',size:1},{name:mic+'.wav',size:1});
  second.files.push({name:'mix.wav',size:13});
  model.archive={recordings:[second,first]};
  model.record={can_record:true};
  await model.poll();
  const panel=el('tools').querySelector('.meeting-archive');
  await openDetails(panel);
  const parts=panel.querySelectorAll('.meeting-record-part');
  assert.equal(parts.length,2);
  assert.match(parts[0].textContent,/meetings_replica_verified/);
  assert.match(parts[1].textContent,/meetings_replica_pending/);
  await openDetails(panel.querySelector('.meeting-record-mics'));
  const files=Array.from(panel.querySelectorAll('.meeting-file'),n=>n.querySelector('span').title);
  assert.deepEqual(files,['conference.mp4','minutes.txt','transcript.txt','mix.m4a',mic,'conference.mp4','mix.wav']);
  assert.match(parts[0].textContent,/M4A · 12 B/);
  assert.doesNotMatch(panel.innerHTML,/unsafe|token/);
  const links=[];
  w.HTMLAnchorElement.prototype.click=function(){links.push(this.pathname);};
  for(const name of ['mix.m4a',mic,'minutes.txt','transcript.txt']) {
    const row=parts[0].querySelector('span[title="'+name+'"]').parentElement;
    row.querySelector('button').click();
    await tick();
  }
  const paths=['mix.m4a',mic,'minutes.txt','transcript.txt'].map(name=>archiveBase+'/'+groupID+'/'+name);
  assert.deepEqual(links,paths);
  assert.deepEqual(calls('/ticket').map(x=>x.path),paths.map(path=>path+'/ticket'));
});

test('Gomon is opt-in per meeting, separate from webinars and native archives',async t=>{
  const {w,el,model}=await fixture(t);
  el('leave').click();
  w.mailImageText=ru=>ru;
  w.directoryButton=(label,fn)=>{const b=w.document.createElement('button');b.textContent=label;b.onclick=fn;return b;};
  w.eval(fs.readFileSync(path.join(root,'frontend/src/vks.js'),'utf8'));
  model.list={provider:'tayga_sfu',gomon_available:true,meetings:[{provider:'gomon',title:'Pilot',room:roomID,owner_id:'owner'}]};
  await w.refreshVKS();
  const g=w.$('vks-gomon'), field=w.$('vks-gomon-field'), webinar=w.$('vks-webinar');
  assert.equal(field.classList.contains('hidden'),false);
  assert.equal(g.checked,false);
  model.list.gomon_default_for_web=true;
  await w.refreshVKS();
  assert.ok(g.checked);
  g.click();
  await w.refreshVKS();
  assert.equal(g.checked,false,'keep opt-out on refresh');
  assert.equal(w.$('vks-meetings').querySelector('.meeting-archive'),null);
  g.click();
  webinar.click();
  assert.ok(webinar.checked && !g.checked);
  g.click();
  assert.ok(!webinar.checked && g.checked);
  model.list.gomon_sso=true;
  await w.refreshVKS();
  assert.match(field.textContent,/вход через Тайгу/);
  let launch;
  w.open=(url,where,features)=>{launch={url,where,features};};
  w.$('vks-meetings').querySelector('button').click();
  assert.deepEqual(launch,{url:'https://meeting.test/?app=vks&room='+roomID+'&join=1',where:'_blank',features:'noopener,noreferrer'});
  model.list.gomon_available=false;
  await w.refreshVKS();
  assert.ok(!g.checked && field.classList.contains('hidden'));
  const link='https://meet.example.test/abc-defg-hjk';
  w.api=async()=>({provider:'gomon',join_url:link});
  await w.joinVKS(roomID);
  const a=w.$('vks-conference').querySelector('a');
  assert.equal(a.href,link);
  assert.equal(a.rel,'noopener noreferrer');
  w.api=async()=>({provider:'gomon',join_url:link+'?lang=ru#ticket=example'});
  for(const mode of ['light','dark']){
    w.document.documentElement.dataset.colorMode=mode;
    await w.joinVKS(roomID);
    assert.equal(w.$('vks-conference').querySelector('a').href,link+'?lang=ru&theme='+mode+'#ticket=example');
  }
});

test('recordings after leaving are lazy, scoped to native owned rooms and webinars and reset on logout',async t=>{
  const {w,el,model,calls}=await fixture(t);
  el('leave').click();
  w.mailImageText=ru=>ru;
  w.directoryButton=(label,fn)=>{const button=w.document.createElement('button');button.textContent=label;button.onclick=fn;return button;};
  w.eval(fs.readFileSync(path.join(root,'frontend/src/vks.js'),'utf8'));
  const owned={room:roomID,title:'Room',owner_id:'owner'};
  model.list={provider:'tayga_sfu',meetings:[owned,{...owned,owner_id:'other'},{...owned,webinar:true},{...owned,room:'../other'},{...owned,webinar:true,owner_id:'other'}]};
  model.archive={recordings:[]};
  await w.refreshVKS();
  assert.ok(!w.$('vks-meetings').querySelector('.meeting-archive'));
  w.$('vks-history').click();
  const list=w.$('vks-archive');
  assert.deepEqual(Array.from(list.children,n=>Boolean(n.querySelector('.meeting-archive'))),[true,false,true,false,false]);
  assert.equal(calls(archiveBase).length,0);
  const panel=list.children[2].querySelector('.meeting-archive');
  await openDetails(panel);
  assert.match(panel.textContent,/meetings_record_empty/);
  model.archive={recordings:[part(groupID,1)]};
  panel.querySelector('button').click();
  await tick();
  assert.ok(panel.querySelector('.meeting-file'));
  assert.equal(calls(archiveBase).length,2);
  assert.equal(calls('/join').length,1);
  w.dispatchEvent(new w.Event('tms-products-session-ended'));
  assert.ok(!list.querySelector('.meeting-archive'));
});

test('browser fallback requests a same-origin cookie ticket and links only to the clean file path',async t=>{
  const {w,save,last}=await roomArchive(t);
  const links=[];
  w.HTMLAnchorElement.prototype.click=function(){links.push([this.href,this.download,this.referrerPolicy]);};
  save.click();
  await tick();
  const ticket=last('/ticket');
  assert.equal(ticket.path,recordingPath+'/ticket');
  assert.equal(ticket.method,'POST');
  assert.equal(ticket.credentials,'same-origin');
  assert.equal(ticket.redirect,'error');
  assert.equal(ticket.body,undefined);
  assert.equal(links.length,1);
  assert.equal(links[0][0],'https://meeting.test'+recordingPath);
  assert.equal(links[0][2],'no-referrer');
  assert.doesNotMatch(JSON.stringify(links),/token|Bearer|ticket|\?/);
  w.state.me.id='another';
  save.click();await tick();
  assert.equal(links.length,1);
});

function writerFixture(w) {
  const file={bytes:0,writes:0,ends:0,aborts:0};
  w.showSaveFilePicker=async()=>({async createWritable(){return {
    async write(chunk){file.bytes+=chunk.byteLength;file.writes++;},
    async close(){file.ends++;},async abort(){file.aborts++;},
  };}});
  return file;
}
function byteResponse(start,end,total,bodyLength=end-start+1) {
  return new Response(new Uint8Array(bodyLength),{status:206,headers:{
    'Content-Length':String(end-start+1),'Content-Range':'bytes '+start+'-'+end+'/'+total,
  }});
}

test('large recording streams in checked 16 MiB ranges, refreshes Bearer and continues after leaving',async t=>{
  const span=16*1024*1024,total=span+7;
  const {w,el,save}=await roomArchive(t,total);
  const file=writerFixture(w), requests=[];
  const gate=Promise.withResolvers();
  w.refreshAccessToken=async()=>{w.state.tokens.access_token='fresh';return true;};
  w.fetch=async(path,opts)=>{
    if(opts.method==='DELETE')return {};
    requests.push({path,opts});
    if(requests.length===1)return new Response('',{status:401});
    if(requests.length===2){await gate.promise;return byteResponse(0,span-1,total);}
    assert.equal(file.bytes,span);
    return byteResponse(span,total-1,total);
  };
  save.click();await tick();
  assert.ok(!el('transfers').hidden);
  el('leave').click();
  assert.ok(!w.$('vks-transfers').hidden);
  gate.resolve();
  await tick();
  assert.deepEqual(file,{bytes:total,writes:2,ends:1,aborts:0});
  assert.deepEqual(requests.map(r=>r.opts.headers.Range),['bytes=0-16777215','bytes=0-16777215','bytes=16777216-16777222']);
  assert.deepEqual(requests.map(r=>r.opts.headers.Authorization),['Bearer token','Bearer fresh','Bearer fresh']);
  assert.ok(requests.every(r=>r.path===recordingPath&&r.opts.redirect==='error'&&r.opts.credentials==='omit'));
  assert.ok(w.$('vks-transfers').hidden);
});

test('changed account, cancellation, wrong ranges and truncated bytes never commit a recording',async t=>{
  for(const mode of ['session','logout','cancel','range','truncated']){
    const {w,el,save}=await roomArchive(t,20);
    const file=writerFixture(w);
    const pending=Promise.withResolvers();
    w.fetch=async()=>pending.promise;
    save.click();await tick();
    if(mode==='session') w.state.me.id='another';
    if(mode==='logout') w.dispatchEvent(new w.Event('tms-products-session-ended'));
    if(mode==='cancel') el('transfers').querySelector('button').click();
    pending.resolve(mode==='range'?byteResponse(1,20,20):byteResponse(0,19,20,mode==='truncated'?17:20));
    await tick();
    assert.equal(file.ends,0,mode);
    assert.equal(file.aborts,1,mode);
    assert.ok(el('transfers').hidden);
  }
});

test('personal captions opt in, isolate languages, restore on SFU loss and clear on denial or leave', async t => {
  const {pc, model, el} = await fixture(t,{guest:true,captions:true});
  const receive = (dc,event) => dc.onmessage({data:JSON.stringify(event)});
  const dc = pc.caption;
  assert.equal(dc.label,'tayga-captions-v1');
  receive(dc,{state:'off'});
  assert.deepEqual(dc.sent,[]);
  const pick = el('caption-language');
  assert.deepEqual(Array.from(pick.options,o=>o.value),['off','ru','en','zh','ar']);
  pick.value='ar';
  pick.onchange();
  assert.deepEqual(dc.sent,['ar']);
  receive(dc,{state:'ready',lang:'ar',active:true});
  receive(dc,{lang:'en',text:'not selected'});
  const line=el('caption-line');
  assert.ok(line.hidden);
  receive(dc,{lang:'ar',text:'مرحبا <img src=x>'});
  assert.equal(line.dir,'rtl');
  assert.equal(line.textContent,'مرحبا <img src=x>');
  assert.equal(line.childElementCount,0);
  assert.ok(!line.hidden);
  model.responses.push(()=>({reconnect:true, ice_servers:[]}));
  pc.connectionState='failed';
  pc.onconnectionstatechange();
  await tick();
  assert.equal(line.textContent,'');
  assert.equal(dc.readyState,'closed');
  const next=model.pcs.at(-1).caption;
  receive(next,{state:'off'});
  assert.deepEqual(next.sent,['ar']);
  receive(next,{state:'ready',lang:'ar'});
  receive(next,{lang:'ar',text:'مرحبا'});
  receive(next,{state:'denied'});
  receive(next,{lang:'ar',text:'late'});
  assert.equal(el('caption-line').textContent,'');
  assert.equal(el('caption-language').value,'off');
  el('leave').click();
  assert.equal(next.readyState,'closed');
  assert.equal(el('caption-line'),null);
});

test('live transcript binds final phrases to participants, handles summaries and clears when the floor is revoked',async t=>{
  const {pc,el}=await fixture(t,{captions:true});
  const dc=pc.caption;
  const receive = event=>dc.onmessage({data:JSON.stringify(event)});
  receive({state:'off'});
  const panel=el('live-transcript');
  panel.ownerDocument.querySelector('.meeting-transcript-toggle').click();
  assert.deepEqual(dc.sent,['ru']);
  assert.ok(!panel.hidden);
  receive({state:'ready',lang:'ru'});
  receive({lang:'ru',speaker:'id1',ms:2000,text:'Проверяем'});
  assert.equal(panel.querySelectorAll('li').length,0);
  receive({lang:'ru',speaker:'id1',ms:2000,text:'Проверяем <script>',final:true});
  receive({lang:'ru',speaker:'id3',ms:3500,text:'Согласовали.',final:true});
  receive({lang:'en',speaker:'id3',text:'foreign',final:true});
  receive({lang:'ru',summary:'Решение <img src=x>'});
  assert.equal(panel.querySelectorAll('li').length,2);
  assert.match(panel.querySelector('li').textContent,/00:00:02 · Member 1/);
  assert.match(panel.textContent,/Member 3/);
  assert.match(panel.textContent,/Решение/);
  assert.equal(panel.querySelector('script,img'),null);
  receive({state:'denied'});
  assert.ok(panel.hidden);
  assert.doesNotMatch(panel.textContent,/Решение|Согласовали/);
});

test('overlapping captions expire per microphone, preserve recovery notices and clear on language change', async t => {
  const {pc,el} = await fixture(t,{size:4,captions:true});
  const line = el('caption-line'), select = el('caption-language'), panel = el('live-transcript');
  const w = line.ownerDocument.defaultView;
  const timers = new Map();
  let now = 0, serial = 0;
  w.setTimeout = (fn, delay) => {
    timers.set(++serial, {fn, deadline:now+delay});
    return serial;
  };
  w.clearTimeout = id => timers.delete(id);
  const advance = ms => {
    now += ms;
    for (const [id,timer] of timers) {
      if (timer.deadline > now) continue;
      timers.delete(id);
      timer.fn();
    }
  };
  const receive = event => pc.caption.onmessage({data:JSON.stringify({lang:'ru',...event})});
  const texts = () => Array.from(line.querySelectorAll('.meeting-caption-text'), node => node.textContent);
  const status = select.parentNode.querySelector('small');
  receive({state:'loading'});
  assert.equal(status.textContent,'meetings_captions_loading');
  receive({state:'ready',active:true});
  receive({speaker:'id1',text:'Один',final:true});
  receive({speaker:'id2',text:'Черновик'});
  receive({speaker:'id3',text:'Три'});
  assert.deepEqual(texts(),['Один','Черновик','Три']);
  assert.deepEqual(Array.from(line.querySelectorAll('bdi'),node=>node.textContent),['Member 1','Member 2','Member 3']);
  advance(1000);
  receive({state:'loading',active:true});
  assert.equal(status.textContent,'meetings_captions_recovering');
  receive({state:'ready',active:true});
  assert.equal(status.textContent,'meetings_captions_live');
  receive({text:'Восстановлено',final:true});
  receive({speaker:'id2',voice:1,text:'Два',final:true});
  assert.deepEqual(texts(),['Один','Два','Три']);
  assert.equal(panel.querySelectorAll('li').length,3);
  advance(3500);
  assert.deepEqual(texts(),['Два','Три']);
  assert.match(line.textContent,/Восстановлено/);
  advance(1000);
  assert.deepEqual(texts(),['Три']);
  assert.doesNotMatch(line.textContent,/Восстановлено/);
  advance(1000);
  assert.ok(line.hidden);
  for (const speaker of ['id1','id2','id3']) receive({speaker,text:'Позже'});
  select.value='en';
  select.onchange();
  assert.ok(line.hidden);
  assert.equal(timers.size,0);
  assert.equal(panel.querySelectorAll('li').length,3);
  receive({speaker:'id2',text:'Опоздало'});
  assert.ok(line.hidden);
  receive({speaker:'id2',lang:'en',text:'Hello'});
  assert.deepEqual(texts(),['Hello']);
  select.value='off';
  select.onchange();
  assert.equal(timers.size,0);
  assert.equal(line.textContent,'');
  assert.equal(panel.querySelectorAll('li').length,0);
});

test('live view keeps status in fullscreen, closes tools first and restores the viewport on exit', async t => {
  const {w,el} = await fixture(t,{guest:true,size:3,slot:0});
  const viewport = w.document.querySelector('meta[name=viewport]');
  assert.match(viewport.content,/viewport-fit=cover/);
  assert.ok(el('dialog').classList.contains('meeting-live'));
  assert.ok(el('room').contains(el('status')) && el('room').contains(el('title')));
  assert.equal(el('tiles').dataset.count, '3');
  el('fullscreen').click();
  assert.equal(el('fullscreen').getAttribute('aria-pressed'),'true');
  el('more').click();
  assert.equal(el('more').getAttribute('aria-expanded'),'true');
  assert.equal(el('drawer').hidden,false);
  el('dialog').dispatchEvent(new w.Event('cancel',{cancelable:true}));
  assert.equal(el('drawer').hidden,true);
  assert.equal(el('fullscreen').getAttribute('aria-pressed'),'true');
  assert.equal(w.document.activeElement,el('more'));
  el('leave').click();
  assert.ok(!el('dialog').open && !el('dialog').classList.contains('meeting-live'));
  assert.equal(viewport.content,'width=device-width, initial-scale=1');
  assert.equal(el('fullscreen').getAttribute('aria-pressed'),'false');
  assert.ok(!el('room').contains(el('status')));
});

test('preview snow does not override the live theme, and guests can hide it locally',async t=>{
  const {w,el,model,last}=await fixture(t,{guest:true,size:2,slot:0});
  assert.equal(el('room').dataset.effect,'off');
  assert.ok(el('effect-field').hidden && el('effect-visible').hidden);
  const local=w.document.querySelector('.meeting-winter-toggle');
  const old=w.document.documentElement.dataset.meetingWinter;
  local.click();
  assert.notEqual(w.document.documentElement.dataset.meetingWinter,old);
  assert.equal(el('room').dataset.effect,'off');
  model.room.effect='autumn';
  await model.poll();
  await tick();
  assert.equal(el('room').dataset.effect,'autumn');
  assert.ok(!el('effect-visible').hidden);
  const count=model.requests.length;
  el('effect-visible').click();
  assert.equal(model.requests.length,count);
  assert.equal(el('room').dataset.effect,'off');
  el('effect').value='summer';
  el('effect').dispatchEvent(new w.Event('change'));
  model.room.effect='spring';
  await model.poll();
  await tick();
  assert.ok(!last('/state').body.effect);
  assert.equal(el('room').dataset.effect,'off');
  el('effect-visible').click();
  assert.equal(el('room').dataset.effect,'spring');
  assert.equal(model.local.length,0);
});
test('organizer can change all seasons, clear the effect and leave without carrying over the theme',async t=>{
  const {w,el,model,last}=await fixture(t,{size:2,slot:0});
  const report=()=>({participants:model.people,room:model.room,can_manage_effects:true});
  model.responses.push(report);
  await model.poll();
  await tick();
  assert.ok(!el('effect-field').hidden);
  for(const name of ['winter','spring','summer','autumn','off','spring']){
    model.room.effect=name;
    model.responses.push(report);
    el('effect').value=name;
    el('effect').dispatchEvent(new w.Event('change'));
    await tick();
    assert.equal(last('/state').body.effect,name);
    assert.equal(el('room').dataset.effect,name);
    assert.equal(el('effect-visible').hidden,name==='off');
    assert.ok(!el('effect').disabled);
  }
  el('leave').click();
  assert.equal(el('room').dataset.effect,'off');
  assert.ok(el('effect-field').hidden);
});

test('speaker outline follows the participant, clears on departure and ignores stale IDs', async t => {
  const {el,model} = await fixture(t,{size:3,slot:0});
  const speakers = () => [...el('tiles').querySelectorAll('.is-speaking')].map(e=>e.dataset.slot);
  for (const id of [1,2]) {
    model.speaking = 'id'+id;
    await model.poll();
    assert.deepEqual(speakers(),[String(id)]);
    assert.ok(el('active').textContent.includes('Member '+id));
  }
  model.people.pop();
  await model.poll();
  assert.deepEqual(speakers(),[]);
  assert.equal(el('tiles').dataset.count,'2');
  assert.ok(el('active').hidden);
});

test('direct PIN goes straight from name to call without requesting mic or camera',async t=>{
  const {model,el,submit,calls}=await pinGuest(t);
  model.room.direct_entry=true;
  model.checkPIN=()=>({invite});
  el('guest-pin').value='012345';
  el('guest-pin-submit').click();
  await tick();
  assert.equal(el('join').textContent,'meetings_join');
  el('guest-display-name').value='Visitor';
  submit();
  assert.ok(el('lobby').hidden);
  await tick();
  assert.equal(calls('/waiting').length,1);
  assert.ok(!el('room').hidden && el('lobby').hidden && el('audio').hidden);
  assert.equal(model.local.length,0);
});
for (const size of [20,500]) test('entry primes playback before guest admission and releases fallback audio '+size,async t=>{
  const {w,model,el,submit}=await fixture(t,{guest:true,autoJoin:false,size});
  let resumed=0,connected=0,closed=0;
  w.AudioContext=class {
    async resume(){this.state='running';resumed++}
    createMediaStreamSource(stream){
      assert.equal(stream.getTracks()[0].kind,'audio');
      return {connect(){connected++},disconnect(){connected--}};
    }
    async close(){closed++}
  };
  w.HTMLMediaElement.prototype.play=async()=>{throw new w.DOMException('blocked','NotAllowedError')};
  el('guest-display-name').value='Guest';
  model.admission='waiting';
  submit();
  assert.equal(resumed,1);
  await tick();
  el('lobby-cancel').click();
  assert.equal(closed,1);
  model.admission='admitted';
  submit();
  await tick();
  assert.equal(connected,size===20?19:1);
  assert.ok(el('audio').hidden);
  assert.equal(model.local.length,0);
  el('leave').click();
  assert.equal(connected,0);
  assert.equal(closed,2);
});
test('native audio can still be retried if both playback mechanisms are unavailable',async t=>{
  const {w,el,submit}=await fixture(t,{autoJoin:false});
  w.HTMLMediaElement.prototype.play=async()=>{throw new w.DOMException('blocked','NotAllowedError')};
  submit();
  await tick();
  assert.equal(el('audio').hidden,false);
  let retried=0;
  w.HTMLMediaElement.prototype.play=async()=>{retried++};
  el('audio').click();
  await tick();
  assert.ok(el('audio').hidden && retried===1);
});
