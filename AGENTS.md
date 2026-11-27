# AGENTS.md — working agreements for llama-cpp-idler (LCI)

Read this first. It applies to every change in this repo, human or AI agent.

## What this project is
LCI is a thin, byte-transparent TCP proxy in front of one llama.cpp server on
the same host. It shuts the backend down after an idle period and cold-starts
it on demand, holding requests until the backend is truly ready. Docs:
`README.md`, `docs/requirements.md` (behavior contract — source of truth),
`docs/architecture.md` (design).

## Build / test / lint (run verbatim)
```sh
CGO_ENABLED=0 go build ./...                                  # compile
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dist/lci-linux-amd64 ./cmd/lci
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o dist/lci-linux-arm64 ./cmd/lci
gofmt -l .          # must print nothing
go vet ./...
go test -race ./... # must pass; add -count=5 when hunting flakes
./run-lci.sh        # manual smoke run (needs lci.toml next to the binary or --config)
```
Requires Go 1.23+. Targets: Fedora 44/45, RHEL 9/10, Linux only.

## Dependency policy
- Standard library first, always.
- The only permitted third-party dependency is `github.com/BurntSushi/toml`
  (config parsing). Tests may use `go.uber.org/goleak` only if it is vendored
  and this file is updated in the same commit.
- Always `go mod vendor` after touching `go.mod`; commit the `vendor/` tree.
- No HTTP frameworks, CLI frameworks, logging frameworks, or proxies
  libraries. If you think you need one, stop and re-read the nongoals.

## Hard rules (nongoals — never implement)
- No authentication, TLS, or access control of any kind.
- No HTTP parsing or rewriting of proxied traffic — the **only** exception is
  the single synthesized `503 Service Unavailable` (+`Retry-After: 30`) on
  total backend-start failure.
- No multi-host / remote backend support; LCI and llama.cpp share one host.
- No draining at shutdown — open client connections are closed.
- No metrics/health endpoint on LCI itself; no live config reload; no systemd
  unit or packaging in v1; single backend instance only.
- The proxy must stay zero-buffering: never hold a full request or response
  in memory.

## Config contract (fixed)
Keys, defaults, and semantics are defined in `docs/requirements.md`
§Configuration. Do not add, rename, or remove keys, and do not change defaults,
unless `docs/requirements.md` is updated in the same commit. Config file:
TOML, default `lci.toml` next to the binary, `--config PATH` to override.

## Process contract with user scripts (fixed)
- `start_command`: spawned as a foreground child in its own process group;
  env gets `LCI_BACKEND_HOST`, `LCI_BACKEND_PORT`, `LCI_RUN_ID`; child
  stdout/stderr go to LCI's stderr log with a `backend: ` prefix.
- `stop_command`: invoked with the child PID as `$1`, env `LCI_BACKEND_PID`
  and `LCI_RUN_ID`; it must stop only the instance LCI started; on failure
  LCI falls back to SIGTERM→SIGKILL on the process group.

## Exit codes (fixed)
0 = clean SIGTERM/SIGINT shutdown · 1 = usage/config error · 2 = required port
already in use (fresh-start violation) · 3 = backend failed to start after
all retries (after sending 503 to held clients).

## Code style
- `gofmt` clean, `go vet` clean, idiomatic Go: small packages under
  `internal/`, constructor per component, explicit error returns (wrapped
  with context), no panics on any network/process path — errors are logged
  and the affected connection/process is cleaned up.
- Logging: stderr only, leveled, `timestamp level msg key=value ...`; every
  lifecycle transition logged with timings (cold start ms, attempts, etc.).
- Tests: mock backend only (Go test helper), never a real model or real
  llama.cpp. Cover the happy path and the failure paths named in the
  milestone task file. Run with `-race`.

## Git
- If/when the repo is initialized: one logical change per commit, clear
  messages, no binaries committed (`dist/` gitignored). Do not push anywhere
  without explicit instruction.

## When unsure
The order of authority is: `docs/requirements.md` > `docs/architecture.md` >
task files > code. If they conflict, fix the docs/code to match the
requirements doc, or stop and ask — do not guess.
