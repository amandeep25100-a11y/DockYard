// Command dockyard-worker runs Dockyard's execution plane: builds, container
// lifecycle, metrics collection and reconciliation.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/dockyard/dockyard/internal/config"
	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/secrets"
	"github.com/dockyard/dockyard/internal/store"
	"github.com/dockyard/dockyard/internal/worker"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "dockyard-worker:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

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
	if err := st.Migrate(ctx); err != nil {
		return err
	}

	dk, err := docker.New(cfg.DockerHost)
	if err != nil {
		return fmt.Errorf("worker requires a reachable Docker engine: %w", err)
	}
	if err := os.MkdirAll(cfg.BuildRoot, 0o755); err != nil {
		return err
	}

	w := worker.New(cfg, st, dk, log)
	w.Run(ctx)
	log.Info("worker stopped", "worker_id", cfg.WorkerID)
	return nil
}
