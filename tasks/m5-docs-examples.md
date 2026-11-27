# M5 — Observability, examples, docs

Milestone doc: `docs/milestones.md`. Contract: `docs/requirements.md`.
Working agreements: `AGENTS.md`.

## Context
M1–M4 delivered a robust working proxy. This milestone makes it usable and
debuggable for real users: complete lifecycle logging with timings, example
configs and start/stop scripts for both the direct and podman cases, and a
docs pass proving the docs match the implementation exactly.

## Tasks
- **M5-T1** Logging pass: ensure every lifecycle event from
  `docs/architecture.md` §Observability is emitted with timings — `listen`,
  `start_attempt` (attempt, run_id), `ready` (cold_start_ms), `held` (conn
  queued), `released`, `idle_shutdown` (after_sec), `stop` (via, run_id),
  `held_503`, `exit` (code). Backend output with `backend: ` prefix. Verify by
  reading a full cold-start → idle-stop → cold-start transcript in a manual
  test run.
- **M5-T2** `examples/` directory:
  - `examples/lci.toml` — fully commented example config using every key from
    `docs/requirements.md` with the documented defaults.
  - `examples/start-direct.sh` — `exec llama-server -m ... --host
    "$LCI_BACKEND_HOST" --port "$LCI_BACKEND_PORT" ...` (foreground).
  - `examples/stop-direct.sh` — kills the PID passed as `$1` /
    `LCI_BACKEND_PID` (process group), e.g. `kill -TERM -- "-$1"`.
  - `examples/start-podman.sh` — `podman run --rm --name
    "lci-backend-$LCI_RUN_ID" -p 127.0.0.1:"$LCI_BACKEND_PORT":8080 ...`
    (attached, foreground).
  - `examples/stop-podman.sh` — `podman stop "lci-backend-$LCI_RUN_ID"`,
    ignoring "no such container" errors.
  - `examples/README.md` — when to use which pair, podman rootless notes,
    note that LCI and the backend must share the host/network namespace for
    `127.0.0.1` publishing.
- **M5-T3** Docs verification pass: walk `docs/requirements.md` line by line
  against the code; verify every config key, default, exit code, env var,
  argv contract, and the 503 response bytes. Fix docs or code so they match;
  record anything ambiguous as a decision in the doc, not in code comments.
- **M5-T4** README "Getting started" verification: run the exact commands in
  `README.md` against the mock backend and confirm they work; adjust wording
  if reality differs.
- **M5-T5** `run-lci.sh` final check with the examples dir: `LCI_CONFIG` /
  `--config` override path works; exit code propagation verified with a
  failing backend (exit 3) and a busy port (exit 2).

## Acceptance criteria (DoD)
- A fresh user can go from clone → build → `examples/lci.toml` →
  `./run-lci.sh` → proxied mock backend → idle shutdown → cold start, using
  only README + examples.
- Lifecycle transcript from a manual run shows all events with timings.
- `docs/requirements.md` and code are in exact agreement (spot-checked key by
  key); `go test ./...` still green.

## Guardrails (do NOT)
- Do not add features while "fixing docs" — if something is missing, that is
  a bug to report, not a feature to add.
- Do not document behavior that is not implemented.
- Example scripts must be safe: stop scripts must only ever act on the PID /
  run-ID LCI passed them — never on a pattern match that could hit other
  instances.
- Do not add systemd units, Dockerfiles, or packaging — nongoal for v1.
