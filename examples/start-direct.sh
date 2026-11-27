#!/usr/bin/env bash
# start-direct.sh — start llama-server directly, in the foreground, as LCI's
# child process. LCI provides LCI_BACKEND_HOST, LCI_BACKEND_PORT, LCI_RUN_ID.
#
# Tune via environment:
#   LCI_MODEL          (required) path to the GGUF model file
#   LLAMA_SERVER_BIN   llama-server binary (default: llama-server)
#   LCI_EXTRA_ARGS     extra args appended to the llama-server command line
set -euo pipefail

: "${LCI_MODEL:?set LCI_MODEL to the GGUF model path}"
: "${LCI_BACKEND_PORT:?LCI_BACKEND_PORT not set (LCI must provide it)}"

exec "${LLAMA_SERVER_BIN:-llama-server}" \
	-m "$LCI_MODEL" \
	--host "${LCI_BACKEND_HOST:-127.0.0.1}" \
	--port "$LCI_BACKEND_PORT" \
	${LCI_EXTRA_ARGS:-}
