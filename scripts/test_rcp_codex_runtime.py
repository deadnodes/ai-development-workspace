import unittest
from unittest.mock import patch
import rcp_codex_runtime as runtime

THREAD = '01a22bae-8275-7c90-b918-12f527c38e59'
CHILD = '01a22bb3-6620-7712-8b9b-7fbbdc993628'


class FakeClient:
    def __init__(self, status='idle', terminals=None, children=False, turn='turn-1', other=False):
        self.status = status
        self.terminals = terminals or []
        self.children = children
        self.turn = turn
        self.other = other
        self.closed = False
        self.identity = dict(pid=100, start='start')
        self.calls = []

    def request(self, method, params):
        self.calls.append(method)
        if method == 'thread/read':
            identifier = params['threadId']
            return dict(thread=dict(id=identifier, status=dict(type=self.status),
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


if __name__ == '__main__':
    unittest.main()
