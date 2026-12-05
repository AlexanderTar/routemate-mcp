package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/hosted"
	"github.com/AlexanderTar/routemate-mcp/internal/mcpserver"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// snapshotKeep is how many daily snapshots the server keeps beside the
// database.
const snapshotKeep = 7

// runHosted starts the production server: sign-in, OAuth, billing and the
// journey tools over streamable HTTP, with health probes and daily
// snapshots. Every secret comes from the environment; a missing one fails
// fast before anything listens. The logger arrives from SetupLogging,
// which already installed it as the slog default, so every handler logs
// JSON with scrubbing.
func runHosted(ctx context.Context, logger *slog.Logger) error {
	cfg, err := hosted.HostedConfigFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(cfg.DBPath); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("routemate: data dir: %w", err)
		}
	}
	store, err := hosted.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	if err := store.Migrate(ctx); err != nil {
		return err
	}
	srv := hosted.New(store, hosted.Options{
		BaseURL:         cfg.BaseURL,
		MailDomain:      cfg.MailDomain,
		FirebaseProject: cfg.FirebaseProject,
		EmailSender:     &hosted.ResendSender{APIKey: cfg.ResendKey, From: cfg.ResendFrom, BaseURL: cfg.BaseURL},
		Stripe: hosted.StripeConfig{
			SecretKey:     cfg.StripeSecret,
			WebhookSecret: cfg.StripeWebhook,
			PriceMonthly:  cfg.PriceMonthly,
			PriceYearly:   cfg.PriceYearly,
		},
		SignIn:        hosted.SignInConfigFromEnv(os.Getenv, logger),
		ReadyUpstream: hosted.ReachableBackend(tfl.DefaultBaseURL, cfg.BackendKey, nil),
	})
	client := tfl.New(cfg.BackendKey,
		tfl.WithHTTPClient(&http.Client{Timeout: 30 * time.Second}),
		tfl.WithGate(srv.SpendUpstream),
	)
	tools := mcpserver.New(mcpserver.Config{
		Client:   client,
		TokenKey: cfg.TokenKey,
	})
	srv.AddMCPMiddleware(tools, logger, mcpserver.ToolNames())
	mux := srv.MountMCP(mcpserver.Handler(tools))
	hosted.StartSnapshotLoop(ctx, store, filepath.Join(filepath.Dir(cfg.DBPath), "snapshots"),
		snapshotKeep, 24*time.Hour, time.Now, logger)

	addr := ":" + cfg.Port
	server := &http.Server{
		Addr:              addr,
		Handler:           hosted.LogRequests(logger, mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	logger.Info("serving hosted", "addr", addr, "base_url", cfg.BaseURL)
	stop := context.AfterFunc(ctx, func() {
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	})
	defer stop()
	if err := server.ListenAndServe(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("routemate: serve hosted: %w", err)
	}
	return nil
}
