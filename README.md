# Why ?

llama.cpp is a fantastic piece of software, but when its running a model
some GPU's do not idle down their power consumption enough. More of a problem
with the gpu than llama.cpp itself - but this repo aims to solve that with
a very simple proxy that can detect requests and hydrate a llama.cpp instance
and then kill it when the traffic goes away. 

# llama-cpp-idler (LCI)

LCI is a thin, byte-transparent TCP proxy that sits in front of a llama.cpp
server (`llama-server`) on the same host. Its one job is to save energy: when
no traffic has flowed through the proxy for a configurable idle period
(default 45 minutes), it shuts the llama.cpp backend down via a user-supplied
`stop_command`. When a new client connection arrives, LCI starts the backend
again (`start_command`), holds the connection until the backend answers
`GET /health` with HTTP 200, and only then releases it — up to 4 concurrent
connections to the backend, the rest wait in a FIFO queue. To the client this
is invisible except for a delay on the first request after an idle shutdown.

LCI never parses or modifies proxied traffic (the single exception is one
synthesized `503` response if the backend cannot be started at all), does no
authentication, no TLS termination, and assumes it shares the host with
llama.cpp. Access control is the user's job (firewall or llama.cpp API keys).

## Status

v1 is complete: all milestones M1–M6 in `docs/milestones.md` are done and
verified (`go test -race ./...` green, static binaries for linux/amd64 and
linux/arm64 in `dist/`).

## Getting started

Prerequisites: Go 1.23+ to build; a llama.cpp installation **or** podman for
the backend.

```sh
# build a static single binary
CGO_ENABLED=0 go build -o lci ./cmd/lci

# configure: put lci.toml next to the binary, or pass --config /path/to/lci.toml
# (see docs/requirements.md for every key, and examples/ for start/stop scripts)

# run
./run-lci.sh          # or: ./lci --config lci.toml
```

Point your clients at `listen_ip:listen_port` from the config. They talk to
LCI exactly as they would talk to llama-server directly.

## Documentation

- `docs/requirements.md` — the settled functional requirements and config reference
- `docs/architecture.md` — design, state machine, process contract, failure semantics
- `AGENTS.md` — working agreements for anyone (human or agent) contributing code
