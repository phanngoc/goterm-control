#!/usr/bin/env bash
# Run on the VPS before every deploy that touches the sandbox (and in CI on a
# Linux runner with bubblewrap). Exits non-zero if any fence leaks.
#
#   sudo -u bomclaw ./deploy/linux/verify-isolation.sh [--account NAME]
set -euo pipefail
BIN="${BOMCLAW_BIN:-/opt/bomclaw/bomclaw}"
exec "$BIN" sandbox check "$@"
