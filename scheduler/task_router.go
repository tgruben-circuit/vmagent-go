package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tgruben/vmagent-go/observability"
)

// TaskRouter routes incoming tasks to the correct agent VM.
//
// It subscribes to task.submit (NATS req/reply) and handles:
//  1. Resolve agent (by customer_id or agent_id)
//  2. Create agent if new customer
//  3. Wake agent if suspended
//  4. Forward task to agent's ControlServer via HTTP
type TaskRouter struct {
	config   *SchedulerConfig
	nats     *NATSClient
	registry *AgentRegistry
	hosts    *HostManager
	nodes    NodeOperator
	metrics  *observability.MetricsCollector
	events   *observability.EventLog
	client   *http.Client
	sub      *nats.Subscription // task.submit subscription
}

// SetObservability wires the metrics collector and event log into the router.
func (r *TaskRouter) SetObservability(mc *observability.MetricsCollector, el *observability.EventLog) {
	r.metrics = mc
	r.events = el
}

// NewTaskRouter creates a TaskRouter with the given dependencies.
func NewTaskRouter(
	config *SchedulerConfig,
	nc *NATSClient,
	registry *AgentRegistry,
	hosts *HostManager,
	nodes NodeOperator,
) *TaskRouter {
	return &TaskRouter{
		config:   config,
		nats:     nc,
		registry: registry,
		hosts:    hosts,
		nodes:    nodes,
	}
}

// Start creates the HTTP client and subscribes to task.submit.
func (r *TaskRouter) Start(ctx context.Context) error {
	r.client = &http.Client{
		Timeout: r.config.ControlServerTimeout,
	}

	if r.nats != nil {
		sub, err := r.nats.SubscribeTaskSubmit(r.onTaskSubmit)
		if err != nil {
			return fmt.Errorf("subscribe task.submit: %w", err)
		}
		r.sub = sub
	}

	slog.Info("TaskRouter started — listening on task.submit")
	return nil
}

// Stop closes the HTTP client and unsubscribes.
func (r *TaskRouter) Stop() error {
	if r.sub != nil {
		if err := r.sub.Unsubscribe(); err != nil {
			slog.Warn("unsubscribe task.submit", "error", err)
		}
		r.sub = nil
	}
	if r.client != nil {
		r.client.CloseIdleConnections()
		r.client = nil
	}
	return nil
}

// onTaskSubmit is the NATS callback for task.submit messages.
func (r *TaskRouter) onTaskSubmit(msg *nats.Msg) {
	var payload map[string]any
	var replyData []byte

	if err := json.Unmarshal(msg.Data, &payload); err != nil {
		replyData, _ = json.Marshal(map[string]any{
			"error": err.Error(), "status": "failed",
		})
	} else {
		result, err := r.RouteTask(context.Background(), payload)
		if err != nil {
			slog.Error("Task routing failed", "error", err)
			replyData, _ = json.Marshal(map[string]any{
				"error": err.Error(), "status": "failed",
			})
		} else {
			replyData, _ = json.Marshal(result)
		}
	}

	if msg.Reply != "" {
		_ = r.nats.Conn().Publish(msg.Reply, replyData)
	}
}

// RouteTask is the core routing logic.
func (r *TaskRouter) RouteTask(ctx context.Context, payload map[string]any) (map[string]any, error) {
	start := time.Now()
	if r.metrics != nil {
		r.metrics.IncCounter("tasks_submitted", nil)
	}

	customerID, _ := payload["customer_id"].(string)
	agentID, _ := payload["agent_id"].(string)
	message, _ := payload["message"].(string)
	sessionID, _ := payload["session_id"].(string)
	if sessionID == "" {
		sessionID = fmt.Sprintf("session-%d", time.Now().Unix())
	}
	taskType, _ := payload["type"].(string)
	if taskType == "" {
		taskType = "support_query"
	}
	agentType, _ := payload["agent_type"].(string)
	if agentType == "" {
		agentType = "vmagent"
	}
	var circuitConfig map[string]any
	if cc, ok := payload["circuit_config"].(map[string]any); ok {
		circuitConfig = cc
	}

	if customerID == "" && agentID == "" {
		return map[string]any{"error": "customer_id or agent_id required", "status": "failed"}, nil
	}

	// Resolve agent.
	var record *AgentRecord
	var err error
	if agentID != "" {
		record, err = r.registry.Get(agentID)
		if err != nil {
			return nil, fmt.Errorf("registry get: %w", err)
		}
	}
	if record == nil && customerID != "" {
		record, err = r.registry.FindByCustomer(customerID)
		if err != nil {
			return nil, fmt.Errorf("registry find by customer: %w", err)
		}
	}

	// Create agent if new customer.
	if record == nil {
		if customerID == "" {
			return map[string]any{
				"error":  fmt.Sprintf("Agent %s not found", agentID),
				"status": "failed",
			}, nil
		}
		record, err = r.createAgent(ctx, customerID, agentType, circuitConfig)
		if err != nil {
			return nil, fmt.Errorf("create agent: %w", err)
		}
		slog.Info("Created new agent",
			"agent_id", record.AgentID,
			"customer_id", customerID,
			"type", agentType)
	}

	// Wake if suspended.
	if record.Status == AgentSuspended {
		record, err = r.wakeAgent(ctx, record)
		if err != nil {
			return nil, fmt.Errorf("wake agent: %w", err)
		}
		slog.Info("Woke agent from suspension", "agent_id", record.AgentID)
	}

	// Agent must be running/idle/starting to accept tasks.
	switch record.Status {
	case AgentRunning, AgentIdle, AgentStarting:
		// OK
	default:
		return map[string]any{
			"error":    fmt.Sprintf("Agent %s is %s", record.AgentID, record.Status),
			"status":   "unavailable",
			"agent_id": record.AgentID,
		}, nil
	}

	// Forward task to agent's control server.
	taskBody := map[string]any{
		"type": taskType,
		"input": map[string]any{
			"message":    message,
			"session_id": sessionID,
		},
	}
	result, err := r.forwardToAgent(ctx, record.ControlURL, taskBody)
	if err != nil {
		if r.metrics != nil {
			r.metrics.IncCounter("tasks_failed", nil)
		}
		return nil, fmt.Errorf("forward to agent: %w", err)
	}

	durationMs := float64(time.Since(start).Milliseconds())
	if r.metrics != nil {
		r.metrics.IncCounter("tasks_completed", nil)
		r.metrics.RecordHistogram("task_duration_ms", durationMs, nil)
	}
	if r.events != nil {
		r.events.Add(observability.Event{
			Type:    "task",
			AgentID: record.AgentID,
			Details: map[string]any{
				"customer_id": record.CustomerID,
				"duration_ms": durationMs,
				"task_type":   taskType,
			},
		})
	}

	result["agent_id"] = record.AgentID
	result["customer_id"] = record.CustomerID
	return result, nil
}

// createAgent creates a new agent: select host -> create VM -> register.
func (r *TaskRouter) createAgent(ctx context.Context, customerID, agentType string, circuitConfig map[string]any) (*AgentRecord, error) {
	memoryMB := r.config.DefaultMemoryMB
	vcpus := r.config.DefaultVCPUs

	// Select host.
	hostID, err := r.hosts.SelectHost(memoryMB, vcpus, nil)
	if err != nil {
		return nil, fmt.Errorf("no host available with sufficient resources")
	}

	// Create VM via NodeOperator.
	agentID := fmt.Sprintf("agent-%s", customerID)
	vmResult, err := r.nodes.CreateVM(ctx, hostID, agentID, customerID, memoryMB, vcpus, agentType, circuitConfig)
	if err != nil {
		return nil, fmt.Errorf("create VM: %w", err)
	}

	// Allocate host resources.
	if _, err := r.hosts.Allocate(hostID, vmResult.VMID, memoryMB, vcpus); err != nil {
		return nil, fmt.Errorf("allocate host resources: %w", err)
	}

	// Register agent in KV (persist agent_type + circuit_config for wake).
	record, err := r.registry.Register(
		agentID, customerID,
		WithMemoryMB(memoryMB),
		WithVCPUs(vcpus),
		WithAgentType(agentType),
		WithCircuitConfig(circuitConfig),
	)
	if err != nil {
		return nil, fmt.Errorf("register agent: %w", err)
	}

	// Update with runtime info.
	record, err = r.registry.Update(agentID, map[string]any{
		"vm_id":       vmResult.VMID,
		"host_id":     hostID,
		"control_url": vmResult.ControlURL,
		"status":      string(AgentRunning),
		"last_seen":   float64(time.Now().Unix()),
	})
	if err != nil {
		return nil, fmt.Errorf("update agent record: %w", err)
	}

	if r.metrics != nil {
		r.metrics.IncCounter("vms_created", nil)
	}

	return record, nil
}

// wakeAgent wakes a suspended agent from its snapshot.
func (r *TaskRouter) wakeAgent(ctx context.Context, record *AgentRecord) (*AgentRecord, error) {
	if record.SnapshotID == "" {
		return nil, fmt.Errorf("Agent %s is suspended but has no snapshot", record.AgentID)
	}

	memoryMB := record.MemoryMB
	vcpus := record.VCPUs

	// Select host for restoration.
	hostID, err := r.hosts.SelectHost(memoryMB, vcpus, nil)
	if err != nil {
		return nil, fmt.Errorf("no host available for agent wake")
	}

	// Restore VM via NodeOperator.
	vmResult, err := r.nodes.Restore(ctx, hostID, record.SnapshotID, record.AgentID, record.AgentType, record.CircuitConfig)
	if err != nil {
		return nil, fmt.Errorf("restore VM: %w", err)
	}

	// Allocate host resources.
	if _, err := r.hosts.Allocate(hostID, vmResult.VMID, memoryMB, vcpus); err != nil {
		return nil, fmt.Errorf("allocate host resources: %w", err)
	}

	// Update registry.
	updated, err := r.registry.Update(record.AgentID, map[string]any{
		"status":      string(AgentRunning),
		"vm_id":       vmResult.VMID,
		"host_id":     hostID,
		"control_url": vmResult.ControlURL,
		"last_seen":   float64(time.Now().Unix()),
		"idle_since":  nil,
	})
	if err != nil {
		return nil, fmt.Errorf("update agent record: %w", err)
	}

	return updated, nil
}

// forwardToAgent POSTs a task to the agent's ControlServer.
func (r *TaskRouter) forwardToAgent(ctx context.Context, controlURL string, taskBody map[string]any) (map[string]any, error) {
	if controlURL == "" {
		return map[string]any{"error": "No control URL for agent", "status": "failed"}, nil
	}

	url := controlURL + "/task"
	body, err := json.Marshal(taskBody)
	if err != nil {
		return nil, fmt.Errorf("marshal task body: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := r.client.Do(req)
	if err != nil {
		slog.Error("Failed to forward task", "url", url, "error", err)
		return map[string]any{"error": err.Error(), "status": "forward_failed"}, nil
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	var result map[string]any
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}
	result["status"] = "routed"
	return result, nil
}
