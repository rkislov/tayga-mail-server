const {test}=require("node:test");
const assert=require("node:assert/strict");
const fs=require("node:fs");
const path=require("node:path");
const {JSDOM}=require("jsdom");
const read=file=>fs.readFileSync(path.join(__dirname,file),"utf8");
const app=read("../src/app.js");
const start=app.indexOf("function completeWebLogin(");
const end=app.indexOf('  api("/api/v1/auth/certificate")',start);
const login=app.slice(start,app.lastIndexOf("if (certificateLogin",end));
const settle=()=>new Promise(resolve=>setImmediate(resolve));

for (const enabled of [true,false]) {
 test("Corporate sign-in enabled="+enabled,async t=>{
  const dom=new JSDOM(read("../../internal/frontend/dist/index.html"),{url:"https://mail.corp.test/",runScripts:"outside-only"});
  const w=dom.window;
  t.after(()=>w.close());
  const $=id=>w.document.getElementById(id);
  const calls=[];
  let view;
  Object.assign(w,{$,state:{},persistentPWA:false,show:id=>{view=id;},setMsg:()=>{},renderMfaMethods:()=>{},
   api:async url=>{calls.push(url);return {kerberos:true,saml:true};},
   fetch:async(url,options)=>{
    calls.push(url);
    if(url.endsWith("/enabled"))return {ok:true,json:async()=>({enabled})};
    assert.equal(options.headers["X-Tayga-SSO"],"1");
    assert.equal(options.body,undefined);
    return {ok:true,json:async()=>({mfa_required:true,challenge:"test",email:"alice@corp.test"})};
   }});
  w.eval(login);
  await settle();
  const buttons=()=>Array.from($("form-login").querySelectorAll(".actions + .actions button"));
  assert.equal(buttons().length,enabled?1:0);
  if(!enabled)return;
  $("email").value="alice@CORP.test";
  $("password").value="test-only";
  buttons()[0].click();await settle();
  assert.deepEqual(buttons().map(b=>b.textContent),["Kerberos","SAML 2.0"]);
  buttons()[0].click();await settle();
  assert.deepEqual(calls,["/api/v1/auth/corporate/enabled","/api/v1/auth/corporate/corp.test/options","/api/v1/auth/corporate/corp.test/kerberos"]);
  assert.equal($("password").value,"");
  assert.equal(view,"view-mfa");
  assert.equal(w.state.challenge,"test");
 });
}
