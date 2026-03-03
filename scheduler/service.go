package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/tgruben/vmagent-go/observability"
	"github.com/tgruben/vmagent-go/vm"
)

// ── LocalNodeClient ────────────────────────────────────────────────────────

// LocalNodeClient adapts a local vm.VMManager to the NodeOperator interface.
// Used when no NATS workers are running (single-node / backward-compat mode).
type LocalNodeClient struct {
	vm     vm.VMManager
	hostID string
}

// NewLocalNodeClient creates a LocalNodeClient wrapping the given VMManager.
func NewLocalNodeClient(vmMgr vm.VMManager, hostID string) *LocalNodeClient {
	return &LocalNodeClient{vm: vmMgr, hostID: hostID}
}

// CreateVM delegates to the local VMManager.
func (c *LocalNodeClient) CreateVM(ctx context.Context, hostID, agentID, customerID string, memoryMB, vcpus int, agentType string, circuitConfig map[string]any) (*VMResult, error) {
	info, err := c.vm.CreateVM(agentID, customerID, memoryMB, vcpus)
	if err != nil {
		return nil, err
	}
	return &VMResult{VMID: info.VMID, ControlURL: ""}, nil
}

// Snapshot delegates to the local VMManager.
func (c *LocalNodeClient) Snapshot(ctx context.Context, hostID, vmID, agentID string) (*SnapshotResult, error) {
	snap, err := c.vm.CreateSnapshot(vmID)
	if err != nil {
		return nil, err
	}
	return &SnapshotResult{SnapshotID: snap.SnapshotID, SizeBytes: snap.SizeBytes}, nil
}

// Restore delegates to the local VMManager.
func (c *LocalNodeClient) Restore(ctx context.Context, hostID, snapshotID, agentID string, agentType string, circuitConfig map[string]any) (*VMResult, error) {
	info, err := c.vm.RestoreFromSnapshot(snapshotID, hostID)
	if err != nil {
		return nil, err
	}
	return &VMResult{VMID: info.VMID, ControlURL: ""}, nil
}

// Destroy delegates to the local VMManager.
func (c *LocalNodeClient) Destroy(ctx context.Context, hostID, vmID string) error {
	return c.vm.DestroyVM(vmID)
}

// ── SchedulerService ───────────────────────────────────────────────────────

// SchedulerService is the composition root — wires everything together.
type SchedulerService struct {
	config       SchedulerConfig
	nats         *NATSClient
	registry     *AgentRegistry
	hosts        *HostManager
	router       *TaskRouter
	migration    *MigrationController
	nodes        NodeOperator
	metrics      *observability.MetricsCollector
	events       *observability.EventLog
	apiServer    *http.Server
	healthCancel context.CancelFunc
	mu           sync.Mutex
}

// NewSchedulerService creates a new SchedulerService with the given config.
func NewSchedulerService(config SchedulerConfig) *SchedulerService {
	return &SchedulerService{
		config: config,
	}
}

// Start connects to NATS and starts all sub-components.
//
// If NATS connection fails, the service falls back to local mode:
// in-memory KV stores and a LocalNodeClient backed by a VMManager.
func (s *SchedulerService) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 1. Try connecting to NATS.
	nc := NewNATSClient(s.config.NATS)
	err := nc.Connect(ctx)

	var agentsKV, hostsKV KVStore
	var natsConnected bool

	if err != nil {
		// NATS unavailable — fall back to local mode.
		slog.Warn("NATS connection failed, falling back to local mode", "error", err)
		agentsKV = NewMemoryKVStore()
		hostsKV = NewMemoryKVStore()
		nc = nil
	} else {
		natsConnected = true
		s.nats = nc
		agentsKV = NewNATSKVAdapter(nc.KVAgents())
		hostsKV = NewNATSKVAdapter(nc.KVHosts())
	}

	// 2. Create AgentRegistry and HostManager.
	s.registry = NewAgentRegistry(agentsKV)
	s.hosts = NewHostManager(hostsKV)

	// 3. Create NodeOperator.
	if natsConnected {
		s.nodes = NewNodeClient(nc, s.config.NodeCommandTimeout)
	} else {
		vmMgr, vmErr := vm.NewVMManager(
			s.config.VMManagerMode,
			s.config.VMBaseDir,
			s.config.VMSnapshotDir,
			nil,
		)
		if vmErr != nil {
			return fmt.Errorf("create VM manager: %w", vmErr)
		}
		s.nodes = NewLocalNodeClient(vmMgr, s.config.SchedulerID)
	}

	// 4. Create TaskRouter and MigrationController.
	s.router = NewTaskRouter(&s.config, s.nats, s.registry, s.hosts, s.nodes)
	s.migration = NewMigrationController(&s.config, s.nats, s.registry, s.hosts, s.nodes)

	// 5. Wire up observability.
	s.metrics = observability.NewMetricsCollector()
	s.events = observability.NewEventLog(100)
	promExporter := observability.NewPrometheusExporter(s.metrics)
	apiSrv := observability.NewAPIServer(s.metrics, s.events, NewRegistryAdapter(s.registry), NewHostAdapter(s.hosts))

	mux := http.NewServeMux()
	mux.Handle("/metrics", promExporter.Handler())
	// Use HandlerWithDashboard so the embedded SPA is served alongside API routes.
	mux.Handle("/", apiSrv.HandlerWithDashboard())

	s.apiServer = &http.Server{
		Addr:    s.config.APIListenAddr,
		Handler: mux,
	}
	go func() {
		slog.Info("HTTP API server starting", "addr", s.config.APIListenAddr)
		if err := s.apiServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("HTTP API server error", "error", err)
		}
	}()

	// Pass observability to router and migration controller.
	s.router.SetObservability(s.metrics, s.events)
	s.migration.SetObservability(s.metrics, s.events)

	// 6. Start router and migration.
	if err := s.router.Start(ctx); err != nil {
		return fmt.Errorf("start task router: %w", err)
	}
	if err := s.migration.Start(ctx); err != nil {
		return fmt.Errorf("start migration controller: %w", err)
	}

	// 6. In local mode, register a host with default resources.
	if !natsConnected {
		hostID := fmt.Sprintf("host-%d", os.Getpid())
		if _, err := s.hosts.RegisterHost(hostID, 4096, 8, nil); err != nil {
			slog.Warn("failed to register local host", "error", err)
		}
	}

	// 7. Start health check loop.
	healthCtx, cancel := context.WithCancel(context.Background())
	s.healthCancel = cancel
	go s.healthCheckLoop(healthCtx)

	slog.Info("SchedulerService started", "id", s.config.SchedulerID, "nats", natsConnected)
	return nil
}

// Stop cancels the health check loop, stops the router, and closes NATS.
func (s *SchedulerService) Stop(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.healthCancel != nil {
		s.healthCancel()
		s.healthCancel = nil
	}

	if s.apiServer != nil {
		if err := s.apiServer.Shutdown(ctx); err != nil {
			slog.Warn("HTTP API server shutdown", "error", err)
		}
		s.apiServer = nil
	}

	if s.router != nil {
		if err := s.router.Stop(); err != nil {
			slog.Warn("stop task router", "error", err)
		}
	}

	if s.nats != nil {
		if err := s.nats.Close(); err != nil {
			slog.Warn("close NATS", "error", err)
		}
	}

	slog.Info("SchedulerService stopped")
	return nil
}

// SubmitTask is a convenience API that submits a task via NATS request/reply,
// or falls back to direct routing when NATS is unavailable.
func (s *SchedulerService) SubmitTask(ctx context.Context, customerID, message, sessionID string) (map[string]any, error) {
	if sessionID == "" {
		sessionID = fmt.Sprintf("session-%d", time.Now().Unix())
	}

	payload := map[string]any{
		"customer_id": customerID,
		"message":     message,
		"session_id":  sessionID,
		"type":        "support_query",
	}

	// Try NATS request/reply if connected.
	if s.nats != nil && s.nats.Conn() != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal payload: %w", err)
		}

		msg, err := s.nats.Conn().RequestWithContext(
			ctx,
			s.config.NATS.TaskSubmitSubject,
			data,
		)
		if err != nil {
			return nil, fmt.Errorf("NATS request: %w", err)
		}

		var result map[string]any
		if err := json.Unmarshal(msg.Data, &result); err != nil {
			return nil, fmt.Errorf("unmarshal response: %w", err)
		}
		return result, nil
	}

	// Fallback: route directly.
	if s.router != nil {
		return s.router.RouteTask(ctx, payload)
	}

	return nil, fmt.Errorf("scheduler not started")
}

// ── Health Check Loop ──────────────────────────────────────────────────────

// healthCheckLoop periodically checks all running/idle agents for staleness.
func (s *SchedulerService) healthCheckLoop(ctx context.Context) {
	interval := time.Duration(s.config.HealthCheckIntervalSeconds * float64(time.Second))
	if interval <= 0 {
		interval = 30 * time.Second
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.checkAgentHealth(); err != nil {
				slog.Error("health check error", "error", err)
			}
		}
	}
}

// checkAgentHealth marks agents as UNHEALTHY if their last_seen timestamp
// is older than 3× the health check interval.
func (s *SchedulerService) checkAgentHealth() error {
	running, err := s.registry.ListByStatus(AgentRunning)
	if err != nil {
		return fmt.Errorf("list running agents: %w", err)
	}
	idle, err := s.registry.ListByStatus(AgentIdle)
	if err != nil {
		return fmt.Errorf("list idle agents: %w", err)
	}

	agents := append(running, idle...)
	staleThreshold := float64(time.Now().Unix()) - (s.config.HealthCheckIntervalSeconds * 3)

	for _, agent := range agents {
		if agent.LastSeen > 0 && agent.LastSeen < staleThreshold {
			slog.Warn("agent is stale",
				"agent_id", agent.AgentID,
				"last_seen_ago", fmt.Sprintf("%.0fs", float64(time.Now().Unix())-agent.LastSeen),
			)
			if _, err := s.registry.Update(agent.AgentID, map[string]any{
				"status": string(AgentUnhealthy),
			}); err != nil {
				slog.Error("failed to mark agent unhealthy",
					"agent_id", agent.AgentID, "error", err)
			}
		}
	}
	return nil
}
