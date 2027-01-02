'use strict';
let pluginCatalog=[], pluginCatalogProduct=null, pluginRead=0, settingsOpened=null, settingsEpoch=0, settingsSaveRead=0, settingsSaving='';
const pluginModules=new Map();
function pluginOn(id){
 const row=pluginCatalog.find(p=>p.id===id);
 return !row||(pluginCatalogProduct===productID&&productID?row.product_on!==false:row.installation_on!==false);
}
function commandOn(action){const owner=pluginCatalog.find(p=>list(p.commands).includes(action));return !owner||pluginOn(owner.id);}
function resetPluginPages(){pluginRead++;settingsEpoch++;settingsSaveRead++;settingsSaving='';pluginCatalog=[];pluginCatalogProduct=null;settingsOpened=null;}
function loadedPluginExport(id,name){
 if(pluginCatalogProduct!==productID||!productID)return null;
 const p=pluginCatalog.find(p=>p.id===id);
 return p?.product_on&&p.page?pluginModules.get(id)?.[name]||null:null;
}
function loadedPipelineSources(){return pluginCatalog.map(p=>loadedPluginExport(p.id,'pipelineSource')).filter(Boolean);}
function importPluginPage(path){return import('/'+path);}
async function refreshPlugins(paint=true){
 const scope=productID,route=featureID(),ticket=++pluginRead;
 try{
  const q=new URLSearchParams();if(scope)q.set('product_id',scope);
  const rows=await request('/api/plugins'+(q.size?'?'+q:''));
  if(ticket!==pluginRead||scope!==productID||route==='settings'&&featureID()!=='settings')return false;
  const before=pluginCatalogProduct===scope?new Map(pluginCatalog.map(p=>[p.id,pluginOn(p.id)])):new Map();
  pluginCatalog=list(rows);pluginCatalogProduct=scope;
  if([...new Set([...before.keys(),...pluginCatalog.map(p=>p.id)])].some(id=>(before.get(id)??true)!==pluginOn(id))&&typeof invalidateAttention==='function')invalidateAttention(scope);
  if(!pluginOn('builds')&&!pluginCatalog.some(p=>pluginOn(p.id)&&(p.id==='jenkins'||pluginModules.get(p.id)?.pipelineSource))&&typeof stopPipelines==='function')stopPipelines();
  if(currentForm&&!commandOn(currentForm.action))closeDialog();
  if(paint)render(true);
  const loadPages=async()=>{
   for(const p of pluginCatalog){
    if(!scope||!p.product_on||!p.page||pluginModules.has(p.id))continue;
    if(!/^plugins\/[a-z0-9_-]+\.js$/.test(p.page)){notice(`Invalid page path for ${p.title}.`,true);continue;}
    try{const module=await importPluginPage(p.page);if(ticket!==pluginRead||scope!==productID)continue;pluginModules.set(p.id,module);if(featureID()==='pipelines'||selectedFeature())render(true);}
    catch(error){if(ticket===pluginRead&&scope===productID)notice(`Could not load ${p.title}: ${error.message}`,true);}
   }
   if(ticket===pluginRead&&scope===productID&&featureID()==='pipelines')render(true);
  };
  if(paint)await loadPages();else void loadPages();
  return true;
 }catch(error){if(authExpired)return false;if(ticket===pluginRead&&scope===productID){if(featureID()==='settings'&&pluginCatalogProduct!==scope){$('#main').innerHTML=`<div class="empty" role="alert">${esc(error.message)}</div>`;}else notice(error.message,true);}return false;}
}
function settingsView(){
 if(settingsOpened!==productID){settingsOpened=productID;settingsEpoch++;if(pluginCatalogProduct!==productID||!refreshInFlight)queueMicrotask(refreshPlugins);}
 const product=list(state.products).find(p=>p.id===productID),current=pluginCatalogProduct===productID;
 const rows=current?pluginCatalog:[];
 return `<div class="page-heading"><div><h1>Settings</h1><p class="muted">Switch parts of RCP on and off for this installation${product?' and '+esc(product.name):''}.</p></div></div>${!current?'<p>Loading plugins…</p>':rows.length?rows.map(p=>settingsPlugin(p,product)).join(''):'<p>No plugins are compiled into this installation.</p>'}`;
}
function settingsPlugin(p,product){
 const locked=settingsSaving===p.id,installationReason=p.can_set_installation?'':'Only an instance administrator can change this.',productReason=!p.installation_on?'Switch this plugin on for the installation first.':p.can_set_product?'':'Only the Product owner can change this.';
 const checkbox=(kind,label,checked,reason)=>`<label class="check-label"><input type="checkbox" data-plugin-switch="${kind}" data-plugin-id="${esc(p.id)}" ${checked?'checked':''} ${reason||locked?'disabled':''}>${esc(label)}</label>${reason?`<p class="hint">${esc(reason)}</p>`:''}`;
 const jobs=list(p.jobs).map(j=>`<div class="row"><strong>${esc(j.name)}</strong><p class="meta">${j.last_run?'Last run '+esc(date(j.last_run)):'Not run yet'}</p>${j.last_error?`<p class="error">${esc(j.last_error)}</p>`:''}</div>`).join('');
 const connections=list(p.existing_connections).map(c=>`<div class="row"><strong>${esc(c.name)}</strong><p class="meta">${esc(c.url)}</p><p class="meta">${c.last_test?'Last test '+esc(date(c.last_test)):'Not tested yet'}</p>${c.last_error?`<p class="error">${esc(c.last_error)}</p>`:''}</div>`).join('');
 const forms=p.installation_on&&p.product_on!==false&&p.can_set_installation?list(p.connection_kinds).map((kind,i)=>`<form data-plugin-connection="${esc(p.id)}" data-kind="${i}" class="row"><h3>Add ${esc(kind.title)} connection</h3>${list(kind.fields).map(field=>`<div class="field"><label for="plugin-${esc(p.id)}-${i}-${esc(field.name)}">${esc(field.label)}</label><input ${field.type==='number'?'type="number" min="1" step="1" ':''}id="plugin-${esc(p.id)}-${i}-${esc(field.name)}" name="${esc(field.name)}" ${field.required?'required':''}>${field.hint?`<span class="hint">${esc(field.hint)}</span>`:''}</div>`).join('')}<button type="submit" ${locked?'disabled':''}>${product?'Add connection for '+esc(product.name):'Add connection'}</button>${product?'<p class="hint">Other Products get access in Product setup, Connections.</p>':''}</form>`).join(''):'';
 return `<section class="panel" data-plugin-row="${esc(p.id)}"><h2>${esc(p.title)}</h2><p>${esc(p.about)}</p>${list(p.needs).length?`<p class="hint">Needs ${list(p.needs).map(esc).join(', ')}.</p>`:''}${p.stopped_by?`<p class="hint">Stopped: ${esc(p.stopped_by)} is off.</p>`:''}${checkbox('installation','On for this installation',p.installation_on,installationReason)}${product?checkbox('product','On for '+product.name,p.product_on,productReason):''}${jobs?`<h3>Jobs</h3>${jobs}`:''}${connections?`<h3>Connections</h3>${connections}`:''}${forms}</section>`;
}
document.addEventListener('change',async event=>{
 const control=event.target.closest('[data-plugin-switch]');if(!control)return;
 const p=pluginCatalog.find(row=>row.id===control.dataset.pluginId);if(!p)return;
 const scope=productID,epoch=settingsEpoch,saving=++settingsSaveRead,kind=control.dataset.pluginSwitch,stored=kind==='installation'?p.installation_on:p.product_on;
 const current=()=>!authExpired&&scope===productID&&epoch===settingsEpoch&&featureID()==='settings';
 control.disabled=true;settingsSaving=p.id;
 try{await request('/api/commands',{action:kind==='installation'?'set_plugin':'set_product_plugin',...(kind==='product'?{product_id:scope}:{}),data:{plugin_id:p.id,enabled:control.checked}});if(current())await refreshPlugins();}
 catch(error){if(!current())return;control.checked=stored;notice(error.message,true);await refreshPlugins();}
 finally{if(saving===settingsSaveRead){settingsSaving='';if(!authExpired&&featureID()==='settings')render(true);if(!authExpired&&!current())queueMicrotask(refreshPlugins);}}
});
document.addEventListener('submit',async event=>{
 const form=event.target.closest('[data-plugin-connection]');if(!form)return;event.preventDefault();
 const p=pluginCatalog.find(row=>row.id===form.dataset.pluginConnection),kind=p?.connection_kinds?.[Number(form.dataset.kind)];if(!kind)return;
 const data={};for(const field of list(kind.fields)){const value=String(new FormData(form).get(field.name)||'').trim();if(field.type==='number'){if(value)data[field.name]=Number(value);}else data[field.name]=value;}
 const scope=productID,epoch=settingsEpoch,saving=++settingsSaveRead,current=()=>!authExpired&&scope===productID&&epoch===settingsEpoch&&featureID()==='settings';
 const control=form.querySelector('[type=submit]');control.disabled=true;settingsSaving=p.id;
 try{await request('/api/commands',{action:kind.action,...(scope?{product_id:scope}:{}),data});if(current()){form.reset();await refreshPlugins();if(current())notice('Connection added.');}}
 catch(error){if(!current())return;notice(error.message,true);await refreshPlugins();}
 finally{if(saving===settingsSaveRead){settingsSaving='';if(!authExpired&&featureID()==='settings')render(true);if(!authExpired&&!current())queueMicrotask(refreshPlugins);}}
});
