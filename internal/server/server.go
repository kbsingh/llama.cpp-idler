// Package server implements the LCI proxy server: a raw-TCP pass-through
// in front of one llama.cpp backend, with idle shutdown and on-demand
// cold start. See docs/architecture.md.
//
// Concurrency model: a single actor loop (Run) owns the backend state
// machine, the hold queue, and the slot accounting. Sessions, the accept
// loop, the readiness prober, and child Wait goroutines communicate with
// the loop exclusively through channels, so no state needs locking.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/kbsingh/llama.cpp-idler/internal/config"
)

// State is the backend FSM state (docs/architecture.md §Backend state machine).
type State int

const (
	StateDown State = iota
	StateStarting
	StateReady
	StateStopping
)

func (s State) String() string {
	switch s {
	case StateDown:
		return "DOWN"
	case StateStarting:
		return "STARTING"
	case StateReady:
		return "READY"
	case StateStopping:
		return "STOPPING"
	}
	return "UNKNOWN"
}

// dialResult reports the outcome of connecting a held connection upstream.
type dialResult struct {
	h   *heldConn
	up  net.Conn
	err error
}

// peekResult reports a held connection liveness probe (REQ-10). Probes run
// in their own goroutines because RawConn.Read parks until the fd is
// readable; results come back through peekCh.
type peekResult struct {
	h     *heldConn
	alive bool
}

// Server is the LCI proxy server.
type Server struct {
	cfg    *config.Config
	logger *slog.Logger

	// channels into the actor loop
	incoming  chan net.Conn
	childExit chan exitEvent
	readyCh   chan int
	failCh    chan int
	retryCh   chan int
	dialCh    chan dialResult
	peekCh    chan peekResult
	sessDone  chan struct{}
	shutdown  chan int // test/shutdown hook: stop everything, return code
	testCh    chan func(*Server)

	// actor-owned state (only touched inside the Run loop, or via testCh)
	state        State
	child        *childProc
	attempt      int
	episodeStart time.Time
	probeCancel  context.CancelFunc
	queue        []*heldConn
	peeking      map[*heldConn]bool
	dialing      bool

	slots chan struct{} // semaphore, cap = cfg.MaxConcurrentBackend

	lastActivity atomic.Int64

	openMu sync.Mutex
	open   map[net.Conn]struct{} // all live client conns (held + in session)
}

// New creates a Server. Run drives it.
func New(cfg *config.Config, logger *slog.Logger) *Server {
	return &Server{
		cfg:       cfg,
		logger:    logger,
		incoming:  make(chan net.Conn, 64),
		childExit: make(chan exitEvent, 1),
		readyCh:   make(chan int, 1),
		failCh:    make(chan int, 1),
		retryCh:   make(chan int, 4),
		dialCh:    make(chan dialResult, 64),
		peekCh:    make(chan peekResult, 64),
		sessDone:  make(chan struct{}, 64),
		shutdown:  make(chan int, 1),
		testCh:    make(chan func(*Server)),
		peeking:   make(map[*heldConn]bool),
		slots:     make(chan struct{}, cfg.MaxConcurrentBackend),
		open:      make(map[net.Conn]struct{}),
	}
}

func (s *Server) touch() { s.lastActivity.Store(time.Now().UnixNano()) }

// Run drives the server until SIGTERM/SIGINT (returns 0), total backend
// failure (returns 3), or the shutdown hook fires.
func (s *Server) Run(l net.Listener) int {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	s.state = StateDown
	s.touch()
	go s.acceptLoop(l)

	tickEvery := time.Duration(s.cfg.IdleTimeoutSec) * time.Second / 4
	if tickEvery > 5*time.Second {
		tickEvery = 5 * time.Second
	}
	if tickEvery < 100*time.Millisecond {
		tickEvery = 100 * time.Millisecond
	}
	tick := time.NewTicker(tickEvery)
	defer tick.Stop()

	for {
		select {
		case c := <-s.incoming:
			if code, done := s.handleIncoming(c); done {
				return code
			}
		case ev := <-s.childExit:
			if code, done := s.handleChildExit(ev); done {
				return code
			}
		case at := <-s.readyCh:
			s.handleReady(at)
		case at := <-s.failCh:
			if code, done := s.handleAttemptFail(at); done {
				return code
			}
		case at := <-s.retryCh:
			if s.state == StateStarting && at == s.attempt {
				if code, done := s.beginAttempt(); done {
					return code
				}
			}
		case dr := <-s.dialCh:
			if code, done := s.handleDial(dr); done {
				return code
			}
		case pr := <-s.peekCh:
			s.handlePeek(pr)
		case <-s.sessDone:
			s.pump() // a slot freed up; release the next queued conn
		case <-tick.C:
			s.handleTick()
		case code := <-s.shutdown:
			s.logger.Info("shutdown requested", "code", code)
			s.stopAll("shutdown")
			return code
		case f := <-s.testCh:
			f(s)
		case sg := <-sigCh:
			s.logger.Info("shutdown", "signal", sg.String(), "code", 0)
			s.stopAll("signal")
			return 0
		}
	}
}

// acceptLoop accepts client connections and feeds the actor loop.
func (s *Server) acceptLoop(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.logger.Warn("accept failed", "err", err)
			continue
		}
		select {
		case s.incoming <- c:
		default:
			s.logger.Warn("backlog full, closing connection", "remote", c.RemoteAddr().String())
			c.Close()
		}
	}
}

func (s *Server) handleIncoming(c net.Conn) (int, bool) {
	switch s.state {
	case StateReady:
		s.enqueue(c)
		s.pump()
	case StateDown:
		s.enqueue(c)
		s.state = StateStarting
		s.attempt = 1
		s.episodeStart = time.Now()
		return s.beginAttempt()
	case StateStarting:
		s.enqueue(c)
	case StateStopping:
		// Shutdown already committed: close (REQ-6, race rule).
		c.Close()
	}
	return 0, false
}

// beginAttempt spawns the backend child and starts the readiness prober.
// Caller must hold the actor loop and have state == StateStarting.
func (s *Server) beginAttempt() (int, bool) {
	if s.state != StateStarting {
		return 0, false
	}
	child, err := spawnBackend(s.cfg, s.logger, s.attempt, s.childExit)
	if err != nil {
		s.logger.Warn("spawn failed", "attempt", s.attempt, "err", err)
		return s.afterFailure(err)
	}
	s.child = child
	if s.probeCancel != nil {
		s.probeCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.probeCancel = cancel
	go probe(ctx, s.cfg, s.logger, s.attempt, s.readyCh, s.failCh)
	s.logger.Info("start_attempt", "attempt", s.attempt, "pid", child.pid, "run_id", child.runID)
	return 0, false
}

func (s *Server) handleReady(attempt int) {
	if s.state != StateStarting || attempt != s.attempt {
		return // stale probe result
	}
	if s.probeCancel != nil {
		s.probeCancel()
		s.probeCancel = nil
	}
	s.state = StateReady
	s.touch()
	s.logger.Info("ready", "attempt", attempt, "cold_start_ms", time.Since(s.episodeStart).Milliseconds())
	s.pump()
}

func (s *Server) handleAttemptFail(attempt int) (int, bool) {
	if s.state != StateStarting || attempt != s.attempt {
		return 0, false
	}
	return s.afterFailure(errors.New("readiness timeout"))
}

func (s *Server) handleChildExit(ev exitEvent) (int, bool) {
	if ev.child != s.child {
		return 0, false // stale (e.g. from a stopped child)
	}
	s.child = nil
	if s.state == StateStopping || s.state == StateDown {
		return 0, false // expected during stop
	}
	if s.probeCancel != nil {
		s.probeCancel()
		s.probeCancel = nil
	}
	if s.state == StateReady {
		s.logger.Warn("backend crashed", "pid", ev.child.pid, "err", ev.err)
		s.state = StateStarting
		s.episodeStart = time.Now()
	}
	return s.afterFailure(fmt.Errorf("backend exited: %v", ev.err))
}

// afterFailure consumes one retry-ladder attempt; returns (3, true) if the
// ladder is exhausted.
func (s *Server) afterFailure(err error) (int, bool) {
	if s.probeCancel != nil {
		s.probeCancel()
		s.probeCancel = nil
	}
	s.cleanupChild()
	s.logger.Warn("start attempt failed", "attempt", s.attempt, "err", err)
	if s.attempt >= s.cfg.StartAttempts {
		return s.fatal(err)
	}
	gaps := s.cfg.StartRetryGapsSec
	gap := gaps[len(gaps)-1]
	if s.attempt-1 < len(gaps) {
		gap = gaps[s.attempt-1]
	}
	next := s.attempt + 1
	s.attempt = next
	s.logger.Info("retry scheduled", "attempt", next, "gap_sec", gap)
	go func() {
		time.Sleep(time.Duration(gap) * time.Second)
		s.retryCh <- next
	}()
	return 0, false
}

// fatal sends 503 to every held client, cleans up, and signals exit code 3.
func (s *Server) fatal(err error) (int, bool) {
	s.logger.Error("backend failed to start after all attempts", "err", err, "exit", 3)
	for _, h := range s.queue {
		s.logger.Warn("held_503", "remote", h.conn.RemoteAddr().String())
		write503(h.conn)
		h.conn.Close()
		s.removeOpen(h.conn)
	}
	s.queue = nil
	s.cleanupChild()
	s.state = StateDown
	s.logger.Info("exit", "code", 3)
	return 3, true
}

func (s *Server) handleTick() {
	now := time.Now()
	// Sweep the hold queue: max_hold_sec cap (503); launch non-blocking
	// liveness probes for the rest (REQ-10).
	kept := s.queue[:0]
	for _, h := range s.queue {
		if now.Sub(h.since) > time.Duration(s.cfg.MaxHoldSec)*time.Second {
			s.logger.Warn("held_503", "remote", h.conn.RemoteAddr().String(), "held_ms", now.Sub(h.since).Milliseconds())
			write503(h.conn)
			s.closeHeld(h)
			continue
		}
		kept = append(kept, h)
		if !s.peeking[h] {
			s.peeking[h] = true
			go func(h *heldConn) {
				alive := connAlive(h.conn)
				select {
				case s.peekCh <- peekResult{h: h, alive: alive}:
				default: // loop gone; nothing to do
				}
			}(h)
		}
	}
	s.queue = kept

	// Idle shutdown (REQ-5/6).
	if s.state == StateReady {
		idle := time.Duration(s.cfg.IdleTimeoutSec) * time.Second
		if now.Sub(time.Unix(0, s.lastActivity.Load())) >= idle {
			s.logger.Info("idle_shutdown", "idle_sec", s.cfg.IdleTimeoutSec)
			s.stopAll("idle")
		}
	}
}

// stopAll closes all client connections and stops the backend (REQ-6),
// then returns to StateDown. The listener stays up.
func (s *Server) stopAll(reason string) {
	s.state = StateStopping
	for _, h := range s.queue {
		h.conn.Close()
		s.removeOpen(h.conn)
	}
	s.queue = nil
	s.openMu.Lock()
	for c := range s.open {
		c.Close()
	}
	s.openMu.Unlock()
	if s.probeCancel != nil {
		s.probeCancel()
		s.probeCancel = nil
	}
	if s.child != nil {
		stopBackend(s.cfg, s.logger, s.child)
		s.child = nil
	}
	s.state = StateDown
	s.logger.Info("backend stopped", "reason", reason, "state", s.state.String())
}

func (s *Server) cleanupChild() {
	if s.probeCancel != nil {
		s.probeCancel()
		s.probeCancel = nil
	}
	if s.child != nil {
		// Never signal a reaped child: its PID may have been reused.
		if s.child.running() {
			_ = syscall.Kill(-s.child.pid, syscall.SIGKILL)
			<-s.child.done
		}
		s.child = nil
	}
}

// enqueue registers a client connection and appends it to the hold queue.
func (s *Server) enqueue(c net.Conn) {
	s.openMu.Lock()
	s.open[c] = struct{}{}
	s.openMu.Unlock()
	s.queue = append(s.queue, &heldConn{conn: c, since: time.Now()})
	s.logger.Debug("held", "remote", c.RemoteAddr().String(), "queued", len(s.queue))
}

// handlePeek drops a held connection whose client disconnected.
func (s *Server) handlePeek(pr peekResult) {
	delete(s.peeking, pr.h)
	if pr.alive {
		return
	}
	for i, h := range s.queue {
		if h == pr.h {
			s.logger.Debug("held client disconnected", "remote", h.conn.RemoteAddr().String())
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			s.closeHeld(h)
			return
		}
	}
}

func (s *Server) closeHeld(h *heldConn) {
	h.conn.Close()
	delete(s.peeking, h)
	s.removeOpen(h.conn)
}

func (s *Server) removeOpen(c net.Conn) {
	s.openMu.Lock()
	delete(s.open, c)
	s.openMu.Unlock()
}

// pump releases queued connections while slots are free (strict FIFO).
// Dials are serialized through the actor loop (one in flight at a time) so
// upstream connection order matches queue order.
func (s *Server) pump() {
	for len(s.queue) > 0 && !s.dialing {
		select {
		case s.slots <- struct{}{}:
		default:
			return // all backend slots busy
		}
		h := s.queue[0]
		s.queue = s.queue[1:]
		s.dialing = true
		s.logger.Debug("released", "remote", h.conn.RemoteAddr().String())
		s.forward(h)
	}
}

// forward dials the backend for a released connection; the result goes back
// to the actor loop via dialCh.
func (s *Server) forward(h *heldConn) {
	go func() {
		d := net.Dialer{Timeout: 5 * time.Second}
		up, err := d.Dial("tcp", s.cfg.BackendAddr())
		s.dialCh <- dialResult{h: h, up: up, err: err}
	}()
}

func (s *Server) handleDial(dr dialResult) (int, bool) {
	s.dialing = false
	defer s.pump() // keep FIFO order flowing
	if dr.err != nil {
		<-s.slots // release
		s.logger.Warn("dial backend failed", "err", dr.err)
		if s.state == StateReady && s.child != nil {
			// Backend likely gone: requeue the connection and force the
			// crash path via the child exit event (only if still running).
			s.queue = append([]*heldConn{dr.h}, s.queue...)
			if s.child.running() {
				_ = syscall.Kill(-s.child.pid, syscall.SIGKILL)
			}
		} else {
			s.closeHeld(dr.h)
		}
		return 0, false
	}
	if s.state != StateReady {
		// Shutdown committed while dialing.
		<-s.slots
		dr.up.Close()
		s.closeHeld(dr.h)
		return 0, false
	}
	go s.runSession(dr.h.conn, dr.up)
	return 0, false
}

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
