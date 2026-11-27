// Package e2e runs the real lci binary (via run-lci.sh) against the mock
// backend and verifies the full user-facing story end to end (M6).
package e2e

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var (
	repoRoot string
	lciBin   string
	mockBin  string
)

func TestMain(m *testing.M) {
	var err error
	repoRoot, err = filepath.Abs("../..")
	if err != nil {
		panic(err)
	}
	dir, err := os.MkdirTemp("", "lci-e2e")
	if err != nil {
		panic(err)
	}
	lciBin = filepath.Join(dir, "lci")
	mockBin = filepath.Join(dir, "mockbackend")
	for _, b := range []struct{ out, pkg string }{
		{lciBin, "./cmd/lci"},
		{mockBin, "./internal/testutil/mockbackend"},
	} {
		cmd := exec.Command("go", "build", "-o", b.out, b.pkg)
		cmd.Dir = repoRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build %s: %v\n%s", b.pkg, err, out)
			os.Exit(1)
		}
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type logBuf struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *logBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuf) contains(s string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Contains(b.buf.String(), s)
}

func (b *logBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// writeConfig renders a TOML config for the e2e runs.
func writeConfig(t *testing.T, listenPort, backendPort, idleSec int, extra string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "lci.toml")
	body := fmt.Sprintf(`
listen_ip = "127.0.0.1"
listen_port = %d
backend_host = "127.0.0.1"
backend_port = %d
start_command = %q
idle_timeout_sec = %d
readiness_poll_sec = 1
readiness_timeout_sec = 1
max_hold_sec = 30
max_concurrent_backend = 4
start_attempts = 2
start_retry_gaps_sec = [1]
log_level = "debug"
%s
`, listenPort, backendPort, mockBin, idleSec, extra)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// startLCI launches the real binary through run-lci.sh.
func startLCI(t *testing.T, configPath string, extraEnv ...string) (*exec.Cmd, *logBuf, string) {
	t.Helper()
	lb := &logBuf{}
	cmd := exec.Command(filepath.Join(repoRoot, "run-lci.sh"))
	cmd.Env = append(os.Environ(),
		"LCI_BIN="+lciBin,
		"LCI_CONFIG="+configPath,
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.Stdout = lb
	cmd.Stderr = lb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// wait for the listen port
	cfg, _ := os.ReadFile(configPath)
	port := 0
	for _, line := range strings.Split(string(cfg), "\n") {
		if strings.HasPrefix(line, "listen_port") {
			port, _ = strconv.Atoi(strings.TrimSpace(strings.Split(line, "=")[1]))
		}
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			c.Close()
			return cmd, lb, addr
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("lci did not start listening on %s\nlog:\n%s", addr, lb.String())
	return nil, nil, ""
}

func proxyClient(addr string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", addr)
			},
		},
		Timeout: 30 * time.Second,
	}
}

func echo(t *testing.T, c *http.Client, body string) {
	t.Helper()
	resp, err := c.Post("http://backend/echo", "text/plain", strings.NewReader(body))
	if err != nil {
		t.Fatalf("echo request: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(b) != body {
		t.Fatalf("echo: status=%d body=%q", resp.StatusCode, b)
	}
}

// TestE2EFullStory: cold start -> warm -> stream -> idle stop -> cold start
// again -> SIGTERM exits 0 with a clean log transcript.
func TestE2EFullStory(t *testing.T) {
	cfgPath := writeConfig(t, freePort(t), freePort(t), 2, "")
	cmd, lb, addr := startLCI(t, cfgPath, "MOCK_HEALTH_STATUS=")
	c := proxyClient(addr)

	echo(t, c, "cold") // cold start
	echo(t, c, "warm") // warm

	// streaming passes through
	resp, err := c.Get("http://backend/stream")
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(resp.Body)
	for i := 0; i < 3; i++ {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("stream chunk %d: %v", i, err)
		}
		if strings.TrimSpace(line) == "" {
			i-- // blank SSE separator line
			continue
		}
		if !strings.Contains(line, "data: chunk-") {
			t.Fatalf("stream chunk %d: line=%q", i, line)
		}
	}
	resp.Body.Close()

	// long stream keeps the backend alive past the idle timeout (traffic resets)
	resp2, err := c.Get("http://backend/stream")
	if err != nil {
		t.Fatal(err)
	}
	br2 := bufio.NewReader(resp2.Body)
	deadline := time.Now().Add(6 * time.Second) // idle is 2s
	chunks := 0
	for time.Now().Before(deadline) {
		line, err := br2.ReadString('\n')
		if err != nil {
			t.Fatalf("stream cut while traffic flowing: %v", err)
		}
		if strings.Contains(line, "data: chunk-") {
			chunks++
		}
	}
	resp2.Body.Close()
	if chunks < 5 {
		t.Fatalf("expected continuous stream, got %d chunks in 6s", chunks)
	}

	// idle stop (no traffic for 2s after streams closed)
	waitLog(t, lb, "idle_shutdown", 10*time.Second)
	waitLog(t, lb, "backend stopped", 10*time.Second)

	// fresh cold start works
	echo(t, c, "after-idle")

	// SIGTERM -> clean exit 0
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		if err != nil {
			t.Fatalf("lci exited with error on SIGTERM: %v\nlog:\n%s", err, lb.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("lci did not exit on SIGTERM")
	}
	waitLog(t, lb, "shutdown", 2*time.Second)
	for _, want := range []string{"start_attempt", "ready", "cold_start_ms", "idle_shutdown", "stop", "backend stopped", "shutdown"} {
		if !lb.contains(want) {
			t.Errorf("log missing %q", want)
		}
	}
}

// TestE2ENeverReady503Exit3: backend never becomes ready -> held client gets
// 503+Retry-After and the process exits 3.
func TestE2ENeverReady503Exit3(t *testing.T) {
	cfgPath := writeConfig(t, freePort(t), freePort(t), 2, "")
	cmd, lb, addr := startLCI(t, cfgPath, "MOCK_HEALTH_STATUS=503")
	c := proxyClient(addr)
	resp, err := c.Get("http://backend/echo")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatalf("expected 503, got %d (body %q)", resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") != "30" {
		t.Fatalf("expected Retry-After: 30, got %q", resp.Header.Get("Retry-After"))
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 3 {
			t.Fatalf("expected exit 3, got err=%v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("lci did not exit 3 after ladder exhaustion")
	}
	if !lb.contains("held_503") {
		t.Errorf("log missing held_503")
	}
}

// TestE2ELoad: 100 sequential + 20 concurrent requests, RSS must stay flat.
func TestE2ELoad(t *testing.T) {
	cfgPath := writeConfig(t, freePort(t), freePort(t), 60, "")
	cmd, _, addr := startLCI(t, cfgPath, "MOCK_HEALTH_STATUS=")
	defer func() {
		cmd.Process.Signal(syscall.SIGTERM)
		cmd.Wait()
	}()
	c := proxyClient(addr)

	echo(t, c, "warmup") // get backend up first
	rss := func() int {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", cmd.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				f := strings.Fields(line)
				kb, _ := strconv.Atoi(f[1])
				return kb
			}
		}
		t.Fatal("no VmRSS")
		return 0
	}
	before := rss()

	for i := 0; i < 100; i++ {
		echo(t, c, fmt.Sprintf("seq-%d", i))
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, err := c.Post("http://backend/echo", "text/plain", strings.NewReader(fmt.Sprintf("conc-%d", i)))
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != 200 || string(b) != fmt.Sprintf("conc-%d", i) {
				errCh <- fmt.Errorf("conc-%d: status=%d body=%q", i, resp.StatusCode, b)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	after := rss()
	if after > before+4096 { // allow 4 MiB noise
		t.Fatalf("RSS grew: before=%d kB after=%d kB", before, after)
	}
	t.Logf("RSS flat: before=%d kB after=%d kB", before, after)
}

func waitLog(t *testing.T, lb *logBuf, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if lb.contains(want) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("log never contained %q\n--- log ---\n%s", want, lb.String())
}
