package server

import (
	"log/slog"
	"net"
	"os"
	"testing"

	"github.com/kbsingh/llama.cpp-idler/internal/config"
)

func testLogger() *slog.Logger {
	if os.Getenv("LCI_TEST_DEBUG") != "" {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return slog.New(slog.NewTextHandler(discardWriter{}, nil))
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// freePort returns a currently-free loopback TCP port.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func cfgFor(listenPort, backendPort int) *config.Config {
	return &config.Config{
		ListenIP:    "127.0.0.1",
		ListenPort:  listenPort,
		BackendHost: "127.0.0.1",
		BackendPort: backendPort,
	}
}

func TestPreflightOK(t *testing.T) {
	l, err := Preflight(cfgFor(freePort(t), freePort(t)), testLogger())
	if err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	l.Close()
}

func TestPreflightBackendPortBusy(t *testing.T) {
	// Occupy the backend port with a real listener (REQ-17: exit 2).
	occ, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occ.Close()
	backendPort := occ.Addr().(*net.TCPAddr).Port

	_, err = Preflight(cfgFor(freePort(t), backendPort), testLogger())
	if err == nil {
		t.Fatal("expected error when backend port is occupied")
	}
}

func TestPreflightListenPortBusy(t *testing.T) {
	occ, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occ.Close()
	listenPort := occ.Addr().(*net.TCPAddr).Port

	_, err = Preflight(cfgFor(listenPort, freePort(t)), testLogger())
	if err == nil {
		t.Fatal("expected error when listen port is occupied")
	}
}
