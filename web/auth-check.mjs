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
// OIDC administrators see people, while members do not request that endpoint.
run("authExpired=false;authMode='oidc';authPrincipal={id:'human/oidc-admin',kind:'human',role:'admin',products:['p'],permissions:['read','admin']};");let oidcPaths=[],oidcEnable;
const oidcUsers=[{id:'human/oidc-admin',role:'admin',last_sign_in:'2027-01-01T00:00:00Z'},
 {id:'human/<member>',name:'<img src=x onerror=alert(1)>',role:'member',disabled_at:'2027-01-01T00:00:00Z',no_access_at:'2027-01-01T00:00:00Z'},
 {id:'human/active',role:'member'}];
window.fetch=async(path,options={})=>{oidcPaths.push(path);if(path==='/auth/users/enable')oidcEnable=JSON.parse(options.body);return {ok:true,status:200,json:async()=>path==='/auth/agents'?{agents:[{id:'agent/<bad>',name:'<img src=x onerror=alert(1)>',owner:'human/<member>',status:'owner_sign_in_required',stops_at:'2027-01-02T00:00:00Z',products:['p'],permissions:['read']},{id:'agent/active',name:'Active agent',owner:'human/oidc-admin',status:'active',stops_at:'2027-01-03T00:00:00Z',products:['p'],permissions:['read']},{id:'agent/revoked',name:'Retired agent',status:'revoked',revoked_at:'2027-01-01T00:00:00Z',stops_at:'2027-01-04T00:00:00Z',products:['p'],permissions:['read']}],owner_max_idle_seconds:0}:path==='/auth/users'?{users:oidcUsers}:{ok:true}};};
await run('showAccount()');assert.ok(oidcPaths.includes('/auth/users'));assert.match(document.querySelector('#fields').textContent,/People/);
assert.equal(document.querySelector('#fields img'),null);assert.match(document.querySelector('#account-agents').textContent,/Owner must sign in/);
const agentRows=[...document.querySelectorAll('#account-agents .row')];
assert.equal(agentRows.length,3);
assert.doesNotMatch(agentRows[0].textContent,/Stops on /);
assert.match(agentRows[1].textContent,/\(you\).*Stops on .* unless you sign in again/);
assert.doesNotMatch(agentRows[2].textContent,/Stops on /);
assert.equal((agentRows[2].textContent.match(/Revoked/g)||[]).length,1);
assert.match(document.querySelector('#account-agents').textContent,/Owner: human\/<member>/);
assert.match(document.querySelector('#account-agents').textContent,/No sign-in limit is set/);
assert.equal(document.querySelector('[data-disable-user="human/oidc-admin"]'),null);
assert.ok(document.querySelector('[data-enable-user="human/<member>"]'));
assert.match(document.querySelector('#account-users').textContent,/Has not signed in since the update/);
assert.match(document.querySelectorAll('#account-users .row')[0].textContent,/human\/oidc-admin \(you\)/);assert.equal((document.querySelector('#account-users').textContent.match(/\(you\)/g)||[]).length,1);
assert.match(document.querySelector('#account-users').textContent,/Disabled/);assert.match(document.querySelector('#account-users').textContent,/No access/);
assert.match(document.querySelector('#account-users').innerHTML,/Disabled<\/span> <span>No access<\/span> <button/);
const successfulAccountFetch=window.fetch;
for(const [selector,path] of [['[data-enable-user="human/<member>"]','/auth/users/enable'],['[data-disable-user="human/active"]','/auth/users/disable'],['[data-revoke-agent="agent/active"]','/auth/agents/revoke']]){
 let refused=0;window.fetch=async(url,options)=>{if(url===path){refused++;return {ok:false,status:403,json:async()=>({error:'Access refused'})};}return successfulAccountFetch(url,options);};
 document.querySelector('#form-error').textContent='';await document.querySelector(selector).onclick();
 assert.equal(refused,1);assert.equal(document.querySelector('#form-error').textContent,'Access refused');
}
window.fetch=successfulAccountFetch;
await document.querySelector('[data-enable-user="human/<member>"]').onclick();assert.deepEqual(oidcEnable,{id:'human/<member>'});
run("state={products:[{id:'p',name:'Private product'},{id:'q',name:'Other product'}]};authPrincipal={id:'human/oidc-admin',kind:'human',role:'admin',products:['*'],permissions:['admin']};");
oidcUsers[2].products_assigned=true;oidcUsers[2].products=['p','unknown'];
let productBody;window.fetch=async(path,options={})=>{if(path==='/auth/users/products')productBody=JSON.parse(options.body);return successfulAccountFetch(path,options);};
await run('showAccount()');assert.match(document.querySelector('#account-users').textContent,/Private product/);
for(const [mode,want] of [['only',{id:'human/active',products:['p','unknown']}],['all',{id:'human/active',products:['*']}],['default',{id:'human/active',use_default:true}]]){
 document.querySelector('[data-products-user="human/active"]').click();
 assert.match(document.querySelector('#products-choices').textContent,/Private product.*p/);
 assert.ok(document.querySelector('[data-product-choice][value="unknown"]').checked);
 document.querySelector(`[name="products-mode"][value="${mode}"]`).click();
 if(mode==='only'){assert.equal(document.querySelector('#products-none').hidden,true);for(const c of document.querySelectorAll('[data-product-choice]'))c.checked=false;document.querySelector('[data-product-choice]').dispatchEvent(new window.Event('change'));assert.equal(document.querySelector('#products-none').hidden,false);for(const c of document.querySelectorAll('[data-product-choice]'))c.checked=['p','unknown'].includes(c.value);}
 await document.querySelector('#save').onclick();assert.deepEqual(productBody,want);run('closeDialog()');
}
document.querySelector('[data-products-user="human/active"]').click();document.querySelector('[name="products-mode"][value="only"]').click();for(const c of document.querySelectorAll('[data-product-choice]'))c.checked=false;
await document.querySelector('#save').onclick();assert.deepEqual(productBody,{id:'human/active',products:[]});run('closeDialog()');
run("authPrincipal={id:'human/oidc-admin',kind:'human',role:'admin',products:['p'],permissions:['admin']};");await run('showAccount()');document.querySelector('[data-products-user="human/active"]').click();assert.equal(document.querySelector('[name="products-mode"][value="all"]'),null);run('closeDialog()');
run('closeDialog()');
run("authPrincipal={id:'human/member',kind:'human',role:'member',products:['p'],permissions:['read']};");oidcPaths=[];
await run('showAccount()');assert.ok(!oidcPaths.includes('/auth/users'));assert.ok(!oidcPaths.includes('/auth/changes'));run('closeDialog()');
// Class rules such as .hint set display, so without this rule hidden notes stay visible.
assert.match(fs.readFileSync(new URL('./static/style.css',import.meta.url),'utf8'),/\[hidden\]\{display:none!important\}/);
// Service agents have their own administrator section and a handover choice before disablement.
run("authPrincipal={id:'human/oidc-admin',kind:'human',role:'admin',products:['p'],permissions:['read','admin']};authMode='oidc';authExpired=false;");
const soon=new Date(Date.now()+2*86400000).toISOString(),later=new Date(Date.now()+30*86400000).toISOString();
const servicePeople=[{id:'human/oidc-admin',kind:'account',role:'admin',living:true},{id:'human/active',kind:'account',name:'Responsible',role:'member',living:true},{id:'human/next',kind:'account',name:'Next owner',role:'member',living:true}];
const serviceRows=[
 {id:'agent/later',name:'Later',service:true,purpose:'Scheduled export',owner:'human/active',status:'active',stops_at:later,products:['p']},
 {id:'agent/soon',name:'Soon',service:true,purpose:'<img src=x onerror=alert(1)>',owner:'human/active',status:'active',stops_at:soon,products:['p']},
 {id:'agent/stopped',name:'<svg onload=alert(1)>',service:true,purpose:'Stopped export',owner:'human/active',status:'owner_disabled',owner_living:false,stopped_at:soon,products:['p']},
 {id:'agent/personal',name:'Personal',owner:'human/oidc-admin',status:'active',products:['p']}
];
const serviceCalls=[];
window.fetch=async(path,options={})=>{
 const body=options.body?JSON.parse(options.body):null;serviceCalls.push({path,body});
 return {ok:true,status:200,json:async()=>path==='/auth/agents'?{agents:serviceRows,owner_max_idle_seconds:30*86400}:path==='/auth/users'?{users:servicePeople}:path==='/auth/agents/transfer'&&body?.preview?{products:['p'],permissions:['read'],private_products:2}:path==='/auth/changes'?{changes:[]}:{ok:true}};
};
await run('showAccount()');
assert.equal(document.querySelector('#fields img'),null);assert.equal(document.querySelector('#fields svg'),null);
assert.equal(document.querySelectorAll('#account-agents .row').length,1);assert.equal(document.querySelectorAll('#orphan-agents .row').length,0);
assert.deepEqual([...document.querySelectorAll('#service-agents .row')].map(x=>x.querySelector('strong').textContent),['<svg onload=alert(1)>','Soon','Later']);
assert.match(document.querySelector('#service-agents').textContent,/Stopped on .*: Owner disabled/);assert.match(document.querySelectorAll('#service-agents .row')[1].textContent,/Stops soon: .* unless the responsible person signs in/);assert.match(document.querySelectorAll('#service-agents .row')[2].textContent,/Stops on /);
assert.ok(document.querySelector('[data-service-revoke="agent/soon"]'));assert.ok(document.querySelector('[data-transfer-agent="agent/soon"]'));
document.querySelector('[data-disable-user="human/active"]').click();
assert.match(document.querySelector('#fields').textContent,/stop.*at once.*Hand them over first/s);
assert.equal(document.querySelector('#fields img'),null);assert.equal(serviceCalls.filter(x=>x.path==='/auth/users/disable').length,0);
document.querySelector('[data-disable-handover="agent/soon"]').click();
assert.equal(document.querySelector('[name="transfer-to"][value="human/active"]'),null);
document.querySelector('[name="transfer-to"][value="human/next"]').click();await document.querySelector('#save').onclick();
assert.match(document.querySelector('#fields').textContent,/Private Products that name this agent: 2/);
assert.match(document.querySelector('#fields').textContent,/does not inherit their private Products/);
await document.querySelector('#save').onclick();
assert.deepEqual(serviceCalls.filter(x=>x.path==='/auth/agents/transfer').at(-1).body,{id:'agent/soon',to:'human/next',preview:false});
document.querySelector('[data-disable-user="human/active"]').click();await document.querySelector('#save').onclick();
assert.deepEqual(serviceCalls.filter(x=>x.path==='/auth/users/disable').at(-1).body,{id:'human/active'});
run("authPrincipal={id:'human/active',kind:'human',role:'member',products:['p'],permissions:['read']};");
window.fetch=async(path)=>({ok:true,status:200,json:async()=>path==='/auth/agents'?{agents:[serviceRows[1]]}:{ok:true}});
await run('showAccount()');assert.equal(document.querySelector('#service-agents'),null);
assert.match(document.querySelector('#account-agents').textContent,/Service agent.*<img src=x onerror=alert\(1\)>/s);
assert.equal(document.querySelector('#account-agents img'),null);assert.ok(document.querySelector('[data-revoke-agent="agent/soon"]'));
run('closeDialog()');
// Link and transfer require a preview of the selected pair and render all server text as text.
run("authPrincipal={id:'human/current-account',kind:'human',role:'admin',products:['*'],permissions:['admin']};authMode='oidc';authExpired=false;");
const linkPerson='human/abcdefgh',sameAccount='human/'+'x'.repeat(43),otherAccount='human/'+'y'.repeat(43);
const linkedAccount='human/'+'z'.repeat(43);
const linkUsers=[
 {id:linkPerson,kind:'builtin',name:'<img src=x onerror=alert(1)>',email:'shared@example.test',role:'member',products:['p'],products_assigned:true,permissions:['read'],living:false},
 {id:'human/admin',kind:'builtin',role:'member',products:[],permissions:['read'],living:false},
 {id:otherAccount,kind:'account',name:'Other',provider:'Google',email:'other@example.test',last_sign_in:'2027-01-01T00:00:00Z',living:true},
 {id:sameAccount,kind:'account',name:'Other',email:'shared@example.test',last_sign_in:'2027-01-02T00:00:00Z',living:true},
 {id:'human/linked-old',kind:'builtin',name:'Already linked',stops_at_after_unlink:'2999-01-01T00:00:00Z',linked_account:{id:linkedAccount,name:'Linked',email:'linked@example.test'},living:true}
];
const linkAgent={id:'agent/orphan',name:'<script>alert(1)</script>',owner:linkPerson,owner_living:false,status:'owner_sign_in_required',products:['p'],permissions:['read']};
let linkCalls=[],linkRefusal=false,transferRefusal=false;
window.fetch=async(path,options={})=>{
 const body=options.body?JSON.parse(options.body):null;
 linkCalls.push({path,body});
 if(path==='/auth/people/link'&&body?.preview){if(linkRefusal)return {ok:false,status:403,json:async()=>({error:'outside_your_products'})};return {ok:true,status:200,json:async()=>({person:{id:linkPerson,name:'<b>Old</b>'},account:{id:body.account,name:'<img src=x onerror=alert(1)>',email:'shared@example.test'},role:'admin',products:['p'],permissions:['read','admin'],disabled:true,agents:[{id:'agent/orphan',name:'<svg onload=alert(1)>',from:'person',status:'owner_disabled'}],private_products:{person:null,account:2}})};}
 if(path==='/auth/agents/transfer'&&body?.preview)return transferRefusal?{ok:false,status:409,json:async()=>({error:'owner_is_living'})}:{ok:true,status:200,json:async()=>({products:['p'],permissions:['read']})};
 if(path==='/auth/agents')return {ok:true,status:200,json:async()=>({agents:[linkAgent,{id:'agent/night',name:'Night <b>build</b>',service:true,purpose:'Build',owner:'human/linked-old',owner_living:true,status:'active',products:['p']}]})};
 if(path==='/auth/users')return {ok:true,status:200,json:async()=>({users:linkUsers})};
 if(path==='/auth/changes')return {ok:true,status:200,json:async()=>({changes:[{id:4,at:'2027-01-03T00:00:00Z',by_id:'human/emergency-admin',action:'emergency_sign_in',details:{session_end:'2027-01-03T01:00:00Z'}},{id:3,at:'2027-01-02T23:00:00Z',by_id:'human/emergency-admin',action:'emergency_sign_in_refused',details:{}},{id:2,at:'2027-01-02T00:00:00Z',by_id:sameAccount,action:'link',details:{account:sameAccount,person:linkPerson}},{id:1,at:'2027-01-01T00:00:00Z',by_id:otherAccount,action:'revoke',details:{id:'agent/<bad>'}}]})};
 if(path==='/auth/names')return {ok:true,status:200,json:async()=>({names:{}})};
 return {ok:true,status:200,json:async()=>({ok:true})};
};
await run('showAccount()');
assert.match(document.querySelector('#account-users').textContent,/Builtin administrator/);assert.match(document.querySelector('#account-users').textContent,/Last sign-in: [^·]+ · Google/);
assert.match(document.querySelector('#account-users').textContent,/No account/);
assert.ok(document.querySelector(`[data-unlink-account="${linkedAccount}"]`));
assert.equal(document.querySelector('#account-users img'),null);
assert.ok(document.querySelector('[data-transfer-agent="agent/orphan"]'));
assert.equal(document.querySelector('#account-agents script'),null);
assert.equal(document.querySelector('#account-changes img'),null);
assert.match(document.querySelector('#account-changes').textContent,/Emergency sign-in.*Session ends at .*Emergency sign-in refused.*invalid emergency token/s);
assert.match(document.querySelector('#account-changes').textContent,/link.*revoke/s);
document.querySelector(`[data-link-person="${linkPerson}"]`).click();
let radios=[...document.querySelectorAll('[name="link-account"]')];
assert.equal(radios.length,2);assert.equal(radios.some(r=>r.checked),false);
assert.ok(radios.every(r=>r.closest('.check-label')));
assert.equal(radios[0].value,sameAccount);assert.match(radios[0].parentElement.textContent,/same email/);
await document.querySelector('#save').onclick();assert.equal(document.querySelector('#form-error').textContent,'Choose an account.');
assert.equal(linkCalls.filter(x=>x.path==='/auth/people/link').length,0);
radios[0].click();linkRefusal=true;await document.querySelector('#save').onclick();
assert.equal(document.querySelector('#form-error').textContent,'outside_your_products');
assert.equal(linkCalls.filter(x=>x.path==='/auth/people/link'&&!x.body.preview).length,0);
linkRefusal=false;await document.querySelector('#save').onclick();
assert.equal(document.querySelector('#fields img'),null);assert.equal(document.querySelector('#fields svg'),null);
assert.match(document.querySelector('#fields').textContent,/keeps the old ID/);
assert.match(document.querySelector('#fields').textContent,/person unknown; account 2/);
assert.match(document.querySelector('#fields').textContent,/stays disabled/);assert.match(document.querySelector('#fields').textContent,/Link first, then work/);
await document.querySelector('#save').onclick();
assert.deepEqual(linkCalls.filter(x=>x.path==='/auth/people/link').at(-1).body,{account:sameAccount,person:linkPerson,preview:false});
document.querySelector(`[data-unlink-account="${linkedAccount}"]`).click();
assert.match(document.querySelector('#fields').textContent,/service agents stop at once, because nobody answers for them: Night <b>build<\/b>\. Hand them over/);assert.match(document.querySelector('#fields').textContent,/keep working until/);assert.equal(linkCalls.filter(x=>x.path==='/auth/people/unlink').length,0);
assert.equal(document.querySelector('#unlink-disable').checked,false);document.querySelector('#unlink-disable').click();
await document.querySelector('#save').onclick();
assert.deepEqual(linkCalls.filter(x=>x.path==='/auth/people/unlink').map(x=>x.body),[{account:linkedAccount,disable:true}]);assert.equal(linkCalls.filter(x=>x.path==='/auth/users/disable').length,0);
document.querySelector('[data-transfer-agent="agent/orphan"]').click();
assert.equal(document.querySelector('[name="transfer-to"]:checked'),null);
assert.ok([...document.querySelectorAll('[name="transfer-to"]')].every(r=>r.closest('.check-label')));
await document.querySelector('#save').onclick();assert.equal(document.querySelector('#form-error').textContent,'Choose a living owner.');
document.querySelector(`[name="transfer-to"][value="${sameAccount}"]`).click();
transferRefusal=true;await document.querySelector('#save').onclick();
assert.equal(document.querySelector('#form-error').textContent,'owner_is_living');
assert.equal(linkCalls.filter(x=>x.path==='/auth/agents/transfer'&&!x.body.preview).length,0);
transferRefusal=false;
await document.querySelector('#save').onclick();
assert.match(document.querySelector('#fields').textContent,/Whoever has this key keeps using it, now on behalf of Other, including their private Products/);
await document.querySelector('#save').onclick();
assert.deepEqual(linkCalls.filter(x=>x.path==='/auth/agents/transfer').at(-1).body,{id:'agent/orphan',to:sameAccount,preview:false});
run('closeDialog()');
// Emergency sessions show their fixed end time and only stop-access controls.
const emergencyEnd='2027-01-01T01:00:00Z';
const emergencyPeople=[{id:'human/disabled',kind:'account',role:'member',disabled_at:'2027-01-01T00:00:00Z',products:['p'],products_assigned:true},{id:'human/active',kind:'account',role:'member',products:['p'],products_assigned:true},{id:'human/admin',kind:'builtin',role:'member',products:[]}];
const emergencyAgents=[{id:'agent/orphan',name:'Orphan',owner:'human/active',owner_living:false,status:'active',products:['p'],permissions:['read']},{id:'agent/service',name:'Service',service:true,owner:'human/active',status:'active',products:['p'],permissions:['read']}];
window.fetch=async(path)=>({ok:true,status:200,json:async()=>path==='/auth/me'?{auth_mode:'oidc',principal:{id:'human/emergency-admin',kind:'human',role:'admin',products:['*'],permissions:['read','write','deploy','admin']},csrf_token:'emergency-csrf',emergency_expires_at:emergencyEnd}:path==='/auth/agents'?{agents:emergencyAgents,owner_max_idle_seconds:3600}:path==='/auth/users'?{users:emergencyPeople}:path==='/auth/changes'?{changes:[{id:4,at:'2027-01-01T00:01:00Z',by_id:'human/emergency-admin',action:'emergency_sign_in',details:{session_end:emergencyEnd}},{id:3,at:'2027-01-01T00:00:00Z',by_id:'human/emergency-admin',action:'emergency_sign_in_refused',details:{}}]}:path==='/auth/names'?{names:{}}:{ok:true}});
await run('loadIdentity()');
assert.equal(document.querySelector('#emergency-notice').hidden,false);
assert.equal(document.querySelector('#emergency-notice').textContent,`Emergency session until ${run('date(authEmergencyUntil)')}. You can look and stop access; nothing else.`);
for(const action of ['create_product','record_progress','grant_connection','plan_release','sign_artifact','restore_backup'])assert.equal(run(`button('${action}','Refused')`),'',action);
const emergencyStyle=document.createElement('style'),css=fs.readFileSync(new URL('./static/style.css',import.meta.url),'utf8');emergencyStyle.textContent=css.slice(css.indexOf('.emergency-session button'));document.head.append(emergencyStyle);
run("statusMetadata={catalog:{integration:['planned','working','ready']},transitions:{}};state.integrations=[];currentForm=null;");
assert.deepEqual([...run("lifecycleOptions('integration').map(option=>option.id)")],['planned','working','ready']);
run("openForm('move_feature',{feature:'f'})");
assert.ok(document.querySelector('#input-attach_repositories'));
run('closeDialog()');
await run('showAccount()');
for(const selector of ['[data-transfer-agent]','[data-products-user]','[data-enable-user]'])assert.equal(window.getComputedStyle(document.querySelector(selector)).display,'none',selector);
assert.ok(document.querySelector('[data-disable-user="human/active"]'));
assert.ok(document.querySelector('[data-service-revoke="agent/service"]'));
assert.ok(document.querySelector('#sign-out'));
for(const selector of ['[data-disable-user="human/active"]','[data-service-revoke="agent/service"]','#sign-out','#identity'])assert.notEqual(window.getComputedStyle(document.querySelector(selector)).display,'none',selector);
assert.match(document.querySelector('#account-changes').textContent,/Emergency sign-in.*Session ends at .*Emergency sign-in refused.*An invalid emergency token was entered\./s);
document.querySelector('[data-disable-user="human/active"]').click();
assert.equal(window.getComputedStyle(document.querySelector('[data-disable-handover]')).display,'none');
assert.notEqual(window.getComputedStyle(document.querySelector('#save')).display,'none');
run('closeDialog()');
window.fetch=async()=>({ok:true,status:200,json:async()=>({auth_mode:'local',principal:null})});
await run('loadIdentity()');assert.equal(document.querySelector('#emergency-notice').hidden,true);
window.fetch=async()=>({ok:true,status:200,json:async()=>({auth_mode:'oidc',principal:{id:'human/normal',kind:'human',role:'member',products:['p'],permissions:['read']}})});
await run('loadIdentity()');assert.equal(document.querySelector('#emergency-notice').hidden,true);
// Builtin shares cookie-only sign-in behavior and exposes the admin user tools.
window.sessionStorage.setItem('rc-token','must-not-be-used');
let accountUsers=[{id:'human/u1',name:'<b>Member</b>',role:'member',products:['p'],permissions:['read']},{id:'human/u2',name:'Admin',role:'admin',products:['p'],permissions:['read','admin']},{id:'human/u3',name:'Former member',role:'member',products:['p'],permissions:['read'],disabled_at:'2027-01-01T00:00:00Z'}];
window.fetch=async(path)=>path==='/auth/me'?({ok:true,status:200,json:async()=>({auth_mode:'builtin',principal:{...principal,role:'admin',products:['*']},csrf_token:'builtin-csrf'})}):({ok:true,status:200,json:async()=>path==='/auth/agents'?{agents:[]}:{users:accountUsers}});
await run('loadIdentity()');assert.equal(run('authMode'),'builtin');assert.equal(run('browserToken()'),null);assert.equal(window.sessionStorage.getItem('rc-token'),null);
await run('showAccount()');assert.ok(document.querySelector('#account-users'));assert.match(document.querySelector('#fields').textContent,/Users/);assert.equal(document.querySelector('#account-users b'),null);assert.equal(document.querySelectorAll('#fields input').length,0);assert.equal(document.querySelector('#new-key').textContent,'Create API key');assert.equal(document.querySelector('[data-user-key]').textContent,'Issue sign-in key');assert.ok(document.querySelector('[data-enable-user="human/u3"]'));assert.equal(fs.readFileSync(new URL('./static/app.js',import.meta.url),'utf8').includes('prompt('),false);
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
