package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/tgruben/vmagent-go/agent"
	"github.com/tgruben/vmagent-go/observability"
	"github.com/tgruben/vmagent-go/vm"
)

// EmbeddedAgent tracks a running agent embedded inside a mock VM.
type EmbeddedAgent struct {
	Runtime     *agent.AgentRuntime
	Control     *agent.ControlServer
	RuntimeTask context.CancelFunc // cancel function for the runtime goroutine
	Port        int
}

// NodeWorker is the per-host process that manages local VMs and responds to
// coordinator commands via NATS req/reply.
type NodeWorker struct {
	config          NodeWorkerConfig
	nats            *NATSClient
	hosts           *HostManager
	vm              vm.VMManager
	snapshotStore   vm.SnapshotStore
	nextPort        int
	freePorts       []int
	embeddedAgents  map[string]*EmbeddedAgent // vmID → agent
	fcProxies       map[string]*http.Server   // vmID → reverse proxy server
	heartbeatCancel context.CancelFunc
	mu              sync.Mutex
	cmdSub          *nats.Subscription
	metrics         *observability.MetricsCollector
	metricsServer   *http.Server
	juicefs         *vm.JuiceFSConfig
}

// NewNodeWorker creates a new NodeWorker with the given configuration.
func NewNodeWorker(config NodeWorkerConfig) *NodeWorker {
	return &NodeWorker{
		config:         config,
		nextPort:       config.AgentPortBase,
		freePorts:      nil,
		embeddedAgents: make(map[string]*EmbeddedAgent),
		fcProxies:      make(map[string]*http.Server),
	}
}

// Start connects to NATS, registers the host, subscribes to commands, and
// starts the heartbeat loop.
func (w *NodeWorker) Start(ctx context.Context) error {
	// 0. Mount JuiceFS if enabled.
	if w.config.JuiceFSEnabled {
		if err := vm.EnsureReady(); err != nil {
			return fmt.Errorf("juicefs: %w", err)
		}
		jfsCfg := w.config.JuiceFSCfg()
		if err := jfsCfg.Format(); err != nil {
			return fmt.Errorf("juicefs format: %w", err)
		}
		if err := jfsCfg.Mount(); err != nil {
			return fmt.Errorf("juicefs mount: %w", err)
		}
		w.juicefs = &jfsCfg
		// Override VM base dir to use JuiceFS mount.
		w.config.VMBaseDir = jfsCfg.MountPoint
		slog.Info("JuiceFS enabled", "mountpoint", jfsCfg.MountPoint)
	}

	// 1. Create VM manager.
	var fcConfig *vm.FirecrackerConfig
	if w.config.VMManagerMode == "firecracker" {
		fcConfig = vm.DefaultFirecrackerConfig()
		if w.config.FirecrackerBin != "" {
			fcConfig.FirecrackerBin = w.config.FirecrackerBin
		}
		if w.config.KernelPath != "" {
			fcConfig.KernelImagePath = w.config.KernelPath
		}
		if w.config.RootfsPath != "" {
			fcConfig.RootfsPath = w.config.RootfsPath
		}
		if w.config.TapDeviceName != "" {
			fcConfig.TapDeviceName = w.config.TapDeviceName
		}
		// For demo: use TCP control mode, disable jailer and vsock.
		fcConfig.ControlMode = "tcp"
		fcConfig.JailerBin = ""
		fcConfig.VsockEnabled = false
		fcConfig.BootArgs = "console=ttyS0 reboot=k panic=1 pci=off init=/init"
		slog.Info("firecracker config",
			"bin", fcConfig.FirecrackerBin,
			"kernel", fcConfig.KernelImagePath,
			"rootfs", fcConfig.RootfsPath,
			"tap", fcConfig.TapDeviceName,
		)
	}

	// Set guest config files to inject into state drives.
	if w.config.VMManagerMode == "firecracker" {
		configEnv := fmt.Sprintf(
			"OLLAMA_URL=%q\nMODEL=%q\nLLM_MODE=%q\nLISTEN=\":8080\"\n",
			w.config.OllamaURL, w.config.LLMModel, w.config.LLMMode,
		)
		// Will be applied after manager creation below.
		defer func() {
			if fcMgr, ok := w.vm.(*vm.FirecrackerVMManager); ok {
				fcMgr.GuestConfigFiles = map[string]string{
					"config.env": configEnv,
				}
				slog.Info("set guest config for state drives", "llm_mode", w.config.LLMMode)
			}
		}()
	}
	mgr, err := vm.NewVMManager(w.config.VMManagerMode, w.config.VMBaseDir, w.config.VMSnapshotDir, fcConfig)
	if err != nil {
		return fmt.Errorf("create VM manager: %w", err)
	}
	w.vm = mgr

	// 2. Create snapshot store.
	store, err := vm.NewSnapshotStore(vm.SnapshotStoreConfig{
		Backend:       w.config.SnapshotStoreBackend,
		LocalPath:     w.config.VMSnapshotDir,
		S3Bucket:      w.config.SnapshotStoreS3Bucket,
		S3EndpointURL: w.config.SnapshotStoreS3EndpointURL,
	})
	if err != nil {
		return fmt.Errorf("create snapshot store: %w", err)
	}
	w.snapshotStore = store

	// 3. Create and connect NATSClient.
	w.nats = NewNATSClient(w.config.NATS)
	if err := w.nats.Connect(ctx); err != nil {
		return fmt.Errorf("connect NATS: %w", err)
	}

	// 4. Create HostManager from KV.
	w.hosts = NewHostManager(NewNATSKVAdapter(w.nats.KVHosts()))

	// 5. Register this host.
	if _, err := w.hosts.RegisterHost(
		w.config.HostID,
		w.config.TotalMemoryMB,
		w.config.TotalVCPUs,
		nil,
	); err != nil {
		return fmt.Errorf("register host: %w", err)
	}

	// 6. Subscribe to node.{hostID}.commands.
	sub, err := w.nats.SubscribeNodeCommands(w.config.HostID, w.onCommand)
	if err != nil {
		return fmt.Errorf("subscribe commands: %w", err)
	}
	w.cmdSub = sub

	// 7. Create metrics collector and start Prometheus exporter.
	w.metrics = observability.NewMetricsCollector()
	exporter := observability.NewPrometheusExporter(w.metrics)
	mux := http.NewServeMux()
	mux.Handle("/metrics", exporter.Handler())
	w.metricsServer = &http.Server{
		Addr:    w.config.MetricsListenAddr,
		Handler: mux,
	}
	go func() {
		if err := w.metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("metrics server error", "err", err)
		}
	}()

	// 8. Start heartbeat loop.
	hbCtx, hbCancel := context.WithCancel(ctx)
	w.heartbeatCancel = hbCancel
	go w.heartbeatLoop(hbCtx)

	slog.Info("NodeWorker started", "host_id", w.config.HostID, "host_ip", w.config.HostIP)
	return nil
}

// Stop cancels the heartbeat, stops all embedded agents, and closes NATS.
func (w *NodeWorker) Stop(ctx context.Context) error {
	if w.heartbeatCancel != nil {
		w.heartbeatCancel()
	}

	// Stop all embedded agents.
	w.mu.Lock()
	vmIDs := make([]string, 0, len(w.embeddedAgents))
	for id := range w.embeddedAgents {
		vmIDs = append(vmIDs, id)
	}
	w.mu.Unlock()

	for _, id := range vmIDs {
		_ = w.stopEmbeddedAgent(id)
	}

	if w.metricsServer != nil {
		shutdownCtx, shutdownCancel := context.WithTimeout(ctx, 5*time.Second)
		defer shutdownCancel()
		_ = w.metricsServer.Shutdown(shutdownCtx)
	}

	if w.nats != nil {
		_ = w.nats.Close()
	}

	if w.juicefs != nil {
		if err := w.juicefs.Umount(); err != nil {
			slog.Warn("failed to unmount JuiceFS", "err", err)
		}
	}

	slog.Info("NodeWorker stopped", "host_id", w.config.HostID)
	return nil
}

// ── Command Dispatch ────────────────────────────────────────

// onCommand handles a node command (NATS req/reply).
func (w *NodeWorker) onCommand(msg *nats.Msg) {
	var envelope struct {
		Command string         `json:"command"`
		Params  map[string]any `json:"params"`
	}

	var result map[string]any

	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		result = map[string]any{"success": false, "error": fmt.Sprintf("bad request: %v", err)}
	} else {
		ctx := context.Background()
		params := envelope.Params
		if params == nil {
			params = map[string]any{}
		}

		var (
			res map[string]any
			err error
		)

		switch envelope.Command {
		case "create_vm":
			res, err = w.cmdCreateVM(ctx, params)
		case "snapshot":
			res, err = w.cmdSnapshot(ctx, params)
		case "restore":
			res, err = w.cmdRestore(ctx, params)
		case "destroy":
			res, err = w.cmdDestroy(ctx, params)
		default:
			err = fmt.Errorf("unknown command: %s", envelope.Command)
		}

		if err != nil {
			slog.Error("command handling failed", "command", envelope.Command, "err", err)
			result = map[string]any{"success": false, "error": err.Error()}
		} else {
			result = res
		}
	}

	if msg.Reply != "" {
		data, _ := json.Marshal(result)
		_ = msg.Respond(data)
	}
}

// ── Command Handlers ────────────────────────────────────────

// cmdCreateVM creates a VM and starts an embedded agent.
func (w *NodeWorker) cmdCreateVM(ctx context.Context, params map[string]any) (map[string]any, error) {
	agentID, _ := params["agent_id"].(string)
	customerID, _ := params["customer_id"].(string)
	memoryMB := intParam(params, "memory_mb", 256)
	vcpus := intParam(params, "vcpus", 1)
	agentType, _ := params["agent_type"].(string)
	if agentType == "" {
		agentType = "vmagent"
	}
	circuitConfig, _ := params["circuit_config"].(map[string]any)

	vmInfo, err := w.vm.CreateVM(agentID, customerID, memoryMB, vcpus)
	if err != nil {
		return nil, fmt.Errorf("create VM: %w", err)
	}

	var controlURL string
	if w.config.VMManagerMode == "firecracker" {
		// In firecracker mode, the agent runs inside the VM on the TAP network
		// (172.16.0.2:8080) which is only reachable from this host.
		// Start a reverse proxy on a public port so the scheduler can reach it.
		port := w.allocatePort()
		controlURL = fmt.Sprintf("http://%s:%d", w.config.HostIP, port)
		guestURL := "http://172.16.0.2:8080"
		if err := w.startFCProxy(vmInfo.VMID, port, guestURL); err != nil {
			slog.Error("failed to start FC proxy", "err", err)
			// Fall back to direct guest URL (only works on same host)
			controlURL = guestURL
		}
		slog.Info("firecracker VM created, agent running inside guest",
			"vm_id", vmInfo.VMID, "guest_url", guestURL,
			"control_url", controlURL)
	} else {
		// Mock mode: run agent as embedded goroutine.
		port := w.allocatePort()
		controlURL = fmt.Sprintf("http://%s:%d", w.config.HostIP, port)
		if err := w.startEmbeddedAgent(vmInfo.VMID, agentID, customerID, port, agentType, circuitConfig); err != nil {
			return nil, fmt.Errorf("start embedded agent: %w", err)
		}
	}

	if w.metrics != nil {
		w.metrics.IncCounter("vms_created", nil)
	}

	slog.Info("created VM", "vm_id", vmInfo.VMID, "agent_type", agentType, "control_url", controlURL)
	return map[string]any{
		"success": true,
		"result": map[string]any{
			"vm_id":       vmInfo.VMID,
			"control_url": controlURL,
		},
	}, nil
}

// cmdSnapshot snapshots a VM and uploads to the snapshot store.
func (w *NodeWorker) cmdSnapshot(ctx context.Context, params map[string]any) (map[string]any, error) {
	vmID, _ := params["vm_id"].(string)
	agentID, _ := params["agent_id"].(string)

	// Stop embedded agent / proxy before snapshot (ensures clean state.db).
	_ = w.stopEmbeddedAgent(vmID)
	w.stopFCProxy(vmID)

	// Create local snapshot.
	snap, err := w.vm.CreateSnapshot(vmID)
	if err != nil {
		return nil, fmt.Errorf("create snapshot: %w", err)
	}

	// Upload to store.
	snapDir := filepath.Join(w.vm.GetSnapshotDir(), snap.SnapshotID)
	if err := w.snapshotStore.Upload(ctx, agentID, snap.SnapshotID, snapDir); err != nil {
		return nil, fmt.Errorf("upload snapshot: %w", err)
	}

	if w.metrics != nil {
		w.metrics.IncCounter("snapshots_created", nil)
	}

	slog.Info("snapshot uploaded", "snapshot_id", snap.SnapshotID)
	return map[string]any{
		"success": true,
		"result": map[string]any{
			"snapshot_id": snap.SnapshotID,
			"size_bytes":  snap.SizeBytes,
		},
	}, nil
}

// cmdRestore downloads a snapshot from the store and restores a VM.
func (w *NodeWorker) cmdRestore(ctx context.Context, params map[string]any) (map[string]any, error) {
	snapshotID, _ := params["snapshot_id"].(string)
	agentID, _ := params["agent_id"].(string)
	agentType, _ := params["agent_type"].(string)
	if agentType == "" {
		agentType = "vmagent"
	}
	circuitConfig, _ := params["circuit_config"].(map[string]any)

	// Download from store to local snapshot dir.
	snapDir := filepath.Join(w.vm.GetSnapshotDir(), snapshotID)
	if _, err := os.Stat(snapDir); os.IsNotExist(err) {
		if err := w.snapshotStore.Download(ctx, agentID, snapshotID, snapDir); err != nil {
			return nil, fmt.Errorf("download snapshot: %w", err)
		}
	}

	// Read metadata if available.
	metadata := map[string]any{
		"agent_id":    agentID,
		"snapshot_id": snapshotID,
		"customer_id": "",
		"memory_mb":   256,
		"vcpus":       1,
	}
	metaPath := filepath.Join(snapDir, "metadata.json")
	if data, err := os.ReadFile(metaPath); err == nil {
		_ = json.Unmarshal(data, &metadata)
	}

	// Register snapshot in VM manager so RestoreFromSnapshot can find it.
	var totalSize int64
	entries, _ := os.ReadDir(snapDir)
	for _, e := range entries {
		if !e.IsDir() {
			if info, err := e.Info(); err == nil {
				totalSize += info.Size()
			}
		}
	}

	createdAt := 0.0
	if v, ok := metadata["created_at"]; ok {
		switch n := v.(type) {
		case float64:
			createdAt = n
		case int:
			createdAt = float64(n)
		}
	}
	if createdAt == 0 {
		createdAt = float64(time.Now().Unix())
	}

	sourceVMID, _ := metadata["source_vm_id"].(string)
	metaAgentID, _ := metadata["agent_id"].(string)
	if metaAgentID == "" {
		metaAgentID = agentID
	}

	w.vm.RegisterSnapshot(&vm.Snapshot{
		SnapshotID:  snapshotID,
		AgentID:     metaAgentID,
		VMID:        sourceVMID,
		StateDBPath: filepath.Join(snapDir, "state.db"),
		MemoryPath:  filepath.Join(snapDir, "memory.bin"),
		Metadata:    metadata,
		CreatedAt:   createdAt,
		SizeBytes:   totalSize,
	})

	// Restore VM.
	vmInfo, err := w.vm.RestoreFromSnapshot(snapshotID, w.config.HostID)
	if err != nil {
		return nil, fmt.Errorf("restore VM: %w", err)
	}

	var controlURL string
	customerID, _ := metadata["customer_id"].(string)

	if w.config.VMManagerMode == "firecracker" {
		port := w.allocatePort()
		controlURL = fmt.Sprintf("http://%s:%d", w.config.HostIP, port)
		guestURL := "http://172.16.0.2:8080"
		if err := w.startFCProxy(vmInfo.VMID, port, guestURL); err != nil {
			slog.Error("failed to start FC proxy", "err", err)
			controlURL = guestURL
		}
		slog.Info("firecracker VM restored, agent running inside guest",
			"vm_id", vmInfo.VMID, "guest_url", guestURL,
			"control_url", controlURL)
	} else {
		port := w.allocatePort()
		controlURL = fmt.Sprintf("http://%s:%d", w.config.HostIP, port)
		if err := w.startEmbeddedAgent(vmInfo.VMID, agentID, customerID, port, agentType, circuitConfig); err != nil {
			return nil, fmt.Errorf("start embedded agent: %w", err)
		}
	}

	if w.metrics != nil {
		w.metrics.IncCounter("snapshots_restored", nil)
	}

	slog.Info("restored VM", "vm_id", vmInfo.VMID, "snapshot_id", snapshotID, "control_url", controlURL)
	return map[string]any{
		"success": true,
		"result": map[string]any{
			"vm_id":       vmInfo.VMID,
			"control_url": controlURL,
		},
	}, nil
}

// cmdDestroy destroys a VM and stops its embedded agent.
func (w *NodeWorker) cmdDestroy(ctx context.Context, params map[string]any) (map[string]any, error) {
	vmID, _ := params["vm_id"].(string)

	_ = w.stopEmbeddedAgent(vmID)
	w.stopFCProxy(vmID)
	if err := w.vm.DestroyVM(vmID); err != nil {
		return nil, fmt.Errorf("destroy VM: %w", err)
	}

	if w.metrics != nil {
		w.metrics.IncCounter("vms_destroyed", nil)
	}

	slog.Info("destroyed VM", "vm_id", vmID)
	return map[string]any{
		"success": true,
		"result": map[string]any{
			"destroyed": true,
		},
	}, nil
}

// ── Embedded Agent Management ───────────────────────────────

// startEmbeddedAgent creates and starts an AgentRuntime + ControlServer for
// a VM (mock mode).
func (w *NodeWorker) startEmbeddedAgent(vmID, agentID, customerID string, port int, agentType string, circuitConfig map[string]any) error {
	dbPath := w.vm.GetStateDBPath(vmID)

	// Ensure the directory exists so AgentState can create the DB.
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}

	cfg := agent.AgentConfig{
		StateDBPath: dbPath,
		CustomerID:  customerID,
	}

	// Wire EventPublisher to NATS so the scheduler can observe commit/idle events.
	if w.nats != nil {
		cfg.EventPublisher = func(ctx context.Context, event map[string]any) error {
			subject := w.nats.Config().AgentEventsSubjectFor(agentID)
			data, err := json.Marshal(event)
			if err != nil {
				return err
			}
			return w.nats.Conn().Publish(subject, data)
		}
	}

	var llmClient agent.LLMClient
	switch w.config.LLMMode {
	case "ollama":
		tools := []agent.OllamaTool{agent.ClassifyTicketOllamaTool()}
		llmClient = agent.NewOllamaLLMClient(w.config.OllamaURL, tools)
		slog.Info("using Ollama LLM", "url", w.config.OllamaURL, "model", w.config.LLMModel)
	default:
		llmClient = &agent.MockLLMClient{}
	}

	if w.config.LLMModel != "" {
		cfg.Model = w.config.LLMModel
	}

	runtime, err := agent.NewAgentRuntime(cfg, llmClient)
	if err != nil {
		return fmt.Errorf("create agent runtime: %w", err)
	}

	// Register demo tools.
	if w.config.LLMMode == "ollama" {
		runtime.RegisterTool(agent.NewClassifyTicketTool())
	}

	// Initialize state if this is a fresh VM.
	if val, _ := runtime.State().GetConfig("customer_id"); val == nil {
		_ = runtime.State().Initialize(customerID, "")
		if circuitConfig != nil {
			if m, ok := circuitConfig["model_name"].(string); ok && m != "" {
				_ = runtime.State().SetConfig("model", m)
			}
		}
		_ = runtime.State().Commit()
	}

	control := agent.NewControlServer(runtime, agent.WithAddr(fmt.Sprintf(":%d", port)))

	// Start control server in a goroutine.
	ctrlCtx, ctrlCancel := context.WithCancel(context.Background())
	go func() {
		if err := control.Start(ctrlCtx); err != nil {
			slog.Error("control server error", "vm_id", vmID, "err", err)
		}
	}()

	// Start runtime in a goroutine.
	runtimeCtx, runtimeCancel := context.WithCancel(context.Background())
	go func() {
		_ = runtime.Run(runtimeCtx)
	}()

	// We combine both cancel functions.
	combinedCancel := func() {
		runtimeCancel()
		ctrlCancel()
	}

	w.mu.Lock()
	w.embeddedAgents[vmID] = &EmbeddedAgent{
		Runtime:     runtime,
		Control:     control,
		RuntimeTask: combinedCancel,
		Port:        port,
	}
	w.mu.Unlock()

	slog.Info("started embedded agent", "vm_id", vmID, "port", port)
	return nil
}

// stopEmbeddedAgent stops an embedded agent for a VM.
func (w *NodeWorker) stopEmbeddedAgent(vmID string) error {
	w.mu.Lock()
	entry, ok := w.embeddedAgents[vmID]
	if ok {
		delete(w.embeddedAgents, vmID)
	}
	w.mu.Unlock()

	if !ok {
		return nil
	}

	// Request graceful shutdown.
	entry.Runtime.RequestShutdown()

	// Wait up to 5 seconds for the runtime to stop.
	done := make(chan struct{})
	go func() {
		for i := 0; i < 50; i++ {
			if entry.Runtime.Status() == agent.StatusShuttingDown ||
				entry.Runtime.Status() == agent.StatusIdle {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}

	// Cancel runtime and control contexts.
	if entry.RuntimeTask != nil {
		entry.RuntimeTask()
	}

	// Stop control server.
	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = entry.Control.Stop(stopCtx)

	// Recycle port.
	w.mu.Lock()
	w.freePorts = append(w.freePorts, entry.Port)
	w.mu.Unlock()

	slog.Info("stopped embedded agent", "vm_id", vmID)
	return nil
}

// ── FC Reverse Proxy ────────────────────────────────────────

// startFCProxy starts a reverse proxy that forwards from a public port
// to the guest agent's TAP IP. This makes the guest reachable from the
// scheduler or other external callers.
func (w *NodeWorker) startFCProxy(vmID string, port int, guestURL string) error {
	target, err := url.Parse(guestURL)
	if err != nil {
		return fmt.Errorf("parse guest URL: %w", err)
	}

	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := &http.Server{
		Addr:    fmt.Sprintf(":%d", port),
		Handler: proxy,
	}

	w.mu.Lock()
	w.fcProxies[vmID] = srv
	w.mu.Unlock()

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("FC proxy error", "vm_id", vmID, "port", port, "err", err)
		}
	}()

	slog.Info("started FC reverse proxy", "vm_id", vmID, "port", port, "target", guestURL)
	return nil
}

// stopFCProxy shuts down the reverse proxy for a VM.
func (w *NodeWorker) stopFCProxy(vmID string) {
	w.mu.Lock()
	srv, ok := w.fcProxies[vmID]
	if ok {
		delete(w.fcProxies, vmID)
	}
	w.mu.Unlock()

	if ok && srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		slog.Info("stopped FC reverse proxy", "vm_id", vmID)
	}
}

// ── Port Management ─────────────────────────────────────────

// allocatePort returns the next available port.
func (w *NodeWorker) allocatePort() int {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.freePorts) > 0 {
		port := w.freePorts[0]
		w.freePorts = w.freePorts[1:]
		return port
	}
	port := w.nextPort
	w.nextPort++
	return port
}

// ── Heartbeat ───────────────────────────────────────────────

// heartbeatLoop periodically updates the host record in the KV store.
func (w *NodeWorker) heartbeatLoop(ctx context.Context) {
	interval := time.Duration(w.config.HeartbeatIntervalSeconds * float64(time.Second))
	if interval <= 0 {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if w.hosts == nil {
				continue
			}
			rec, err := w.hosts.Get(w.config.HostID)
				if err != nil || rec == nil {
					// Host record missing (maybe KV was purged). Re-register.
					rec, err = w.hosts.RegisterHost(
						w.config.HostID,
						w.config.TotalMemoryMB,
						w.config.TotalVCPUs,
						nil,
					)
					if err != nil {
						slog.Warn("heartbeat: re-register failed", "err", err)
						continue
					}
					slog.Info("heartbeat: re-registered host", "host_id", w.config.HostID)
				}
			rec.LastHeartbeat = float64(time.Now().Unix())
			data, err := rec.ToJSON()
			if err != nil {
				continue
			}
			if _, err := w.hosts.kv.Put(w.config.HostID, data); err != nil {
				slog.Warn("heartbeat: failed to put host", "err", err)
			}
		}
	}
}

// ── Helpers ─────────────────────────────────────────────────

// intParam extracts an int from a map[string]any with a fallback.
func intParam(m map[string]any, key string, dflt int) int {
	v, ok := m[key]
	if !ok {
		return dflt
	}
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	case int64:
		return int(n)
	default:
		return dflt
	}
}
