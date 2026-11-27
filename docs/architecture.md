# LCI Architecture

Internal design of the Go implementation. Behavior and external contracts are
defined in `docs/requirements.md` (REQ-1..18) — this document only describes
**how** they are realized. If the two ever disagree, requirements wins.

## Principles
1. **Thin**: raw TCP relay, zero buffering, no HTTP parsing except the single
   503 failure response.
2. **Robust over clever**: explicit state machine, single-flight locking,
   bounded queues and timers everywhere; no panics on the hot path; every
   socket and process error handled.
3. **Observable**: every lifecycle transition logged to stderr with timings.
4. **Single host, single backend**: no multi-host, no pooling.

## Module layout
```
cmd/lci/main.go          entrypoint: flags, config, logger, server, signals
internal/
  config/                TOML load + strict validation (exit 1 on error)
  log/                   leveled key=value stderr logger
  server/                the proxy server (owns everything below)
    listener.go          TCP accept loop on listen_ip:listen_port
    fsm.go               backend state machine + single-flight lock
    backend.go           process spawn, crash watcher, stop sequence
    readiness.go         internal HTTP prober for /health
    queue.go             FIFO hold queue + slot semaphore
    timer.go             idle timer (atomic last-activity)
    session.go           per-connection bidirectional copy
  testutil/ (or test/)   mock backend + fake start/stop scripts for tests
```

## Components

```
cmd/lci
 └── internal/server
      ├── listener      accept loop; hands each conn to the queue
      ├── fsm           backend FSM (DOWN→STARTING→READY→STOPPING) + lock
      ├── backend       spawns start_command, Wait() watcher, stop seq.
      ├── readiness     polls GET /health with its own http.Client
      ├── queue         FIFO of held conns + slot semaphore (4)
      ├── timer         idle timer over atomic last-activity ts
      └── session       goroutine pair per proxied conn (copy loop)
```

Dependency direction: `listener` → `queue`/`fsm`; `fsm` → `backend` +
`readiness`; `queue` → `session`; `timer` → `fsm`. `config` and `log` are
leaf packages used by all.

## Backend state machine

| State | Meaning | Transitions |
|---|---|---|
| DOWN | no backend process | inbound conn → STARTING (single-flight) |
| STARTING | start_command child running, probing | ready → READY · attempt failed → wait gap, retry (ladder) · ladder exhausted → 503 to held, exit 3 |
| READY | proxying; idle timer armed | idle timer fires → STOPPING · child exit (crash) → cleanup, consume ladder attempt → STARTING (or exit 3 if exhausted) · signal → STOPPING |
| STOPPING | closing client conns, running stop_command | done → DOWN (LCI keeps listening) |

Race rule: the idle timer firing and a new inbound connection arriving are
serialized through one mutex / single-flight lock — a connection that arrives
before shutdown commits joins the hold queue and triggers a fresh start; one
that arrives after is closed.

## Key flows

### Cold-start flow
1. Client connects → accepted → backend DOWN → enqueue + trigger STARTING.
2. Spawn `start_command` (own process group, env `LCI_BACKEND_HOST`,
   `LCI_BACKEND_PORT`, `LCI_RUN_ID`; stdout/stderr → logger, `backend: ` prefix).
3. Poll `http://backend_host:backend_port` + `readiness_path` every
   `readiness_poll_sec` until `readiness_status` or `readiness_timeout_sec`.
4. On ready: mark READY, arm idle timer, release up to `max_concurrent_backend`
   held connections (connect upstream, start bidirectional copy), rest stay
   queued FIFO.
5. Any held connection older than `max_hold_sec` gets the 503 response, close.

### Steady-state session
- Two goroutines per proxied pair copy bytes with a small fixed buffer
  (~32 KiB) each way; every successful read/write updates the atomic
  last-activity timestamp (resets the idle timer).
- Read EOF → `shutdown(WR)` on the peer (half-close propagation); both
  directions done → close both, release the slot, pop the next queued conn.
- Errors (EPIPE, ECONNRESET, ...) → close both ends, release the slot.

### Idle shutdown flow
Timer fires → STOPPING: close all client connections → run stop sequence
(§Process contract) → DOWN, timer disarmed. LCI keeps accepting; next
connection starts a new cold start.

### Held connections
- Socket stays open; upstream not connected yet. A watcher does `MSG_PEEK`
  reads to detect client disconnect (REQ-10) and to enforce `max_hold_sec`.
- Known limitation (documented): a very large request body can fill kernel
  buffers while queued and stall the client mid-upload.

## Concurrency model
- One goroutine per connection direction (session copy pairs), one accept
  loop, one idle-timer goroutine, one backend Wait/probe goroutine per start
  episode. All shared state (FSM state, last-activity, queue, slots) is
  guarded by a single server mutex or atomics — goroutines never share
  unsynchronized state.
- Slot limiter = buffered-channel semaphore of size `max_concurrent_backend`;
  hold queue = FIFO channel of accepted conns.
- Every goroutine has a documented exit condition; tests assert no leaks
  (goleak or goroutine-count delta).

## Process contract
- `start_command`: spawned via `os/exec` as a direct child in its own process
  group (`Setpgid`), so LCI owns its lifecycle and signals reach the whole
  tree; works for direct `exec llama-server` and attached `podman run`
  (sig-proxy forwards to the container). Env: `LCI_BACKEND_HOST`,
  `LCI_BACKEND_PORT`, `LCI_RUN_ID` (fresh unique ID per launch, e.g. used as
  the container name `lci-backend-<run_id>`).
- `stop_command`: invoked with the child PID as `$1`, env `LCI_BACKEND_PID`
  and `LCI_RUN_ID` — this is the identity that guarantees only the instance
  LCI started is stopped (REQ-12). Fallback order if it is absent/fails:
  SIGTERM → (grace) → SIGKILL on the child's process group.
- A `Wait` goroutine detects child exit in any state: during STARTING it
  fails the attempt; in READY it is a crash → cleanup + ladder restart.
- Backend stdout/stderr are piped into the logger with a `backend: ` prefix,
  so cold-start debugging works in one place.

## Networking mechanics
- Listener: `SO_REUSEADDR`; accepted sockets and upstream sockets get
  `TCP_NODELAY`.
- Copy loop: fixed ~32 KiB buffer, `io.Copy`-style relay; half-close via
  `shutdown(WR)`; never buffer a whole message.
- Fresh start (boot only): bind the listener; dial `backend_host:backend_port`
  — if the dial connects, something is already there → log + exit 2. No
  adoption, no killing of pre-existing processes.

## Readiness prober
- Internal `http.Client` (short per-poll timeout), GET
  `http://backend_host:backend_port` + `readiness_path`, expecting
  `readiness_status`; on success the attempt ends. These probes are internal
  and must never touch the idle timer's last-activity timestamp (they only
  run during STARTING anyway).

## Observability
- stderr, one event per line: `timestamp level msg key=value...`; level from
  `log_level`. Lifecycle events: `listen`, `start_attempt` (attempt, run_id),
  `ready` (cold_start_ms), `held` / `released`, `idle_shutdown` (after_sec),
  `stop` (via, run_id), `held_503`, `exit` (code). Backend output prefixed
  `backend: `.

## Error handling strategy
- Network errors on a session: close both ends, release the slot, log at
  `debug`/`warn` with peer addresses — never panic, never wedge the server.
- Process errors: child exit → FSM transition (failed attempt / crash);
  spawn failure → failed attempt. Ladder exhaustion → 503 + exit 3.
- Config errors → exit 1 before any socket is opened.

## Testing architecture
- All tests use a mock backend (Go test helper: echo, SSE-style streaming,
  controllable readiness delay, killable mid-stream) and fake start/stop
  scripts that record PID/run-ID/env — never a real model or llama.cpp.
- Run with `go test -race ./...`; chaos/stress suite in M4; leak checks via
  goleak (if vendored) or goroutine-count deltas.
