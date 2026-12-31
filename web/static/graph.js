'use strict';
// This view consumes the application read model; merge/deployment policy stays on the server.
const featureGraphs = new Map();
const graphChoices = new Map();
const featureWhy = new Map();
let graphOpenFeature = '';
function graphOpening(id){if(id===graphOpenFeature)return;graphOpenFeature=id;featureWhy.clear();if(id)graphChoices.delete(id);}
function graphChoice(id) {
 if(!graphChoices.has(id))graphChoices.set(id,{tab:'why',repository:'',status:'all',selected:''});
 return graphChoices.get(id);
}
function graphURL(url){try{const u=new URL(url);return ['http:','https:'].includes(u.protocol)?esc(u.href):'';}catch{return '';}}
function graphLink(url,text){const safe=graphURL(url);return safe?`<a href="${safe}" target="_blank" rel="noopener noreferrer">${esc(text)} ↗</a>`:esc(text);}
const graphSHA=s=>s?String(s).slice(0,8):'Unknown';
function graphStatus(s){const v=String(s||'unknown').toLowerCase();return v==='opened'?'open':v;}
function graphPipelineBadge(s){const v=String(s||'unknown').toLowerCase();return v==='skipped'?'<span class="tag graph-pipeline-skipped">Pipeline skipped</span>':badge('pipeline '+v);}
function graphFetch(f,force=false){
 if(state.projection&&!force)return;
 const existing=featureGraphs.get(f.id);
 if(existing?.loading||(!force&&existing?.state===state))return;
 const entry={...existing,loading:true,state};featureGraphs.set(f.id,entry);
 request(`/api/features/${encodeURIComponent(f.id)}/graph`).then(data=>{
  if(featureGraphs.get(f.id)!==entry)return;
  entry.data=data;entry.error='';
 }).catch(e=>{entry.error=e.message;}).finally(()=>{
  entry.loading=false;
  if(selectedFeature()?.id===f.id)render(true);
 });
}
function graphHeading(f,tab){const plain=tab==='why'||tab==='jira';return `<div class="page-heading graph-heading"><div><span class="eyebrow">${plain?'FEATURE':'FEATURE DELIVERY MAP'}</span><h1>${esc(f.title)}</h1>${jiraTags(f.jira_keys)}${plain?'':'<p class="muted">From implementation branches to merged code and environment evidence.</p>'}</div><div class="actions">${reviewMark(f)}${reviewButton(f)}${button('move_feature','Move to Product',{feature:f.id})}${button('update_feature','Jira',{jira:'true'})}${tab==='why'&&!featureLoading(f)?button('update_feature','Edit intent'):''}${badge(f.status)}</div></div>`;}
function graphWhyFetch(f){
 if(featureLoading(f)||graphChoice(f.id).tab!=='why'||selectedFeature()?.id!==f.id)return;
 const previous=featureWhy.get(f.id);
 if(previous?.loading)return;
 const entry={mergeRequests:previous?.mergeRequests,commits:previous?.commits,mergeRequestSync:previous?.mergeRequestSync,commitSync:previous?.commitSync,loading:true,error:'',limited:!!previous?.limited};
 featureWhy.set(f.id,entry);
 render(true);
 const q=new URLSearchParams({product_id:f.product_id,feature_id:f.id,limit:'50'});
 Promise.allSettled([request('/api/merge-requests?'+q),request('/api/commits?'+q+'&merge_request=without')]).then(results=>{
  if(featureWhy.get(f.id)!==entry)return;
  const errors=[];
  if(results.every(result=>result.status==='fulfilled'))entry.limited=false;
  results.forEach((result,i)=>{if(result.status==='fulfilled'){entry[i?'commits':'mergeRequests']=list(result.value.items);entry[i?'commitSync':'mergeRequestSync']=list(result.value.sync);entry.limited ||= !!result.value.next_cursor;}else errors.push(result.reason?.message||String(result.reason));});
  entry.error=errors.join(' · ');
 }).finally(()=>{entry.loading=false;if(featureWhy.get(f.id)===entry&&selectedFeature()?.id===f.id&&graphChoice(f.id).tab==='why')render(true);});
}
const graphLinkRules={manual:'Linked by hand',feature_line:'RCP-Feature line',integration:'Integration',jira_key:'Jira key',merge_request:'Merge request'};
function graphWhyChanges(f,entry){
 const repos=new Map(productItems('repositories').map(r=>[r.id,r.name])),rows=[],seenPR=new Set(),seenCommit=new Set();
 const syncWarnings=new Map();
 for(const [kind,states] of [['merge request',entry?.mergeRequestSync],['commit',entry?.commitSync]])for(const sync of list(states)){
  if(sync.backfill_done&&!sync.last_error)continue;
  const key=sync.repository_id||sync.repository;
  if(!key)continue;
  const warning=syncWarnings.get(key)||{name:sync.repository||repos.get(key)||key,parts:[]};
  if(!sync.backfill_done)warning.parts.push(`${kind} history has not been read to the end`);
  if(sync.last_error)warning.parts.push(`${kind} history has an error: ${sync.last_error}`);
  syncWarnings.set(key,warning);
 }
 const addPR=(p,rule)=>{const url=String(p.url||'');if(url&&seenPR.has(url))return;if(url)seenPR.add(url);rows.push({key:'pr-'+(url||p.repository_id+'-'+p.id),repository:p.repository||repos.get(p.repository_id)||p.repository_id||'',label:p.number?'!'+p.number:'#'+(p.id||''),url,title:p.title||'',state:graphStatus(p.state||p.status||'unknown'),at:p.merged_at||p.updated_at||p.created_at,rule:p.link_rule||rule});};
 const addCommit=(c,rule)=>{const key=String(c.repository_id||c.repository||'')+':'+String(c.sha||'');if(seenCommit.has(key))return;seenCommit.add(key);rows.push({key:'commit-'+key,repository:c.repository||repos.get(c.repository_id)||c.repository_id||'',label:graphSHA(c.sha),url:c.url,title:String(c.message||'').split('\n')[0],state:c.landed_at?'direct commit':'commit',at:c.landed_at||c.committed_at,rule:c.link_rule||rule});};
 list(entry?.mergeRequests).forEach(p=>addPR(p,'integration'));list(entry?.commits).forEach(c=>addCommit(c,'integration'));
 inFeature('integrations').forEach(i=>{list(i.pull_requests).forEach(p=>addPR(p,'integration'));list(i.commits).forEach(c=>addCommit(c,'integration'));});
 return `<section class="panel"><h2>Linked changes</h2>${entry?.loading?'<p class="muted">Loading linked changes…</p>':''}${entry?.error?`<p class="graph-alert" role="alert">${esc(entry.error)} <button data-why-retry>Retry</button></p>`:''}${rows.length?`<div class="graph-table-wrap"><table class="graph-table"><thead><tr><th>Repository</th><th>Change</th><th>State</th><th>Date</th><th>Linked by</th></tr></thead><tbody>${rows.map(x=>`<tr data-live-key="why-${esc(x.key)}"><td>${esc(x.repository)}</td><td>${graphLink(x.url,x.label)}${x.title?`<small>${esc(x.title)}</small>`:''}</td><td>${esc(x.state)}</td><td>${esc(date(x.at))}</td><td>${esc(graphLinkRules[x.rule]||x.rule||'')}</td></tr>`).join('')}</tbody></table></div>`:!entry?.loading&&!entry?.error?`<p>${syncWarnings.size?'No linked change is known yet.':'No merge request or commit is linked to this Feature.'}</p>`:''}${[...syncWarnings.values()].map(w=>`<p class="muted">${esc(w.name)}: ${esc(w.parts.join('; '))}.</p>`).join('')}${entry?.limited?'<p class="muted">The repository history shows only its newest 50 merge requests and 50 commits.</p>':''}</section>`;
}
function graphWhyView(f){
 const memories=inFeature('memories'),newest=kind=>memories.filter(m=>m.kind===kind).slice().reverse(),decisions=newest('decision'),discoveries=newest('discovery'),questions=memories.filter(m=>['question','blocker'].includes(m.kind)&&m.status==='open').slice().reverse(),handoff=newest('handoff')[0],ints=new Map(inFeature('integrations').map(i=>[i.id,i.title])),cut=new Set(list(state.projection?.truncated));
 const memory=(m,why=false)=>`<article class="row" data-live-key="why-memory-${esc(m.id)}"><h3>${esc(m.title||m.kind)}</h3>${why?`<dl>${detail('Why',m.reason)}</dl>`:''}${m.body?`<p class="body-copy">${esc(m.body)}</p>`:''}<p class="meta">${esc(m.actor)} · ${esc(date(m.created_at))}${m.integration_id?` · ${esc(ints.get(m.integration_id)||m.integration_id)}`:''}${m.commit?` · ${esc(m.commit)}`:''}</p></article>`;
 const goal=detail('Goal',f.goal)+detail('Problem',f.problem)+detail('Requirements',f.requirements),context=detail('Constraints',f.constraints)+detail('Context',f.context);
 return `<section class="panel"><h2>Goal and problem</h2>${goal?`<dl>${goal}</dl>`:'<p>No goal is recorded for this Feature.</p>'}</section><section class="panel"><div class="section-heading"><h2>Decisions</h2>${button('record_decision','Record decision')}</div>${decisions.length?decisions.map(m=>memory(m,true)).join(''):cut.has('memories:decision')?'<p>Decisions exist but were too large to load here.</p>':'<p>No decision is recorded for this Feature.</p>'}${decisions.length&&cut.has('memories:decision')?'<p class="muted">Only the newest decisions are shown.</p>':''}</section><section class="panel"><h2>Constraints and discoveries</h2>${context?`<dl>${context}</dl>`:''}${discoveries.map(m=>memory(m)).join('')}${!context&&!discoveries.length&&!cut.has('memories:discovery')?'<p>No constraint or discovery is recorded for this Feature.</p>':''}${cut.has('memories:discovery')?`<p class="muted">${discoveries.length?'Only the newest discoveries are shown.':'Discoveries exist but were too large to load here.'}</p>`:''}</section>${questions.length||cut.has('memories:question')||cut.has('memories:blocker')?`<section class="panel"><h2>Open questions and blockers</h2>${questions.map(m=>memory(m)).join('')}${cut.has('memories:question')||cut.has('memories:blocker')?'<p class="muted">Older questions or blockers may be open; only the newest are loaded.</p>':''}</section>`:''}${graphWhyChanges(f,featureWhy.get(f.id))}${handoff||cut.has('memories:handoff')?`<section class="panel"><h2>Latest handoff</h2>${handoff?`<article class="row" data-live-key="why-handoff-${esc(handoff.id)}"><h3>${esc(handoff.title)}</h3><p class="meta">${esc(date(handoff.created_at))}</p><dl>${detail('Current',handoff.current)}${detail('Remaining',handoff.remaining)}${detail('Next',handoff.next)}${detail('Warnings',handoff.warnings)}</dl></article>`:'<p>A handoff exists but was too large to load here.</p>'}</section>`:''}`;
}
function featureGraphView(f){
 const choice=graphChoice(f.id),entry=featureGraphs.get(f.id);
 // Queue outside render so an asynchronous response cannot replace another feature's page.
 const jiraCount=list(f.jira_keys).length;if(choice.tab==='jira'&&!jiraCount)choice.tab='why';
 if(!featureLoading(f)&&choice.tab==='why'&&!featureWhy.has(f.id))queueMicrotask(()=>{if(!featureWhy.has(f.id))graphWhyFetch(f);});
 if(!state.projection&&['map','slices','deployments'].includes(choice.tab)&&(!entry||entry.state!==state))queueMicrotask(()=>{if(selectedFeature()?.id===f.id&&['map','slices','deployments'].includes(graphChoice(f.id).tab))graphFetch(f);});
 const tabs=`<nav class="graph-tabs" aria-label="Feature views">${[['why','Why'],...(jiraCount?[['jira',`Jira issues (${jiraCount})`]]:[]),['work','Work & history'],['map','Delivery graph'],['slices','Source slices'],['deployments','Environments']].map(([k,t])=>`<button data-graph-tab="${k}" aria-pressed="${choice.tab===k}">${t}</button>`).join('')}</nav>`;
 if(['why','work','jira'].includes(choice.tab)&&featureLoading(f))return graphHeading(f,choice.tab)+tabs+'<section class="panel" aria-busy="true"><p>Loading this Feature…</p></section>';
 if(choice.tab==='why')return graphHeading(f,choice.tab)+tabs+graphWhyView(f);
 if(choice.tab==='work')return tabs+featureRecordView(f);
 if(choice.tab==='jira')return graphHeading(f,choice.tab)+tabs+jiraIssuePanel(f);
 const g=entry?.data;
 return graphHeading(f,choice.tab)+tabs+(entry?.error?`<div class="graph-alert" role="alert">${esc(entry.error)} ${g?'Showing the last successful snapshot.':''}<button data-graph-refresh>Retry</button></div>`:'')+(!g?`<section class="panel" aria-busy="${!!entry?.loading}"><p>${entry?.error?'Graph unavailable. Retry to load it.':state.projection&&!entry?.loading?'Delivery graph is loaded on request. It can inspect extensive feature history; the recent browser view does not load it automatically.':'Loading repositories, pull requests and deployment evidence…'}${state.projection&&!entry?.loading?'<button data-graph-refresh>Load delivery graph</button>':''}</p></section>`:graphContent(g,choice,entry));
}
function graphContent(g,c,entry){
 const repos=list(g.repositories),prs=repos.flatMap(r=>list(r.pull_requests));
 if(c.repository&&!repos.some(r=>r.repository.id===c.repository)){c.repository='';c.selected='';}
 const selected=repos.find(r=>r.repository.id===c.repository);
 const toolbar=`<div class="graph-toolbar"><label>Repository<select id="graph-repository"><option value="">All repositories (${repos.length})</option>${repos.map(r=>`<option value="${esc(r.repository.id)}" ${c.repository===r.repository.id?'selected':''}>${esc(r.repository.name)}</option>`).join('')}</select></label>${c.tab==='map'?`<label>Pull requests<select id="graph-status">${[['all','All states'],['open','Open / draft'],['merged','Merged'],['closed','Closed']].map(([k,t])=>`<option value="${k}" ${c.status===k?'selected':''}>${t}</option>`).join('')}</select></label>`:''}<div class="graph-toolbar-end"><span class="meta">${entry.loading?'Updating…':'Stored observations · see evidence timestamps'}</span><button data-graph-refresh aria-label="Refresh delivery graph">Refresh graph</button></div></div>`;
 const counts=`<div class="graph-metrics"><div><strong>${repos.length}</strong><span>Repositories</span></div><div><strong>${prs.filter(p=>graphStatus(p.status)==='merged').length}</strong><span>Merged PRs</span></div><div><strong>${prs.filter(p=>['open','draft'].includes(graphStatus(p.status))).length}</strong><span>Open PRs</span></div><div><strong>${list(g.deployments).length}</strong><span>Deployment operations</span></div></div>`;
 return counts+toolbar+(c.tab==='slices'?graphSlices(g,c):c.tab==='deployments'?graphEnvironments(g,c):`<div class="graph-legend"><span><i class="graph-dot merged"></i>Merged into target</span><span><i class="graph-dot open"></i>Open / not merged</span><span><i class="graph-dot reported"></i>Historical report</span><span><i class="graph-dot unknown"></i>Unknown runtime</span></div>${selected?graphRepository(g,selected,c):graphOverview(g,c)}${graphInspector(g,c)}${graphHistory(g,c)}`);
}
function graphHistory(g,c){
 const h=g.repository_history||{},mine=x=>!c.repository||x.repository_id===c.repository,mrs=list(h.merge_requests).filter(mine),commits=list(h.commits).filter(mine);
 if(!mrs.length&&!commits.length)return '';
 const rules={manual:'Linked by hand',feature_line:'RCP-Feature line',integration:'Integration',jira_key:'Jira key'};
 const row=(name,url,label,text,state,at,rule)=>`<tr><td>${esc(name)}</td><td>${graphLink(url,label)}<small>${esc(text)}</small></td><td>${esc(state)}</td><td>${esc(date(at))}</td><td>${esc(rules[rule]||rule)}</td></tr>`;
 return `<section class="panel" data-live-key="graph-repository-history"><span class="eyebrow">COLLECTED FROM REPOSITORIES</span><h2>Merge requests and direct commits</h2><p class="muted">${h.merge_requests_total||0} merge requests and ${h.commits_total||0} commits without one. The newest 50 of each are shown.</p><div class="graph-table-wrap"><table class="graph-table"><thead><tr><th>Repository</th><th>Change</th><th>State</th><th>Date</th><th>Linked by</th></tr></thead><tbody>${mrs.map(x=>row(x.repository,x.url,'!'+x.number,x.title,x.state,x.merged_at||x.updated_at,x.link_rule)).join('')}${commits.map(x=>row(x.repository,x.url,graphSHA(x.sha),String(x.message||'').split('\n')[0],'direct commit',x.landed_at,x.link_rule)).join('')}</tbody></table></div></section>`;
}
function graphPRs(r,c){return list(r.pull_requests).filter(p=>c.status==='all'||(c.status==='open'?['open','draft'].includes(graphStatus(p.status)):graphStatus(p.status)===c.status));}
function graphOverview(g,c){
 const visible=list(g.repositories).filter(r=>c.status==='all'||graphPRs(r,c).length).slice().sort((a,b)=>Number(!list(a.pull_requests).length)-Number(!list(b.pull_requests).length)||a.repository.name.localeCompare(b.repository.name));
 return `<section class="graph-board" aria-label="Repository delivery graph"><div class="graph-lane graph-lane-labels"><span>Repository / work</span><span>Source branches</span><span>Pull requests</span><span>Target branches</span><span>Environment evidence</span></div>${visible.map(r=>{
 const ps=graphPRs(r,c),sources=[...new Set((ps.length?ps.map(p=>p.source_branch):list(r.branches).map(b=>b.name)).filter(Boolean))],targets=[...new Set(ps.map(p=>p.target_branch).filter(Boolean))];
 const merged=ps.filter(p=>graphStatus(p.status)==='merged').length,open=ps.filter(p=>['open','draft'].includes(graphStatus(p.status))).length;
 const snapshots=list(g.reported_snapshots).filter(s=>list(s.components).some(x=>x.repository_id===r.repository.id));
 return `<article class="graph-lane" data-live-key="graph-repo-${esc(r.repository.id)}"><button class="graph-repo-node" data-graph-repo="${esc(r.repository.id)}"><span class="meta">${esc(r.repository.role||'Repository')}</span><strong>${esc(r.repository.name.replace(/^.*\//,''))}</strong><span>${list(r.integrations).length} integrations · ${list(r.commits).length} commits</span><span class="graph-open-label">Explore branches →</span></button><div class="graph-node branch-node">${sources.length?sources.slice(0,2).map(b=>`<code title="${esc(b)}">${esc(b)}</code>`).join(''):'<span class="muted">No PR branch evidence</span>'}${sources.length>2?`<span class="meta">+ ${sources.length-2} source branches</span>`:''}</div><button class="graph-node pr-node" data-graph-repo="${esc(r.repository.id)}"><strong>${ps.length} pull requests</strong><span class="graph-counts"><b>${merged} merged</b>${open?`<em>${open} open</em>`:''}</span><span class="meta">View merge directions</span></button><div class="graph-node target-node">${targets.length?targets.map(b=>`<div><code>${esc(b)}</code><span class="meta">${ps.filter(p=>p.target_branch===b&&graphStatus(p.status)==='merged').length} merged</span></div>`).join(''):'<span class="muted">Target unknown</span>'}</div><button class="graph-node evidence-node" data-graph-env="${esc(r.repository.id)}">${list(r.runtime).length?graphRuntimeSummary(r):snapshots.length?`<span class="graph-evidence reported">Historical report</span><code>${esc(graphSHA(snapshots[0].components.find(x=>x.repository_id===r.repository.id)?.commit))}</code><span class="meta">${esc(snapshots[0].reported_at)} · inspect snapshot</span>`:'<span class="graph-evidence unknown">Inspect runtime evidence</span><span class="meta">Merge ≠ deployment</span>'}</button></article>`;
 }).join('')||'<p class="empty">No repositories match this PR state.</p>'}</section><p class="graph-footnote">Arrows show recorded PR direction, not Git ancestry. Select a repository to inspect each source branch, target and merge SHA. A merged PR does not prove deployment.</p>`;
}
function graphRepository(g,r,c){
 const ps=graphPRs(r,c).slice().sort((a,b)=>String(b.merged_at||b.created_at||'').localeCompare(String(a.merged_at||a.created_at||''))||String(a.id).localeCompare(String(b.id)));
 return `<section class="panel graph-repository"><div class="section-heading"><div><span class="eyebrow">REPOSITORY FLOW</span><h2>${graphLink(r.repository.url,r.repository.name)}</h2><p class="meta">${list(r.integrations).length} integrations · ${list(r.commits).length} linked commits · ${ps.length} matching PRs</p></div><button data-graph-repo="">← All repositories</button></div><div class="graph-pr-header"><span>Source branch / HEAD</span><span>Pull request</span><span>Target / merge commit</span></div>${graphRuntimeDetails(r)}${ps.map(p=>`<article class="graph-pr-row ${esc(graphStatus(p.status))}" data-live-key="graph-pr-${esc(p.url||p.id)}"><div class="graph-node branch-node"><span class="meta">From</span><code>${esc(p.source_branch||'Unknown branch')}</code><small>${esc(graphSHA(p.head_sha))}</small></div><button class="graph-node pr-node ${c.selected===p.url?'selected':''}" data-graph-pr="${esc(p.url)}"><div class="row-heading"><strong>PR #${esc(p.id)}</strong>${badge(graphStatus(p.status))}${graphPipelineBadge(p.pipeline_state)}</div><span class="graph-pr-title">${esc(p.title||'Pull request')}</span><small>${p.draft?'Draft · ':''}Approval ${esc(p.approval_state||'unknown')} (${Number(p.approvals_count||0)}) · ${p.author?'By '+esc(p.author):'Author unknown'}${p.merged_by?' · Merged by '+esc(p.merged_by):''}</small><small>Approvers: ${list(p.approvers).length?list(p.approvers).map(esc).join(', '):'unknown'}</small><small>${p.merged_at?'Merged '+esc(date(p.merged_at)):p.created_at?'Opened '+esc(date(p.created_at)):'Timestamp not recorded'}</small></button><div class="graph-node target-node"><span class="meta">${graphStatus(p.status)==='merged'?'Merged into':'Proposed target'}</span><code>${esc(p.target_branch||'Unknown branch')}</code><small>${p.merge_sha?esc(graphSHA(p.merge_sha)):'No merge commit recorded'}</small></div></article>`).join('')||'<p class="empty">No matching PRs. Branch and commit references remain available under Work & history.</p>'}</section>`;
}
function graphInspector(g,c){
 if(!c.selected)return '';
 const p=list(g.repositories).flatMap(r=>list(r.pull_requests)).find(p=>p.url===c.selected);
 if(!p)return '';
 return `<section class="graph-inspector" aria-label="Pull request details"><div class="section-heading"><div><span class="eyebrow">PULL REQUEST EVIDENCE</span><h2>${graphLink(p.url,'PR #'+p.id)}</h2></div><button data-graph-close aria-label="Close pull request details">Close</button></div><h3>${esc(p.title)}</h3>${badge(graphStatus(p.status))}<dl>${detail('Source branch',p.source_branch)}${detail('Target branch',p.target_branch)}${detail('HEAD commit',p.head_sha)}${detail('Merge commit',p.merge_sha||'Not recorded')}${detail('Draft',p.draft?'Yes':'No')}${detail('Approval state',p.approval_state||'unknown')}${detail('Approvals count',p.approvals_count||0)}${detail('Approvers',list(p.approvers).join(', ')||'Unknown')}${detail('Author',p.author||'Unknown')}${detail('Merged by',p.merged_by||'Unknown')}${detail('Pipeline state',p.pipeline_state||'unknown')}${detail('Pipeline observed at',p.pipeline_observed_at||'Unknown')}${detail('Pipeline last seen at',p.pipeline_last_seen_at||'Unknown')}${detail('Merged at',p.merged_at?date(p.merged_at):'Not merged / not recorded')}${detail('Observed at',date(p.observed_at))}${detail('Evidence',p.evidence)}${detail('Integrations',list(p.integration_ids).map(id=>list(g.integrations).find(i=>i.id===id)?.title||id))}${detail('Source record',p.source_memory_id)}</dl><p class="graph-footnote">This is recorded Git evidence. Runtime health must be verified separately.</p></section>`;
}
function graphSlices(g,c){
 const rs=list(g.revisions).filter(r=>!c.repository||r.repository_id===c.repository),comps=list(g.compositions).filter(x=>!c.repository||list(x.revision_snapshots).some(r=>r.repository_id===c.repository));
 return `<section class="panel"><span class="eyebrow">PINNED SOURCE STATE</span><h2>Environment compositions</h2><p class="muted">Each composition records exact selected revisions. It is a source plan, not proof of deployment.</p>${comps.map(x=>`<article class="graph-snapshot" data-live-key="graph-composition-${esc(x.id)}"><div class="row-heading"><h3>${esc(x.name)}</h3>${badge(x.status)}</div><p class="meta">${esc(x.environment_snapshot?.name||x.environment_id)} · ${esc(date(x.created_at))}</p>${list(x.components).map(comp=>`<div class="graph-slice-line"><code>${esc(comp.base_ref)} @ ${esc(graphSHA(comp.base_commit))}</code><span>+ ${list(comp.revision_ids).length} revisions →</span><code>${esc(comp.target_branch||'Not generated')}</code></div>`).join('')}<details><summary>Exact pinned revisions</summary>${graphRevisionTable(g,list(x.revision_snapshots))}</details></article>`).join('')||'<div class="graph-empty"><strong>No saved composition for this feature.</strong><p>Imported PR history is not a generated test branch. Create a composition in Environments & delivery to pin a test slice.</p><a href="#delivery">Environments & delivery →</a></div>'}</section><section class="panel"><h2>Integration revisions</h2>${rs.length?graphRevisionTable(g,rs):'<p class="muted">No immutable integration revisions captured. Commit and PR history is visible in Delivery graph.</p>'}</section>${graphReported(g,c)}`;
}
function graphRevisionTable(g,rs){return `<div class="graph-table-wrap"><table class="graph-table"><thead><tr><th>Repository / integration</th><th>Branch</th><th>Base → HEAD</th></tr></thead><tbody>${rs.map(r=>`<tr><td>${esc(list(g.repositories).find(x=>x.repository.id===r.repository_id)?.repository.name||r.repository_id)}<small>${esc(list(g.integrations).find(x=>x.id===r.integration_id)?.title||r.integration_id)}</small></td><td><code>${esc(r.branch)}</code></td><td><code title="${esc(r.base_commit)}">${esc(graphSHA(r.base_commit))}</code> → <code title="${esc(r.head_commit)}">${esc(graphSHA(r.head_commit))}</code></td></tr>`).join('')}</tbody></table></div>`;}
function graphReported(g,c){return list(g.reported_snapshots).filter(s=>!c.repository||list(s.components).some(x=>x.repository_id===c.repository)).map(s=>`<section class="panel graph-reported"><div class="section-heading"><div><span class="eyebrow">HISTORICAL SOURCE SNAPSHOT</span><h2>${esc(s.cluster||'Reported environment')}</h2></div><span class="graph-evidence reported">Reported · not live</span></div><p class="meta">${esc(s.reported_at)} · namespace ${esc(s.namespace||'unknown')}</p><p>${esc(s.reported_health)}</p><p class="graph-footnote">${esc(s.limits||'Historical report; runtime has not been re-observed.')}</p><div class="graph-table-wrap"><table class="graph-table"><thead><tr><th>Repository</th><th>Recorded commit</th><th>Evidence</th></tr></thead><tbody>${list(s.components).filter(x=>!c.repository||x.repository_id===c.repository).map(x=>`<tr><td>${esc(x.name)}</td><td><code title="${esc(x.commit)}">${graphLink(x.url,graphSHA(x.commit))}</code></td><td><span class="graph-evidence reported">Reported runtime</span></td></tr>`).join('')}</tbody></table></div></section>`).join('');}
function graphEnvironments(g,c){
 const repo=list(g.repositories).find(r=>r.repository.id===c.repository),intIDs=repo?new Set(list(repo.integrations)):null;
 const deployments=list(g.deployments).filter(d=>!intIDs||list(d.integration_ids).some(id=>intIDs.has(id))||d.repository_id===c.repository||list(d.sources).some(x=>x.repository_id===c.repository)||d.integration_id&&intIDs.has(d.integration_id));
 return `${typeof runtimeFeaturePanels==='function'?runtimeFeaturePanels(g,c):''}<section class="panel"><span class="eyebrow">DESIRED → GITOPS → RUNTIME</span><h2>Deployment evidence</h2><p class="muted">Only operations linked to this feature. GitOps applied means desired state changed; runtime observations are shown separately.</p>${deployments.map(d=>`<article class="graph-snapshot"><div class="row-heading"><h3>${esc(d.environment_name||list(g.environments).find(e=>e.id===d.environment_id)?.name||d.environment_id||'Environment unspecified')}</h3>${badge(d.deployment_state||d.status)}</div><div class="graph-deploy-flow"><div class="graph-node"><span class="meta">Source</span><code>${esc(graphSHA(d.source_commit))}</code></div><div class="graph-node"><span class="meta">Desired artifact</span><code>${esc(d.digest||'Unknown')}</code></div><div class="graph-node"><span class="meta">GitOps commit</span><code>${esc(graphSHA(d.gitops_commit))}</code></div></div><dl>${detail('Operation',d.operation_id)}</dl>${list(d.runtime_observations).length?list(d.runtime_observations).map(o=>`<div class="graph-runtime"><span class="graph-evidence ${o.healthy?'merged':'open'}">Observed ${o.healthy?'healthy':'unhealthy'}</span><span class="meta">${esc(date(o.created_at))}</span><p>${esc(o.details)}</p><code>${esc(o.artifact_digest)}</code></div>`).join(''):'<div class="graph-empty">Runtime unknown — no observation recorded for this operation.</div>'}</article>`).join('')||'<div class="graph-empty"><strong>No deployment operation recorded for this selection.</strong><p>PRs and reported production commits do not establish what is running now.</p></div>'}</section>${graphBuilds(g,c)}${graphReported(g,c)}`;
}
function graphBuilds(g,c){
 const artifacts=list(g.artifacts).filter(a=>!c.repository||a.repository_id===c.repository);
 const repo=list(g.repositories).find(r=>r.repository.id===c.repository);
 const builds=list(g.builds).filter(b=>!repo||b.request?.repository===repo.repository.name||artifacts.some(a=>a.operation_id===b.operation_id));
 return `<section class="panel"><h2>Builds & artifacts</h2>${builds.map(b=>`<article class="graph-snapshot"><div class="row-heading"><h3>${graphLink(b.result?.url,b.request?.workflow||'Build run')}</h3>${badge(b.result?.conclusion||b.result?.status||'unknown')}</div><p>${esc(b.request?.repository)} · <code>${esc(graphSHA(b.request?.source_sha))}</code></p><p class="meta">${esc(date(b.created_at))} · ${esc(b.operation_id)}</p></article>`).join('')||'<p class="muted">No build execution recorded for this selection.</p>'}${artifacts.map(a=>`<article class="graph-snapshot"><div class="row-heading"><h3>${esc(a.image_repository)}${a.tag?':'+esc(a.tag):''}</h3>${badge(a.availability)}</div><p><code>${esc(a.digest||'Digest unknown')}</code></p><p class="meta">Source ${esc(graphSHA(a.source_commit))} · availability observed ${esc(date(a.observed_at))}</p></article>`).join('')||'<p class="muted">No immutable image evidence recorded.</p>'}</section>`;
}
document.addEventListener('click',e=>{
 const b=e.target.closest('[data-graph-tab],[data-graph-repo],[data-graph-env],[data-graph-pr],[data-graph-close],[data-graph-refresh],[data-why-retry]');if(!b)return;
 const f=selectedFeature();if(!f)return;const c=graphChoice(f.id);
 if(b.hasAttribute('data-graph-tab')){c.tab=b.dataset.graphTab;c.selected='';if(c.tab==='why'){if(!featureLoading(f))graphWhyFetch(f);}else if(['map','slices','deployments'].includes(c.tab)&&!featureGraphs.has(f.id))graphFetch(f,true);}
 if(b.hasAttribute('data-graph-repo')){c.repository=b.dataset.graphRepo;c.selected='';}
 if(b.hasAttribute('data-graph-env')){c.repository=b.dataset.graphEnv;c.tab='deployments';c.selected='';}
 if(b.hasAttribute('data-graph-pr'))c.selected=b.dataset.graphPr;
 if(b.hasAttribute('data-graph-close'))c.selected='';
 if(b.hasAttribute('data-graph-refresh')){graphFetch(f,true);return;}
 if(b.hasAttribute('data-why-retry')){graphWhyFetch(f);render(true);return;}
 render(true);
 const selector=document.querySelector('#graph-repository');if(selector)selector.value=c.repository;
 if(c.selected)document.querySelector('.graph-inspector button')?.focus({preventScroll:true});
});
document.addEventListener('change',e=>{if(!['graph-repository','graph-status'].includes(e.target.id))return;const f=selectedFeature();if(!f)return;const c=graphChoice(f.id);c[e.target.id==='graph-repository'?'repository':'status']=e.target.value;c.selected='';render(true);});
document.addEventListener('keydown',e=>{if(e.key==='Escape'&&selectedFeature()){const c=graphChoice(featureID());if(c.selected){c.selected='';render(true);}}});

function graphRuntimeSummary(r){
 const observations=list(r.runtime),matches=observations.flatMap(x=>list(x.matches));
 const confirmed=matches.some(x=>x.evidence==='digest_provenance');
 const labels=[...new Set(matches.map(x=>x.branch))];
 const latest=observations.map(x=>x.observed_at).sort().at(-1);
 return `<span class="graph-evidence ${confirmed?'merged':labels.length?'reported':'unknown'}">${confirmed?'Digest-linked source':labels.length?'SHA tag match · hint':'Runtime observed'}</span><span>${esc([...new Set(observations.map(x=>x.environment))].join(', '))} · ${observations.length} containers</span>${labels.slice(0,2).map(x=>`<code>${esc(x)}</code>`).join('')}${labels.length>2?`<span class="meta">+ ${labels.length-2} matches</span>`:''}<span class="meta">${esc(date(latest))} · ${latest&&Date.now()-Date.parse(latest)>300000?'older than 5 min · ':''}inspect versions</span>`;
}
function graphRuntimeDetails(r){
 if(!list(r.runtime).length)return '';
 return `<details class="graph-runtime"><summary>Runtime ↔ branch evidence (${list(r.runtime).length} containers)</summary><p class="graph-footnote">SHA tag matches are hints, not deployment proof. PR/build commits are historical references, not necessarily current branch HEADs. No match does not mean the feature is absent.</p>${list(r.runtime).map(x=>`<article class="graph-snapshot"><strong>${esc(x.environment)} · ${esc(x.component)}</strong><p class="meta">${esc(x.context)} · ${esc(x.workload)} · ${esc(date(x.observed_at))}</p>${badge(x.health)}${list(x.images).map(i=>`<p><code>${esc(i)}</code></p>`).join('')}${list(x.matches).map(m=>`<p><span class="graph-evidence ${m.evidence==='digest_provenance'?'merged':'reported'}">${m.evidence==='digest_provenance'?'Digest provenance':'Tag SHA hint'}</span> <code>${esc(m.branch)}</code> @ <code>${esc(graphSHA(m.commit))}</code><span class="meta"> · ${esc(m.pod)}</span></p>`).join('')||'<p class="muted">No source match established for observed running Pods.</p>'}</article>`).join('')}</details>`;
}
