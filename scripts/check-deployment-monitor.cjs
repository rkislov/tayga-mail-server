const fs=require('node:fs'),vm=require('node:vm'),assert=require('node:assert/strict');
const source=fs.readFileSync('frontend/src/app.js','utf8'),start=source.indexOf('function renderDeployment('),end=source.indexOf('async function refreshMonitor()',start);
const root={};const context={$:()=>root,mailImageText:ru=>ru,escapeHtml:s=>String(s).replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))};vm.createContext(context);vm.runInContext(source.slice(start,end),context);
context.renderDeployment({mode:'cluster',available:true,total:4,up:3,nodes:[{id:'<img onerror=alert(1)>',role:'backend',hostname:'vm-1',state:'ready',services:[{name:'smtp',state:'listening'},{name:'files',state:'standby'}]}]});
assert.match(root.innerHTML,/Всего серверов: 4/);assert.match(root.innerHTML,/Резерв/);assert.match(root.innerHTML,/&lt;img/);assert.doesNotMatch(root.innerHTML,/<img /);
context.renderDeployment({mode:'cluster',available:false});assert.match(root.innerHTML,/временно недоступна/);assert.doesNotMatch(root.innerHTML,/vm-1/);
context.renderDeployment({mode:'standalone',available:true,total:1,up:1,nodes:[]});assert.match(root.innerHTML,/Standalone/);
context.renderDeployment(null);assert.equal(root.hidden,true);assert.equal(root.innerHTML,'');console.log('Deployment monitoring: modes, service states, error handling, escaping and role visibility — OK');
