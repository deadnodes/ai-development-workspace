import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {JSDOM} from 'jsdom';

const html=fs.readFileSync(new URL('./static/index.html',import.meta.url),'utf8');
const tick=()=>new Promise(resolve=>setTimeout(resolve,0));
const settle=async()=>{for(let i=0;i<5;i++)await tick();};
const state={products:[{id:'p',name:'Product'}],features:[{id:'f',product_id:'p',title:'Feature',status:'active'}],integrations:[],repositories:[{id:'r',product_id:'p',name:'repo',role:'APPLICATION'}],environments:[{id:'e',product_id:'p',name:'Dev',cluster:'cluster',namespace:'namespace'}],applications:[],memories:[],projection:{kind:'bounded_browser',product_id:'p',feature_id:'f'}};
const graph={repositories:[{repository:{id:'r',name:'repo',role:'APPLICATION'},integrations:[],branches:[{name:'feature/f'}],commits:[],pull_requests:[{id:'1',url:'https://example.test/mr/1',title:'Git change',status:'MERGED',source_branch:'feature/f',target_branch:'main'}]}],integrations:[],revisions:[],compositions:[],builds:[],artifacts:[],deployments:[],reported_snapshots:[]};
const buildCommands=['configure_component','configure_publication','record_package_artifact','configure_artifact_retention','queue_worker_job','cancel_worker_job','reconcile_worker_job','queue_worker_publication','reconcile_worker_publication','refresh_registry_inventory','pin_artifact','release_artifact_pin'];
const deliveryCommands=['configure_environment','deploy_integration','deploy_existing_artifact','plan_composition','select_composition','assemble_environment','update_environment_feature','reconcile_composition','claim_composition_conflict','record_conflict_resolution','verify_conflict_resolution','record_runtime_observation','reserve_candidate_dev','capture_candidate_dev_baseline','deploy_candidate_dev','verify_candidate_dev_runtime','release_candidate_dev','request_candidate_dev_restoration','confirm_candidate_dev_restoration','verify_candidate_dev_restoration','release_candidate_dev_after_restoration','prepare_release_candidate','promote_release_candidate','create_test_scenario','revise_test_scenario','record_scenario_run','plan_release','record_release','create_hotfix','refresh_environment_runtime','cancel_native_delivery'];
const row=(id,on)=>({id,title:id==='builds'?'Builds':'Delivery',installation_on:on,product_on:on,commands:id==='builds'?buildCommands:deliveryCommands,needs:id==='delivery'?['Builds']:[],stopped_by:'',connection_kinds:[]});
const rows=(builds,delivery)=>[row('builds',builds),{...row('delivery',delivery),stopped_by:builds?'':'Builds'}];
const response=(data,status=200)=>({ok:status<400,status,json:async()=>data});

async function browser(catalogue,{pluginReply=null}={}){
 const dom=new JSDOM(html,{url:'http://localhost/?product=p',runScripts:'outside-only'}),w=dom.window,calls=[];
 w.HTMLDialogElement.prototype.showModal=function(){this.open=true;};
 w.HTMLDialogElement.prototype.close=function(){this.open=false;};
 let current=catalogue,attentionReply=null;
 w.fetch=path=>{path=String(path);calls.push(path);
  if(path==='/auth/me')return Promise.resolve(response({},404));
  if(path.startsWith('/api/ui-state?'))return Promise.resolve(response(state));
  if(path==='/api/statuses')return Promise.resolve(response({}));
  if(path.startsWith('/api/plugins'))return pluginReply?pluginReply(path):Promise.resolve(current?response(current):response({error:'catalogue unavailable'},500));
  if(path.startsWith('/api/pipelines?'))return Promise.resolve(response({items:[],profiles:[],environments:[]}));
  if(path.startsWith('/api/attention?'))return attentionReply?attentionReply(path):Promise.resolve(response([]));
  return Promise.resolve(response({}));
 };
 const run=code=>vm.runInContext(code,dom.getInternalVMContext());
 for(const name of ['app','settings','owner-work','external','flow','library','workspace','retention','branches','graph','runtime','worker-history','pipelines','live'])run(fs.readFileSync(new URL(`./static/${name}.js`,import.meta.url),'utf8'));
 await settle();
 w.graphFixture=graph;
 run("featureGraphs.set('f',{data:window.graphFixture,state});");
 const route=async(hash,tab)=>{w.history.replaceState(null,'','/?product=p'+hash);if(tab)run(`configurationTab=${JSON.stringify(tab)}`);run('render()');await settle();return [w.document.querySelector('#main').innerHTML,w.document.querySelector('aside nav').innerHTML];};
 return {dom,w,run,calls,route,setRows(value){current=value;},setAttentionReply(value){attentionReply=value;}};
}

const on=await browser(rows(true,true)),failed=await browser(null);
try{
 const pages=[[''],['#f'],...['topology','components','compositions','providers','releases','workspace'].map(tab=>['#configuration',tab]),['#delivery'],['#operations'],['#pipelines']];
 for(const [hash,tab] of pages)assert.deepEqual(await on.route(hash,tab),await failed.route(hash,tab),`both on differs from catalogue fallback at ${hash}/${tab||''}`);
 for(const x of [on,failed])x.run("graphChoice('f').tab='map'");
 assert.deepEqual(await on.route('#f'),await failed.route('#f'),'both on differs from catalogue fallback on the graph');
}finally{on.dom.window.close();failed.dom.window.close();}

const off=await browser(rows(false,false));
try{
 const pages=[[''],['#f'],...['topology','components','providers','workspace'].map(tab=>['#configuration',tab]),['#delivery'],['#operations'],['#pipelines']];
 for(const [hash,tab] of pages){const [main,nav]=await off.route(hash,tab);assert.ok(!main.includes('${'),`unfinished template at ${hash}/${tab||''}`);assert.doesNotMatch((main+nav).replace('Builds is off. Switch it on in Settings.',''),/build|deploy|composition|flux|gitops|artifact|runtime|promotion/i);}
 off.run("window.oldTab=graphChoice('f').tab;graphChoice('f').tab='work';state.integrations=[{id:'i',product_id:'p',feature_id:'f',title:'Integration',status:'working',position:0,branches:{r:'feature/f'}}]");
 {const [main]=await off.route('#f');assert.match(main,/Integration/);assert.ok(!main.includes('${'));assert.doesNotMatch(main,/build|deploy|composition|flux|gitops|artifact|runtime|promotion/i);}
 assert.equal(off.run('window.oldTab'),'work','a Feature opens on its work and history');
 off.run("graphChoice('f').tab='map';state.integrations=[]");
 {const [main]=await off.route('#f');assert.match(main,/feature\/f|Git change/);assert.doesNotMatch(main,/build|deploy|composition|flux|gitops|artifact|runtime|promotion/i);}
 await off.route('#operations');assert.match(off.w.document.querySelector('#main').textContent,/Managed integration branches/);
 await off.route('#f');assert.match(off.w.document.querySelector('#main').textContent,/feature\/f|Git change/);assert.match(off.w.document.querySelector('#main').textContent,/pull requests/);
 const openActions=off.run('Object.keys(forms).filter(commandOn)');
 for(const action of openActions){
  off.run(`openForm(${JSON.stringify(action)})`);
  assert.equal(off.w.document.querySelector('#dialog').open,true,`${action} opens`);
  // Inspect the whole dialog, including its help, fields, hints, options and save label.
  assert.doesNotMatch(off.w.document.querySelector('#dialog').textContent,/build|deploy|composition|flux|gitops|artifact|runtime|promotion/i,`${action} mentions an off plugin`);
  off.run('closeDialog()');
 }
 await off.run("showProviderQuery('/api/provider-context','Provider context')");
 assert.doesNotMatch(off.w.document.querySelector('#dialog').textContent,/build|deploy|composition|flux|gitops|artifact|runtime|promotion/i,'provider query help');
 off.run('closeDialog()');
 off.run("state.github_connections=[{id:'c',name:'Connection',product_id:'p'}]");
 await off.route('#configuration','providers');
 off.w.document.querySelector('[data-discover-repositories]').click();await settle();
 assert.doesNotMatch(off.w.document.querySelector('#dialog').textContent,/build|deploy|composition|flux|gitops|artifact|runtime|promotion/i,'repository discovery help');
 off.run('closeDialog()');
 assert.equal(off.calls.filter(path=>/^\/api\/(builds|deployments|worker-history|runtime-reports|signatures)/.test(path)||/\/api\/environments\/[^/]+\/state/.test(path)||/\/api\/products\/[^/]+\/retention/.test(path)).length,0);
 assert.equal(off.w.document.querySelector('.nav-pipelines').hidden,true);
 assert.equal(off.w.document.querySelector('.nav-delivery').hidden,true);
 off.setRows(null);await off.run('refreshPlugins()');
 assert.equal(off.run("pluginCatalogProduct"),'p','failed read keeps the Product catalogue');
 assert.equal(off.w.document.querySelector('.nav-delivery').hidden,true,'failed read keeps the last effective switches');
 await off.route('#settings');assert.match(off.w.document.querySelector('[data-plugin-row="delivery"]').textContent,/Needs Builds\./);assert.match(off.w.document.querySelector('[data-plugin-row="delivery"]').textContent,/Stopped: Builds is off\./);
 off.setRows(rows(true,false));await off.run('refreshPlugins()');
 assert.equal(off.w.document.querySelector('.nav-pipelines').hidden,false,'switch takes effect without reload');
 assert.equal(off.w.document.querySelector('.nav-delivery').hidden,true);
 await off.route('#pipelines');assert.match(off.w.document.querySelector('#main').textContent,/Pipelines/);
 await off.route('#f');assert.ok(off.w.document.querySelector('#worker-history'));
 await off.route('#configuration','topology');assert.equal(off.w.document.querySelector('[data-config-tab="compositions"]'),null);
 await off.route('#configuration','providers');assert.match(off.w.document.querySelector('#main').textContent,/Built images/);assert.match(off.w.document.querySelector('#main').textContent,/Artifact retention/);
 await off.route('#f');off.run("graphChoice('f').tab='work';render()");
 const decision={id:'old',product_id:'p',feature_id:'f',kind:'decision',title:'Old',reason:'Why',rejected:[{option:'Other',reason:'Too slow'}],forced_by:'Constraint',decided_by:'Owner',paths:['src/a.go'],merge_request:'https://example.test/mr/1',replaced_by:'new'};
 off.w.decisionFixture=decision;
 off.run("state.memories=[window.decisionFixture,{id:'new',product_id:'p',feature_id:'f',kind:'decision',title:'Current'}];render()");
 let main=off.w.document.querySelector('#main');assert.match(main.textContent,/Other: Too slow/);assert.match(main.textContent,/Forced by/);assert.match(main.textContent,/Decided by/);assert.match(main.textContent,/src\/a.go/);assert.match(main.textContent,/StatusReplaced by Current/);assert.ok(main.querySelector('a[href="https://example.test/mr/1"]'));
 off.run("state.memories=[{...window.decisionFixture,rejected:[],forced_by:'',decided_by:'',paths:[],merge_request:'',replaced_by:''}];render()");
 main=off.w.document.querySelector('#main');assert.doesNotMatch(main.textContent,/Rejected|Forced by|Decided by|Replaced by/);
 const attack='<img src=x onerror=alert(1)>';
 off.w.attack=attack;
 off.run("state.memories=[{...window.decisionFixture,title:window.attack,reason:window.attack,rejected:[{option:window.attack,reason:window.attack}],forced_by:window.attack,decided_by:window.attack,paths:[window.attack],merge_request:window.attack,replaced_by:'missing'}];render()");
 main=off.w.document.querySelector('#main');assert.equal(main.querySelector('img,[onerror]'),null);assert.match(main.textContent,/<img src=x onerror=alert\(1\)>/);assert.equal(main.querySelector('a[href^="javascript:"]'),null);
}finally{off.dom.window.close();}

let answerPlugins;
const pendingPlugins=new Promise(resolve=>{answerPlugins=resolve;});
const delayed=await browser(rows(true,true),{pluginReply:()=>pendingPlugins});
try{
 await new Promise(resolve=>setTimeout(resolve,760));
 assert.match(delayed.w.document.querySelector('#main').textContent,/Product|Feature/,'first paint does not wait indefinitely for plugins');
 assert.equal(delayed.w.document.querySelector('.nav-delivery').hidden,false,'unknown plugins count as on');
 answerPlugins(response(rows(false,false)));await settle();
 assert.equal(delayed.w.document.querySelector('.nav-delivery').hidden,true,'late plugin answer repaints');
}finally{delayed.dom.window.close();}

const attention=await browser(rows(true,true));
try{
 await attention.route('#operations');
 let answerAttention;
 const pendingAttention=new Promise(resolve=>{answerAttention=resolve;});
 attention.setAttentionReply(()=>pendingAttention);
 attention.run("attentionResults.set('p',[{id:'cached',reason:'Cached delivery item'}]);render()");
 attention.run('loadAttention()');await settle();
 attention.setRows(rows(false,false));await attention.run('refreshPlugins()');
 assert.equal(attention.run("attentionResults.has('p')"),false,'switch drops the cached list');
 answerAttention(response([{id:'late',reason:'Late delivery item'}]));await settle();
 assert.equal(attention.run("attentionResults.has('p')"),false,'pre-switch answer is ignored');
 assert.doesNotMatch(attention.w.document.querySelector('#attention-summary').textContent,/delivery item/i);
}finally{attention.dom.window.close();}
console.log('Plugin page switches and decision cards: OK');
