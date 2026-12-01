const fs=require('node:fs');const vm=require('node:vm');const assert=require('node:assert/strict');
const source=fs.readFileSync('frontend/src/app.js','utf8');const begin=source.indexOf('function startNotifyLive() {');const end=source.indexOf('\nlet webPushEnabled',begin);
const streams=[],toasts=[];let mailRefreshes=0;
const context={navigator:{},location:{href:'https://tms.test/'},URL,state:{tokens:{access_token:'test-token'}},notifyState:{es:null,seen:new Set()},EventSource:class{constructor(url){this.url=url;this.handlers={};streams.push(this)}addEventListener(name,fn){this.handlers[name]=fn}close(){}},$:id=>({classList:{contains:()=>id!=='app-mail'}}),showToast:event=>toasts.push(event),refreshMail:()=>mailRefreshes++,refreshCalendar:()=>{},refreshFiles:()=>{},refreshTasks:()=>{},stopNotifyLive:()=>{context.notifyState.es=null}};
vm.createContext(context);vm.runInContext(source.slice(begin,end),context);context.startNotifyLive();
const one=streams[0];one.handlers.ready({lastEventId:'17'});one.handlers.notify({lastEventId:'18',data:JSON.stringify({id:'committed-event',kind:'mail'})});one.handlers.notify({data:JSON.stringify({id:'committed-event',kind:'mail'})});assert.equal(toasts.length,1);
one.handlers.reset();assert.equal(mailRefreshes,1);
context.state.tokens.access_token="rotated-token";context.startNotifyLive();assert.equal(new URL(streams[1].url,"https://tms.test").searchParams.get("last_event_id"),"18");assert.equal(new URL(streams[1].url,"https://tms.test").searchParams.get("access_token"),"rotated-token");one.handlers.notify({data:JSON.stringify({id:'stale-account-event'})});one.handlers.reset();assert.equal(toasts.length,1);assert.equal(mailRefreshes,1);
console.log('Notification replay: deduplication, retention resync and stale stream isolation — OK');

(async()=>{
 context.localStorage={setItem(){}};
 context.state.tokens.refresh_token='refresh-before-reconnect';
 context.fetch=async path=>path==='/api/v1/auth/token'?{ok:true,text:async()=>JSON.stringify({access_token:'fresh-access',refresh_token:'fresh-refresh'})}:{status:401};
 const refreshBegin=source.indexOf('let tokenRefreshPromise = null;');const refreshEnd=source.indexOf('\nasync function api(',refreshBegin);
 vm.runInContext(source.slice(refreshBegin,refreshEnd),context);
 await streams[1].onerror();
 assert.equal(context.state.tokens.access_token,'fresh-access');
 const resumed=new URL(streams.at(-1).url,'https://tms.test');assert.equal(resumed.searchParams.get('last_event_id'),'18');assert.equal(resumed.searchParams.get('access_token'),'fresh-access');
 let resolveRefresh;
 context.fetch=()=>new Promise(resolve=>{resolveRefresh=resolve});
 const pending=context.refreshAccessToken();context.state.tokens=null;context.notifyState.es=null;
 resolveRefresh({ok:true,text:async()=>JSON.stringify({access_token:'stale-access',refresh_token:'stale-refresh'})});
 assert.equal(await pending,false);assert.equal(context.state.tokens,null);
 console.log('Notification authentication: refresh resumes cursor; logout rejects stale response — OK');
})().catch(error=>{console.error(error);process.exitCode=1});
