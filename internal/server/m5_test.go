package server

import (
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// M5: observability and examples.

// safeBuffer is a goroutine-safe log sink for transcript assertions.
type safeBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestM5LifecycleLogTranscript drives a full cold start -> idle stop ->
// cold start -> shutdown cycle and asserts the lifecycle events and timings
// all appear in the stderr log (docs/architecture.md §Observability).
func TestM5LifecycleLogTranscript(t *testing.T) {
	setenv(t, "MOCK_HEALTH_STATUS", "")
	var logBuf safeBuffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	cfg := testConfig(freePort(t), freePort(t))
	cfg.IdleTimeoutSec = 1
	addr, s, stop := startServerWithLogger(t, cfg, logger)

	if status, _, body := httpViaProxy(t, addr, "POST", "/echo", []byte("one"), nil); status != 200 || string(body) != "one" {
		t.Fatalf("cold-start request failed: %d %q", status, body)
	}
	// idle stop
	waitFor(t, "idle shutdown", 8*time.Second, func() bool {
		st, _ := inspect(t, s)
		return st == StateDown
	})
	// second cold start
	if status, _, body := httpViaProxy(t, addr, "POST", "/echo", []byte("two"), nil); status != 200 || string(body) != "two" {
		t.Fatalf("second cold-start request failed: %d %q", status, body)
	}
	if code := stop(); code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}

	out := logBuf.String()
	for _, want := range []string{
		"start_attempt", "run_id", "ready", "cold_start_ms",
		"held", "released", "idle_shutdown", "stop", "backend stopped",
		"backend_output", "shutdown requested",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log transcript missing %q\n--- transcript ---\n%s", want, out)
		}
	}
}

// TestM5ExampleScriptsE2E runs the real examples/start-direct.sh and
// examples/stop-direct.sh (with the mock backend substituted for
// llama-server) through a full serve -> idle-stop -> serve cycle.
func TestM5ExampleScriptsE2E(t *testing.T) {
	runFile := filepath.Join(t.TempDir(), "runs.txt")
	setenv(t, "MOCK_RUN_FILE", runFile)
	setenv(t, "MOCK_HEALTH_STATUS", "")

	exDir, err := filepath.Abs("../../examples")
	if err != nil {
		t.Fatal(err)
	}
	startScript := filepath.Join(exDir, "start-direct.sh")
	stopScript := filepath.Join(exDir, "stop-direct.sh")
	for _, f := range []string{startScript, stopScript} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("example script missing: %s", f)
		}
	}
	// start-direct.sh execs $LLAMA_SERVER_BIN with -m $LCI_MODEL ...; the mock
	// ignores argv and reads LCI_BACKEND_PORT from LCI's env.
	setenv(t, "LLAMA_SERVER_BIN", mockBin)
	setenv(t, "LCI_MODEL", "/tmp/dummy.gguf")

	cfg := testConfig(freePort(t), freePort(t))
	cfg.StartCommand = startScript
	cfg.StopCommand = stopScript
	cfg.IdleTimeoutSec = 1
	addr, s, stop := startServer(t, cfg)
	defer func() { stop() }()

	if status, _, body := httpViaProxy(t, addr, "POST", "/echo", []byte("via-examples"), nil); status != 200 || string(body) != "via-examples" {
		t.Fatalf("request via example start script failed: %d %q", status, body)
	}
	// idle stop must run stop-direct.sh and kill the mock
	waitFor(t, "idle stop", 8*time.Second, func() bool {
		st, _ := inspect(t, s)
		return st == StateDown
	})
	waitFor(t, "mock backend dead after stop-direct.sh", 5*time.Second, func() bool {
		b, err := os.ReadFile(runFile)
		if err != nil || len(b) == 0 {
			return false
		}
		fields := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
		pid, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return false
		}
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})
	// and a fresh cold start still works
	if status, _, body := httpViaProxy(t, addr, "POST", "/echo", []byte("again"), nil); status != 200 || string(body) != "again" {
		t.Fatalf("request after example idle stop failed: %d %q", status, body)
	}
}
