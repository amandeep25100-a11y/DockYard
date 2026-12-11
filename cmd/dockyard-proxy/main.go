// Command dockyard-proxy runs Dockyard's edge data plane.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dockyard/dockyard/internal/config"
	"github.com/dockyard/dockyard/internal/proxy"
	"github.com/dockyard/dockyard/internal/secrets"
	"github.com/dockyard/dockyard/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "dockyard-proxy:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ring, err := secrets.LoadKeyring(cfg.EncryptionKeyFile)
	if err != nil {
		return err
	}
	box, err := secrets.NewBox(ring)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DatabaseURL, box, log)
	if err != nil {
		return err
	}
	defer st.Close()

	p := proxy.New(cfg, st, log)
	p.Run(ctx)
	srv := &http.Server{
		Addr:              cfg.ProxyAddr,
		Handler:           p.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		// Applications may stream responses (SSE, downloads); idle timeouts
		// bound the connection without truncating a legitimate stream.
		WriteTimeout:   0,
		IdleTimeout:    90 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}
	go func() {
		log.Info("edge proxy listening", "addr", cfg.ProxyAddr,
			"public_host", cfg.PublicHost, "local_only", cfg.LocalOnlyDomain())
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("proxy failed", "error", err)
			stop()
		}
	}()
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	log.Info("edge proxy stopped")
	return nil
}
