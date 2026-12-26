package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ios9000/PGPulse_01/internal/agent"
	"github.com/ios9000/PGPulse_01/internal/cluster/etcd"
	"github.com/ios9000/PGPulse_01/internal/cluster/patroni"
)

// Version is set at build time via ldflags.
var Version = "0.1.0-dev"

func main() {
	configPath := flag.String("config", "configs/pgpulse-agent.yml", "path to agent config file")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	logger.Info("starting pgpulse-agent", "version", Version)

	cfg, err := agent.LoadConfig(*configPath)
	if err != nil {
		logger.Error("invalid configuration", "err", err)
		os.Exit(1)
	}

	srv, err := agent.NewServer(agent.ServerConfig{
		Config: cfg,
		PatroniProvider: patroni.NewProvider(patroni.PatroniConfig{
			PatroniURL:     cfg.PatroniURL,
			PatroniConfig:  cfg.PatroniConfig,
			PatroniCtlPath: cfg.PatroniCtlPath,
		}),
		ETCDProvider: etcd.NewProvider(etcd.ETCDConfig{
			Endpoints: cfg.ETCDEndpoints,
			CtlPath:   cfg.ETCDCtlPath,
		}),
	}, logger)
	if err != nil {
		logger.Error("cannot start the agent", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := srv.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "agent error: %v\n", err)
		os.Exit(1)
	}
}
