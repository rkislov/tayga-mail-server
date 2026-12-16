const {test} = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const {JSDOM} = require("jsdom");

const read = file => fs.readFileSync(path.join(__dirname, file), "utf8");
const index = read("../../internal/frontend/dist/index.html");
const section = index.slice(index.indexOf('<section id="app-backups"'), index.indexOf('<section id="app-sessions"'));
const app = read("../src/app.js");
const helpers = ["fmtBytes", "setMsg"].map(name => {
  const start = app.indexOf("function " + name + "(");
  return app.slice(start, app.indexOf("\n}", start) + 2);
}).join("\n");
const tick = () => new Promise(resolve => setImmediate(resolve));
const base = "/api/v1/admin/backups";
const created = {
  id:"example-id", started_at:"2026-12-19T22:00:00Z", finished_at:"2026-12-19T22:01:00Z",
  target:"disk", kind:"create", trigger:"manual", state:"ok", verified:true, can_verify:true, bytes:2**30
};

function fixture(t) {
  const dom = new JSDOM('<select id="lang-select"></select>' + section, {url:"https://demo.test/", runScripts:"outside-only"});
  const w = dom.window;
  t.after(() => w.close());
  w.$ = id => w.document.getElementById(id);
  w.$("app-backups").classList.remove("hidden");
  w.state = {me:{id:"actor", is_admin:true, is_global_admin:true}, tokens:{access_token:"test"}};
  w.data = {
    available:true, driver:"postgres", running:false,
    targets:[{id:"local",name:"Local",kind:"local"}, {id:"disk",name:"<img src=x>",kind:"mounted"}],
    minimum:{keep_last:3, keep_days:5},
    schedule:{enabled:false, target:"local", frequency:"daily", weekday:1, time:"03:00", timezone:"UTC",
      keep_last:5, keep_days:10, rotate:false},
    history:[{...created}]
  };
  w.calls = [];
  w.api = async (url, opts) => {
    opts._guard();
    if (url === base) {
      assert.equal(opts.cache, "no-store");
      return structuredClone(w.data);
    }
    const body = JSON.parse(opts.body);
    w.calls.push([url, opts.method, body]);
    if (url === base + "/schedule") w.data.schedule = body;
    return {ok:true};
  };
  w.setTimeout = (fn, delay) => { w.poll = fn; w.delay = delay; };
  w.eval(read("../src/i18n.js") + '\napplyLang("ru");\n' + helpers + '\n' +
    'const mailImageText = (ru, en) => lang === "en" ? en : ru;\n' + read("../src/admin-backups.js"));
  w.fields = w.$("backup-form").elements;
  w.edit = (name, value) => {
    const field = w.fields[name];
    if (typeof value === "boolean") field.checked = value;
    else field.value = value;
    field.dispatchEvent(new w.Event("input", {bubbles:true}));
  };
  return w;
}

test("only global admins load the center; tenant export survives loss of access, including late replies", async t => {
  const w = fixture(t);
  let resolve, requests = 0, guard;
  w.api = (_, opts) => new Promise(done => {requests++; resolve = done; guard = opts._guard;});
  w.state.me.is_global_admin = false;
  await w.TaygaBackups.sync();
  assert.equal(requests, 0);
  assert.ok(w.$("backup-center").hidden);
  assert.equal(w.$("btn-backup-mail").closest("[hidden]"), null);
  assert.equal(w.$("btn-restore").closest("[hidden]"), null);
  w.state.me.is_global_admin = true;
  const pending = w.TaygaBackups.sync();
  w.state.me = {...w.state.me, id:"other", is_global_admin:false};
  w.TaygaBackups.sync();
  assert.throws(guard, /Session ended/);
  resolve(w.data);
  await pending;
  assert.equal(requests, 1);
  assert.ok(w.$("backup-center").hidden);
  assert.equal(w.$("backup-history").textContent, "");
  assert.equal(w.$("backup-target").options.length, 0);
});

test("run and restore test send only the selected server IDs and lock duplicate actions while running", async t => {
  const w = fixture(t);
  await w.TaygaBackups.sync();
  assert.match(w.$("backup-scope").textContent, /PostgreSQL/);
  assert.match(w.$("backup-history").textContent, /<img src=x>1.00 GiB/);
  assert.equal(w.document.querySelector("img"), null);
  const target = w.$("backup-target");
  target.value = "disk";
  w.data.running = true;
  w.data.history.unshift({...created, id:"b", state:"running", can_verify:false, verified:false, finished_at:null});
  w.$("backup-run").click();
  w.$("backup-run").click();
  await tick();
  assert.equal(w.delay, 3000);
  assert.match(w.$("backup-status").textContent, /Выполняется/);
  assert.ok(w.$("backup-run").disabled);
  assert.ok(w.$("backup-history").querySelector("button").disabled);
  w.data.history[0].state = "failed";
  w.data.history[0].error = "verification";
  w.data.running = false;
  await w.poll();
  assert.equal(w.delay, 30000);
  assert.match(w.$("backup-history").textContent, /Не удалось проверить восстановление/);
  const button = w.$("backup-history").querySelector("button");
  button.click();
  await tick();
  assert.deepEqual(w.calls, [[base+"/run","POST",{target:"disk"}], [base+"/verify","POST",{id:created.id}]]);
  w.$("app-backups").classList.add("hidden");
  w.TaygaBackups.sync();
  button.click();
  await w.poll();
  assert.equal(w.calls.length, 2);
  assert.equal(w.$("backup-history").textContent, "");
});

test("schedule respects server limits, weekly Sunday, local wall time, opt-in retention and unsaved edits", async t => {
  const w = fixture(t);
  await w.TaygaBackups.sync();
  assert.equal(w.fields.rotate.checked, false);
  assert.ok(w.$("backup-settings").disabled);
  w.edit("enabled", true);
  w.edit("target", "disk");
  w.edit("frequency", "weekly");
  w.edit("weekday", "0");
  w.edit("time", "03:00");
  w.edit("timezone", "Invalid/Zone");
  w.$("backup-save").click();
  assert.ok(w.fields.timezone.validity.customError);
  w.edit("timezone", "Asia/Yekaterinburg");
  w.edit("rotate", true);
  w.edit("keep_days", 4);
  w.edit("keep_last", 2);
  w.$("backup-save").click();
  assert.ok(w.fields.keep_days.validity.rangeUnderflow);
  assert.ok(w.fields.keep_last.validity.rangeUnderflow);
  assert.deepEqual(w.calls, []);
  w.edit("keep_last", 9);
  w.edit("keep_days", 45);
  w.data.history = [];
  await w.poll();
  assert.equal(w.fields.keep_days.value, "45");
  assert.equal(w.$("backup-target").value, "local");
  w.data.next_run = "2026-12-19T22:00:00Z";
  w.$("backup-save").click();
  await tick();
  assert.deepEqual(w.calls, [[base+"/schedule", "PUT", {enabled:true,target:"disk",frequency:"weekly",
    weekday:0,time:"03:00",timezone:"Asia/Yekaterinburg",rotate:true,keep_last:9,keep_days:45}]]);
  assert.match(w.$("backup-next").textContent, /20.+03:00 · Asia\/Yekaterinburg/);
  assert.equal(w.$("backup-save").disabled, true);
  w.edit("enabled", false);
  assert.equal(w.fields.rotate.checked, false);
  w.$("backup-revert").click();
  assert.equal(w.fields.rotate.checked, true);
  w.edit("enabled", false);
  w.$("backup-save").click();
  await tick();
  assert.equal(w.data.schedule.enabled, false);
  assert.equal(w.data.schedule.rotate, false);
});

test("unavailable storage keeps history readable and allows stopping an existing schedule", async t => {
  const w = fixture(t);
  Object.assign(w.data, {available:false, reason:"not_configured", targets:[]});
  w.data.schedule.enabled = true;
  w.data.history = [{...created, kind:"rotate", removed:2}, {...created, state:"interrupted", error:"interrupted"}];
  await w.TaygaBackups.sync();
  assert.match(w.$("backup-alert").textContent, /хранилище/);
  assert.match(w.$("backup-history").textContent, /Удалено копий · 2/);
  assert.match(w.$("backup-history").textContent, /Прервано/);
  assert.equal(w.$("backup-history").querySelector("button"), null);
  assert.ok(w.$("backup-run").disabled);
  w.edit("enabled", false);
  w.$("backup-save").click();
  await tick();
  assert.equal(w.calls[0][2].enabled, false);
  assert.equal(w.$("backup-actions").hidden, true);
  assert.equal(w.$("btn-backup").closest("[hidden]"), null);
});

test("polling and language changes keep drafts; errors are safe and a 403 clears the view", async t => {
  const w = fixture(t);
  w.data.history = Array.from({length:7}, (_, i) => ({...created, id:String(i)}));
  await w.TaygaBackups.sync();
  w.edit("enabled", true);
  w.edit("timezone", "Europe/Moscow");
  w.eval('applyLang("en")');
  w.$("lang-select").dispatchEvent(new w.Event("change"));
  assert.equal(w.fields.timezone.value, "Europe/Moscow");
  assert.match(w.$("backup-history").textContent, /Test restore again/);
  assert.equal(w.$("backup-history").children.length, 5);
  w.$("backup-more").click();
  assert.equal(w.$("backup-history").children.length, 7);
  const original = w.api;
  w.api = async (url, opts) => {
    if (url === base) return original(url, opts);
    throw Object.assign(Error("sensitive path"), {status:409});
  };
  w.$("backup-save").click();
  await tick();
  assert.match(w.$("backup-schedule-msg").textContent, /in progress/);
  assert.equal(w.fields.timezone.value, "Europe/Moscow");
  w.api = async () => { throw Error("sensitive path"); };
  await w.poll();
  assert.ok(w.$("backup-run").disabled);
  assert.match(w.$("backup-alert").textContent, /Refresh/);
  assert.doesNotMatch(w.$("backup-center").textContent, /sensitive/);
  w.api = async () => { throw Object.assign(Error("Forbidden"), {status:403}); };
  await w.poll();
  assert.ok(w.$("backup-center").hidden);
  assert.equal(w.$("backup-history").textContent, "");
});
