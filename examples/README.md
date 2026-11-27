# LCI examples

Pick one backend style, point `lci.toml` at its scripts, and run LCI:

```sh
CGO_ENABLED=0 go build -o lci ./cmd/lci        # from the repo root
cp examples/lci.toml ./lci.toml                  # next to the binary (or use --config)
# edit lci.toml: listen_port, backend_port, start_command, stop_command
./run-lci.sh                                     # or: ./lci --config lci.toml
```

## Direct (llama-server on the host)
- `start-direct.sh` — `exec`s `llama-server` in the foreground. Set
  `LCI_MODEL` to the GGUF path; `LLAMA_SERVER_BIN` overrides the binary;
  `LCI_EXTRA_ARGS` appends flags.
- `stop-direct.sh` — signals the backend's process group via
  `$LCI_BACKEND_PID`, so only the instance LCI spawned is stopped.
- Use when llama.cpp is installed on the same host.

## Podman (llama-server in a container)
- `start-podman.sh` — `podman run --rm --name "lci-backend-$LCI_RUN_ID"`,
  attached/foreground, publishing `127.0.0.1:$LCI_BACKEND_PORT` to the
  container's 8080. Set `LCI_IMAGE`, `LCI_MODEL_DIR` (host dir mounted
  `/models:ro`), `LCI_MODEL` (file name inside that dir).
- `stop-podman.sh` — `podman stop "lci-backend-$LCI_RUN_ID"`, plus a process
  group signal as belt and braces.
- Use when you want the backend containerized. Works rootless.

## The script contract (fixed; see docs/requirements.md REQ-11/12)
- `start_command` runs in the foreground as a direct child of LCI, with env
  `LCI_BACKEND_HOST`, `LCI_BACKEND_PORT`, `LCI_RUN_ID`.
- `stop_command` gets the child PID in env `LCI_BACKEND_PID` (and as `$1`
  when used inline). Script files must read the env vars — `sh -c <script>`
  does not forward `$1` into a script path.
- If `stop_command` is missing or fails, LCI falls back to SIGTERM/SIGKILL
  on the child's process group.
- LCI never touches any other process or container; identity comes only
  from the PID/run-ID it generated.

## Notes
- LCI and the backend must share the host (nongoal: multi-host).
- No auth/TLS in LCI — use a firewall or llama.cpp API keys.
- Backend stdout/stderr appear in LCI's stderr log with a `backend_output`
  marker, so cold-start problems are debuggable in one place.
