package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/kbsingh/llama.cpp-idler/internal/config"
)

// exitEvent reports a backend child process exit.
type exitEvent struct {
	child *childProc
	err   error
}

// childProc is a spawned backend process (REQ-11).
type childProc struct {
	cmd    *exec.Cmd
	pid    int
	runID  string
	done   chan error  // receives cmd.Wait() result exactly once
	exited atomic.Bool // set by the Wait goroutine before done is signaled
}

// running reports whether the child has not been reaped yet. Kill sites must
// check this before signaling the process group: after exit the PID may be
// reused by an unrelated process.
func (c *childProc) running() bool { return !c.exited.Load() }

func newRunID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return fmt.Sprintf("%d-%s", time.Now().Unix(), hex.EncodeToString(b))
}

// spawnBackend starts start_command as a foreground child in its own process
// group, with the LCI_* environment contract (REQ-11). The child's exit is
// reported on exitCh.
func spawnBackend(cfg *config.Config, logger *slog.Logger, attempt int, exitCh chan<- exitEvent) (*childProc, error) {
	runID := newRunID()
	cmd := exec.Command("/bin/sh", "-c", cfg.StartCommand)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(os.Environ(),
		"LCI_BACKEND_HOST="+cfg.BackendHost,
		"LCI_BACKEND_PORT="+strconv.Itoa(cfg.BackendPort),
		"LCI_RUN_ID="+runID,
	)
	bl := &backendLogWriter{logger: logger}
	cmd.Stdout = bl
	cmd.Stderr = bl
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ch := &childProc{cmd: cmd, pid: cmd.Process.Pid, runID: runID, done: make(chan error, 1)}
	go func() {
		err := cmd.Wait()
		ch.exited.Store(true)
		ch.done <- err
		exitCh <- exitEvent{child: ch, err: err}
	}()
	return ch, nil
}

// stopBackend stops exactly the instance LCI started (REQ-12): stop_command
// gets the child PID as $1 and LCI_BACKEND_PID/LCI_RUN_ID in env; if that is
// missing or fails, LCI falls back to SIGTERM then SIGKILL on the process
// group.
func stopBackend(cfg *config.Config, logger *slog.Logger, ch *childProc) {
	pidStr := strconv.Itoa(ch.pid)
	if cfg.StopCommand != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", cfg.StopCommand, "lci-stop", pidStr)
		cmd.Env = append(os.Environ(),
			"LCI_BACKEND_PID="+pidStr,
			"LCI_RUN_ID="+ch.runID,
		)
		err := cmd.Run()
		cancel()
		if err == nil {
			select {
			case <-ch.done:
				logger.Info("stop", "via", "stop_command", "pid", ch.pid, "run_id", ch.runID)
				return
			case <-time.After(5 * time.Second):
				logger.Warn("stop_command returned but backend still alive, using signals", "pid", ch.pid)
			}
		} else {
			logger.Warn("stop_command failed, using signal fallback", "pid", ch.pid, "err", err)
		}
	}
	// Never signal a reaped child: its PID may have been reused.
	if !ch.running() {
		<-ch.done
		logger.Info("stop", "via", "signal", "pid", ch.pid, "run_id", ch.runID, "note", "already exited")
		return
	}
	_ = syscall.Kill(-ch.pid, syscall.SIGTERM)
	select {
	case <-ch.done:
	case <-time.After(5 * time.Second):
		if ch.running() {
			_ = syscall.Kill(-ch.pid, syscall.SIGKILL)
		}
		<-ch.done
	}
	logger.Info("stop", "via", "signal", "pid", ch.pid, "run_id", ch.runID)
}

// backendLogWriter prefixes backend stdout/stderr into LCI's log (REQ-11),
// line by line, so cold-start debugging works in one place.
type backendLogWriter struct {
	logger *slog.Logger
	mu     sync.Mutex
	buf    []byte
}

func (w *backendLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		line := string(w.buf[:i])
		w.buf = w.buf[i+1:]
		w.logger.Info("backend_output", "line", line)
	}
	return len(p), nil
}
