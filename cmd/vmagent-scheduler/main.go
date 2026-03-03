package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tgruben/vmagent-go/scheduler"
)

func main() {
	defaults := scheduler.DefaultSchedulerConfig()

	natsURL := flag.String("nats-url", defaults.NATS.URL, "NATS server URL")
	schedulerID := flag.String("scheduler-id", defaults.SchedulerID, "Unique scheduler instance ID")
	vmMode := flag.String("vm-mode", defaults.VMManagerMode, "VM manager mode (mock or firecracker)")
	vmBaseDir := flag.String("vm-base-dir", defaults.VMBaseDir, "Base directory for VM files")
	vmSnapshotDir := flag.String("vm-snapshot-dir", defaults.VMSnapshotDir, "Directory for VM snapshots")
	idleSuspend := flag.Bool("idle-suspend", defaults.IdleSuspendEnabled, "Enable idle VM suspension")
	idleTimeout := flag.Float64("idle-timeout", defaults.IdleSuspendTimeoutSeconds, "Idle suspension timeout in seconds")
	healthInterval := flag.Float64("health-interval", defaults.HealthCheckIntervalSeconds, "Health check interval in seconds")
	apiAddr := flag.String("api-addr", defaults.APIListenAddr, "HTTP API listen address")
	flag.Parse()

	// Structured JSON logging.
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	slog.Info("starting", "component", "vmagent-scheduler", "version", "0.1.0")

	cfg := defaults
	cfg.NATS.URL = *natsURL
	cfg.SchedulerID = *schedulerID
	cfg.VMManagerMode = *vmMode
	cfg.VMBaseDir = *vmBaseDir
	cfg.VMSnapshotDir = *vmSnapshotDir
	cfg.IdleSuspendEnabled = *idleSuspend
	cfg.IdleSuspendTimeoutSeconds = *idleTimeout
	cfg.HealthCheckIntervalSeconds = *healthInterval
	cfg.APIListenAddr = *apiAddr

	slog.Info("config",
		"scheduler_id", cfg.SchedulerID,
		"nats_url", cfg.NATS.URL,
		"vm_mode", cfg.VMManagerMode,
		"idle_suspend", cfg.IdleSuspendEnabled,
		"idle_timeout_s", cfg.IdleSuspendTimeoutSeconds,
		"health_interval_s", cfg.HealthCheckIntervalSeconds,
	)

	service := scheduler.NewSchedulerService(cfg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Signal handling.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	if err := service.Start(ctx); err != nil {
		slog.Error("failed to start scheduler", "error", err)
		os.Exit(1)
	}
	slog.Info("scheduler started", "scheduler_id", cfg.SchedulerID)

	// Block until signal.
	sig := <-sigCh
	slog.Info("received signal, shutting down", "signal", sig.String())
	cancel()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	if err := service.Stop(shutdownCtx); err != nil {
		slog.Error("shutdown error", "error", err)
		os.Exit(1)
	}
	slog.Info("scheduler stopped gracefully")
}
