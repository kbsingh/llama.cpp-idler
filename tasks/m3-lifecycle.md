# M3 — Backend lifecycle: start, readiness, retry, crash, stop

Milestone doc: `docs/milestones.md`. Behavior contract: `docs/requirements.md`
(REQ-7..REQ-18, exit codes, process contract REQ-11..13). Design:
`docs/architecture.md` §Backend state machine, §Cold-start flow, §Process
contract. Working agreements: `AGENTS.md`.

## Context
M2 delivered the transparent proxy with an idle-shutdown hook and a
hold queue. This milestone implements the backend state machine
(DOWN → STARTING → READY → STOPPING) and wires the hook to real process
management. This is the heart of LCI.

## Tasks
- **M3-T1** Backend manager: spawn `start_command` via `os/exec` as a direct
  child in its own process group (`Setpgid`), foreground; inject env
  `LCI_BACKEND_HOST`, `LCI_BACKEND_PORT`, `LCI_RUN_ID` (fresh unique ID per
  launch, e.g. timestamp+random); pipe child stdout/stderr into the logger
  with `backend: ` prefix. Track child PID; `Wait` in a goroutine to detect
  exit (crash) in any state.
- **M3-T2** Readiness prober: during STARTING, HTTP `GET
  http://backend_host:backend_port + readiness_path` every
  `readiness_poll_sec`, expecting `readiness_status`, up to
  `readiness_timeout_sec` per attempt. Use a stdlib `http.Client` with its
  own short timeout — this client is LCI-internal and never touches proxied
  traffic. TCP-accept alone is not readiness.
- **M3-T3** Retry ladder: on failed attempt (readiness timeout OR child exit
  during STARTING), wait `start_retry_gaps_sec[i]` and retry, up to
  `start_attempts` total. Log each `start_attempt` with attempt number and
  run_id.
- **M3-T4** State transitions + single-flight: exactly one STARTING episode
  at a time; inbound connections during DOWN/STARTING join the hold queue.
  On READY: release up to `max_concurrent_backend` held connections, then
  FIFO as slots free. Crash in READY → cleanup (kill process group), consume
  one ladder attempt, → STARTING. Serialize idle-shutdown vs. new-arrival
  through the same lock (see architecture doc race rule).
- **M3-T5** 503 synthesis: on ladder exhaustion, for every held connection
  write exactly: `HTTP/1.1 503 Service Unavailable\r\nContent-Type:
  text/plain\r\nRetry-After: 30\r\nConnection: close\r\nContent-Length: N\r\n\r\n<body>`
  then close; clean up; exit 3. Also enforce `max_hold_sec` per held
  connection with the same 503 (this replaces M2's plain-close seam).
- **M3-T6** Stop sequence: on idle timer (hook from M2) or signal — close all
  client connections, run `stop_command` if configured (argv: child PID as
  `$1`; env: `LCI_BACKEND_PID`, `LCI_RUN_ID`), wait briefly, fallback
  SIGTERM→SIGKILL on the child process group; → DOWN, keep listening.
- **M3-T7** Signal handling: SIGTERM/SIGINT → stop sequence for the backend if
  up, close client connections, exit 0.
- **M3-T8** Tests with mock backend + fake start/stop scripts (shell scripts
  in testdata that exec a mock server and record their PID/run-ID/env to a
  file): cold start releases client only after `/health` returns 200 (mock
  delays readiness); never-ready backend → 5 attempts with correct gaps
  (shortened values), 503 body/headers asserted, exit 3; mid-stream crash →
  cleanup + restart + held requests served by new instance; idle shutdown
  invokes stop script with the right PID/run-ID and the spawned process is
  gone; stop script failure → SIGKILL fallback still kills the group; signal
  → exit 0 and backend stopped; fresh-start port rule still exits 2.

## Acceptance criteria (DoD)
- `gofmt -l .`, `go vet ./...`, `go test -race ./...` green; M3 scenarios
  deterministic across 5 runs.
- Exit codes match `docs/requirements.md` exactly (0/1/2/3).
- Only the spawned instance is ever signaled/stopped (assert in tests via
  the run-ID/PID the fake scripts record).

## Guardrails (do NOT)
- Do not parse/modify proxied HTTP beyond the single 503 response.
- Do not adopt or kill pre-existing processes on `backend_port` (exit 2).
- Do not implement multi-instance or multi-host anything.
- Do not add draining at shutdown — connections are closed.
- Do not change retry defaults (5 attempts; 10/30/60/60/120s) or
  `max_hold_sec` default 1200.
- Fake start/stop scripts in tests only; examples for real users land in M5.
