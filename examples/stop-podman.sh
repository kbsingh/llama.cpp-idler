#!/usr/bin/env bash
# stop-podman.sh — stop the container instance LCI started, identified by
# LCI_RUN_ID. Falls back to signaling LCI's child process group.
set -euo pipefail

: "${LCI_RUN_ID:?LCI_RUN_ID not set (LCI must provide it)}"
podman stop "lci-backend-$LCI_RUN_ID" 2>/dev/null || true

if [[ -n "${LCI_BACKEND_PID:-}" ]]; then
	kill -TERM -- "-$LCI_BACKEND_PID" 2>/dev/null || kill -TERM "$LCI_BACKEND_PID" 2>/dev/null || true
fi
