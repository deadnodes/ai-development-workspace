import datetime
import importlib.util
from pathlib import Path
import unittest
from unittest.mock import patch
from zoneinfo import ZoneInfo

SPEC=importlib.util.spec_from_file_location('probe',Path(__file__).with_name('rcp-claude-quota-probe.py'))
probe=importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(probe)


class ProbeTests(unittest.TestCase):
    def test_reset_time_schedules_reprobe_in_its_explicit_timezone(self):
        now=datetime.datetime(2026,11,30,13,30,tzinfo=ZoneInfo('Asia/Tbilisi')).timestamp()
        expected=datetime.datetime(2026,11,30,14,0,tzinfo=ZoneInfo('Asia/Tbilisi')).timestamp()
        self.assertEqual(probe.reset_candidate("You've hit your limit · resets 2pm (Asia/Tbilisi)",now),expected)

    def test_past_reset_is_not_treated_as_tomorrows_quota(self):
        now=datetime.datetime(2026,11,30,14,1,tzinfo=ZoneInfo('Asia/Tbilisi')).timestamp()
        self.assertIsNone(probe.reset_candidate('resets 2pm (Asia/Tbilisi)',now))

    def test_api_key_account_does_not_issue_readiness_request(self):
        with patch.object(probe,'command',return_value={'loggedIn':True,'authMethod':'api_key','apiProvider':'firstParty'}) as cmd:
            self.assertFalse(probe.probe({'claude_path':'/claude'})['available'])
        self.assertEqual(cmd.call_count,1)

    def test_error_containing_ready_token_is_not_success(self):
        auth=dict(loggedIn=True,authMethod='claude.ai',apiProvider='firstParty',subscriptionType='max')
        with patch.object(probe,'command',side_effect=[auth,dict(is_error=True,result='RCP_CLAUDE_READY')]):
            self.assertFalse(probe.probe({'claude_path':'/claude'})['available'])

    def test_success_requires_exact_response_and_one_no_tool_turn(self):
        auth=dict(loggedIn=True,authMethod='claude.ai',apiProvider='firstParty',subscriptionType='max')
        with patch.object(probe,'command',side_effect=[auth,dict(is_error=False,result='RCP_CLAUDE_READY')]) as cmd:
            self.assertTrue(probe.probe({'claude_path':'/claude','claude_model':'claude-opus-5-5'})['available'])
        argv=cmd.call_args_list[-1].args[0]
        self.assertEqual(argv[argv.index('--tools')+1],'')
        self.assertEqual(argv[argv.index('--max-turns')+1],'1')
        self.assertIn('--restricted',argv)
        self.assertNotIn('--bare',argv)  # Bare mode deliberately cannot read subscription auth.


if __name__=='__main__':
    unittest.main()
