import importlib.util
import json
from pathlib import Path
import tempfile
import types
import sys
import io
from contextlib import redirect_stdout
import unittest
from unittest.mock import patch
from unittest.mock import Mock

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
                          source_target='orch-rcp:0.0', source_pane='%1', source_session='old-claude', stage='suspended')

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
                patch.object(quota, 'run', side_effect=['101','start']), \
                patch.object(quota, 'verify_source_binding'), \
                patch.object(quota, 'executable_is', side_effect=lambda p, path: table[p]['command'] == path):
            with self.assertRaisesRegex(RuntimeError, 'children are not safely frozen'):
                quota.verify_stopped(self.route, self.config)

    def test_shell_in_replacement_pane_is_not_a_codex_route(self):
        route = dict(target='fallback:0.0', target_pane='%2', target_pid=201,
                     target_start='start', thread_id='thread')
        with patch.object(quota, 'run', side_effect=['%2', '201']), \
                patch.object(quota, 'process_table', return_value={201: {'command': '/bin/zsh'}}), \
                patch.object(quota, 'executable_is', return_value=False):
            with self.assertRaisesRegex(RuntimeError, 'not Codex'):
                quota.verify_replacement(route, self.config)

    def test_journal_atomic_and_private(self):
        path = Path(self.config['state_file'])
        quota.save(path, {'stage': 'prepared'})
        self.assertEqual(json.loads(path.read_text()), {'stage': 'prepared'})
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)


class ReturnTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.config = dict(state_file=str(Path(self.temp.name)/'routes.json'), workspace=self.temp.name,
                           tmux_path='/tmux', claude_path='/claude', codex_path='/codex', return_idle_seconds=0)
        self.route = dict(source_target='orch:0.0', source_pane='%1', source_pid=101,
                          target='codex:0.0', target_pane='%2', target_pid=201, thread_id='thread',
                          group_id='group', executor_kind='orchestrator', stage='started', created_at=0)
        self.journal = {'route': self.route}
        self.snapshot = dict(turn_id='turn1', backend_pid=301, backend_start='start', summary='latest checkpoint')
        self.runtime = types.SimpleNamespace(checkpoint=Mock(return_value=self.snapshot), retire_idle=Mock(),
                                             restore_idle=Mock(), wait_unloaded=Mock(), ensure_worker_bootstrap=Mock())
        self.module = patch.dict(sys.modules, {'rcp_codex_runtime':self.runtime})
        self.module.start()
        self.addCleanup(self.module.stop)

    def test_active_codex_is_never_interrupted_for_return(self):
        self.runtime.checkpoint.side_effect = RuntimeError('active')
        with patch.object(quota, 'verify_stopped'), patch.object(quota, 'verify_replacement'), \
                patch.object(quota.os, 'kill') as signals, patch.object(quota, 'claude_health') as health:
            self.assertIsNone(quota.maybe_return(self.route, self.config, self.journal))
        signals.assert_not_called()
        health.assert_not_called()

    def test_rejected_claude_probe_keeps_codex_running(self):
        with patch.object(quota, 'verify_stopped'), patch.object(quota, 'verify_replacement'), \
                patch.object(quota.os, 'kill') as signals, \
                patch.object(quota, 'claude_health', return_value={'available':False}):
            self.assertIsNone(quota.maybe_return(self.route, self.config, self.journal))
        signals.assert_not_called()
        self.assertEqual(self.route['stage'], 'started')

    def test_race_new_turn_never_signals_tui_or_backend(self):
        self.runtime.checkpoint.side_effect = [self.snapshot, self.snapshot, dict(self.snapshot, turn_id='newturn')]
        with patch.object(quota, 'verify_stopped'), patch.object(quota, 'verify_replacement'), \
                patch.object(quota, 'claude_health', return_value={'available':True}), \
                patch.object(quota, 'run', side_effect=['idle', 'idle', '']), \
                patch.object(quota, 'process_table', return_value={201:{}}), patch.object(quota.os, 'kill') as signals:
            self.assertIsNone(quota.maybe_return(self.route, self.config, self.journal))
        signals.assert_not_called()
        self.assertEqual(self.route['stage'], 'started')

    def test_not_unloaded_cannot_start_claude(self):
        self.route.update(stage='return_waiting_unload', return_turn_id='turn1')
        self.runtime.wait_unloaded.side_effect = RuntimeError('still loaded')
        with patch.object(quota, 'run') as commands:
            with self.assertRaisesRegex(RuntimeError, 'still loaded'):
                quota.maybe_return(self.route, self.config, self.journal)
        commands.assert_not_called()
        self.runtime.retire_idle.assert_called_once_with(self.config, self.route, 'turn1')

    def test_retirement_failure_cannot_start_claude(self):
        self.route.update(stage='return_waiting_unload', return_turn_id='turn1')
        self.runtime.retire_idle.side_effect = RuntimeError('active subscriber turn')
        with patch.object(quota, 'run') as commands:
            with self.assertRaisesRegex(RuntimeError, 'active subscriber turn'):
                quota.maybe_return(self.route, self.config, self.journal)
        self.runtime.wait_unloaded.assert_not_called()
        commands.assert_not_called()
        self.assertEqual(self.route['stage'], 'return_waiting_unload')

    def test_expired_readiness_cannot_start_claude(self):
        self.route.update(stage='return_stopped', return_turn_id='turn1', return_tmux_session='claude-return')
        with patch.object(quota, 'claude_health', return_value={'available':False}), patch.object(quota, 'run') as commands, \
                patch.object(quota.subprocess, 'run', return_value=types.SimpleNamespace(returncode=1)), \
                patch.object(quota, 'rollback_codex') as rollback:
            with self.assertRaisesRegex(RuntimeError, 'availability expired'):
                quota.maybe_return(self.route, self.config, self.journal)
        commands.assert_not_called()
        rollback.assert_called_once()

    def test_existing_claude_is_adopted_without_health_or_rollback_after_crash(self):
        self.route.update(stage='return_stopped', return_turn_id='turn1', return_tmux_session='claude-return',
                          return_session='claude-uuid')
        with patch.object(quota.subprocess, 'run', return_value=types.SimpleNamespace(returncode=0)), \
                patch.object(quota, 'run', side_effect=['%3', 'claude-return:0.0']) as commands, \
                patch.object(quota, 'returned_claude_pid', return_value=301), \
                patch.object(quota, 'process_start', return_value='start'), \
                patch.object(quota, 'verify_returned') as verify, \
                patch.object(quota, 'claude_health', side_effect=AssertionError('failed readiness must not block adoption')), \
                patch.object(quota, 'rollback_codex') as rollback:
            result = quota.maybe_return(self.route, self.config, self.journal)
        self.assertEqual(result, dict(kind='claude_code', session_ref='claude-uuid', tmux_target='claude-return:0.0'))
        self.assertEqual(self.route['stage'], 'returned')
        self.assertEqual(json.loads(Path(self.config['state_file']).read_text())['route']['return_pid'], 301)
        self.assertFalse(any('new-session' in call.args[0] for call in commands.call_args_list))
        rollback.assert_not_called()
        verify.assert_called_once()

    def test_existing_wrong_claude_identity_never_rolls_back_or_spawns(self):
        self.route.update(stage='return_stopped', return_turn_id='turn1', return_tmux_session='claude-return',
                          return_session='claude-uuid')
        with patch.object(quota.subprocess, 'run', return_value=types.SimpleNamespace(returncode=0)), \
                patch.object(quota, 'run', return_value='%3') as commands, \
                patch.object(quota, 'returned_claude_pid', return_value=None), \
                patch.object(quota.time, 'monotonic', side_effect=[0, 0, 13]), \
                patch.object(quota.time, 'sleep'), patch.object(quota, 'claude_health') as health, \
                patch.object(quota, 'rollback_codex') as rollback:
            with self.assertRaisesRegex(RuntimeError, 'identity not ready'):
                quota.maybe_return(self.route, self.config, self.journal)
        health.assert_not_called()
        rollback.assert_not_called()
        self.assertEqual(self.route['stage'], 'return_stopped')
        self.assertFalse(any('new-session' in call.args[0] for call in commands.call_args_list))

    def test_completed_route_resolves_old_codex_to_claude_without_transition(self):
        self.route.update(stage='returned', return_session='claude-id', return_target='claude:0.0', return_pane='%3')
        req=dict(kind='codex', tmux_target='codex:0.0', pane_id='%2', route_only=True)
        with patch.object(quota, 'verify_returned'), patch.object(quota, 'maybe_return') as switch:
            self.assertEqual(quota.handoff(req,self.config,self.journal),
                             dict(kind='claude_code',session_ref='claude-id',tmux_target='claude:0.0'))
        switch.assert_not_called()

    def test_return_disallowed_does_not_run_transition(self):
        req=dict(kind='codex',tmux_target='codex:0.0',pane_id='%2',allowed_kinds=['codex'])
        with patch.object(quota, 'verify_stopped'), patch.object(quota, 'verify_replacement'), \
                patch.object(quota,'quota',return_value={'available':True}),patch.object(quota,'maybe_return') as switch:
            self.assertEqual(quota.handoff(req,self.config,self.journal)['kind'],'codex')
        switch.assert_not_called()

    def test_route_cycle_is_rejected(self):
        self.route.update(stage='superseded',successor_key='route')
        with self.assertRaisesRegex(RuntimeError, 'route cycle'):
            quota.resolve_route(dict(tmux_target='codex:0.0',pane_id='%2'),self.journal)

    def test_recreated_source_name_does_not_adopt_old_route(self):
        req=dict(tmux_target='orch:0.0',pane_id='%999',session_ref='new-session')
        with self.assertRaisesRegex(RuntimeError, 'pane or session changed'):
            quota.resolve_route(req,self.journal)

    def test_same_pane_with_different_registered_session_is_rejected(self):
        req=dict(tmux_target='codex:0.0',pane_id='%2',session_ref='other-thread')
        with self.assertRaisesRegex(RuntimeError, 'pane or session changed'):
            quota.resolve_route(req,self.journal)

    def test_rollback_refuses_any_existing_claude_session(self):
        self.route['return_tmux_session']='claude-return'
        with patch.object(quota.subprocess,'run',return_value=types.SimpleNamespace(returncode=0)), \
                patch.object(quota,'run') as command:
            with self.assertRaisesRegex(RuntimeError,'rollback forbidden'):
                quota.rollback_codex(self.route,self.config,self.journal)
        command.assert_not_called()

    def test_worker_uuid_is_durable_before_launch_and_prompt(self):
        path=Path(self.temp.name)/'brief.md'
        path.write_text('smoke')
        self.config.update(node_path='/node',probe_path='/probe',plugin_root='/plugin')
        thread='11111111-1111-4111-8111-111111111111'
        calls=[]
        def command(argv,**kwargs):
            calls.append(argv)
            if argv[0]=='/node':return json.dumps({'threadId':thread})
            if 'new-session' in argv:
                saved=json.loads(Path(self.config['state_file']).read_text())
                row=next(iter(saved.values()))
                self.assertEqual(row['stage'],'worker_prepared')
                self.assertEqual(row['thread_id'],thread)
                self.assertEqual(argv[-3:],['/codex','resume',thread])
                return '%99'
            if argv[-1]=='#{pane_pid}':return '501'
            if argv[0]=='/usr/bin/env':return 'start'
            raise AssertionError(argv)
        def enqueue(config, route, prompt, begin):
            row=next(iter(json.loads(Path(config['state_file']).read_text()).values()))
            self.assertEqual(row['stage'], 'started')
            self.assertEqual(row['worker_bootstrap_state'], 'prepared')
            self.assertEqual(row['worker_bootstrap_prompt'], prompt)
            begin()
            row=next(iter(json.loads(Path(config['state_file']).read_text()).values()))
            self.assertEqual(row['worker_bootstrap_state'], 'inflight')
            self.assertEqual(row['worker_bootstrap_id'], route['worker_bootstrap_id'])
            return {'status': 'queued'}
        self.runtime.ensure_worker_bootstrap.side_effect=enqueue
        journal={}
        with patch.object(quota,'quota',return_value={'available':True}), \
                patch.object(quota.subprocess,'run',return_value=types.SimpleNamespace(returncode=1)), \
                patch.object(quota,'verify_replacement'),patch.object(quota,'run',side_effect=command):
            result=quota.launch_codex_worker('w-smoke',str(path),self.config,journal)
            self.assertEqual(result['session_ref'],thread)
            before=len(calls)
            quota.launch_codex_worker('w-smoke',str(path),self.config,journal,reconcile=True)
            self.assertEqual(len(calls),before)  # No second thread, prompt or process on retry.
        self.runtime.ensure_worker_bootstrap.assert_called_once()

    def existing_worker(self):
        path=Path(self.temp.name)/'brief.md'
        path.write_text('smoke')
        target='w-smoke:0.0'
        row=dict(self.route, source_target=target, target=target, native_codex=True, brief_path=str(path))
        key=quota.hashlib.sha256(target.encode()).hexdigest()[:12]
        return path, row, {key: row}

    def test_worker_bootstrap_setup_failure_retries_same_pending_message(self):
        path, row, journal=self.existing_worker()
        self.runtime.ensure_worker_bootstrap.side_effect=RuntimeError('socket unavailable before send')
        with patch.object(quota, 'verify_replacement'), patch.object(quota, 'run') as commands:
            with self.assertRaisesRegex(RuntimeError, 'socket unavailable'):
                quota.launch_codex_worker('w-smoke', str(path), self.config, journal)
            identifier=row['worker_bootstrap_id']
            self.assertEqual(row['worker_bootstrap_state'], 'prepared')
            def recover(config, route, prompt, begin):
                self.assertEqual(route['worker_bootstrap_id'], identifier)
                begin()
                return {'status': 'queued'}
            self.runtime.ensure_worker_bootstrap.side_effect=recover
            quota.launch_codex_worker('w-smoke', str(path), self.config, journal, reconcile=True)
        self.assertEqual(row['worker_bootstrap_state'], 'queued')
        commands.assert_not_called()

    def test_worker_lost_enqueue_ack_reconciles_without_replacing_actor(self):
        path, row, journal=self.existing_worker()
        def lose_ack(config, route, prompt, begin):
            begin()
            raise TimeoutError('ack lost after possible write')
        self.runtime.ensure_worker_bootstrap.side_effect=lose_ack
        with patch.object(quota, 'verify_replacement'), patch.object(quota, 'run') as commands:
            with self.assertRaises(TimeoutError):
                quota.launch_codex_worker('w-smoke', str(path), self.config, journal)
            identifier=row['worker_bootstrap_id']
            self.assertEqual(row['worker_bootstrap_state'], 'inflight')
            self.runtime.ensure_worker_bootstrap.side_effect=None
            self.runtime.ensure_worker_bootstrap.return_value={'status': 'delivered', 'client_id': identifier}
            quota.launch_codex_worker('w-smoke', str(path), self.config, journal, reconcile=True)
        self.assertEqual(row['worker_bootstrap_state'], 'delivered')
        self.assertEqual(row['worker_bootstrap_id'], identifier)
        commands.assert_not_called()

    def test_uncertain_bootstrap_never_reports_worker_ready_or_blindly_retries(self):
        path, row, journal=self.existing_worker()
        def uncertain(config, route, prompt, begin):
            if route['worker_bootstrap_state']=='prepared':
                begin()
            return {'status': 'unknown'}
        self.runtime.ensure_worker_bootstrap.side_effect=uncertain
        with patch.object(quota, 'verify_replacement'), patch.object(quota, 'run') as commands:
            for _ in range(2):
                with self.assertRaisesRegex(RuntimeError, 'delivery is pending'):
                    quota.launch_codex_worker('w-smoke', str(path), self.config, journal, reconcile=True)
        self.assertEqual(row['worker_bootstrap_state'], 'unknown')
        commands.assert_not_called()

    def test_maintenance_failure_is_bounded_and_fair(self):
        config_path=Path(self.temp.name)/'config.json'
        config_path.write_text(json.dumps(self.config))
        journal={str(i):dict(self.route,source_target=f'w-{i}:0.0',executor_kind='worker') for i in range(3)}
        Path(self.config['state_file']).write_text(json.dumps(journal))
        seen=[]
        def fail(route,*args):
            seen.append(route['source_target'])
            raise RuntimeError('still loaded')
        with patch.object(quota,'CONFIG',config_path), patch.object(sys,'argv',['router','--maintain-workers']), \
                patch.object(quota,'maybe_return',side_effect=fail), redirect_stdout(io.StringIO()):
            quota.main()
            quota.main()
        self.assertEqual(seen,['w-0:0.0','w-1:0.0'])

    def test_pending_successor_retries_using_its_own_source(self):
        parent=dict(self.route,stage='superseded',successor_key='next')
        child=dict(self.route,stage='suspended',source_target='newclaude:0.0',source_pane='%3',source_session='claude-new')
        request=dict(kind='codex',tmux_target='codex:0.0',pane_id='%2',session_ref='thread')
        with patch.object(quota,'forward_handoff',return_value={'kind':'codex'}) as forward:
            quota.handoff(request,self.config,{'parent':parent,'next':child})
        actual=forward.call_args.args[0]
        self.assertEqual((actual['tmux_target'],actual['pane_id'],actual['session_ref']),
                         ('newclaude:0.0','%3','claude-new'))

    def test_rollback_respawn_never_forces_a_live_pane_and_is_durable(self):
        self.route.update(stage='return_stopped',return_tmux_session='claude-return',return_turn_id='turn1',cwd=self.temp.name)
        commands=[]
        def command(argv,**kwargs):
            commands.append(argv)
            if argv[-1]=='#{pane_id}':return '%2'
            if argv[-1]=='#{pane_dead}':return '1'
            if argv[1]=='respawn-pane':
                self.assertNotIn('-k',argv)
                row=json.loads(Path(self.config['state_file']).read_text())['route']
                self.assertEqual(row['stage'],'rollback_prepared')
                self.runtime.restore_idle.assert_called_once_with(self.config,self.route,'turn1')
                return ''
            if argv[-1]=='#{pane_pid}':return '999'
            if argv[0]=='/usr/bin/env':return 'new-start'
            raise AssertionError(argv)
        with patch.object(quota.subprocess,'run',return_value=types.SimpleNamespace(returncode=1)), \
                patch.object(quota,'run',side_effect=command),patch.object(quota,'verify_replacement'):
            quota.rollback_codex(self.route,self.config,self.journal)
        self.assertEqual(self.route['stage'],'started')
        self.assertEqual(self.route['target_pid'],999)

    def test_process_birth_fingerprint_has_explicit_c_locale_and_utc(self):
        with patch.object(quota,'run',return_value='canonical') as run:
            self.assertEqual(quota.process_start(201),'canonical')
        args=run.call_args.args[0]
        self.assertIn('LC_ALL=C',args)
        self.assertIn('TZ=UTC',args)

    def test_rollback_restore_failure_never_spawns_a_new_actor(self):
        self.route.update(stage='return_stopped', return_tmux_session='claude-return', return_turn_id='turn1')
        self.runtime.restore_idle.side_effect = RuntimeError('checkpoint changed')
        with patch.object(quota.subprocess, 'run', return_value=types.SimpleNamespace(returncode=1)), \
                patch.object(quota, 'run', side_effect=['%2', '1']) as commands:
            with self.assertRaisesRegex(RuntimeError, 'checkpoint changed'):
                quota.rollback_codex(self.route, self.config, self.journal)
        self.assertFalse(any('respawn-pane' in call.args[0] for call in commands.call_args_list))
        self.assertEqual(self.route['stage'], 'rollback_prepared')

    def test_repeated_quota_footers_never_postpone_recovery_probe(self):
        path=Path(self.config['state_file']).with_name('claude-quota-health.json')
        quota.save(path,dict(available=False,next_probe_at=1100,reset_candidate_at=1090))
        with patch.object(quota.time,'time',return_value=1080):quota.remember_claude_blocked(self.config)
        self.assertEqual(json.loads(path.read_text())['next_probe_at'],1100)
        with patch.object(quota.time,'time',return_value=1200):quota.remember_claude_blocked(self.config)
        self.assertEqual(json.loads(path.read_text())['next_probe_at'],1100)

    def test_wrapped_claude_identity_uses_uuid_child_not_pane_parent(self):
        home=Path(self.temp.name)
        directory=home/'.claude/sessions';directory.mkdir(parents=True)
        session='11111111-1111-4111-8111-111111111111'
        (directory/'201.json').write_text(json.dumps(dict(pid=201,sessionId=session,tmux='claude:@1.%3')))
        table={100:dict(ppid=1),201:dict(ppid=100),202:dict(ppid=201)}
        with patch.object(quota,'HOME',home),patch.object(quota,'run',return_value='100'), \
                patch.object(quota,'process_table',return_value=table), \
                patch.object(quota,'executable_is',side_effect=lambda pid,path:pid==201):
            self.assertEqual(quota.returned_claude_pid(self.config,'%3',session),201)
            self.assertIsNone(quota.returned_claude_pid(self.config,'%3','other-session'))




class ForwardCreationRecoveryTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.config = dict(state_file=str(Path(self.temp.name)/'routes.json'),
                           tmux_path='/tmux', codex_path='/codex')
        self.request = dict(kind='claude_code', tmux_target='orch:0.0', pane_id='%1')
        self.key = quota.hashlib.sha256(b'orch:0.0').hexdigest()[:12]
        self.target = 'rcp-codex-'+self.key+':0.0'
        self.route = dict(source_target='orch:0.0', source_pane='%1', source_session='claude',
                          stage='imported', thread_id='00000000-0000-4000-8000-000000000001', cwd=self.temp.name)
        self.journal = {self.key:self.route}
        self.exists = False
        self.created = 0
        self.fail_ack = False

    def command(self, argv, **kwargs):
        if 'new-session' in argv:
            row = json.loads(Path(self.config['state_file']).read_text())[self.key]
            self.assertEqual(row['stage'], 'replacement_prepared')
            self.assertEqual(row['replacement_session'], self.target.split(':')[0])
            self.assertEqual(row['thread_id'], self.route['thread_id'])
            self.created += 1
            self.exists = True
            if self.fail_ack:
                raise TimeoutError('lost tmux acknowledgement')
            return '%2'
        if 'list-panes' in argv:
            return self.target+'|%2'
        if argv[-1]=='#{pane_pid}':
            return '201'
        raise AssertionError(argv)

    def context(self):
        from contextlib import ExitStack
        stack=ExitStack()
        stack.enter_context(patch.object(quota, 'run', side_effect=self.command))
        stack.enter_context(patch.object(quota.subprocess, 'run', side_effect=lambda *a,**k:types.SimpleNamespace(returncode=0 if self.exists else 1)))
        stack.enter_context(patch.object(quota, 'process_start', return_value='UTC birth'))
        stack.enter_context(patch.object(quota, 'verify_stopped'))
        stack.enter_context(patch.object(quota, 'verify_replacement'))
        return stack

    def test_lost_creation_ack_recovers_durable_intent_without_second_process(self):
        self.fail_ack=True
        with self.context(), patch.object(quota, 'quota', return_value={'available':True}):
            with self.assertRaises(TimeoutError):
                quota.forward_handoff(self.request, self.config, self.journal)
        self.journal=json.loads(Path(self.config['state_file']).read_text())
        self.route=self.journal[self.key]
        self.assertNotIn('target_pid', self.route)
        with self.context(), patch.object(quota, 'quota', side_effect=AssertionError('adoption must not need quota')):
            result=quota.handoff(self.request, self.config, self.journal)
        self.assertEqual(result['tmux_target'], self.target)
        self.assertEqual(self.route['stage'], 'started')
        self.assertEqual(self.created,1)

    def test_legacy_imported_route_adopts_exact_existing_replacement(self):
        self.exists=True
        with self.context(), patch.object(quota, 'quota', side_effect=AssertionError('health')):
            quota.forward_handoff(self.request, self.config, self.journal)
        self.assertEqual(self.created,0)
        self.assertEqual(self.route['target_pid'],201)

    def test_failed_new_start_stays_retryable_without_identity(self):
        with self.context(), patch.object(quota, 'quota', return_value={'available':False}):
            with self.assertRaisesRegex(RuntimeError,'before replacement start'):
                quota.forward_handoff(self.request, self.config, self.journal)
        self.assertEqual(self.route['stage'],'replacement_prepared')
        self.assertNotIn('target_pid',self.route)
        self.assertEqual(self.created,0)

    def test_existing_wrong_process_never_becomes_started(self):
        self.exists=True
        with self.context(), patch.object(quota, 'verify_replacement', side_effect=RuntimeError('not Codex')), \
                patch.object(quota.time,'monotonic',side_effect=[0,6]):
            with self.assertRaisesRegex(RuntimeError,'not Codex'):
                quota.forward_handoff(self.request,self.config,self.journal)
        self.assertEqual(self.route['stage'],'replacement_prepared')
        self.assertNotIn('target_pid',self.route)
        self.assertEqual(self.created,0)

    def test_ambiguous_panes_fail_without_adopting_or_starting(self):
        self.exists=True
        with self.context(), patch.object(quota,'run',return_value=self.target+'|%2\n'+self.target+'|%3'):
            with self.assertRaisesRegex(RuntimeError,'unexpected panes'):
                quota.forward_handoff(self.request,self.config,self.journal)
        self.assertNotIn('target_pid',self.route)
        self.assertEqual(self.created,0)

    def test_maintenance_recovers_imported_route_instead_of_skipping_it(self):
        with patch.object(quota,'forward_handoff',return_value={'kind':'codex'}) as recover, \
                patch.object(quota,'maybe_return') as reverse:
            self.assertEqual(quota.maintain_route(self.route,self.config,self.journal,['codex','claude_code']),{'kind':'codex'})
        recover.assert_called_once()
        reverse.assert_not_called()

    def test_changed_creation_intent_fails_closed(self):
        self.route['replacement_session']='different'
        with self.context():
            with self.assertRaisesRegex(RuntimeError,'intent changed'):
                quota.forward_handoff(self.request,self.config,self.journal)
        self.assertEqual(self.created,0)

    def test_maintenance_cannot_recover_disallowed_codex(self):
        with patch.object(quota,'forward_handoff') as recover:
            with self.assertRaisesRegex(RuntimeError,'not allowed'):
                quota.maintain_route(self.route,self.config,self.journal,['claude_code'])
        recover.assert_not_called()

    def test_wake_cannot_recover_disallowed_codex(self):
        self.request['allowed_kinds']=['claude_code']
        with patch.object(quota,'forward_handoff') as recover:
            with self.assertRaisesRegex(RuntimeError,'not allowed'):
                quota.handoff(self.request,self.config,self.journal)
        recover.assert_not_called()

    def test_nonzero_tmux_indices_are_discovered_and_verified(self):
        self.exists=True
        self.target=self.target.replace(':0.0',':1.2')
        with self.context():
            quota.forward_handoff(self.request,self.config,self.journal)
        self.assertEqual(self.route['target'],self.target)
        self.assertEqual(self.created,0)

if __name__ == '__main__':
    unittest.main()
