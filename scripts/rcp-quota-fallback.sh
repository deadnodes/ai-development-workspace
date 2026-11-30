#!/bin/sh
set -eu
exec "$HOME/.local/share/release-control/provider-router-venv/bin/python" "$HOME/bin/rcp-quota-fallback.py" "$@"
