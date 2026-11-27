#!/usr/bin/env bash
# start-podman.sh — run llama-server inside a podman container, attached
# (foreground) so LCI owns the lifecycle; podman's default sig-proxy forwards
# signals into the container. The container is named after LCI_RUN_ID so the
# matching stop script stops exactly this instance.
#
# The container listens on 8080 inside and is published to LCI_BACKEND_PORT
# on 127.0.0.1 of the host (LCI and the backend share the host network via
# the published port).
#
# Tune via environment:
#   LCI_IMAGE      (required) e.g. ghcr.io/ggml-org/llama.cpp:server
#   LCI_MODEL_DIR  (required) host directory containing the GGUF, mounted at /models:ro
#   LCI_MODEL      (required) model file name inside LCI_MODEL_DIR
#   LCI_EXTRA_ARGS extra args for llama-server inside the container
set -euo pipefail

: "${LCI_IMAGE:?set LCI_IMAGE, e.g. ghcr.io/ggml-org/llama.cpp:server}"
: "${LCI_MODEL_DIR:?set LCI_MODEL_DIR to the host dir containing the model}"
: "${LCI_MODEL:?set LCI_MODEL to the model file name}"
: "${LCI_BACKEND_PORT:?LCI_BACKEND_PORT not set (LCI must provide it)}"
: "${LCI_RUN_ID:?LCI_RUN_ID not set (LCI must provide it)}"

exec podman run --rm --name "lci-backend-$LCI_RUN_ID" \
	-p "127.0.0.1:${LCI_BACKEND_PORT}:8080" \
	-v "${LCI_MODEL_DIR}:/models:ro" \
	"$LCI_IMAGE" \
	-m "/models/$LCI_MODEL" --host 0.0.0.0 --port 8080 ${LCI_EXTRA_ARGS:-}
