package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// newTestMigrationController creates a MigrationController wired up with
// in-memory stores, a mock node operator, and an optional httptest agent server.
func newTestMigrationController(t *testing.T, agentServerURL string) (*MigrationController, *AgentRegistry, *HostManager, *mockNodeOperator) {
	t.Helper()

	agentsKV := NewMemoryKVStore()
	hostsKV := NewMemoryKVStore()

	reg := NewAgentRegistry(agentsKV)
	hosts := NewHostManager(hostsKV)

	nodes := &mockNodeOperator{
		snapshotFn: func(ctx context.Context, hostID, vmID, agentID string) (*SnapshotResult, error) {
			return &SnapshotResult{SnapshotID: "snap-" + agentID, SizeBytes: 4096}, nil
		},
		restoreFn: func(ctx context.Context, hostID, snapshotID, agentID string, agentType string, circuitConfig map[string]any) (*VMResult, error) {
			return &VMResult{
				VMID:       "vm-new-" + agentID,
				ControlURL: agentServerURL,
			}, nil
		},
	}

	cfg := DefaultSchedulerConfig()
	mc := NewMigrationController(&cfg, nil, reg, hosts, nodes)
	mc.client = &http.Client{Timeout: 5 * time.Second}

	return mc, reg, hosts, nodes
}

// newMockPauseServer returns an httptest server that responds 200 to POST /pause.
func newMockPauseServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/pause" {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "pausing"})
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
}

func TestMigrateAgent_FullFlow(t *testing.T) {
	agentServer := newMockPauseServer(t)
	defer agentServer.Close()

	mc, reg, hosts, _ := newTestMigrationController(t, agentServer.URL)
	ctx := context.Background()

	// Register source and target hosts.
	if _, err := hosts.RegisterHost("host-src", 8192, 16, nil); err != nil {
		t.Fatalf("register source host: %v", err)
	}
	if _, err := hosts.RegisterHost("host-dst", 8192, 16, nil); err != nil {
		t.Fatalf("register target host: %v", err)
	}

	// Register and set up agent on source host.
	if _, err := reg.Register("agent-1", "cust-1", WithMemoryMB(512), WithVCPUs(2)); err != nil {
		t.Fatalf("register agent: %v", err)
	}
	if _, err := reg.Update("agent-1", map[string]any{
		"status":      string(AgentRunning),
		"vm_id":       "vm-old-1",
		"host_id":     "host-src",
		"control_url": agentServer.URL,
	}); err != nil {
		t.Fatalf("update agent: %v", err)
	}

	// Allocate resources on source host.
	if _, err := hosts.Allocate("host-src", "vm-old-1", 512, 2); err != nil {
		t.Fatalf("allocate source: %v", err)
	}

	// Send commit in background so waitForCommit succeeds.
	go func() {
		time.Sleep(50 * time.Millisecond)
		mc.onCommit("agent-1", map[string]any{"type": "commit"})
	}()

	// Migrate to target host.
	if err := mc.MigrateAgent(ctx, "agent-1", "host-dst"); err != nil {
		t.Fatalf("MigrateAgent: %v", err)
	}

	// Verify registry updated.
	rec, err := reg.Get("agent-1")
	if err != nil {
		t.Fatalf("Get agent: %v", err)
	}
	if rec.Status != AgentRunning {
		t.Errorf("status = %q, want %q", rec.Status, AgentRunning)
	}
	if rec.VMID != "vm-new-agent-1" {
		t.Errorf("vm_id = %q, want vm-new-agent-1", rec.VMID)
	}
	if rec.HostID != "host-dst" {
		t.Errorf("host_id = %q, want host-dst", rec.HostID)
	}
	if rec.SnapshotID != "snap-agent-1" {
		t.Errorf("snapshot_id = %q, want snap-agent-1", rec.SnapshotID)
	}
	if rec.ControlURL != agentServer.URL {
		t.Errorf("control_url = %q, want %q", rec.ControlURL, agentServer.URL)
	}

	// Verify source host released.
	srcHost, _ := hosts.Get("host-src")
	if srcHost.UsedMemoryMB != 0 {
		t.Errorf("source host used memory = %d, want 0", srcHost.UsedMemoryMB)
	}
	if srcHost.UsedVCPUs != 0 {
		t.Errorf("source host used vcpus = %d, want 0", srcHost.UsedVCPUs)
	}

	// Verify target host allocated.
	dstHost, _ := hosts.Get("host-dst")
	if dstHost.UsedMemoryMB != 512 {
		t.Errorf("target host used memory = %d, want 512", dstHost.UsedMemoryMB)
	}
	if dstHost.UsedVCPUs != 2 {
		t.Errorf("target host used vcpus = %d, want 2", dstHost.UsedVCPUs)
	}
}

func TestMigrateAgent_AutoSelectHost(t *testing.T) {
	agentServer := newMockPauseServer(t)
	defer agentServer.Close()

	mc, reg, hosts, _ := newTestMigrationController(t, agentServer.URL)
	ctx := context.Background()

	// Register source host (will be excluded) and target host.
	if _, err := hosts.RegisterHost("host-src", 8192, 16, nil); err != nil {
		t.Fatalf("register source host: %v", err)
	}
	if _, err := hosts.RegisterHost("host-auto", 8192, 16, nil); err != nil {
		t.Fatalf("register target host: %v", err)
	}

	if _, err := reg.Register("agent-auto", "cust-auto", WithMemoryMB(256), WithVCPUs(1)); err != nil {
		t.Fatalf("register agent: %v", err)
	}
	if _, err := reg.Update("agent-auto", map[string]any{
		"status":      string(AgentRunning),
		"vm_id":       "vm-old-auto",
		"host_id":     "host-src",
		"control_url": agentServer.URL,
	}); err != nil {
		t.Fatalf("update agent: %v", err)
	}
	if _, err := hosts.Allocate("host-src", "vm-old-auto", 256, 1); err != nil {
		t.Fatalf("allocate source: %v", err)
	}

	// Fire commit.
	go func() {
		time.Sleep(50 * time.Millisecond)
		mc.onCommit("agent-auto", nil)
	}()

	// Migrate without specifying target.
	if err := mc.MigrateAgent(ctx, "agent-auto", ""); err != nil {
		t.Fatalf("MigrateAgent: %v", err)
	}

	rec, _ := reg.Get("agent-auto")
	if rec.HostID != "host-auto" {
		t.Errorf("host_id = %q, want host-auto (auto-selected, excluding source)", rec.HostID)
	}
}

func TestSuspendAgent_FullFlow(t *testing.T) {
	agentServer := newMockPauseServer(t)
	defer agentServer.Close()

	mc, reg, hosts, _ := newTestMigrationController(t, agentServer.URL)
	ctx := context.Background()

	// Register host and agent.
	if _, err := hosts.RegisterHost("host-1", 8192, 16, nil); err != nil {
		t.Fatalf("register host: %v", err)
	}
	if _, err := reg.Register("agent-s1", "cust-s1", WithMemoryMB(256), WithVCPUs(1)); err != nil {
		t.Fatalf("register agent: %v", err)
	}
	if _, err := reg.Update("agent-s1", map[string]any{
		"status":      string(AgentRunning),
		"vm_id":       "vm-s1",
		"host_id":     "host-1",
		"control_url": agentServer.URL,
	}); err != nil {
		t.Fatalf("update agent: %v", err)
	}
	if _, err := hosts.Allocate("host-1", "vm-s1", 256, 1); err != nil {
		t.Fatalf("allocate: %v", err)
	}

	// Fire commit.
	go func() {
		time.Sleep(50 * time.Millisecond)
		mc.onCommit("agent-s1", nil)
	}()

	if err := mc.SuspendAgent(ctx, "agent-s1"); err != nil {
		t.Fatalf("SuspendAgent: %v", err)
	}

	// Verify registry.
	rec, _ := reg.Get("agent-s1")
	if rec.Status != AgentSuspended {
		t.Errorf("status = %q, want %q", rec.Status, AgentSuspended)
	}
	if rec.VMID != "" {
		t.Errorf("vm_id = %q, want empty", rec.VMID)
	}
	if rec.HostID != "" {
		t.Errorf("host_id = %q, want empty", rec.HostID)
	}
	if rec.ControlURL != "" {
		t.Errorf("control_url = %q, want empty", rec.ControlURL)
	}
	if rec.SnapshotID != "snap-agent-s1" {
		t.Errorf("snapshot_id = %q, want snap-agent-s1", rec.SnapshotID)
	}

	// Verify host released.
	hostRec, _ := hosts.Get("host-1")
	if hostRec.UsedMemoryMB != 0 {
		t.Errorf("host used memory = %d, want 0", hostRec.UsedMemoryMB)
	}
	if hostRec.UsedVCPUs != 0 {
		t.Errorf("host used vcpus = %d, want 0", hostRec.UsedVCPUs)
	}
}

func TestSuspendAgent_AlreadySuspended(t *testing.T) {
	mc, reg, _, _ := newTestMigrationController(t, "")
	ctx := context.Background()

	if _, err := reg.Register("agent-already", "cust-already"); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := reg.Update("agent-already", map[string]any{
		"status": string(AgentSuspended),
	}); err != nil {
		t.Fatalf("update: %v", err)
	}

	// Should be a no-op.
	if err := mc.SuspendAgent(ctx, "agent-already"); err != nil {
		t.Fatalf("SuspendAgent should succeed for already-suspended agent: %v", err)
	}
}

func TestDrainHost(t *testing.T) {
	agentServer := newMockPauseServer(t)
	defer agentServer.Close()

	mc, reg, hosts, _ := newTestMigrationController(t, agentServer.URL)
	ctx := context.Background()

	// Register source host with 2 agents and a target host.
	if _, err := hosts.RegisterHost("host-drain", 8192, 16, nil); err != nil {
		t.Fatalf("register drain host: %v", err)
	}
	if _, err := hosts.RegisterHost("host-target", 8192, 16, nil); err != nil {
		t.Fatalf("register target host: %v", err)
	}

	// Agent 1
	if _, err := reg.Register("agent-d1", "cust-d1", WithMemoryMB(256), WithVCPUs(1)); err != nil {
		t.Fatalf("register agent-d1: %v", err)
	}
	if _, err := reg.Update("agent-d1", map[string]any{
		"status":      string(AgentRunning),
		"vm_id":       "vm-d1",
		"host_id":     "host-drain",
		"control_url": agentServer.URL,
	}); err != nil {
		t.Fatalf("update agent-d1: %v", err)
	}
	if _, err := hosts.Allocate("host-drain", "vm-d1", 256, 1); err != nil {
		t.Fatalf("allocate d1: %v", err)
	}

	// Agent 2
	if _, err := reg.Register("agent-d2", "cust-d2", WithMemoryMB(512), WithVCPUs(2)); err != nil {
		t.Fatalf("register agent-d2: %v", err)
	}
	if _, err := reg.Update("agent-d2", map[string]any{
		"status":      string(AgentRunning),
		"vm_id":       "vm-d2",
		"host_id":     "host-drain",
		"control_url": agentServer.URL,
	}); err != nil {
		t.Fatalf("update agent-d2: %v", err)
	}
	if _, err := hosts.Allocate("host-drain", "vm-d2", 512, 2); err != nil {
		t.Fatalf("allocate d2: %v", err)
	}

	// Fire commits continuously so each migration's waitForCommit picks them up.
	stopCommits := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopCommits:
				return
			default:
				mc.onCommit("agent-d1", nil)
				mc.onCommit("agent-d2", nil)
				time.Sleep(30 * time.Millisecond)
			}
		}
	}()
	defer close(stopCommits)

	if err := mc.DrainHost(ctx, "host-drain"); err != nil {
		t.Fatalf("DrainHost: %v", err)
	}

	// Verify host marked as draining.
	hostRec, _ := hosts.Get("host-drain")
	if hostRec.Status != "draining" {
		t.Errorf("host status = %q, want draining", hostRec.Status)
	}

	// Verify both agents migrated to target host.
	rec1, _ := reg.Get("agent-d1")
	if rec1.Status != AgentRunning {
		t.Errorf("agent-d1 status = %q, want %q", rec1.Status, AgentRunning)
	}
	if rec1.HostID != "host-target" {
		t.Errorf("agent-d1 host_id = %q, want host-target", rec1.HostID)
	}

	rec2, _ := reg.Get("agent-d2")
	if rec2.Status != AgentRunning {
		t.Errorf("agent-d2 status = %q, want %q", rec2.Status, AgentRunning)
	}
	if rec2.HostID != "host-target" {
		t.Errorf("agent-d2 host_id = %q, want host-target", rec2.HostID)
	}
}

func TestCommitWaiter(t *testing.T) {
	mc, reg, _, _ := newTestMigrationController(t, "")

	// Register agent so onCommit can update it.
	if _, err := reg.Register("agent-cw", "cust-cw"); err != nil {
		t.Fatalf("register: %v", err)
	}

	ctx := context.Background()
	done := make(chan error, 1)

	go func() {
		done <- mc.waitForCommit(ctx, "agent-cw", 5*time.Second)
	}()

	// Give waitForCommit a moment to set up the channel.
	time.Sleep(50 * time.Millisecond)

	// Fire commit.
	mc.onCommit("agent-cw", map[string]any{"type": "commit"})

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waitForCommit should succeed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitForCommit did not unblock")
	}
}

func TestCommitWaiter_Timeout(t *testing.T) {
	mc, _, _, _ := newTestMigrationController(t, "")
	ctx := context.Background()

	err := mc.waitForCommit(ctx, "agent-timeout", 100*time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if err.Error() != "timed out waiting for commit from agent-timeout" {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCommitWaiter_ContextCancel(t *testing.T) {
	mc, _, _, _ := newTestMigrationController(t, "")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() {
		done <- mc.waitForCommit(ctx, "agent-cancel", 30*time.Second)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitForCommit did not unblock on cancel")
	}
}

func TestOnIdleTimeout_TriggersSuspend(t *testing.T) {
	agentServer := newMockPauseServer(t)
	defer agentServer.Close()

	mc, reg, hosts, _ := newTestMigrationController(t, agentServer.URL)

	// Enable idle suspend.
	mc.config.IdleSuspendEnabled = true

	// Register host and running agent.
	if _, err := hosts.RegisterHost("host-idle", 8192, 16, nil); err != nil {
		t.Fatalf("register host: %v", err)
	}
	if _, err := reg.Register("agent-idle", "cust-idle", WithMemoryMB(256), WithVCPUs(1)); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := reg.Update("agent-idle", map[string]any{
		"status":      string(AgentRunning),
		"vm_id":       "vm-idle",
		"host_id":     "host-idle",
		"control_url": agentServer.URL,
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, err := hosts.Allocate("host-idle", "vm-idle", 256, 1); err != nil {
		t.Fatalf("allocate: %v", err)
	}

	// Fire commit in background so suspend's waitForCommit succeeds.
	var committed atomic.Int32
	go func() {
		// Keep firing commits so the suspend flow picks it up.
		for i := 0; i < 20; i++ {
			time.Sleep(50 * time.Millisecond)
			mc.onCommit("agent-idle", nil)
			committed.Add(1)
		}
	}()

	// Fire idle_timeout event.
	mc.onIdleTimeout("agent-idle", map[string]any{
		"type":         "idle_timeout",
		"idle_seconds": float64(300),
	})

	// Wait for the goroutine-based suspend to complete.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := reg.Get("agent-idle")
		if rec != nil && rec.Status == AgentSuspended {
			return // success!
		}
		time.Sleep(50 * time.Millisecond)
	}

	rec, _ := reg.Get("agent-idle")
	t.Fatalf("expected SUSPENDED, got %q", rec.Status)
}

func TestOnHealth_UpdatesLastSeen(t *testing.T) {
	mc, reg, _, _ := newTestMigrationController(t, "")

	if _, err := reg.Register("agent-h1", "cust-h1"); err != nil {
		t.Fatalf("register: %v", err)
	}

	// Fire health event.
	before := float64(time.Now().Unix())
	mc.onHealth("agent-h1", map[string]any{"type": "health"})

	rec, _ := reg.Get("agent-h1")
	if rec.LastSeen < before {
		t.Errorf("last_seen = %v, want >= %v", rec.LastSeen, before)
	}
}

func TestMigrateAgent_NotFound(t *testing.T) {
	mc, _, _, _ := newTestMigrationController(t, "")
	ctx := context.Background()

	err := mc.MigrateAgent(ctx, "nonexistent", "")
	if err == nil {
		t.Fatal("expected error for nonexistent agent")
	}
}

func TestSuspendAgent_NotFound(t *testing.T) {
	mc, _, _, _ := newTestMigrationController(t, "")
	ctx := context.Background()

	err := mc.SuspendAgent(ctx, "nonexistent")
	if err == nil {
		t.Fatal("expected error for nonexistent agent")
	}
}

func TestPauseAgent_NoControlURL(t *testing.T) {
	mc, _, _, _ := newTestMigrationController(t, "")
	ctx := context.Background()

	rec := &AgentRecord{AgentID: "agent-no-url", ControlURL: ""}
	// Should not error — just skip.
	if err := mc.pauseAgent(ctx, rec); err != nil {
		t.Fatalf("pauseAgent should not error with empty URL: %v", err)
	}
}
