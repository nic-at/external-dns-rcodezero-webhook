// Copyright 2026 nic.at GmbH
// SPDX-License-Identifier: Apache-2.0

// Command webhook is an external-dns webhook provider for RcodeZero DNS.
package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/prometheus/client_golang/prometheus"
	log "github.com/sirupsen/logrus"

	"github.com/nic-at/external-dns-rcodezero-webhook/internal/config"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/provider"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/rcodezero"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/server"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}
	level, err := log.ParseLevel(cfg.LogLevel)
	if err != nil {
		log.Fatalf("invalid LOG_LEVEL: %v", err)
	}
	log.SetLevel(level)
	if cfg.LogFormat == "json" {
		log.SetFormatter(&log.JSONFormatter{})
	}

	metrics := server.NewMetrics(prometheus.DefaultRegisterer)
	client, err := rcodezero.NewClient(cfg.BaseURL, cfg.APIToken,
		rcodezero.WithHTTPClient(&http.Client{Timeout: cfg.APITimeout}),
		rcodezero.WithUserAgent("external-dns-rcodezero-webhook/"+version),
		rcodezero.WithObserver(metrics.Observe),
	)
	if err != nil {
		log.Fatal(err)
	}
	p := provider.New(client, provider.Config{
		DomainFilter: cfg.DomainFilter,
		DefaultTTL:   cfg.DefaultTTL,
		DryRun:       cfg.DryRun,
	})

	log.WithFields(log.Fields{"version": version, "api": cfg.BaseURL, "dryRun": cfg.DryRun}).
		Info("starting external-dns-rcodezero-webhook")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = server.Run(ctx,
		cfg.WebhookAddr, server.WebhookHandler(p),
		cfg.HealthAddr, server.HealthHandler(prometheus.DefaultGatherer),
	)
	if err != nil {
		log.Fatal(err)
	}
	log.Info("stopped")
}
