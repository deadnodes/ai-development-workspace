import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {JSDOM} from 'jsdom';

const html=fs.readFileSync(new URL('./static/index.html',import.meta.url),'utf8');
const tick=()=>new Promise(resolve=>setTimeout(resolve,0));
const sha='1234567890abcdef1234567890abcdef12345678';
const feature={id:'feature-one',product_id:'p',title:'Feature one',status:'active'};
const prs=[
 {id:'12',url:'https://github.com/org/api/pull/12',repository_id:'api',integration_ids:['i'],title:'Merged API',status:'MERGED',source_branch:'feature/api',target_branch:'dev',head_sha:sha,merge_sha:'abcdef1234567890',merged_at:'2026-09-10T12:00:00Z',observed_at:'2026-09-16T12:00:00Z',evidence:'recorded'},
 {id:'13',url:'https://github.com/org/api/pull/13',repository_id:'api',integration_ids:['i'],title:'Release API',status:'OPEN',source_branch:'dev',target_branch:'main',head_sha:sha,evidence:'recorded'},
 {id:'14',url:'javascript:alert(1)',repository_id:'api',integration_ids:['i'],title:'<img src=x onerror=alert(1)>',status:'CLOSED',source_branch:'<script>bad()</script>',target_branch:'main',evidence:'recorded'},
];
const revision={id:'rev',repository_id:'api',integration_id:'i',branch:'feature/api',base_commit:'aaaa0000',head_commit:sha};
const fixture={feature,repositories:[
 {repository:{id:'api',name:'org/api',url:'https://github.com/org/api',role:'APPLICATION'},integrations:['i'],branches:[],pull_requests:prs,commits:[sha]},
 {repository:{id:'ui',name:'org/ui',url:'https://github.com/org/ui'},integrations:['j'],branches:[],pull_requests:[],commits:[]},
],integrations:[{id:'i',title:'API work'},{id:'j',title:'UI work'}],environments:[{id:'dev',name:'DEV'}],revisions:[revision],compositions:[{id:'slice',name:'API test slice',status:'planned',environment_id:'dev',created_at:'2026-09-16T12:00:00Z',components:[{base_ref:'main',base_commit:'aaaa0000',revision_ids:['rev'],target_branch:'generated/dev'}],revision_snapshots:[revision]}],builds:[],artifacts:[],deployments:[
 {operation_id:'op-pending',repository_id:'api',integration_ids:['i'],environment_id:'dev',deployment_state:'GITOPS_APPLIED',source_commit:sha,digest:'sha256:expected',gitops_commit:'bbbb0000',runtime_observations:[]},
 {operation_id:'op-observed',repository_id:'ui',integration_ids:['j'],environment_id:'dev',deployment_state:'DEPLOYED',source_commit:sha,digest:'sha256:actual',gitops_commit:'cccc0000',runtime_observations:[{healthy:true,created_at:'2026-09-16T12:00:00Z',details:'Pod checked',artifact_digest:'sha256:actual'}]},
],reported_snapshots:[{memory_id:'report',reported_at:'2026-09-12',cluster:'Old production',namespace:'prod',reported_health:'Healthy per historical report',limits:'Not re-observed',components:[{repository_id:'api',name:'org/api',commit:sha,url:'https://github.com/org/api/commit/'+sha}]}]};
function browser(){
 const dom=new JSDOM(html,{url:'http://localhost/?product=p#feature-one',runScripts:'outside-only'}),w=dom.window;
 const pending=[],historyPending=[];
 w.fetch=path=>path.endsWith('/graph')?new Promise((resolve,reject)=>pending.push({path,resolve,reject})):path.startsWith('/api/merge-requests?')||path.startsWith('/api/commits?')?new Promise((resolve,reject)=>historyPending.push({path,resolve,reject})):new Promise(()=>{});
 const run=s=>vm.runInContext(s,dom.getInternalVMContext());
 for(const name of ['app','external','live','graph'])run(fs.readFileSync(new URL(`./static/${name}.js`,import.meta.url),'utf8'));
 w.fixtureState={products:[{id:'p',name:'Product'}],features:[feature,{id:'feature-two',product_id:'p',title:'Feature two',status:'active'}]};
 run('state=fixtureState;render()');
 const click=s=>{const e=w.document.querySelector(s);assert.ok(e,`Missing ${s}`);e.click();};
 const change=(s,value)=>{const e=w.document.querySelector(s);e.value=value;e.dispatchEvent(new w.Event('change',{bubbles:true}));};
 const text=()=>w.document.querySelector('#main').textContent;
 return {dom,w,run,pending,historyPending,click,change,text};
}
const b=browser();
try{
 await tick();assert.equal(b.pending.length,0);assert.equal(b.w.document.querySelector('[data-graph-tab="why"]').getAttribute('aria-pressed'),'true');assert.match(b.text(),/No decision is recorded for this Feature/);
 b.click('[data-graph-tab="map"]');assert.equal(b.pending.length,1);assert.equal(b.pending[0].path,'/api/features/feature-one/graph');assert.match(b.text(),/Loading repositories/);
 b.pending.shift().resolve({ok:true,json:async()=>fixture});await tick();
 assert.equal(b.w.document.querySelectorAll('.graph-lane:not(.graph-lane-labels)').length,2);
 assert.match(b.text(),/Historical report/);assert.match(b.text(),/Merge ≠ deployment/);
 b.click('[data-graph-repo="api"]');
 assert.equal(b.w.document.querySelector('#graph-repository').value,'api','drilldown keeps visible repository selector aligned');
 assert.equal(b.w.document.querySelectorAll('.graph-pr-row').length,3);
 assert.match(b.text(),/feature\/api/);assert.match(b.text(),/Merged into/);assert.match(b.text(),/Proposed target/);
 assert.equal(b.w.document.querySelector('#main img'),null);assert.equal(b.w.document.querySelector('#main script'),null);
 b.change('#graph-status','open');assert.equal(b.w.document.querySelectorAll('.graph-pr-row').length,1);assert.match(b.text(),/Release API/);assert.doesNotMatch(b.text(),/Merged API/);
 b.change('#graph-status','merged');assert.equal(b.w.document.querySelectorAll('.graph-pr-row').length,1);
 b.click('[data-graph-pr]');assert.match(b.w.document.querySelector('.graph-inspector').textContent,new RegExp(sha));assert.match(b.w.document.querySelector('.graph-inspector').textContent,/API work/);
 assert.equal(b.w.document.querySelector('.graph-inspector a').rel,'noopener noreferrer');
 b.w.document.dispatchEvent(new b.w.KeyboardEvent('keydown',{key:'Escape',bubbles:true}));assert.equal(b.w.document.querySelector('.graph-inspector'),null);
 b.change('#graph-status','closed');b.click('[data-graph-pr]');assert.equal(b.w.document.querySelector('.graph-inspector a'),null,'unsafe Git URL stays plain text');assert.equal(b.w.document.querySelector('#main [onerror]'),null);
 b.click('[data-graph-tab="slices"]');assert.match(b.text(),/API test slice/);assert.match(b.text(),/generated\/dev/);assert.match(b.text(),/source plan, not proof of deployment/);assert.match(b.text(),/Reported · not live/);
 b.click('[data-graph-tab="deployments"]');assert.match(b.text(),/op-pending/);assert.doesNotMatch(b.text(),/op-observed/);assert.match(b.text(),/Runtime unknown/);assert.match(b.text(),/Reported · not live/);
 b.change('#graph-repository','');assert.match(b.text(),/Observed healthy/);assert.match(b.text(),/Pod checked/);assert.match(b.text(),/Runtime unknown/);
 b.click('[data-graph-tab="work"]');assert.match(b.text(),/Implementation plan/);assert.match(b.text(),/Development memory/);
 // A failed refresh retains its prior snapshot and exposes an explicit retry.
 b.click('[data-graph-tab="map"]');b.click('[data-graph-refresh]');assert.equal(b.pending.length,1);b.pending.shift().reject(new Error('Graph offline'));await tick();
 assert.match(b.text(),/Graph offline/);assert.match(b.text(),/last successful snapshot/);
 b.click('[data-graph-refresh]');b.pending.shift().resolve({ok:true,json:async()=>fixture});await tick();assert.doesNotMatch(b.text(),/Graph offline/);
 // A slow response from the previous feature must not repaint the new route.
 b.click('[data-graph-refresh]');const stale=b.pending.shift();
 b.w.history.replaceState(null,'','/?product=p#feature-two');b.run('render()');await tick();
 assert.equal(b.pending.length,0);stale.resolve({ok:true,json:async()=>fixture});await tick();assert.match(b.text(),/Feature two/);assert.doesNotMatch(b.text(),/Feature one/);
 b.click('[data-graph-tab="map"]');assert.equal(b.pending.length,1);
 b.pending.shift().resolve({ok:true,json:async()=>({...fixture,feature:{...feature,id:'feature-two',title:'Feature two'},repositories:[],deployments:[],reported_snapshots:[]})});await tick();assert.match(b.text(),/Feature two/);assert.doesNotMatch(b.text(),/org\/api/);
}finally{b.dom.window.close();}
const offline=browser();
try{await tick();offline.click('[data-graph-tab="map"]');offline.pending.shift().resolve({ok:false,json:async()=>({error:'No graph'})});await tick();assert.match(offline.text(),/Graph unavailable/);offline.click('[data-graph-refresh]');offline.pending.shift().resolve({ok:true,json:async()=>fixture});await tick();assert.match(offline.text(),/Repositories/);assert.doesNotMatch(offline.text(),/Graph unavailable/);}finally{offline.dom.window.close();}
console.log('Feature graph: API loading/retry, navigation races, repository/PR filters, evidence separation, slices and safe links passed.');
const runtimeBrowser=browser();
try{
 await tick();
 runtimeBrowser.click('[data-graph-tab="map"]');
 const enriched=structuredClone(fixture);
 enriched.repositories[0].runtime=[{environment:'DEV',component:'api',context:'cluster',workload:'ns/app',health:'HEALTHY',observed_at:'2026-09-16T12:00:00Z',images:['ghcr.io/org/api:dev-12345678'],matches:[{branch:'dev (build commit) <img src=x onerror=alert(1)>',commit:sha,evidence:'tag_sha_hint',pod:'pod'}]}];
 runtimeBrowser.pending.shift().resolve({ok:true,json:async()=>enriched});await tick();
 assert.match(runtimeBrowser.text(),/SHA tag match · hint/);
 assert.equal(runtimeBrowser.w.document.querySelector('#main [onerror]'),null);
 runtimeBrowser.click('[data-graph-repo="api"]');
 assert.match(runtimeBrowser.text(),/Runtime ↔ branch evidence/);
 assert.match(runtimeBrowser.text(),/not necessarily current branch HEADs/);
 assert.match(runtimeBrowser.text(),/Tag SHA hint/);
 assert.doesNotMatch(runtimeBrowser.text(),/Digest provenance/);
}finally{runtimeBrowser.dom.window.close();}
console.log('Runtime graph matches distinguish tag hints from provenance and escape remote labels.');

const bounded=browser();
try{
 bounded.run("graphChoice('feature-one').tab='map';state.projection={kind:'bounded_browser'};render()");await tick();assert.equal(bounded.pending.length,0,'bounded route must not automatically read a full graph');assert.match(bounded.text(),/loaded on request/);
 bounded.click('[data-graph-refresh]');assert.equal(bounded.pending.length,1);bounded.run('state={...state};render()');await tick();assert.equal(bounded.pending.length,1,'poll rendering must not start another graph read');
 bounded.pending.shift().reject(new Error('Explicit graph unavailable'));await tick();bounded.run('state={...state};render()');await tick();assert.equal(bounded.pending.length,0,'failed graph reads require explicit retry');
 let attentionReads=0,rejectAttention;
 bounded.w.fetch=()=>{attentionReads++;return new Promise((_resolve,reject)=>{rejectAttention=reject;});};
 bounded.w.history.replaceState(null,'','/?product=p#operations');bounded.run('render()');await tick();assert.equal(attentionReads,0,'bounded operations view must not automatically query all attention history');
 bounded.run('loadAttention();loadAttention()');assert.equal(attentionReads,1,'attention calls must deduplicate in flight');rejectAttention(new Error('Attention offline'));await tick();bounded.run('state={...state};render()');await tick();assert.equal(attentionReads,1,'failed attention reads must not retry on every poll');bounded.run('loadAttention()');assert.equal(attentionReads,2,'explicit retry remains available');rejectAttention(new Error('Still offline'));await tick();
}finally{bounded.dom.window.close();}
console.log('Bounded views defer full graph/attention queries, deduplicate in-flight attention and require explicit retries.');
// A Feature from the list is a short record: never show its missing fields as empty.
const c=browser();
try{
 await tick();c.pending.length=0;
 const short={id:'feature-one',product_id:'p',title:'Feature one',status:'active',jira_keys:['PROJ-1','PROJ-2']};
 const show=(projection,f)=>{c.w.fixtureState={projection,products:[{id:'p',name:'Product'}],features:[f]};c.run('featureGraphs.clear();featureWhy.clear();state=fixtureState;render()');};
 show({product_id:'p'},short);
 assert.equal(c.pending.length,0,'opening a Feature does not load its graph');assert.match(c.text(),/Loading this Feature/);assert.doesNotMatch(c.text(),/No decision is recorded/);assert.doesNotMatch(c.text(),/Snapshot Testing/);
 c.click('[data-graph-tab="jira"]');assert.match(c.text(),/Loading this Feature/);assert.equal(c.w.document.querySelector('#main table'),null);
 c.click('[data-graph-tab="work"]');assert.match(c.text(),/Loading this Feature/);assert.equal(c.w.document.querySelector('[data-action="update_feature"]:not([data-jira])'),null,'an unloaded Feature cannot be edited');
 show({product_id:'p',feature_id:'feature-one'},{...short,goal:'The goal',jira_issues:[{key:'PROJ-1',title:'<img src=x onerror=alert(1)>',role:'idea',status:'Snapshot Testing',status_at:'2026-12-31T12:00:00Z'}]});
 c.click('[data-graph-tab="why"]');
 assert.match(c.text(),/The goal/);assert.doesNotMatch(c.text(),/Snapshot Testing/,'the issue table has its own tab');
 c.click('[data-graph-tab="jira"]');assert.match(c.text(),/Snapshot Testing/);assert.equal(c.w.document.querySelectorAll('#main tbody tr').length,2);assert.equal(c.w.document.querySelector('#main img'),null);
 assert.equal(c.pending.length,0);
 c.click('[data-graph-tab="slices"]');assert.equal(c.pending.length,1,'choosing a graph tab loads the graph');assert.match(c.text(),/Loading repositories/);assert.doesNotMatch(c.text(),/Snapshot Testing/);
 c.click('[data-graph-tab="deployments"]');assert.equal(c.pending.length,1,'one graph request at a time');
}finally{c.dom.window.close();}

const why=browser();
try{
 const response=data=>({ok:true,json:async()=>data});
 why.w.history.replaceState(null,'','/?product=p#main');why.run('render()');
 const short={id:'feature-one',product_id:'p',title:'Feature one',status:'active',jira_keys:['RCP-1']};
 why.w.fixtureState={projection:{product_id:'p'},products:[{id:'p',name:'Product'}],features:[short]};why.run('state=fixtureState;render()');
 why.click('.feature-list-row');why.w.history.replaceState(null,'','/?product=p#feature-one');why.run('render()');await tick();
 assert.equal(why.w.document.querySelector('[data-graph-tab="why"]').getAttribute('aria-pressed'),'true');
 assert.match(why.text(),/Loading this Feature/);assert.doesNotMatch(why.text(),/No goal is recorded|No decision is recorded/);
 assert.equal(why.pending.length,0);
 why.historyPending.length=0;
 const full={...short,goal:'Explain the choice',problem:'A problem',requirements:['One requirement'],constraints:['Small scope'],context:'Context'};
 const memories=[{id:'decision',feature_id:'feature-one',kind:'decision',title:'<img src=x onerror=alert(1)>',reason:'Reduce risk',body:'Keep the boundary',actor:'Ada',created_at:'2026-09-16T12:00:00Z',integration_id:'i',commit:sha},{id:'discovery',feature_id:'feature-one',kind:'discovery',title:'Found a limit',body:'Limited source',created_at:'2026-09-17T12:00:00Z'},{id:'handoff',feature_id:'feature-one',kind:'handoff',title:'Next shift',current:'Working',remaining:['One item'],next:['Verify'],warnings:['Take care'],created_at:'2026-09-18T12:00:00Z'}];
 const integration={id:'i',feature_id:'feature-one',title:'Integration title',pull_requests:[{repository_id:'api',id:'12',url:'https://example.test/pull/12',status:'merged'}],commits:[{repository_id:'api',sha}]};
 why.w.fixtureState={projection:{product_id:'p',feature_id:'feature-one',truncated:[]},products:[{id:'p',name:'Product'}],features:[full],integrations:[integration],memories,repositories:[{id:'api',product_id:'p',name:'org/api'},{id:'other',product_id:'p',name:'org/other'}]};
 why.run('state=fixtureState;render()');await tick();
 assert.equal(why.historyPending.length,2);assert.match(why.text(),/Loading linked changes/);assert.equal(why.pending.length,0);
 why.click('[data-graph-tab="why"]');assert.equal(why.historyPending.length,2,'selecting Why during its read must not start another pair');
 assert.deepEqual(why.historyPending.map(x=>new URL(x.path,'http://localhost').pathname),['/api/merge-requests','/api/commits']);
 assert.match(why.historyPending[1].path,/merge_request=without/);
 why.run('state={...state};render()');await tick();assert.equal(why.historyPending.length,2,'live state render must not start another read');
 const decision=why.w.document.querySelector('[data-live-key="why-memory-decision"]');
 assert.match(decision.textContent,/Reduce risk/);assert.match(decision.textContent,/Ada/);assert.match(decision.textContent,/2026/);assert.match(decision.textContent,/Integration title/);assert.match(decision.textContent,new RegExp(sha));
 assert.equal(why.w.document.querySelector('#main img'),null);assert.equal(why.w.document.querySelector('#main [onerror]'),null);
 assert.equal(why.w.document.querySelector('#worker-history'),null);
 assert.match(why.text(),/Latest handoff/);assert.match(why.text(),/Verify/);
 const [mrRead,commitRead]=why.historyPending.splice(0);
 mrRead.resolve(response({items:[{repository_id:'api',repository:'org/api',number:12,url:'https://example.test/pull/12',title:'Enriched PR',state:'merged',updated_at:'2026-09-19T12:00:00Z',link_rule:'feature_line'},{repository_id:'api',repository:'org/api',number:13,url:'javascript:alert(1)',title:'<script>bad()</script>',state:'open',link_rule:'jira_key'}],next_cursor:'next',sync:[{repository_id:'api',repository:'org/api',backfill_done:false}]}));
 commitRead.resolve(response({items:[{repository_id:'api',sha,url:'https://example.test/commit/'+sha,message:'Enriched commit',landed_at:'2026-09-20T12:00:00Z',link_rule:'manual'},{repository_id:'api',sha:'bad12345',url:'javascript:alert(1)',message:'<img src=x onerror=alert(1)>',link_rule:'manual'}],sync:[{repository_id:'api',repository:'org/api',backfill_done:true,last_error:'Provider offline'}]}));await tick();
 assert.equal(why.w.document.querySelectorAll('section.panel table tbody tr').length,4,'Integration and API changes must be deduplicated');
 assert.match(why.text(),/Enriched PR/);assert.match(why.text(),/Enriched commit/);assert.match(why.text(),/RCP-Feature line/);assert.match(why.text(),/2026/);
 assert.match(why.text(),/The repository history shows only its newest 50 merge requests and 50 commits\./);assert.match(why.text(),/Jira key/);assert.match(why.text(),/Linked by hand/);
 const changesPanel=[...why.w.document.querySelectorAll('section.panel')].find(s=>s.querySelector('h2')?.textContent==='Linked changes');
 const warning=[...changesPanel.querySelectorAll('p.muted')].find(p=>p.textContent.includes('org/api'));
 assert.ok(warning,'incomplete repository history must be explained below the table');
 assert.ok(changesPanel.querySelector('table').compareDocumentPosition(warning)&why.w.Node.DOCUMENT_POSITION_FOLLOWING);
 assert.match(warning.textContent,/merge request history has not been read to the end/);
 assert.match(warning.textContent,/commit history has an error: Provider offline/);
 assert.equal(warning.textContent.match(/org\/api/g)?.length,1,'name a repository once across both sync lists');
 assert.deepEqual([Boolean(warning),changesPanel.textContent.includes('org/other')],[true,false],'warn for reported sync state without assigning progress to a host lacking sync records');
 assert.equal(why.w.document.querySelector('#main script'),null);assert.equal(why.w.document.querySelector('#main [onerror]'),null);
 assert.equal(why.w.document.querySelectorAll('a[href^="javascript:"]').length,0);
 why.click('[data-graph-tab="why"]');why.historyPending.shift().resolve(response({items:[],sync:[]}));why.historyPending.shift().resolve(response({items:[],sync:[]}));await tick();
 why.w.fixtureState.integrations=[];why.run('state=fixtureState;render()');assert.match(why.text(),/No merge request or commit is linked to this Feature\./);
 why.click('[data-graph-tab="why"]');why.historyPending.shift().resolve(response({items:[],sync:[{repository_id:'api',repository:'org/api',backfill_done:false}]}));why.historyPending.shift().resolve(response({items:[],sync:[]}));await tick();
 assert.match(why.text(),/No linked change is known yet\./,'unread history is not proof that nothing is linked');assert.doesNotMatch(why.text(),/No merge request or commit is linked to this Feature/);
 why.w.fixtureState.integrations=[integration];why.run('state=fixtureState;render()');
 const whySection=title=>[...why.w.document.querySelectorAll('section.panel')].find(s=>s.querySelector('h2')?.textContent===title);
 why.w.fixtureState.memories=[...memories,{id:'withdrawn',feature_id:'feature-one',kind:'question',title:'Withdrawn question',status:'withdrawn'},{id:'open-question',feature_id:'feature-one',kind:'question',title:'Open question',status:'open'},{id:'open-blocker',feature_id:'feature-one',kind:'blocker',title:'Open blocker',status:'open'}];why.run('state=fixtureState;render()');
 assert.deepEqual([...whySection('Open questions and blockers').querySelectorAll('article h3')].map(h=>h.textContent),['Open blocker','Open question'],'only open memories appear in newest-first order');
 why.w.fixtureState.memories=memories;why.w.fixtureState.projection.truncated=['memories:question'];why.run('state=fixtureState;render()');
 assert.match(whySection('Open questions and blockers').textContent,/Older questions or blockers may be open; only the newest are loaded\./);
 why.w.fixtureState.projection.truncated=['memories:blocker'];why.run('state=fixtureState;render()');
 assert.match(whySection('Open questions and blockers').textContent,/Older questions or blockers may be open; only the newest are loaded\./);
 why.w.fixtureState.memories=memories.filter(m=>m.kind!=='handoff');why.w.fixtureState.projection.truncated=['memories:handoff'];why.run('state=fixtureState;render()');
 assert.match(whySection('Latest handoff').textContent,/A handoff exists but was too large to load here\./);
 why.w.fixtureState.memories=memories;why.w.fixtureState.projection.truncated=[];why.run('state=fixtureState;render()');
 why.click('[data-graph-tab="jira"]');why.w.fixtureState.features=[{...full,jira_keys:[]}];why.run('state=fixtureState;render()');assert.equal(why.w.document.querySelector('[data-graph-tab="why"]').getAttribute('aria-pressed'),'true');
 why.w.fixtureState={...why.w.fixtureState,projection:{...why.w.fixtureState.projection,truncated:['memories:decision']},memories:memories.filter(m=>m.kind!=='decision')};why.run('state=fixtureState;render()');assert.match(why.text(),/Decisions exist but were too large to load here/);assert.doesNotMatch(why.text(),/No decision is recorded/);
 why.w.fixtureState.projection.truncated=[];why.run('state=fixtureState;render()');assert.match(why.text(),/No decision is recorded for this Feature/);
 why.w.fixtureState.memories=memories;why.w.fixtureState.projection.truncated=['memories:decision'];why.run('state=fixtureState;render()');assert.match(why.text(),/Only the newest decisions are shown/);
 why.w.fixtureState={...why.w.fixtureState,features:[{...full,constraints:[],context:''}],memories:[],projection:{...why.w.fixtureState.projection,truncated:['memories:discovery']}};why.run('state=fixtureState;render()');assert.match(why.text(),/Discoveries exist but were too large to load here/);assert.doesNotMatch(why.text(),/No constraint or discovery is recorded/);
 why.w.fixtureState={...why.w.fixtureState,features:[full],memories,projection:{...why.w.fixtureState.projection,truncated:['memories:decision']}};why.run('state=fixtureState;render()');
 why.click('[data-graph-tab="why"]');assert.equal(why.historyPending.length,2);
 why.historyPending.shift().resolve(response({items:[]}));why.historyPending.shift().reject(new Error('Commit read failed'));await tick();
 assert.match(why.text(),/Commit read failed/);assert.ok(why.w.document.querySelector('[data-why-retry]'));assert.match(why.text(),/org\/api/);assert.doesNotMatch(why.text(),/No merge request or commit is linked/);
 why.click('[data-why-retry]');assert.equal(why.historyPending.length,2);
 const stale=why.historyPending.splice(0);
 why.w.fixtureState={projection:{product_id:'p',feature_id:'feature-two',truncated:[]},products:[{id:'p',name:'Product'}],features:[{id:'feature-two',product_id:'p',title:'Feature two',status:'active'}]};
 why.w.history.replaceState(null,'','/?product=p#feature-two');why.run('state=fixtureState;render()');await tick();
 stale[0].resolve(response({items:[{url:'https://example.test/stale',title:'Stale private title'}]}));stale[1].resolve(response({items:[]}));await tick();
 assert.match(why.text(),/Feature two/);assert.doesNotMatch(why.text(),/Stale private title/);
 assert.equal(why.pending.length,0,'Why must not read the graph');
}finally{why.dom.window.close();}
console.log('Feature Why: loading, decisions, truncation, scoped history, retries, races, live renders and escaping passed.');
