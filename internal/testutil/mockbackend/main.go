// Command mockbackend is a test double for llama-server, used only by LCI's
// test suite (never shipped in release binaries). It listens on
// LCI_BACKEND_PORT (or PORT) on 127.0.0.1 and serves:
//
//	GET /health  -> after MOCK_READY_DELAY_MS, returns MOCK_HEALTH_STATUS (default 200)
//	ANY /echo    -> echoes the request body, sets X-Echo: 1
//	GET /stream  -> SSE stream until the client disconnects; records X-Order
//	GET /stats   -> {"active": n, "order": [...]} stream stats
//
// Env knobs: MOCK_RUN_FILE (append "runID pid" on start),
// MOCK_CRASH_AFTER_MS (self-exit(1) after this long, simulating a crash).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

var (
	active  int32
	orderMu sync.Mutex
	// orderBySeq maps upstream-connection accept sequence -> X-Order header,
	// so tests can assert FIFO release order deterministically.
	orderBySeq = map[int]string{}
	seqByAddr  = map[string]int{}
	nextSeq    int
)

type ctxKey struct{}

// trackedListener tags each accepted connection with a sequence number.
type trackedListener struct {
	net.Listener
}

func (l *trackedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	orderMu.Lock()
	nextSeq++
	seqByAddr[c.RemoteAddr().String()] = nextSeq
	orderMu.Unlock()
	return c, nil
}

func main() {
	port := os.Getenv("LCI_BACKEND_PORT")
	if port == "" {
		port = os.Getenv("PORT")
	}
	if port == "" {
		fmt.Fprintln(os.Stderr, "mockbackend: LCI_BACKEND_PORT/PORT required")
		os.Exit(1)
	}
	if rf := os.Getenv("MOCK_RUN_FILE"); rf != "" {
		f, err := os.OpenFile(rf, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintf(f, "%s %d\n", os.Getenv("LCI_RUN_ID"), os.Getpid())
			f.Close()
		}
	}
	if ms, _ := strconv.Atoi(os.Getenv("MOCK_CRASH_AFTER_MS")); ms > 0 {
		time.AfterFunc(time.Duration(ms)*time.Millisecond, func() { os.Exit(1) })
	}

	readyDelay, _ := strconv.Atoi(os.Getenv("MOCK_READY_DELAY_MS"))
	healthStatus, _ := strconv.Atoi(os.Getenv("MOCK_HEALTH_STATUS"))
	if healthStatus == 0 {
		healthStatus = 200
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if readyDelay > 0 {
			time.Sleep(time.Duration(readyDelay) * time.Millisecond)
		}
		w.WriteHeader(healthStatus)
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Echo", "1")
		w.Write(body)
	})
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fl, _ := w.(http.Flusher)
		if seq, ok := r.Context().Value(ctxKey{}).(int); ok {
			orderMu.Lock()
			orderBySeq[seq] = r.Header.Get("X-Order")
			orderMu.Unlock()
		}
		atomic.AddInt32(&active, 1)
		defer atomic.AddInt32(&active, -1)
		for i := 0; ; i++ {
			select {
			case <-r.Context().Done():
				return
			default:
			}
			fmt.Fprintf(w, "data: chunk-%d\n\n", i)
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		orderMu.Lock()
		seqs := make([]int, 0, len(orderBySeq))
		for s := range orderBySeq {
			seqs = append(seqs, s)
		}
		sort.Ints(seqs)
		o := make([]string, 0, len(seqs))
		for _, s := range seqs {
			o = append(o, orderBySeq[s])
		}
		orderMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"active": atomic.LoadInt32(&active),
			"order":  o,
		})
	})

	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mockbackend:", err)
		os.Exit(1)
	}
	srv := &http.Server{
		Handler: mux,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			orderMu.Lock()
			seq := seqByAddr[c.RemoteAddr().String()]
			orderMu.Unlock()
			return context.WithValue(ctx, ctxKey{}, seq)
		},
	}
	fmt.Printf("mockbackend listening on 127.0.0.1:%s\n", port)
	if err := srv.Serve(&trackedListener{ln}); err != nil {
		fmt.Fprintln(os.Stderr, "mockbackend:", err)
		os.Exit(1)
	}
}
