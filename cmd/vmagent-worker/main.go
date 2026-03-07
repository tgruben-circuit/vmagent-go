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
	defaults := scheduler.DefaultNodeWorkerConfig()

	natsURL := flag.String("nats-url", defaults.NATS.URL, "NATS server URL")
	hostID := flag.String("host-id", defaults.HostID, "Unique host identifier (default: hostname)")
	hostIP := flag.String("host-ip", defaults.HostIP, "Host IP address")
	vmMode := flag.String("vm-mode", defaults.VMManagerMode, "VM manager mode (mock or firecracker)")
	vmBaseDir := flag.String("vm-base-dir", defaults.VMBaseDir, "Base directory for VM files")
	vmSnapshotDir := flag.String("vm-snapshot-dir", defaults.VMSnapshotDir, "Directory for VM snapshots")
	snapshotBackend := flag.String("snapshot-backend", defaults.SnapshotStoreBackend, "Snapshot store backend (s3)")
	s3Bucket := flag.String("s3-bucket", defaults.SnapshotStoreS3Bucket, "S3 bucket for snapshots")
	s3Endpoint := flag.String("s3-endpoint", defaults.SnapshotStoreS3EndpointURL, "S3 endpoint URL")
	portBase := flag.Int("port-base", defaults.AgentPortBase, "Base port for agent control servers")
	memory := flag.Int("memory", defaults.TotalMemoryMB, "Total memory in MB")
	vcpus := flag.Int("vcpus", defaults.TotalVCPUs, "Total vCPUs")
	heartbeat := flag.Float64("heartbeat", defaults.HeartbeatIntervalSeconds, "Heartbeat interval in seconds")
	metricsAddr := flag.String("metrics-addr", defaults.MetricsListenAddr, "Listen address for /metrics endpoint")
	llmMode := flag.String("llm-mode", defaults.LLMMode, "LLM backend: mock or ollama")
	ollamaURL := flag.String("ollama-url", defaults.OllamaURL, "Ollama server URL")
	llmModel := flag.String("llm-model", defaults.LLMModel, "LLM model name")
	firecrackerBin := flag.String("firecracker-bin", defaults.FirecrackerBin, "Path to firecracker binary")
	kernelPath := flag.String("kernel", defaults.KernelPath, "Path to vmlinux kernel")
	rootfsPath := flag.String("rootfs", defaults.RootfsPath, "Path to rootfs.ext4")
	tapDevice := flag.String("tap-device", defaults.TapDeviceName, "Pre-existing TAP device name")
	juicefsEnabled := flag.Bool("juicefs", defaults.JuiceFSEnabled, "Enable JuiceFS-backed storage")
	juicefsMountPoint := flag.String("juicefs-mount", defaults.JuiceFSMountPoint, "JuiceFS mount point")
	juicefsMetaURL := flag.String("juicefs-meta", defaults.JuiceFSMetaURL, "JuiceFS metadata URL (postgres://...)")
	juicefsStorage := flag.String("juicefs-storage", defaults.JuiceFSStorage, "JuiceFS storage backend (minio, s3)")
	juicefsBucket := flag.String("juicefs-bucket", defaults.JuiceFSBucket, "JuiceFS S3 bucket URL")
	juicefsAccessKey := flag.String("juicefs-access-key", defaults.JuiceFSAccessKey, "JuiceFS S3 access key")
	juicefsSecretKey := flag.String("juicefs-secret-key", defaults.JuiceFSSecretKey, "JuiceFS S3 secret key")
	juicefsVolumeName := flag.String("juicefs-volume", defaults.JuiceFSVolumeName, "JuiceFS volume name")
	flag.Parse()

	// Structured JSON logging.
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	slog.Info("starting", "component", "vmagent-worker", "version", "0.1.0")

	// Resolve host-id from hostname if not set.
	if *hostID == "" {
		h, err := os.Hostname()
		if err != nil {
			slog.Error("failed to get hostname", "error", err)
			os.Exit(1)
		}
		*hostID = h
	}

	cfg := defaults
	cfg.NATS.URL = *natsURL
	cfg.HostID = *hostID
	cfg.HostIP = *hostIP
	cfg.VMManagerMode = *vmMode
	cfg.VMBaseDir = *vmBaseDir
	cfg.VMSnapshotDir = *vmSnapshotDir
	cfg.SnapshotStoreBackend = *snapshotBackend
	cfg.SnapshotStoreS3Bucket = *s3Bucket
	cfg.SnapshotStoreS3EndpointURL = *s3Endpoint
	cfg.AgentPortBase = *portBase
	cfg.TotalMemoryMB = *memory
	cfg.TotalVCPUs = *vcpus
	cfg.HeartbeatIntervalSeconds = *heartbeat
	cfg.MetricsListenAddr = *metricsAddr
	cfg.LLMMode = *llmMode
	cfg.OllamaURL = *ollamaURL
	cfg.LLMModel = *llmModel
	cfg.FirecrackerBin = *firecrackerBin
	cfg.KernelPath = *kernelPath
	cfg.RootfsPath = *rootfsPath
	cfg.TapDeviceName = *tapDevice
	cfg.JuiceFSEnabled = *juicefsEnabled
	cfg.JuiceFSMountPoint = *juicefsMountPoint
	cfg.JuiceFSMetaURL = *juicefsMetaURL
	cfg.JuiceFSStorage = *juicefsStorage
	cfg.JuiceFSBucket = *juicefsBucket
	cfg.JuiceFSAccessKey = *juicefsAccessKey
	cfg.JuiceFSSecretKey = *juicefsSecretKey
	cfg.JuiceFSVolumeName = *juicefsVolumeName

	slog.Info("config",
		"host_id", cfg.HostID,
		"host_ip", cfg.HostIP,
		"nats_url", cfg.NATS.URL,
		"vm_mode", cfg.VMManagerMode,
		"memory_mb", cfg.TotalMemoryMB,
		"vcpus", cfg.TotalVCPUs,
		"port_base", cfg.AgentPortBase,
		"heartbeat_s", cfg.HeartbeatIntervalSeconds,
		"llm_mode", cfg.LLMMode,
		"ollama_url", cfg.OllamaURL,
		"llm_model", cfg.LLMModel,
	)

	worker := scheduler.NewNodeWorker(cfg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Signal handling.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	if err := worker.Start(ctx); err != nil {
		slog.Error("failed to start worker", "error", err)
		os.Exit(1)
	}
	slog.Info("worker started", "host_id", cfg.HostID)

	// Block until signal.
	sig := <-sigCh
	slog.Info("received signal, shutting down", "signal", sig.String())
	cancel()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	if err := worker.Stop(shutdownCtx); err != nil {
		slog.Error("shutdown error", "error", err)
		os.Exit(1)
	}
	slog.Info("worker stopped gracefully")
}
