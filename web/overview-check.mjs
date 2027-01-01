// The Features page, the menu and the Feature summary, in a real DOM.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
import {JSDOM} from 'jsdom';
const html=fs.readFileSync(new URL('./static/index.html',import.meta.url),'utf8');
const dom=new JSDOM(html,{url:'http://localhost/?product=p',runScripts:'outside-only'}),w=dom.window;
const reads=[];let questions=()=>new Promise(()=>{});
w.fetch=path=>{reads.push(path);return path.startsWith('/api/questions')?questions():new Promise(()=>{});};
w.setInterval=()=>0;
const run=s=>vm.runInContext(s,dom.getInternalVMContext());
for(const [,name] of html.matchAll(/src="\/([a-z-]+)\.js"/g))run(fs.readFileSync(new URL(`./static/${name}.js`,import.meta.url),'utf8'));
const $=s=>w.document.querySelector(s),all=s=>[...w.document.querySelectorAll(s)];
const tick=()=>new Promise(resolve=>setTimeout(resolve,0));
const titles=()=>all('.feature-list-row strong').map(x=>x.textContent);
const answer=body=>()=>Promise.resolve({ok:true,status:200,json:async()=>body});
w.fixture={projection:{product_id:'p',feature_id:'pay',truncated:[]},products:[{id:'p',name:'Shop'},{id:'q',name:'Other'}],features:[
 {id:'pay',product_id:'p',title:'Saved <b>cards</b>',status:'active',goal:'Pay in one click',jira_keys:['SHOP-1'],updated_at:'2026-05-02T10:00:00Z'},
 {id:'stock',product_id:'p',title:'Stock sync',status:'blocked'},
 {id:'gift',product_id:'p',title:'Gift cards',status:'idea',filled_from:{}},
 {id:'old',product_id:'p',title:'Old banner',status:'archived'},
 ...Array.from({length:8},(_,i)=>({id:'plan'+i,product_id:'p',title:'Plan '+i,status:'planned'}))],
 integrations:[{id:'one',product_id:'p',feature_id:'pay',title:'Save a card',status:'ready',position:1},{id:'two',product_id:'p',feature_id:'pay',title:'Show cards',status:'working',position:2,dependencies:['one']}],
 findings:[{id:'x',product_id:'p',feature_id:'pay',title:'Button stays off',status:'open',severity:'major',integration_ids:['two']}],
 gates:[],checks:[],results:[],events:[],environments:[],repositories:[],
 memories:[{id:'ask',feature_id:'pay',kind:'question',status:'open',title:'How many cards?'},{id:'stop',feature_id:'pay',kind:'blocker',status:'open',title:'Sandbox is down'},{id:'done',feature_id:'pay',kind:'blocker',status:'resolved',title:'Old blocker'}]};
try{
 questions=answer({items:[{id:'ask'},{id:'b'}],next_cursor:'more'});
 run(`authMode='local';refreshInFlight=0;state=fixture;productID='p';render()`);
 // Archived work stays out of the default list; groups follow urgency.
 assert.deepEqual(all('.feature-group h2').map(x=>x.textContent.replace(/\d+/,'').trim()),['Blocked','In progress','Planned','Ideas']);
 assert.ok(!titles().includes('Old banner'));assert.equal($('#main b'),null);
 assert.match($('[data-live-key="feature-pay"]').textContent,/1 of 2 steps ready/);assert.match($('[data-live-key="feature-pay"]').textContent,/1 open finding/);
 assert.ok(all('#feature-nav a').length<=7,'the menu shows only recent Features');
 assert.ok($('.nav-questions'),'Questions can be reached from the menu');
 await tick();
 assert.equal($('#question-count').textContent,'2+');assert.equal($('#question-count').hidden,false);assert.match($('.attention').textContent,/2\+questions wait/);
 const count=reads.filter(p=>p.startsWith('/api/questions')).length;run('render(true);render(true)');await tick();
 assert.equal(reads.filter(p=>p.startsWith('/api/questions')).length,count,'repaints do not read questions again');
 // Filters and search.
 $('.filter-chips [data-feature-filter="archived"]').click();assert.deepEqual(titles(),['Old banner']);
 $('.attention [data-feature-filter="findings"]').click();assert.deepEqual(titles(),['Saved <b>cards</b>']);
 $('.attention [data-feature-filter="review"]').click();assert.deepEqual(titles(),['Gift cards']);
 const search=value=>{$('#feature-search').value=value;$('#feature-search').dispatchEvent(new w.Event('input',{bubbles:true}));};
 search('shop-1');assert.deepEqual(titles(),['Saved <b>cards</b>']);
 search('banner');assert.deepEqual(titles(),['Old banner'],'search covers every status');
 search('nothing');assert.match($('#feature-results').textContent,/No feature matches/);
 $('.filter-chips [data-feature-filter="open"]').click();assert.equal($('#feature-search').value,'');
 run(`state.projection.truncated=['integrations'];render()`);assert.doesNotMatch($('[data-live-key="feature-pay"]').textContent,/steps ready/,'a cut list gives no progress');
 run(`state.projection.truncated=[];featureFilter().query='x';productID='q';persistProductRoute(false,'');render()`);assert.equal(run('featureFilter().query'),'','another Product starts unfiltered');
 // A Feature opens on what it is for and what stops it.
 run(`productID='p';persistProductRoute(false,'#pay');render()`);
 const problems=$('.problem-list').textContent;
 for(const text of ['How many cards?','Sandbox is down','Button stays off'])assert.ok(problems.includes(text),text);
 assert.ok(!problems.includes('Old blocker'));assert.match($('#main').textContent,/Pay in one click/);
 $('.problem-list [data-graph-tab="checks"]').click();assert.match($('#main').textContent,/Blocks steps\s*Show cards/);
 // Rare actions sit in a menu that closes after use.
 $('[data-graph-tab="work"]').click();assert.match($('#main').textContent,/Depends on\s*Save a card/,'names, not IDs');
 const menu=$('.feature-heading .menu');menu.open=true;$('h1').click();assert.equal(menu.open,false);
 // Words for people, exact value on hover.
 assert.equal(run(`statusText('PENDING_RECONCILIATION')`),'Pending reconciliation');assert.equal(run(`statusText('TEST writes enabled')`),'TEST writes enabled');
 assert.match(run(`badge('ready_for_execution')`),/title="ready_for_execution">Ready to start/);
 // Each part of the Environments page is shown on its own.
 run(`persistProductRoute(false,'#delivery');render()`);
 assert.ok($('[data-delivery-tab="environments"][aria-pressed="true"]'));assert.doesNotMatch($('#main').textContent,/Managed integration branches|Artifact retention/);
 $('[data-delivery-tab="branches"]').click();assert.match($('#main').textContent,/Managed integration branches/);
}finally{dom.window.close();}
console.log('Features overview, question count, filters, search, Feature summary, menus and Environments tabs passed.');
