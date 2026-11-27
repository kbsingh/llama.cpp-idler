# M2 — Transparent proxy core

Milestone doc: `docs/milestones.md`. Behavior contract: `docs/requirements.md`
(REQ-1..REQ-6, REQ-9/10 for held-connection handling). Design:
`docs/architecture.md` §Steady-state session, §Held connections.
Working agreements: `AGENTS.md`.

## Context
M1 delivered config/CLI/logging/port checks. This milestone makes LCI a real
byte-transparent TCP proxy to a backend that is assumed to be **already up**
(test double / mock backend on `backend_host:backend_port`). Backend
lifecycle (spawning, readiness, idle shutdown of the backend) is M3 — but
the idle timer and hold-queue *mechanisms* live here, with the "shutdown the
backend" step as a hook/callback that M3 fills in.

## Tasks
- **M2-T1** Accept loop on the bound listener; per accepted connection,
  hand it to the hold queue / slot limiter.
- **M2-T2** Session relay: per forwarded connection, two goroutines copying
  bytes each way with a small fixed buffer (~32 KiB). Never buffer a full
  request/response in memory. On read EOF → `shutdown(WR)` on the peer
  (half-close propagation); when both directions finish → close both, release
  the slot. Handle EPIPE/ECONNRESET etc. by closing both ends cleanly.
- **M2-T3** Socket options: TCP_NODELAY on both ends, SO_REUSEADDR on the
  listener.
- **M2-T4** Slot limiter: semaphore of `max_concurrent_backend` (default 4)
  upstream connections. Excess inbound connections wait in a FIFO queue
  (socket held open, upstream not connected).
- **M2-T5** Idle timer: atomic last-activity timestamp updated on every
  successful read/write on any session. A single timer goroutine checks it;
  when now-last > `idle_timeout_sec`, invoke the shutdown hook (callback)
  exactly once per expiry and re-arm only on new activity. The hook is a
  placeholder interface in M2 (e.g. logs `idle_shutdown` and closes client
  connections); M3 connects it to backend stop.
- **M2-T6** Held-connection hygiene: `MSG_PEEK` poll on queued client sockets
  to drop clients that disconnected; enforce `max_hold_sec` per held
  connection (in M2 the response on cap is a plain close + log; the 503
  synthesis is M3 — keep a single seam for the response so M3 can fill it).
- **M2-T7** Mock backend test helper (Go, in `internal/testutil` or
  `test/`): a TCP/HTTP server that echoes, streams (SSE-style chunked
  responses), and can be told to delay. Used by all tests from here on.
- **M2-T8** Tests: byte transparency both directions incl. multi-MB payload;
  SSE-style streaming passes through unbuffered; half-close propagation;
  idle timer fires after configured timeout and resets on traffic; 6
  concurrent clients → 4 forwarded, 2 queued, FIFO release order; held
  client disconnect is detected and dropped; slot released when a session
  ends. All with shortened timeouts via test config.

## Acceptance criteria (DoD)
- `gofmt -l .`, `go vet ./...`, `go test -race ./...` all green.
- All M2-T8 scenarios pass deterministically (run the suite 5×, no flakes).
- Proxy path contains no HTTP parsing and no full-message buffering
  (verifiable by reading the copy loop; add a code comment stating the
  invariant).

## Guardrails (do NOT)
- Do not spawn/stop the real backend, do not probe `/health`, do not send
  503 yet — M3.
- Do not reorder the FIFO queue, do not add priorities.
- Do not parse HTTP on proxied connections. Ever. (The 503 seam excepted.)
- Do not drain connections at shutdown — close them (REQ-6).
- Do not add config keys beyond `docs/requirements.md`.
- Tests must use the mock backend only — never a real model.
