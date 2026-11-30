"""Certification and precise retirement of one Codex thread over its Unix socket.

checkpoint/wait_unloaded are read-only. retire_idle may archive the exact idle
checkpoint ONLY after its TUI has exited; persisted data remains recoverable.
No interrupt, terminal cleanup, approval or daemon-wide mutation is issued.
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


def _require_tui_closed(route):
    pid = route.get('target_pid')
    if not isinstance(pid, int) or pid <= 1:
        raise RuntimeNotReady('Exact exited Codex TUI identity is required')
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return
    except PermissionError as error:
        raise RuntimeNotReady('Cannot establish that the Codex TUI exited') from error
    # A reused PID also defers: no process is signalled by the runtime monitor.
    raise RuntimeNotReady('Codex TUI is still present; retirement deferred')


def retire_idle(config, route, expected_turn_id):
    """Archive only the exact, closed-TUI, idle checkpoint and prove it unloaded.

    Some hosts retain an idle thread beyond their no-subscriber grace period.
    The installed runtime's thread/archive tears down that precise thread while
    preserving its log. The archive response alone is NEVER treated as proof:
    the same completed turn must still be readable, status must be notLoaded,
    and loaded/list must no longer contain it. Unrelated threads are untouched.
    """
    thread_id = _thread_id(route)
    _require_tui_closed(route)
    client = RuntimeClient(config)
    try:
        if (route.get('return_backend_pid') != client.identity['pid']
                or route.get('return_backend_start') != client.identity['start']):
            raise RuntimeNotReady('Exact checkpoint backend identity is required for retirement')
        metadata = _metadata(client, thread_id)
        turn = _last_turn(client, thread_id)
        if turn['id'] != expected_turn_id:
            raise RuntimeNotReady('Codex turn changed before retirement')
        _no_children(client, thread_id)
        status = metadata.get('status', {}).get('type')
        if status == 'notLoaded':
            if thread_id in _loaded(client):
                raise RuntimeNotReady('Codex unload state is inconsistent')
            return dict(thread_id=thread_id, turn_id=expected_turn_id, status='notLoaded', archived=False)
        if status != 'idle':
            raise RuntimeNotReady('Codex became active before retirement')
        _no_terminals(client, thread_id)
        # Recheck immediately before the only mutation, including the source TUI.
        _require_tui_closed(route)
        if (_metadata(client, thread_id).get('status', {}).get('type') != 'idle'
                or _last_turn(client, thread_id)['id'] != expected_turn_id):
            raise RuntimeNotReady('Codex checkpoint changed before retirement')
        client.request('thread/archive', dict(threadId=thread_id))
        after = _metadata(client, thread_id)
        if (after.get('status', {}).get('type') != 'notLoaded'
                or thread_id in _loaded(client)):
            raise RuntimeNotReady('Codex archive did not unload the exact thread')
        if _last_turn(client, thread_id)['id'] != expected_turn_id:
            raise RuntimeNotReady('Codex checkpoint changed during retirement')
        _no_children(client, thread_id)
        return dict(thread_id=thread_id, turn_id=expected_turn_id, status='notLoaded', archived=True)
    finally:
        client.close()


def restore_idle(config, route, expected_turn_id):
    """Unarchive the exact retired checkpoint for a pre-Claude-start rollback.

    The caller must hold the router lock and establish that the predeclared
    Claude return pane/session does not exist. This module also requires the
    durable rollback_prepared phase and absence of any returned-Claude identity.
    It never starts a model turn or TUI; the caller may respawn the old dead pane
    only after this exact checkpoint is confirmed restored and still notLoaded.
    Repeated calls after an unarchive-before-respawn crash are idempotent.
    """
    if route.get('stage') != 'rollback_prepared':
        raise RuntimeNotReady('A pre-Claude-start rollback phase is required')
    if any(route.get(key) for key in ('return_target', 'return_pane', 'return_pid')):
        raise RuntimeNotReady('A Claude return identity already exists; rollback forbidden')
    thread_id = _thread_id(route)
    _require_tui_closed(route)
    client = RuntimeClient(config)
    try:
        if (route.get('return_backend_pid') != client.identity['pid']
                or route.get('return_backend_start') != client.identity['start']):
            raise RuntimeNotReady('Exact checkpoint backend identity is required for rollback')
        before = _metadata(client, thread_id)
        if (before.get('status', {}).get('type') != 'notLoaded'
                or thread_id in _loaded(client)):
            raise RuntimeNotReady('Codex checkpoint is loaded; rollback restoration deferred')
        if _last_turn(client, thread_id)['id'] != expected_turn_id:
            raise RuntimeNotReady('Codex turn changed before rollback restoration')
        _no_children(client, thread_id)
        # The native endpoint rejects a second unarchive. A crash after the
        # first successful call but before TUI respawn must therefore be a
        # verified no-op, not another unconditional request. This local runtime
        # exposes the authoritative preserved rollout path in thread/read.
        archived = _persisted_archive_state(before, thread_id)
        if archived:
            result = client.request('thread/unarchive', dict(threadId=thread_id))
            restored = result.get('thread')
            if not isinstance(restored, dict) or restored.get('id') != thread_id:
                raise RuntimeNotReady('Codex unarchive returned another checkpoint')
        after = _metadata(client, thread_id)
        if (after.get('status', {}).get('type') != 'notLoaded'
                or thread_id in _loaded(client)
                or _last_turn(client, thread_id)['id'] != expected_turn_id):
            raise RuntimeNotReady('Restored Codex checkpoint is not the same unloaded turn')
        if _persisted_archive_state(after, thread_id):
            raise RuntimeNotReady('Codex checkpoint remains archived after restoration')
        _no_children(client, thread_id)
        return dict(thread_id=thread_id, turn_id=expected_turn_id, status='notLoaded')
    finally:
        client.close()


def _persisted_archive_state(thread, thread_id):
    value = thread.get('path')
    if not isinstance(value, str) or not Path(value).is_absolute():
        raise RuntimeNotReady('Authoritative local Codex rollout path is unavailable')
    path = Path(value).resolve()
    if not path.name.endswith('-' + thread_id + '.jsonl'):
        raise RuntimeNotReady('Preserved Codex rollout identity differs from checkpoint')
    home = Path.home() / '.codex'
    if path.is_relative_to((home / 'archived_sessions').resolve()):
        return True
    if path.is_relative_to((home / 'sessions').resolve()):
        return False
    raise RuntimeNotReady('Preserved Codex rollout location is unsupported')
