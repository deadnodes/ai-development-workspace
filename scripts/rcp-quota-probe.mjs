#!/usr/bin/env node
// Read subscription availability only. Never consume reset credits or enable paid usage.
import {pathToFileURL} from 'node:url';
const root = process.argv[2];
const {CodexAppServerClient} = await import(pathToFileURL(`${root}/scripts/lib/app-server.mjs`));
const timer = setTimeout(() => process.exit(2), 20000);
let client;
try {
  client = await CodexAppServerClient.connect(process.cwd(), {disableBroker:true});
  const account = await client.request('account/read', {refreshToken:false});
  if (process.argv[3] === '--new-thread') {
    const result = await client.request('thread/start', {cwd:process.cwd()});
    console.log(JSON.stringify({threadId:result.thread.id}));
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
