#!/opt/homebrew/bin/python3
"""Opt-in RCP tmux handoff. Private journal; keep the original Claude frozen.

No API secrets are read here. Official Codex plugin imports the exact transcript.
No shell evaluation, approval overrides, resets, credits or automatic rollback.
"""
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import time

HOME = Path.home()
CONFIG = HOME / '.config/release-control/quota-fallback.json'
TARGET = re.compile(r'^[A-Za-z0-9_-]+:[0-9]+\.[0-9]+$')
UUID = re.compile(r'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')


def run(args, timeout=15, cwd=None):
    result = subprocess.run([str(a) for a in args], capture_output=True, text=True,
                            timeout=timeout, cwd=cwd, check=True)
    if len(result.stdout) > 1_048_576:
        raise RuntimeError('oversize command response')
    return result.stdout.strip()


def save(path, state):
    temp = path.with_suffix('.tmp')
    with open(temp, 'w', opener=lambda p, f: os.open(p, f, 0o600)) as stream:
        json.dump(state, stream)
        stream.flush()
        os.fsync(stream.fileno())
    temp.replace(path)


def process_table():
    result = {}
    for line in run(['/bin/ps', '-axo', 'pid=,ppid=,pgid=,stat=,comm=']).splitlines():
        fields = line.split(None, 4)
        if len(fields) == 5:
            pid, ppid, pgid, status, command = fields
            result[int(pid)] = dict(pid=int(pid), ppid=int(ppid), pgid=int(pgid),
                                    status=status, command=command)
    return result


def descendants(table, pid):
    found = {pid}
    for _ in range(32):
        more = {p for p, v in table.items() if v['ppid'] in found}
        if more <= found:
            return found
        found |= more
    raise RuntimeError('unexpected process tree depth')


def inspect_source(config, pane_id):
    tmux = config['tmux_path']
    if not re.fullmatch(r'%[0-9]+', pane_id):
        raise RuntimeError('invalid bound pane')
    pid = int(run([tmux, 'display-message', '-p', '-t', pane_id, '#{pane_pid}']))
    table = process_table()
    children = descendants(table, pid)
    candidates = [p for p in children if table[p]['command'] == config['claude_path']]
    if len(candidates) != 1:
        raise RuntimeError('expected exactly one source Claude')
    claude_pid = candidates[0]
    identity = json.loads((HOME / '.claude/sessions' / f'{claude_pid}.json').read_text())
    sid = identity.get('sessionId', '')
    if not UUID.fullmatch(sid) or identity.get('status') != 'idle':
        raise RuntimeError('Claude identity is missing or not idle')
    if identity.get('pid') != claude_pid or not identity.get('tmux', '').endswith('.' + pane_id):
        raise RuntimeError('Claude identity does not match bound pane')
    cwd = Path(identity['cwd']).resolve(strict=True)
    cwd.relative_to(Path(config['workspace']).resolve(strict=True))
    pgid = table[claude_pid]['pgid']
    if pgid != claude_pid or pgid == os.getpgrp():
        raise RuntimeError('unexpected source process group')
    members = descendants(table, claude_pid)
    # Do not suspend any delegated job. A small exact allowlist covers only MCPs.
    safe = set(config.get('safe_mcp_commands', [])) | {config['claude_path']}
    if any(table[p]['command'] not in safe or table[p]['pgid'] != pgid for p in members):
        raise RuntimeError('source has active/unknown child processes; wait for checkpoint')
    if any(v['pgid'] == pgid and p not in members for p, v in table.items()):
        raise RuntimeError('source process group has unrelated members')
    fingerprint = run(['/bin/ps', '-p', str(claude_pid), '-o', 'lstart='])
    files = list((HOME / '.claude/projects').glob('*/' + sid + '.jsonl'))
    if len(files) != 1:
        raise RuntimeError('exact Claude transcript unavailable')
    return dict(source_pid=claude_pid, source_pgid=pgid, source_start=fingerprint,
                source_session=sid, transcript=str(files[0]), cwd=str(cwd))


def verify_stopped(route, config):
    table = process_table()
    pid = route['source_pid']
    process = table.get(pid)
    if not process or process['pgid'] != route['source_pgid'] or 'T' not in process['status']:
        raise RuntimeError('original Claude is not frozen; refusing concurrent writers')
    if run(['/bin/ps', '-p', str(pid), '-o', 'lstart=']) != route['source_start']:
        raise RuntimeError('original Claude PID was reused')
    # Re-check AFTER freeze: a child may have spawned between preflight and STOP.
    safe = set(config.get('safe_mcp_commands', [])) | {config['claude_path']}
    members = descendants(table, pid)
    if any(table[p]['command'] not in safe or table[p]['pgid'] != route['source_pgid']
           or 'T' not in table[p]['status'] for p in members):
        raise RuntimeError('source children are not safely frozen; inspect checkpoint')
    if any(v['pgid'] == route['source_pgid'] and p not in members for p, v in table.items()):
        raise RuntimeError('source group membership changed')


def verify_replacement(route, config):
    tmux = config['tmux_path']
    if run([tmux, 'display-message', '-p', '-t', route['target'], '#{pane_id}']) != route['target_pane']:
        raise RuntimeError('replacement pane changed')
    pid = int(run([tmux, 'display-message', '-p', '-t', route['target'], '#{pane_pid}']))
    table = process_table()
    if pid != route['target_pid'] or pid not in table:
        raise RuntimeError('replacement process changed')
    if Path(table[pid]['command']).resolve() != Path(config['codex_path']).resolve():
        raise RuntimeError('replacement is not Codex')
    command = run(['/bin/ps', '-p', str(pid), '-o', 'command='])
    if route['thread_id'] not in command.split():
        raise RuntimeError('replacement is not the imported Codex thread')
    if run(['/bin/ps', '-p', str(pid), '-o', 'lstart=']) != route['target_start']:
        raise RuntimeError('replacement process identity changed')


def quota(config):
    return json.loads(run([config['node_path'], config['probe_path'], config['plugin_root']],
                          timeout=25, cwd=config['workspace']))


def handoff(request, config, journal):
    target = request.get('tmux_target', '')
    if not TARGET.fullmatch(target) or request.get('kind') != 'claude_code':
        raise RuntimeError('invalid original harness')
    key = hashlib.sha256(target.encode()).hexdigest()[:12]
    route = journal.get(key)
    availability_checked = False
    if any(saved.get('source_pane') == request.get('pane_id') and saved.get('source_target') != target
           for saved in journal.values()):
        raise RuntimeError('source pane already has a route under another target')
    if route:
        if route['source_target'] != target or route['source_pane'] != request.get('pane_id'):
            raise RuntimeError('source binding changed; inspect saved route')
        if route.get('stage') == 'prepared':
            identity = inspect_source(config, route['source_pane'])
            if any(identity[k] != route[k] for k in ('source_pid', 'source_start', 'source_session')):
                raise RuntimeError('prepared source identity changed')
            if not quota(config)['available']:
                raise RuntimeError('Codex subscription unavailable')
            availability_checked = True
            os.killpg(route['source_pgid'], signal.SIGSTOP)
            time.sleep(0.15)
            route['stage'] = 'suspended'
            save(Path(config['state_file']), journal)
        verify_stopped(route, config)
        # Sticky target: never revert merely because the Claude quota reset.
        if route.get('target'):
            verify_replacement(route, config)
            if not quota(config)['available']:
                raise RuntimeError('Codex subscription unavailable; both providers waiting')
            return dict(kind='codex', session_ref=route['thread_id'], tmux_target=route['target'])
    elif not request.get('quota_blocked'):
        return {}
    else:
        pane = run([config['tmux_path'], 'capture-pane', '-p', '-t', request['pane_id']])
        tail = '\n'.join(pane.splitlines()[-10:]).lower()
        if not any(s in tail for s in ('usage limit reached', "you've hit your", 'limit resets')):
            raise RuntimeError('no current subscription limit footer')
        if not quota(config)['available']:
            raise RuntimeError('Codex subscription unavailable')
        availability_checked = True
        route = inspect_source(config, request['pane_id'])
        requested_session = request.get('session_ref', '')
        if requested_session and requested_session != route['source_session']:
            raise RuntimeError('registered Claude session differs from live source')
        route.update(source_target=target, source_pane=request['pane_id'], stage='prepared', created_at=time.time())
        journal[key] = route
        save(Path(config['state_file']), journal)
        # Stop only the isolated, inspected Claude foreground group. Nothing is killed.
        os.killpg(route['source_pgid'], signal.SIGSTOP)
        time.sleep(0.15)
        route['stage'] = 'suspended'
        save(Path(config['state_file']), journal)
        verify_stopped(route, config)
    if not availability_checked and not quota(config)['available']:
        raise RuntimeError('Codex subscription unavailable before import/start')
    if not route.get('thread_id'):
        result = json.loads(run([config['node_path'], Path(config['plugin_root']) / 'scripts/codex-companion.mjs',
                                 'transfer', '--source', route['transcript'], '--cwd', route['cwd'], '--json'],
                                timeout=75, cwd=route['cwd']))
        thread_id = result.get('threadId', '')
        if not UUID.fullmatch(thread_id):
            raise RuntimeError('official plugin returned invalid imported thread')
        route['thread_id'] = thread_id
        route['stage'] = 'imported'
        save(Path(config['state_file']), journal)
    session = 'rcp-codex-' + key
    tmux = config['tmux_path']
    exists = subprocess.run([tmux, 'has-session', '-t', '=' + session], capture_output=True).returncode == 0
    if exists and not route.get('target_pane'):
        raise RuntimeError('replacement name exists without journal identity')
    if not exists:
        # Pass argv after --; never interpret a prompt or a session ID as shell code.
        pane = run([tmux, 'new-session', '-d', '-P', '-F', '#{pane_id}', '-s', session,
                    '-c', route['cwd'], config['codex_path'], 'resume', '--no-alt-screen',
                    route['thread_id']])
        route['target_pane'] = pane
        route['target'] = run([tmux, 'display-message', '-p', '-t', pane,
                               '#{session_name}:#{window_index}.#{pane_index}'])
        route['stage'] = 'started'
        route['target_pid'] = int(run([tmux, 'display-message', '-p', '-t', pane, '#{pane_pid}']))
        route['target_start'] = run(['/bin/ps', '-p', str(route['target_pid']), '-o', 'lstart='])
        save(Path(config['state_file']), journal)
    verify_stopped(route, config)
    verify_replacement(route, config)
    return dict(kind='codex', session_ref=route['thread_id'], tmux_target=route['target'])


def main():
    os.umask(0o077)
    config = json.loads(CONFIG.read_text())
    if sys.argv[1:] == ['--status']:
        print(json.dumps(quota(config)))
        return
    state = Path(config['state_file'])
    state.parent.mkdir(parents=True, exist_ok=True)
    with state.with_suffix('.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        journal = json.loads(state.read_text()) if state.exists() else {}
        if sys.argv[1:] == ['--select-provider']:
            # New workers follow the active subscription fallback, rather than
            # repeatedly starting Claude while its orchestrator is suspended.
            if journal:
                for route in journal.values():
                    verify_stopped(route, config)
                if not quota(config)['available']:
                    raise RuntimeError('Codex subscription unavailable; defer new worker')
                print('codex')
            else:
                print('claude_code')
            return
        if sys.argv[1:] == ['--routes']:
            print(json.dumps([{k: route.get(k) for k in ('source_target', 'target', 'thread_id', 'stage')}
                              for route in journal.values()]))
            return
        if len(sys.argv) == 3 and sys.argv[1] == '--switch-worker':
            target = sys.argv[2]
            if not TARGET.fullmatch(target) or not target.startswith('w-'):
                raise RuntimeError('expected an exact w-* worker pane')
            pane = run([config['tmux_path'], 'display-message', '-p', '-t', target, '#{pane_id}'])
            request = dict(kind='claude_code', tmux_target=target, pane_id=pane, quota_blocked=True)
            print(json.dumps(handoff(request, config, journal)))
            return
        request = json.loads(sys.stdin.read(16385))
        print(json.dumps(handoff(request, config, journal)))


if __name__ == '__main__':
    try:
        main()
    except Exception as error:
        # No captured subprocess output: it may include private transcript or account data.
        print('quota fallback deferred: ' + (str(error) if isinstance(error, RuntimeError) else type(error).__name__), file=sys.stderr)
        sys.exit(1)
