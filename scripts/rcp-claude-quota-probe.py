#!/opt/homebrew/bin/python3
"""A small, no-tools request through existing Claude subscription authentication."""
import datetime
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import time
from zoneinfo import ZoneInfo


def command(argv, timeout):
    process = subprocess.Popen(argv, cwd='/tmp', stdin=subprocess.DEVNULL,
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                               text=True, start_new_session=True)
    try:
        output, _ = process.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGTERM)
        try:
            process.communicate(timeout=3)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.communicate()
        raise RuntimeError('subscription probe timed out')
    if len(output) > 65536:
        raise RuntimeError('oversize subscription response')
    # Claude returns structured errors with a nonzero exit status too.
    return json.loads(output)


def reset_candidate(message, now):
    match = re.search(r'resets (\d{1,2})(?::(\d\d))?\s*(am|pm)\s*\(([A-Za-z_]+/[A-Za-z_/]+)\)', message, re.I)
    if not match:
        return None
    hour = int(match[1]) % 12 + (12 if match[3].lower() == 'pm' else 0)
    if not 1 <= int(match[1]) <= 12 or int(match[2] or 0) > 59:
        return None
    local = datetime.datetime.fromtimestamp(now, ZoneInfo(match[4]))
    candidate = local.replace(hour=hour, minute=int(match[2] or 0), second=0, microsecond=0)
    if candidate.timestamp() <= now:
        candidate += datetime.timedelta(days=1)
    return candidate.timestamp() if candidate.timestamp() - now < 8 * 3600 else None


def probe(config):
    now = time.time()
    auth = command([config['claude_path'], 'auth', 'status', '--json'], 10)
    if not (auth.get('loggedIn') and auth.get('authMethod') == 'claude.ai'
            and auth.get('apiProvider') == 'firstParty' and auth.get('subscriptionType')):
        return dict(available=False, observed_at=now, reason='subscription_auth_unavailable')
    expected = 'RCP_CLAUDE_READY'
    argv = [config['claude_path'], '--restricted', '--strict-mcp-config', '--mcp-config',
            '{"mcpServers":{}}', '--tools', '', '--no-session-persistence', '--system-prompt',
            'You are a subscription readiness probe. Reply exactly ' + expected + '.',
            '-p', 'Reply exactly ' + expected + '.', '--output-format', 'json', '--max-turns', '1']
    if config.get('claude_model'):
        argv += ['--model', config['claude_model']]
    result = command(argv, 35)
    available = result.get('is_error') is False and result.get('result', '').strip() == expected
    candidate = reset_candidate(result.get('result', ''), now) if not available else None
    return dict(available=available, observed_at=time.time(),
                reason='request_succeeded' if available else 'request_rejected',
                reset_candidate_at=candidate)


if __name__ == '__main__':
    try:
        config = json.loads((Path.home()/'.config/release-control/quota-fallback.json').read_text())
        print(json.dumps(probe(config)))
    except Exception as error:
        print(json.dumps(dict(available=False, observed_at=time.time(), reason=type(error).__name__)))
        sys.exit(1)
