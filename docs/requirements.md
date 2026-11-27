# LCI Requirements (settled)

This document is the **behavioral contract** — what LCI does and the external
interfaces it exposes. It is the source of truth for behavior:
`docs/architecture.md` describes how the Go implementation realizes it;
`tasks/` breaks the work into milestones. If code ever conflicts with this
document, this document wins — change the document first, then the code.

Implementation mechanics (buffer sizes, syscalls, locking strategy, package
layout) deliberately do **not** appear here; they live in
`docs/architecture.md`.

## Overview

LCI (llama-cpp-idler) is a single-binary, raw-TCP pass-through proxy in front
of one llama.cpp server on the same host. It shuts the backend down after a
traffic-free idle period and cold-starts it on demand, holding inbound
connections until the backend is genuinely ready. Clients see only a delay on
the first request after an idle shutdown.

### Definitions
- **Held connection**: an inbound client connection accepted while the
  backend is not ready; it is not yet connected upstream.
- **Ready**: the backend answers `GET http://backend_host:backend_port` +
  `readiness_path` with `readiness_status`. A merely open TCP port is not
  ready.
- **Cold start**: the whole start-and-hold episode from first inbound
  connection to backend ready.

## Functional requirements

### Proxying
- **REQ-1** LCI listens on `listen_ip:listen_port` and forwards every byte
  transparently to `backend_host:backend_port` (default `127.0.0.1`). Bytes
  are relayed as they arrive; a full request or response is never held in
  memory.
- **REQ-2** The single exception to byte transparency: if the backend cannot
  be started after all retries, LCI sends one synthesized HTTP response on
  each held client connection (exact bytes in §External interfaces). Nothing
  else is ever synthesized or parsed.
- **REQ-3** At most `max_concurrent_backend` (default 4) connections are
  forwarded to the backend at once. Further inbound connections are held and
  released strictly FIFO as slots free — no reordering.
- **REQ-4** Half-close is propagated: when one side of a proxied connection
  closes its write side, the peer's write side is closed too, so the other
  endpoint observes end-of-stream.

### Idle shutdown
- **REQ-5** While the backend is up, a single idle timer runs. **Any traffic
  in either direction on any proxied connection resets it.** Default
  `idle_timeout_sec = 2700` (45 min). LCI's own internal checks against the
  backend must not reset it.
- **REQ-6** When the timer fires: LCI stops forwarding new work upstream,
  **closes all open client connections** (no draining), stops the backend via
  `stop_command`, and returns to listening with the backend down. LCI itself
  keeps running.

### Cold start
- **REQ-7** When a client connection arrives and the backend is down, LCI
  starts it via `start_command` and holds the connection. Only one start
  episode runs at a time; concurrent arrivals join the hold queue.
- **REQ-8** Readiness is determined per the definition above, polled every
  `readiness_poll_sec` (default 2s), for at most `readiness_timeout_sec`
  (default 180s) per attempt.
- **REQ-9** A held connection is released only when the backend is ready. A
  held connection older than `max_hold_sec` (default 1200) receives the 503
  response and is closed.
- **REQ-10** A held client that disconnects while waiting is dropped and is
  never forwarded to a dead socket.

### Start/stop scripts (external contract)
- **REQ-11** `start_command` is executed as a child of LCI, stays in the
  foreground for the lifetime of the backend, and inherits LCI's environment
  plus:
  - `LCI_BACKEND_HOST`, `LCI_BACKEND_PORT` — where the backend must listen
  - `LCI_RUN_ID` — unique ID for this launch (use it, e.g., as the podman
    container name, so the right instance can be stopped later)
  The backend's stdout/stderr appear in LCI's log output, marked as backend
  output.
- **REQ-12** `stop_command` is run as `sh -c "<stop_command>" lci-stop <pid>`:
  the backend child's PID is `$1` for inline shell commands, and always in
  env `LCI_BACKEND_PID` (same value) plus `LCI_RUN_ID` — script files (which
  run as a new process and don't inherit `$1`) must read the env vars. It
  must stop only the instance LCI started. LCI guarantees the instance it
  started is terminated even if `stop_command` is missing, fails, or exits
  non-zero.
- **REQ-13** Examples must be provided for both supported cases: direct
  (`exec llama-server ...`) and podman
  (`podman run --rm --name "lci-backend-$LCI_RUN_ID" -p 127.0.0.1:"$LCI_BACKEND_PORT":8080 ...`).

### Failure handling
- **REQ-14** A failed start attempt (readiness timeout, or the backend process
  exiting during startup) is retried with a time-based backoff: 5 attempts
  total with gaps 10s, 30s, 60s, 60s, 120s between attempts (all configurable).
  `max_hold_sec` (default 1200) is sized to cover the full ladder.
- **REQ-15** If the backend crashes while up, LCI cleans up and restarts it
  via the same retry ladder; a crash consumes from the same ladder.
- **REQ-16** If all attempts fail: LCI sends the 503 response to every held
  client, cleans up, and **exits with code 3**. (LCI runs via `run-lci.sh`,
  not systemd; a non-zero exit simply stops the script and the user handles
  the code.)

### Fresh start
- **REQ-17** LCI assumes a cold environment. Before serving, it verifies that
  `listen_ip:listen_port` is bindable **and** that nothing is listening on
  `backend_host:backend_port`. If either is already taken, LCI logs a clear
  error and exits with code 2. LCI never adopts or kills pre-existing
  processes.

### Signals
- **REQ-18** On SIGTERM/SIGINT: close client connections, stop the backend via
  the stop sequence if it is up, exit 0.

## External interfaces

### Configuration
TOML, single file. Default location: `lci.toml` in the same directory as the
LCI binary; override with `--config PATH`. **No live reload** — any config
change requires a restart.

| Key | Default | Meaning |
|---|---|---|
| `listen_ip` | `127.0.0.1` | Interface LCI listens on |
| `listen_port` | (required) | Port LCI listens on |
| `backend_host` | `127.0.0.1` | Where llama.cpp listens (same host only) |
| `backend_port` | (required) | Port llama.cpp listens on |
| `start_command` | (required) | Command that starts the backend (foreground) |
| `stop_command` | (optional) | Command that stops the backend; PID in `$1` |
| `idle_timeout_sec` | `2700` | Traffic-free period before backend shutdown |
| `readiness_path` | `/health` | HTTP path polled for readiness |
| `readiness_status` | `200` | Expected HTTP status for readiness |
| `readiness_poll_sec` | `2` | Poll interval during startup |
| `readiness_timeout_sec` | `180` | Per-attempt readiness timeout |
| `max_hold_sec` | `1200` | Max time a client connection is held during cold start |
| `max_concurrent_backend` | `4` | Max simultaneous connections forwarded to the backend |
| `start_attempts` | `5` | Number of start attempts |
| `start_retry_gaps_sec` | `[10, 30, 60, 60, 120]` | Gaps between attempts |
| `log_level` | `info` | `debug` / `info` / `warn` / `error` |

Unknown keys, wrong types, or missing required keys → clear error, exit 1.

### 503 response (exact)
On total backend-start failure or hold-cap expiry, held clients receive:
```
HTTP/1.1 503 Service Unavailable\r\n
Content-Type: text/plain\r\n
Retry-After: 30\r\n
Connection: close\r\n
Content-Length: <n>\r\n
\r\n
<body>
```
followed by connection close.

### Exit codes
| Code | Meaning |
|---|---|
| 0 | Clean shutdown via SIGTERM/SIGINT |
| 1 | Usage or configuration error |
| 2 | Required port already in use (fresh-start violation) |
| 3 | Backend failed to start after all retries |

### Logging
stderr only (journal-friendly), one event per line, level filtered by
`log_level`. Lifecycle events (listen, start attempt, ready with cold-start
duration, idle shutdown, stop, 503, exit) must be logged with timings. Backend
output is included, marked as such.

## Platform & packaging
- Linux only; targets Fedora 44/45 and RHEL 9/10.
- Go, single static binary (`CGO_ENABLED=0`), built for `linux/amd64` and
  `linux/arm64`. No RPM/deb packaging in v1.
- Launched via `run-lci.sh` (bash). No systemd unit in v1; further automation
  is the user's.

## Nongoals (explicit)
- Multi-host / remote backends (LCI and llama.cpp always share a host)
- Authentication, TLS, access control of any kind (user's firewall / llama.cpp
  API keys)
- Draining of in-flight requests at shutdown (connections are closed)
- Metrics/health endpoint on LCI itself
- Live config reload
- Anything beyond one backend instance
