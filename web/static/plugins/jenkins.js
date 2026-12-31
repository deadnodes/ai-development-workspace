// Jenkins owns the filters, query and table for its pipeline source.
export const pipelineSource = {
 name: 'jenkins',
 title: 'Jenkins',
 statuses: ['attention','running','pending','failed','success','cancelled','skipped'],
 parameters: {job_path:'pipeline_job_path'},
 params(p) { return {job_path:p.get('pipeline_job_path')||''}; },
 toolbar(f,{esc,labels}) {
  return `<label>Job path<input id="pipeline-job-path" value="${esc(f.job_path)}" placeholder="folder/job"></label><label>Search<input id="pipeline-search" type="search" maxlength="128" placeholder="Search branch, SHA, author or image" value="${esc(f.q)}"></label><label>Status<select id="pipeline-status"><option value="">All statuses</option>${this.statuses.map(x=>`<option value="${x}">${labels[x]}</option>`).join('')}</select></label>`;
 },
 query(f,q) { if(f.job_path)q.set('job_path',f.job_path); },
 wire(f,{setPipelineParam,$}) {
  const job=$('#pipeline-job-path');if(job)job.onchange=()=>setPipelineParam('job_path',job.value.trim());
  const search=$('#pipeline-search');if(search){let debounce;search.oninput=()=>{clearTimeout(debounce);debounce=setTimeout(()=>setPipelineParam('q',search.value.trim()),300);};}
  const status=$('#pipeline-status');if(status){status.value=f.status;status.onchange=()=>setPipelineParam('status',status.value);}
 },
 count(page) { return (page?.jenkins_builds||[]).length; },
 running(page) { return (page?.jenkins_builds||[]).some(x=>['running','pending'].includes(x.status)); },
 table(page,{esc,relative,duration,labels,safeURL}) {
  const jobs=page?.jenkins_jobs||[],builds=page?.jenkins_builds||[];
  const rows=builds.map(b=>{const sha=String(b.sha||''),url=safeURL(b.url);return `<tr><td>${esc(b.job_path)}</td><td>${url?`<a href="${url}" target="_blank" rel="noopener noreferrer">#${esc(b.number)}</a>`:`#${esc(b.number)}`}</td><td><span class="pipeline-pill ${esc(b.status)}">${esc(labels[b.status]||b.status)}</span></td><td>${esc(b.branch||'—')}</td><td title="${esc(sha)}"><code>${esc(sha.slice(0,7)||'—')}</code></td><td>${esc(b.author||'—')}</td><td><code class="mono" title="${esc(b.image||'')}">${esc((b.image||'—').length>40?b.image.slice(0,37)+'…':b.image||'—')}</code></td><td>${esc(b.started_at?relative(b.started_at):'—')}</td><td>${esc(duration(b.duration_seconds))}</td></tr>`;}).join('');
  return `${jobs.length?`<section><h2>Watched Jenkins jobs</h2>${jobs.map(j=>`<div class="pipeline-row"><strong>${esc(j.job_path)}</strong><span class="meta">Last polled ${esc(j.last_polled_at?relative(j.last_polled_at):'never')}</span>${j.last_error?`<span class="pipeline-pill failed">${esc(j.last_error)}</span>`:''}</div>`).join('')}</section>`:''}${builds.length?`<div class="pipeline-table"><div class="runtime-table-wrap"><table class="pipeline-data-table"><thead><tr><th>Job</th><th>Build</th><th>Status</th><th>Branch</th><th>SHA</th><th>Author</th><th>Image</th><th>Started</th><th>Duration</th></tr></thead><tbody>${rows}</tbody></table></div></div>`:'<div class="empty"><h2>No Jenkins builds found</h2><p>Watch a Jenkins job to collect its build history.</p></div>'}`;
 }
};
