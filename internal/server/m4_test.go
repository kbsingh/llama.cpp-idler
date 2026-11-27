package server

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// M4: robustness — races, crashes at bad moments, hold cap under load,
// chaos, goroutine leaks.

// TestM4ShutdownArrivalRace hammers connections while the idle timer fires:
// every connection must either be served (after a fresh start) or closed —
// never forwarded into a dying backend, and the server must stay consistent.
func TestM4ShutdownArrivalRace(t *testing.T) {
	setenv(t, "MOCK_HEALTH_STATUS", "")
	bport := freePort(t)
	like := defaultLike(bport)
	like.idle = 1
	like.attempts = 10
	like.gaps = []int{1}
	addr, s, codeCh := runServer(t, like)
	defer func() { s.shutdown <- 0; <-codeCh }()

	// get it READY once
	if status, _, _ := httpViaProxy(t, addr, "GET", "/echo", nil, nil); status != 200 {
		t.Fatal("initial request failed")
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 200)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c, err := net.DialTimeout("tcp", addr, 2*time.Second)
			if err != nil {
				return // closed during shutdown is acceptable
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(20 * time.Second))
			fmt.Fprintf(c, "POST /echo HTTP/1.1\r\nHost: b\r\nContent-Length: 3\r\nConnection: close\r\n\r\nhey")
			buf := make([]byte, 4096)
			n, err := c.Read(buf)
			if err != nil {
				return // conn closed by idle shutdown: acceptable
			}
			if !strings.Contains(string(buf[:n]), "hey") {
				errCh <- fmt.Errorf("goroutine %d: corrupted response %q", i, buf[:n])
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	// Server must still be functional afterwards.
	waitFor(t, "server still serving after race", 20*time.Second, func() bool {
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			return false
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(15 * time.Second))
		fmt.Fprintf(c, "POST /echo HTTP/1.1\r\nHost: b\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
		buf := make([]byte, 4096)
		n, err := c.Read(buf)
		return err == nil && strings.Contains(string(buf[:n]), "ok")
	})
}

// TestM4StopWhileStarting: shutdown during STARTING must kill the in-flight
// child and exit 0 with no orphans.
func TestM4StopWhileStarting(t *testing.T) {
	runFile := filepath.Join(t.TempDir(), "runs.txt")
	setenv(t, "MOCK_RUN_FILE", runFile)
	setenv(t, "MOCK_READY_DELAY_MS", "8000") // never ready in time
	setenv(t, "MOCK_HEALTH_STATUS", "")
	bport := freePort(t)
	like := defaultLike(bport)
	like.readyTimeout = 30
	like.attempts = 5
	like.gaps = []int{1}
	addr, s, codeCh := runServer(t, like)

	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET /echo HTTP/1.1\r\nHost: b\r\n\r\n") // triggers STARTING

	waitFor(t, "backend spawn", 5*time.Second, func() bool {
		_, err := os.Stat(runFile)
		return err == nil
	})
	pid, _ := strconv.Atoi(strings.Fields(string(mustRead(t, runFile)))[1])

	time.Sleep(500 * time.Millisecond) // let STARTING settle
	select {
	case s.shutdown <- 0:
	case <-time.After(2 * time.Second):
		t.Fatal("could not request shutdown")
	}
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("server did not exit on shutdown during STARTING")
	}
	// No orphan: the in-flight child must be dead.
	waitFor(t, "child killed on shutdown", 5*time.Second, func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	})
}

// TestM4HoldCap503: a held connection older than max_hold_sec gets the 503
// even while the retry ladder is still running.
func TestM4HoldCap503(t *testing.T) {
	setenv(t, "MOCK_HEALTH_STATUS", "503") // backend never ready
	bport := freePort(t)
	like := defaultLike(bport)
	like.readyTimeout = 30 // long: ladder still running when cap fires
	like.attempts = 5
	like.gaps = []int{1}
	like.maxHold = 2
	addr, s, codeCh := runServer(t, like)
	defer func() { s.shutdown <- 0; <-codeCh }()

	start := time.Now()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /echo HTTP/1.1\r\nHost: b\r\n\r\n")
	buf := make([]byte, 4096)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("no response on held conn: %v", err)
	}
	if !strings.Contains(string(buf[:n]), "503 Service Unavailable") {
		t.Fatalf("expected 503 at hold cap, got %q", buf[:n])
	}
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("hold cap fired too late: %s", elapsed)
	}
}

// TestM4Chaos: concurrent clients, random backend crashes, idle cycling.
// Asserts no panic, no deadlock, and no goroutine leak at the end.
func TestM4Chaos(t *testing.T) {
	runFile := filepath.Join(t.TempDir(), "runs.txt")
	setenv(t, "MOCK_RUN_FILE", runFile)
	setenv(t, "MOCK_CRASH_AFTER_MS", "3000") // backend dies mid-test
	setenv(t, "MOCK_HEALTH_STATUS", "")
	bport := freePort(t)
	like := defaultLike(bport)
	like.idle = 2
	like.attempts = 10
	like.gaps = []int{1}
	addr, s, codeCh := runServer(t, like)

	base := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				c, err := net.DialTimeout("tcp", addr, 2*time.Second)
				if err != nil {
					continue
				}
				c.SetDeadline(time.Now().Add(15 * time.Second))
				fmt.Fprintf(c, "POST /echo HTTP/1.1\r\nHost: b\r\nContent-Length: 4\r\nConnection: close\r\n\r\nping")
				buf := make([]byte, 4096)
				n, err := c.Read(buf)
				if err == nil && !strings.Contains(string(buf[:n]), "ping") {
					t.Errorf("corrupted response: %q", buf[:n])
				}
				c.Close()
				time.Sleep(100 * time.Millisecond)
			}
		}(i)
	}
	wg.Wait()

	s.shutdown <- 0
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	case <-time.After(25 * time.Second):
		t.Fatal("server hung during chaos shutdown")
	}

	// Goroutine leak check: count must return near baseline.
	waitFor(t, "goroutines to drain", 5*time.Second, func() bool {
		return runtime.NumGoroutine() <= base+5
	})
	if n := runtime.NumGoroutine(); n > base+5 {
		t.Fatalf("goroutine leak: base=%d now=%d", base, n)
	}
}
