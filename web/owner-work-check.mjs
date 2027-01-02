import assert from 'node:assert/strict';
import {execFile} from 'node:child_process';
import {mkdtemp, readFile, rm} from 'node:fs/promises';
import {createServer} from 'node:http';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {promisify} from 'node:util';

function installFakeAPI() {
  const snapshot = {products:[{id:'p',name:'Shared source'}],features:[{id:'f',product_id:'p',title:'Source',status:'active'}]};
  const privateGraph = {
    nodes:[{id:'hidden',title:'Private prerequisite'}],
    edges:[{id:'edge',product_id:'p',from_feature_id:'f',to_feature_id:'hidden',status:'accepted',type:'requires',rationale:'Private edge rationale'}],
  };
  const privateQuestions = {items:[{id:'secret',title:'Private question',body:'Private answer context',kind:'decision',age_seconds:0,context_refs:[{title:'Private context title'}]}],next_cursor:'secret-cursor'};
  const check = window.ownerWorkCheck = {privateGraph,privateQuestions,graph:privateGraph,graphReads:0,stateStatus:200,delayedGraph:null,questions:privateQuestions,questionReads:0,delayedQuestions:null};
  const json = (value, status = 200) => new Response(JSON.stringify(value), {status});
  window.setInterval = () => 0;
  window.fetch = async (path, options) => {
    if (path === '/auth/me') return json({}, 404);
    if (path === '/api/statuses') return json({catalog:{},transitions:{}});
    if (path.startsWith('/api/ui-state?')) {
      return check.stateStatus === 304 ? new Response(null,{status:304}) : json(snapshot, check.stateStatus);
    }
    if (path.includes('/dependency-graph')) {
      if (options.cache !== 'no-store') throw new Error('Graph fetch must bypass browser cache');
      check.graphReads++;
      return check.graph === 'delay' ? new Promise(resolve => { check.delayedGraph = () => resolve(json(privateGraph)); }) :
        check.graph === 'denied' ? json({error:'Access denied'}, 403) : json(check.graph);
    }
    if (path.startsWith('/api/questions?')) {
      if (options.cache !== 'no-store') throw new Error('Inbox fetch must bypass browser cache');
      check.questionReads++;
      return check.questions === 'delay' ? new Promise(resolve => { check.delayedQuestions = () => resolve(json(privateQuestions)); }) :
        check.questions === 'denied' ? new Response('Not found', {status:404}) : json(check.questions);
    }
    return json({}, 404);
  };
}

async function checkRevokedOwnerWork() {
  const check = window.ownerWorkCheck, {privateGraph,privateQuestions} = check;
  const result = document.body.appendChild(document.createElement('output'));
  result.id = 'owner-work-check';
  const visible = () => document.querySelector('.owner-dependencies')?.textContent || '';
  const waitFor = async predicate => {
    for (let attempt = 0; attempt < 80; attempt++) {
      if (predicate()) return;
      await new Promise(resolve => setTimeout(resolve, 10));
    }
    throw new Error(`Expected render did not occur: ${document.querySelector('#main').textContent.trim().slice(0, 180)}`);
  };
  const absent = () => {
    if (/Private prerequisite|Private edge rationale/.test(document.querySelector('#main').textContent)) throw new Error('Revoked graph details are still visible');
  };
  const inboxAbsent = () => {
    if (/Private question|Private answer context|Private context title/.test(document.querySelector('#main').textContent) || document.querySelector('[data-work-more]')) throw new Error('Revoked inbox details or pagination are still visible');
    const page = ownerWorkCache.get('questions:p');
    if (page?.items?.length || page?.next_cursor) throw new Error('Revoked inbox details or pagination are still cached');
  };
  const inboxVisible = () => /Private answer context/.test(document.querySelector('#main').textContent) && /Private context title/.test(document.querySelector('#main').textContent) && document.querySelector('[data-work-more]');
  try {
    await refresh();
    await waitFor(() => /Private prerequisite/.test(visible()) && /Private edge rationale/.test(visible()));

    check.graph = 'delay';
    revalidateOwnerGraph(selectedFeature());
    await waitFor(() => check.delayedGraph);
    check.graph = {nodes:[],edges:[]};
    const refreshed = refresh();
    absent();
    await refreshed;
    await waitFor(() => ownerWorkCache.get('graph:p')?.loaded && !ownerWorkCache.get('graph:p')?.loading);
    check.delayedGraph();
    await new Promise(resolve => setTimeout(resolve, 10));
    absent();

    check.graph = privateGraph;
    await refresh();
    await waitFor(() => /Private prerequisite/.test(visible()));
    check.graph = 'denied';
    const previousReads = check.graphReads;
    check.stateStatus = 304;
    await pollLive();
    await waitFor(() => check.graphReads > previousReads && /Access denied/.test(visible()));
    absent();
    if (ownerWorkCache.get('graph:p').edges) throw new Error('Denied graph retained private edges');

    check.graph = privateGraph;
    check.stateStatus = 200;
    await refresh();
    await waitFor(() => /Private prerequisite/.test(visible()));
    check.stateStatus = 503;
    await refresh();
    absent();
    check.stateStatus = 200;
    history.replaceState(null, '', '#questions');
    await refresh();
    await waitFor(inboxVisible);

    check.questions = 'denied';
    document.querySelector('[data-work-refresh]').click();
    inboxAbsent();
    await waitFor(() => ownerWorkCache.get('questions:p')?.error);
    inboxAbsent();

    check.questions = privateQuestions;
    await refresh();
    await waitFor(inboxVisible);
    check.questions = 'delay';
    revalidateOwnerQuestions();
    await waitFor(() => check.delayedQuestions);
    check.questions = 'denied';
    await pollLive();
    await waitFor(() => ownerWorkCache.get('questions:p')?.error);
    check.delayedQuestions();
    await new Promise(resolve => setTimeout(resolve, 10));
    inboxAbsent();

    check.questions = privateQuestions;
    await refresh();
    await waitFor(inboxVisible);
    check.questions = 'denied';
    check.stateStatus = 304;
    const readsBeforeDenial = check.questionReads;
    await pollLive();
    await waitFor(() => check.questionReads > readsBeforeDenial && ownerWorkCache.get('questions:p')?.error);
    inboxAbsent();
    result.textContent = 'PASS: dependency graph and question inbox revocation';
  } catch (error) {
    result.textContent = `FAIL: ${error.message}`;
  }
}

const browser = process.env.RCP_CHROME;
assert.ok(browser, 'Set RCP_CHROME to the path to Chromium or chrome-headless-shell');
const profile = await mkdtemp(join(tmpdir(), 'rcp-owner-work-browser-'));
const root = new URL('./static/', import.meta.url);
const server = createServer(async (request, response) => {
  const path = new URL(request.url, 'http://localhost').pathname;
  try {
    if (path === '/owner-work-check.js') {
      response.setHeader('Content-Type', 'text/javascript');
      response.end(`(${checkRevokedOwnerWork.toString()})();`);
    } else if (path === '/owner-work-api.js') {
      response.setHeader('Content-Type', 'text/javascript');
      response.end(`(${installFakeAPI.toString()})();`);
    } else if (path === '/') {
      response.setHeader('Content-Type', 'text/html');
      response.end((await readFile(new URL('index.html', root), 'utf8')).replace('<head>', '<head><script src="/owner-work-api.js"></script>').replace('</head>', '<script defer src="/owner-work-check.js"></script></head>'));
    } else {
      assert.match(path, /^\/[\w.-]+\.(js|css)$/);
      response.setHeader('Content-Type', path.endsWith('.js') ? 'text/javascript' : 'text/css');
      response.end(await readFile(new URL(path.slice(1), root)));
    }
  } catch {
    response.writeHead(404).end();
  }
});

try {
  await new Promise((resolve, reject) => server.once('error', reject).listen(0, '127.0.0.1', resolve));
  const {stdout} = await promisify(execFile)(browser, ['--headless','--no-sandbox','--single-process','--disable-gpu','--no-first-run',`--user-data-dir=${profile}`,'--dump-dom','--virtual-time-budget=4000',`http://127.0.0.1:${server.address().port}/?product=p#f`], {timeout:20000});
  const outcome = stdout.match(/<output id="owner-work-check">([^<]*)/);
  assert.equal(outcome?.[1], 'PASS: dependency graph and question inbox revocation');
  console.log(outcome[1]);
} finally {
  server.close();
  await rm(profile,{recursive:true,force:true});
}
