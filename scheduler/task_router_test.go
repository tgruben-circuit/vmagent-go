package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// ── mockNodeOperator ───────────────────────────────────────────────────────

type mockNodeOperator struct {
	createVMFn func(ctx context.Context, hostID, agentID, customerID string, memoryMB, vcpus int, agentType string, circuitConfig map[string]any) (*VMResult, error)
	snapshotFn func(ctx context.Context, hostID, vmID, agentID string) (*SnapshotResult, error)
	restoreFn  func(ctx context.Context, hostID, snapshotID, agentID string, agentType string, circuitConfig map[string]any) (*VMResult, error)
	destroyFn  func(ctx context.Context, hostID, vmID string) error
}

func (m *mockNodeOperator) CreateVM(ctx context.Context, hostID, agentID, customerID string, memoryMB, vcpus int, agentType string, circuitConfig map[string]any) (*VMResult, error) {
	if m.createVMFn != nil {
		return m.createVMFn(ctx, hostID, agentID, customerID, memoryMB, vcpus, agentType, circuitConfig)
	}
	return &VMResult{VMID: "vm-default", ControlURL: "http://localhost:9100"}, nil
}

func (m *mockNodeOperator) Snapshot(ctx context.Context, hostID, vmID, agentID string) (*SnapshotResult, error) {
	if m.snapshotFn != nil {
		return m.snapshotFn(ctx, hostID, vmID, agentID)
	}
	return &SnapshotResult{SnapshotID: "snap-default", SizeBytes: 1024}, nil
}

func (m *mockNodeOperator) Restore(ctx context.Context, hostID, snapshotID, agentID string, agentType string, circuitConfig map[string]any) (*VMResult, error) {
	if m.restoreFn != nil {
		return m.restoreFn(ctx, hostID, snapshotID, agentID, agentType, circuitConfig)
	}
	return &VMResult{VMID: "vm-restored", ControlURL: "http://localhost:9100"}, nil
}

func (m *mockNodeOperator) Destroy(ctx context.Context, hostID, vmID string) error {
	if m.destroyFn != nil {
		return m.destroyFn(ctx, hostID, vmID)
	}
	return nil
}

// ── test helpers ─────────────────────────────────────────────────────────

// newMockAgentServer returns an httptest server that simulates an agent's
// control server. It responds to POST /task with a JSON body.
func newMockAgentServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/task" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"task_id": "t-123",
			"result":  "ok",
		})
	}))
}

// newTestRouter creates a TaskRouter wired up with in-memory stores and
// a mock node operator whose CreateVM/Restore return the given controlURL.
func newTestRouter(t *testing.T, controlURL string) (*TaskRouter, *AgentRegistry, *HostManager, *mockNodeOperator) {
	t.Helper()

	agentsKV := NewMemoryKVStore()
	hostsKV := NewMemoryKVStore()

	reg := NewAgentRegistry(agentsKV)
	hosts := NewHostManager(hostsKV)

	// Register a host with plenty of resources.
	if _, err := hosts.RegisterHost("host-1", 8192, 16, nil); err != nil {
		t.Fatalf("register host: %v", err)
	}

	nodes := &mockNodeOperator{
		createVMFn: func(ctx context.Context, hostID, agentID, customerID string, memoryMB, vcpus int, agentType string, circuitConfig map[string]any) (*VMResult, error) {
			return &VMResult{
				VMID:       "vm-" + agentID,
				ControlURL: controlURL,
			}, nil
		},
		restoreFn: func(ctx context.Context, hostID, snapshotID, agentID string, agentType string, circuitConfig map[string]any) (*VMResult, error) {
			return &VMResult{
				VMID:       "vm-restored-" + agentID,
				ControlURL: controlURL,
			}, nil
		},
	}

	cfg := DefaultSchedulerConfig()
	router := NewTaskRouter(&cfg, nil, reg, hosts, nodes)
	router.client = &http.Client{Timeout: 5 * time.Second}

	return router, reg, hosts, nodes
}

// ── Tests ────────────────────────────────────────────────────────────────

func TestRouteTask_NewCustomer(t *testing.T) {
	srv := newMockAgentServer(t)
	defer srv.Close()

	router, reg, _, _ := newTestRouter(t, srv.URL)
	ctx := context.Background()

	result, err := router.RouteTask(ctx, map[string]any{
		"customer_id": "cust-1",
		"message":     "hello",
	})
	if err != nil {
		t.Fatalf("RouteTask: %v", err)
	}

	// Should have created and forwarded.
	if result["status"] != "routed" {
		t.Errorf("status = %v, want routed", result["status"])
	}
	if result["agent_id"] != "agent-cust-1" {
		t.Errorf("agent_id = %v, want agent-cust-1", result["agent_id"])
	}
	if result["customer_id"] != "cust-1" {
		t.Errorf("customer_id = %v, want cust-1", result["customer_id"])
	}

	// Agent should exist in registry.
	rec, err := reg.Get("agent-cust-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec == nil {
		t.Fatal("agent should exist in registry")
	}
	if rec.Status != AgentRunning {
		t.Errorf("agent status = %q, want %q", rec.Status, AgentRunning)
	}
}

func TestRouteTask_ExistingAgent(t *testing.T) {
	srv := newMockAgentServer(t)
	defer srv.Close()

	router, reg, _, _ := newTestRouter(t, srv.URL)
	ctx := context.Background()

	// Pre-register a running agent.
	if _, err := reg.Register("agent-cust-2", "cust-2"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := reg.Update("agent-cust-2", map[string]any{
		"status":      string(AgentRunning),
		"control_url": srv.URL,
		"vm_id":       "vm-existing",
		"host_id":     "host-1",
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	result, err := router.RouteTask(ctx, map[string]any{
		"customer_id": "cust-2",
		"message":     "hello again",
	})
	if err != nil {
		t.Fatalf("RouteTask: %v", err)
	}

	if result["status"] != "routed" {
		t.Errorf("status = %v, want routed", result["status"])
	}
	if result["agent_id"] != "agent-cust-2" {
		t.Errorf("agent_id = %v, want agent-cust-2", result["agent_id"])
	}
}

func TestRouteTask_SuspendedAgent(t *testing.T) {
	srv := newMockAgentServer(t)
	defer srv.Close()

	router, reg, _, _ := newTestRouter(t, srv.URL)
	ctx := context.Background()

	// Pre-register a suspended agent with a snapshot.
	if _, err := reg.Register("agent-cust-3", "cust-3",
		WithMemoryMB(512), WithVCPUs(2), WithAgentType("vmagent")); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := reg.Update("agent-cust-3", map[string]any{
		"status":      string(AgentSuspended),
		"snapshot_id": "snap-abc",
		"host_id":     "host-1",
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	result, err := router.RouteTask(ctx, map[string]any{
		"customer_id": "cust-3",
		"message":     "wake up",
	})
	if err != nil {
		t.Fatalf("RouteTask: %v", err)
	}

	if result["status"] != "routed" {
		t.Errorf("status = %v, want routed", result["status"])
	}

	// Agent should now be running.
	rec, _ := reg.Get("agent-cust-3")
	if rec.Status != AgentRunning {
		t.Errorf("agent status = %q, want %q", rec.Status, AgentRunning)
	}
}

func TestRouteTask_UnavailableAgent(t *testing.T) {
	srv := newMockAgentServer(t)
	defer srv.Close()

	router, reg, _, _ := newTestRouter(t, srv.URL)
	ctx := context.Background()

	// Pre-register an agent in MIGRATING state.
	if _, err := reg.Register("agent-cust-4", "cust-4"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := reg.Update("agent-cust-4", map[string]any{
		"status": string(AgentMigrating),
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	result, err := router.RouteTask(ctx, map[string]any{
		"customer_id": "cust-4",
		"message":     "try",
	})
	if err != nil {
		t.Fatalf("RouteTask: %v", err)
	}

	if result["status"] != "unavailable" {
		t.Errorf("status = %v, want unavailable", result["status"])
	}
	if result["agent_id"] != "agent-cust-4" {
		t.Errorf("agent_id = %v, want agent-cust-4", result["agent_id"])
	}
}

func TestRouteTask_ByAgentID(t *testing.T) {
	srv := newMockAgentServer(t)
	defer srv.Close()

	router, reg, _, _ := newTestRouter(t, srv.URL)
	ctx := context.Background()

	// Pre-register a running agent.
	if _, err := reg.Register("my-agent", "cust-5"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := reg.Update("my-agent", map[string]any{
		"status":      string(AgentRunning),
		"control_url": srv.URL,
		"vm_id":       "vm-5",
		"host_id":     "host-1",
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	result, err := router.RouteTask(ctx, map[string]any{
		"agent_id": "my-agent",
		"message":  "direct route",
	})
	if err != nil {
		t.Fatalf("RouteTask: %v", err)
	}

	if result["status"] != "routed" {
		t.Errorf("status = %v, want routed", result["status"])
	}
	if result["agent_id"] != "my-agent" {
		t.Errorf("agent_id = %v, want my-agent", result["agent_id"])
	}
}

func TestRouteTask_MissingIDs(t *testing.T) {
	srv := newMockAgentServer(t)
	defer srv.Close()

	router, _, _, _ := newTestRouter(t, srv.URL)
	ctx := context.Background()

	result, err := router.RouteTask(ctx, map[string]any{
		"message": "no ids",
	})
	if err != nil {
		t.Fatalf("RouteTask: %v", err)
	}
	if result["status"] != "failed" {
		t.Errorf("status = %v, want failed", result["status"])
	}
}

func TestRouteTask_AgentIDNotFound(t *testing.T) {
	srv := newMockAgentServer(t)
	defer srv.Close()

	router, _, _, _ := newTestRouter(t, srv.URL)
	ctx := context.Background()

	result, err := router.RouteTask(ctx, map[string]any{
		"agent_id": "nonexistent",
		"message":  "hello",
	})
	if err != nil {
		t.Fatalf("RouteTask: %v", err)
	}
	if result["status"] != "failed" {
		t.Errorf("status = %v, want failed", result["status"])
	}
}

func TestCreateAgent(t *testing.T) {
	srv := newMockAgentServer(t)
	defer srv.Close()

	router, reg, hosts, nodes := newTestRouter(t, srv.URL)
	ctx := context.Background()

	// Track what was called.
	var calledHostID, calledAgentID, calledCustomerID string
	var calledMem, calledVCPUs int
	nodes.createVMFn = func(ctx context.Context, hostID, agentID, customerID string, memoryMB, vcpus int, agentType string, circuitConfig map[string]any) (*VMResult, error) {
		calledHostID = hostID
		calledAgentID = agentID
		calledCustomerID = customerID
		calledMem = memoryMB
		calledVCPUs = vcpus
		return &VMResult{
			VMID:       "vm-new",
			ControlURL: srv.URL,
		}, nil
	}

	record, err := router.createAgent(ctx, "cust-new", "vmagent", nil)
	if err != nil {
		t.Fatalf("createAgent: %v", err)
	}

	// Verify NodeOperator was called correctly.
	if calledHostID != "host-1" {
		t.Errorf("hostID = %q, want host-1", calledHostID)
	}
	if calledAgentID != "agent-cust-new" {
		t.Errorf("agentID = %q, want agent-cust-new", calledAgentID)
	}
	if calledCustomerID != "cust-new" {
		t.Errorf("customerID = %q, want cust-new", calledCustomerID)
	}
	if calledMem != 256 {
		t.Errorf("memoryMB = %d, want 256", calledMem)
	}
	if calledVCPUs != 1 {
		t.Errorf("vcpus = %d, want 1", calledVCPUs)
	}

	// Verify record.
	if record.Status != AgentRunning {
		t.Errorf("status = %q, want %q", record.Status, AgentRunning)
	}
	if record.VMID != "vm-new" {
		t.Errorf("vmID = %q, want vm-new", record.VMID)
	}
	if record.ControlURL != srv.URL {
		t.Errorf("controlURL = %q, want %q", record.ControlURL, srv.URL)
	}

	// Verify agent was registered.
	rec, _ := reg.Get("agent-cust-new")
	if rec == nil {
		t.Fatal("agent should exist in registry")
	}

	// Verify host was allocated.
	hostRec, _ := hosts.Get("host-1")
	if hostRec == nil {
		t.Fatal("host-1 should exist")
	}
	if hostRec.UsedMemoryMB != 256 {
		t.Errorf("host used memory = %d, want 256", hostRec.UsedMemoryMB)
	}
	if hostRec.UsedVCPUs != 1 {
		t.Errorf("host used vcpus = %d, want 1", hostRec.UsedVCPUs)
	}
}

func TestWakeAgent(t *testing.T) {
	srv := newMockAgentServer(t)
	defer srv.Close()

	router, reg, hosts, nodes := newTestRouter(t, srv.URL)
	ctx := context.Background()

	// Register a suspended agent with a snapshot.
	if _, err := reg.Register("agent-wake", "cust-wake",
		WithMemoryMB(512), WithVCPUs(2), WithAgentType("vmagent")); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := reg.Update("agent-wake", map[string]any{
		"status":      string(AgentSuspended),
		"snapshot_id": "snap-wake",
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	// Track restore call.
	var calledSnapshotID, calledAgentID string
	nodes.restoreFn = func(ctx context.Context, hostID, snapshotID, agentID string, agentType string, circuitConfig map[string]any) (*VMResult, error) {
		calledSnapshotID = snapshotID
		calledAgentID = agentID
		return &VMResult{
			VMID:       "vm-woken",
			ControlURL: srv.URL,
		}, nil
	}

	record, _ := reg.Get("agent-wake")
	updated, err := router.wakeAgent(ctx, record)
	if err != nil {
		t.Fatalf("wakeAgent: %v", err)
	}

	// Verify restore was called.
	if calledSnapshotID != "snap-wake" {
		t.Errorf("snapshotID = %q, want snap-wake", calledSnapshotID)
	}
	if calledAgentID != "agent-wake" {
		t.Errorf("agentID = %q, want agent-wake", calledAgentID)
	}

	// Verify updated record.
	if updated.Status != AgentRunning {
		t.Errorf("status = %q, want %q", updated.Status, AgentRunning)
	}
	if updated.VMID != "vm-woken" {
		t.Errorf("vmID = %q, want vm-woken", updated.VMID)
	}
	if updated.ControlURL != srv.URL {
		t.Errorf("controlURL = %q, want %q", updated.ControlURL, srv.URL)
	}

	// Verify host allocation.
	hostRec, _ := hosts.Get("host-1")
	if hostRec.UsedMemoryMB != 512 {
		t.Errorf("host used memory = %d, want 512", hostRec.UsedMemoryMB)
	}
	if hostRec.UsedVCPUs != 2 {
		t.Errorf("host used vcpus = %d, want 2", hostRec.UsedVCPUs)
	}

	// Verify registry updated.
	rec, _ := reg.Get("agent-wake")
	if rec.Status != AgentRunning {
		t.Errorf("registry status = %q, want %q", rec.Status, AgentRunning)
	}
}
