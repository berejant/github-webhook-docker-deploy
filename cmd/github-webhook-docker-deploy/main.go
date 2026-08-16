// Command github-webhook-docker-deploy is a deployment controller for a NAS
// running Docker Compose projects. It receives GitHub package webhooks,
// matches published container images to running containers by image
// repository, and updates only the matching Compose service.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github-webhook-docker-deploy/internal/config"
	"github-webhook-docker-deploy/internal/deployer"
	"github-webhook-docker-deploy/internal/dockerx"
	"github-webhook-docker-deploy/internal/queue"
	"github-webhook-docker-deploy/internal/webhook"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

// preflightTimeout bounds the startup Docker access check.
const preflightTimeout = 15 * time.Second

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))
	slog.SetDefault(logger)

	cfg, err := config.Load()
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}

	docker, err := dockerx.NewClient()
	if err != nil {
		slog.Error("failed to create Docker client", "error", err)
		os.Exit(1)
	}

	d := deployer.New(cfg, docker, nil)
	q := queue.New(cfg.QueueSize)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	preflightCtx, cancelPreflight := context.WithTimeout(ctx, preflightTimeout)
	err = d.Preflight(preflightCtx)
	cancelPreflight()
	if err != nil {
		slog.Error("Docker is not accessible",
			"error", err,
			"hint", "mount /var/run/docker.sock into the controller and ensure its user may access it",
		)
		os.Exit(1)
	}

	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		q.Run(ctx, d.Process)
	}()

	mux := http.NewServeMux()
	mux.Handle("/webhook", webhook.NewHandler(cfg, q))

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		checkCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()

		if err := docker.Ping(checkCtx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"ok":    false,
				"error": "docker socket unavailable",
			})
			return
		}
		if info, err := os.Stat(cfg.AllowedProjectRoot); err != nil || !info.IsDir() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"ok":    false,
				"error": "allowed project root unavailable",
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"version": version})
	})

	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	slog.Info("github-webhook-docker-deploy listening",
		"addr", cfg.HTTPAddr,
		"version", version,
		"allowed_project_root", cfg.AllowedProjectRoot,
		"allowed_owners", cfg.AllowedOwners,
		"allowed_registries", cfg.AllowedRegistries,
	)

	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("HTTP server failed", "error", err)
		os.Exit(1)
	}

	<-workerDone
	slog.Info("controller stopped")
}

func writeJSON(w http.ResponseWriter, status int, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
