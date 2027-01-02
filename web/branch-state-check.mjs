import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {JSDOM} from 'jsdom';

const html=fs.readFileSync(new URL('./static/index.html',import.meta.url),'utf8');
const tick=()=>new Promise(resolve=>setTimeout(resolve,0));
const settle=async()=>{for(let n=0;n<3;n++)await tick();};
const reply=(value,status=200)=>({ok:status>=200&&status<300,status,headers:{get:()=>null},json:async()=>value});
const state={
 products:[{id:'p',name:'Product'}],features:[{id:'f',product_id:'p',title:'First',status:'active'},{id:'g',product_id:'p',title:'Second',status:'active'}],
 integrations:[{id:'i',product_id:'p',feature_id:'f',title:'First work',status:'working',branches:['main']},{id:'j',product_id:'p',feature_id:'g',title:'Second work',status:'working',branches:['main']}],
 repositories:[{id:'r',product_id:'p',name:'Repository'}],operations:[],projection:{kind:'bounded_browser',product_id:'p',feature_id:'f'},
};
const dom=new JSDOM(html,{url:'http://localhost/?product=p#f',runScripts:'outside-only',pretendToBeVisual:true});
const w=dom.window,reads=[];let stateStatus=200;
w.setInterval=()=>0;w.scrollTo=()=>{};
w.fetch=path=>{
 path=String(path);
 if(path.includes('/branch-state'))return new Promise(resolve=>reads.push({path,resolve}));
 if(path.startsWith('/api/ui-state?'))return Promise.resolve(stateStatus===304?reply(null,304):reply(state));
 if(path==='/api/statuses')return Promise.resolve(reply({catalog:{},transitions:{}}));
 return new Promise(()=>{});
};
const run=code=>vm.runInContext(code,dom.getInternalVMContext());
for(const name of ['app','external','live','graph'])run(fs.readFileSync(new URL(`./static/${name}.js`,import.meta.url),'utf8'));
const page=()=>w.document.querySelector('#main');
const rows=items=>reply({items});
const branch=branchName=>({integration_id:'i',repository_id:'r',branch:branchName,head_commit:'head',main_commit:'main',ahead:2,behind:1,status:'known',observed_at:'2026-09-16T12:00:00Z'});
try{
 w.fixtureState=state;
 run("graphChoice('f').tab='map';state=fixtureState;render()");await settle();
 assert.equal(reads.length,0,'other tabs do not request branch state');
 w.document.querySelector('[data-graph-tab="work"]').click();await settle();
 assert.equal(reads.length,1,'opening Plan requests once');
 assert.equal(reads[0].path,'/api/features/f/branch-state');
 assert.match(page().textContent,/Loading branch state…/);
 reads.shift().resolve(rows([branch('<img src=x onerror=alert(1)>')]));await settle();
 assert.match(page().innerHTML,/&lt;img src=x onerror=alert\(1\)&gt;/);
 assert.equal(page().querySelector('img'),null,'branch values are escaped');

 stateStatus=304;await run('pollLive()');await settle();assert.equal(reads.length,0,'304 poll does not reread branches');
 stateStatus=200;await run('pollLive()');await settle();assert.equal(reads.length,0,'changed state without a new Git success does not reread branches');

 const refreshing=run('refresh()');await settle();assert.equal(reads.length,1,'explicit refresh rereads branches');
 assert.match(page().textContent,/<img src=x onerror=alert\(1\)>/,'old rows stay visible during reread');
 await refreshing;reads.shift().resolve(rows([branch('new-head')]));await settle();assert.match(page().textContent,/new-head/);

 state.operations=[{id:'refresh-1',kind:'REFRESH_GIT',status:'SUCCEEDED',integration_id:'i',product_id:'p',finished_at:'2026-09-16T12:01:00Z'}];
 await run('pollLive()');await settle();assert.equal(reads.length,1,'new successful Git refresh rereads branches');
 reads.shift().resolve(rows([branch('after-worker')]));await settle();assert.match(page().textContent,/after-worker/);

 w.document.querySelector('[data-graph-tab="map"]').click();await settle();assert.equal(reads.length,0);
 w.document.querySelector('[data-graph-tab="work"]').click();await settle();assert.equal(reads.length,1,'reopening Plan rereads branches');
 assert.match(page().textContent,/after-worker/,'old rows remain during tab reread');
 const stale=reads.shift();
 run("state.projection.feature_id='g';graphChoice('g').tab='work'");w.history.replaceState(null,'','/?product=p#g');run('render()');await settle();
 assert.equal(reads.length,1,'the next Feature gets its own request');
 stale.resolve(rows([branch('stale-first-feature')]));await settle();
 assert.doesNotMatch(page().textContent,/stale-first-feature/,'late answer from first Feature is ignored');
 reads.shift().resolve(reply({error:'Branch service unavailable'},503));await settle();
 assert.match(page().textContent,/Branch service unavailable/);assert.ok(page().querySelector('[data-branch-state-retry]'));
 await settle();assert.equal(reads.length,0,'errors do not retry automatically');
 page().querySelector('[data-branch-state-retry]').click();await settle();assert.equal(reads.length,1,'Retry requests again');
 reads.shift().resolve(rows([{...branch('second-feature'),integration_id:'j'}]));await settle();
 assert.match(page().textContent,/second-feature/);assert.doesNotMatch(page().textContent,/Branch service unavailable/);
 state.features.push({id:'h',product_id:'p',title:'No work',status:'active'});
 run("state.projection.feature_id='h';graphChoice('h').tab='work'");w.history.replaceState(null,'','/?product=p#h');run('render()');await settle();
 assert.equal(reads.length,0,'Feature without Integrations sends no branch request');
 await run('refresh()');await settle();assert.equal(reads.length,0,'refresh without Integrations sends no branch request');
}finally{dom.window.close();}
console.log('Branch state reads follow Work & history, explicit refresh and new Git success; stale reads, retry and escaping passed.');
