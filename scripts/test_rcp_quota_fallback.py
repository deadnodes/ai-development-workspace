import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

SPEC = importlib.util.spec_from_file_location('quota', Path(__file__).with_name('rcp-quota-fallback.py'))
quota = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(quota)


class HandoffTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.config = dict(state_file=str(Path(self.temp.name) / 'routes.json'),
                           tmux_path='/tmux', claude_path='/claude', codex_path='/codex',
                           safe_mcp_commands=['/mcp'])
        self.request = dict(kind='claude_code', tmux_target='orch-rcp:0.0', pane_id='%1', quota_blocked=False)
        self.route = dict(source_pid=101, source_pgid=101, source_start='start',
                          source_target='orch-rcp:0.0', source_pane='%1', stage='suspended')

    def test_healthy_source_does_not_probe_or_freeze(self):
        with patch.object(quota, 'quota') as probe, patch.object(quota.os, 'killpg') as stop:
            self.assertEqual(quota.handoff(self.request, self.config, {}), {})
        probe.assert_not_called()
        stop.assert_not_called()

    def test_exhausted_codex_does_not_stop_claude(self):
        self.request['quota_blocked'] = True
        with patch.object(quota, 'run', return_value='⚠ Usage limit reached'), \
                patch.object(quota, 'quota', return_value={'available': False}), \
                patch.object(quota.os, 'killpg') as stop:
            with self.assertRaisesRegex(RuntimeError, 'Codex subscription unavailable'):
                quota.handoff(self.request, self.config, {})
        stop.assert_not_called()

    def test_alias_cannot_start_second_writer_for_same_source_pane(self):
        self.request['tmux_target'] = 'orch-rcp:00.0'
        with patch.object(quota.os, 'killpg') as stop:
            with self.assertRaisesRegex(RuntimeError, 'already has a route'):
                quota.handoff(self.request, self.config, {'original': self.route})
        stop.assert_not_called()

    def test_suspended_retry_requires_quota_before_import(self):
        key = quota.hashlib.sha256(self.request['tmux_target'].encode()).hexdigest()[:12]
        with patch.object(quota, 'verify_stopped'), \
                patch.object(quota, 'quota', return_value={'available': False}), \
                patch.object(quota, 'run') as command:
            with self.assertRaisesRegex(RuntimeError, 'before import/start'):
                quota.handoff(self.request, self.config, {key: self.route})
        command.assert_not_called()

    def test_new_child_after_freeze_blocks_handoff(self):
        table = {101: dict(pid=101, ppid=1, pgid=101, status='T', command='/claude'),
                 102: dict(pid=102, ppid=101, pgid=102, status='S', command='/test-runner')}
        with patch.object(quota, 'process_table', return_value=table), \
                patch.object(quota, 'run', return_value='start'):
            with self.assertRaisesRegex(RuntimeError, 'children are not safely frozen'):
                quota.verify_stopped(self.route, self.config)

    def test_shell_in_replacement_pane_is_not_a_codex_route(self):
        route = dict(target='fallback:0.0', target_pane='%2', target_pid=201,
                     target_start='start', thread_id='thread')
        with patch.object(quota, 'run', side_effect=['%2', '201']), \
                patch.object(quota, 'process_table', return_value={201: {'command': '/bin/zsh'}}):
            with self.assertRaisesRegex(RuntimeError, 'not Codex'):
                quota.verify_replacement(route, self.config)

    def test_journal_atomic_and_private(self):
        path = Path(self.config['state_file'])
        quota.save(path, {'stage': 'prepared'})
        self.assertEqual(json.loads(path.read_text()), {'stage': 'prepared'})
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)


if __name__ == '__main__':
    unittest.main()
