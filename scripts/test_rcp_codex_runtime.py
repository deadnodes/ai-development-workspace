import unittest
from pathlib import Path
from unittest.mock import patch
import rcp_codex_runtime as runtime

THREAD = '01a22bae-8275-7c90-b918-12f527c38e59'
CHILD = '01a22bb3-6620-7712-8b9b-7fbbdc993628'


class FakeClient:
    def __init__(self, status='idle', terminals=None, children=False, turn='turn-1', other=False, archived=True):
        self.status = status
        self.terminals = terminals or []
        self.children = children
        self.turn = turn
        self.other = other
        self.archived = archived
        self.closed = False
        self.identity = dict(pid=100, start='start')
        self.calls = []

    def request(self, method, params):
        self.calls.append(method)
        if method == 'thread/read':
            identifier = params['threadId']
            return dict(thread=dict(id=identifier, status=dict(type=self.status),
                                    path=str(Path.home() / '.codex' / ('archived_sessions' if self.archived else 'sessions')
                                             / ('rollout-date-' + identifier + '.jsonl')),
                                    parentThreadId=THREAD if self.children and identifier == CHILD else None))
        if method == 'thread/loaded/list':
            return dict(data=([] if self.status == 'notLoaded' else [THREAD])
                        + ([CHILD] if self.children or self.other else []), nextCursor=None)
        if method == 'thread/backgroundTerminals/list':
            return dict(data=self.terminals, nextCursor=None)
        if method == 'thread/turns/list':
            return dict(data=[dict(id=self.turn, status='completed', items=[
                dict(type='mcpToolCall', output='private-tool-output', status='completed'),
                dict(type='agentMessage', text='Current checkpoint')])])
        if method == 'thread/archive':
            self.status = 'notLoaded'
            return {}
        if method == 'thread/unarchive':
            if not self.archived:
                raise runtime.RuntimeNotReady('Codex runtime request rejected: thread/unarchive')
            self.archived = False
            return dict(thread=dict(id=params['threadId'], status=dict(type=self.status)))
        raise AssertionError(method)

    def close(self):
        self.closed = True


class RuntimeTests(unittest.TestCase):
    def test_idle_checkpoint_and_summary_are_bounded_and_read_only(self):
        client = FakeClient()
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            result = runtime.checkpoint({}, dict(thread_id=THREAD))
        self.assertEqual(result['turn_id'], 'turn-1')
        self.assertEqual(result['summary'], 'Current checkpoint')
        self.assertNotIn('private-tool-output', str(result))
        self.assertTrue(client.closed)
        self.assertFalse(any(any(m in call for m in ('archive', 'interrupt', 'clean', 'terminate', 'unsubscribe')) for call in client.calls))

    def test_active_turn_never_certifies_a_checkpoint(self):
        with patch.object(runtime, 'RuntimeClient', return_value=FakeClient(status='active')):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'not idle'):
                runtime.checkpoint({}, dict(thread_id=THREAD))

    def test_background_command_blocks_checkpoint(self):
        with patch.object(runtime, 'RuntimeClient', return_value=FakeClient(terminals=[{'processId': '42'}])):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'background terminals'):
                runtime.checkpoint({}, dict(thread_id=THREAD))

    def test_loaded_descendant_even_idle_blocks_checkpoint(self):
        with patch.object(runtime, 'RuntimeClient', return_value=FakeClient(children=True)):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'descendant agent'):
                runtime.checkpoint({}, dict(thread_id=THREAD))

    def test_unrelated_loaded_thread_is_neither_blocked_nor_changed(self):
        client = FakeClient(other=True)
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            result = runtime.checkpoint({}, dict(thread_id=THREAD))
        self.assertEqual(result['thread_id'], THREAD)
        self.assertTrue(all(method in ('thread/read', 'thread/turns/list',
                                       'thread/backgroundTerminals/list', 'thread/loaded/list')
                            for method in client.calls))

    def test_still_loaded_never_reports_success_after_timeout(self):
        with patch.object(runtime, 'RuntimeClient', return_value=FakeClient()):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'subscriber'):
                runtime.wait_unloaded({}, dict(thread_id=THREAD), 'turn-1', timeout=0)

    def test_changed_turn_blocks_return_even_when_unloaded(self):
        with patch.object(runtime, 'RuntimeClient', return_value=FakeClient(status='notLoaded', turn='turn-2')):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'turn changed'):
                runtime.wait_unloaded({}, dict(thread_id=THREAD), 'turn-1', timeout=0)

    def test_exact_unloaded_thread_is_accepted_without_touching_others(self):
        client = FakeClient(status='notLoaded')
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            result = runtime.wait_unloaded({}, dict(thread_id=THREAD), 'turn-1', timeout=0)
        self.assertEqual(result['status'], 'notLoaded')
        self.assertNotIn('thread/backgroundTerminals/list', client.calls)

    def test_daemon_restart_during_return_fails_closed(self):
        with patch.object(runtime, 'RuntimeClient', return_value=FakeClient(status='notLoaded')):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'runtime changed'):
                runtime.wait_unloaded({}, dict(thread_id=THREAD, return_backend_pid=101,
                                               return_backend_start='old'), 'turn-1', timeout=0)

    def retirement_route(self):
        return dict(thread_id=THREAD, target_pid=900,
                    return_backend_pid=100, return_backend_start='start')

    def test_retire_idle_archives_only_after_all_proofs_then_verifies_unloaded(self):
        client = FakeClient(other=True)
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed') as closed:
            result = runtime.retire_idle({}, self.retirement_route(), 'turn-1')
        self.assertEqual(result['status'], 'notLoaded')
        self.assertTrue(result['archived'])
        self.assertEqual(client.calls.count('thread/archive'), 1)
        self.assertEqual(closed.call_count, 2)

    def test_retire_rejects_active_thread_without_archiving(self):
        client = FakeClient(status='active')
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'became active'):
                runtime.retire_idle({}, self.retirement_route(), 'turn-1')
        self.assertNotIn('thread/archive', client.calls)

    def test_retire_rejects_live_tui_before_any_runtime_request(self):
        with patch.object(runtime.os, 'kill', return_value=None), \
                patch.object(runtime, 'RuntimeClient') as client:
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'TUI is still present'):
                runtime.retire_idle({}, self.retirement_route(), 'turn-1')
        client.assert_not_called()

    def test_retire_rejects_background_job_without_archiving(self):
        client = FakeClient(terminals=[{'processId': '42'}])
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'background terminals'):
                runtime.retire_idle({}, self.retirement_route(), 'turn-1')
        self.assertNotIn('thread/archive', client.calls)

    def test_retire_does_not_assume_success_from_archive_ack(self):
        client = FakeClient()
        original = client.request
        client.request = lambda method, params: {} if method == 'thread/archive' else original(method, params)
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'did not unload'):
                runtime.retire_idle({}, self.retirement_route(), 'turn-1')

    def test_retire_is_idempotent_when_already_unloaded(self):
        client = FakeClient(status='notLoaded')
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            result = runtime.retire_idle({}, self.retirement_route(), 'turn-1')
        self.assertFalse(result['archived'])
        self.assertNotIn('thread/archive', client.calls)

    def restoration_route(self):
        return dict(self.retirement_route(), stage='rollback_prepared')

    def test_restore_exact_unloaded_checkpoint_before_claude_start(self):
        client = FakeClient(status='notLoaded')
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            result = runtime.restore_idle({}, self.restoration_route(), 'turn-1')
        self.assertEqual(result['thread_id'], THREAD)
        self.assertEqual(client.calls.count('thread/unarchive'), 1)
        self.assertNotIn('turn/start', client.calls)

    def test_restore_rejects_wrong_phase_before_any_runtime_calls(self):
        with patch.object(runtime, 'RuntimeClient') as client:
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'rollback phase'):
                runtime.restore_idle({}, self.retirement_route(), 'turn-1')
        client.assert_not_called()

    def test_restore_rejects_existing_claude_identity(self):
        for field in ('return_target', 'return_pane', 'return_pid'):
            with self.subTest(field=field), patch.object(runtime, 'RuntimeClient') as client:
                with self.assertRaisesRegex(runtime.RuntimeNotReady, 'Claude return identity'):
                    runtime.restore_idle({}, dict(self.restoration_route(), **{field: 'present'}), 'turn-1')
                client.assert_not_called()

    def test_restore_does_not_unarchive_a_loaded_thread(self):
        client = FakeClient()
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'checkpoint is loaded'):
                runtime.restore_idle({}, self.restoration_route(), 'turn-1')
        self.assertNotIn('thread/unarchive', client.calls)

    def test_restore_rejects_changed_turn_before_unarchive(self):
        client = FakeClient(status='notLoaded', turn='turn-2')
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'turn changed'):
                runtime.restore_idle({}, self.restoration_route(), 'turn-1')
        self.assertNotIn('thread/unarchive', client.calls)

    def test_restore_rejects_a_wrong_unarchive_response(self):
        client = FakeClient(status='notLoaded')
        original = client.request
        client.request = lambda method, params: dict(thread=dict(id=CHILD)) if method == 'thread/unarchive' else original(method, params)
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'another checkpoint'):
                runtime.restore_idle({}, self.restoration_route(), 'turn-1')

    def test_restore_retries_after_unarchive_without_calling_native_twice(self):
        client = FakeClient(status='notLoaded')
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            first = runtime.restore_idle({}, self.restoration_route(), 'turn-1')
            second = runtime.restore_idle({}, self.restoration_route(), 'turn-1')
        self.assertEqual(first, second)
        self.assertEqual(client.calls.count('thread/unarchive'), 1)

    def test_restore_fails_closed_for_unknown_persisted_history_location(self):
        client = FakeClient(status='notLoaded')
        original = client.request
        def read(method, params):
            value = original(method, params)
            if method == 'thread/read':
                value['thread']['path'] = '/tmp/rollout-date-' + THREAD + '.jsonl'
            return value
        client.request = read
        with patch.object(runtime, 'RuntimeClient', return_value=client), \
                patch.object(runtime, '_require_tui_closed'):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'location is unsupported'):
                runtime.restore_idle({}, self.restoration_route(), 'turn-1')
        self.assertNotIn('thread/unarchive', client.calls)


BOOTSTRAP_ID = '87bc9ec0-58c3-4793-bde2-fbcd2f8f3021'
LEGACY_ID = '3da323a0-3a85-4670-913b-1e6ee4f695af'


class BootstrapClient:
    def __init__(self):
        self.queue = []
        self.history = []
        self.calls = []
        self.closed = False

    def request(self, method, params):
        self.calls.append((method, params))
        if method == 'thread/read':
            return dict(thread=dict(id=THREAD, status=dict(type='idle')))
        if method == 'thread/queue/list':
            return dict(data=self.queue, nextCursor=None)
        if method == 'thread/turns/list':
            return dict(data=self.history, nextCursor=None)
        if method == 'thread/queue/add':
            value = dict(id='queue-1', clientUserMessageId=params['clientUserMessageId'], input=params['input'])
            self.queue.append(value)
            return dict(queuedSubmission=value)
        raise AssertionError(method)

    def close(self):
        self.closed = True


class BootstrapTests(unittest.TestCase):
    prompt = 'Read the immutable worker brief from RCP.'

    def route(self, **changes):
        value = dict(thread_id=THREAD, worker_bootstrap_id=BOOTSTRAP_ID,
                     worker_bootstrap_prompt=self.prompt,
                     worker_bootstrap_prompt_sha256=runtime.hashlib.sha256(self.prompt.encode()).hexdigest(),
                     worker_bootstrap_state='prepared')
        value.update(changes)
        return value

    def row(self, identifier=BOOTSTRAP_ID, text=None):
        return dict(id='queue-1', clientUserMessageId=identifier,
                    input=[dict(type='text', text=self.prompt if text is None else text)])

    def turn(self, identifier=BOOTSTRAP_ID, text=None):
        return dict(id='turn-bootstrap', status='inProgress', itemsView='full',
                    items=[dict(type='userMessage', clientId=identifier,
                                content=[dict(type='text', text=self.prompt if text is None else text)])])

    def test_first_submission_persists_attempt_before_one_network_write(self):
        client, route = BootstrapClient(), self.route()
        order = []
        original = client.request
        def request(method, params):
            if method == 'thread/queue/add':
                order.append('send')
                self.assertEqual(route['worker_bootstrap_state'], 'inflight')
            return original(method, params)
        client.request = request
        def begin():
            order.append('persist')
            route['worker_bootstrap_state'] = 'inflight'
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            result = runtime.ensure_worker_bootstrap({}, route, self.prompt, begin)
        self.assertEqual(order, ['persist', 'send'])
        self.assertEqual(result['status'], 'queued')
        self.assertEqual(result['client_id'], BOOTSTRAP_ID)
        self.assertFalse(any('resume' in method or method == 'turn/start' for method, _ in client.calls))

    def test_connection_failure_before_persist_keeps_prepared_retryable(self):
        route = self.route()
        with patch.object(runtime, 'RuntimeClient', side_effect=OSError('unavailable')):
            called = []
            with self.assertRaises(OSError):
                runtime.ensure_worker_bootstrap({}, route, self.prompt, lambda: called.append(True))
        self.assertEqual(called, [])
        self.assertEqual(route['worker_bootstrap_state'], 'prepared')

    def test_journal_save_failure_never_sends(self):
        client, route = BootstrapClient(), self.route()
        def begin():
            raise OSError('disk full')
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            with self.assertRaises(OSError):
                runtime.ensure_worker_bootstrap({}, route, self.prompt, begin)
        self.assertNotIn('thread/queue/add', [method for method, _ in client.calls])

    def test_pending_queue_proof_recovers_crash_before_local_ack(self):
        client = BootstrapClient()
        client.queue = [self.row()]
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            result = runtime.ensure_worker_bootstrap({}, self.route(worker_bootstrap_state='inflight'), self.prompt)
        self.assertEqual(result['status'], 'queued')
        self.assertNotIn('thread/queue/add', [method for method, _ in client.calls])

    def test_history_client_id_proves_admission_after_queue_is_consumed(self):
        client = BootstrapClient()
        client.history = [self.turn()]
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            result = runtime.ensure_worker_bootstrap({}, self.route(worker_bootstrap_state='inflight'), self.prompt)
        self.assertEqual(result['status'], 'delivered')
        self.assertEqual(result['turn_id'], 'turn-bootstrap')
        self.assertNotIn('thread/queue/add', [method for method, _ in client.calls])

    def test_unknown_admission_gap_is_visible_and_never_replayed(self):
        client = BootstrapClient()
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            result = runtime.ensure_worker_bootstrap({}, self.route(worker_bootstrap_state='inflight'), self.prompt,
                                                     lambda: self.fail('inflight cannot begin again'))
        self.assertEqual(result['status'], 'unknown')
        self.assertIn('uncertain', result['reason'])
        self.assertNotIn('thread/queue/add', [method for method, _ in client.calls])

    def test_reply_loss_after_persistence_reconciles_without_second_enqueue(self):
        client, route = BootstrapClient(), self.route()
        original = client.request
        def request(method, params):
            value = original(method, params)
            if method == 'thread/queue/add':
                raise ConnectionError('reply lost after persistence')
            return value
        client.request = request
        def begin():
            route['worker_bootstrap_state'] = 'inflight'
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            first = runtime.ensure_worker_bootstrap({}, route, self.prompt, begin)
            second = runtime.ensure_worker_bootstrap({}, route, self.prompt)
        self.assertEqual(first['status'], 'unknown')
        self.assertEqual(second['status'], 'queued')
        self.assertEqual(sum(method == 'thread/queue/add' for method, _ in client.calls), 1)

    def test_exact_legacy_input_can_adopt_existing_client_identity(self):
        client = BootstrapClient()
        client.history = [self.turn(identifier=LEGACY_ID)]
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            result = runtime.ensure_worker_bootstrap({}, self.route(worker_bootstrap_state='inflight',
                                                     worker_bootstrap_legacy=True), self.prompt)
        self.assertTrue(result['legacy_adopted'])
        self.assertEqual(result['client_id'], LEGACY_ID)
        self.assertEqual(result['status'], 'delivered')

    def test_ambiguous_legacy_attempt_never_adds_another_brief(self):
        client = BootstrapClient()
        client.history = [self.turn(identifier=LEGACY_ID), self.turn(identifier=CHILD)]
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            result = runtime.ensure_worker_bootstrap({}, self.route(worker_bootstrap_state='inflight',
                                                     worker_bootstrap_legacy=True), self.prompt)
        self.assertEqual(result['status'], 'unknown')
        self.assertNotIn('thread/queue/add', [method for method, _ in client.calls])

    def test_stable_identity_with_conflicting_payload_is_rejected(self):
        client = BootstrapClient()
        client.queue = [self.row(text='another task')]
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'conflicting input'):
                runtime.ensure_worker_bootstrap({}, self.route(), self.prompt)

    def test_immutable_prompt_change_fails_before_network(self):
        with patch.object(runtime, 'RuntimeClient') as client:
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'immutable journal'):
                runtime.ensure_worker_bootstrap({}, self.route(), 'changed brief')
        client.assert_not_called()

    def test_incomplete_queue_inventory_cannot_authorize_a_send(self):
        client = BootstrapClient()
        original = client.request
        client.request = lambda method, params: dict(data=[], nextCursor='more') if method == 'thread/queue/list' else original(method, params)
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'Complete worker bootstrap queue'):
                runtime.ensure_worker_bootstrap({}, self.route(), self.prompt, lambda: self.fail('must not persist'))

    def test_duplicate_native_identity_is_not_mistaken_for_one_delivery(self):
        client = BootstrapClient()
        client.queue = [self.row(), self.row()]
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'duplicate submissions'):
                runtime.ensure_worker_bootstrap({}, self.route(), self.prompt)

    def test_pending_proof_requires_a_nonempty_durable_queue_id(self):
        client = BootstrapClient()
        client.queue = [dict(self.row(), id='')]
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'durable submission ID'):
                runtime.ensure_worker_bootstrap({}, self.route(), self.prompt)

    def test_delivered_proof_requires_a_nonempty_durable_turn_id(self):
        client = BootstrapClient()
        client.history = [dict(self.turn(), id=None)]
        with patch.object(runtime, 'RuntimeClient', return_value=client):
            with self.assertRaisesRegex(runtime.RuntimeNotReady, 'durable turn ID'):
                runtime.ensure_worker_bootstrap({}, self.route(), self.prompt)


if __name__ == '__main__':
    unittest.main()
