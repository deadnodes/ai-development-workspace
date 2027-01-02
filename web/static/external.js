'use strict';
// Provider UI reads persisted observations and submits the same application commands as MCP.
function operationsView(){
 const operations=productItems('operations').filter(op=>!isBackgroundOperation(op)&&(pluginOn('delivery')||['CREATE_BRANCH','PIN_REVISION'].includes(op.kind)));
 const active=operations.filter(op=>!operationTerminal(op.status)),failed=operations.filter(op=>['FAILED','BLOCKED'].includes(op.status)),history=operations.filter(op=>operationTerminal(op.status)&&!['FAILED','BLOCKED'].includes(op.status)).slice().reverse().slice(0,20);
 return `<div class="page-heading"><div><h1>Activity</h1><p class="muted">${pluginOn('delivery')?'Only delivery work and actionable failures appear here. Git, repository and runtime observations run automatically; branch drift stays in Git context and does not fill this list.':'Git operations and actionable failures appear here. Repository observations run automatically.'}</p></div><div class="actions">${pluginOn('delivery')?'<a href="#delivery">Environments →</a>':''}<button data-load-attention>Update attention list</button></div></div><div id="attention-summary">${attentionView(attentionResults.get(productID))}</div>${active.length?`<section><div class="section-heading"><h2>Active work</h2><span class="meta">${active.length}</span></div>${active.map(operationCard).join('')}</section>`:''}${failed.length?`<section><div class="section-heading"><h2>Failed or blocked</h2><span class="meta">${failed.length}</span></div>${failed.map(operationCard).join('')}</section>`:''}${history.length?`<section><div class="section-heading"><h2>${pluginOn('delivery')?'Recent delivery history':'Recent Git history'}</h2><span class="meta">last ${history.length}</span></div>${history.map(operationCard).join('')}</section>`:''}${!active.length&&!failed.length&&!history.length?(pluginOn('delivery')?'<p class="empty">No delivery operations for this product yet. Background synchronization is automatic.</p>':'<p class="empty">No Git operations for this product yet. Background synchronization is automatic.</p>'):''}${!pluginOn('delivery')&&typeof managedBranchesPanel==='function'?managedBranchesPanel():''}${typeof workerHistoryPanel==='function'?workerHistoryPanel():''}`;
}
const backgroundOperationKinds=new Set(['REFRESH_GIT','REFRESH_REPOSITORY_GIT','REFRESH_RUNTIME']);
function isBackgroundOperation(op){return backgroundOperationKinds.has(op.kind);}
function operationTerminal(status){return ['SUCCEEDED','FAILED','BLOCKED','CANCELLED','ARTIFACT_READY','GITOPS_APPLIED','DEPLOYED'].includes(status);}
function operationCard(op){
 const title=operationTitle(op);
 return `<article data-live-key="operation-${esc(op.id)}" class="panel"><div class="row-heading"><div><h2 title="${esc(title)}">${esc(statusText(title))}</h2><p class="meta">${who(op.actor)} · ${when(op.updated_at||op.created_at)}</p></div><div>${badge(op.status||'unknown')} ${op.deployment_state?badge(op.deployment_state):''}</div></div><dl>${detailWho('Requested by',op.requested_by||op.actor)}${detail('Current step',op.current_step||op.phase)}${detail('Step',namesOf('integrations',[op.integration_id].filter(Boolean)).join(''))}${detail('Repository',namesOf('repositories',[op.repository_id].filter(Boolean)).join(''))}${detail('Environment',namesOf('environments',[op.environment_id].filter(Boolean)).join(''))}${detail('Error / attention',op.detail||op.error||op.message)}${detail('Desired GitOps commit',op.gitops_result?.commit_sha||op.gitops_commit||op.desired_commit)}</dl>${(list(op.steps).length?op.steps:list(state.operation_steps).filter(s=>s.operation_id===op.id)).map(step=>`<div class="row"><div class="row-heading"><strong>${esc(step.name||step.phase||step.kind)}</strong>${badge(step.status||'pending')}</div><p>${esc(step.detail||step.message||step.error||'')}</p><details><summary>Step evidence</summary><pre>${esc(JSON.stringify(step,null,2))}</pre></details></div>`).join('')}${intelligenceOperationPreview(op)}<details><summary>${op.kind==='INTELLIGENCE'?'Persisted operation metadata':'Full persisted operation'}</summary><pre>${esc(JSON.stringify(operationDisplayMetadata(op),null,2))}</pre></details></article>`;
}
function operationTitle(op){return op.kind||op.action||'Operation';}

// Drafts are fetched only on explicit request. Decoded customer text lives in
// this view's DOM, not state, browser storage or a cross-product result cache.
const intelligencePreviewReads=new Map();
const intelligencePreviewLimit=512*1024;
function operationDisplayMetadata(op){
 if(!op.intelligence)return op;
 const {input_ciphertext,result_ciphertext,...metadata}=op.intelligence;
 return {...op,intelligence:metadata};
}
function intelligenceOperationPreview(op){
 if(op.product_id!==productID||op.kind!=='INTELLIGENCE'||op.intelligence?.kind!=='release_notes')return '';
 const target=`intelligence-preview-${encodeURIComponent(op.id)}`;
 return `<div class="actions"><button type="button" data-intelligence-preview="${esc(op.id)}" aria-controls="${esc(target)}" aria-expanded="false">Preview customer release notes</button></div><section id="${esc(target)}" class="row" data-intelligence-result hidden aria-label="Customer release notes preview"></section>`;
}
function intelligencePreviewCredential(){return JSON.stringify([authMode,browserToken(),authPrincipal?.id||'',authCSRF,authExpired]);}
function intelligencePreviewStamp(op){return JSON.stringify([op.updated_at,op.status,op.intelligence?.input_fingerprint,op.intelligence?.result_fingerprint]);}
function clearIntelligencePreview(record){
 record.controller.abort();clearTimeout(record.timeout);
 record.target.replaceChildren();record.target.hidden=true;record.button.setAttribute('aria-expanded','false');
 if(intelligencePreviewReads.get(record.id)===record)intelligencePreviewReads.delete(record.id);
}
function clearIntelligencePreviews(){for(const record of intelligencePreviewReads.values())clearIntelligencePreview(record);}
function intelligencePreviewNode(tag,text,className){
 const node=document.createElement(tag);if(text!==undefined)node.textContent=text;if(className)node.className=className;return node;
}
function intelligencePreviewStatus(record,text,error=false){
 const node=intelligencePreviewNode('p',text,error?'error':'muted');node.setAttribute('role',error?'alert':'status');record.target.replaceChildren(node);record.target.hidden=false;
}
async function readIntelligencePreview(response){
 let content='';
 if(response.body?.getReader){
  const reader=response.body.getReader(),decoder=new TextDecoder();let size=0;
  try{for(;;){const part=await reader.read();if(part.done)break;size+=part.value.byteLength;if(size>intelligencePreviewLimit)throw new Error('Release notes response exceeds the preview limit.');content+=decoder.decode(part.value,{stream:true});}content+=decoder.decode();}
  finally{await reader.cancel().catch(()=>{});}
 }else{content=await response.text();if(new TextEncoder().encode(content).byteLength>intelligencePreviewLimit)throw new Error('Release notes response exceeds the preview limit.');}
 try{return JSON.parse(content);}catch{throw new Error('Release notes returned an invalid response.');}
}
function validIntelligencePreview(data,record){
 const task=data?.task;
 if(!task||task.id!==record.id||task.product_id!==record.product||task.kind!=='INTELLIGENCE'||task.intelligence?.kind!=='release_notes'||data.review_required!==true||data.published!==false||typeof data.stale!=='boolean')throw new Error('Release notes returned an invalid or mismatched task scope.');
 if(data.result!==undefined&&!data.stale){
  const result=data.result;
  if(task.status!=='SUCCEEDED'||data.stale||result.decision!=='draft'||typeof result.summary!=='string'||!Array.isArray(result.changes)||result.changes.length>100||!Array.isArray(result.warnings)||result.warnings.length>100||result.changes.some(change=>typeof change.text!=='string'||!Array.isArray(change.integration_ids)||!Array.isArray(change.evidence_refs)||[...change.integration_ids,...change.evidence_refs].some(ref=>typeof ref!=='string'))||result.warnings.some(warning=>typeof warning!=='string'))throw new Error('Release notes returned an invalid draft.');
  if(!data.provenance||typeof data.provenance!=='object'||typeof data.provenance.environment_id!=='string'||typeof data.provenance.previous_release_id!=='string'||typeof data.provenance.candidate_operation_id!=='string'||typeof data.provenance.candidate_fingerprint!=='string')throw new Error('Release notes are missing release provenance.');
 }
 return data;
}
function paintIntelligencePreview(record,data){
 const target=record.target;target.replaceChildren();
 target.append(intelligencePreviewNode('h3','Customer release notes — draft'));
 target.append(intelligencePreviewNode('p','Review required. This preview has not been published and does not approve a merge or deployment.','hint'));
 const close=intelligencePreviewNode('button','Close preview');close.type='button';close.onclick=()=>clearIntelligencePreview(record);target.append(close);
 if(data.stale){target.append(intelligencePreviewNode('p','This draft is stale: the release inputs or provider configuration changed. Prepare a new task against the current candidate.','error'));return;}
 const task=data.task;
 if(task.status!=='SUCCEEDED'||!data.result){
  const message={PENDING:'Release notes are queued. Open the preview again after the task finishes.',RUNNING:'Release notes are being prepared. Open the preview again after the task finishes.',CANCELLED:'Release notes preparation was cancelled. No draft is available.',FAILED:'Release notes preparation failed. Review the operation details before preparing a new task.',BLOCKED:'Release notes need attention. Review the operation details before preparing a new task.'}[task.status]||'No customer draft is available for this task yet.';
  target.append(intelligencePreviewNode('p',message,'muted'));return;
 }
 const customer=document.createElement('section');customer.setAttribute('aria-label','Customer-facing draft');
 customer.append(intelligencePreviewNode('p',data.result.summary,'body-copy'));
 const changes=document.createElement('ul');for(const change of data.result.changes)changes.append(intelligencePreviewNode('li',change.text));customer.append(changes);target.append(customer);
 if(data.result.warnings.length){target.append(intelligencePreviewNode('h3','Review warnings'));const warnings=document.createElement('ul');for(const warning of data.result.warnings)warnings.append(intelligencePreviewNode('li',warning));target.append(warnings);}
 const evidence=document.createElement('details');evidence.append(intelligencePreviewNode('summary','Internal release provenance'));
 const p=data.provenance,provenance={environment_id:p.environment_id,previous_release_id:p.previous_release_id,candidate_operation_id:p.candidate_operation_id,candidate_fingerprint:p.candidate_fingerprint,previous_sources:p.previous_sources,sources:p.sources,previous_artifacts:p.previous_artifacts,artifacts:p.artifacts,changes:data.result.changes.map(change=>({integration_ids:change.integration_ids,evidence_refs:change.evidence_refs})),model:task.intelligence.model,prompt_version:task.intelligence.prompt_version,input_fingerprint:task.intelligence.input_fingerprint};
 evidence.append(intelligencePreviewNode('pre',JSON.stringify(provenance,null,2)));target.append(evidence);
}
async function showIntelligencePreview(button){
 const id=button.dataset.intelligencePreview,op=productItems('operations').find(task=>task.id===id&&task.kind==='INTELLIGENCE'&&task.intelligence?.kind==='release_notes');
 const target=button.closest('article')?.querySelector('[data-intelligence-result]');if(!op||!target)return;
 const previous=intelligencePreviewReads.get(id);if(previous)clearIntelligencePreview(previous);
 const record={id,product:productID,route:featureID(),credential:intelligencePreviewCredential(),stamp:intelligencePreviewStamp(op),target,button,controller:new AbortController(),timedOut:false};
 intelligencePreviewReads.set(id,record);button.setAttribute('aria-expanded','true');intelligencePreviewStatus(record,'Loading customer release notes…');
 record.timeout=setTimeout(()=>{record.timedOut=true;record.controller.abort();},15000);
 try{
  const token=browserToken(),response=await fetch(`/api/intelligence-tasks/${encodeURIComponent(id)}`,{method:'GET',credentials:'same-origin',cache:'no-store',redirect:'error',signal:record.controller.signal,headers:token?{Authorization:`Bearer ${token}`}:{}});
  if(intelligencePreviewReads.get(id)!==record)return;
  if(productID!==record.product||featureID()!==record.route||intelligencePreviewCredential()!==record.credential||!target.isConnected){clearIntelligencePreview(record);return;}
  if(response.status===401&&(authMode==='oidc'||authMode==='builtin')){requireSignIn();return;}
  if(!response.ok){const message={401:'Your access has expired. Sign in or update your access settings.',403:'You do not have access to these release notes.',404:'This release notes task is unavailable. Refresh the operations list.',429:'Too many preview requests. Wait and open the preview again.'}[response.status]||`Could not load release notes (${response.status}). Open the preview again to retry.`;throw new Error(message);}
  const data=await readIntelligencePreview(response);
  if(intelligencePreviewReads.get(id)!==record)return;
  if(productID!==record.product||featureID()!==record.route||intelligencePreviewCredential()!==record.credential||!target.isConnected){clearIntelligencePreview(record);return;}
  const current=productItems('operations').find(task=>task.id===id);
  if(!current||intelligencePreviewStamp(current)!==record.stamp){intelligencePreviewStatus(record,'This task changed while loading. Open the preview again for current release notes.',true);return;}
  paintIntelligencePreview(record,validIntelligencePreview(data,record));
 }catch(error){
  if(intelligencePreviewReads.get(id)!==record)return;
  if(productID!==record.product||featureID()!==record.route||intelligencePreviewCredential()!==record.credential||!target.isConnected){clearIntelligencePreview(record);return;}
  if(error.name==='AbortError'&&!record.timedOut)return;
  intelligencePreviewStatus(record,record.timedOut?'Release notes preview timed out. Open the preview again to retry.':error.message,true);
 }finally{clearTimeout(record.timeout);}
}
document.addEventListener('click',event=>{const button=event.target.closest('[data-intelligence-preview]');if(button)showIntelligencePreview(button);if(event.target.closest('#save-identity'))clearIntelligencePreviews();});
document.addEventListener('change',event=>{if(event.target.id==='product')clearIntelligencePreviews();});
window.addEventListener('hashchange',clearIntelligencePreviews);window.addEventListener('popstate',clearIntelligencePreviews);window.addEventListener('pagehide',clearIntelligencePreviews);
async function showProviderQuery(path,title){
 try{const result=await request(path);currentForm=null;$('#dialog-title').textContent=title;$('#form-help').textContent=pluginOn('delivery')?'Live application query. Unknown or pending observations are not proof of a completed deployment.':'Live application query. Unknown or pending observations need review.';$('#fields').innerHTML=`<pre>${esc(JSON.stringify(result,null,2))}</pre>`;$('#form-error').textContent='';$('#save').hidden=true;$('#dialog').showModal();}catch(error){notice(error.message,true);}
}
document.addEventListener('click',e=>{const attention=e.target.closest('[data-load-attention]');if(attention)loadAttention();const query=e.target.closest('[data-provider-query]');if(query)showProviderQuery(query.dataset.providerQuery,query.dataset.queryTitle||'Provider state');});

Object.assign(forms,{
 grant_connection:{label:'Grant connection to product',help:'Explicitly permits this product to use an existing instance connection. It does not copy credentials or duplicate repositories.',fields:[field('connection_id','Instance connection','instance_connection',true)]},
 create_github_connection:{label:'Connect GitHub App',help:'Store secret references only. Use env:VARIABLE_NAME or file:/absolute/path. The server resolves the private key at execution time. Never paste a private key or token into a field.',fields:[field('name','Connection name','text',true),field('app_id','GitHub App ID','number',true),field('installation_id','Installation ID','number',true),field('owner','Organization / account','text',true),field('private_key_ref','Private key secret reference','text',true),field('api_url','GitHub API URL (optional)')]},
 import_repository:{label:'Attach repository',help:'Use an exact owner/repository name from the accessible repository list. APPLICATION contains deployable code, LIBRARY reusable packages, MIXED both, and GITOPS environment configuration.',fields:[field('connection_id','Repository connection','connection',true),field('full_name','Full repository name','text',true),field('role','Repository purpose','repository_role',true),field('default_branch','Provider default branch','text',true),field('base_branch','Comparison base branch (optional; provider default)'),field('note','Repository note (optional, up to 500 characters)','textarea')]},
 configure_component:{label:'Configure build',help:'The workflow runs from the configured trusted reference, or the repository default branch. It receives the pinned source SHA and must emit the artifact report described in provider setup. Missing or unverifiable artifacts block delivery unless you explicitly enable rebuilding. No permanent registry credentials are stored.',fields:[field('application_id','Application','application',true),field('connection_id','GitHub App connection','connection',true),field('workflow','Workflow filename or ID','text',true),field('workflow_ref','Trusted workflow reference (optional; repository default)'),field('image_repository','GHCR image repository (ghcr.io/owner/image)','text',true),field('inputs_text','Additional workflow inputs (name=value, one per line)','textarea'),field('rebuild_missing','Build when the exact artifact is missing or unverifiable','boolean')]},
 configure_environment:{label:'Configure Flux / GitOps mapping',help:'Choose the GitOps repository, branch, file and YAML keys. Supported pairs: image.repository + image.digest, or spec.values.image.repository + spec.values.image.tag (HelmRelease). The HelmRelease tag value becomes @sha256:…; the adapter pins the image by digest. Saving settings does not deploy. Enable DEV writes explicitly; Flux reconciliation is observed separately.',fields:[field('environment_id','Environment','environment',true),field('application_id','Application','application',true),field('purpose','Purpose','select',true,['DEV']),field('connection_id','GitHub App connection','connection',true),field('repository_id','GitOps repository','gitops_repository',true),field('ref','GitOps branch','text',true),field('path','GitOps file path','text',true),field('image_field','Image YAML field path','text',true),field('digest_field','Digest / HelmRelease tag YAML field path','text',true),field('allow_deploy','Enable real DEV deployment operations','boolean')]},
 refresh_integration_git:{label:'Refresh Git state',help:'Refresh linked pull requests and explicitly configured branches. Historical PRs can be refreshed even when their source branches were deleted. This does not bind a deployment branch.',fields:[]},
 deploy_integration:{label:'Deploy to DEV',help:'Starts a real operation: resolves the bound branch (or selected revision), builds or reuses an immutable artifact, and updates the configured DEV GitOps file. Submission is not proof of reconciliation or healthy runtime.',fields:[field('environment_id','Enabled DEV target','deployment_environment',true),field('application_id','Component (optional when unambiguous)','application'),field('revision_id','Captured revision (optional; otherwise resolve branch)','revision'),field('expected_digest','Expected image digest (optional)')]}
});
function externalOptionsFor(f){
 if(['external_system','external_systems'].includes(f.type))return list(state.external_systems);
 if(f.type==='external_relationships')return productItems('system_relationships').map(r=>({...r,title:`${r.type}: ${list(state.external_systems).find(s=>s.id===r.external_system_id)?.name||r.external_system_id}${r.component_id?' / '+r.component_id:''}`}));
 if(f.type==='instance_connection')return list(state.github_connections);
 if(f.type==='connection'){const granted=new Set(productItems('connection_grants').map(g=>g.connection_id));return list(state.github_connections).filter(c=>granted.has(c.id)||c.product_id===productID);}
 if(f.type==='application')return productItems('applications').filter(a=>!['configure_component','configure_environment','deploy_integration','deploy_existing_artifact'].includes(currentForm?.action)||a.kind!=='LIBRARY');
 if(f.type==='gitops_repository')return productItems('repositories').filter(r=>!r.detached_at&&(typeof repositoryPurpose==='function'?repositoryPurpose(r)==='GITOPS':r.role==='GITOPS'));
 if(f.type==='revision'){const integration=(currentForm?.action==='deploy_existing_artifact'?$('#input-integration_id')?.value:'')||currentForm?.attrs.integration,artifact=productItems('delivery_artifacts').find(a=>a.id===currentForm?.attrs.artifact);return list(state.integration_revisions).filter(r=>r.integration_id===integration&&(!artifact||r.head_commit===artifact.source_commit&&r.repository_id===artifact.repository_id)).map(r=>({...r,title:`${r.branch} · ${r.head_commit}`}));}
 if(f.type==='deployment_environment'){const latest=new Map();for(const b of productItems('environment_bindings'))latest.set(`${b.environment_id}/${b.application_id}`,b);const ids=new Set(Array.from(latest.values()).filter(b=>b.purpose==='DEV'&&b.allow_deploy&&(!currentForm?.attrs.application||b.application_id===currentForm.attrs.application)).map(b=>b.environment_id));return productItems('environments').filter(e=>ids.has(e.id));}
 return null;
}
function externalFormValues(action,attrs){
 if(action==='update_external_system')return list(state.external_systems).find(s=>s.id===attrs.id)||{};
 if(action==='set_external_scope')return list(state.external_scopes).slice().reverse().find(s=>s.feature_id===featureID()&&(s.integration_id||'')===(attrs.integration||'')&&(s.gate_id||'')===(attrs.gate||''))||{};
 if(action==='configure_component'){const build=productItems('component_builds').slice().reverse().find(b=>b.application_id===attrs.application);return {rebuild_missing:false,...build,application_id:attrs.application,inputs_text:Object.entries(build?.inputs||{}).map(([k,v])=>`${k}=${v}`).join('\n')};}
 if(action==='configure_environment'){const binding=productItems('environment_bindings').slice().reverse().find(b=>b.environment_id===attrs.environment&&(!attrs.application||b.application_id===attrs.application));return {allow_deploy:false,purpose:'DEV',image_field:'spec.values.image.repository',digest_field:'spec.values.image.tag',...binding,environment_id:attrs.environment,application_id:attrs.application||binding?.application_id};}
 if(action==='deploy_existing_artifact'){const artifact=productItems('delivery_artifacts').find(a=>a.id===attrs.artifact);return {artifact_id:attrs.artifact,application_id:artifact?.application_id,environment_id:attrs.environment};}
 if(action==='grant_connection')return {connection_id:attrs.connection};
 if(action==='import_repository')return {role:'APPLICATION',connection_id:attrs.connection,full_name:attrs.fullName,default_branch:attrs.defaultBranch||'main'};
 return {};
}
function transformExternalCommand(command,fd){
 if(['deploy_integration','deploy_existing_artifact','refresh_integration_git'].includes(command.action)&&command.integration_id){const integration=list(state.integrations).find(i=>i.id===command.integration_id);if(integration)command.feature_id=integration.feature_id;}
 if(command.action==='deploy_existing_artifact')command.product_id=productID;
 if(command.action==='deploy_integration')for(const key of ['application_id','revision_id','expected_digest'])if(!command.data[key])delete command.data[key];
 if(['create_external_system','update_external_system'].includes(command.action)){delete command.product_id;delete command.feature_id;}
 if(command.action==='create_system_relationship'){command.product_id=productID;delete command.feature_id;}
 if(['create_github_connection','import_repository','configure_component','configure_environment','configure_artifact_retention','grant_connection'].includes(command.action)){command.product_id=productID;delete command.feature_id;}
 if(command.action==='configure_component'){
  const inputs={};for(const line of String(fd.get('inputs_text')||'').split('\n').filter(x=>x.trim())){const separator=line.indexOf('=');if(separator<1)throw new Error('Workflow inputs must use name=value, one per line.');inputs[line.slice(0,separator).trim()]=line.slice(separator+1).trim();}
  delete command.data.inputs_text;command.data.inputs=inputs;
 }
}
function externalApplicationActions(app){if(app.kind==='LIBRARY'&&typeof libraryComponentPanel==='function')return libraryComponentPanel(app);return `<div class="actions">${button('configure_component','Configure build',{application:app.id})}</div>${productItems('component_builds').filter(b=>b.application_id===app.id).map(b=>`<dl>${detail('Build workflow',`${b.workflow} @ ${b.workflow_ref||'repository default'}`)}${detail('Image repository',b.image_repository)}</dl>`).join('')}`;}
function externalEnvironmentActions(env){return button('configure_environment','DEV GitOps mapping',{environment:env.id})+`<button data-provider-query="/api/environments/${encodeURIComponent(env.id)}/state" data-query-title="Environment state">Observed state</button>`;}
const connectionTestResults=new Map();
function externalProductPanels(){
 const deliveryOperations=productItems('operations').filter(op=>!isBackgroundOperation(op));
 const registered=list(state.registered_repositories);
 const attachedRepositories=productItems('repositories').filter(r=>!r.detached_at);
 const attachedRegistryIDs=new Set(attachedRepositories.map(r=>r.registered_repository_id).filter(Boolean));
 const available=registered.filter(r=>!attachedRegistryIDs.has(r.id));
 const connections=list(state.github_connections);
 return `${externalSystemsPanel()}
 <section class="panel">
  <div class="section-heading"><div><h2>Provider connections</h2><p class="meta">${pluginOn('delivery')?'Shared credentials used for repository discovery and delivery.':'Shared credentials used for repository discovery.'}</p></div>${button('create_github_connection','Connect GitHub App')}</div>
  ${connections.map(c=>`<article class="row"><div class="row-heading"><div><h3>${esc(c.name)}</h3><p class="meta">${esc(c.config?.owner||'')} · ${esc(c.id)}</p></div>${badge(connectionTestResults.has(c.id)?'observed':c.connected?'Connected':'untested')}</div>${connectionTestResults.has(c.id)?`<pre>${esc(JSON.stringify(connectionTestResults.get(c.id),null,2))}</pre>`:''}<div class="actions"><button data-test-connection="${esc(c.id)}">Test connection</button><button data-discover-repositories="${esc(c.id)}">Discover repositories</button>${productItems('connection_grants').some(g=>g.connection_id===c.id)||c.product_id===productID?button('import_repository','Attach repository',{connection:c.id}):button('grant_connection','Grant to this product',{connection:c.id})}</div></article>`).join('')||'<p class="muted">No provider connections. Local planning remains available.</p>'}
 </section>
 <section class="panel">
  <div class="section-heading"><div><h2>Repository registry</h2><p class="meta">Instance-wide repositories discovered from provider connections.</p></div><span class="meta">${registered.length} discovered · ${attachedRepositories.length} attached</span></div>
  ${available.length?`<details><summary>${available.length} repositories available to attach</summary><p class="hint">Attach a repository only when this Product uses it. Its purpose is selected in the repository list above.</p>${available.map(r=>`<div class="repository-entry"><div><strong>${esc(r.full_name)}</strong><p class="meta">${esc(r.default_branch)} · ${r.private?'Private':'Public'} · ${esc(r.id)}</p></div><div class="actions">${button('import_repository','Attach',{connection:r.connection_id,'full-name':r.full_name,'default-branch':r.default_branch})}</div></div>`).join('')}</details>`:'<p class="muted">All discovered repositories are already attached to this Product.</p>'}
 </section>
 ${pluginOn('delivery')?`<section class="panel"><div class="section-heading"><h2>Delivery operations</h2><a href="#operations">View activity →</a></div><p class="muted">${deliveryOperations.length} delivery operations recorded. Background Git/runtime observations run automatically.</p></section>`:''}${pluginOn('builds')&&!pluginOn('delivery')?builtImagesPanel()+(typeof artifactRetentionPanel==='function'?artifactRetentionPanel():''):''}`;
}
let branchState={product:'',feature:'',key:null,items:null,loading:false,error:''};
function resetBranchState(){branchState={product:'',feature:'',key:null,items:null,loading:false,error:''};}
function branchStateOpen(f){return !!f&&productID===f.product_id&&featureID()===f.id&&typeof graphChoice==='function'&&graphChoice(f.id).tab==='work'&&!featureLoading(f)&&!authExpired;}
function branchStateOperations(f){
 const ids=new Set(list(state.integrations).filter(i=>i.feature_id===f.id&&i.product_id===f.product_id).map(i=>i.id)),ops=Object.create(null);
 for(const op of list(state.operations)){
  if(op.kind!=='REFRESH_GIT'||op.status!=='SUCCEEDED'||!ids.has(op.integration_id))continue;
  const at=String(op.finished_at||op.updated_at||op.created_at||'');
  if(!ops[op.integration_id]||at>ops[op.integration_id].at||at===ops[op.integration_id].at&&String(op.id)>String(ops[op.integration_id].id))ops[op.integration_id]={id:op.id,at};
 }
 return ops;
}
function branchStateHasNewer(previous,current){
 if(!previous)return true;
 return Object.entries(current).some(([id,op])=>!previous[id]||op.at>previous[id].at||op.at===previous[id].at&&op.id!==previous[id].id);
}
function branchStateRead(f,force=false){
 if(!branchStateOpen(f)||!list(state.integrations).some(i=>i.feature_id===f.id&&i.product_id===f.product_id))return;
 if(branchState.product!==productID||branchState.feature!==f.id)resetBranchState();
 const ops=branchStateOperations(f);
 if(!force&&branchState.key&&!branchStateHasNewer(branchState.key.ops,ops))return;
 const entry=branchState,key={ops};entry.product=productID;entry.feature=f.id;entry.key=key;entry.loading=true;entry.error='';
 queueMicrotask(async()=>{
  if(branchState!==entry||entry.key!==key||!branchStateOpen(f))return;
  try{
   const answer=await request(`/api/features/${encodeURIComponent(f.id)}/branch-state`,undefined,{cache:'no-store'});
   if(branchState!==entry||entry.key!==key||!branchStateOpen(f))return;
   if(!Array.isArray(answer?.items))throw new Error('Invalid branch state response.');
   entry.items=answer.items;entry.error='';
  }catch(error){
   if(branchState!==entry||entry.key!==key||!branchStateOpen(f))return;
   entry.error=error.message;
  }finally{
   if(branchState===entry&&entry.key===key&&branchStateOpen(f)){entry.loading=false;render(true);}
  }
 });
}
function syncBranchStateView(f){
 if(!branchStateOpen(f)){
  if(branchState.product!==productID||branchState.feature!==f?.id)resetBranchState();
  else {branchState.key=null;branchState.loading=false;}
 }else branchStateRead(f);
}
function refreshBranchState(){const f=selectedFeature();if(branchStateOpen(f))branchStateRead(f,true);}
document.addEventListener('click',event=>{
 if(!event.target.closest('[data-branch-state-retry]'))return;
 const f=selectedFeature();if(branchStateOpen(f)){branchStateRead(f,true);render(true);}
});
function externalIntegrationPanel(integration){
 const observations=list(branchState.items).filter(o=>o.integration_id===integration.id),allOperations=list(state.operations).filter(o=>o.integration_id===integration.id),operations=allOperations.filter(o=>!isBackgroundOperation(o)),prs=list(integration.pull_requests),lastGit=allOperations.filter(o=>o.kind==='REFRESH_GIT'&&o.status==='SUCCEEDED').sort((a,b)=>String(b.finished_at||b.updated_at).localeCompare(String(a.finished_at||a.updated_at)))[0];
 const branchStatus=branchState.error?`<p role="alert" class="error">${esc(branchState.error)} <button data-branch-state-retry>Retry</button></p>`:branchState.loading&&!branchState.items?'<p class="muted">Loading branch state…</p>':'';
 const branchHint='Merge requests of the Feature are on the Code tab.';
 return `<section class="external-integration">${externalScopePanel({integration:integration.id})}<h3>${pluginOn('delivery')?'Git & delivery':'Git'}</h3><div class="actions">${pluginOn('delivery')?button('deploy_integration','Build & deploy DEV',{integration:integration.id})+'<a href="#delivery">Environments, images & settings →</a>':''}<button data-provider-query="/api/integrations/${encodeURIComponent(integration.id)}/context" data-query-title="Integration provider context">Provider context</button></div><p class="hint">Branches, commits and merge requests are read automatically from the connected repositories. ${pluginOn('delivery')?'For deployment, explicitly bind a source using Edit step → Branches or select a captured revision. PR history does not select deployment source.':''}</p>${prs.length?`<div class="row"><h4>Linked pull requests (${prs.length})</h4><p class="meta">${lastGit?`Last Git observation: ${esc(date(lastGit.finished_at||lastGit.updated_at))}`:'Recorded references · background observation pending'}</p><div class="inline-list">${prs.map(p=>`<span>${typeof graphLink==='function'?graphLink(p.url,repositoryName(p.repository_id)+' #'+p.id):esc(repositoryName(p.repository_id)+' #'+p.id)} ${badge(p.status)}</span>`).join('')}</div></div>`:''}${branchStatus}${branchState.items||!branchState.loading&&!branchState.error?(observations.map(o=>`<div class="row"><div class="row-heading"><strong>${esc(o.branch)}</strong>${badge(o.status||'unknown')}</div><dl>${detail('Repository',repositoryName(o.repository_id))}${detail('Observed source head',o.head_commit)}${detail('Main head',o.main_commit)}</dl><p class="meta">${o.status==='known'||o.head_commit?`${esc(o.ahead)} ahead / ${esc(o.behind)}${o.behind_truncated?'+':''} behind · `:''}${esc(date(o.observed_at))}</p></div>`).join('')||`<p class="muted">${list(integration.branches).length?'The linked branch has not been checked yet. This happens automatically.':'No branch is linked to this Integration, so there is no branch state to show. '+branchHint}</p>`):''}${pluginOn('delivery')?operations.slice().reverse().map(op=>`<div class="row"><div class="row-heading"><strong>${esc(op.kind)} · ${esc(op.current_step||op.phase||'')}</strong><div>${badge(op.status)} ${op.deployment_state?badge(op.deployment_state):''}</div></div><p>${esc(op.detail||'')}</p><p class="meta">${esc(date(op.finished_at||op.created_at))}</p><dl>${detail('Artifact',op.artifact?JSON.stringify(op.artifact):'Not resolved')}${detail('Desired GitOps update',op.gitops_result?JSON.stringify(op.gitops_result):'Not recorded')}</dl><button data-provider-query="/api/operations/${encodeURIComponent(op.id)}" data-query-title="Operation evidence">Operation history</button></div>`).join(''):''}</section>`;
}
document.addEventListener('click',async e=>{const test=e.target.closest('[data-test-connection]');if(!test)return;test.disabled=true;try{const result=await request(`/api/connections/${encodeURIComponent(test.dataset.testConnection)}/test`,{});connectionTestResults.set(test.dataset.testConnection,result);render();notice('Connection test finished. Inspect the reported result.');}catch(error){notice(error.message,true);}finally{test.disabled=false;}});
document.addEventListener('click',async e=>{
 const discover=e.target.closest('[data-discover-repositories]');if(!discover)return;const connectionID=discover.dataset.discoverRepositories;discover.disabled=true;
 try{const repositories=await request(`/api/connections/${encodeURIComponent(connectionID)}/repositories`);currentForm=null;$('#dialog-title').textContent='Accessible repositories';$('#form-help').textContent=pluginOn('delivery')?'Attach a repository to this product with its product-specific APPLICATION, LIBRARY, MIXED or GITOPS purpose.':'Attach a repository to this product with its APPLICATION, LIBRARY or MIXED purpose.';$('#fields').innerHTML=list(repositories).map(r=>`<article class="row"><h3>${esc(r.full_name)}</h3><p class="meta">${esc(r.default_branch)} · ${r.private?'Private':'Public'}</p>${button('import_repository','Attach repository',{connection:connectionID,'full-name':r.full_name,'default-branch':r.default_branch})}</article>`).join('')||'<p class="empty">The installation returned no accessible repositories. Check its repository access.</p>';$('#form-error').textContent='';$('#save').hidden=true;$('#dialog').showModal();}catch(error){notice(error.message,true);}finally{discover.disabled=false;}
});

const externalSystemFields=[field('name','External system name','text',true),field('description','Description','textarea'),field('team','Responsible team'),field('contact','Contact'),field('interfaces','Interfaces','lines'),field('contracts','Contracts / compatibility requirements','lines'),field('notes','Notes','textarea')];
Object.assign(forms,{
 create_external_system:{label:'Add external system',help:'Shared instance context for a system owned outside this product. This does not create managed code, artifacts, environments, or releases.',fields:externalSystemFields},
 update_external_system:{label:'Edit external system',fields:externalSystemFields},
 create_system_relationship:{label:'Link external system',fields:[field('external_system_id','External system','external_system',true),field('component_id','Component (optional; empty means product)','application'),field('type','Relationship','select',true,['DEPENDS_ON','CONSUMES','PROVIDES_TO','SHARES_DATA_WITH']),field('notes','Relationship notes','textarea')]},
 set_external_scope:{label:'Set affected external scope',help:'Select the external context relevant to this feature, integration, or gate. Gate scope changes require fresh verification evidence; no external health is assumed.',fields:[field('external_system_ids','Affected external systems','external_systems'),field('relationship_ids','Affected product relationships','external_relationships')]}
});
function externalSystemsPanel(){return `<section class="panel"><div class="section-heading"><h2>External systems</h2><div class="actions">${button('create_external_system','Add external system')}${button('create_system_relationship','Link to product')}</div></div><p class="muted">Shared context for independently owned systems. ${pluginOn('delivery')?'Relationships describe this product’s dependencies; they do not manage the external system’s delivery.':'Relationships describe this product’s dependencies.'}</p>${list(state.external_systems).map(system=>`<article class="row"><div class="row-heading"><h3>${esc(system.name)}</h3>${button('update_external_system','Edit',{id:system.id})}</div><p>${esc(system.description)}</p><dl>${detail('Team / contact',[system.team,system.contact].filter(Boolean).join(' · '))}${detail('Interfaces',system.interfaces)}${detail('Contracts',system.contracts)}${detail('Notes',system.notes)}</dl>${productItems('system_relationships').filter(r=>r.external_system_id===system.id).map(r=>`<p>${badge(r.type)} <span class="meta">${esc(r.component_id||'Product')} · ${esc(r.notes)} · ${esc(r.id)}</span></p>`).join('')}</article>`).join('')||'<p class="muted">No external systems recorded.</p>'}</section>`;}
function externalScopePanel(target){
 const scope=list(state.external_scopes).slice().reverse().find(s=>s.feature_id===featureID()&&(s.integration_id||'')===(target.integration||'')&&(s.gate_id||'')===(target.gate||''));
 const relationships=productItems('system_relationships').filter(r=>list(scope?.relationship_ids).includes(r.id)),ids=new Set([...list(scope?.external_system_ids),...relationships.map(r=>r.external_system_id)]);
 return `<details><summary>Affected external systems (${ids.size})</summary>${list(state.external_systems).filter(s=>ids.has(s.id)).map(s=>`<h3>${esc(s.name)}</h3><p>${esc(s.description)}</p><dl>${detail('Interfaces',s.interfaces)}${detail('Contracts',s.contracts)}${detail('Contact',s.contact)}</dl>`).join('')||'<p class="muted">No external systems scoped to this work yet.</p>'}${relationships.map(r=>`<p>${badge(r.type)} ${esc(r.notes)}</p>`).join('')}${button('set_external_scope','Set external scope',target)}</details>`;
}

const attentionResults=new Map(),attentionInFlight=new Set(),attentionAttempts=new Set(),attentionEpoch=new Map();
function invalidateAttention(product){
 attentionEpoch.set(product,(attentionEpoch.get(product)||0)+1);
 attentionResults.delete(product);attentionAttempts.delete(product);attentionInFlight.delete(product);
}
function attentionView(items){
 if(!Array.isArray(items))return '<section class="panel"><h2>Attention required</h2><p class="muted">Update the attention list to review branch drift, unlinked commits, blocked operations, and pending reconciliation.</p></section>';
 return `<section class="panel"><h2>Attention required (${items.length})</h2>${items.map(item=>{const integration=list(state.integrations).find(i=>i.id===item.integration_id),environment=list(state.environments).find(e=>e.id===item.environment_id),operation=list(state.operations).find(op=>op.id===item.id);const detailText=item.detail||item.message||[item.repository,item.commit,item.branches?.length?`branches: ${item.branches.join(', ')}`:item.branch,item.behind!==undefined?`${item.behind}${item.behind_truncated?"+":""} commits behind`:null,item.ahead!==undefined?`${item.ahead} commits ahead`:null].filter(Boolean).join(' · ');return `<article class="row"><div class="row-heading"><h3 title="${esc(item.reason)}">${esc(statusText(item.reason||'Review required'))}</h3></div><p>${esc(detailText)}</p><p class="meta">${esc(integration?.title||item.integration_id||item.repository||'')}${environment?' · '+esc(environment.name):''}</p><div class="actions">${integration?`<a href="#${encodeURIComponent(integration.feature_id)}">Open feature & integration →</a>`:''}${environment&&pluginOn('delivery')?`<button data-provider-query="/api/environments/${encodeURIComponent(environment.id)}/state" data-query-title="Environment state">Environment evidence</button>`:''}${operation&&(pluginOn('delivery')||['CREATE_BRANCH','PIN_REVISION'].includes(operation.kind))?`<button data-provider-query="/api/operations/${encodeURIComponent(operation.id)}" data-query-title="Operation evidence">Operation evidence</button>`:''}</div><details><summary>Raw attention record</summary><pre>${esc(JSON.stringify(item,null,2))}</pre></details></article>`;}).join('')||'<p class="muted">No attention items reported for this product.</p>'}</section>`;
}
async function loadAttention(){
 const targetProduct=productID;if(attentionInFlight.has(targetProduct))return;const epoch=attentionEpoch.get(targetProduct)||0;attentionInFlight.add(targetProduct);attentionAttempts.add(targetProduct);const control=typeof document!=='undefined'?document.querySelector('[data-load-attention]'):null;if(control)control.disabled=true;
 try{const items=await request(`/api/attention?product_id=${encodeURIComponent(targetProduct)}`);if(epoch!== (attentionEpoch.get(targetProduct)||0))return;attentionResults.set(targetProduct,items);if(featureID()==='operations'&&productID===targetProduct)$('#attention-summary').innerHTML=attentionView(items);}
 catch(error){if(epoch===(attentionEpoch.get(targetProduct)||0)&&typeof document!=='undefined')notice(`Could not refresh attention: ${error.message}`,true);}finally{if(epoch===(attentionEpoch.get(targetProduct)||0)){attentionInFlight.delete(targetProduct);if(control)control.disabled=false;}}
}

// Product-level delivery entrypoint: settings are visible even before the first operation.
function latestDeliveryBindings(){const latest=new Map();for(const binding of productItems('environment_bindings'))latest.set(`${binding.environment_id}/${binding.application_id}`,binding);return [...latest.values()];}
function builtImagesPanel(){
 const apps=productItems('applications').filter(a=>a.kind!=='LIBRARY'),artifacts=productItems('delivery_artifacts');
 return `<section class="panel"><h2>Built images</h2><p class="muted">${pluginOn('delivery')?'Recorded GitHub Actions / GHCR images. Deploy an existing image without starting a new build; registry availability is checked again before the GitOps commit.':'Recorded GitHub Actions / GHCR images with source and digest evidence.'}</p>${artifacts.slice().reverse().map(a=>`<article class="row" data-live-key="delivery-artifact-${esc(a.id)}"><div class="row-heading"><h3>${esc(apps.find(app=>app.id===a.application_id)?.name||a.application_id)}</h3>${badge(a.availability)}</div><dl>${detail('Image',a.image_repository)}${detail('Build tag',a.tag)}${detail('Immutable digest',a.digest)}${detail('Source commit',a.source_commit)}${detail('GitHub Actions run',a.build_run_id)}${detail('Last registry observation',date(a.observed_at))}</dl>${pluginOn('delivery')&&a.availability==='PRESENT'&&a.build_run_id>0?button('deploy_existing_artifact','Deploy this image…',{artifact:a.id,application:a.application_id}):pluginOn('delivery')?'<p class="hint">No deployable build provenance or image availability. Use a configured integration build to reconstruct it.</p>':''}</article>`).join('')||(pluginOn('delivery')?'<p class="empty">No verified built images recorded. Configure a build workflow and run Build & deploy on an integration to produce the first image.</p>':'<p class="empty">No verified built images recorded.</p>')}</section>`;
}
function deliveryView(tab=''){
 const environments=productItems('environments'),apps=productItems('applications').filter(a=>a.kind!=='LIBRARY'),bindings=latestDeliveryBindings();
 const features=new Set(productItems('features').map(f=>f.id)),integrations=list(state.integrations).filter(i=>features.has(i.feature_id));
 const conflicts=productItems('composition_conflicts').filter(c=>c.status!=='resolved').length;
 const parts={
  environments:()=>`<section class="panel"><div class="section-heading"><h2>Environments</h2>${button('create_environment','+ Environment')}</div>${environments.map(env=>`<article class="row" data-live-key="delivery-environment-${esc(env.id)}"><div class="row-heading"><h3>${esc(env.name)}</h3><div class="actions">${button('configure_environment','+ GitOps mapping',{environment:env.id})}<button data-provider-query="/api/environments/${encodeURIComponent(env.id)}/state" data-query-title="Environment state">Desired & observed state</button></div></div>${bindings.filter(b=>b.environment_id===env.id).map(b=>`<div class="row"><div class="row-heading"><strong>${esc(apps.find(a=>a.id===b.application_id)?.name||b.application_id)}</strong>${badge(b.allow_deploy?`${b.purpose} writes enabled`:`${b.purpose} writes disabled`)}</div><dl>${detail('GitOps repository',repositoryName(b.repository_id))}${detail('Branch / file',`${b.ref} / ${b.path}`)}${detail('Image YAML key',b.image_field)}${detail('Digest / tag YAML key',b.digest_field)}</dl>${button('configure_environment','Edit mapping',{environment:env.id,application:b.application_id})}</div>`).join('')||'<p class="muted">No component mappings yet. Attach a GITOPS repository in Product setup, Connections, then choose its file and image YAML keys.</p>'}</article>`).join('')||'<p class="empty">Create an environment to configure delivery.</p>'}</section>${typeof runtimePanels==='function'?runtimePanels():''}`,
  deploy:()=>`<section class="panel"><h2>Deploy one step</h2><p class="muted">Build & deploy uses the bound branch or selected revision. Git is observed automatically in the background. For several features together, use Assemble active work.</p>${integrations.map(i=>`<article class="row"><div class="row-heading"><h3>${esc(i.title)}</h3>${badge(i.status)}</div><p class="meta">${esc(namesOf('features',[i.feature_id])[0])}</p><div class="actions"><a href="#${encodeURIComponent(i.feature_id)}">Open feature →</a>${button('deploy_integration','Build & deploy DEV…',{integration:i.id})}</div></article>`).join('')||'<p class="muted">Create a feature and integration before selecting source work.</p>'}</section>${pluginOn('builds')?builtImagesPanel():''}`,
  setup:()=>`<section class="panel"><div class="section-heading"><h2>Components & builds</h2>${button('create_application','+ Component')}</div>${apps.map(app=>`<article class="row" data-live-key="delivery-app-${esc(app.id)}"><h3>${esc(app.name)}</h3><p class="meta">${esc(repositoryName(app.repository_id))}</p>${externalApplicationActions(app)}</article>`).join('')||'<p class="muted">Attach a source repository and add an application component.</p>'}<p class="hint">A build workflow must publish the configured artifact report with its exact source SHA and image digest. Arbitrary Actions tags are not treated as verified artifacts.</p></section><details class="panel"><summary>Provider settings & repository connections</summary>${externalProductPanels()}</details>`,
  branches:()=>''
 };
 const tabs=[['environments','Environments'],['deploy','Deploy'],['setup','Build setup'],['branches',conflicts?`Branches & conflicts (${conflicts})`:'Branches & conflicts']];
 return `<div class="page-heading"><div><h1>Environments</h1><p class="muted">What should run in each environment, and what was seen running. A GitOps commit changes the plan; it does not prove that the new version works.</p></div><div class="actions">${primaryButton('assemble_environment','Assemble active work')}</div></div>${tab?`<nav class="graph-tabs" aria-label="Environment views">${tabs.map(([key,label])=>`<button type="button" data-delivery-tab="${key}" aria-pressed="${tab===key}">${label}</button>`).join('')}</nav>`:''}${tab?parts[tab]():Object.values(parts).map(part=>part()).join('')}`;
}
forms.deploy_existing_artifact={label:'Deploy existing image to DEV',help:'Uses the recorded image digest without triggering a build. Choose the integration and captured revision matching its source commit, plus an enabled DEV mapping. A persistent operation verifies registry availability and commits only the configured GitOps image fields. Flux reconciliation remains pending.',fields:[field('artifact_id','Recorded artifact ID','text',true),field('application_id','Component','application',true),field('integration_id','Integration','product_integrations_single',true),field('revision_id','Matching captured source revision','revision',true),field('environment_id','Enabled DEV target','deployment_environment',true)]};
function setupExternalForm(action,attrs){
 if(action!=='deploy_existing_artifact')return;
 const artifact=productItems('delivery_artifacts').find(a=>a.id===attrs.artifact);if(!artifact)return;
 $('#input-artifact_id').readOnly=true;
 // Artifact identity fixes the component. Server validation remains authoritative.
 const app=$('#input-application_id');app.innerHTML=`<option value="${esc(artifact.application_id)}">${esc(productItems('applications').find(a=>a.id===artifact.application_id)?.name||artifact.application_id)}</option>`;
 const update=()=>{const select=$('#input-revision_id');select.innerHTML='<option value="">Select matching revision</option>'+externalOptionsFor({type:'revision'}).map(r=>`<option value="${esc(r.id)}">${esc(r.title)}</option>`).join('');};
 $('#input-integration_id').onchange=update;update();
}
