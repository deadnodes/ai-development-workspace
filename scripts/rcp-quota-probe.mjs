#!/usr/bin/env node
// Probe subscription availability or materialize an empty worker registration.
// Never consume reset credits or enable paid usage.
import {pathToFileURL} from 'node:url';
const root = process.argv[2];
const {CodexAppServerClient} = await import(pathToFileURL(`${root}/scripts/lib/app-server.mjs`));
const timer = setTimeout(() => process.exit(2), 20000);
let client;
try {
  const newThread = process.argv[3] === '--new-thread';
  client = await CodexAppServerClient.connect(process.cwd(), {
    disableBroker:true,
    ...(newThread ? {capabilities:{experimentalApi:true}} : {}),
  });
  const account = await client.request('account/read', {refreshToken:false});
  if (newThread) {
    const result = await client.request('thread/start', {cwd:process.cwd(), ephemeral:false});
    const threadId = result.thread.id;
    // Empty threads are not materialized until their first history item. A
    // fixed registration marker + persisted read keeps this UUID resumable
    // after the temporary server closes, without a model or tool turn.
    await client.request('thread/inject_items', {threadId, items:[{
      type:'message', role:'user', content:[{type:'input_text', text:
        '[RCP host registration] Worker session registered; wait for the durable worker brief before doing any work.'}],
    }]});
    const persisted = await client.request('thread/read', {threadId, includeTurns:true});
    if (persisted.thread?.id !== threadId || typeof persisted.thread?.path !== 'string' || !persisted.thread.path) {
      throw new Error('worker registration was not materialized');
    }
    console.log(JSON.stringify({threadId}));
  } else {
  const result = await client.request('account/rateLimits/read', {});
  const limits = result.rateLimits;
  const windows = [limits?.primary, limits?.secondary].filter(Boolean);
  const available = account.account?.type === 'chatgpt' && result.ordinaryUsageAllowed === true &&
    limits && windows.length > 0 && windows.every(w => w.usedPercent < 100) &&
    !limits.spendControlReached && !limits.rateLimitReachedType;
  console.log(JSON.stringify({available:!!available, windows:windows.map(w=>({used_percent:w.usedPercent,reset_at:w.resetsAt,window_minutes:w.windowDurationMins}))}));
  }
} finally {
  clearTimeout(timer);
  await client?.close();
}
