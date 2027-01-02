import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {JSDOM} from 'jsdom';

const html=fs.readFileSync(new URL('./static/index.html',import.meta.url),'utf8');
const module=await import('./static/plugins/jenkins.js');
const jiraModule=await import('./static/plugins/jira.js');
const tick=()=>new Promise(resolve=>setTimeout(resolve,0));
const response=(body,status=200)=>({ok:status<400,status,json:async()=>body});
const product={id:'p',name:'Product <one>'};
const plugin=(admin=true,on=false,productOn=on)=>({id:'jenkins',title:'Jenkins <img src=x onerror=alert(1)>',about:'Builds <script>bad()</script>',page:'plugins/jenkins.js',installation_on:on,product_on:productOn,can_set_installation:admin,can_set_product:admin,connection_kinds:[{title:'Jenkins',action:'create_jenkins_connection',fields:[{name:'name',label:'Name',required:true},{name:'base_url',label:'Base URL',required:true,hint:'HTTPS <only>'}]}],jobs:admin?[{name:'jenkins_poll',last_error:'Bad <token>'}]:[],existing_connections:admin?[{name:'Saved <connection>',url:'https://example.test/?x=<bad>',last_error:'Failed <test>'}]:[]});
const jiraPlugin=(on=true)=>({id:'jira',title:'Jira',about:'Reads issues.',page:'plugins/jira.js',installation_on:on,product_on:on,can_set_installation:true,can_set_product:true,connection_kinds:[{title:'Jira',action:'create_jira_connection',fields:[{name:'name',label:'Name',required:true},{name:'base_url',label:'Base URL',required:true},{name:'kind',label:'Kind',required:true},{name:'email_ref',label:'Email reference'},{name:'token_ref',label:'Token reference',required:true},{name:'ca_ref',label:'CA reference'}]}],jobs:[],existing_connections:[]});
const gitRow=(id,on=true)=>({id,title:id,about:'Git host',installation_on:on,product_on:on,can_set_installation:true,can_set_product:true,jobs:[],existing_connections:[{name:`Saved <${id}>`,url:'https://example.test'}],connection_kinds:[{title:id,action:`create_${id}_connection`,fields:id==='github'?[{name:'name',label:'Name',required:true},{name:'app_id',label:'App ID',type:'number',required:true},{name:'installation_id',label:'Installation ID',type:'number',required:true}]:[{name:'name',label:'Name',required:true},{name:'base_url',label:'Base URL',required:true},{name:'token_ref',label:'Token reference',required:true},{name:'ca_ref',label:'CA reference'}]}]});
function browser(mode='none',admin=true,url='http://localhost/?product=p#settings'){
 const dom=new JSDOM(html,{url,runScripts:'outside-only'}),w=dom.window;
 const calls=[],imports=[];let rows=[plugin(admin)],reply=null,delayed=null,commandDelay=null,pipelinePage={items:[],jenkins_builds:[],jenkins_jobs:[]},uiState={products:[product,{id:'q',name:'Second'}],features:[]};
 if(mode==='token')w.sessionStorage.setItem('rc-token','test-token');
 w.fetch=(path,options={})=>{
  calls.push({path:String(path),options});
  if(path==='/auth/me')return Promise.resolve(mode==='none'||mode==='token'?response({},404):response({auth_mode:mode,principal:{id:admin?'admin':'member',role:admin?'admin':'member',products:['p'],permissions:['read']},csrf_token:'csrf'}));
  if(String(path).startsWith('/api/ui-state?'))return Promise.resolve(response(uiState));
  if(path==='/api/statuses')return Promise.resolve(response({}));
  if(String(path).startsWith('/api/plugins'))return delayed?.(path)||Promise.resolve(response(rows));
  if(path==='/api/commands')return commandDelay?.(options)||Promise.resolve(reply?response({error:'Switch refused by server'},403):response({}));
  if(String(path).startsWith('/api/pipelines?'))return Promise.resolve(response(pipelinePage));
  return Promise.resolve(response({}));
 };
 w.testImport=path=>{imports.push(path);return Promise.resolve(path==='plugins/jira.js'?jiraModule:module);};
 const run=s=>vm.runInContext(s,dom.getInternalVMContext());
 for(const name of ['app','settings','pipelines','graph'])run(fs.readFileSync(new URL(`./static/${name}.js`,import.meta.url),'utf8'));
 run('importPluginPage=path=>globalThis.testImport(path)');
 return {dom,w,run,calls,imports,setRows(value){rows=value;},setState(value){uiState=value;},setPage(value){pipelinePage=value;},refuse(value){reply=value;},delay(value){delayed=value;},delayCommand(value){commandDelay=value;}};
}
async function settle(){for(let i=0;i<5;i++)await tick();}
for(const mode of ['none','token','builtin','oidc'])for(const admin of [true,false]){
 const b=browser(mode,admin);try{
  await settle();
  assert.equal(b.w.document.querySelector('.nav-settings').textContent,'Settings');
  assert.equal(b.w.document.querySelector('#breadcrumb').textContent,'Settings');
  assert.match(b.w.document.querySelector('#main').textContent,/Jenkins <img/);
  assert.equal(b.w.document.querySelector('#main img'),null);assert.equal(b.w.document.querySelector('#main script'),null);
  assert.equal(b.w.document.querySelector('#main [onerror]'),null);
  assert.equal(b.w.document.querySelectorAll('[data-plugin-switch]').length,2);
  assert.equal(b.w.document.querySelector('[data-plugin-switch=installation]').disabled,!admin);
  assert.equal(b.w.document.querySelector('[data-plugin-switch=product]').disabled,true);
  if(admin){assert.match(b.w.document.querySelector('#main').textContent,/Bad <token>/);assert.match(b.w.document.querySelector('#main').textContent,/Saved <connection>/);assert.match(b.w.document.querySelector('#main').textContent,/https:\/\/example.test\/\?x=<bad>/);assert.match(b.w.document.querySelector('#main').textContent,/Failed <test>/);}
  assert.equal(b.imports.length,0,'an off plugin module is never requested');
  assert.equal(b.w.document.querySelector('#identity').textContent,mode==='none'||mode==='token'?'Access token':admin?'admin':'member');
  if(!admin)assert.match(b.w.document.querySelector('#main').textContent,/Only an instance administrator/);
 }finally{b.dom.window.close();}
}
const git=browser();try{
 await settle();git.setRows([gitRow('github'),gitRow('gitlab')]);await git.run('refreshPlugins()');
 for(const id of ['github','gitlab']){const row=git.w.document.querySelector(`[data-plugin-row=${id}]`);assert.match(row.textContent,new RegExp(`Saved <${id}>`));assert.equal(row.querySelector('img'),null);}
 let form=git.w.document.querySelector('[data-plugin-connection=github]');
 for(const name of ['app_id','installation_id']){const input=form.querySelector(`[name=${name}]`);assert.equal(input.type,'number');assert.equal(input.min,'1');assert.equal(input.step,'1');}
 form.querySelector('[name=name]').value='GitHub';form.querySelector('[name=app_id]').value='123';form.querySelector('[name=installation_id]').value='456';form.dispatchEvent(new git.w.Event('submit',{bubbles:true,cancelable:true}));await settle();
 assert.deepEqual(JSON.parse(git.calls.filter(c=>c.path==='/api/commands').at(-1).options.body),{action:'create_github_connection',product_id:'p',data:{name:'GitHub',app_id:123,installation_id:456}});
 const optional=gitRow('github');optional.connection_kinds[0].fields.at(-1).required=false;git.setRows([optional,gitRow('gitlab')]);await git.run('refreshPlugins()');
 form=git.w.document.querySelector('[data-plugin-connection=github]');form.querySelector('[name=name]').value='GitHub';form.querySelector('[name=app_id]').value='123';form.dispatchEvent(new git.w.Event('submit',{bubbles:true,cancelable:true}));await settle();
 assert.deepEqual(JSON.parse(git.calls.filter(c=>c.path==='/api/commands').at(-1).options.body).data,{name:'GitHub',app_id:123});
 form=git.w.document.querySelector('[data-plugin-connection=gitlab]');form.querySelector('[name=name]').value='GitLab';form.querySelector('[name=base_url]').value='https://gitlab.example';form.querySelector('[name=token_ref]').value='file:/token';form.dispatchEvent(new git.w.Event('submit',{bubbles:true,cancelable:true}));await settle();
 assert.deepEqual(JSON.parse(git.calls.filter(c=>c.path==='/api/commands').at(-1).options.body),{action:'create_gitlab_connection',product_id:'p',data:{name:'GitLab',base_url:'https://gitlab.example',token_ref:'file:/token',ca_ref:''}});
 git.setRows([gitRow('github',false),gitRow('gitlab')]);await git.run('refreshPlugins()');assert.equal(git.w.document.querySelector('[data-plugin-connection=github]'),null);
}finally{git.dom.window.close();}
const b=browser();try{
 await settle();
 b.setRows([plugin(true,true,true)]);
 const on=b.w.document.querySelector('[data-plugin-switch=installation]');on.checked=true;on.dispatchEvent(new b.w.Event('change',{bubbles:true}));assert.equal(on.disabled,true);await settle();
 assert.ok(b.calls.some(c=>c.path==='/api/commands'&&JSON.parse(c.options.body).action==='set_plugin'));
 assert.deepEqual(b.imports,['plugins/jenkins.js']);
 b.setRows([plugin(true,true,false)]);
 const productSwitch=b.w.document.querySelector('[data-plugin-switch=product]');productSwitch.checked=false;productSwitch.dispatchEvent(new b.w.Event('change',{bubbles:true}));await settle();
 assert.equal(JSON.parse(b.calls.filter(c=>c.path==='/api/commands').at(-1).options.body).action,'set_product_plugin');
 assert.equal(b.w.document.querySelector('[data-plugin-connection]'),null);
 b.setRows([plugin(true,true,true)]);
 const restore=b.w.document.querySelector('[data-plugin-switch=product]');restore.checked=true;restore.dispatchEvent(new b.w.Event('change',{bubbles:true}));await settle();
 assert.ok(b.w.document.querySelector('[data-plugin-connection]'));
 const form=b.w.document.querySelector('[data-plugin-connection]');
 assert.equal(form.querySelector('[type=submit]').textContent,'Add connection for Product <one>');
 assert.match(form.textContent,/Other Products get access in Product configuration, Providers\./);
 assert.equal(form.querySelector('label[for]').textContent,'Name');assert.match(form.textContent,/HTTPS <only>/);
 form.querySelector('[name=name]').value='New connection';form.querySelector('[name=base_url]').value='https://example.test';form.dispatchEvent(new b.w.Event('submit',{bubbles:true,cancelable:true}));await settle();
 const command=b.calls.filter(c=>c.path==='/api/commands').at(-1);assert.deepEqual(JSON.parse(command.options.body),{action:'create_jenkins_connection',product_id:'p',data:{name:'New connection',base_url:'https://example.test'}});
 b.w.history.replaceState(null,'','/?product=p#pipelines');b.run('render()');await settle();
 assert.ok(b.w.document.querySelector('#pipeline-source'));
 b.setRows([plugin(true,false,false)]);b.w.history.replaceState(null,'','/?product=p#settings');b.run('render()');await b.run('refreshPlugins()');
 assert.equal(b.w.document.querySelector('[data-plugin-switch=installation]').checked,false);
 b.w.history.replaceState(null,'','/?product=p#pipelines');b.run('render()');await settle();assert.equal(b.w.document.querySelector('#pipeline-source'),null);
 b.refuse(true);b.w.history.replaceState(null,'','/?product=p#settings');b.run('render()');await settle();
 const refused=b.w.document.querySelector('[data-plugin-switch=installation]');refused.checked=true;refused.dispatchEvent(new b.w.Event('change',{bubbles:true}));await settle();
 assert.equal(b.w.document.querySelector('[data-plugin-switch=installation]').checked,false);assert.match(b.w.document.querySelector('#notice').textContent,/Switch refused by server/);
}finally{b.dom.window.close();}
const late=browser('none',true,'http://localhost/?product=p&pipeline_source=jenkins#pipelines');try{
 let release;late.w.testImport=path=>{late.imports.push(path);return new Promise(resolve=>{release=()=>resolve(module);});};
 late.setRows([plugin(true,true,true)]);await settle();
 assert.equal(late.w.document.querySelector('#pipeline-source'),null);
 late.setPage({jenkins_jobs:[{job_path:'Job <img src=x onerror=alert(1)>',last_error:'Error <tag>'}],jenkins_builds:[{job_path:'Job',url:'javascript:alert(1)',number:1,status:'failed',sha:'abc',image:'Image <bad>'}]});
 assert.ok(release);release();await settle();
 assert.equal(late.w.document.querySelector('#pipeline-source').value,'jenkins');
 assert.ok(late.calls.some(c=>c.path.includes('/api/pipelines?')&&c.path.includes('source=jenkins')));
 assert.equal(late.w.document.querySelector('#main img'),null);
 assert.equal(late.w.document.querySelector('.pipeline-data-table a'),null);
 assert.match(late.w.document.querySelector('#main').textContent,/Job <img/);
}finally{late.dom.window.close();}
const switchedOff=browser('none',true,'http://localhost/?product=p&pipeline_source=jenkins&pipeline_status=skipped#pipelines');try{
 await settle();
 const fetch=switchedOff.w.fetch;
 let failJenkins=true,jenkinsFailures=0,pluginReadsAtFailure=0,rcpReadsAtFailure=0;
 switchedOff.w.fetch=(path,options)=>{
  if(failJenkins&&String(path).startsWith('/api/pipelines?')&&new URL(String(path),'http://localhost').searchParams.get('source')==='jenkins'){
   jenkinsFailures++;
   pluginReadsAtFailure=switchedOff.calls.filter(c=>c.path.startsWith('/api/plugins')).length;
   rcpReadsAtFailure=switchedOff.calls.filter(c=>c.path.startsWith('/api/pipelines?')&&new URL(c.path,'http://localhost').searchParams.get('source')==='rcp').length;
   switchedOff.setRows([plugin(true,false,false)]);
   return Promise.resolve(response({error:'Jenkins was switched off'},503));
  }
  return fetch(path,options);
 };
 switchedOff.setRows([plugin(true,true,true)]);await switchedOff.run('refreshPlugins()');await settle();
 assert.equal(switchedOff.w.document.querySelector('#pipeline-source'),null);
 assert.equal(switchedOff.w.location.search,'?product=p&pipeline_source=jenkins&pipeline_status=skipped');
 const fallback=switchedOff.calls.filter(c=>c.path.startsWith('/api/pipelines?')&&new URL(c.path,'http://localhost').searchParams.get('source')==='rcp').at(-1);
 assert.ok(fallback,'the page reloads the RCP source after the plugin disappears');
 assert.ok(switchedOff.calls.filter(c=>c.path.startsWith('/api/pipelines?')&&new URL(c.path,'http://localhost').searchParams.get('source')==='rcp').length>rcpReadsAtFailure,'fallback requests RCP after Jenkins fails');
 assert.equal(new URL(fallback.path,'http://localhost').searchParams.has('status'),false);
 assert.equal(jenkinsFailures,1);
 assert.equal(switchedOff.calls.filter(c=>c.path.startsWith('/api/plugins')).length,pluginReadsAtFailure+1,'one catalog reread follows the failed Jenkins request');
 failJenkins=false;switchedOff.setRows([plugin(true,true,true)]);await switchedOff.run('refreshPlugins()');await settle();
 const restored=switchedOff.calls.filter(c=>c.path.startsWith('/api/pipelines?')&&new URL(c.path,'http://localhost').searchParams.get('source')==='jenkins').at(-1);
 assert.equal(new URL(restored.path,'http://localhost').searchParams.get('status'),'skipped');
}finally{switchedOff.dom.window.close();}
const stillOn=browser('none',true,'http://localhost/?product=p&pipeline_source=jenkins&pipeline_status=superseded#pipelines');try{
 await settle();
 const fetch=stillOn.w.fetch;
 stillOn.w.fetch=(path,options)=>{
  if(String(path).startsWith('/api/pipelines?')&&new URL(String(path),'http://localhost').searchParams.get('source')==='jenkins'){
   stillOn.calls.push({path:String(path),options});return Promise.resolve(response({error:'Temporary Jenkins error'},503));
  }
  return fetch(path,options);
 };
 stillOn.setRows([plugin(true,true,true)]);await stillOn.run('refreshPlugins()');await settle();
 assert.match(stillOn.w.document.querySelector('#main').textContent,/Temporary Jenkins error/);
 assert.equal(stillOn.calls.filter(c=>c.path.startsWith('/api/pipelines?')&&new URL(c.path,'http://localhost').searchParams.get('source')==='jenkins').length,1,'a persistent source failure does not loop');
 assert.equal(new URL(stillOn.calls.find(c=>c.path.includes('source=jenkins')).path,'http://localhost').searchParams.has('status'),false);
 assert.equal(new URL(stillOn.w.location.href).searchParams.get('pipeline_status'),'superseded');
}finally{stillOn.dom.window.close();}
const empty=browser();try{
 await settle();empty.w.history.replaceState(null,'','/#settings');empty.run("productID='';state={products:[],features:[]};render()");await settle();
 assert.equal(empty.w.document.querySelector('#breadcrumb').textContent,'Settings');
 assert.equal(empty.w.document.querySelectorAll('[data-plugin-switch]').length,1);
 assert.ok(empty.calls.some(c=>c.path==='/api/plugins'));
 empty.setRows([plugin(true,true,true)]);await empty.run('refreshPlugins()');
 const form=empty.w.document.querySelector('[data-plugin-connection]');
 assert.equal(form.querySelector('[type=submit]').textContent,'Add connection');
 form.querySelector('[name=name]').value='Unassigned';form.querySelector('[name=base_url]').value='https://example.test';
 form.dispatchEvent(new empty.w.Event('submit',{bubbles:true,cancelable:true}));await settle();
 assert.deepEqual(JSON.parse(empty.calls.filter(c=>c.path==='/api/commands').at(-1).options.body),{action:'create_jenkins_connection',data:{name:'Unassigned',base_url:'https://example.test'}});
}finally{empty.dom.window.close();}
const stale=browser();try{
 await settle();let resolveOld;
 stale.delay(path=>path.includes('product_id=p')?new Promise(resolve=>{resolveOld=resolve;}):Promise.resolve(response([plugin(true,false,false)])));
 const pending=stale.run('refreshPlugins()');await tick();
 stale.w.document.querySelector('#product').value='q';stale.w.document.querySelector('#product').dispatchEvent(new stale.w.Event('change'));await settle();
 resolveOld(response([plugin(true,false,false)]));await pending;await settle();
 assert.equal(stale.run('pluginCatalogProduct'),'q');assert.equal(stale.w.document.querySelector('#product').value,'q');
 assert.equal(stale.imports.length,0);
}finally{stale.dom.window.close();}
const staleSave=browser();try{
 await settle();let finish;
 staleSave.delayCommand(()=>new Promise(resolve=>{finish=resolve;}));
 const control=staleSave.w.document.querySelector('[data-plugin-switch=installation]');control.checked=true;control.dispatchEvent(new staleSave.w.Event('change',{bubbles:true}));
 staleSave.w.document.querySelector('#product').value='q';staleSave.w.document.querySelector('#product').dispatchEvent(new staleSave.w.Event('change'));await settle();
 finish(response({error:'Old Product refusal'},403));await settle();
 assert.doesNotMatch(staleSave.w.document.querySelector('#notice').textContent,/Old Product refusal/);
 assert.equal(staleSave.w.document.querySelector('#product').value,'q');
}finally{staleSave.dom.window.close();}
const reentry=browser();try{
 await settle();let finish;
 reentry.delayCommand(()=>new Promise(resolve=>{finish=resolve;}));
 const control=reentry.w.document.querySelector('[data-plugin-switch=installation]');control.checked=true;control.dispatchEvent(new reentry.w.Event('change',{bubbles:true}));
 reentry.w.history.replaceState(null,'','/?product=p#delivery');reentry.run('render()');
 reentry.w.history.replaceState(null,'','/?product=p#settings');reentry.run('render()');await settle();
 assert.equal(reentry.w.document.querySelector('[data-plugin-switch=installation]').disabled,true);
 finish(response({}));await settle();
 assert.equal(reentry.w.document.querySelector('[data-plugin-switch=installation]').disabled,false);
}finally{reentry.dom.window.close();}
const left=browser();try{
 await settle();let complete;left.delay(()=>new Promise(resolve=>{complete=resolve;}));
 const pending=left.run('refreshPlugins()');await tick();
 left.w.history.replaceState(null,'','/?product=p#delivery');left.run('render()');
 complete(response([plugin(true,true,true)]));await pending;await settle();
 assert.equal(left.w.document.querySelector('#breadcrumb').textContent,'Environments & delivery');
 assert.equal(left.imports.length,0);
}finally{left.dom.window.close();}
const expired=browser('builtin');try{
 await settle();expired.delay(()=>Promise.resolve(response({error:'expired'},401)));
 await expired.run('refreshPlugins()');assert.match(expired.w.document.querySelector('#main').textContent,/Sign in to Release Control/);
}finally{expired.dom.window.close();}
console.log('Settings authentication, switches, connections, module loading and stale Product responses passed.');

const jiraFeature={id:'jira-feature',product_id:'p',title:'Issue work',status:'active',jira_keys:['PROJ-1','PROJ-2','PROJ-3','PROJ-4'],jira_issues:[
 {key:'PROJ-1',title:'Jira title',title_source:'jira',status:'Agent status',read_at:'2026-12-30T12:00:00Z',read_error:'Failed <img src=x onerror=alert(1)>'},
 {key:'PROJ-2',title:'Agent title',status:'Agent status'},
 {key:'PROJ-3',status:'Waiting',status_source:'jira'},
 {key:'PROJ-4',title:'Read title',title_source:'jira',status:'Done',status_source:'jira',read_at:'2026-12-30T12:00:00Z'},
]};
const jiraState={products:[product,{id:'q',name:'Second'}],features:[jiraFeature,{...jiraFeature,id:'other-feature',product_id:'q'}]};
const issueTable=b=>b.w.document.querySelector('.graph-table');
const issueRows=b=>[...issueTable(b).querySelectorAll('tbody tr')];
const featurePage=browser('none',true,'http://localhost/?product=p#jira-feature');try{
 let release;featurePage.w.testImport=path=>{featurePage.imports.push(path);return new Promise(resolve=>{release=()=>resolve(jiraModule);});};
 featurePage.setState(jiraState);featurePage.setRows([jiraPlugin()]);await settle();
 featurePage.w.document.querySelector('[data-graph-tab="jira"]').click();
 assert.deepEqual([...issueTable(featurePage).querySelectorAll('th')].map(x=>x.textContent),['Key','Title','Role','Status'],'module not loaded keeps the old table');
 const oldTable=issueTable(featurePage).outerHTML;
 assert.ok(release);release();await settle();
 assert.equal(featurePage.w.document.querySelector('[data-graph-tab="jira"]').getAttribute('aria-pressed'),'true','late module keeps the selected tab');
 assert.deepEqual([...issueTable(featurePage).querySelectorAll('th')].map(x=>x.textContent),['Key','Title','Role','Status','Read from Jira']);
 assert.match(issueRows(featurePage)[0].lastElementChild.textContent,/Title: Jira, not confirmed · Status: agent/);
 assert.match(issueRows(featurePage)[0].lastElementChild.textContent,/Read .*2026/);
 assert.match(issueRows(featurePage)[0].lastElementChild.textContent,/Failed <img/);
 assert.equal(featurePage.w.document.querySelector('#main img'),null);assert.equal(featurePage.w.document.querySelector('#main [onerror]'),null);
 assert.match(issueRows(featurePage)[1].lastElementChild.textContent,/Kept by the agent/);
 assert.doesNotMatch(issueRows(featurePage)[1].lastElementChild.textContent,/Not read yet/);
 assert.match(issueRows(featurePage)[2].lastElementChild.textContent,/Status: Jira, not confirmed/);
 assert.doesNotMatch(issueRows(featurePage)[2].lastElementChild.textContent,/Title:/);
 assert.match(issueRows(featurePage)[2].lastElementChild.textContent,/Not read yet/);
 assert.match(issueRows(featurePage)[3].lastElementChild.textContent,/Title: Jira · Status: Jira/);
 featurePage.setRows([jiraPlugin(false)]);await featurePage.run('refreshPlugins()');
 assert.equal(issueTable(featurePage).outerHTML,oldTable,'off plugin keeps the old table');
 featurePage.setRows([jiraPlugin()]);await featurePage.run('refreshPlugins()');
 assert.equal(issueTable(featurePage).querySelectorAll('th').length,5,'Jira returns for the enabled Product');
 featurePage.setRows([jiraPlugin(false)]);featurePage.w.history.replaceState(null,'','/?product=q#other-feature');featurePage.run('render()');await featurePage.run('refreshPlugins()');
 featurePage.w.document.querySelector('[data-graph-tab="jira"]').click();
 assert.equal(issueTable(featurePage).outerHTML,oldTable,'another Product without the plugin keeps the old table');
}finally{await settle();featurePage.dom.window.close();}
const jiraSettings=browser();try{
 jiraSettings.setRows([jiraPlugin()]);await settle();
 const form=jiraSettings.w.document.querySelector('[data-plugin-connection]');
 assert.ok(form);
 form.querySelector('[name=name]').value='Issues';form.querySelector('[name=base_url]').value='https://example.test';form.querySelector('[name=kind]').value='server';form.querySelector('[name=token_ref]').value='file:/run/secrets/jira';
 form.dispatchEvent(new jiraSettings.w.Event('submit',{bubbles:true,cancelable:true}));await settle();
 assert.deepEqual(JSON.parse(jiraSettings.calls.filter(c=>c.path==='/api/commands').at(-1).options.body),{action:'create_jira_connection',product_id:'p',data:{name:'Issues',base_url:'https://example.test',kind:'server',email_ref:'',token_ref:'file:/run/secrets/jira',ca_ref:''}});
}finally{jiraSettings.dom.window.close();}
console.log('Jira page source, read time, error, escaping, Product scope, late loading and optional connection fields passed.');
