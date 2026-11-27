package server

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// M3: full lifecycle — Run drives spawn/probe/retry/crash/stop against the
// mock backend binary used as start_command.

// runServer runs the Server and returns its exit code when done.
func runServer(t *testing.T, cfg *configLike) (string, *Server, chan int) {
	t.Helper()
	c := testConfig(freePort(t), cfg.backendPort)
	c.StopCommand = cfg.stopCommand
	c.IdleTimeoutSec = cfg.idle
	c.ReadinessTimeoutSec = cfg.readyTimeout
	c.StartAttempts = cfg.attempts
	c.StartRetryGapsSec = cfg.gaps
	c.MaxHoldSec = cfg.maxHold
	l, err := net.Listen("tcp", c.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}
	s := New(c, testLogger())
	codeCh := make(chan int, 1)
	go func() { codeCh <- s.Run(l) }()
	return l.Addr().String(), s, codeCh
}

type configLike struct {
	backendPort  int
	stopCommand  string
	idle         int
	readyTimeout int
	attempts     int
	gaps         []int
	maxHold      int
}

func defaultLike(backendPort int) *configLike {
	return &configLike{
		backendPort:  backendPort,
		idle:         30,
		readyTimeout: 10,
		attempts:     3,
		gaps:         []int{1},
		maxHold:      30,
	}
}

func setenv(t *testing.T, k, v string) {
	t.Helper()
	old, had := os.LookupEnv(k)
	os.Setenv(k, v)
	t.Cleanup(func() {
		if had {
			os.Setenv(k, old)
		} else {
			os.Unsetenv(k)
		}
	})
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestM3ColdStartHoldsUntilReady(t *testing.T) {
	setenv(t, "MOCK_READY_DELAY_MS", "1500")
	setenv(t, "MOCK_HEALTH_STATUS", "")
	bport := freePort(t)
	like := defaultLike(bport)
	addr, s, codeCh := runServer(t, like)
	defer func() { s.shutdown <- 0; <-codeCh }()

	start := time.Now()
	status, _, body := httpViaProxy(t, addr, "POST", "/echo", []byte("cold"), nil)
	elapsed := time.Since(start)
	if status != 200 || string(body) != "cold" {
		t.Fatalf("bad response: %d %q", status, body)
	}
	if elapsed < 1200*time.Millisecond {
		t.Fatalf("request was not held until readiness (elapsed %s)", elapsed)
	}
	if st, _ := inspect(t, s); st != StateReady {
		t.Fatalf("expected READY, got %s", st)
	}
}

func TestM3NeverReady503AndExit3(t *testing.T) {
	setenv(t, "MOCK_HEALTH_STATUS", "503") // never returns expected 200
	bport := freePort(t)
	like := defaultLike(bport)
	like.readyTimeout = 1
	like.attempts = 2
	like.gaps = []int{1}
	like.maxHold = 30
	addr, _, codeCh := runServer(t, like)

	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	fmt.Fprintf(c, "GET /echo HTTP/1.1\r\nHost: b\r\n\r\n")
	buf := make([]byte, 4096)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("held client got no response: %v", err)
	}
	resp := string(buf[:n])
	if !strings.Contains(resp, "503 Service Unavailable") || !strings.Contains(resp, "Retry-After: 30") {
		t.Fatalf("expected 503 with Retry-After, got: %q", resp)
	}
	select {
	case code := <-codeCh:
		if code != 3 {
			t.Fatalf("expected exit code 3, got %d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("server did not exit after ladder exhaustion")
	}
}

func TestM3CrashTriggersRestart(t *testing.T) {
	runFile := filepath.Join(t.TempDir(), "runs.txt")
	setenv(t, "MOCK_RUN_FILE", runFile)
	setenv(t, "MOCK_CRASH_AFTER_MS", "2500") // first instance dies at t=2.5s
	setenv(t, "MOCK_HEALTH_STATUS", "")
	bport := freePort(t)
	like := defaultLike(bport)
	like.attempts = 5
	like.gaps = []int{1}
	addr, s, codeCh := runServer(t, like)
	defer func() { s.shutdown <- 0; <-codeCh }()

	// First request: cold start, served.
	status, _, body := httpViaProxy(t, addr, "POST", "/echo", []byte("one"), nil)
	if status != 200 || string(body) != "one" {
		t.Fatalf("first request failed: %d %q", status, body)
	}
	// Mock crashes at 2.5s; LCI must restart it. Wait for a second run marker.
	waitFor(t, "backend restart after crash", 15*time.Second, func() bool {
		b, err := os.ReadFile(runFile)
		if err != nil {
			return false
		}
		return len(strings.Split(strings.TrimSpace(string(b)), "\n")) >= 2
	})
	// Second request is served by the new instance.
	status, _, body = httpViaProxy(t, addr, "POST", "/echo", []byte("two"), nil)
	if status != 200 || string(body) != "two" {
		t.Fatalf("request after crash-restart failed: %d %q", status, body)
	}
}

func TestM3IdleStopRunsStopCommand(t *testing.T) {
	runFile := filepath.Join(t.TempDir(), "runs.txt")
	recFile := filepath.Join(t.TempDir(), "stop.txt")
	setenv(t, "MOCK_RUN_FILE", runFile)
	setenv(t, "MOCK_HEALTH_STATUS", "")
	// Script files don't inherit $1 through `sh -c path`; they read the env.
	stopScript := filepath.Join(t.TempDir(), "stop.sh")
	os.WriteFile(stopScript, []byte("#!/bin/sh\necho \"$LCI_BACKEND_PID|$LCI_RUN_ID\" >> "+recFile+"\nkill -TERM -- -\"$LCI_BACKEND_PID\" 2>/dev/null || kill -TERM \"$LCI_BACKEND_PID\"\n"), 0o755)

	bport := freePort(t)
	like := defaultLike(bport)
	like.stopCommand = stopScript
	like.idle = 1
	addr, s, codeCh := runServer(t, like)
	defer func() { s.shutdown <- 0; <-codeCh }()

	status, _, _ := httpViaProxy(t, addr, "GET", "/echo", nil, nil)
	if status != 200 {
		t.Fatalf("initial request failed: %d", status)
	}

	// Idle stop must run stop_command with the right PID/run-ID and kill it.
	waitFor(t, "stop_command invocation", 10*time.Second, func() bool {
		b, err := os.ReadFile(recFile)
		return err == nil && len(strings.TrimSpace(string(b))) > 0
	})
	line := strings.TrimSpace(string(mustRead(t, recFile)))
	parts := strings.Split(line, "|")
	if len(parts) != 2 {
		t.Fatalf("stop record malformed: %q", line)
	}
	pid, err := strconv.Atoi(parts[0])
	if err != nil || pid <= 0 {
		t.Fatalf("stop_command did not get PID in LCI_BACKEND_PID: %q", line)
	}
	if parts[1] == "" {
		t.Fatalf("LCI_RUN_ID empty in stop_command env: %q", line)
	}
	// run file's first line must carry the same run ID and pid
	runs := strings.Split(strings.TrimSpace(string(mustRead(t, runFile))), "\n")
	if !strings.Contains(runs[0], parts[1]) || !strings.HasSuffix(runs[0], strconv.Itoa(pid)) {
		t.Fatalf("run file %q does not match stop record %q", runs[0], line)
	}
	// The spawned process must be gone.
	waitFor(t, "backend process death", 5*time.Second, func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})
	if st, _ := inspect(t, s); st != StateDown {
		t.Fatalf("expected DOWN after idle stop, got %s", st)
	}
	// LCI still listens: a new request triggers a fresh cold start.
	status, _, body := httpViaProxy(t, addr, "POST", "/echo", []byte("again"), nil)
	if status != 200 || string(body) != "again" {
		t.Fatalf("request after idle stop failed: %d %q", status, body)
	}
	waitFor(t, "second backend run", 10*time.Second, func() bool {
		return len(strings.Split(strings.TrimSpace(string(mustRead(t, runFile))), "\n")) >= 2
	})
}

func TestM3StopCommandFailureFallsBackToSignal(t *testing.T) {
	runFile := filepath.Join(t.TempDir(), "runs.txt")
	setenv(t, "MOCK_RUN_FILE", runFile)
	setenv(t, "MOCK_HEALTH_STATUS", "")
	bport := freePort(t)
	like := defaultLike(bport)
	like.stopCommand = "exit 1" // always fails -> SIGTERM/SIGKILL fallback
	like.idle = 1
	addr, s, codeCh := runServer(t, like)
	defer func() { s.shutdown <- 0; <-codeCh }()

	if status, _, _ := httpViaProxy(t, addr, "GET", "/echo", nil, nil); status != 200 {
		t.Fatalf("initial request failed: %d", status)
	}
	waitFor(t, "backend run", 10*time.Second, func() bool {
		_, err := os.Stat(runFile)
		return err == nil
	})
	runs := strings.Split(strings.TrimSpace(string(mustRead(t, runFile))), "\n")
	pid, _ := strconv.Atoi(strings.Fields(runs[0])[1])
	// idle fires -> stop_command fails -> signal fallback must kill it
	waitFor(t, "backend death via signal fallback", 10*time.Second, func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})
}

// TestM3StopCommandInlineGetsPIDAsArg1: for an inline stop_command, the PID
// is available as $1 (sh -c semantics).
func TestM3StopCommandInlineGetsPIDAsArg1(t *testing.T) {
	runFile := filepath.Join(t.TempDir(), "runs.txt")
	recFile := filepath.Join(t.TempDir(), "stop.txt")
	setenv(t, "MOCK_RUN_FILE", runFile)
	setenv(t, "MOCK_HEALTH_STATUS", "")
	bport := freePort(t)
	like := defaultLike(bport)
	like.stopCommand = "echo \"$1\" >> " + recFile + "; kill -TERM -- -\"$1\" 2>/dev/null || true"
	like.idle = 1
	addr, s, codeCh := runServer(t, like)
	defer func() { s.shutdown <- 0; <-codeCh }()

	if status, _, _ := httpViaProxy(t, addr, "GET", "/echo", nil, nil); status != 200 {
		t.Fatalf("initial request failed: %d", status)
	}
	waitFor(t, "stop_command $1 record", 10*time.Second, func() bool {
		b, err := os.ReadFile(recFile)
		return err == nil && strings.TrimSpace(string(b)) != ""
	})
	pid, err := strconv.Atoi(strings.TrimSpace(string(mustRead(t, recFile))))
	if err != nil || pid <= 0 {
		t.Fatalf("inline stop_command did not receive PID as $1: %q", mustRead(t, recFile))
	}
	waitFor(t, "backend death", 5*time.Second, func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})
}

// TestM3SignalShutdown: real SIGTERM to the process must be caught (REQ-18),
// the backend stopped, and Run must return 0.
func TestM3SignalShutdown(t *testing.T) {
	runFile := filepath.Join(t.TempDir(), "runs.txt")
	setenv(t, "MOCK_RUN_FILE", runFile)
	setenv(t, "MOCK_HEALTH_STATUS", "")
	bport := freePort(t)
	like := defaultLike(bport)
	addr, _, codeCh := runServer(t, like)

	if status, _, _ := httpViaProxy(t, addr, "GET", "/echo", nil, nil); status != 200 {
		t.Fatalf("initial request failed: %d", status)
	}
	waitFor(t, "backend run", 5*time.Second, func() bool {
		_, err := os.Stat(runFile)
		return err == nil
	})
	pid, _ := strconv.Atoi(strings.Fields(string(mustRead(t, runFile)))[1])

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("expected exit 0 on SIGTERM, got %d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return on SIGTERM")
	}
	waitFor(t, "backend stopped on SIGTERM", 5*time.Second, func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
