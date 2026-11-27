#!/usr/bin/env bash
# stop-direct.sh — stop the backend instance LCI started.
# LCI provides the child PID in $LCI_BACKEND_PID (also as $1 for inline
# commands) and LCI_RUN_ID. The backend runs in its own process group, so we
# signal the group: this can only ever hit the instance LCI spawned.
set -euo pipefail

pid="${LCI_BACKEND_PID:?LCI_BACKEND_PID not set (LCI must provide it)}"
kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
