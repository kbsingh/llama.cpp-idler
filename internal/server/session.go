package server

import (
	"net"
	"sync"
)

// runSession relays bytes between client and upstream until both directions
// finish, then closes both and releases the backend slot. It never buffers
// a whole message: a fixed 32 KiB buffer is reused per direction.
func (s *Server) runSession(client, up net.Conn) {
	setNoDelay(client)
	setNoDelay(up)
	s.touch()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.copy(up, client) // client -> upstream
		closeWrite(up)
	}()
	go func() {
		defer wg.Done()
		s.copy(client, up) // upstream -> client
		closeWrite(client)
	}()
	wg.Wait()
	client.Close()
	up.Close()
	s.removeOpen(client)
	<-s.slots // release the backend slot, may unblock the next queued conn
	select {
	case s.sessDone <- struct{}{}:
	default:
	}
	s.logger.Debug("session done", "remote", client.RemoteAddr().String())
}

// copy reads from src and writes to dst, resetting the idle timer on every
// byte (REQ-5). Returns on error or EOF.
func (s *Server) copy(dst, src net.Conn) {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			s.touch()
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func setNoDelay(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
}

// closeWrite propagates half-close (REQ-4): EOF on one side becomes
// shutdown(WR) on the peer.
func closeWrite(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
}
