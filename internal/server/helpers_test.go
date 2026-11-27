package server

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/kbsingh/llama.cpp-idler/internal/config"
)

var mockBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "lci-testbin")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	mockBin = filepath.Join(dir, "mockbackend")
	build := exec.Command("go", "build", "-o", mockBin, "github.com/kbsingh/llama.cpp-idler/internal/testutil/mockbackend")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building mockbackend:", err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// testConfig returns a valid config for tests; start_command defaults to the
// mock backend binary (it reads LCI_BACKEND_PORT from the env LCI provides).
func testConfig(listenPort, backendPort int) *config.Config {
	return &config.Config{
		ListenIP:             "127.0.0.1",
		ListenPort:           listenPort,
		BackendHost:          "127.0.0.1",
		BackendPort:          backendPort,
		StartCommand:         mockBin,
		IdleTimeoutSec:       30,
		ReadinessPath:        "/health",
		ReadinessStatus:      200,
		ReadinessPollSec:     1,
		ReadinessTimeoutSec:  10,
		MaxHoldSec:           30,
		MaxConcurrentBackend: 4,
		StartAttempts:        3,
		StartRetryGapsSec:    []int{1},
		LogLevel:             "debug",
	}
}

// startMock runs the mock backend directly (for M2 tests where the backend is
// assumed up). Returns its port and a stop function.
func startMock(t *testing.T, extraEnv ...string) (int, func()) {
	t.Helper()
	port := freePort(t)
	cmd := exec.Command(mockBin)
	cmd.Env = append(os.Environ(), "LCI_BACKEND_PORT="+strconv.Itoa(port))
	cmd.Env = append(cmd.Env, extraEnv...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, port, 5*time.Second)
	return port, func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
}

func waitHealthy(t *testing.T, port int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("mock backend on port %d not healthy within %s", port, timeout)
}

// startServer binds the listen address and runs a Server in the background.
// Preflight is tested separately; here ports are chosen free, and M2 tests
// pre-start the mock on the backend port (which real Preflight would reject).
// Returns the listen address, the server, and a stop function that shuts Run
// down and returns its exit code.
func startServer(t *testing.T, cfg *config.Config) (string, *Server, func() int) {
	t.Helper()
	l, err := net.Listen("tcp", cfg.ListenAddr())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := New(cfg, testLogger())
	codeCh := make(chan int, 1)
	go func() { codeCh <- s.Run(l) }()
	return l.Addr().String(), s, func() int {
		s.shutdown <- 0
		select {
		case code := <-codeCh:
			l.Close()
			return code
		case <-time.After(20 * time.Second):
			t.Fatal("server did not stop in time")
			return -1
		}
	}
}

// startServerWithLogger is startServer with an injected logger (M5
// transcript test).
func startServerWithLogger(t *testing.T, cfg *config.Config, logger *slog.Logger) (string, *Server, func() int) {
	t.Helper()
	l, err := net.Listen("tcp", cfg.ListenAddr())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := New(cfg, logger)
	codeCh := make(chan int, 1)
	go func() { codeCh <- s.Run(l) }()
	return l.Addr().String(), s, func() int {
		s.shutdown <- 0
		select {
		case code := <-codeCh:
			l.Close()
			return code
		case <-time.After(20 * time.Second):
			t.Fatal("server did not stop in time")
			return -1
		}
	}
}

// forceState sets actor state directly (white-box, M2 tests).
func forceState(t *testing.T, s *Server, st State) {
	t.Helper()
	done := make(chan struct{})
	select {
	case s.testCh <- func(s *Server) { s.state = st; s.touch() }:
		close(done)
	case <-time.After(3 * time.Second):
		t.Fatal("forceState: actor loop not responding")
	}
	<-done
}

// inspect reads actor state (white-box).
func inspect(t *testing.T, s *Server) (State, int) {
	t.Helper()
	type res struct {
		st State
		q  int
	}
	ch := make(chan res, 1)
	select {
	case s.testCh <- func(s *Server) { ch <- res{s.state, len(s.queue)} }:
	case <-time.After(3 * time.Second):
		t.Fatal("inspect: actor loop not responding")
	}
	select {
	case r := <-ch:
		return r.st, r.q
	case <-time.After(3 * time.Second):
		t.Fatal("inspect: no result")
		return -1, -1
	}
}

// httpViaProxy performs a request through the proxy and returns status,
// headers, body.
func httpViaProxy(t *testing.T, proxyAddr, method, path string, body []byte, headers map[string]string) (int, http.Header, []byte) {
	t.Helper()
	c, err := net.DialTimeout("tcp", proxyAddr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	req := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: backend\r\nContent-Length: %d\r\nConnection: close\r\n", method, path, len(body))
	for k, v := range headers {
		req += k + ": " + v + "\r\n"
	}
	req += "\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatalf("write request: %v", err)
	}
	if len(body) > 0 {
		if _, err := c.Write(body); err != nil {
			t.Fatalf("write body: %v", err)
		}
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, resp.Header, b
}
