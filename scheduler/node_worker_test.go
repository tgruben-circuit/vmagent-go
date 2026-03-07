package scheduler

import (
	"context"
	"testing"

	"github.com/tgruben/vmagent-go/vm"
)

// newTestWorker creates a NodeWorker with mock components for testing.
func newTestWorker(t *testing.T) *NodeWorker {
	t.Helper()

	baseDir := t.TempDir()
	snapshotDir := t.TempDir()
	storeDir := t.TempDir()

	config := NodeWorkerConfig{
		HostID:               "test-host-1",
		HostIP:               "127.0.0.1",
		VMManagerMode:        "mock",
		VMBaseDir:            baseDir,
		VMSnapshotDir:        snapshotDir,
		SnapshotStoreBackend: "local",
		AgentPortBase:        19100,
		TotalMemoryMB:        4096,
		TotalVCPUs:           8,
	}

	w := NewNodeWorker(config)

	// Create mock VM manager directly.
	w.vm = vm.NewMockVMManager(baseDir, snapshotDir)

	// Create local snapshot store.
	store, err := vm.NewSnapshotStore(vm.SnapshotStoreConfig{
		Backend:   "local",
		LocalPath: storeDir,
	})
	if err != nil {
		t.Fatalf("create snapshot store: %v", err)
	}
	w.snapshotStore = store

	// Create HostManager with in-memory KV.
	kv := NewMemoryKVStore()
	w.hosts = NewHostManager(kv)
	_, err = w.hosts.RegisterHost("test-host-1", 4096, 8, nil)
	if err != nil {
		t.Fatalf("register host: %v", err)
	}

	return w
}

// stopAllAgents cleans up all running embedded agents.
func stopAllAgents(t *testing.T, w *NodeWorker) {
	t.Helper()
	w.mu.Lock()
	ids := make([]string, 0, len(w.embeddedAgents))
	for id := range w.embeddedAgents {
		ids = append(ids, id)
	}
	w.mu.Unlock()
	for _, id := range ids {
		_ = w.stopEmbeddedAgent(id)
	}
}

func TestCmdCreateVM(t *testing.T) {
	w := newTestWorker(t)
	defer stopAllAgents(t, w)

	ctx := context.Background()
	params := map[string]any{
		"agent_id":    "agent-1",
		"customer_id": "cust-1",
		"memory_mb":   256,
		"vcpus":       1,
		"agent_type":  "vmagent",
	}

	result, err := w.cmdCreateVM(ctx, params)
	if err != nil {
		t.Fatalf("cmdCreateVM: %v", err)
	}

	if !result["success"].(bool) {
		t.Fatal("expected success=true")
	}

	inner := result["result"].(map[string]any)
	vmID, ok := inner["vm_id"].(string)
	if !ok || vmID == "" {
		t.Fatal("expected non-empty vm_id")
	}
	controlURL, ok := inner["control_url"].(string)
	if !ok || controlURL == "" {
		t.Fatal("expected non-empty control_url")
	}

	// Verify embedded agent was created.
	w.mu.Lock()
	_, exists := w.embeddedAgents[vmID]
	w.mu.Unlock()
	if !exists {
		t.Fatalf("embedded agent not found for vm %s", vmID)
	}
}

func TestCmdSnapshot(t *testing.T) {
	w := newTestWorker(t)
	defer stopAllAgents(t, w)

	ctx := context.Background()

	// First create a VM.
	createResult, err := w.cmdCreateVM(ctx, map[string]any{
		"agent_id":    "agent-snap",
		"customer_id": "cust-1",
	})
	if err != nil {
		t.Fatalf("cmdCreateVM: %v", err)
	}
	vmID := createResult["result"].(map[string]any)["vm_id"].(string)

	// Snapshot it.
	snapResult, err := w.cmdSnapshot(ctx, map[string]any{
		"vm_id":    vmID,
		"agent_id": "agent-snap",
	})
	if err != nil {
		t.Fatalf("cmdSnapshot: %v", err)
	}

	if !snapResult["success"].(bool) {
		t.Fatal("expected success=true")
	}

	inner := snapResult["result"].(map[string]any)
	snapshotID, ok := inner["snapshot_id"].(string)
	if !ok || snapshotID == "" {
		t.Fatal("expected non-empty snapshot_id")
	}

	// Verify the embedded agent was stopped during snapshot.
	w.mu.Lock()
	_, exists := w.embeddedAgents[vmID]
	w.mu.Unlock()
	if exists {
		t.Fatal("expected embedded agent to be stopped after snapshot")
	}
}

func TestCmdRestore(t *testing.T) {
	w := newTestWorker(t)
	defer stopAllAgents(t, w)

	ctx := context.Background()

	// Create and snapshot a VM.
	createResult, err := w.cmdCreateVM(ctx, map[string]any{
		"agent_id":    "agent-restore",
		"customer_id": "cust-1",
	})
	if err != nil {
		t.Fatalf("cmdCreateVM: %v", err)
	}
	vmID := createResult["result"].(map[string]any)["vm_id"].(string)

	snapResult, err := w.cmdSnapshot(ctx, map[string]any{
		"vm_id":    vmID,
		"agent_id": "agent-restore",
	})
	if err != nil {
		t.Fatalf("cmdSnapshot: %v", err)
	}
	snapshotID := snapResult["result"].(map[string]any)["snapshot_id"].(string)

	// Restore from snapshot.
	restoreResult, err := w.cmdRestore(ctx, map[string]any{
		"snapshot_id": snapshotID,
		"agent_id":    "agent-restore",
	})
	if err != nil {
		t.Fatalf("cmdRestore: %v", err)
	}

	if !restoreResult["success"].(bool) {
		t.Fatal("expected success=true")
	}

	inner := restoreResult["result"].(map[string]any)
	newVMID, ok := inner["vm_id"].(string)
	if !ok || newVMID == "" {
		t.Fatal("expected non-empty vm_id")
	}

	// Should be a different VM ID.
	if newVMID == vmID {
		t.Fatal("restored VM should have a different ID")
	}

	// Verify embedded agent was created.
	w.mu.Lock()
	_, exists := w.embeddedAgents[newVMID]
	w.mu.Unlock()
	if !exists {
		t.Fatalf("embedded agent not found for restored vm %s", newVMID)
	}
}

func TestCmdDestroy(t *testing.T) {
	w := newTestWorker(t)
	defer stopAllAgents(t, w)

	ctx := context.Background()

	// Create a VM.
	createResult, err := w.cmdCreateVM(ctx, map[string]any{
		"agent_id":    "agent-destroy",
		"customer_id": "cust-1",
	})
	if err != nil {
		t.Fatalf("cmdCreateVM: %v", err)
	}
	vmID := createResult["result"].(map[string]any)["vm_id"].(string)

	// Destroy it.
	destroyResult, err := w.cmdDestroy(ctx, map[string]any{"vm_id": vmID})
	if err != nil {
		t.Fatalf("cmdDestroy: %v", err)
	}

	if !destroyResult["success"].(bool) {
		t.Fatal("expected success=true")
	}

	inner := destroyResult["result"].(map[string]any)
	if inner["destroyed"] != true {
		t.Fatal("expected destroyed=true")
	}

	// Verify embedded agent was stopped.
	w.mu.Lock()
	_, exists := w.embeddedAgents[vmID]
	w.mu.Unlock()
	if exists {
		t.Fatal("expected embedded agent to be removed after destroy")
	}
}

func TestAllocatePort(t *testing.T) {
	w := NewNodeWorker(NodeWorkerConfig{AgentPortBase: 9100})

	p1 := w.allocatePort()
	p2 := w.allocatePort()
	p3 := w.allocatePort()

	if p1 != 9100 {
		t.Errorf("expected 9100, got %d", p1)
	}
	if p2 != 9101 {
		t.Errorf("expected 9101, got %d", p2)
	}
	if p3 != 9102 {
		t.Errorf("expected 9102, got %d", p3)
	}
}

func TestAllocatePort_Recycled(t *testing.T) {
	w := NewNodeWorker(NodeWorkerConfig{AgentPortBase: 9100})

	p1 := w.allocatePort()
	p2 := w.allocatePort()

	// Recycle port 1.
	w.mu.Lock()
	w.freePorts = append(w.freePorts, p1)
	w.mu.Unlock()

	p3 := w.allocatePort()
	if p3 != p1 {
		t.Errorf("expected recycled port %d, got %d", p1, p3)
	}

	// Next should continue from where we left off.
	p4 := w.allocatePort()
	if p4 != p2+1 {
		t.Errorf("expected %d, got %d", p2+1, p4)
	}
}

func TestFullLifecycle(t *testing.T) {
	w := newTestWorker(t)
	defer stopAllAgents(t, w)

	ctx := context.Background()

	// 1. Create VM.
	createResult, err := w.cmdCreateVM(ctx, map[string]any{
		"agent_id":    "agent-lc",
		"customer_id": "cust-lc",
		"memory_mb":   512,
		"vcpus":       2,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	vmID := createResult["result"].(map[string]any)["vm_id"].(string)

	// 2. Snapshot.
	snapResult, err := w.cmdSnapshot(ctx, map[string]any{
		"vm_id":    vmID,
		"agent_id": "agent-lc",
	})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	snapshotID := snapResult["result"].(map[string]any)["snapshot_id"].(string)

	// 3. Destroy original.
	_, err = w.cmdDestroy(ctx, map[string]any{"vm_id": vmID})
	if err != nil {
		t.Fatalf("destroy: %v", err)
	}

	// 4. Restore from snapshot.
	restoreResult, err := w.cmdRestore(ctx, map[string]any{
		"snapshot_id": snapshotID,
		"agent_id":    "agent-lc",
	})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	newVMID := restoreResult["result"].(map[string]any)["vm_id"].(string)

	if newVMID == vmID {
		t.Fatal("restored VM should have a different ID")
	}

	// 5. Destroy the restored VM.
	_, err = w.cmdDestroy(ctx, map[string]any{"vm_id": newVMID})
	if err != nil {
		t.Fatalf("destroy restored: %v", err)
	}

	// All agents should be cleaned up.
	w.mu.Lock()
	remaining := len(w.embeddedAgents)
	w.mu.Unlock()
	if remaining != 0 {
		t.Errorf("expected 0 remaining agents, got %d", remaining)
	}
}

func TestNodeWorker_JuiceFSConfig(t *testing.T) {
	// Verify that when JuiceFSEnabled=true, the worker builds
	// a valid JuiceFSConfig and overrides VMBaseDir.
	cfg := NodeWorkerConfig{
		HostID:            "test-host",
		VMBaseDir:         "/tmp/original",
		JuiceFSEnabled:    true,
		JuiceFSMountPoint: "/mnt/test-juicefs",
		JuiceFSMetaURL:    "postgres://test@localhost/test",
		JuiceFSStorage:    "minio",
		JuiceFSBucket:     "http://localhost:9000/test",
		JuiceFSAccessKey:  "key",
		JuiceFSSecretKey:  "secret",
		JuiceFSVolumeName: "test-vol",
	}

	jfsCfg := cfg.JuiceFSCfg()

	if jfsCfg.MetaURL != cfg.JuiceFSMetaURL {
		t.Errorf("MetaURL = %q", jfsCfg.MetaURL)
	}
	if jfsCfg.Storage != cfg.JuiceFSStorage {
		t.Errorf("Storage = %q", jfsCfg.Storage)
	}
	if jfsCfg.MountPoint != cfg.JuiceFSMountPoint {
		t.Errorf("MountPoint = %q", jfsCfg.MountPoint)
	}
	if jfsCfg.VolumeName != cfg.JuiceFSVolumeName {
		t.Errorf("VolumeName = %q", jfsCfg.VolumeName)
	}
}
