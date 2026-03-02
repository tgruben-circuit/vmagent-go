package vm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestManager(t *testing.T) *MockVMManager {
	t.Helper()
	baseDir := t.TempDir()
	snapDir := t.TempDir()
	return NewMockVMManager(baseDir, snapDir)
}

func TestMockVMManager_CreateVM(t *testing.T) {
	mgr := newTestManager(t)

	vm, err := mgr.CreateVM("agent-1", "cust-1", 512, 2)
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Verify returned fields
	if !strings.HasPrefix(vm.VMID, "vm-agent-1-") {
		t.Errorf("unexpected VMID: %s", vm.VMID)
	}
	if vm.AgentID != "agent-1" {
		t.Errorf("AgentID = %q, want %q", vm.AgentID, "agent-1")
	}
	if vm.CustomerID != "cust-1" {
		t.Errorf("CustomerID = %q, want %q", vm.CustomerID, "cust-1")
	}
	if vm.State != VMRunning {
		t.Errorf("State = %q, want %q", vm.State, VMRunning)
	}
	if vm.MemoryMB != 512 {
		t.Errorf("MemoryMB = %d, want 512", vm.MemoryMB)
	}
	if vm.VCPUs != 2 {
		t.Errorf("VCPUs = %d, want 2", vm.VCPUs)
	}
	if !strings.HasPrefix(vm.HostID, "mock-host-") {
		t.Errorf("HostID = %q, want mock-host-* prefix", vm.HostID)
	}

	// Verify VM dir structure
	stateDir := filepath.Join(mgr.baseDir, vm.VMID, "state")
	if _, err := os.Stat(stateDir); err != nil {
		t.Errorf("state dir missing: %v", err)
	}

	// Verify state.db file exists
	stateDB := filepath.Join(stateDir, "state.db")
	if _, err := os.Stat(stateDB); err != nil {
		t.Errorf("state.db missing: %v", err)
	}
}

func TestMockVMManager_GetStateDBPath(t *testing.T) {
	mgr := newTestManager(t)

	vm, err := mgr.CreateVM("agent-2", "cust-2", 256, 1)
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	path := mgr.GetStateDBPath(vm.VMID)
	expected := filepath.Join(mgr.baseDir, vm.VMID, "state", "state.db")
	if path != expected {
		t.Errorf("GetStateDBPath = %q, want %q", path, expected)
	}

	// File should actually exist
	if _, err := os.Stat(path); err != nil {
		t.Errorf("state.db not on disk: %v", err)
	}
}

func TestMockVMManager_CreateSnapshot(t *testing.T) {
	mgr := newTestManager(t)

	// Write some data to state.db so snapshot has content
	vm, err := mgr.CreateVM("agent-3", "cust-3", 256, 1)
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	stateDB := mgr.GetStateDBPath(vm.VMID)
	_ = os.WriteFile(stateDB, []byte("test-data"), 0o644)

	snap, err := mgr.CreateSnapshot(vm.VMID)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	if !strings.HasPrefix(snap.SnapshotID, "snap-agent-3-") {
		t.Errorf("unexpected SnapshotID: %s", snap.SnapshotID)
	}
	if snap.AgentID != "agent-3" {
		t.Errorf("AgentID = %q, want %q", snap.AgentID, "agent-3")
	}
	if snap.VMID != vm.VMID {
		t.Errorf("VMID = %q, want %q", snap.VMID, vm.VMID)
	}
	if snap.SizeBytes <= 0 {
		t.Errorf("SizeBytes = %d, want > 0", snap.SizeBytes)
	}

	// Verify snapshot files exist
	snapDir := filepath.Join(mgr.snapshotDir, snap.SnapshotID)
	for _, fname := range []string{"state.db", "memory.bin", "metadata.json"} {
		if _, err := os.Stat(filepath.Join(snapDir, fname)); err != nil {
			t.Errorf("snapshot file %s missing: %v", fname, err)
		}
	}

	// Verify state.db content was copied
	content, err := os.ReadFile(filepath.Join(snapDir, "state.db"))
	if err != nil {
		t.Fatalf("read snapshot state.db: %v", err)
	}
	if string(content) != "test-data" {
		t.Errorf("snapshot state.db = %q, want %q", string(content), "test-data")
	}

	// Verify metadata.json
	metaBytes, err := os.ReadFile(filepath.Join(snapDir, "metadata.json"))
	if err != nil {
		t.Fatalf("read metadata.json: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		t.Fatalf("parse metadata.json: %v", err)
	}
	if meta["snapshot_id"] != snap.SnapshotID {
		t.Errorf("metadata snapshot_id = %v, want %s", meta["snapshot_id"], snap.SnapshotID)
	}
	if meta["agent_id"] != "agent-3" {
		t.Errorf("metadata agent_id = %v, want agent-3", meta["agent_id"])
	}

	// VM should be paused after snapshot
	if vm.State != VMPaused {
		t.Errorf("VM state = %q, want %q", vm.State, VMPaused)
	}
}

func TestMockVMManager_RestoreFromSnapshot(t *testing.T) {
	mgr := newTestManager(t)

	// Create and snapshot a VM
	vm, err := mgr.CreateVM("agent-4", "cust-4", 512, 2)
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	// Write data to state.db
	_ = os.WriteFile(mgr.GetStateDBPath(vm.VMID), []byte("restore-test"), 0o644)

	snap, err := mgr.CreateSnapshot(vm.VMID)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	// Restore to a new VM
	restored, err := mgr.RestoreFromSnapshot(snap.SnapshotID, "target-host-1")
	if err != nil {
		t.Fatalf("RestoreFromSnapshot: %v", err)
	}

	// Verify the restored VM
	if restored.VMID == vm.VMID {
		t.Error("restored VM should have a different VMID")
	}
	if restored.AgentID != "agent-4" {
		t.Errorf("AgentID = %q, want %q", restored.AgentID, "agent-4")
	}
	if restored.CustomerID != "cust-4" {
		t.Errorf("CustomerID = %q, want %q", restored.CustomerID, "cust-4")
	}
	if restored.HostID != "target-host-1" {
		t.Errorf("HostID = %q, want %q", restored.HostID, "target-host-1")
	}
	if restored.State != VMRunning {
		t.Errorf("State = %q, want %q", restored.State, VMRunning)
	}
	if restored.MemoryMB != 512 {
		t.Errorf("MemoryMB = %d, want 512", restored.MemoryMB)
	}
	if restored.VCPUs != 2 {
		t.Errorf("VCPUs = %d, want 2", restored.VCPUs)
	}

	// Verify state.db was restored
	restoredDB := mgr.GetStateDBPath(restored.VMID)
	content, err := os.ReadFile(restoredDB)
	if err != nil {
		t.Fatalf("read restored state.db: %v", err)
	}
	if string(content) != "restore-test" {
		t.Errorf("restored state.db = %q, want %q", string(content), "restore-test")
	}
}

func TestMockVMManager_DestroyVM(t *testing.T) {
	mgr := newTestManager(t)

	vm, err := mgr.CreateVM("agent-5", "cust-5", 256, 1)
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	vmDir := filepath.Join(mgr.baseDir, vm.VMID)

	// Verify dir exists
	if _, err := os.Stat(vmDir); err != nil {
		t.Fatalf("VM dir should exist: %v", err)
	}

	// Destroy
	if err := mgr.DestroyVM(vm.VMID); err != nil {
		t.Fatalf("DestroyVM: %v", err)
	}

	// Dir should be gone
	if _, err := os.Stat(vmDir); !os.IsNotExist(err) {
		t.Errorf("VM dir should be removed, got err: %v", err)
	}

	// Tracking should be cleared
	list, _ := mgr.ListVMs()
	if len(list) != 0 {
		t.Errorf("ListVMs after destroy: got %d, want 0", len(list))
	}

	// Destroying a non-existent VM should be a no-op
	if err := mgr.DestroyVM("nonexistent"); err != nil {
		t.Errorf("DestroyVM(nonexistent) = %v, want nil", err)
	}
}

func TestMockVMManager_ListVMs(t *testing.T) {
	mgr := newTestManager(t)

	_, err := mgr.CreateVM("agent-a", "cust-a", 256, 1)
	if err != nil {
		t.Fatalf("CreateVM 1: %v", err)
	}
	_, err = mgr.CreateVM("agent-b", "cust-b", 512, 2)
	if err != nil {
		t.Fatalf("CreateVM 2: %v", err)
	}

	list, err := mgr.ListVMs()
	if err != nil {
		t.Fatalf("ListVMs: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListVMs: got %d, want 2", len(list))
	}

	// Verify required keys exist
	for _, entry := range list {
		for _, key := range []string{"vm_id", "agent_id", "customer_id", "state", "host_id", "memory_mb", "uptime_seconds"} {
			if _, ok := entry[key]; !ok {
				t.Errorf("ListVMs entry missing key %q", key)
			}
		}
	}
}

func TestMockVMManager_ListSnapshots(t *testing.T) {
	mgr := newTestManager(t)

	vm, err := mgr.CreateVM("agent-s", "cust-s", 256, 1)
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	_, err = mgr.CreateSnapshot(vm.VMID)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	list, err := mgr.ListSnapshots()
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("ListSnapshots: got %d, want 1", len(list))
	}

	entry := list[0]
	for _, key := range []string{"snapshot_id", "agent_id", "size_bytes", "created_at"} {
		if _, ok := entry[key]; !ok {
			t.Errorf("ListSnapshots entry missing key %q", key)
		}
	}
}

func TestMockVMManager_FullLifecycle(t *testing.T) {
	mgr := newTestManager(t)

	// 1. Create VM
	vm, err := mgr.CreateVM("lifecycle-agent", "lifecycle-cust", 256, 1)
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	if vm.State != VMRunning {
		t.Fatalf("State = %q, want running", vm.State)
	}

	// Write unique data
	_ = os.WriteFile(mgr.GetStateDBPath(vm.VMID), []byte("lifecycle-data"), 0o644)

	// 2. Snapshot
	snap, err := mgr.CreateSnapshot(vm.VMID)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	// 3. Destroy original VM
	if err := mgr.DestroyVM(vm.VMID); err != nil {
		t.Fatalf("DestroyVM: %v", err)
	}
	list, _ := mgr.ListVMs()
	if len(list) != 0 {
		t.Fatalf("expected 0 VMs after destroy, got %d", len(list))
	}

	// 4. Restore from snapshot
	restored, err := mgr.RestoreFromSnapshot(snap.SnapshotID, "new-host-1")
	if err != nil {
		t.Fatalf("RestoreFromSnapshot: %v", err)
	}
	if restored.State != VMRunning {
		t.Errorf("restored State = %q, want running", restored.State)
	}
	if restored.AgentID != "lifecycle-agent" {
		t.Errorf("restored AgentID = %q, want lifecycle-agent", restored.AgentID)
	}

	// 5. Verify data
	content, err := os.ReadFile(mgr.GetStateDBPath(restored.VMID))
	if err != nil {
		t.Fatalf("read restored state.db: %v", err)
	}
	if string(content) != "lifecycle-data" {
		t.Errorf("restored data = %q, want %q", string(content), "lifecycle-data")
	}

	// Verify listing
	list, _ = mgr.ListVMs()
	if len(list) != 1 {
		t.Fatalf("expected 1 VM after restore, got %d", len(list))
	}
}

func TestMockVMManager_SecretInjection(t *testing.T) {
	// Save and restore env
	oldVal := os.Getenv("ANTHROPIC_API_KEY")
	defer func() {
		if oldVal == "" {
			os.Unsetenv("ANTHROPIC_API_KEY")
		} else {
			os.Setenv("ANTHROPIC_API_KEY", oldVal)
		}
	}()

	os.Setenv("ANTHROPIC_API_KEY", "sk-test-secret-12345")

	mgr := newTestManager(t)

	vm, err := mgr.CreateVM("secret-agent", "cust-s", 256, 1)
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Check secret file
	secretPath := filepath.Join(mgr.baseDir, vm.VMID, "secrets", "anthropic_api_key")
	content, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatalf("read secret file: %v", err)
	}
	if string(content) != "sk-test-secret-12345" {
		t.Errorf("secret content = %q, want %q", string(content), "sk-test-secret-12345")
	}

	// Check file permissions (0600)
	info, err := os.Stat(secretPath)
	if err != nil {
		t.Fatalf("stat secret file: %v", err)
	}
	perm := info.Mode().Perm()
	if perm != 0o600 {
		t.Errorf("secret file permissions = %o, want 600", perm)
	}
}

// TestMockVMManager_SnapshotErrors verifies error cases.
func TestMockVMManager_SnapshotErrors(t *testing.T) {
	mgr := newTestManager(t)

	// Snapshot non-existent VM
	_, err := mgr.CreateSnapshot("nonexistent")
	if err == nil {
		t.Error("expected error for nonexistent VM")
	}

	// Restore non-existent snapshot
	_, err = mgr.RestoreFromSnapshot("nonexistent", "")
	if err == nil {
		t.Error("expected error for nonexistent snapshot")
	}
}

// TestNewVMManager_Factory tests the factory function.
func TestNewVMManager_Factory(t *testing.T) {
	baseDir := t.TempDir()
	snapDir := t.TempDir()

	// Mock mode
	mgr, err := NewVMManager("mock", baseDir, snapDir, nil)
	if err != nil {
		t.Fatalf("NewVMManager(mock): %v", err)
	}
	if mgr == nil {
		t.Fatal("expected non-nil manager")
	}

	// Unknown mode
	_, err = NewVMManager("unknown", baseDir, snapDir, nil)
	if err == nil {
		t.Error("expected error for unknown mode")
	}
}

// TestDefaultFirecrackerConfig verifies the default config has expected values.
func TestDefaultFirecrackerConfig(t *testing.T) {
	cfg := DefaultFirecrackerConfig()

	if cfg.FirecrackerBin != "firecracker" {
		t.Errorf("FirecrackerBin = %q", cfg.FirecrackerBin)
	}
	if cfg.DefaultMemoryMB != 256 {
		t.Errorf("DefaultMemoryMB = %d", cfg.DefaultMemoryMB)
	}
	if cfg.DefaultVCPUs != 1 {
		t.Errorf("DefaultVCPUs = %d", cfg.DefaultVCPUs)
	}
	if cfg.BootTimeoutSeconds != 30.0 {
		t.Errorf("BootTimeoutSeconds = %f", cfg.BootTimeoutSeconds)
	}
	if cfg.SnapshotStoreBackend != "local" {
		t.Errorf("SnapshotStoreBackend = %q", cfg.SnapshotStoreBackend)
	}
	if cfg.ControlMode != "vsock" {
		t.Errorf("ControlMode = %q", cfg.ControlMode)
	}
}
