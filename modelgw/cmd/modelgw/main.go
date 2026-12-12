// Command modelgw runs the model gateway: an OpenAI-compatible endpoint in
// front of the provider pool, with provider logic delegated to
// github.com/maximhq/bifrost/core.
//
// It is a separate binary from lipstick on purpose (ADR-0005): different
// traffic direction, different deployment shape, different failure domain.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/lipstick-dev/lipstick/modelgw"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "modelgw:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "", "path to the JSON config file")
	flag.Parse()
	if *configPath == "" {
		return errors.New("-config is required")
	}
	f, err := os.Open(*configPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	cfg, err := modelgw.LoadConfig(f)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv, err := modelgw.New(ctx, cfg)
	if err != nil {
		return err
	}
	defer srv.Close()

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: streamed completions legitimately outlive any
		// fixed budget, and a write deadline would truncate them.
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	slog.Info("modelgw listening", "addr", cfg.Listen, "providers", len(cfg.Providers))
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
