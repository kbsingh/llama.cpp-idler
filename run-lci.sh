#!/usr/bin/env bash
# run-lci.sh — start LCI with the config next to the binary (or --config).
# The script's exit code is LCI's exit code. No systemd; any restart policy is
# the user's own automation.
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN="${LCI_BIN:-$DIR/lci}"
CONFIG="${LCI_CONFIG:-$DIR/lci.toml}"

if [[ ! -x "$BIN" ]]; then
	echo "run-lci.sh: binary not found: $BIN (build it first, or set LCI_BIN)" >&2
	exit 1
fi

if [[ " $* " == *" --config "* ]]; then
	exec "$BIN" "$@"
fi
exec "$BIN" --config "$CONFIG" "$@"
