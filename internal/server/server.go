// Package server contains the LCI proxy server. M1 implements only the
// preflight (fresh-start port checks, REQ-17); proxying lands in M2 and
// backend lifecycle in M3.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/kbsingh/llama.cpp-idler/internal/config"
)

// Preflight enforces the fresh-start rule (REQ-17): the listen address must
// be bindable, and nothing may already be listening on the backend address.
// On success it returns the bound listener; on failure the caller exits 2.
func Preflight(cfg *config.Config, logger *slog.Logger) (net.Listener, error) {
	lc := net.ListenConfig{}
	l, err := lc.Listen(context.Background(), "tcp", cfg.ListenAddr())
	if err != nil {
		return nil, fmt.Errorf("cannot bind listen address %s: %w", cfg.ListenAddr(), err)
	}
	conn, err := net.DialTimeout("tcp", cfg.BackendAddr(), 500*time.Millisecond)
	if err == nil {
		conn.Close()
		l.Close()
		return nil, fmt.Errorf("backend address %s is already in use (fresh start required)", cfg.BackendAddr())
	}
	// Any dial error means nothing accepted the connection: the port is free.
	logger.Debug("backend port free", "addr", cfg.BackendAddr())
	return l, nil
}

// AcceptDiscard is the M1 placeholder accept loop: connections are closed
// immediately. Real proxying lands in M2.
func AcceptDiscard(l net.Listener, logger *slog.Logger) {
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			logger.Warn("accept failed", "err", err)
			continue
		}
		logger.Debug("closing connection (proxy not implemented yet)", "remote", c.RemoteAddr().String())
		c.Close()
	}
}
