# LCI Milestones

**Status: v1 complete (2026-11-27).** M1–M6 are implemented, tested, and
verified; the review checklist in `tasks/m6-release.md` was executed.
`dist/lci-linux-amd64` (6.3M) and `dist/lci-linux-arm64` (5.9M) are static,
stripped binaries.

Delivery plan. Each milestone has a task file in `tasks/` with concrete,
checkable tasks — those files are written for AI coding agents and are the
authoritative work list. Definition of done (DoD) below is the gate for each
milestone.

Quality bar applying to **every** milestone:
- `gofmt -l .` clean, `go vet ./...` clean, `go test -race ./...` green
- stdlib-first; the only third-party dependency allowed is `BurntSushi/toml`;
  dependencies vendored (`go mod vendor`)
- no HTTP parsing except the single 503 response; zero-buffered proxying
- behavior matches `docs/requirements.md` exactly — no new config keys, no
  nongoals (auth/TLS/multi-host/drain/metrics) sneaking in
- docs updated in the same change if behavior or config surface changes

## M1 — Foundations: build, config, CLI, logging, port checks
Scaffold the Go module, TOML config loading/validation with the exact keys and
defaults from `docs/requirements.md`, `--config` flag with `lci.toml`-next-to-
-binary default, leveled stderr logger, fresh-start port checks (exit 2),
`run-lci.sh`, and static cross-builds for amd64/arm64.
**DoD:** `CGO_ENABLED=0 GOOS=linux GOARCH=amd64|arm64 go build ./cmd/lci`
produces static binaries; bad/missing config exits 1 with a clear message;
occupied listen or backend port exits 2; `go test ./...` covers config parsing
and validation; `run-lci.sh` starts the binary and forwards the exit code.

## M2 — Transparent proxy core
Accept loop, bidirectional zero-buffer copy, half-close propagation,
TCP_NODELAY/SO_REUSEADDR, idle timer (reset on any byte) with shutdown hook,
slot limiter (4) + FIFO hold queue, MSG_PEEK disconnect detection on held
connections. Backend assumed always-up (test double) for this milestone.
**DoD:** mock-backend tests prove byte transparency (large payloads, SSE-style
streams), idle shutdown triggers after the configured timeout, >4 connections
queue FIFO, disconnected held clients are dropped, half-close propagates;
`-race` clean.

## M3 — Backend lifecycle: start, readiness, retry, crash, stop
Spawn `start_command` per the process contract (process group, env vars,
`backend: ` log prefix), HTTP readiness probe against `/health`, retry ladder
with gaps, hold cap with 503 synthesis, crash detection → cleanup + restart,
`stop_command` invocation with signal fallback, total failure → 503 + exit 3,
SIGTERM/SIGINT handling.
**DoD:** mock-backend scenarios pass: slow-ready backend (clients released
only after 200 from /health), never-ready backend (5 attempts, gaps, then 503
to held clients and exit 3 — verified with shortened timeouts in test config),
mid-stream crash (cleanup + restart), idle shutdown runs `stop_command` with the
right PID/run-ID and only kills the spawned instance.

## M4 — Robustness and edge cases
Shutdown-vs-new-request race (single-flight lock), crash during STARTING,
hold-cap enforcement under load, EPIPE/reset handling, rapid idle on/off
cycles, stop while STARTING, port-check vs TIME_WAIT, chaos/stress suite.
**DoD:** `go test -race ./...` green including a chaos suite (concurrent
connects, mock killed mid-stream, idle timer firing during arrivals) run
repeatedly without flakes; no goroutine leaks (verified with goleak or
equivalent in tests).

## M5 — Observability, examples, docs
Lifecycle logging with timings (cold-start ms, attempts, shutdown reason),
`examples/` with `lci.toml`, direct `start`/`stop` scripts, and podman
`start`/`stop` scripts using `LCI_RUN_ID`; README/docs verified against the
implementation (config reference, exit codes, env contract, run-lci.sh).
**DoD:** examples exercised manually against the mock backend; every key in
`docs/requirements.md` matches the code; `run-lci.sh` + example config work
end to end.

## M6 — Release verification
Static cross-compiled binaries for linux/amd64 and linux/arm64 (`ldd` reports
"not a dynamic executable"), end-to-end run on Fedora via `run-lci.sh` with
the mock backend, a light load check (e.g. 100 sequential + 20 concurrent
requests through the proxy, one idle cycle), final review pass against the
requirements doc and nongoals.
**DoD:** `dist/lci-linux-amd64` and `dist/lci-linux-arm64` build and pass the
e2e + load check on Fedora; review checklist in `tasks/m6-release.md`
completed; docs final.
