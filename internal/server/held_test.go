package server

import (
	"net"
	"testing"
	"time"
)

// TestConnAlive verifies the MSG_PEEK liveness probe: alive while the peer is
// connected and silent, dead after the peer closes (REQ-10).
func TestConnAlive(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	srvCh := make(chan net.Conn, 1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			srvCh <- c
		}
	}()

	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	srv := <-srvCh

	// Peer connected but silent: non-blocking probe reports alive.
	if !connAlive(srv) {
		t.Fatal("connAlive reported dead for a connected silent peer")
	}

	c.Close() // peer disconnects -> probe must report dead once FIN arrives
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !connAlive(srv) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("connAlive did not notice peer close")
}

// TestConnAliveAfterClose probes a connection whose peer already closed
// before the probe started (the server-side ordering in handleTick).
func TestConnAliveAfterClose(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	srvCh := make(chan net.Conn, 1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			srvCh <- c
		}
	}()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	srv := <-srvCh
	c.Close()
	time.Sleep(200 * time.Millisecond) // ensure FIN arrived
	done := make(chan bool, 1)
	go func() { done <- connAlive(srv) }()
	select {
	case a := <-done:
		if a {
			t.Fatal("connAlive reported alive for already-closed peer")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("connAlive hung on already-closed peer")
	}
}
