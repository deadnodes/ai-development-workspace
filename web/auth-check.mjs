import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {JSDOM} from 'jsdom';

const dom=new JSDOM(fs.readFileSync(new URL('./static/index.html',import.meta.url),'utf8'),{url:'https://control.example.test/',runScripts:'outside-only',pretendToBeVisual:true});
const {window}=dom,{document}=window,ctx=dom.getInternalVMContext();
const run=source=>vm.runInContext(source,ctx);
window.fetch=()=>new Promise(()=>{});window.setInterval=()=>0;
window.HTMLDialogElement.prototype.showModal=function(){this.open=true;};
window.HTMLDialogElement.prototype.close=function(){this.open=false;};
for(const file of ['app','external','flow','library','workspace','live'])run(fs.readFileSync(new URL(`./static/${file}.js`,import.meta.url),'utf8'));
window.sessionStorage.setItem('rc-token','old-manual-token');
window.fetch=async()=>({status:404});await run('loadIdentity()');
assert.equal(run('authMode'),'local');assert.equal(run('browserToken()'),'old-manual-token');
const principal={id:'human/<name>',kind:'human',role:'operator',products:['p'],permissions:['read','write']};
window.fetch=async()=>({ok:true,status:200,json:async()=>({auth_mode:'oidc',principal,csrf_token:'csrf-secret'})});
await run('loadIdentity()');
assert.equal(run('authMode'),'oidc');assert.equal(run('browserToken()'),null);assert.equal(window.sessionStorage.getItem('rc-token'),null);
assert.equal(document.querySelector('#identity').textContent,'human/<name>');
let sent;
window.fetch=async(path,options)=>{sent={path,options};return {ok:true,status:200,json:async()=>({id:'ok'})};};
await run("request('/api/commands',{action:'record_decision'})");
assert.equal(sent.options.credentials,'same-origin');assert.equal(sent.options.headers['X-CSRF-Token'],'csrf-secret');assert.equal(sent.options.headers.Authorization,undefined);
// Account screen shows server-derived identity and revocable independent agents,
// with escaped text and no manual credential field.
window.fetch=async()=>({ok:true,status:200,json:async()=>({agents:[{id:'a',name:'<img src=x onerror=alert(1)>',products:['p'],permissions:['read']}]})});
await run('showAccount()');
assert.equal(document.querySelector('#input-token'),null);assert.equal(document.querySelector('#account-agents img'),null);assert.ok(document.querySelector('[data-revoke-agent="a"]'));
run('closeDialog()');
// API expiry removes old protected state and presents an actual sign-in link.
run("state={products:[{id:'p',name:'Private'}]};productID='p';currentForm=null;refreshInFlight=0;");
window.fetch=async()=>({ok:false,status:401,json:async()=>({error:'unauthorized'})});
await assert.rejects(run("request('/api/state')"),/Sign in/);
assert.equal(run('authExpired'),true);assert.equal(run('Object.keys(state).length'),0);assert.ok(document.querySelector('#main a[href="/auth/login"]'));
assert.equal(run('canPollLive()'),false);
// Polling expiry takes the same path rather than retaining sensitive stale UI.
run("authExpired=false;authPrincipal={id:'human/test'};state={products:[{id:'p'}]};refreshInFlight=0;currentForm=null;liveMutations=0;");
document.activeElement?.blur();await run('pollLive()');
assert.equal(run('authExpired'),true);assert.equal(run('Object.keys(state).length'),0);assert.ok(document.querySelector('#notice a[href="/auth/login"]'));
// /auth/me itself can require login, without redirect loops or token fallback.
run("authExpired=false;");window.fetch=async()=>({ok:false,status:401,json:async()=>({auth_mode:'oidc',error:'unauthorized'})});
await run('loadIdentity()');assert.equal(run('authExpired'),true);assert.equal(run('browserToken()'),null);
// OIDC administrators must not request builtin-only user endpoints.
run("authExpired=false;authMode='oidc';authPrincipal={id:'human/oidc-admin',role:'admin',products:['p'],permissions:['read','admin']};");let oidcPaths=[];
window.fetch=async(path)=>{oidcPaths.push(path);return {ok:true,status:200,json:async()=>({agents:[]})};};
await run('showAccount()');assert.ok(!oidcPaths.includes('/auth/users'));assert.equal(document.querySelector('#form-error').textContent,'');run('closeDialog()');
// Builtin shares cookie-only sign-in behavior and exposes the admin user tools.
window.sessionStorage.setItem('rc-token','must-not-be-used');
let accountUsers=[{id:'human/u1',name:'<b>Member</b>',role:'member',products:['p'],permissions:['read']},{id:'human/u2',name:'Admin',role:'admin',products:['p'],permissions:['read','admin']}];
window.fetch=async(path)=>path==='/auth/me'?({ok:true,status:200,json:async()=>({auth_mode:'builtin',principal:{...principal,role:'admin',products:['*']},csrf_token:'builtin-csrf'})}):({ok:true,status:200,json:async()=>path==='/auth/agents'?{agents:[]}:{users:accountUsers}});
await run('loadIdentity()');assert.equal(run('authMode'),'builtin');assert.equal(run('browserToken()'),null);assert.equal(window.sessionStorage.getItem('rc-token'),null);
await run('showAccount()');assert.ok(document.querySelector('#account-users'));assert.match(document.querySelector('#fields').textContent,/Users/);assert.equal(document.querySelector('#account-users b'),null);assert.equal(document.querySelectorAll('#fields input').length,0);assert.equal(document.querySelector('#new-key').textContent,'Create API key');assert.equal(document.querySelector('[data-user-key]').textContent,'Issue sign-in key');assert.equal(fs.readFileSync(new URL('./static/app.js',import.meta.url),'utf8').includes('prompt('),false);
for(const file of ['live.js','worker-history.js','external.js'])assert.match(fs.readFileSync(new URL(`./static/${file}`,import.meta.url),'utf8'),/authMode==='oidc'\|\|authMode==='builtin'/);
async function submitOnce(path, openForm, payload, responseValue) {
 let count=0,resolvePost,captured;
 window.fetch=(url,options={})=>{
  if(url===path&&options.method==='POST'){count++;captured=JSON.parse(options.body);return new Promise(resolve=>{resolvePost=resolve;});}
  return Promise.resolve({ok:true,status:200,json:async()=>url==='/auth/agents'?{agents:[]}:{users:accountUsers}});
 };
 const trigger=openForm();const save=document.querySelector('#save');
 if(payload)payload();
 const pending=save.onclick();assert.equal(save.disabled,true);assert.equal(trigger.disabled,true);
 await save.onclick();assert.equal(count,1,'duplicate click must not send a second request');
 resolvePost({ok:true,status:201,json:async()=>responseValue});await pending;
 assert.equal(count,1);assert.equal(trigger.disabled,false);
 return captured;
}
const signInBody=await submitOnce('/auth/keys',()=>{const b=document.querySelector('[data-user-key="human/u2"]');b.click();document.querySelector('#key-name').value='admin login';return b;},null,{token:'issued-admin-key'});
assert.equal(signInBody.sign_in,true);assert.ok(signInBody.permissions.includes('admin'));assert.equal(document.querySelector('#issued-token').readOnly,true);
run('closeDialog()');await run('showAccount()');
const userBody=await submitOnce('/auth/users',()=>{const b=document.querySelector('#new-user');b.click();document.querySelector('#user-name').value='new member';return b;},()=>{document.querySelector('#user-products').value='p';},{id:'human/u3'});
assert.equal(userBody.name,'new member');
await run('showAccount()');
const apiBody=await submitOnce('/auth/keys',()=>{const b=document.querySelector('#new-key');b.click();document.querySelector('#key-name').value='agent';return b;},null,{token:'one-time-secret'});
assert.equal(apiBody.name,'agent');assert.equal(document.querySelector('#issued-token').readOnly,true);
assert.equal(document.querySelector('#save').type,'button');
run('closeDialog()');window.fetch=async()=>({ok:false,status:401,json:async()=>({auth_mode:'builtin',error:'unauthorized'})});
await assert.rejects(run("request('/api/state')"),/Sign in/);assert.equal(run('authExpired'),true);assert.ok(document.querySelector('#main a[href="/auth/login"]'));
dom.window.close();
console.log('Browser auth checks passed: local fallback, OIDC and builtin cookie identity/CSRF, escaped agent/user account, API/poll expiry and sign-in recovery.');
