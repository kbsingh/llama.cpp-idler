# M1 — Foundations: build, config, CLI, logging, port checks

Milestone doc: `docs/milestones.md`. Behavior contract: `docs/requirements.md`.
Design: `docs/architecture.md`. Working agreements: `AGENTS.md`.

## Context
Greenfield Go project. This milestone creates the skeleton everything else
hangs on. There is no proxying yet and no backend management yet — do not add
any. The binary must build as a static binary for linux/amd64 and linux/arm64,
load and validate the TOML config exactly as specified, and enforce the
fresh-start port rule.

## Tasks
- **M1-T1** Initialize the Go module (`go.mod`, module path e.g.
  `github.com/<org>/llama-cpp-idler`, Go 1.23+). Layout: `cmd/lci/main.go` plus
  packages under `internal/` (`config`, `log`, later `server`, ...). Add the
  single allowed third-party dep `github.com/BurntSushi/toml` and run
  `go mod vendor`.
- **M1-T2** `internal/config`: TOML loading + strict validation. Exact keys
  and defaults from `docs/requirements.md` §Configuration. Unknown keys,
  wrong types, missing required keys (`listen_port`, `backend_port`,
  `start_command`) → descriptive error, exit 1. Config resolution: `--config
  PATH` flag, else `lci.toml` in the directory of the running binary
  (`os.Executable`). No live reload.
- **M1-T3** `internal/log`: leveled (`debug/info/warn/error`) stderr logger,
  line format `timestamp level msg key=value ...`, level from `log_level`.
  No logging to files.
- **M1-T4** `cmd/lci/main.go`: wire config + logger; fresh-start checks —
  bind `listen_ip:listen_port` (SO_REUSEADDR), and dial
  `backend_host:backend_port`; if the dial connects, log a clear error and
  exit 2. If binding fails, exit 2 as well. Config/usage errors exit 1.
  On success log `listen addr=...` and block until signal (SIGTERM/SIGINT →
  exit 0). No proxying yet — the listener may simply accept and close, or
  not accept yet; do not forward anything.
- **M1-T5** `run-lci.sh` at repo root (bash): locates the binary next to
  itself (or `$LCI_BIN`), locates `lci.toml` next to the binary unless
  `--config` is given, `exec`s the binary passing args through, so the
  script's exit code is LCI's exit code.
- **M1-T6** Unit tests: config parsing/validation table tests (valid full
  config, each missing required key, unknown key, wrong type, defaults
  applied); config path resolution; exit-code mapping for port-busy (use a
  real bound port in the test). Mock nothing external; use real loopback
  sockets.
- **M1-T7** Build check: `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o
  dist/lci-linux-amd64 ./cmd/lci` and same for `arm64`; verify with `ldd` /
  `file` that the binary is static.

## Acceptance criteria (DoD)
- `gofmt -l .` clean; `go vet ./...` clean; `go test -race ./...` green.
- Static amd64 + arm64 binaries build.
- Bad config → exit 1 with a message naming the problem; occupied listen or
  backend port → exit 2; SIGTERM → exit 0.
- `./run-lci.sh` starts the binary and propagates its exit code.

## Guardrails (do NOT)
- Do not add any proxying, backend spawning, readiness probing, idle timer,
  or 503 logic — later milestones.
- Do not add config keys, rename keys, or change defaults vs
  `docs/requirements.md`; if a key seems wrong, stop and raise it instead.
- Do not add dependencies beyond `BurntSushi/toml`; no HTTP framework, no
  CLI framework (stdlib `flag` is fine).
- Do not implement systemd units, packaging, auth, TLS, or metrics.
