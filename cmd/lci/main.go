// Command lci is the llama-cpp-idler proxy. Exit codes (docs/requirements.md):
// 0 clean signal shutdown, 1 usage/config error, 2 fresh-start port violation,
// 3 backend start failure (M3).
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/kbsingh/llama.cpp-idler/internal/config"
	"github.com/kbsingh/llama.cpp-idler/internal/log"
	"github.com/kbsingh/llama.cpp-idler/internal/server"
)

func main() {
	os.Exit(run())
}

func run() int {
	fs := flag.NewFlagSet("lci", flag.ContinueOnError)
	configPath := fs.String("config", "", "path to TOML config (default: lci.toml next to the binary)")
	if err := fs.Parse(os.Args[1:]); err != nil {
		return 1
	}

	path := *configPath
	if path == "" {
		path = config.DefaultPath()
	}
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lci: config error: %v\n", err)
		return 1
	}

	logger := log.New(cfg.LogLevel)

	l, err := server.Preflight(cfg, logger)
	if err != nil {
		logger.Error("preflight failed", "err", err)
		return 2
	}
	defer l.Close()
	logger.Info("listen", "addr", l.Addr().String())

	// M1 placeholder: accept and close. Proxying is M2.
	go server.AcceptDiscard(l, logger)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	s := <-sig
	logger.Info("shutdown", "signal", s.String(), "code", 0)
	return 0
}
