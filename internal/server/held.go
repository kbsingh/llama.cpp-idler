package server

import (
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"
)

// heldConn is an accepted client connection waiting for a backend slot
// (during cold start or when all slots are busy).
type heldConn struct {
	conn  net.Conn
	since time.Time
}

// write503 sends the single synthesized HTTP response LCI ever produces
// (REQ-2, exact bytes in docs/requirements.md §External interfaces).
func write503(c net.Conn) {
	body := "lci: backend unavailable, retry later\n"
	_, _ = fmt.Fprintf(c, "HTTP/1.1 503 Service Unavailable\r\n"+
		"Content-Type: text/plain\r\n"+
		"Retry-After: 30\r\n"+
		"Connection: close\r\n"+
		"Content-Length: %d\r\n\r\n%s", len(body), body)
}

// connAlive reports whether the peer has not disconnected, using a
// non-blocking MSG_PEEK (via RawConn.Control, which does not wait on the
// poller) so no request bytes are consumed (REQ-10).
func connAlive(c net.Conn) bool {
	tc, ok := c.(*net.TCPConn)
	if !ok {
		return true
	}
	rc, err := tc.SyscallConn()
	if err != nil {
		return false
	}
	alive := true
	cerr := rc.Control(func(fd uintptr) {
		var b [1]byte
		n, _, rerr := syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		switch {
		case rerr == nil && n == 0:
			alive = false // EOF: peer closed
		case rerr != nil && !errors.Is(rerr, syscall.EAGAIN) && !errors.Is(rerr, syscall.EWOULDBLOCK):
			alive = false
		}
	})
	if cerr != nil {
		return false
	}
	return alive
}
