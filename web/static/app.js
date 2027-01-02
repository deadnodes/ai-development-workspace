'use strict';
// Until the plugin catalogue loads, every plugin counts as on.
var pluginOn=()=>true, commandOn=()=>true;
const $ = (s) => document.querySelector(s);
const esc = (v) => String(v ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const knownNames=new Map(), unknownNames=new Set(), pendingNames=new Set();
let namesScheduled=false;
function who(id){
 const value=String(id??'');
 if(authMode==='local'||!value)return esc(value);
 if(!knownNames.has(value)&&!pendingNames.has(value)&&/^(human|agent)\//.test(value)){
  unknownNames.add(value);
  if(!namesScheduled){namesScheduled=true;queueMicrotask(async()=>{
   namesScheduled=false;
   const ids=[...unknownNames];unknownNames.clear();ids.forEach(id=>pendingNames.add(id));
   if(!ids.length)return;
   try{
    for(let n=0;n<ids.length;n+=200){const batch=ids.slice(n,n+200),answer=await request('/auth/names',{ids:batch});for(const key of batch)knownNames.set(key,answer.names?.[key]||null);}
    render(true);
   }catch(_){/* A later render can retry a temporary lookup failure. */}
   finally{ids.forEach(id=>pendingNames.delete(id));}
  });}
 }
 const item=knownNames.get(value);
 if(!item?.name)return esc(value);
 const label=item.owner?`${item.name} · ${item.owner_name||item.owner}`:item.name;
 return `<span title="${esc(value)}">${esc(label)}</span>`;
}
const detailWho=(label,id)=>id?`<dt>${esc(label)}</dt><dd>${who(id)}</dd>`:'';
const list = v => Array.isArray(v) ? v : [];
const date = v => v ? new Date(v).toLocaleString() : '';
// Stored values stay unchanged; people read words. The exact value is in the tooltip.
const statusWords={ready_for_execution:'Ready to start',active:'In progress',working:'In progress',GITOPS:'GitOps',GITOPS_APPLIED:'GitOps applied'};
function statusText(v){const s=String(v||'unknown');if(Object.hasOwn(statusWords,s))return statusWords[s];if(!/^([A-Z0-9_]+|[a-z0-9_]+)$/.test(s))return s;const words=s.toLowerCase().replaceAll('_',' ');return words.charAt(0).toUpperCase()+words.slice(1);}
const badge = v => `<span class="tag ${esc(v)}" title="${esc(v||'unknown')}">${esc(statusText(v))}</span>`;
function shortDate(v){
 const d=new Date(v);if(!v||!Number.isFinite(d.getTime()))return '';
 const now=new Date();
 if(d.toDateString()===now.toDateString())return d.toLocaleTimeString([],{hour:'2-digit',minute:'2-digit'});
 return d.toLocaleDateString([],{day:'numeric',month:'short',...(d.getFullYear()===now.getFullYear()?{}:{year:'numeric'})});
}
const when=v=>v?`<time datetime="${esc(v)}" title="${esc(date(v))}">${esc(shortDate(v))}</time>`:'';
const plural=(n,one,many=one+'s')=>`${n} ${n===1?one:many}`;
// Secondary actions live behind one control. It disappears when nothing is allowed.
const menu=(label,html)=>html.trim()?`<details class="menu"><summary>${esc(label)}</summary><div class="menu-items">${html}</div></details>`:'';
const fold=(label,html)=>html.trim()?`<details><summary>${esc(label)}</summary>${html}</details>`:'';
const namesOf=(name,ids)=>list(ids).map(id=>{const x=list(state[name]).find(x=>x.id===id);return x?.title||x?.name||id;});
const items = v => list(v).length ? `<ul>${v.map(x=>`<li>${esc(x)}</li>`).join('')}</ul>` : '<span class="muted">None recorded</span>';
const detail = (label,v) => v && (!Array.isArray(v)||v.length) ? `<dt>${esc(label)}</dt><dd>${Array.isArray(v)?items(v):esc(v)}</dd>` : '';
const button = (action,label,attrs={}) => isEmergencySession()||!commandOn(action)?'':`<button class="${action==='delete_product'?'danger-outline':''}" data-action="${action}" ${Object.entries(attrs).map(([k,v])=>`data-${k}="${esc(v)}"`).join(' ')}>${esc(label)}</button>`;
const primaryButton = (action,label,attrs) => button(action,label,attrs).replace('class=""','class="primary"');
const urlProduct = () => new URLSearchParams(location.search || '').get('product');
let state = {}, productID = urlProduct() || localStorage.getItem('rc-product') || '', currentForm = null, configurationTab = 'topology';
function persistProductRoute(push=false,hash=location.hash){
 const url=new URL(location.href);
 if(productID)url.searchParams.set('product',productID);else url.searchParams.delete('product');
 url.hash=hash;
 if(url.href!==location.href)history[push?'pushState':'replaceState'](null,'',url);
 localStorage.setItem('rc-product',productID);
}
function restoreProductRoute(){
 productID=urlProduct() || localStorage.getItem('rc-product') || '';
 const f=selectedFeature();if(f)productID=f.product_id;
 render();refresh();
}
const featureID = () => decodeURIComponent(location.hash.slice(1));
const selectedFeature = () => list(state.features).find(f=>f.id===featureID());
const inFeature = name => list(state[name]).filter(x=>x.feature_id===featureID());
const productItems = name => list(state[name]).filter(x=>x.product_id===productID);
let authMode='local',authPrincipal=null,authCSRF='',authExpired=false,authName='',authEmail='',authEmergencyUntil='';
function isEmergencySession(){return authMode==='oidc'&&authPrincipal?.id==='human/emergency-admin';}
function syncEmergencyNotice(){
 document.body.classList.toggle('emergency-session',isEmergencySession());
 let banner=$('#emergency-notice');
 if(!banner){banner=document.createElement('div');banner.id='emergency-notice';banner.className='emergency-notice';banner.setAttribute('role','status');$('header').insertAdjacentElement('afterend',banner);}
 banner.hidden=!isEmergencySession();
 banner.textContent=isEmergencySession()?`Emergency session until ${date(authEmergencyUntil)}. You can look and stop access; nothing else.`:'';
}
function browserToken(){return authMode==='oidc'||authMode==='builtin'?null:sessionStorage.getItem('rc-token');}
function requireSignIn(){
 authExpired=true;authPrincipal=null;authCSRF='';authEmergencyUntil='';state={};syncEmergencyNotice();
 if(typeof resetWorkerHistory==='function')resetWorkerHistory();
 if(typeof resetBranchState==='function')resetBranchState();
 if(typeof resetOwnerWork==='function')resetOwnerWork();
 if(typeof resetPluginPages==='function')resetPluginPages();
 if(typeof invalidateLive==='function')invalidateLive();
 $('#identity').textContent='Sign in';
 $('#notice').textContent='Your session has expired. Sign in to continue.';$('#notice').className='error';
 const link=document.createElement('a');link.href='/auth/login';link.textContent=' Sign in';$('#notice').append(link);
 $('#main').innerHTML='<div class="empty"><h2>Sign in to Release Control</h2><p>Your workspace is protected by your organization’s sign-in.</p><a href="/auth/login">Sign in</a></div>';
 $('#feature-nav').replaceChildren();$('#product').replaceChildren();
 if($('#dialog').open)closeDialog();
}
async function loadIdentity(){
 try{
  const response=await fetch('/auth/me',{credentials:'same-origin',cache:'no-store'});
  if(response.status===404){authMode='local';authPrincipal=null;authEmergencyUntil='';syncEmergencyNotice();return;} // Explicit local/legacy mode.
  const identity=await response.json();
  if(identity.auth_mode==='oidc'||identity.auth_mode==='builtin'){
   authMode=identity.auth_mode;sessionStorage.removeItem('rc-token');
   if(response.status===401){requireSignIn();return;}
   if(!response.ok)throw new Error('Unable to load your session.');
   authPrincipal=identity.principal;authCSRF=identity.csrf_token||'';authExpired=false;authName=identity.name||'';authEmail=identity.email||'';authEmergencyUntil=identity.emergency_expires_at||'';syncEmergencyNotice();
   $('#identity').textContent=authName||authPrincipal?.id||'Account';
  }else if(identity.auth_mode==='local'){
   authMode='local';authPrincipal=null;authEmergencyUntil='';syncEmergencyNotice();
  }
 }catch(error){notice('Unable to check your session. Retry with Refresh.',true);}
}
async function request(path, body, options={}) {
 const finish=body&&typeof beginLiveMutation==='function'?beginLiveMutation():()=>{};
 try {
  const token = browserToken();
  const response = await fetch(path,{credentials:'same-origin',method:body?'POST':'GET',headers:{...(body?{'Content-Type':'application/json',...(authCSRF?{'X-CSRF-Token':authCSRF}:{})}:{}),...(token?{'Authorization':`Bearer ${token}`}:{})},...(body?{body:JSON.stringify(body)}:{}),...options});
  if(response.status===401&&(authMode==='oidc'||authMode==='builtin')){requireSignIn();throw Object.assign(new Error('Sign in to continue.'),{status:401});}
  if(!response.ok){const data=await response.json().catch(()=>({}));throw Object.assign(new Error(data?.error?.message || data?.error || data?.message || `Request failed (${response.status})`),{status:response.status});}
  return response.json();
 } finally { finish(); }
}
function notice(message,error=false){$('#notice').textContent=message;$('#notice').className=error?'error':'';}
let statusMetadata={catalog:{},transitions:{}};
let refreshInFlight=0;
let refreshAllInFlight=false;
function uiStateURL(){const q=new URLSearchParams();if(productID)q.set("product_id",productID);const f=featureID();if(f&&!["configuration","delivery","operations","main","pipelines","questions","settings"].includes(f))q.set("feature_id",f);return "/api/ui-state?"+q.toString();}
async function refresh(){
 if(typeof refreshBranchState==='function')refreshBranchState();
 if(typeof invalidateOwnerWorkGraphs==='function')invalidateOwnerWorkGraphs();
 if(typeof invalidateOwnerWorkQuestions==='function')invalidateOwnerWorkQuestions();
 if(authExpired){await loadIdentity();if(authExpired)return;}
 if(typeof invalidateLive==='function')invalidateLive();
 const ticket=typeof liveEpoch==='number'?liveEpoch:null;let loaded=false;refreshInFlight++;
 try{
  let requestedPluginScope='';
  const waitForPlugins=scope=>{
   if(typeof refreshPlugins!=='function'||!scope||scope===requestedPluginScope)return Promise.resolve();
   requestedPluginScope=scope;
   const read=refreshPlugins(false),readTicket=pluginRead;
   let timedOut=false,timer;
   read.then(applied=>{if(timedOut&&applied&&loaded&&!authExpired&&scope===productID&&readTicket===pluginRead&&(ticket===null||ticket===liveEpoch))render(true);});
   return Promise.race([read,new Promise(resolve=>{timer=setTimeout(()=>{timedOut=true;resolve(false);},700);})]).finally(()=>clearTimeout(timer));
  };
  const url=uiStateURL(),defaultURL='/api/ui-state?';
  const loadState=request(url).catch(async error=>{
   if(error.status!==404||url===defaultURL)throw error;
   if(ticket!==null&&ticket!==liveEpoch)return null;
   const scope=new URLSearchParams(url.slice(defaultURL.length));
   if(scope.has('product_id')&&scope.has('feature_id')){
    scope.delete('product_id');
    try{return await request(defaultURL+scope.toString());}
    catch(retryError){if(retryError.status!==404)throw retryError;}
    if(ticket!==null&&ticket!==liveEpoch)return null;
   }
   productID='';persistProductRoute(false,'');
   return request(defaultURL);
  });
  const [next,metadata]=await Promise.all([loadState,request('/api/statuses'),waitForPlugins(productID)]);
  if(ticket!==null&&ticket!==liveEpoch)return;
  state=next;statusMetadata=metadata;if(next.projection?.product_id)productID=next.projection.product_id;
  if(!list(state.products).some(p=>p.id===productID))productID=state.products?.[0]?.id||'';
  const f=selectedFeature();if(f)productID=f.product_id;if(typeof refreshPlugins==='function'&&pluginCatalogProduct!==productID)await waitForPlugins(productID);render(typeof patchLiveHTML==='function');loaded=true;
 }catch(e){if(authExpired)return;notice(e.message,true);if(!list(state.products).length){$('#main').innerHTML='<div class="empty"><h2>Workspace unavailable</h2><p>Check the server connection and your access settings.</p><button id="retry">Try again</button></div>';$('#retry').onclick=refresh;}}
 finally{refreshInFlight--;if(loaded&&!authExpired&&typeof syncOwnerWork==='function')syncOwnerWork(featureID(),selectedFeature());}
}
async function refreshEverything(){
 if(refreshAllInFlight)return;
 if(!productID){await refresh();return;}
 const control=$('#refresh');
 refreshAllInFlight=true;
 if(control){control.disabled=true;control.textContent='Queueing refresh…';}
 try{
  // The server owns the actual observations. This button only queues bounded,
  // read-only operations; every command returns immediately and the worker
  // performs GitHub/GitOps/Flux/Kubernetes calls asynchronously.
  const product=productID, actor='human/local', commands=[], seenRepos=new Set(), seenIntegrations=new Set();
  const bindings=list(state.repository_bindings).filter(b=>b.product_id===product&&['SOURCE','APPLICATION','LIBRARY','MIXED'].includes(String(b.role||'').toUpperCase())&&b.connection_id);
  for(const binding of bindings){
   if(seenRepos.has(binding.repository_id))continue;
   seenRepos.add(binding.repository_id);
   commands.push({action:'refresh_repository_git',actor,product_id:product,data:{repository_id:binding.repository_id}});
  }
  for(const integration of list(state.integrations).filter(i=>i.product_id===product&&i.status!=='released'&&(list(i.branches).length||list(i.pull_requests).length||list(i.commits).length||list(i.repositories).length))){
   if(seenIntegrations.has(integration.id))continue;
   seenIntegrations.add(integration.id);
   commands.push({action:'refresh_integration_git',actor,product_id:product,feature_id:integration.feature_id,integration_id:integration.id,data:{}});
  }
  const environments=productItems('environments');
  if(commandOn('refresh_environment_runtime'))for(const environment of environments)commands.push({action:'refresh_environment_runtime',actor,product_id:product,data:{environment_id:environment.id}});
  if(!commands.length){await refresh();notice('Nothing is configured to refresh for this product.');return;}
  const results=await Promise.allSettled(commands.map(command=>request('/api/commands',command)));
  const accepted=results.filter(result=>result.status==='fulfilled').length;
  const failed=results.length-accepted;
  await refresh();
  notice(`Refresh queued: ${accepted} read-only operation${accepted===1?'':'s'}${failed?`; ${failed} could not be queued`:''}. ${pluginOn('delivery')?'Git, runtime and provider':'Git'} observations run asynchronously.` ,failed>0);
 }catch(error){notice(`Could not queue refresh: ${error.message}`,true);}
 finally{refreshAllInFlight=false;if(control){control.disabled=false;control.textContent='Refresh all';}}
}
function pipelinePageOn(){return pluginOn('builds')||typeof pluginCatalog==='undefined'||pluginCatalog.some(p=>pluginOn(p.id)&&(p.id==='jenkins'||pluginModules.get(p.id)?.pipelineSource));}
const pageTitles={questions:'Questions',pipelines:'Pipelines',delivery:'Environments',operations:'Activity',configuration:'Product setup',settings:'Settings'};
const recentFeatureLimit=6;
let deliveryTab='environments';
function render(preserve=false){
 const linkedProduct=urlProduct();if(linkedProduct!==null)productID=linkedProduct;
 const linkedFeature=selectedFeature();if(linkedFeature)productID=linkedFeature.product_id;
 persistProductRoute();
 if(!preserve&&typeof invalidateLive==='function')invalidateLive();
 const paint=(node,html)=>{if(preserve&&typeof patchLiveHTML==='function')patchLiveHTML(node,html);else node.innerHTML=html;};
 if(document.activeElement!==$('#product')){paint($('#product'),list(state.products).map(p=>`<option value="${esc(p.id)}">${esc(p.name)}</option>`).join('')||'<option>No products yet</option>');$('#product').value=productID;}
 const f=selectedFeature(), route=featureID();
 const recent=sortedFeatures().slice(0,recentFeatureLimit);if(f&&!recent.some(x=>x.id===f.id))recent.unshift(f);
 paint($('#feature-nav'),recent.map(x=>`<a href="#${encodeURIComponent(x.id)}" class="${x.id===route?'active':''}" title="${esc(x.title)}">${esc(x.title)}</a>`).join(''));
 if(route!=='settings'&&typeof settingsOpened!=='undefined')settingsOpened=null;
 const product=list(state.products).find(p=>p.id===productID);if($('#product-crumb'))$('#product-crumb').textContent=product?product.name+' / ':'';
 $('#breadcrumb').textContent=pageTitles[route]||f?.title||'Features';
 for(const name of Object.keys(pageTitles))$('.nav-'+name)?.classList.toggle('active',route===name);
 $('.nav-overview').classList.toggle('active',!Object.hasOwn(pageTitles,route));
 const waiting=typeof openQuestionCount==='function'?openQuestionCount():'';
 if($('#question-count')){$('#question-count').textContent=waiting;$('#question-count').hidden=!waiting;}
 if(typeof syncBranchStateView==='function')syncBranchStateView(f);
 $('.nav-pipelines').hidden=!pipelinePageOn();
 $('.nav-delivery').hidden=!pluginOn('delivery');
 $('#refresh').setAttribute('aria-label',pluginOn('delivery')?'Queue Git, runtime and provider refresh':'Queue Git refresh');
 if(route!=='pipelines'&&typeof stopPipelines==='function')stopPipelines();
 paint($('#main'),route==='settings'&&typeof settingsView==='function'?settingsView():route==='questions'&&typeof questionsView==='function'?questionsView():route==='pipelines'&&!pipelinePageOn()?'<p class="empty">Builds is off. Switch it on in Settings.</p>':route==='delivery'&&!pluginOn('delivery')?'<p class="empty">Delivery is off. Switch it on in Settings.</p>':route==='pipelines'&&typeof pipelineView==='function'?pipelineView():route==='configuration'?productConfiguration():route==='delivery'&&typeof deliveryView==='function'?deliveryView(deliveryTab):featureID()==='operations'&&typeof operationsView==='function'?operationsView():f?featureView(f):overview());
 if(list(state.projection?.truncated).length&&!(route==='delivery'&&!pluginOn('delivery')||route==='pipelines'&&!pipelinePageOn())){const hint=document.createElement('p');hint.className='muted projection-note';hint.textContent='Some lists are limited; use scoped search/context for older records.';$('#main').prepend(hint);}
 if(typeof syncWorkerHistory==='function')syncWorkerHistory();
 if(typeof syncOwnerWork==='function')syncOwnerWork(route,f);
 if(route==='operations'&&!state.projection&&typeof loadAttention==='function'&&!attentionResults.has(productID)&&!attentionAttempts.has(productID)) queueMicrotask(loadAttention);
}
const awaitingReview=f=>Boolean(f.filled_from&&!f.reviewed_at);
function reviewMark(f){return awaitingReview(f)?'<span class="tag blocked">Not reviewed</span>':'';}
function reviewButton(f){return awaitingReview(f)?button('review_feature','Confirm',{feature:f.id}):'';}
function featureUpdated(f){return f.updated_at||f.created_at||'';}
function sortedFeatures(){return productItems('features').slice().sort((a,b)=>(Date.parse(featureUpdated(b))||0)-(Date.parse(featureUpdated(a))||0)||a.id.localeCompare(b.id));}
const featureGroups=[
 {id:'blocked',title:'Blocked',statuses:['blocked']},
 {id:'active',title:'In progress',statuses:['active']},
 {id:'next',title:'Planned',statuses:['ready_for_execution','planned']},
 {id:'ideas',title:'Ideas',statuses:['idea']},
 {id:'done',title:'Completed',statuses:['completed']},
 {id:'archived',title:'Archived',statuses:['archived']}
];
let featureChoice={product:'',filter:'open',query:''};
function featureFilter(){if(featureChoice.product!==productID)featureChoice={product:productID,filter:'open',query:''};return featureChoice;}
function openFindings(featureID){return productItems('findings').filter(x=>x.status!=='resolved'&&(!featureID||x.feature_id===featureID));}
function featureProgress(f){
 if(list(state.projection?.truncated).includes('integrations'))return '';
 const steps=list(state.integrations).filter(i=>i.feature_id===f.id);if(!steps.length)return '';
 const ready=steps.filter(i=>['ready','released'].includes(i.status)).length;
 return `<span class="step-progress"><progress class="progress" max="${steps.length}" value="${ready}" aria-hidden="true"></progress>${ready} of ${plural(steps.length,'step')} ready</span>`;
}
function featureRow(f){
 const findings=openFindings(f.id).length;
 const facts=[featureProgress(f),findings?`<span class="error">${plural(findings,'open finding')}</span>`:'',f.owner?who(f.owner):''].filter(Boolean);
 return `<a data-live-key="feature-${esc(f.id)}" class="feature-list-row" href="#${encodeURIComponent(f.id)}"><div><strong>${esc(f.title)}</strong> ${jiraTags(f.jira_keys)} ${reviewMark(f)}${facts.length?`<div class="meta feature-facts">${facts.join('')}</div>`:''}</div>${badge(f.status)}<span class="meta" aria-label="Last modified">${when(featureUpdated(f))}</span></a>`;
}
function attentionCards(features){
 const choice=featureFilter(),waiting=typeof openQuestionCount==='function'?openQuestionCount():'';
 const withFindings=features.filter(f=>openFindings(f.id).length).length,unreviewed=features.filter(awaitingReview).length,blocked=features.filter(f=>f.status==='blocked').length;
 const weekAgo=Date.now()-7*864e5;
 const failed=commandOn('deploy_integration')?productItems('operations').filter(op=>['FAILED','BLOCKED'].includes(op.status)&&(Date.parse(op.updated_at||op.created_at)||0)>weekAgo&&!(typeof isBackgroundOperation==='function'&&isBackgroundOperation(op))).length:0;
 const card=(filter,count,text)=>count?`<button type="button" class="attention-card" data-feature-filter="${filter}" aria-pressed="${choice.filter===filter&&!choice.query}"><strong>${count}</strong><span>${text}</span></button>`:'';
 const cards=(waiting?`<a class="attention-card" href="#questions"><strong>${esc(waiting)}</strong><span>${waiting==='1'?'question waits':'questions wait'} for your answer</span></a>`:'')
  +card('blocked',blocked,blocked===1?'feature is blocked':'features are blocked')
  +card('findings',withFindings,withFindings===1?'feature has open findings':'features have open findings')
  +card('review',unreviewed,unreviewed===1?'feature is not reviewed':'features are not reviewed')
  +(failed?`<a class="attention-card" href="#operations"><strong>${failed}</strong><span>${failed===1?'operation':'operations'} failed this week</span></a>`:'');
 return cards?`<section class="attention" aria-labelledby="attention-title"><h2 id="attention-title">Needs attention</h2><div class="attention-cards">${cards}</div></section>`:'';
}
function featureResults(features){
 const choice=featureFilter(),query=choice.query.trim().toLowerCase();
 let shown=features;
 if(query)shown=features.filter(f=>[f.title,f.owner,...list(f.jira_keys)].some(v=>String(v||'').toLowerCase().includes(query)));
 else if(choice.filter==='open')shown=features.filter(f=>!['completed','archived'].includes(f.status));
 else if(choice.filter==='review')shown=features.filter(awaitingReview);
 else if(choice.filter==='findings')shown=features.filter(f=>openFindings(f.id).length);
 else shown=features.filter(f=>featureGroups.find(g=>g.id===choice.filter)?.statuses.includes(f.status));
 if(!features.length)return '<p class="empty">No features yet. A feature is one change you want to make: what is wrong, what should happen, and the steps to get there.</p>';
 if(!shown.length)return `<p class="empty">${query?'No feature matches this search.':'Nothing here.'}</p>`;
 const known=new Set(featureGroups.flatMap(g=>g.statuses));
 return [...featureGroups,{id:'other',title:'Other'}].map(g=>{const rows=shown.filter(f=>g.statuses?g.statuses.includes(f.status):!known.has(f.status));return rows.length?`<section class="feature-group" data-live-key="group-${g.id}"><h2>${g.title} <span class="meta">${rows.length}</span></h2><div class="feature-list">${rows.map(featureRow).join('')}</div></section>`:'';}).join('');
}
function overview(){const p=list(state.products).find(x=>x.id===productID);if(!p)return `<div class="empty"><h1>No products yet</h1>${button('create_product','Create your first product')}</div>`;
 const features=sortedFeatures(),choice=featureFilter(),open=features.filter(f=>!['completed','archived'].includes(f.status)).length;
 const filters=[{id:'open',title:'All open',count:open},...featureGroups.map(g=>({...g,count:features.filter(f=>g.statuses.includes(f.status)).length})).filter(g=>g.count)];
 return `<div class="page-heading"><div><h1>Features</h1>${p.description?`<p class="muted">${esc(p.description)}</p>`:''}</div>${primaryButton('create_feature','+ New feature')}</div>${attentionCards(features)}${features.length?`<div class="feature-toolbar"><div class="filter-chips" role="group" aria-label="Show features">${filters.map(g=>`<button type="button" data-feature-filter="${g.id}" aria-pressed="${choice.filter===g.id&&!choice.query}">${g.title} <span>${g.count}</span></button>`).join('')}</div><input type="search" id="feature-search" aria-label="Search features in every status" placeholder="Search title, owner or Jira key" value="${esc(choice.query)}"></div>`:''}<div id="feature-results">${featureResults(features)}</div>`;
}
document.addEventListener('click',event=>{
 const filter=event.target.closest('[data-feature-filter]');
 if(filter){const choice=featureFilter();choice.filter=filter.dataset.featureFilter;choice.query='';if($('#feature-search'))$('#feature-search').value='';render(true);return;}
 const tab=event.target.closest('[data-delivery-tab]');
 if(tab){deliveryTab=tab.dataset.deliveryTab;render(true);return;}
 // A menu closes after a choice or a click elsewhere.
 const inside=event.target.closest('.menu-items')?null:event.target.closest('.menu');
 document.querySelectorAll('.menu[open]').forEach(item=>{if(item!==inside)item.open=false;});
});
document.addEventListener('keydown',event=>{
 if(event.key!=='Escape')return;
 const open=document.querySelector('.menu[open]');if(open){open.open=false;open.querySelector('summary').focus();}
});
document.addEventListener('input',event=>{
 if(event.target.id!=='feature-search')return;
 featureFilter().query=event.target.value;render(true);
});
function productConfiguration(){
 const p=list(state.products).find(x=>x.id===productID);if(!p)return overview();
 const tabs=[
  ['topology','Structure','Environments and repositories'],
  ['components','Components','Applications and libraries'],
  ['compositions','Compositions','Which work goes to which environment'],
  ['providers','Connections','Git access and external systems'],
  ['releases','Releases','Scenarios, release intent and production promotion'],
  ['workspace','Agent context','What agents know about this product']
 ].filter(tab=>pluginOn('delivery')||!['compositions','releases'].includes(tab[0]));
 const active=tabs.some(tab=>tab[0]===configurationTab)?configurationTab:'topology';configurationTab=active;
 const panels={
  topology:`<section class="panel spaced"><div class="section-heading"><h2>Environments & repositories</h2><div class="actions">${button('create_environment','Add environment')}${button('create_repository','Add repository')}</div></div>${environmentView(productItems('environments'))}${repositoryView(productItems('repositories'))}</section>`,
  components:`<section class="panel spaced"><div class="section-heading"><h2>Components</h2>${button('create_application','Add component')}</div><p class="muted">${pluginOn('delivery')?'Deployable applications and reusable libraries belong here. Delivery settings stay in Connections.':'Applications and reusable libraries belong here.'}</p>${applicationView(productItems('applications'))}</section>`,
  compositions:`<section class="panel spaced"><div class="section-heading"><h2>Environment compositions</h2><div class="actions">${button('assemble_environment','Assemble active work')}${button('plan_composition','Plan composition')}</div></div><p class="planning-note">Assemble active work creates disposable generated branches from the latest captured revisions, builds every selected application and updates the configured DEV/TEST GitOps targets. Conflicts pause the operation for an agent.</p>${compositionView(productItems('compositions'))}</section>`,
  providers:`${typeof externalProductPanels==='function'?externalProductPanels():'<section class="panel"><p class="muted">Provider settings are unavailable until the provider module loads.</p></section>'}`,
  releases:`${typeof flowProductPanel==='function'?flowProductPanel():''}<section class="panel"><div class="section-heading"><h2>Production promotions</h2></div><p class="muted">Promotion requests record explicit owner approval and prod-side signing outcomes. They do not merge or deploy.</p>${productItems('prod_promotions').slice().reverse().map(p=>`<article data-live-key="prod-promotion-${esc(p.id)}" class="row"><div class="row-heading"><h3>${esc(p.id)}</h3>${badge(p.status)}</div><p class="meta">${esc(p.environment_id)} · ${esc(date(p.created_at))} · ${p.attempts||0} promoter attempts</p>${list(p.items).map(i=>`<div class="row"><div class="row-heading"><strong>${esc(i.image_id)} · ${esc(i.build_id)}</strong>${badge(i.result)}</div><p class="meta">${esc(i.prod_image_ref)}</p>${i.reason?`<p class="meta">${esc(i.reason)}</p>`:''}</div>`).join('')}</article>`).join('')||'<p class="muted">No production promotion requests.</p>'}</section><section class="panel"><div class="section-heading"><h2>Release history & intent</h2>${button('plan_release','Plan release')}</div><p class="muted">Plans are immutable intent. External MCP releases are recorded with their environment and evidence.</p>${productItems('releases').map(r=>`<div data-live-key="release-${esc(r.id)}" class="row"><div class="row-heading"><h3>${esc(r.name)}</h3>${badge(r.status)}</div><dl>${detail('Environment',r.environment_id)}${detail('Included integrations',r.integration_ids)}${detail('Excluded active work',r.excluded_integration_ids)}${detail('Source commits',r.source_commits)}${detail('GitOps commits',r.gitops_commits)}${detail('Evidence',r.evidence)}${detail('Notes',r.notes)}</dl><span class="meta">${esc(r.recorded_externally?'External release recorded':'Release intent')} · ${who(r.actor)} · ${esc(date(r.created_at))}</span></div>`).join('')||'<p class="muted">No release records.</p>'}</section>`,
  workspace:`${typeof workspacePanel==='function'?workspacePanel():'<section class="panel"><p class="muted">Workspace settings are unavailable until the workspace module loads.</p></section>'}`
 };
 return `<div class="page-heading"><div><h1>Product setup</h1><p class="muted">What ${esc(p.name)} consists of and what it is connected to.</p></div></div><div class="config-tabs" role="tablist" aria-label="Product configuration sections">${tabs.map(tab=>`<button type="button" role="tab" class="config-tab${tab[0]===active?' active':''}" aria-selected="${tab[0]===active}" data-config-tab="${tab[0]}"><strong>${tab[1]}</strong><small>${tab[2]}</small></button>`).join('')}</div><div class="config-tab-panel" role="tabpanel">${panels[active]}</div>${commandOn('delete_product')?`<section class="danger-zone"><p class="muted">Deleting removes this product and all its records from RCP. Repositories are not touched.</p>${button('delete_product','Delete product')}</section>`:''}`;
}
function environmentView(xs){return xs.map(e=>{const desired=list(state.compositions).find(c=>c.id===e.desired_composition_id);return `<article data-live-key="environment-${esc(e.id)}" class="row"><div class="row-heading"><h3>${esc(e.name)}</h3><div class="actions">${button('update_environment','Edit target',{id:e.id})}${pluginOn('delivery')&&typeof externalEnvironmentActions==='function'?externalEnvironmentActions(e):''}</div></div><p class="meta">Cluster: ${esc(e.cluster||'Unspecified')} · Namespace: ${esc(e.namespace||'Unspecified')}</p>${pluginOn('delivery')?`<dl>${detail('Desired composition',desired?`${desired.name} (${desired.id})`:e.desired_composition_id||'Not selected')}</dl><details><summary>Recorded state</summary><div class="observation-grid"><div><span class="meta">Desired metadata</span><pre>${esc(JSON.stringify(e.desired||{},null,2))}</pre></div><div><span class="meta">Flux / reconciled observations</span><pre>${esc(JSON.stringify(e.reconciled||{},null,2))}</pre></div><div><span class="meta">Kubernetes / runtime observations</span><pre>${esc(JSON.stringify(e.runtime||{},null,2))}</pre></div></div><p class="meta">Desired selection is intent. Empty observations mean unknown, not healthy.</p></details>`:''}</article>`;}).join('')||'<p class="muted">No environment targets yet. Add any environments this product needs.</p>';}
function repositoryView(xs){
 xs=xs.filter(r=>!r.detached_at);
 if(!xs.length)return '<p class="muted">No repositories linked yet.</p>';
 const descriptions={APPLICATION:pluginOn('delivery')?'Deployable application code':'Application code',LIBRARY:'Reusable package or library code',MIXED:'Application and package code',GITOPS:pluginOn('delivery')?'Desired runtime configuration':'Configuration repository'};
 const groups=['APPLICATION','LIBRARY','MIXED','GITOPS'].map(role=>({role,items:xs.filter(r=>(r.role||'APPLICATION')===role)})).filter(group=>group.items.length);
 return `<div class="repository-catalog">${groups.map(group=>`<section class="repository-group"><div class="section-heading"><div><h3 title="${esc(group.role)}">${!pluginOn('delivery')&&group.role==='GITOPS'?'Configuration':statusText(group.role)}</h3><p class="meta">${descriptions[group.role]}</p></div><span class="meta">${group.items.length}</span></div>${group.items.map(r=>`<div class="repository-entry"><div><strong>${esc(r.name)}</strong><p class="meta">${esc(r.provider||'git')} · ${esc(r.url||r.id)}</p>${r.note?`<p>${esc(r.note)}</p>`:''}</div><div class="actions">${button('classify_repository','Change purpose',{id:r.id})}${button('detach_repository','Detach',{id:r.id})}</div></div>`).join('')}</section>`).join('')}</div>`;
}
function featureView(f){return typeof featureGraphView==='function'?featureGraphView(f):featureHeading(f)+featureRecordView(f);}
function featureHeading(f){
 const loaded=!featureLoading(f);
 const more=button('update_feature','Jira keys',{jira:'true'})+(loaded?button('handoff','Create handoff'):'')+button('move_feature','Move to another product',{feature:f.id})+'<button id="resume" data-resume="true">Agent context</button>';
 return `<div class="page-heading feature-heading"><div><a class="back-link" href="#">← All features</a><h1>${esc(f.title)}</h1><div class="feature-facts meta">${badge(f.status)} ${reviewMark(f)} ${jiraTags(f.jira_keys)}<span>Owner: ${who(f.owner||'Unassigned')}</span><span>Updated ${when(featureUpdated(f))}</span></div></div><div class="actions">${reviewButton(f)}${loaded?button('update_feature','Edit'):''}${menu('More',more)}</div></div>`;
}
// The Feature list carries only short records. Until the open Feature arrives in
// full, its missing fields must not look empty.
function featureLoading(f){return !!state.projection&&state.projection.feature_id!==f.id;}
function jiraIssuePanel(f){const issues=new Map(list(f.jira_issues).map(i=>[i.key,i])),keys=list(f.jira_keys),column=typeof loadedPluginExport==='function'?loadedPluginExport('jira','jiraIssues'):null;if(!keys.length)return'';return `<section class="panel"><div class="section-heading"><h2>Jira issues</h2><span class="meta">${keys.length}</span></div><div class="graph-table-wrap"><table class="graph-table"><thead><tr><th>Key</th><th>Title</th><th>Role</th><th>Status</th>${column?`<th>${esc(column.title)}</th>`:''}</tr></thead><tbody>${keys.map(key=>{const i=issues.get(key)||{};return `<tr><td><span class="tag">${esc(key)}</span></td><td>${esc(i.title||'')}</td><td>${i.role?`<span class="tag">${esc(i.role)}</span>`:''}</td><td>${i.status?`${esc(i.status)}<small>as of ${esc(date(i.status_at))}</small>`:''}</td>${column?`<td>${column.cell(i,{esc,date})}</td>`:''}</tr>`;}).join('')}</tbody></table></div></section>`;}
function decisionDetails(m,mem){
 if(m.kind!=='decision')return '';
 const rejected=list(m.rejected).map(x=>`${esc(x.option)}: ${esc(x.reason)}`).join('<br>');
 let current=mem.find(x=>x.id===m.replaced_by);
 const seen=new Set([m.id]);
 while(current?.replaced_by&&!seen.has(current.id)){
  seen.add(current.id);
  current=mem.find(x=>x.id===current.replaced_by)||current;
 }
 return (rejected?`<dt>Rejected</dt><dd>${rejected}</dd>`:'')+detail('Forced by',m.forced_by)+detail('Decided by',m.decided_by)+detail('Paths',m.paths)+(m.merge_request?`<dt>Merge request</dt><dd>${graphLink(m.merge_request,m.merge_request)}</dd>`:'')+detail('Status',m.replaced_by?`Replaced by ${current?.title||m.replaced_by}`:m.status);
}
function featureAbout(f){
 const more=`${detail('Constraints',f.constraints)}${detail('Architecture / context',f.context)}${detail('Repositories',namesOf('repositories',f.repositories))}${detail('Feature ID',f.id)}`;
 return `<section class="panel"><h2>What and why</h2><dl>${detail('Goal',f.goal)}${detail('Problem',f.problem)}${detail('Requirements',f.requirements)}</dl>${fold('Constraints and context',more?`<dl>${more}</dl>`:'')}${typeof externalScopePanel==='function'?externalScopePanel({}):''}</section>`;
}
function featureProblems(f){
 const mem=inFeature('memories'),openTab=(tab,text)=>`<button type="button" class="link" data-graph-tab="${tab}">${text}</button>`;
 const row=(title,kind,action)=>`<li><div><strong>${esc(title)}</strong><span class="meta">${kind}</span></div>${action}</li>`;
 const rows=[
  ...mem.filter(m=>m.kind==='question'&&m.status==='open').map(m=>row(m.title,'Question','<a href="#questions">Answer</a>')),
  ...mem.filter(m=>m.kind==='blocker'&&m.status!=='resolved').map(m=>row(m.title||'Blocker','Blocker',openTab('notes','Open'))),
  ...inFeature('gates').filter(g=>['failed','blocked','stale'].includes(g.result)).map(g=>row(g.title,`Check ${esc(statusText(g.result).toLowerCase())}`,openTab('checks','Open'))),
  ...inFeature('findings').filter(x=>x.status!=='resolved').map(x=>row(x.title,`Finding · ${esc(x.severity)}`,openTab('checks','Open')))
 ];
 return `<section class="panel"><h2>Needs attention</h2>${rows.length?`<ul class="problem-list">${rows.join('')}</ul>`:'<p class="muted">No open questions, blockers, failed checks or findings.</p>'}</section>`;
}
function featureSummary(f){
 const ints=planSteps(),handoff=inFeature('memories').filter(m=>m.kind==='handoff').at(-1);
 return `${typeof featureOwnerWork==='function'?featureOwnerWork(f):''}<div class="grid"><div>${featureAbout(f)}<section class="panel"><div class="section-heading"><div><h2>Plan</h2>${ints.length?`<p class="meta">${ints.filter(stepReady).length} of ${plural(ints.length,'step')} ready</p>`:''}</div><button type="button" data-graph-tab="work">Open plan</button></div>${ints.length?`<ol class="plan-list">${ints.map(i=>`<li><span>${esc(i.title)}</span>${badge(i.status)}</li>`).join('')}</ol>`:'<p class="muted">No steps yet.</p>'}</section></div><div>${featureProblems(f)}${handoff?`<section class="panel"><h2>Where the work stopped</h2><p class="meta">${who(handoff.actor)} · ${when(handoff.created_at)}</p><dl>${detail('Now',handoff.current)}${detail('Next',handoff.next)}${detail('Remaining',handoff.remaining)}${detail('Warnings',handoff.warnings)}</dl></section>`:''}</div></div>`;
}
const stepReady=i=>['ready','released'].includes(i.status);
function planSteps(){return inFeature('integrations').sort((a,b)=>a.position-b.position||a.id.localeCompare(b.id));}
function featurePlan(){const ints=planSteps(),completed=ints.filter(stepReady).length;
 return `<section class="panel"><div class="section-heading"><div><h2>Plan</h2><p class="meta">${ints.length?`${completed} of ${plural(ints.length,'step')} ready. `:''}Each step is an integration: a small part that can be released on its own.</p></div>${button('create_integration','+ Add step')}</div>${ints.map((i,n)=>`<article data-live-key="integration-${esc(i.id)}" class="row"><div class="row-heading"><div><h3>${n+1}. ${esc(i.title)}</h3></div>${badge(i.status)}</div>${jiraTags(i.jira_keys)}<p>${esc(i.objective)}</p><span class="meta">Owner: ${who(i.owner||'Unassigned')}</span><dl>${detail('Remaining',i.remaining)}</dl><details><summary>Step details</summary><dl>${detail('Acceptance criteria',i.acceptance_criteria)}${detail('Completed',i.completed)}${detail('Rationale',i.rationale)}${detail('Depends on',namesOf('integrations',i.dependencies))}${detail('Working areas',i.working_areas)}${detail('Repositories',namesOf('repositories',i.repositories))}${detail('Branches',list(i.branches).map(b=>`${namesOf('repositories',[b.repository_id])[0]}: ${b.name}`))}${detail('Commits',list(i.commits).map(c=>`${namesOf('repositories',[c.repository_id])[0]}: ${c.sha}`))}${detail('Integration ID',i.id)}</dl></details><div class="actions">${i.status==='planned'?button('start_integration','Start',{integration:i.id}):''}${!['released','ready'].includes(i.status)?button('record_progress','Record progress',{integration:i.id})+(list(statusMetadata.transitions?.integration?.[i.status]).includes('ready')?button('complete_integration','Mark ready',{integration:i.id}):''):''}${menu('More',`${i.status!=='released'?button('transition_integration','Change status',{integration:i.id}):''}${button('update_integration','Jira keys',{integration:i.id,jira:'true'})}${button('update_integration','Edit step',{integration:i.id})}${button('record_integration_revision','Record revision',{integration:i.id})}${button('handoff','Create handoff',{integration:i.id})}`)}</div>${revisionView(i.id)}${typeof externalIntegrationPanel==='function'?fold(pluginOn('delivery')?'Git, builds & deployment':'Git',externalIntegrationPanel(i)):''}</article>`).join('')||'<p class="empty">No steps yet. Split this feature into small parts that can be released on their own.</p>'}</section>`;
}
function featureChecks(f){const gates=inFeature('gates').sort((a,b)=>a.position-b.position),checks=list(state.checks),results=list(state.results);
 return `<section class="panel"><div class="section-heading"><div><h2>Checks</h2><p class="meta">A gate groups checks. A blocking gate must pass before its steps count as ready.</p></div>${button('create_gate','+ Add gate')}</div>${gates.map(g=>{const cs=checks.filter(c=>c.gate_id===g.id);return `<article data-live-key="gate-${esc(g.id)}" class="row"><div class="row-heading"><h3>${esc(g.title)}</h3><div>${badge(g.result||'pending')} <span class="tag">${g.blocking?'Blocking':'Advisory'}</span></div></div><p>${esc(g.reason)}</p><p class="meta">${esc([g.environment_id?namesOf('environments',[g.environment_id])[0]:'',g.commit||(pluginOn('delivery')?g.deployment:'')].filter(Boolean).join(' · '))}</p><p class="meta">Covers: ${esc(namesOf('integrations',g.integration_ids).join(', '))}</p>${cs.map(c=>{const rs=results.filter(r=>r.check_id===c.id).sort((a,b)=>a.created_at.localeCompare(b.created_at));return `<div data-live-key="check-${esc(c.id)}" class="row"><div class="row-heading"><h3>${esc(c.title)}</h3>${badge(rs.at(-1)?.result||'pending')}</div><p class="meta">${esc(c.mechanism)} · ${esc(c.instructions)}</p>${button('record_check_result','Record result',{check:c.id})}<details><summary>Execution history & evidence (${rs.length})</summary>${rs.map(r=>`<div data-live-key="result-${esc(r.id)}" class="row">${badge(r.result)} <span class="meta">${who(r.actor)} · ${esc(date(r.created_at))}</span><dl>${detail(pluginOn('delivery')?'Commit / deployment':'Commit',r.commit|| (pluginOn('delivery')?r.deployment:''))}${detail('Environment',r.environment_id?namesOf('environments',[r.environment_id])[0]:'')}${detail('Steps',r.steps)}${detail('Observations',r.observations)}${detail('Logs',r.logs)}</dl>${(pluginOn('builds')?list(r.artifacts):[]).map(a=>`<p class="meta">${esc(a.kind)} · ${esc(a.label)} · ${esc(a.url)}</p>`).join('')}${['failed','blocked'].includes(r.result)?button('record_finding','Create finding',{result:r.id}):''}</div>`).join('')||'<p class="muted">No executions recorded.</p>'}</details></div>`}).join('')||'<p class="muted">No checks yet. An empty blocking gate cannot pass.</p>'}${button('add_check','+ Add check',{gate:g.id})}${typeof externalScopePanel==='function'?externalScopePanel({gate:g.id}):''}</article>`}).join('')||'<p class="muted">No checks yet. Add a gate where something must be proven before the work moves on.</p>'}</section><section class="panel"><h2>Findings</h2><p class="meta">Problems found by checks and reviews.</p>${inFeature('findings').map(x=>`<article data-live-key="finding-${esc(x.id)}" class="row"><div class="row-heading"><h3>${esc(x.title)}</h3>${badge(x.status)}</div><p>${esc(x.body)}</p><p class="meta">${esc(x.severity)} · ${x.review_source?'Codex PR #'+esc(x.review_source.pull_request):'From a failed check'} · ${x.blocks_release?'Blocks release':'Advisory'}</p><dl>${x.review_source?detail('Review comment',x.review_source.comment.url)+detail('File',x.review_source.comment.path)+detail('Reviewed commit',x.review_source.comment.commit):''}${detail('Blocks steps',namesOf('integrations',x.integration_ids))}${detail('Blocks gates',namesOf('gates',x.gate_ids))}${detail('Resolution',x.resolution)}${detail('Fix commit',x.fix_commit||x.commit)}</dl>${x.status!=='resolved'?button('resolve_finding','Resolve finding',{id:x.id}):''}</article>`).join('')||'<p class="muted">No findings recorded.</p>'}</section>${pluginOn('delivery')&&typeof flowFeaturePanel==='function'?flowFeaturePanel(f):''}`;
}
function featureNotes(){const mem=inFeature('memories');
 return `<section class="panel"><div class="section-heading"><div><h2>Notes & decisions</h2><p class="meta">What people and agents should remember, newest first.</p></div><div class="actions">${button('record_decision','+ Decision')}${button('record_discovery','+ Discovery')}${button('add_blocker','+ Blocker')}</div></div>${mem.slice().reverse().map(m=>`<article data-live-key="memory-${esc(m.id)}" class="row"><div class="row-heading"><h3>${esc(m.title||m.kind)}</h3>${badge(m.kind==='blocker'?m.status:m.kind)}</div><p class="body-copy">${esc(m.body)}</p><dl>${detail('Reason',m.reason)}${decisionDetails(m,mem)}${detail('Completed',m.completed)}${detail('Current',m.current)}${detail('Remaining',m.remaining)}${detail('Next actions',m.next)}${detail('Warnings',m.warnings)}${detail('Resolution',m.resolution)}</dl><span class="meta">${who(m.actor)} · ${esc(date(m.created_at))}${m.integration_id?` · ${esc(namesOf('integrations',[m.integration_id])[0])}`:''}</span>${m.commit||(pluginOn('delivery')?m.deployment:'')||m.session?`<p class="meta">${esc([m.commit,pluginOn('delivery')?m.deployment:'',m.session].filter(Boolean).join(' · '))}</p>`:''}${m.kind==='blocker'&&m.status!=='resolved'?button('resolve_blocker','Resolve blocker',{id:m.id}):''}</article>`).join('')||'<p class="muted spaced">Nothing recorded yet.</p>'}</section>`;
}
function featureHistory(){
 return `<section class="panel"><h2>History</h2><div class="history spaced">${inFeature('events').slice().reverse().map(e=>`<div data-live-key="event-${esc(e.id)}" class="row"><strong>${esc(statusText(e.action))}</strong><p class="meta">${who(e.actor)} · ${esc(date(e.at))}</p><details><summary>Event details</summary><pre>${esc(JSON.stringify(e.data,null,2))}</pre></details></div>`).join('')||'<p class="muted">No activity yet.</p>'}</div></section>${typeof workerHistoryPanel==='function'?workerHistoryPanel():''}`;
}
// Without a tab the record is complete; the page shows one part at a time.
function featureRecordView(f,tab=''){
 const parts={summary:featureSummary,work:featurePlan,checks:featureChecks,notes:featureNotes,history:featureHistory};
 return tab?parts[tab](f):Object.values(parts).map(part=>part(f)).join('');
}
// Form descriptors keep the named UI and command payloads aligned. Lists use one item per line.
const field=(name,label,type='text',required=false,options=[])=>({name,label,type,required,options});
const title=()=>field('title','Title','text',true);
const jiraTags=keys=>list(keys).map(k=>`<span class="tag">${esc(k)}</span>`).join(' ');
const intentFields=[title(),field('problem','Problem','textarea',true),field('goal','Goal','textarea',true),field('requirements','Requirements','lines'),field('constraints','Constraints','lines'),field('context','Architecture / context','textarea'),field('owner','Owner'),field('repositories','Repositories','repositories')];
const integrationFields=[title(),field('objective','Objective','textarea',true),field('rationale','Rationale','textarea'),field('acceptance_criteria','Acceptance criteria','lines'),field('dependencies','Dependencies','integrations'),field('remaining','Remaining work','lines'),field('owner','Owner'),field('working_areas','Working areas / file patterns','lines'),field('repositories','Repositories','repositories'),field('branches','Branches','branches'),field('commits','Commits','commits'),field('position','Plan position','number')];
const memoryBase=[title(),field('body','Details','textarea'),field('integration_id','Integration (optional)','integration'),field('commit','Related commit'),field('deployment','Related deployment'),field('session','Testing / work session')];
const forms={
 delete_product:{label:'Delete product',help:'Permanently removes this product and its features, components, mappings and development records. Audit history and shared connections remain. External repositories, images and deployments are untouched. Type the exact product name shown in the sidebar.',fields:[field('name','Confirm product name','text',true)]},
 create_product:{label:'Create product',fields:[field('name','Product name','text',true),field('description','Description','textarea')]},
 create_feature:{label:'Create feature',fields:[...intentFields,field('jira_keys','Jira keys','lines')]},update_feature:{label:'Edit feature intent',fields:[...intentFields,field('status','Feature status','feature_status',true)]},move_feature:{label:'Move to Product',help:'Review the preview before confirming the move.',fields:[field('product_id','Target Product','product',true),field('attach_repositories','Attach missing repositories','boolean')]},transition_integration:{label:'Change integration status',help:'Choose an allowed transition. Readiness requirements still apply. Released is recorded by successful release execution only.',fields:[field('status','Integration status','integration_status',true)]},
 create_integration:{label:'Add step',fields:[...integrationFields,field('jira_keys','Jira keys','lines')]},update_integration:{label:'Edit step',fields:integrationFields},
 start_integration:{label:'Start integration',help:'This records the start of implementation in the shared history.',fields:[]},
 complete_integration:{label:'Mark integration ready',help:'Readiness requires completed dependencies, no open blockers or applicable findings, and passing blocking checks. This does not deploy or release code.',fields:[]},
 record_progress:{label:'Record progress',fields:[title(),field('completed','Completed work','lines'),field('remaining','Remaining work','lines'),field('body','Notes','textarea'),field('commit','Related commit')]},
 record_decision:{label:'Record decision',fields:[...memoryBase,field('reason','Why this decision?','textarea',true)]},
 record_discovery:{label:'Record discovery',fields:memoryBase},add_blocker:{label:'Add blocker',fields:memoryBase},
 handoff:{label:'Create structured handoff',fields:[...memoryBase,field('completed','Completed work','lines'),field('current','Current work','textarea'),field('remaining','Remaining work','lines'),field('next','Next actions','lines'),field('warnings','Warnings / do not change','lines')]},
 resolve_blocker:{label:'Resolve blocker',fields:[field('body','Resolution','textarea',true)]},
 create_gate:{label:'Create verification gate',fields:[title(),field('reason','Reason for this gate','textarea',true),field('integration_ids','Integrations covered','integrations',true),field('position','Plan position','number'),field('blocking','Blocks integration readiness','boolean'),field('environment_id','Environment','environment'),field('commit','Planned commit'),field('deployment','Planned deployment')]},
 add_check:{label:'Add verification check',fields:[title(),field('mechanism','Execution mechanism','select',true,['unit','integration','e2e','browser','manual','regression','migration','smoke','custom']),field('instructions','Instructions','textarea')]},
 record_check_result:{label:'Record check result',help:'Record the actual tested commit or deployment. Each execution is preserved; reruns never overwrite earlier evidence.',fields:[field('result','Result','select',true,['passed','failed','blocked','skipped']),field('commit','Tested commit'),field('deployment','Tested deployment'),field('environment_id','Environment','environment'),field('steps','Steps performed','lines'),field('observations','Observations','textarea'),field('logs','Logs','textarea'),field('artifacts','Artifacts','artifacts')]},
 record_finding:{label:'Create finding',fields:[title(),field('severity','Severity','select',true,['minor','major','critical']),field('body','What failed?','textarea',true),field('integration_ids','Blocked integrations','integrations'),field('gate_ids','Blocked gates','gates'),field('blocks_release','Blocks release readiness','boolean')]},
 resolve_finding:{label:'Resolve finding',help:'A resolution preserves the failed result. Rerun the check to establish passing evidence.',fields:[field('body','Resolution','textarea',true),field('commit','Fix commit')]},
 create_environment:{label:'Add environment',help:'Record an arbitrary named target for this product. This does not create a cluster or namespace.',fields:[field('name','Environment name','text',true),field('cluster','Cluster'),field('namespace','Namespace')]},
 update_environment:{label:'Edit environment target',help:'Changes affect the current target. Earlier immutable composition snapshots remain unchanged.',fields:[field('name','Environment name','text',true),field('cluster','Cluster'),field('namespace','Namespace')]},
 create_application:{label:'Add component',fields:[field('name','Component name','text',true),field('kind','Component kind','component_kind',true),field('repository_id','Source repository','source_repository',true),field('path','Repository path (optional)')]},
 record_integration_revision:{label:'Record immutable revision',help:'Capture client-reported source identity, not a verified merge. Use full lowercase 40- or 64-character commit SHAs; the ordered commits must include the head. Feature branches should originate from main. Each capture preserves its own history.',fields:[field('repository_id','Repository','repository',true),field('branch','Source branch','text',true),field('base_commit','Base commit (full SHA)','text',true),field('head_commit','Head commit (full SHA)','text',true),field('commits','Ordered source commits (full SHA, one per line)','lines',true)]},
 plan_composition:{label:'Plan composition',help:'Choose exact source revisions for each application. Rows using the same repository must share the base, generated branch, and exact revision order. Empty revision selections mean base-only code. Nothing is deployed.',fields:[field('name','Composition name','text',true),field('environment_id','Target environment','environment',true)]},
 select_composition:{label:'Set desired composition',help:'This selects the immutable plan as desired intent. It does not merge, build, deploy, or claim that runtime has changed.',fields:[]},
 create_repository:{label:'Add repository',fields:[field('name','Repository name','text',true),field('url','Repository URL','url',true),field('provider','Provider','text'),field('role','Repository purpose','repository_role',true),field('note','Repository note (optional, up to 500 characters)','textarea')]},
 detach_repository:{label:'Detach repository',help:'Detaches this repository from the Product. Existing Features and Integrations keep their recorded references.',fields:[]},
 plan_release:{label:'Plan release',help:'An immutable intent record of selected ready work. This action does not merge branches or deploy.',fields:[field('name','Release name','text',true),field('integration_ids','Included integrations','product_integrations',true),field('excluded_integration_ids','Excluded active integrations','product_integrations'),field('notes','Notes','textarea')]}
};
function lifecycleOptions(kind){const entity=kind==='feature'?selectedFeature():inFeature('integrations').find(i=>i.id===currentForm?.attrs.integration);const catalog=list(statusMetadata.catalog?.[kind]);const allowed=entity?list(statusMetadata.transitions?.[kind]?.[entity.status]):catalog;return catalog.filter(s=>(!entity||s===entity.status||allowed.includes(s))&&(kind!=='integration'||s!=='released')).map(s=>({id:s,title:s}));}
function optionsFor(f,value){if(f.type==='product')return list(state.products).filter(p=>p.id!==productID);if(typeof libraryOptionsFor==='function'){const options=libraryOptionsFor(f);if(options)return f.type==='repository_role'&&!pluginOn('delivery')&&value!=='GITOPS'?options.filter(o=>o.id!=='GITOPS'):options;}if(f.type==='feature_status')return lifecycleOptions('feature');if(f.type==='integration_status')return lifecycleOptions('integration');if(typeof flowOptionsFor==='function'){const options=flowOptionsFor(f);if(options)return options;}if(typeof externalOptionsFor==='function'){const options=externalOptionsFor(f);if(options)return options;}if(f.type==='select')return f.options.map(v=>({id:v,title:v}));if(['integration','integrations'].includes(f.type))return inFeature('integrations');if(f.type==='product_integrations'){const ids=new Set(productItems('features').map(x=>x.id));return list(state.integrations).filter(x=>ids.has(x.feature_id));}if(f.type==='gates')return inFeature('gates');if(f.type==='environment')return productItems('environments');if(['repository','repositories'].includes(f.type)){const retained=new Set(list(value));return productItems('repositories').filter(r=>!r.detached_at||retained.has(r.id));}return [];}
function inputField(f,value){const id=`input-${f.name}`,req=f.required?'required':'';const multiple=['integrations','product_integrations','repositories','gates','external_systems','external_relationships','findings'].includes(f.type);let input;
 if(f.type==='boolean')return `<div class="field"><label class="check-label" for="${id}"><input type="checkbox" name="${f.name}" id="${id}" ${value!==false?'checked':''}>${esc(f.label)}</label></div>`;
 if(['product_integrations_single','component_kind','repository_role','publication_format','source_repository','library_component','publication_target','feature_status','integration_status','select','integration','integrations','product_integrations','repositories','gates','environment','repository','connection','application','gitops_repository','revision','deployment_environment','external_system','external_systems','external_relationships','instance_connection','finding','findings','scenario','scenario_target','product'].includes(f.type))input=`<select id="${id}" name="${f.name}" ${req} ${multiple?'multiple size="4"':''}>${!multiple&&!['select','component_kind','repository_role','publication_format','feature_status','integration_status'].includes(f.type)?'<option value="">Unspecified</option>':''}${optionsFor(f,value).map(o=>`<option value="${esc(o.id)}" ${(multiple?list(value).includes(o.id):value===o.id)?'selected':''}>${esc(o.title||o.name)} (${esc(o.id)})</option>`).join('')}</select>${multiple?'<span class="hint">Select multiple with Command / Control + click.</span>':''}`;
 else if(['textarea','lines','branches','commits','artifacts'].includes(f.type)){let v=value||'';if(f.type==='lines')v=list(value).join('\n');if(f.type==='branches')v=list(value).map(x=>`${x.repository_id} | ${x.name}`).join('\n');if(f.type==='commits')v=list(value).map(x=>`${x.repository_id} | ${x.sha}`).join('\n');if(f.type==='artifacts')v=list(value).map(x=>`${x.kind} | ${x.url} | ${x.label||''}`).join('\n');input=`<textarea id="${id}" name="${f.name}" ${req}>${esc(v)}</textarea>${f.type==='lines'?'<span class="hint">One item per line.</span>':f.type==='branches'||f.type==='commits'?`<span class="hint">One per line: repository ID | ${f.type==='branches'?'branch name':'commit SHA'}</span>`:f.type==='artifacts'?'<span class="hint">One per line: kind | URL | label. For example: screenshot | https://… | Payment flow</span>':''}`;}
 else input=`<input id="${id}" name="${f.name}" type="${f.type}" value="${esc(value??(f.type==='number'?0:''))}" ${req}>`;
 return `<div class="field"><label for="${id}">${esc(f.label)}${f.required?' *':''}</label>${input}</div>`;
}
function openForm(action,attrs={}){const baseForm=forms[action];if(!baseForm||!commandOn(action))return;const form=attrs.jira?{label:'Edit Jira keys',help:'One key per line, for example PROJ-123. Only links work to Jira issues; status and readiness do not change.',fields:[field('jira_keys','Jira keys','lines')]}:baseForm;const visibleFields=form.fields.filter(f=>pluginOn('delivery')||f.name!=='deployment').filter(f=>pluginOn('builds')||f.name!=='artifacts').map(f=>!pluginOn('delivery')&&action==='record_finding'&&f.name==='blocks_release'?{...f,label:'Blocks readiness'}:f);$('#save').hidden=false;$('#save').type='submit';$('#save').onclick=null;const integration=inFeature('integrations').find(i=>i.id===attrs.integration);const values=action==='update_feature'?selectedFeature():['update_integration','record_progress','transition_integration'].includes(action)?integration:action==='update_environment'?productItems('environments').find(x=>x.id===attrs.id):(typeof libraryFormValues==='function'?libraryFormValues(action,attrs):null)||(typeof flowFormValues==='function'?flowFormValues(action,attrs):null)||(typeof externalFormValues==='function'?externalFormValues(action,attrs):{});if(action==='move_feature'&&!values.attach_repositories)values.attach_repositories=false;currentForm={action,attrs,fields:visibleFields};$('#dialog-title').textContent=form.label;const offHelp={complete_integration:'Readiness requires completed dependencies, no open blockers or applicable findings, and passing blocking checks.',record_check_result:'Record the actual tested commit. Each execution is preserved; reruns never overwrite earlier evidence.',update_environment:'Changes affect the current target.',delete_product:'Permanently removes this product and its development records.',transition_integration:'Choose an allowed transition. Readiness requirements still apply.',import_repository:'Use an exact owner/repository name from the accessible repository list. APPLICATION contains application code, LIBRARY reusable packages, and MIXED both.',create_external_system:'Shared instance context for a system owned outside this product. This does not create managed code or environments.',refresh_integration_git:'Refresh linked pull requests and explicitly configured branches. Historical PRs can be refreshed even when their source branches were deleted.'};$('#form-help').textContent=!pluginOn('delivery')&&offHelp[action]||form.help||'Changes are shared with humans and agents and recorded in the audit history.';$('#fields').innerHTML=visibleFields.map(f=>inputField(f,f.name==='integration_id'?attrs.integration:values?.[f.name])).join('');if(['plan_composition','prepare_release_candidate'].includes(action)){const rows=document.createElement('div');rows.id='composition-rows';$('#fields').append(rows);const add=document.createElement('button');add.type='button';add.textContent='+ Add application row';add.onclick=()=>addCompositionRow();$('#fields').append(add);addCompositionRow();}$('#dialog').classList.toggle('composition-dialog',['plan_composition','prepare_release_candidate'].includes(action));if(typeof setupFlowForm==='function')setupFlowForm(action,attrs);if(typeof setupExternalForm==='function')setupExternalForm(action,attrs);if(typeof setupLibraryForm==='function')setupLibraryForm(action,attrs);$('#form-error').textContent='';$('#save').textContent=form.label;$('#save').classList.toggle('danger-outline',action==='delete_product');if(action==='delete_product'){$('#form-help').textContent='Permanently deletes this product and its development records. '+(pluginOn('delivery')?'External repositories and deployments are unchanged.':'External repositories are unchanged.')+' To confirm, enter: '+list(state.products).find(p=>p.id===productID)?.name;}$('#dialog').showModal();}
function closeDialog(){$('#dialog').close();$('#save').hidden=false;$('#save').classList.toggle('danger-outline',false);$('#save').type='submit';$('#save').onclick=null;currentForm=null;}
$('#close-dialog').onclick=closeDialog;$('#cancel').onclick=closeDialog;
$('#dialog').addEventListener('close',()=>{currentForm=null;$('#save').hidden=false;$('#save').type='submit';$('#save').onclick=null;});
for(const kind of ['input','change'])$('#fields').addEventListener(kind,()=>{if(currentForm?.action!=='move_feature')return;currentForm.edits=(currentForm.edits||0)+1;if(currentForm.movePreviewed){currentForm.moveConfirmed=currentForm.movePreviewed=false;$('#save').hidden=false;$('#save').textContent=forms.move_feature.label;$('#form-help').textContent=forms.move_feature.help;}});
$('#command-form').onsubmit=async e=>{e.preventDefault();if(!currentForm)return;const {action,attrs,fields}=currentForm;const data={},fd=new FormData(e.target),actor='human/local';const command={action,actor,data};let moveTargetID='';
 try{for(const f of fields){const raw=fd.get(f.name);if(['integrations','product_integrations','repositories','gates','external_systems','external_relationships','findings'].includes(f.type))data[f.name]=fd.getAll(f.name);else if(f.type==='boolean')data[f.name]=raw==='on';else if(f.type==='number')data[f.name]=Number(raw||0);else if(f.type==='lines')data[f.name]=String(raw||'').split('\n').map(x=>x.trim()).filter(Boolean);else if(['branches','commits','artifacts'].includes(f.type)){data[f.name]=String(raw||'').split('\n').filter(x=>x.trim()).map(line=>{const p=line.split('|').map(x=>x.trim());if(p.length<2||!p[0]||!p[1])throw new Error(`${f.label}: each line needs at least two values separated by |.`);return f.type==='branches'?{repository_id:p[0],name:p[1]}:f.type==='commits'?{repository_id:p[0],sha:p[1]}:{kind:p[0],url:p[1],label:p[2]||''};});}else data[f.name]=String(raw||'').trim();}
 if(action==='record_check_result'&&!data.commit&&!data.deployment)throw new Error(pluginOn('delivery')?'Enter the tested commit or deployment to preserve verification provenance.':'Enter the tested commit to preserve verification provenance.');
 if(['plan_composition','prepare_release_candidate'].includes(action))data.components=readCompositionRows(e.target);
 if(['create_feature','create_environment','create_repository','create_application','detach_repository','plan_composition','plan_release'].includes(action))command.product_id=productID;
 if(action==='move_feature'){moveTargetID=data.product_id;command.product_id=moveTargetID;delete data.product_id;command.feature_id=attrs.feature;}
 if(selectedFeature())command.feature_id=featureID();
 if(action==='delete_product'){command.product_id=productID;delete command.feature_id;}
 if(attrs.integration)command.integration_id=attrs.integration;
 if(Object.hasOwn(data,'integration_id')){if(data.integration_id)command.integration_id=data.integration_id;delete data.integration_id;}
 if(typeof transformExternalCommand==='function')transformExternalCommand(command,fd,attrs);
 if(attrs.gate)command.gate_id=attrs.gate;if(attrs.check)command.check_id=attrs.check;if(attrs.result)command.result_id=attrs.result;if(attrs.id)command.id=attrs.id;if(typeof transformFlowCommand==='function')transformFlowCommand(command,fd,attrs,e.target);if(typeof transformLibraryCommand==='function')transformLibraryCommand(command);
 if(action==='move_feature'&&!currentForm.moveConfirmed){command.data={...data,dry_run:true};const form=currentForm,edits=form.edits,preview=await request('/api/commands',command);if(currentForm!==form||form.edits!==edits)return;form.movePreviewed=true;const names={Events:'Activity history',Features:'Features',Integrations:'Integrations',Memories:'Notes and decisions',Gates:'Gates',Checks:'Checks',Results:'Results',Findings:'Findings',FeatureDependencies:'Feature dependencies',HistoryLinks:'Repository history links',Operations:'Operations',GitObservations:'Git observations',MergeRequestObservations:'Merge requests',CommitStatusObservations:'Commit statuses',OperationSteps:'Operation steps',ReviewSyncs:'Review syncs',IntegrationRevisions:'Integration revisions',Compositions:'Compositions',Builds:'Builds',Deployments:'Deployments',Releases:'Releases',DeliveryArtifacts:'Delivery artifacts',PackageArtifacts:'Package artifacts',WorkerJobs:'Worker jobs',ScenarioVersions:'Scenario versions',ScenarioRuns:'Scenario runs',IntegrationExecutions:'Integration executions',ExecutionGroups:'Execution groups',ExecutionEvents:'Execution events',ArtifactPins:'Artifact pins',ArtifactSignatures:'Artifact signatures',BuildReceipts:'Build receipts',DeploymentReceipts:'Deployment receipts',ProdPromotions:'Production promotions',DeliveryBuildRuns:'Delivery build runs',JenkinsBuildObservations:'Jenkins build observations',ArgoCDSyncEvents:'Argo CD sync events',Applications:'Applications',ComponentBuilds:'Component builds',EnvironmentBindings:'Environment bindings',Environments:'Environments',Repositories:'Repositories'};const hiddenDelivery=new Set(['Compositions','Deployments','Releases','DeliveryArtifacts','ScenarioVersions','ScenarioRuns','IntegrationExecutions','ExecutionGroups','ExecutionEvents','DeploymentReceipts','ProdPromotions','ArgoCDSyncEvents','EnvironmentBindings']);const hiddenBuilds=new Set(['Builds','PackageArtifacts','WorkerJobs','ArtifactPins','ArtifactSignatures','BuildReceipts','DeliveryBuildRuns','JenkinsBuildObservations','ComponentBuilds']);const labels=items=>list(items).map(x=>`${!pluginOn('delivery')&&hiddenDelivery.has(x.kind)||!pluginOn('builds')&&hiddenBuilds.has(x.kind)?'Other records':names[x.kind]||x.kind}: ${x.count}`).join(', ')||'none';const moved=labels(preview.moves),blocked=labels(preview.blocked_by),repos=list(preview.repositories).filter(x=>['to_attach','missing'].includes(x.status)).map(x=>x.status==='missing'?`${x.name} (missing)`:x.name).join(', ')||'none',mrLabel=items=>list(items).map(x=>`${x.repository} !${x.number}`).join(', ')||'none';$('#form-help').textContent=`Moves: ${moved}\nBlocking references: ${blocked}\nRepositories to attach: ${repos}\nMerge requests unlinked: ${mrLabel(preview.unlinked_merge_requests)}\nNewly linked: ${mrLabel(preview.newly_linked_merge_requests)}`;$('#form-error').textContent='';if(list(preview.blocked_by).length||list(preview.repositories).some(x=>x.status==='missing')){$('#save').hidden=true;return;}currentForm.moveConfirmed=true;$('#form-help').textContent+= '\nReview the preview above, then confirm to move the Feature.';$('#save').textContent='Confirm move';return;}
 $('#save').disabled=true;$('#save').textContent='Saving…';const result=await request('/api/commands',command);closeDialog();if(action==='move_feature'){productID=moveTargetID;persistProductRoute(true,location.hash);}if(action==='create_product'){productID=result.id;persistProductRoute(true,'');}if(action==='delete_product'){productID='';persistProductRoute(true,'');}
 if(action==='create_feature')location.hash=encodeURIComponent(result.id);await refresh();notice('Saved. Shared context and activity history are up to date.');
 }catch(error){$('#form-error').textContent=error.message;}finally{$('#save').disabled=false;if(currentForm)$('#save').textContent=currentForm.moveConfirmed?'Confirm move':forms[action].label;}};
$('#product').onchange=e=>{productID=e.target.value;persistProductRoute(true,['configuration','delivery','operations','pipelines','questions','settings'].includes(featureID())?location.hash:'');render();refresh();};
$('#refresh').onclick=refreshEverything;
$('.skip').onclick=e=>{e.preventDefault();$('#main').focus();};
async function showAccount(){
 if(authExpired||!authPrincipal){location.assign('/auth/login');return;}
 const oidcAdmin=authMode==='oidc'&&authPrincipal.kind==='human'&&authPrincipal.role==='admin'&&list(authPrincipal.permissions).includes('admin');
 const builtinAdmin=authMode==='builtin'&&authPrincipal.role==='admin'&&list(authPrincipal.products).includes('*');
 currentForm=null;$('#dialog').removeAttribute('data-emergency-stop');$('#save').disabled=false;$('#save').type='submit';$('#save').onclick=null;$('#dialog-title').textContent='Your account';$('#form-help').textContent='Your identity and permissions are verified by the server.';
 $('#fields').innerHTML=`<dl>${detail('Name',authName)}${detail('Email',authEmail)}${detail('Identity',authPrincipal.id)}${detail('Role',authPrincipal.role)}${detail('Products',authPrincipal.products)}${detail('Permissions',authPrincipal.permissions)}</dl>${oidcAdmin?'<h3>Service agents</h3><div id="service-agents">Loading service agents…</div>':''}<h3>${authMode==='builtin'?'API keys':'Independent agents'}</h3><div id="account-agents">Loading agents…</div>${oidcAdmin?'<h3>Keys without a living owner</h3><div id="orphan-agents">Loading keys…</div>':''}${authMode==='builtin'?'<button type="button" id="new-key">Create API key</button>':''}${oidcAdmin||builtinAdmin?`<h3>${oidcAdmin?'People':'Users'}</h3><div id="account-users">Loading users…</div>${builtinAdmin?'<button type="button" id="new-user">Create user</button>':''}`:''}${oidcAdmin?'<h3>Changes</h3><div id="account-changes">Loading changes…</div>':''}<button type="button" id="sign-out">Sign out</button>`;
 $('#save').hidden=true;$('#form-error').textContent='';$('#dialog').showModal();
 $('#sign-out').onclick=async()=>{try{await request('/auth/logout',{});closeDialog();requireSignIn();}catch(error){if(!authExpired)$('#form-error').textContent=error.message;}};
 try{const result=await request('/auth/agents');
 for(const agent of list(result.agents))if(agent.owner_name)knownNames.set(agent.owner,{name:agent.owner_name});
 const statusWords={revoked:'Revoked',owner_disabled:'Owner disabled',owner_no_access:'Owner has no access',owner_sign_in_required:'Owner must sign in'};
 const agents=list(result.agents),personalAgents=oidcAdmin?agents.filter(x=>!x.service):agents;
 $('#account-agents').innerHTML=personalAgents.map(x=>`<div class="row"><strong>${esc(x.name||x.id)}</strong>${x.service?` <span class="meta">Service agent · ${esc(x.id)}</span><p>${esc(x.purpose||'')}</p>`:''}<p class="meta">${esc(list(x.permissions).join(', '))} · ${esc(list(x.products).join(', '))}</p>${authMode==='oidc'&&oidcAdmin?`<p class="meta">Owner: ${who(x.owner)}${x.owner===authPrincipal.id?' (you)':''}</p>`:''}${authMode==='oidc'&&x.status&&x.status!=='active'?`<p>${esc(statusWords[x.status]||x.status)}</p>`:''}${authMode==='oidc'&&x.status==='active'&&x.stops_at?`<p>Stops on ${esc(date(x.stops_at))} unless ${x.owner===authPrincipal.id?'you sign in again':'the owner signs in'}</p>`:''}${x.revoked_at?(authMode==='oidc'&&x.status==='revoked'?'':'<span>Revoked</span>'):`<button type="button" data-revoke-agent="${esc(x.id)}">Revoke access</button>`}</div>`).join('')||'<p class="muted">No keys.</p>';
 if(oidcAdmin){
  const warningSeconds=Math.min(7*24*3600,(result.owner_max_idle_seconds||0)/4),now=Date.now();
  const rank=x=>x.status!=='active'&&x.status!=='revoked'?0:x.status==='active'&&x.stops_at&&warningSeconds>0&&new Date(x.stops_at).getTime()-now<=warningSeconds*1000?1:2;
  const services=agents.filter(x=>x.service).sort((a,b)=>rank(a)-rank(b)||String(a.name||a.id).localeCompare(String(b.name||b.id)));
  $('#service-agents').innerHTML=services.map(x=>`<div class="row"><strong>${esc(x.name||x.id)}</strong><p>${esc(x.purpose||'')}</p><p class="meta">${esc(x.id)}</p><p class="meta">Responsible: ${who(x.owner)} · Products: ${esc(list(x.products).join(', '))}</p><p>${x.status==='revoked'?'Revoked':x.status==='active'?(x.stops_at?`${rank(x)===1?'Stops soon: ':'Stops on '}${esc(date(x.stops_at))} unless the responsible person signs in`:'Active'):`Stopped${x.stopped_at?` on ${esc(date(x.stopped_at))}`:''}: ${esc(statusWords[x.status]||x.status||'unknown')}`}</p>${x.revoked_at?'':`<button type="button" data-transfer-agent="${esc(x.id)}">Hand over</button> <button type="button" data-service-revoke="${esc(x.id)}">Revoke access</button>`}</div>`).join('')||'<p class="muted">No service agents.</p>';
 }
 if(authMode==='oidc'&&oidcAdmin&&result.owner_max_idle_seconds===0)$('#account-agents').insertAdjacentHTML('beforeend','<p>No sign-in limit is set. Agents of a person who has left keep working until an administrator disables that person.</p>');
 const accountAction=async(path,id)=>{try{await request(path,{id});await showAccount();}catch(error){if(!authExpired)$('#form-error').textContent=error.message;}};
 for(const b of document.querySelectorAll('[data-revoke-agent]'))b.onclick=()=>accountAction('/auth/agents/revoke',b.dataset.revokeAgent);
 const form=(title,html,onSubmit,trigger=null)=>{ $('#dialog').removeAttribute('data-emergency-stop');$('#dialog-title').textContent=title;$('#form-help').textContent='';$('#fields').innerHTML=html;$('#form-error').textContent='';$('#save').hidden=false;$('#save').disabled=false;$('#save').type='button';$('#save').textContent=title;let inFlight=false;$('#save').onclick=async()=>{if(inFlight)return;inFlight=true;$('#save').disabled=true;if(trigger)trigger.disabled=true;try{await onSubmit();if(trigger)trigger.disabled=false;}catch(e){$('#form-error').textContent=e.message;inFlight=false;$('#save').disabled=false;if(trigger)trigger.disabled=false;}};};
 const opts=(name,label,value='')=>`<label>${label}<input id="${name}" value="${esc(value)}"></label>`;
 const plainList=value=>list(value).length?list(value).map(esc).join(', '):'none';
 const previewCount=value=>typeof value==='number'?String(value):'unknown';
 const showLinkPreview=(preview,personID,accountID,trigger)=>{
  const person=preview.person||{},account=preview.account||{},counts=preview.private_products||{};
  const agents=list(preview.agents).map(a=>`<li>${esc(a.name||a.id)} (${esc(a.id)}) from ${esc(a.from)}: ${esc(a.status_after||a.status)}</li>`).join('')||'<li>none</li>';
  const html=`<p>${esc(person.name||person.id)} keeps the old ID <strong>${esc(person.id)}</strong>. The linked account ${esc(account.name||account.id)} (${esc(account.id)}) uses that person ID.</p><p class="meta">Account email: ${esc(account.email||'none')}</p><p>Role: ${esc(preview.role)} · Products: ${plainList(preview.products)} · Permissions: ${plainList(preview.permissions)}</p><p>${preview.disabled?'The person stays disabled.':'The person is enabled.'}</p><p>Agents after linking:</p><ul>${agents}</ul><p>Private Products: person ${previewCount(counts.person)}; account ${previewCount(counts.account)}. ${counts.person==null||counts.account==null?'Number unknown where shown as unknown.':''}</p><p><strong>Link first, then work.</strong> Orchestrators and execution groups started under the new account before the link are not carried over: assign those Integrations again and create the group anew.</p>`;
  form('Link account',html,async()=>{await request('/auth/people/link',{account:accountID,person:personID,preview:false});if(accountID===authPrincipal.id){location.reload();return;}await showAccount();},trigger);
  $('#save').textContent='Link account';
 };
 const openLink=(person,accounts,trigger)=>{
  const ordered=[...accounts].sort((a,b)=>{
   const match=x=>Number(!!person.name&&x.name===person.name)+Number(!!person.email&&x.email===person.email);
   return match(b)-match(a)||String(a.name||a.id).localeCompare(String(b.name||b.id));
  });
  const choices=ordered.map(a=>{
   const notes=[person.name&&a.name===person.name?'same name':'',person.email&&a.email===person.email?'same email':''].filter(Boolean);
   return `<label class="check-label"><input type="radio" name="link-account" value="${esc(a.id)}"><span>${esc(a.name||a.id)} · ${esc(a.email||'no email')} · ${esc(a.id)} · Last sign-in: ${esc(a.last_sign_in?date(a.last_sign_in):'never')}${notes.length?` · ${esc(notes.join(', '))}`:''}</span></label>`;
  }).join('')||'<p>No unlinked accounts have signed in.</p>';
  form('Preview link',`<p>Link an account to ${esc(person.name||person.id)} (${esc(person.id)}). Choose the verified provider account; names and email are hints only.</p>${choices}`,async()=>{
   const accountID=document.querySelector('[name="link-account"]:checked')?.value;
   if(!accountID)throw new Error('Choose an account.');
   const preview=await request('/auth/people/link',{account:accountID,person:person.id,preview:true});
   showLinkPreview(preview,person.id,accountID,trigger);
  },trigger);
 };
 const openUnlink=(person,trigger)=>{
  const name=esc(person.name||person.id),stops=person.stops_at_after_unlink;
  const keys=person.disabled_at?`${name} is disabled, so their keys do not work. The account becomes disabled too.`:!stops?`Keys of ${name} keep working with no time limit.`:new Date(stops)>new Date()?`Keys of ${name} keep working until ${esc(date(stops))}.`:`Keys of ${name} stop at once: their sign-in limit has passed.`;
  const services=agents.filter(a=>a.service&&!a.revoked_at&&a.owner===person.id);
  form('Unlink account',`<p>${name} (${esc(person.id)}) will have no account. The account ${esc(person.linked_account.name||person.linked_account.id)} returns to its own ID.</p><p>${keys}</p>${services.length?`<p>These service agents stop at once, because nobody answers for them: ${services.map(a=>esc(a.name||a.id)).join(', ')}. Hand them over first if they must continue.</p>`:''}${person.disabled_at?'':`<label class="check-label"><input type="checkbox" id="unlink-disable"><span>Also disable ${name}, so these keys stop now</span></label>`}`,async()=>{
   await request('/auth/people/unlink',{account:person.linked_account.id,disable:!!$('#unlink-disable')?.checked});
   if(person.id===authPrincipal.id){location.reload();return;}
   await showAccount();
  },trigger);
 };
 const openTransfer=(agent,people,trigger)=>{
  const choices=people.filter(u=>u.living&&(!agent.service||u.id!==agent.owner)).map(u=>`<label class="check-label"><input type="radio" name="transfer-to" value="${esc(u.id)}"><span>${esc(u.name||u.id)} · ${esc(u.id)}</span></label>`).join('')||'<p>No living account is available.</p>';
  form('Preview transfer',`<p>Transfer ${esc(agent.name||agent.id)} (${esc(agent.id)}) to:</p>${choices}`,async()=>{
   const to=document.querySelector('[name="transfer-to"]:checked')?.value;
   if(!to)throw new Error('Choose a living owner.');
   const preview=await request('/auth/agents/transfer',{id:agent.id,to,preview:true});
   const person=people.find(u=>u.id===to);
   form('Transfer key',`<p>Products: ${plainList(preview.products)}</p><p>Permissions: ${plainList(preview.permissions)}</p>${agent.service?`<p>Private Products that name this agent: ${previewCount(preview.private_products)}. They stay with this key after handover.</p><p>Whoever has this key keeps using it on behalf of ${esc(person?.name||to)}. The key does not inherit their private Products.</p>`:`<p>Whoever has this key keeps using it, now on behalf of ${esc(person?.name||to)}, including their private Products.</p>`}<p>Transfer only a key from a computer you control, otherwise revoke it.</p>`,async()=>{await request('/auth/agents/transfer',{id:agent.id,to,preview:false});await showAccount();},trigger);
  },trigger);
 };
 if(authMode==='builtin') $('#new-key').onclick=()=>form('Create API key',opts('key-name','Name')+opts('key-perms','Permissions (comma separated)',list(authPrincipal.permissions).filter(x=>x!=='admin').join(',')),async()=>{const key=await request('/auth/keys',{name:$('#key-name').value,permissions:$('#key-perms').value.split(',').map(x=>x.trim()).filter(Boolean),products:authPrincipal.products});form('API key issued','<p class="hint">Copy this token now. It will not be shown again.</p><label>Token<input id="issued-token" readonly></label>',async()=>closeDialog());$('#issued-token').value=key.token;},$('#new-key'));
 if(oidcAdmin||builtinAdmin){const users=await request('/auth/users');
 const productName=id=>list(state.products).find(x=>x.id===id)?.name||id;
 const productLabel=u=>!u.products_assigned&&authMode==='oidc'?'default':list(u.products).includes('*')?'all':!list(u.products).length?'none':list(u.products).map(productName).join(', ');
 const allPeople=list(users.users),unlinkedAccounts=allPeople.filter(u=>u.kind==='account'&&!u.linked_account&&u.last_sign_in);
 $('#account-users').innerHTML=allPeople.map(u=>`<div class="row"><strong>${esc(u.id==='human/admin'?'Builtin administrator':u.name||u.id)}</strong>${u.id===authPrincipal.id?' (you)':''}${u.email?` <span class="meta">${esc(u.email)}</span>`:''}<p class="meta">${u.name?`${esc(u.id)} · `:''}${esc(u.role)} · Products: ${esc(productLabel(u))}</p>${oidcAdmin&&(u.kind!=='builtin'||u.linked_account)?`<p class="meta">${u.last_sign_in?`Last sign-in: ${esc(date(u.last_sign_in))}`:'Has not signed in since the update'}</p>`:''}${oidcAdmin&&u.kind==='builtin'?`<p class="meta">${u.linked_account?`Account: ${esc(u.linked_account.name||u.linked_account.id)} · ${esc(u.linked_account.email||'no email')} · ${esc(u.linked_account.id)}`:'No account'}</p>`:''}${u.disabled_at?'<span>Disabled</span> ':''}${u.no_access_at?'<span>No access</span> ':''}${builtinAdmin&&u.id==='human/admin'?`<p class="meta">This concerns only sign-in through the provider: an account linked to this record cannot sign in there until the record is enabled. The builtin administrator itself works.</p><button type="button" data-enable-user="${esc(u.id)}">Enable</button>`:u.id===authPrincipal.id?'':`<button type="button" data-products-user="${esc(u.id)}">Products</button>${u.disabled_at?`<button type="button" data-enable-user="${esc(u.id)}">Enable</button>`:`<button type="button" data-disable-user="${esc(u.id)}">Disable</button>`}${builtinAdmin?`<button type="button" data-user-key="${esc(u.id)}">Issue sign-in key</button>`:''}`}${oidcAdmin&&u.kind==='builtin'?(u.linked_account?`<button type="button" data-unlink-account="${esc(u.linked_account.id)}" data-unlink-person="${esc(u.id)}">Unlink</button>`:`<button type="button" data-link-person="${esc(u.id)}">Link account</button>`):''}</div>`).join('')||'<p class="muted">No people.</p>';
 if(oidcAdmin){
  const orphaned=agents.filter(a=>!a.service&&!a.revoked_at&&a.owner_living===false);
  $('#orphan-agents').innerHTML=(orphaned.length?'<p class="muted">Link people first: a linked person gets their keys back. Transfer or revoke only what is left.</p>':'')+orphaned.map(a=>`<div class="row"><strong>${esc(a.name||a.id)}</strong><p class="meta">${esc(a.id)} · Owner: ${who(a.owner)}</p><button type="button" data-transfer-agent="${esc(a.id)}">Transfer</button> <button type="button" data-orphan-revoke="${esc(a.id)}">Revoke</button></div>`).join('')||'<p class="muted">No keys without a living owner.</p>';
  for(const b of document.querySelectorAll('[data-transfer-agent]'))b.onclick=()=>openTransfer(result.agents.find(a=>a.id===b.dataset.transferAgent),allPeople,b);
  for(const b of document.querySelectorAll('[data-orphan-revoke]'))b.onclick=()=>accountAction('/auth/agents/revoke',b.dataset.orphanRevoke);
  for(const b of document.querySelectorAll('[data-service-revoke]'))b.onclick=()=>accountAction('/auth/agents/revoke',b.dataset.serviceRevoke);
  for(const b of document.querySelectorAll('[data-link-person]'))b.onclick=()=>openLink(allPeople.find(u=>u.id===b.dataset.linkPerson),unlinkedAccounts,b);
  for(const b of document.querySelectorAll('[data-unlink-account]'))b.onclick=()=>openUnlink(allPeople.find(u=>u.id===b.dataset.unlinkPerson),b);
  const changes=await request('/auth/changes'),changeRows=[...list(changes.changes)].sort((a,b)=>Number(b.id)-Number(a.id));
  const ids=new Set();
  for(const change of changeRows){
   ids.add(change.by_id);
   for(const [key,value] of Object.entries(change.details||{}))if(['person','account','from','to','owner','id'].includes(key))ids.add(value);
  }
  const missing=[...ids].filter(id=>typeof id==='string'&&/^(human|agent)\//.test(id)&&!knownNames.has(id));
  for(let n=0;n<missing.length;n+=200){const batch=missing.slice(n,n+200),answer=await request('/auth/names',{ids:batch});for(const id of batch)knownNames.set(id,answer.names?.[id]||null);}
  const changeValue=(key,value)=>typeof value==='string'&&['person','account','from','to','owner','id'].includes(key)?`${who(value)}${knownNames.get(value)?` (${esc(value)})`:''}`:esc(Array.isArray(value)?value.join(', '):JSON.stringify(value));
  $('#account-changes').innerHTML=changeRows.map(change=>{
   const title=change.action==='emergency_sign_in'?'Emergency sign-in':change.action==='emergency_sign_in_refused'?'Emergency sign-in refused':change.action;
   const details=change.action==='emergency_sign_in'?`Session ends at ${esc(date(change.details?.session_end))}`:change.action==='emergency_sign_in_refused'?'An invalid emergency token was entered.':Object.entries(change.details||{}).map(([key,value])=>`${esc(key)}: ${changeValue(key,value)}`).join(' · ');
   return `<div class="row"><strong>${esc(title)}</strong> <span class="meta">${esc(date(change.at))}</span><p class="meta">By ${who(change.by_id)}</p><p>${details}</p></div>`;
  }).join('')||'<p class="muted">No changes.</p>';
 }
 for(const b of document.querySelectorAll('[data-products-user]'))b.onclick=()=>{
  const user=users.users.find(u=>u.id===b.dataset.productsUser);
  const available=list(state.products).map(x=>x.id).filter(id=>list(authPrincipal.products).includes('*')||list(authPrincipal.products).includes(id));
  const assigned=user.products_assigned?list(user.products):[];
  const choices=[...new Set([...available,...assigned])].sort();
  const mode=!user.products_assigned&&authMode==='oidc'?'default':assigned.includes('*')?'all':'only';
  const html=`<p>Products for ${esc(user.name||user.id)} <span class="meta">${esc(user.id)}</span></p>${authMode==='oidc'?`<label class="check-label"><input type="radio" name="products-mode" value="default" ${mode==='default'?'checked':''}> Use the default</label>`:''}${list(authPrincipal.products).includes('*')?`<label class="check-label"><input type="radio" name="products-mode" value="all" ${mode==='all'?'checked':''}> All products</label>`:''}<label class="check-label"><input type="radio" name="products-mode" value="only" ${mode==='only'?'checked':''}> Only these</label><div id="products-choices">${choices.filter(id=>id!=='*').map(id=>`<label class="check-label"><input type="checkbox" value="${esc(id)}" data-product-choice ${assigned.includes(id)?'checked':''}> ${esc(productName(id))} <small>${esc(id)}</small>${available.includes(id)?'':' (not on this page)'}</label>`).join('')}</div><p id="products-none" class="hint">This person and their agents will see nothing.</p>`;
  form('Products',html,async()=>{
   const choice=document.querySelector('[name="products-mode"]:checked')?.value;
   const body=choice==='default'?{id:user.id,use_default:true}:{id:user.id,products:choice==='all'?['*']:[...document.querySelectorAll('[data-product-choice]:checked')].map(x=>x.value)};
   await request('/auth/users/products',body);await showAccount();
  },b);
  $('#save').textContent='Save';
  const updateChoices=()=>{const only=document.querySelector('[name="products-mode"]:checked')?.value==='only';$('#products-choices').hidden=!only;$('#products-none').hidden=!only||!!document.querySelector('[data-product-choice]:checked');};
  for(const input of document.querySelectorAll('[name="products-mode"], [data-product-choice]'))input.onchange=updateChoices;
  updateChoices();
 };
 for(const b of document.querySelectorAll('[data-disable-user]'))b.onclick=()=>{
  const person=allPeople.find(u=>u.id===b.dataset.disableUser),services=oidcAdmin?agents.filter(a=>a.service&&!a.revoked_at&&a.owner===person.id):[];
  if(!services.length)return accountAction('/auth/users/disable',person.id);
  form('Disable person',`<p>Disabling ${esc(person.name||person.id)} (${esc(person.id)}) stops these service agents at once.${isEmergencySession()?'':' Hand them over first if they must continue.'}</p><ul>${services.map(a=>`<li>${esc(a.name||a.id)} — ${esc(a.purpose||'')} <button type="button" data-disable-handover="${esc(a.id)}">Hand over</button></li>`).join('')}</ul>`,async()=>{await request('/auth/users/disable',{id:person.id});await showAccount();},b);$('#dialog').setAttribute('data-emergency-stop','');
  for(const handover of document.querySelectorAll('[data-disable-handover]'))handover.onclick=()=>openTransfer(services.find(a=>a.id===handover.dataset.disableHandover),allPeople,handover);
 };
 for(const b of document.querySelectorAll('[data-enable-user]'))b.onclick=()=>accountAction('/auth/users/enable',b.dataset.enableUser);
 if(builtinAdmin){for(const b of document.querySelectorAll('[data-user-key]'))b.onclick=()=>{const user=users.users.find(u=>u.id===b.dataset.userKey);form('Issue sign-in key',opts('key-name','Name')+opts('key-perms','Permissions',list(user.permissions).join(',')),async()=>{const key=await request('/auth/keys',{name:$('#key-name').value,user_id:user.id,permissions:$('#key-perms').value.split(',').map(x=>x.trim()).filter(Boolean),products:user.products,sign_in:true});form('Sign-in key issued','<p class="hint">Copy this token now. It will not be shown again.</p><label>Token<input id="issued-token" readonly></label>',async()=>closeDialog());$('#issued-token').value=key.token;},b);};
 $('#new-user').onclick=()=>form('Create user',opts('user-name','Name')+'<label>Role<select id="user-role"><option>member</option><option>admin</option></select></label>'+opts('user-products','Products (comma separated)',list(authPrincipal.products).join(','))+opts('user-perms','Permissions (comma separated)',pluginOn('delivery')?'read,write,deploy':'read,write'),async()=>{await request('/auth/users',{name:$('#user-name').value,role:$('#user-role').value,products:$('#user-products').value.split(',').map(x=>x.trim()).filter(Boolean),permissions:$('#user-perms').value.split(',').map(x=>x.trim()).filter(Boolean)});await showAccount();},$('#new-user'));}}
 }catch(error){if(!authExpired)$('#form-error').textContent=error.message;}
}
$('#identity').onclick=()=>{if(authMode==='oidc'||authMode==='builtin'){showAccount();return;}currentForm=null;$('#dialog-title').textContent='Access token';$('#form-help').textContent='The token applies only to this browser tab. This is not a sign-in form.';$('#fields').innerHTML='<p class="hint">Web actions are recorded as human/local. API and MCP actions default to agent. These labels are attribution, not authentication.</p>'+inputField(field('token','Control Plane access token (optional)','password'),sessionStorage.getItem('rc-token')||'')+'<p id="token-help" class="hint">Enter the token configured by the Control Plane operator only if this server requires one. This is not a GitHub token. Leave blank for a local server without access protection.</p><button type="button" class="primary" id="save-identity">Save access token</button>';$('#save').hidden=true;$('#form-error').textContent='';$('#dialog').showModal();$('#input-token').setAttribute('aria-describedby','token-help');$('#save-identity').onclick=()=>{sessionStorage.setItem('rc-token',$('#input-token').value);closeDialog();refresh();};};
document.addEventListener('click',async e=>{const tab=e.target.closest('[data-config-tab]');if(tab){configurationTab=tab.dataset.configTab||'topology';render();return;}const b=e.target.closest('[data-action]');if(b){if(b.dataset.action==="review_feature"){try{await request("/api/commands",{action:"review_feature",feature_id:b.dataset.feature,data:{}});await refresh();notice("Feature confirmed.");}catch(error){notice(error.message,true);}return;}openForm(b.dataset.action,b.dataset);return;}if(e.target.closest('[data-resume]')){try{const context=await request(`/api/features/${encodeURIComponent(featureID())}/context`);currentForm=null;$('#dialog-title').textContent='Agent resume context';$('#form-help').textContent='This deterministic context is also available to coding agents through MCP resume.';$('#fields').innerHTML=`<pre>${esc(JSON.stringify(context,null,2))}</pre>`;$('#form-error').textContent='';$('#save').hidden=true;$('#dialog').showModal();}catch(error){notice(error.message,true);}}});
window.addEventListener('hashchange',restoreProductRoute);
window.addEventListener('popstate',restoreProductRoute);
loadIdentity().then(()=>{if(!authExpired)refresh();});

function applicationView(xs) {
 return xs.map(a=>`<article data-live-key="component-${esc(a.id)}" class="row"><h3>${esc(a.name)}</h3><dl>${detail('Kind',a.kind||'APPLICATION')}${detail('Repository',repositoryName(a.repository_id))}${detail('Path',a.path||'/')}</dl>${pluginOn('builds')&&typeof externalApplicationActions==='function'?externalApplicationActions(a):''}<span class="meta">${esc(a.id)}</span></article>`).join('')||(pluginOn('builds')?'<p class="muted">No components yet. Define applications for environments or libraries for package publication.</p>':'<p class="muted">No components yet. Define applications and libraries here.</p>');
}
function repositoryName(id){const r=list(state.repositories).find(x=>x.id===id);return r?`${r.name} (${r.id})`:id;}
function revisionLabel(r){const i=list(state.integrations).find(x=>x.id===r.integration_id),f=list(state.features).find(x=>x.id===r.feature_id||x.id===i?.feature_id);return `${f?.title||r.feature_id} / ${i?.title||r.integration_id} · ${r.head_commit}`;}
function revisionView(integrationID){
 const revisions=list(state.integration_revisions).filter(r=>r.integration_id===integrationID);
 return `<details><summary>Immutable revisions (${revisions.length})</summary>${revisions.map(r=>`<article class="row"><p class="revision-label">${esc(r.id)}</p><dl>${detail('Repository',repositoryName(r.repository_id))}${detail('Branch',r.branch)}${detail('Base commit',r.base_commit)}${detail('Head commit',r.head_commit)}${detail('Included commits',r.commits)}</dl><span class="meta">${who(r.actor)} · ${esc(date(r.created_at))}</span></article>`).join('')||(pluginOn('delivery')?'<p class="muted">No immutable revisions recorded. Record exact code before planning a composition.</p>':'<p class="muted">No immutable revisions recorded.</p>')}</details>`;
}

function compositionView(xs){
 return xs.slice().reverse().map(c=>{
 const target=c.environment_snapshot||{},isDesired=productItems('environments').some(e=>e.desired_composition_id===c.id);
 return `<article data-live-key="composition-${esc(c.id)}" class="row"><div class="row-heading"><div><h3>${esc(c.name)}</h3><span class="meta">${esc(c.id)} · ${who(c.actor)} · ${esc(date(c.created_at))}</span></div><span class="tag">${typeof flowCompositionStatus==='function'?esc(flowCompositionStatus(c)):'Planned / not deployed'}</span></div><p>Target: <strong>${esc(target.name||c.environment_id)}</strong> · ${esc(target.cluster||'cluster unspecified')} / ${esc(target.namespace||'namespace unspecified')}</p>${typeof flowCompositionActions==='function'?flowCompositionActions(c):''}${isDesired?'<p class="planning-note">Selected as desired. Reconciled and runtime state remain separate observations.</p>':button('select_composition','Set desired',{id:c.id})}${list(c.components).map(component=>{const app=list(c.application_snapshots).find(a=>a.id===component.application_id);return `<div class="snapshot"><h3>${esc(app?.name||component.application_id)}</h3><dl>${detail('Application / repository / path',`${component.application_id} · ${app?.repository_id||''} · ${app?.path||'/'}`)}${detail('Base reference',component.base_ref)}${detail('Pinned base commit',component.base_commit)}${detail('Generated target branch',component.target_branch)}</dl>${list(component.revision_ids).map(id=>{const r=list(c.revision_snapshots).find(x=>x.id===id);return r?`<details><summary>${esc(r.integration_id)} · ${esc(r.head_commit)}</summary><dl>${detail('Captured revision',r.id)}${detail('Source branch',r.branch)}${detail('Source base',r.base_commit)}${detail('Source head',r.head_commit)}${detail('Ordered source commits',r.commits)}</dl><span class="meta">${who(r.actor)} · ${esc(date(r.created_at))}</span></details>`:`<p class="revision-label">${esc(id)}</p>`;}).join('')||'<p class="muted">Base-only application: no integration revisions selected.</p>'}</div>`}).join('')}<details><summary>Exact immutable snapshots</summary><pre>${esc(JSON.stringify({environment:c.environment_snapshot,applications:c.application_snapshots,revisions:c.revision_snapshots,components:c.components},null,2))}</pre></details></article>`;
 }).join('')||'<p class="muted">No compositions planned. Capture integration revisions, then choose which exact work belongs in each application and environment.</p>';
}
let compositionRowSequence=0;
function addCompositionRow(){
 const index=++compositionRowSequence,id=`composition-${index}`,row=document.createElement('fieldset');row.className='application-row';
 row.innerHTML=`<legend>Component row ${index}</legend><div class="field"><label for="${id}-application">Component *</label><select id="${id}-application" data-component-field="application_id" required><option value="">Choose a component</option>${productItems('applications').filter(a=>a.kind!=='LIBRARY').map(a=>`<option value="${esc(a.id)}">${esc(a.name)} · ${esc(repositoryName(a.repository_id))}</option>`).join('')}</select></div><p class="meta" data-repository-note>Select a component to see its repository revisions.</p><div class="form-grid"><div class="field"><label for="${id}-base-ref">Base reference *</label><input id="${id}-base-ref" data-component-field="base_ref" value="main" required></div><div class="field"><label for="${id}-target">Generated target branch *</label><input id="${id}-target" data-component-field="target_branch" placeholder="generated/dev" pattern="generated/.+" required></div></div><div class="field"><label for="${id}-base">Pinned base commit (full SHA) *</label><input id="${id}-base" data-component-field="base_commit" pattern="([a-f0-9]{40}|[a-f0-9]{64})" required></div><div class="field"><label for="${id}-revisions">Integration revisions, in composition order</label><select id="${id}-revisions" data-component-field="revision_ids" multiple size="5"></select><span class="hint">Command / Control + click to select several. Select none for base-only code. Source revisions are client-reported until a Git adapter verifies them.</span></div><div class="actions"><button type="button" data-move="up">Move selected up</button><button type="button" data-move="down">Move selected down</button><button type="button" data-remove-row>Remove application row</button></div>`;
 row.querySelector('[data-component-field="application_id"]').onchange=e=>{
 const app=productItems('applications').find(a=>a.id===e.target.value),select=row.querySelector('[data-component-field="revision_ids"]');
 select.innerHTML=list(state.integration_revisions).filter(r=>r.product_id===productID&&r.repository_id===app?.repository_id&&(currentForm?.action!=='prepare_release_candidate'||['ready','released'].includes(list(state.integrations).find(i=>i.id===r.integration_id)?.status))).map(r=>`<option value="${esc(r.id)}">${esc(revisionLabel(r))}</option>`).join('');
 row.querySelector('[data-repository-note]').textContent=app?`${repositoryName(app.repository_id)} · Path ${app.path||'/'} · ${select.options.length} captured revisions available`:'Select a component to see its repository revisions.';
 };
 row.querySelector('[data-remove-row]').onclick=()=>row.remove();
 for(const direction of ['up','down'])row.querySelector(`[data-move="${direction}"]`).onclick=()=>{
 const select=row.querySelector('[data-component-field="revision_ids"]'),options=Array.from(select.options);if(direction==='down')options.reverse();
 for(const option of options){const sibling=direction==='up'?option.previousElementSibling:option.nextElementSibling;if(option.selected&&sibling&&!sibling.selected){if(direction==='up')select.insertBefore(option,sibling);else select.insertBefore(sibling,option);}}
 };
 $('#composition-rows').append(row);
}
function readCompositionRows(form){
 const components=Array.from(form.querySelectorAll('.application-row')).map(row=>{
 const value=name=>row.querySelector(`[data-component-field="${name}"]`).value.trim();
 return {application_id:value('application_id'),base_ref:value('base_ref'),base_commit:value('base_commit'),target_branch:value('target_branch'),revision_ids:Array.from(row.querySelector('[data-component-field="revision_ids"]').selectedOptions).map(o=>o.value)};
 });
 if(!components.length)throw new Error('Add at least one application row.');
 if(new Set(components.map(c=>c.application_id)).size!==components.length)throw new Error('Each application can appear only once.');
 for(const c of components){if(!c.application_id||!c.base_ref)throw new Error('Every application row needs an application and base reference.');if(!/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(c.base_commit))throw new Error('Each pinned base commit must be a full lowercase 40- or 64-character SHA.');if(!c.target_branch.startsWith('generated/'))throw new Error('Target branches must begin with generated/.');}
 return components;
}
