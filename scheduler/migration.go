package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tgruben/vmagent-go/observability"
)

// MigrationController orchestrates agent migration, suspension, and host draining.
//
// Subscribes to:
//   - agent.*.events (commit, idle_timeout, health signals from agents)
//   - scheduler.commands (migrate, suspend, drain commands)
//
// Coordinates:
//   - pause agent → wait for commit → snapshot → destroy → restore on target
type MigrationController struct {
	config       *SchedulerConfig
	nats         *NATSClient
	registry     *AgentRegistry
	hosts        *HostManager
	nodes        NodeOperator
	metrics      *observability.MetricsCollector
	events       *observability.EventLog
	commitEvents map[string]chan struct{} // per-agent commit waiters
	mu           sync.Mutex
	client       *http.Client
	eventSub     *nats.Subscription
	cmdSub       *nats.Subscription
}

// SetObservability wires the metrics collector and event log into the migration controller.
func (m *MigrationController) SetObservability(mc *observability.MetricsCollector, el *observability.EventLog) {
	m.metrics = mc
	m.events = el
}

// NewMigrationController creates a new MigrationController.
func NewMigrationController(config *SchedulerConfig, nc *NATSClient, registry *AgentRegistry, hosts *HostManager, nodes NodeOperator) *MigrationController {
	return &MigrationController{
		config:       config,
		nats:         nc,
		registry:     registry,
		hosts:        hosts,
		nodes:        nodes,
		commitEvents: make(map[string]chan struct{}),
	}
}

// Start subscribes to agent events and scheduler commands, and creates an
// HTTP client for pause requests.
func (m *MigrationController) Start(ctx context.Context) error {
	m.client = &http.Client{Timeout: m.config.ControlServerTimeout}

	if m.nats != nil {
		var err error
		m.eventSub, err = m.nats.SubscribeAllAgentEvents(m.onAgentEvent)
		if err != nil {
			return fmt.Errorf("subscribe agent events: %w", err)
		}

		m.cmdSub, err = m.nats.SubscribeCommands(m.onCommand)
		if err != nil {
			return fmt.Errorf("subscribe commands: %w", err)
		}
	}

	slog.Info("MigrationController started")
	return nil
}

// Stop unsubscribes from all NATS subscriptions.
func (m *MigrationController) Stop() error {
	if m.eventSub != nil {
		_ = m.eventSub.Unsubscribe()
	}
	if m.cmdSub != nil {
		_ = m.cmdSub.Unsubscribe()
	}
	slog.Info("MigrationController stopped")
	return nil
}

// MigrateAgent live-migrates an agent to a different host.
//
// Steps:
//  1. Mark MIGRATING
//  2. Pause agent via control server
//  3. Wait for commit boundary
//  4. Snapshot VM on source host
//  5. Destroy old VM on source host
//  6. Select target host (if not specified)
//  7. Restore on target host
//  8. Update registry
func (m *MigrationController) MigrateAgent(ctx context.Context, agentID string, targetHostID string) error {
	if m.metrics != nil {
		m.metrics.IncCounter("migrations_started", nil)
	}

	// 1. Get record
	record, err := m.registry.Get(agentID)
	if err != nil {
		return fmt.Errorf("get agent: %w", err)
	}
	if record == nil {
		return fmt.Errorf("agent %s not found", agentID)
	}

	oldVMID := record.VMID
	oldHostID := record.HostID

	// 2. Mark as migrating
	if _, err := m.registry.Update(agentID, map[string]any{
		"status": string(AgentMigrating),
	}); err != nil {
		return fmt.Errorf("mark migrating: %w", err)
	}

	// On any error after this point, mark the agent as unhealthy.
	var migrationErr error
	defer func() {
		if migrationErr != nil {
			slog.Error("migration failed", "agent_id", agentID, "error", migrationErr)
			_, _ = m.registry.Update(agentID, map[string]any{
				"status": string(AgentUnhealthy),
			})
			if m.metrics != nil {
				m.metrics.IncCounter("migrations_failed", nil)
			}
		}
	}()

	// 3. Pause the agent
	slog.Info("migration: pausing agent", "agent_id", agentID, "control_url", record.ControlURL)
	if migrationErr = m.pauseAgent(ctx, record); migrationErr != nil {
		return migrationErr
	}
	slog.Info("migration: pause sent, waiting for commit", "agent_id", agentID)

	// 4. Wait for commit
	if migrationErr = m.waitForCommit(ctx, agentID, 60*time.Second); migrationErr != nil {
		// Python just logs a warning and proceeds — we do the same.
		slog.Warn("timed out waiting for commit, proceeding", "agent_id", agentID)
		migrationErr = nil
	}
	slog.Info("migration: commit received, snapshotting", "agent_id", agentID)

	// 5. Snapshot on source host
	snapResult, err := m.nodes.Snapshot(ctx, oldHostID, oldVMID, agentID)
	if err != nil {
		migrationErr = fmt.Errorf("snapshot: %w", err)
		return migrationErr
	}
	snapshotID := snapResult.SnapshotID
	slog.Info("migration: snapshot created", "agent_id", agentID, "snapshot_id", snapshotID)

	// 6. Destroy old VM on source host
	slog.Info("migration: destroying old VM", "agent_id", agentID, "host", oldHostID, "vm_id", oldVMID)
	if err := m.nodes.Destroy(ctx, oldHostID, oldVMID); err != nil {
		migrationErr = fmt.Errorf("destroy: %w", err)
		return migrationErr
	}
	if oldHostID != "" {
		if _, err := m.hosts.Release(oldHostID, oldVMID, record.MemoryMB, record.VCPUs); err != nil {
			migrationErr = fmt.Errorf("release host: %w", err)
			return migrationErr
		}
	}

	// 7. Select target host
	if targetHostID == "" {
		var excludeHosts []string
		if oldHostID != "" {
			excludeHosts = []string{oldHostID}
		}
		targetHostID, err = m.hosts.SelectHost(record.MemoryMB, record.VCPUs, excludeHosts)
		if err != nil {
			migrationErr = fmt.Errorf("select target host: %w", err)
			return migrationErr
		}
	}

	// 8. Restore on target host
	slog.Info("migration: restoring on target", "agent_id", agentID, "target_host", targetHostID, "snapshot_id", snapshotID)
	restoreResult, err := m.nodes.Restore(ctx, targetHostID, snapshotID, agentID, record.AgentType, record.CircuitConfig)
	if err != nil {
		migrationErr = fmt.Errorf("restore: %w", err)
		return migrationErr
	}
	newVMID := restoreResult.VMID
	controlURL := restoreResult.ControlURL

	// 9. Allocate on target host
	if _, err := m.hosts.Allocate(targetHostID, newVMID, record.MemoryMB, record.VCPUs); err != nil {
		migrationErr = fmt.Errorf("allocate host: %w", err)
		return migrationErr
	}

	// 10. Update registry
	now := float64(time.Now().Unix())
	if _, err := m.registry.Update(agentID, map[string]any{
		"status":      string(AgentRunning),
		"vm_id":       newVMID,
		"host_id":     targetHostID,
		"control_url": controlURL,
		"snapshot_id": snapshotID,
		"last_seen":   now,
	}); err != nil {
		migrationErr = fmt.Errorf("update registry: %w", err)
		return migrationErr
	}

	// 11. Publish migration event
	if m.nats != nil {
		_ = m.nats.PublishSchedulerEvent(map[string]any{
			"type":        "agent_migrated",
			"agent_id":    agentID,
			"from_host":   oldHostID,
			"to_host":     targetHostID,
			"snapshot_id": snapshotID,
			"timestamp":   now,
		})
	}

	if m.metrics != nil {
		m.metrics.IncCounter("migrations_completed", nil)
	}
	if m.events != nil {
		m.events.Add(observability.Event{
			Type:    "migration",
			AgentID: agentID,
			HostID:  targetHostID,
			Details: map[string]any{
				"from_host":   oldHostID,
				"to_host":     targetHostID,
				"snapshot_id": snapshotID,
			},
		})
	}

	slog.Info("migrated agent", "agent_id", agentID, "from", oldHostID, "to", targetHostID)
	return nil
}

// SuspendAgent suspends an agent: snapshot → destroy → mark SUSPENDED.
// The agent can be cold-restored on the next incoming task.
func (m *MigrationController) SuspendAgent(ctx context.Context, agentID string) error {
	record, err := m.registry.Get(agentID)
	if err != nil {
		return fmt.Errorf("get agent: %w", err)
	}
	if record == nil {
		return fmt.Errorf("agent %s not found", agentID)
	}

	if record.Status == AgentSuspended {
		slog.Info("agent already suspended", "agent_id", agentID)
		return nil
	}

	vmID := record.VMID
	hostID := record.HostID

	var suspendErr error
	defer func() {
		if suspendErr != nil {
			slog.Error("suspend failed", "agent_id", agentID, "error", suspendErr)
			_, _ = m.registry.Update(agentID, map[string]any{
				"status": string(AgentUnhealthy),
			})
		}
	}()

	// Pause agent
	if suspendErr = m.pauseAgent(ctx, record); suspendErr != nil {
		return suspendErr
	}

	// Wait for commit
	if suspendErr = m.waitForCommit(ctx, agentID, 30*time.Second); suspendErr != nil {
		slog.Warn("timed out waiting for commit, proceeding", "agent_id", agentID)
		suspendErr = nil
	}

	// Snapshot via NodeClient
	snapResult, err := m.nodes.Snapshot(ctx, hostID, vmID, agentID)
	if err != nil {
		suspendErr = fmt.Errorf("snapshot: %w", err)
		return suspendErr
	}
	snapshotID := snapResult.SnapshotID

	// Destroy VM via NodeClient
	if err := m.nodes.Destroy(ctx, hostID, vmID); err != nil {
		suspendErr = fmt.Errorf("destroy: %w", err)
		return suspendErr
	}
	if hostID != "" {
		if _, err := m.hosts.Release(hostID, vmID, record.MemoryMB, record.VCPUs); err != nil {
			suspendErr = fmt.Errorf("release host: %w", err)
			return suspendErr
		}
	}

	// Update registry
	if _, err := m.registry.Update(agentID, map[string]any{
		"status":      string(AgentSuspended),
		"vm_id":       "",
		"host_id":     "",
		"control_url": "",
		"snapshot_id": snapshotID,
	}); err != nil {
		suspendErr = fmt.Errorf("update registry: %w", err)
		return suspendErr
	}

	if m.nats != nil {
		_ = m.nats.PublishSchedulerEvent(map[string]any{
			"type":        "agent_suspended",
			"agent_id":    agentID,
			"snapshot_id": snapshotID,
			"timestamp":   float64(time.Now().Unix()),
		})
	}

	if m.metrics != nil {
		m.metrics.IncCounter("suspensions", nil)
	}
	if m.events != nil {
		m.events.Add(observability.Event{
			Type:    "suspension",
			AgentID: agentID,
			Details: map[string]any{
				"snapshot_id": snapshotID,
			},
		})
	}

	slog.Info("suspended agent", "agent_id", agentID, "snapshot_id", snapshotID)
	return nil
}

// DrainHost migrates all agents off a host.
func (m *MigrationController) DrainHost(ctx context.Context, hostID string) error {
	if m.metrics != nil {
		m.metrics.IncCounter("drains", nil)
	}
	if m.events != nil {
		m.events.Add(observability.Event{
			Type:   "drain",
			HostID: hostID,
			Details: map[string]any{
				"host_id": hostID,
			},
		})
	}

	_, err := m.hosts.DrainHost(hostID)
	if err != nil {
		return fmt.Errorf("drain host: %w", err)
	}

	// Find agents on this host
	allAgents, err := m.registry.ListAll()
	if err != nil {
		return fmt.Errorf("list agents: %w", err)
	}

	for _, agent := range allAgents {
		if agent.HostID == hostID {
			if err := m.MigrateAgent(ctx, agent.AgentID, ""); err != nil {
				slog.Error("failed to migrate agent during drain",
					"agent_id", agent.AgentID, "error", err)
			}
		}
	}

	return nil
}

// ── Event Handlers (private) ────────────────────────────────────────────────

// onAgentEvent dispatches agent events to the appropriate handler.
func (m *MigrationController) onAgentEvent(msg *nats.Msg) {
	var event map[string]any
	if err := json.Unmarshal(msg.Data, &event); err != nil {
		return
	}

	eventType, _ := event["type"].(string)
	agentID, _ := event["agent_id"].(string)

	if agentID == "" {
		// Extract from subject: agent.{agent_id}.events
		parts := strings.Split(msg.Subject, ".")
		if len(parts) >= 2 {
			agentID = parts[1]
		}
	}

	switch eventType {
	case "commit":
		m.onCommit(agentID, event)
	case "idle_timeout":
		m.onIdleTimeout(agentID, event)
	case "health":
		m.onHealth(agentID, event)
	}
}

// onCommit handles commit signal — update registry, notify waiters.
func (m *MigrationController) onCommit(agentID string, event map[string]any) {
	now := float64(time.Now().Unix())
	_, _ = m.registry.Update(agentID, map[string]any{
		"last_commit": now,
		"last_seen":   now,
	})

	// Wake any migration waiting on this commit
	m.mu.Lock()
	ch, ok := m.commitEvents[agentID]
	m.mu.Unlock()

	if ok {
		close(ch)
	}

	slog.Debug("agent committed", "agent_id", agentID)
}

// onIdleTimeout handles idle timeout — trigger suspend if enabled.
func (m *MigrationController) onIdleTimeout(agentID string, event map[string]any) {
	idleSeconds, _ := event["idle_seconds"].(float64)
	slog.Info("agent idle", "agent_id", agentID, "idle_seconds", idleSeconds)

	now := float64(time.Now().Unix())
	idleSince := now - idleSeconds
	_, _ = m.registry.Update(agentID, map[string]any{
		"status":     string(AgentIdle),
		"idle_since": idleSince,
		"last_seen":  now,
	})

	if m.config.IdleSuspendEnabled {
		slog.Info("suspending idle agent", "agent_id", agentID)
		go func() {
			if err := m.SuspendAgent(context.Background(), agentID); err != nil {
				slog.Error("failed to suspend idle agent", "agent_id", agentID, "error", err)
			}
		}()
	}
}

// onHealth handles health ping — update last_seen.
func (m *MigrationController) onHealth(agentID string, event map[string]any) {
	now := float64(time.Now().Unix())
	_, _ = m.registry.Update(agentID, map[string]any{
		"last_seen": now,
	})
}

// onCommand handles scheduler commands (migrate, suspend, drain).
func (m *MigrationController) onCommand(msg *nats.Msg) {
	var cmd map[string]any
	if err := json.Unmarshal(msg.Data, &cmd); err != nil {
		slog.Error("unmarshal command", "error", err)
		return
	}

	// Accept both "action" and "command" keys for backward compat.
	action, _ := cmd["action"].(string)
	if action == "" {
		action, _ = cmd["command"].(string)
	}

	slog.Info("received scheduler command", "action", action, "cmd", cmd)

	// Reply immediately so request/reply callers don't time out.
	respond := func(result map[string]any) {
		if msg.Reply != "" {
			data, _ := json.Marshal(result)
			_ = msg.Respond(data)
		}
	}

	switch action {
	case "migrate":
		agentID, _ := cmd["agent_id"].(string)
		targetHostID, _ := cmd["target_host_id"].(string)
		if agentID == "" {
			respond(map[string]any{"error": "agent_id required"})
			return
		}
		respond(map[string]any{"status": "accepted", "action": "migrate", "agent_id": agentID})
		go func() {
			if err := m.MigrateAgent(context.Background(), agentID, targetHostID); err != nil {
				slog.Error("migration failed", "agent_id", agentID, "error", err)
			}
		}()
	case "suspend":
		agentID, _ := cmd["agent_id"].(string)
		if agentID != "" {
			respond(map[string]any{"status": "accepted", "action": "suspend", "agent_id": agentID})
			go func() {
				_ = m.SuspendAgent(context.Background(), agentID)
			}()
		}
	case "drain":
		hostID, _ := cmd["host_id"].(string)
		if hostID != "" {
			respond(map[string]any{"status": "accepted", "action": "drain", "host_id": hostID})
			go func() {
				_ = m.DrainHost(context.Background(), hostID)
			}()
		}
	default:
		slog.Warn("unknown scheduler command", "action", action)
		respond(map[string]any{"error": "unknown command: " + action})
	}
}

// ── Helpers ─────────────────────────────────────────────────────────────────

// pauseAgent sends a pause request to the agent's control server.
func (m *MigrationController) pauseAgent(ctx context.Context, record *AgentRecord) error {
	if record.ControlURL == "" {
		slog.Warn("no control URL, skipping pause", "agent_id", record.AgentID)
		return nil
	}

	url := record.ControlURL + "/pause"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return fmt.Errorf("create pause request: %w", err)
	}

	resp, err := m.client.Do(req)
	if err != nil {
		slog.Warn("failed to send pause", "agent_id", record.AgentID, "error", err)
		return nil // Python logs warning and continues
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		slog.Info("pause requested", "agent_id", record.AgentID)
	} else {
		slog.Warn("pause request returned non-200", "agent_id", record.AgentID, "status", resp.StatusCode)
	}
	return nil
}

// waitForCommit waits for an agent's next commit boundary.
func (m *MigrationController) waitForCommit(ctx context.Context, agentID string, timeout time.Duration) error {
	ch := make(chan struct{})

	m.mu.Lock()
	m.commitEvents[agentID] = ch
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.commitEvents, agentID)
		m.mu.Unlock()
	}()

	select {
	case <-ch:
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("timed out waiting for commit from %s", agentID)
	case <-ctx.Done():
		return ctx.Err()
	}
}
