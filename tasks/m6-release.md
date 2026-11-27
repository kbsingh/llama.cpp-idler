# M6 — Release verification

Milestone doc: `docs/milestones.md`. Contract: `docs/requirements.md`.
Working agreements: `AGENTS.md`.

## Context
Final gate before the project is considered done: prove the deliverable works
as a static binary on the target platforms, end to end, under load, with a
final review.

## Tasks
- **M6-T1** Release build: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build
  -trimpath -ldflags="-s -w" -o dist/lci-linux-amd64 ./cmd/lci` and the
  arm64 equivalent. Verify both are static (`file`/`ldd`: "not a dynamic
  executable"). Record sizes.
- **M6-T2** E2E on Fedora (44/45 or RHEL 9/10 equivalent available): using
  `run-lci.sh` + an example-style config with short timeouts and the mock
  backend as `start_command`, verify the full story a user will experience:
  client request → cold start hold → served after `/health` 200; streaming
  response passes through; 45-min-style idle (use short `idle_timeout_sec`)
  → backend stopped via `stop_command`; next request → new cold start; kill
  the mock mid-request → LCI restarts it; make the backend never ready →
  held client receives the exact 503 response and LCI exits 3.
- **M6-T3** Load check: 100 sequential requests + 20 concurrent requests
  through the proxy against the mock backend; assert correct responses, FIFO
  queueing beyond 4 concurrent, no errors, no leaks (watch RSS of the LCI
  process before/after — must be flat within noise).
- **M6-T4** Long-stream check: one SSE-style streaming response lasting
  longer than `readiness_poll_sec` intervals while idle timer is short —
  assert the stream is not cut when bytes flow (idle timer resets), and is
  closed only after the full idle timeout with zero traffic.
- **M6-T5** Final review checklist (do each, record result):
  - every REQ-1..REQ-18 in `docs/requirements.md` is implemented and tested;
  - every nongoal is absent (grep for TLS/auth/http-parse in the proxy path);
  - `gofmt -l .`, `go vet ./...`, `go test -race -count=3 ./...` all green;
  - config reference table matches code exactly;
  - exit codes 0/1/2/3 verified manually;
  - no TODO/FIXME left in code (or each has an issue reference);
  - AGENTS.md build/test commands work verbatim from a clean clone.
- **M6-T6** Final docs touch: README links work, milestones doc updated to
  "completed" status, changelog-style summary of v1 in README (short).

## Acceptance criteria (DoD)
- `dist/lci-linux-amd64` and `dist/lci-linux-arm64` exist, are static, and
  pass M6-T2/T3/T4 on Fedora.
- Review checklist M6-T5 fully recorded with results.
- `go test -race -count=3 ./...` green.

## Guardrails (do NOT)
- Do not add "one more small feature" at release time. Anything new goes to a
  post-v1 list in the milestone doc, not into the code.
- Do not relax a failing check to ship — fix or report.
- Do not commit binaries into git; `dist/` stays gitignored (add
  `.gitignore` if the repo is initialized).
