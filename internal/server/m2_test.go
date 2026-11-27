package server

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"
)

// M2: the backend is assumed up (mock started directly, state forced READY).

func TestM2TransparentEcho(t *testing.T) {
	bport, stopMock := startMock(t)
	defer stopMock()
	cfg := testConfig(freePort(t), bport)
	addr, s, stopSrv := startServer(t, cfg)
	defer stopSrv()
	forceState(t, s, StateReady)

	status, hdr, body := httpViaProxy(t, addr, "POST", "/echo", []byte("hello lci"), nil)
	if status != 200 || hdr.Get("X-Echo") != "1" || string(body) != "hello lci" {
		t.Fatalf("bad echo: status=%d hdr=%v body=%q", status, hdr, body)
	}
}

func TestM2LargePayload(t *testing.T) {
	bport, stopMock := startMock(t)
	defer stopMock()
	cfg := testConfig(freePort(t), bport)
	addr, s, stopSrv := startServer(t, cfg)
	defer stopSrv()
	forceState(t, s, StateReady)

	payload := make([]byte, 5<<20)
	rand.Read(payload)
	status, _, body := httpViaProxy(t, addr, "POST", "/echo", payload, nil)
	if status != 200 || !bytes.Equal(body, payload) {
		t.Fatalf("large payload corrupted: status=%d len=%d", status, len(body))
	}
}

func TestM2StreamingPassthrough(t *testing.T) {
	bport, stopMock := startMock(t)
	defer stopMock()
	cfg := testConfig(freePort(t), bport)
	addr, s, stopSrv := startServer(t, cfg)
	defer stopSrv()
	forceState(t, s, StateReady)

	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /stream HTTP/1.1\r\nHost: b\r\nX-Order: s1\r\n\r\n")
	buf := make([]byte, 4096)
	got := 0
	for i := 0; i < 3; i++ {
		n, err := c.Read(buf)
		if err != nil {
			t.Fatalf("stream read: %v", err)
		}
		got += n
		if bytes.Contains(buf[:n], []byte("data: chunk-")) {
			break
		}
	}
	if got == 0 {
		t.Fatal("no stream data received")
	}
}

func TestM2HalfClosePropagates(t *testing.T) {
	bport, stopMock := startMock(t)
	defer stopMock()
	cfg := testConfig(freePort(t), bport)
	addr, s, stopSrv := startServer(t, cfg)
	defer stopSrv()
	forceState(t, s, StateReady)

	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	body := []byte("half-close-body")
	fmt.Fprintf(c, "POST /echo HTTP/1.1\r\nHost: b\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(body))
	if _, err := c.Write(body); err != nil {
		t.Fatal(err)
	}
	// Half-close: signal EOF to the proxy; the backend must still answer.
	if tc, ok := c.(*net.TCPConn); ok {
		if err := tc.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("read after half-close: %v", err)
	}
	if !bytes.Contains(resp, body) {
		t.Fatalf("response missing echoed body: %q", resp)
	}
}

func TestM2IdleShutdownClosesConns(t *testing.T) {
	bport, stopMock := startMock(t)
	defer stopMock()
	cfg := testConfig(freePort(t), bport)
	cfg.IdleTimeoutSec = 1
	addr, s, stopSrv := startServer(t, cfg)
	defer stopSrv()
	forceState(t, s, StateReady)

	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	httpViaProxy(t, addr, "GET", "/echo", nil, nil) // generate some traffic

	// After the idle timeout with no traffic, the open conn must be closed.
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = c.Read(make([]byte, 1))
	if err == nil {
		t.Fatal("expected connection to be closed after idle shutdown")
	}
	st, _ := inspect(t, s)
	if st != StateDown {
		t.Fatalf("expected DOWN after idle shutdown, got %s", st)
	}
}

func TestM2IdleTimerResetsOnTraffic(t *testing.T) {
	bport, stopMock := startMock(t)
	defer stopMock()
	cfg := testConfig(freePort(t), bport)
	cfg.IdleTimeoutSec = 2
	addr, s, stopSrv := startServer(t, cfg)
	defer stopSrv()
	forceState(t, s, StateReady)

	for i := 0; i < 6; i++ {
		httpViaProxy(t, addr, "GET", "/echo", nil, nil)
		time.Sleep(400 * time.Millisecond)
	}
	if st, _ := inspect(t, s); st != StateReady {
		t.Fatalf("idle timer should have been reset by traffic, state=%s", st)
	}
	// Now go quiet: shutdown must fire.
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if st, _ := inspect(t, s); st == StateDown {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("idle shutdown did not fire after traffic stopped")
}

func TestM2ConcurrencyLimitFIFO(t *testing.T) {
	bport, stopMock := startMock(t)
	defer stopMock()
	cfg := testConfig(freePort(t), bport)
	cfg.MaxConcurrentBackend = 2
	addr, s, stopSrv := startServer(t, cfg)
	defer stopSrv()
	forceState(t, s, StateReady)

	conns := make([]net.Conn, 4)
	for i := range conns {
		c, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
		fmt.Fprintf(c, "GET /stream HTTP/1.1\r\nHost: b\r\nX-Order: %d\r\n\r\n", i+1)
	}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()

	stats := func() (int, []string) {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/stats", bport))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		json.NewDecoder(resp.Body).Decode(&m)
		var ord []string
		if o, ok := m["order"].([]any); ok {
			for _, v := range o {
				ord = append(ord, v.(string))
			}
		}
		return int(m["active"].(float64)), ord
	}

	waitFor := func(wantActive int, wantOrder []string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			a, o := stats()
			if a == wantActive && fmt.Sprint(o) == fmt.Sprint(wantOrder) {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		a, o := stats()
		t.Fatalf("stats: got active=%d order=%v, want active=%d order=%v", a, o, wantActive, wantOrder)
	}

	waitFor(2, []string{"1", "2"}) // only 2 slots; 3 and 4 queued, FIFO
	if _, q := inspect(t, s); q != 2 {
		t.Fatalf("expected 2 queued, got %d", q)
	}
	conns[0].Close() // free a slot -> conn 3 released next, in FIFO order
	waitFor(2, []string{"1", "2", "3"})
	conns[1].Close()
	waitFor(2, []string{"1", "2", "3", "4"})
}

func TestM2HeldClientDisconnectDropped(t *testing.T) {
	cfg := testConfig(freePort(t), freePort(t))
	cfg.IdleTimeoutSec = 1 // fast ticks for the sweeper
	addr, s, stopSrv := startServer(t, cfg)
	defer stopSrv()
	forceState(t, s, StateStarting) // held queue active, no child (M2 scope)

	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	waitQueued := func(want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, q := inspect(t, s); q == want {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		_, q := inspect(t, s)
		t.Fatalf("queued: got %d, want %d", q, want)
	}
	waitQueued(1)
	c.Close() // client gives up while held
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, q := inspect(t, s); q == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("disconnected held client was not dropped")

}

var _ = strconv.Itoa
