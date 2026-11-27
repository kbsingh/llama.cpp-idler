# M4 — Robustness and edge cases

Milestone doc: `docs/milestones.md`. Contract: `docs/requirements.md`.
Design: `docs/architecture.md`. Working agreements: `AGENTS.md`.

## Context
M1–M3 delivered a working LCI. This milestone hardens it: races, crashes at
bad moments, resource leaks, and hostile-ish traffic patterns. The goal is
"extremely high robustness" — the proxy must never wedge, leak, or kill the
wrong thing.

## Tasks
- **M4-T1** Shutdown/arrival race: prove with a test that a connection
  arriving exactly as the idle timer fires either joins a fresh start or is
  closed — never forwarded to a dying backend, never lost silently. Fix via
  the single-flight lock from M3; add a stress test hammering this boundary
  (timer firing while connections arrive) under `-race`.
- **M4-T2** Crash during STARTING (child exits before readiness) counts as a
  failed attempt and consumes the ladder — test it, including the case where
  the child exits 0 immediately (misconfigured script) vs non-zero.
- **M4-T3** Stop-while-STARTING and signal-during-STARTING: stop sequence
  must kill the in-flight child cleanly; no orphan processes or process
  groups left behind (assert via `pgrep`-style check in test, or by
  enumerating children).
- **M4-T4** Hold-cap under load: with `max_hold_sec` tiny and backend
  never-ready, assert every held connection gets 503 at the cap, none leaks,
  and LCI still exits 3 afterwards.
- **M4-T5** Socket error paths: mock backend that RSTs mid-stream, closes
  without reading, or accepts and idles forever — proxy must close both
  ends, release the slot, and keep serving other clients. Half-close (client
  `shutdown(WR)` then reads) must propagate.
- **M4-T6** Rapid idle on/off cycles: start → idle shutdown → start again,
  20 cycles, each with a fresh run-ID; assert no port conflicts, no leaked
  processes, and correct behavior on `backend_port` (TIME_WAIT handled via
  SO_REUSEADDR on our listener and the backend's own socket behavior — LCI
  must not fail its fresh-start check against its *own* TIME_WAIT; note the
  fresh-start check only runs at LCI boot).
- **M4-T7** Chaos/stress suite: 50 concurrent clients, mock killed at random
  moments, random idle timeouts (short), random request sizes; run under
  `go test -race -count=5`. Assert: no panics, no goroutine leaks (goleak or
  `runtime.NumGoroutine` delta check), LCI process still responsive
  (accepts new connections) whenever the backend can be started.
- **M4-T8** Goroutine-leak audit of the whole server: every goroutine spawned
  (accept loop, session copies, timer, prober, waiter) must have a documented
  exit condition; add goleak to the test main of the server package tests.

## Acceptance criteria (DoD)
- `go test -race -count=5 ./...` green, chaos suite included, no flakes.
- goleak reports zero leaks after full lifecycle (start → serve → idle stop
  → restart → signal stop).
- No orphan processes after any test scenario (asserted).
- All fixes are minimal and match the architecture doc; doc updated if the
  race rule needed refinement.

## Guardrails (do NOT)
- Do not "fix" robustness by buffering traffic or parsing HTTP.
- Do not add retries/timeouts beyond the configured ladder; do not add
  circuit breakers or new concepts — the ladder + exit 3 is the contract.
- Do not swallow errors silently; log at `warn`/`error` with context.
- Do not weaken assertions to make flaky tests pass — fix the race.
- No new dependencies (goleak only if already vendored — otherwise use a
  manual goroutine-count check; if you add goleak, update AGENTS.md dep
  policy in the same commit and vendor it).
