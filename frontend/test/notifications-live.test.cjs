const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function fixture() {
  const streams = [], timers = new Map();
  class Stream {
    static CLOSED = 2;
    readyState = Stream.CLOSED;
    constructor(url) { this.url = url; streams.push(this); }
    close() { this.closed = true; }
    addEventListener(name, fn) { this[name] = fn; }
  }
  const ctx = vm.createContext({
    URL, location:{href:'https://mail.example.test/'}, videoInviteRoom:()=>false,
    EventSource:Stream, state:{tokens:{access_token:'example'}},
    fetch:async()=>({ok:true,status:200}),
    setTimeout(fn,delay) { timers.set(fn,delay); return fn; },
    clearTimeout(id) { timers.delete(id); },
  });
  const app = fs.readFileSync(path.join(__dirname,'../src/app.js'),'utf8');
  vm.runInContext(app.slice(app.indexOf('const notifyState ='),app.indexOf('function showToast('))+
    app.slice(app.indexOf('function startNotifyLive('),app.indexOf('let pushStatus =')),ctx);
  ctx.startNotifyLive();
  return {ctx, streams, timers};
}

test('repeatedly closed notification streams back off, resume from cursor and cancel on logout',async()=>{
  const {ctx,streams,timers} = fixture();
  for (const delay of [1000,2000,4000,8000,16000,30000,30000]) {
    const current = streams.at(-1);
    await current.onerror();
    await current.onerror();
    assert.equal(timers.size,1);
    const [[retry,ms]] = timers;
    assert.equal(ms,delay);
    timers.delete(retry);
    retry();
    assert.ok(current.closed);
  }
  streams.at(-1).ready({lastEventId:'123'});
  await streams.at(-1).onerror();
  const [[retry,ms]] = timers;
  assert.equal(ms,1000);
  timers.delete(retry);
  retry();
  assert.match(streams.at(-1).url,/last_event_id=123/);
  await streams.at(-1).onerror();
  ctx.stopNotifyLive();
  assert.equal(timers.size,0);
  assert.ok(streams.at(-1).closed);
});

test('native notification reconnect and a later login cannot start a second stream',async()=>{
  const {ctx,streams,timers} = fixture();
  streams[0].readyState = 0;
  await streams[0].onerror();
  assert.equal(timers.size,0);
  streams[0].readyState = 2;
  await streams[0].onerror();
  const [[retry]] = timers;
  ctx.state.tokens = {access_token:'other'};
  retry();
  assert.equal(streams.length,1);
});
