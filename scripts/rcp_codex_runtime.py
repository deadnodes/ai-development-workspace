"""Read-only certification of one live Codex thread over its private Unix socket.

No archive, interrupt, unsubscribe, terminal cleanup or permission approval is
issued. The caller may close the verified idle TUI, then wait for the runtime's
normal no-subscriber unload. A shared daemon and unrelated threads stay alive.
"""
import ctypes
import json
import os
from pathlib import Path
import re
import socket
import stat
import subprocess
import time


class RuntimeNotReady(RuntimeError):
    pass


def _run(argv):
    env = dict(os.environ, LC_ALL='C', LANG='C')
    return subprocess.check_output(argv, text=True, timeout=5, env=env).strip()


def _process_path(pid):
    lib = ctypes.CDLL('/usr/lib/libproc.dylib')
    buffer = ctypes.create_string_buffer(4096)
    if lib.proc_pidpath(int(pid), buffer, len(buffer)) <= 0:
        raise RuntimeNotReady('Codex runtime process is unavailable')
    return Path(os.fsdecode(buffer.value)).resolve(strict=True)


def _daemon(config):
    home = Path.home()
    state_path = home / '.codex/app-server-daemon/daemon.pid'
    state_stat = state_path.stat()
    if state_stat.st_uid != os.getuid() or not stat.S_ISREG(state_stat.st_mode):
        raise RuntimeNotReady('Codex daemon metadata owner/type mismatch')
    value = json.loads(state_path.read_text())
    pid = value.get('pid')
    if not isinstance(pid, int) or pid <= 1:
        raise RuntimeNotReady('Invalid Codex daemon identity')
    start = _run(['/bin/ps', '-p', str(pid), '-o', 'lstart='])
    if ' '.join(start.split()) != ' '.join(str(value.get('processStartTime', '')).split()):
        raise RuntimeNotReady('Codex daemon PID identity changed')
    executable = _process_path(pid)
    package_root = (home / '.codex/packages/app-server-daemon').resolve()
    direct = Path(config['codex_path']).resolve()
    if executable != direct and not (executable.name == 'codex' and executable.is_relative_to(package_root)):
        raise RuntimeNotReady('Unexpected Codex daemon executable')
    names = _run(['/usr/sbin/lsof', '-a', '-p', str(pid), '-U', '-Fn']).splitlines()
    pattern = re.compile(r'^/private/tmp/codex-daemon-' + str(os.getuid()) + r'/[0-9a-f]{32,128}$')
    paths = {line[1:] for line in names if line.startswith('n') and pattern.fullmatch(line[1:])}
    if len(paths) != 1:
        raise RuntimeNotReady('Exact private Codex daemon socket unavailable')
    path = Path(paths.pop())
    info, parent = path.stat(), path.parent.stat()
    if (not stat.S_ISSOCK(info.st_mode) or info.st_uid != os.getuid()
            or parent.st_uid != os.getuid() or parent.st_mode & 0o022):
        raise RuntimeNotReady('Codex daemon socket ownership is unsafe')
    return dict(pid=pid, start=start, socket=str(path))


class RuntimeClient:
    def __init__(self, config):
        # Dependency is isolated in provider-router-venv, never a system install.
        import websocket
        self.identity = _daemon(config)
        transport = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        transport.settimeout(10)
        try:
            transport.connect(self.identity['socket'])
            self.ws = websocket.create_connection('ws://localhost/', socket=transport,
                                                  timeout=10, suppress_origin=True)
        except BaseException:
            transport.close()
            raise
        self.sequence = 0
        try:
            self.request('initialize', dict(clientInfo=dict(name='rcp_provider_router', version='1'),
                                            capabilities=dict(experimentalApi=True)))
            self.ws.send(json.dumps(dict(method='initialized', params={})))
        except BaseException:
            self.close()
            raise

    def request(self, method, params):
        self.sequence += 1
        identifier = self.sequence
        self.ws.send(json.dumps(dict(id=identifier, method=method, params=params)))
        deadline = time.monotonic() + 15
        for _ in range(512):
            if time.monotonic() >= deadline:
                break
            payload = self.ws.recv()
            if not payload or len(payload) > 8 * 1024 * 1024:
                raise RuntimeNotReady('Codex runtime response unavailable or oversized')
            value = json.loads(payload)
            if value.get('id') == identifier and not value.get('method'):
                if value.get('error'):
                    raise RuntimeNotReady('Codex runtime request rejected: ' + method)
                if not isinstance(value.get('result'), dict):
                    raise RuntimeNotReady('Invalid Codex runtime response: ' + method)
                return value['result']
            if 'id' in value and value.get('method'):
                # A read-only monitor must never approve server tool requests.
                self.ws.send(json.dumps(dict(id=value['id'], error=dict(code=-32601, message='Read-only monitor'))))
        raise RuntimeNotReady('Codex runtime response deadline exceeded')

    def close(self):
        self.ws.close(timeout=1)


def _thread_id(route):
    value = route.get('thread_id')
    if not isinstance(value, str) or not re.fullmatch(r'[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}', value):
        raise RuntimeNotReady('Invalid exact Codex thread identity')
    return value


def _metadata(client, thread_id):
    result = client.request('thread/read', dict(threadId=thread_id, includeTurns=False))
    thread = result.get('thread')
    if not isinstance(thread, dict) or thread.get('id') != thread_id:
        raise RuntimeNotReady('Codex runtime returned another thread')
    return thread


def _last_turn(client, thread_id):
    result = client.request('thread/turns/list', dict(threadId=thread_id, limit=1,
                                                    sortDirection='desc', itemsView='full'))
    turns = result.get('data')
    if not isinstance(turns, list) or len(turns) != 1 or not isinstance(turns[0], dict):
        raise RuntimeNotReady('A completed Codex checkpoint is required')
    turn = turns[0]
    if not isinstance(turn.get('id'), str) or turn.get('status') != 'completed':
        raise RuntimeNotReady('Latest Codex turn is not completed')
    for item in turn.get('items', []):
        if ('status' in item and item['status'] not in
                ('completed', 'failed', 'interrupted', 'declined', 'cancelled')):
            raise RuntimeNotReady('Codex checkpoint still has an unfinished tool')
    return turn


def _loaded(client):
    result = client.request('thread/loaded/list', dict(limit=128))
    identifiers = result.get('data')
    if (not isinstance(identifiers, list) or result.get('nextCursor')
            or len(identifiers) > 128 or any(not isinstance(i, str) for i in identifiers)):
        raise RuntimeNotReady('Codex loaded-thread inventory is incomplete')
    return identifiers


def _no_children(client, thread_id):
    threads = {identifier: _metadata(client, identifier) for identifier in _loaded(client)}
    for identifier, value in threads.items():
        visited = {identifier}
        parent = value.get('parentThreadId')
        while parent:
            if not isinstance(parent, str) or len(visited) >= 32:
                raise RuntimeNotReady('Codex agent ancestry is incomplete or too deep')
            if parent == thread_id:
                raise RuntimeNotReady('Codex still has a loaded descendant agent')
            if parent in visited:
                raise RuntimeNotReady('Unexpected Codex agent ancestry cycle')
            visited.add(parent)
            ancestor = threads.get(parent)
            if ancestor is None:
                ancestor = _metadata(client, parent)
            parent = ancestor.get('parentThreadId')


def _no_terminals(client, thread_id):
    result = client.request('thread/backgroundTerminals/list', dict(threadId=thread_id, limit=1))
    if not isinstance(result.get('data'), list) or result['data'] or result.get('nextCursor'):
        raise RuntimeNotReady('Codex still has background terminals')


def _summary(turn):
    # Only visible prose, never tool arguments/output or complete imported history.
    messages = []
    for item in turn.get('items', []):
        if item.get('type') == 'agentMessage' and isinstance(item.get('text'), str):
            messages.append(item['text'][:6000])
    return '\n\n'.join(messages[-3:])[-12000:]


def checkpoint(config, route):
    """Return a bounded checkpoint only when this loaded thread is safely idle."""
    thread_id = _thread_id(route)
    client = RuntimeClient(config)
    try:
        metadata = _metadata(client, thread_id)
        if metadata.get('status', {}).get('type') != 'idle':
            raise RuntimeNotReady('Codex thread is not idle')
        turn = _last_turn(client, thread_id)
        _no_terminals(client, thread_id)
        _no_children(client, thread_id)
        # Detect a turn/agent that started while the other checks ran.
        after = _metadata(client, thread_id)
        if after.get('status', {}).get('type') != 'idle' or _last_turn(client, thread_id)['id'] != turn['id']:
            raise RuntimeNotReady('Codex checkpoint changed during inspection')
        return dict(thread_id=thread_id, turn_id=turn['id'], summary=_summary(turn),
                    backend_pid=client.identity['pid'], backend_start=client.identity['start'])
    finally:
        client.close()


def wait_unloaded(config, route, expected_turn_id, timeout=70):
    """After closing its TUI, wait for the exact runtime thread to unload.

    thread/read and turns/list do not subscribe, so this monitor cannot keep the
    thread loaded. No success is returned on a timeout, new turn or daemon restart.
    """
    thread_id = _thread_id(route)
    client = RuntimeClient(config)
    try:
        if route.get('return_backend_pid') is not None:
            if (route['return_backend_pid'] != client.identity['pid']
                    or route.get('return_backend_start') != client.identity['start']):
                raise RuntimeNotReady('Codex runtime changed during handoff')
        deadline = time.monotonic() + min(max(timeout, 0), 90)
        while True:
            metadata = _metadata(client, thread_id)
            status = metadata.get('status', {}).get('type')
            turn = _last_turn(client, thread_id)
            if turn['id'] != expected_turn_id:
                raise RuntimeNotReady('Codex turn changed while closing its TUI')
            _no_children(client, thread_id)
            if status == 'notLoaded':
                if thread_id in _loaded(client):
                    raise RuntimeNotReady('Codex runtime unload state is inconsistent')
                return dict(thread_id=thread_id, turn_id=expected_turn_id, status='notLoaded')
            if status != 'idle':
                raise RuntimeNotReady('Codex became active during handoff')
            _no_terminals(client, thread_id)
            if time.monotonic() >= deadline:
                raise RuntimeNotReady('Codex thread still has a subscriber; return deferred')
            time.sleep(min(0.5, max(0, deadline - time.monotonic())))
    finally:
        client.close()
