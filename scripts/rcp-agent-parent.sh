#!/bin/bash
# Keep the agent outside tmux's direct-child process group. tmux resumes a
# stopped direct pane child; this parent must therefore stay alive and running.
# Usage: rcp-agent-parent.sh /absolute/path/to/agent [argument ...]
set -u

if [ "$#" -eq 0 ]; then
    echo 'usage: rcp-agent-parent.sh command [argument ...]' >&2
    exit 2
fi

child=''
forward_signal() {
    # Only our still-tracked child receives a signal. Never CONT it or signal
    # the tmux server, another process group, or a shared agent backend.
    case "$(jobs -p)" in
        "$child") [ -n "$child" ] && kill -s "$1" "$child" 2>/dev/null || : ;;
    esac
}
trap 'forward_signal HUP' HUP
trap 'forward_signal TERM' TERM
trap 'forward_signal INT' INT

# Job control gives the child its own PGID. fg sets that group as the terminal's
# foreground owner, so the agent can read the TTY normally.
set -m
"$@" &
child=$!
fg %1

# macOS /bin/bash is 3.2 and has no wait -f. With job control disabled, wait
# continues waiting after a child stop instead of returning a stopped status.
# Do not call fg again: that would resume an intentionally frozen agent.
set +m
while :; do
    wait "$child"
    result=$?
    # A handled signal can interrupt wait while the child is still alive.
    # Bash's job table, rather than a PID existence check, prevents adopting a
    # process that happens to reuse the child's PID after it was reaped.
    case "$(jobs -p)" in
        "$child") ;;
        *) exit "$result" ;;
    esac
done
