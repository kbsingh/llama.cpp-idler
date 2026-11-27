package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/kbsingh/llama.cpp-idler/internal/config"
)

// probe polls the backend's readiness endpoint until it returns the expected
// status (REQ-8) or the per-attempt timeout elapses. A merely open TCP port
// is not readiness. It reports on readyCh/failCh with the attempt number and
// exits when ctx is canceled (attempt superseded). Probes never touch the
// idle timer (REQ-5).
func probe(ctx context.Context, cfg *config.Config, logger *slog.Logger, attempt int, readyCh chan<- int, failCh chan<- int) {
	url := "http://" + cfg.BackendAddr() + cfg.ReadinessPath
	poll := time.Duration(cfg.ReadinessPollSec) * time.Second
	client := &http.Client{Timeout: poll + 2*time.Second}
	deadline := time.Now().Add(time.Duration(cfg.ReadinessTimeoutSec) * time.Second)
	for {
		if ctx.Err() != nil {
			return
		}
		resp, err := client.Get(url)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == cfg.ReadinessStatus {
				select {
				case readyCh <- attempt:
				case <-ctx.Done():
				}
				return
			}
			logger.Debug("probe not ready", "attempt", attempt, "status", resp.StatusCode)
		}
		if time.Now().After(deadline) {
			select {
			case failCh <- attempt:
			case <-ctx.Done():
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}
