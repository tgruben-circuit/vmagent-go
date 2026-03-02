package vm

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// monotonic counter to ensure unique IDs even within the same second.
var idCounter atomic.Int64

// MockVMManager simulates Firecracker microVM lifecycle using directories.
// Snapshot/restore mechanics mirror what Firecracker does but use plain
// file copies instead of real memory dumps.
type MockVMManager struct {
	mu          sync.Mutex
	baseDir     string
	snapshotDir string
	hostID      string
	vms         map[string]*VMInfo
	snapshots   map[string]*Snapshot
}

// NewMockVMManager creates a new MockVMManager.
// baseDir defaults to /tmp/agent-vms, snapshotDir defaults to /tmp/agent-snapshots.
func NewMockVMManager(baseDir, snapshotDir string) *MockVMManager {
	if baseDir == "" {
		baseDir = "/tmp/agent-vms"
	}
	if snapshotDir == "" {
		snapshotDir = "/tmp/agent-snapshots"
	}
	_ = os.MkdirAll(baseDir, 0o755)
	_ = os.MkdirAll(snapshotDir, 0o755)

	id := uuid.New().String()
	hostID := "mock-host-" + id[:8]

	return &MockVMManager{
		baseDir:     baseDir,
		snapshotDir: snapshotDir,
		hostID:      hostID,
		vms:         make(map[string]*VMInfo),
		snapshots:   make(map[string]*Snapshot),
	}
}

// injectSecrets writes env-sourced secrets into {vmDir}/secrets/ as individual files.
func (m *MockVMManager) injectSecrets(vmDir string) {
	secretsDir := filepath.Join(vmDir, "secrets")
	_ = os.MkdirAll(secretsDir, 0o755)

	envKeys := []struct {
		envKey  string
		fileKey string
	}{
		{"ANTHROPIC_API_KEY", "anthropic_api_key"},
		{"AWS_ACCESS_KEY_ID", "aws_access_key_id"},
		{"AWS_SECRET_ACCESS_KEY", "aws_secret_access_key"},
		{"AWS_SESSION_TOKEN", "aws_session_token"},
	}

	count := 0
	for _, ek := range envKeys {
		val := os.Getenv(ek.envKey)
		if val == "" {
			continue
		}
		path := filepath.Join(secretsDir, ek.fileKey)
		if err := os.WriteFile(path, []byte(val), 0o600); err != nil {
			log.Printf("vm.mock: failed to write secret %s: %v", ek.fileKey, err)
			continue
		}
		count++
	}
	if count > 0 {
		log.Printf("vm.mock: injected %d secret(s) into %s", count, secretsDir)
	}
}

// ── VM Lifecycle ─────────────────────────────────────────────

// CreateVM creates a new microVM simulation directory for an agent.
func (m *MockVMManager) CreateVM(agentID, customerID string, memoryMB, vcpus int) (*VMInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	vmID := fmt.Sprintf("vm-%s-%d", agentID, nextID())
	vmDir := filepath.Join(m.baseDir, vmID)
	stateDir := filepath.Join(vmDir, "state")

	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, fmt.Errorf("create VM dir: %w", err)
	}

	// Create empty state.db
	stateDB := filepath.Join(stateDir, "state.db")
	if err := os.WriteFile(stateDB, nil, 0o644); err != nil {
		return nil, fmt.Errorf("create state.db: %w", err)
	}

	// Inject secrets from env
	m.injectSecrets(vmDir)

	vm := &VMInfo{
		VMID:       vmID,
		AgentID:    agentID,
		CustomerID: customerID,
		State:      VMRunning,
		HostID:     m.hostID,
		CreatedAt:  float64(time.Now().Unix()),
		MemoryMB:   memoryMB,
		VCPUs:      vcpus,
	}
	m.vms[vmID] = vm

	log.Printf("vm.mock: created VM %s for agent %s (%dMB, %d vCPU)",
		vmID, agentID, memoryMB, vcpus)
	return vm, nil
}

// GetStateDBPath returns the host-side path to the agent's state.db.
func (m *MockVMManager) GetStateDBPath(vmID string) string {
	return filepath.Join(m.baseDir, vmID, "state", "state.db")
}

// ── Snapshot ─────────────────────────────────────────────────

// CreateSnapshot snapshots a running VM by copying state files.
func (m *MockVMManager) CreateSnapshot(vmID string) (*Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	vm, ok := m.vms[vmID]
	if !ok {
		return nil, fmt.Errorf("VM %s not found", vmID)
	}
	if vm.State != VMRunning && vm.State != VMPaused {
		return nil, fmt.Errorf("VM %s is in state %s, cannot snapshot", vmID, vm.State)
	}

	vm.State = VMSnapshotting

	snapshotID := fmt.Sprintf("snap-%s-%d", vm.AgentID, nextID())
	snapDir := filepath.Join(m.snapshotDir, snapshotID)
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		vm.State = VMRunning
		return nil, fmt.Errorf("create snapshot dir: %w", err)
	}

	// Copy state.db
	stateSrc := filepath.Join(m.baseDir, vmID, "state", "state.db")
	stateDst := filepath.Join(snapDir, "state.db")
	if err := copyFileIfExists(stateSrc, stateDst); err != nil {
		vm.State = VMRunning
		return nil, fmt.Errorf("copy state.db: %w", err)
	}

	// Copy WAL and SHM if they exist
	for _, suffix := range []string{"-wal", "-shm"} {
		src := filepath.Join(m.baseDir, vmID, "state", "state.db"+suffix)
		dst := filepath.Join(snapDir, "state.db"+suffix)
		_ = copyFileIfExists(src, dst)
	}

	// Simulate memory dump
	memoryPath := filepath.Join(snapDir, "memory.bin")
	if err := os.WriteFile(memoryPath, []byte("MOCK_MEMORY_DUMP"), 0o644); err != nil {
		vm.State = VMRunning
		return nil, fmt.Errorf("write memory dump: %w", err)
	}

	// Metadata
	now := float64(time.Now().Unix())
	metadata := map[string]any{
		"snapshot_id":    snapshotID,
		"agent_id":       vm.AgentID,
		"customer_id":    vm.CustomerID,
		"source_vm_id":   vmID,
		"source_host_id": vm.HostID,
		"memory_mb":      vm.MemoryMB,
		"vcpus":          vm.VCPUs,
		"created_at":     now,
	}
	metaJSON, _ := json.MarshalIndent(metadata, "", "  ")
	metaPath := filepath.Join(snapDir, "metadata.json")
	if err := os.WriteFile(metaPath, metaJSON, 0o644); err != nil {
		vm.State = VMRunning
		return nil, fmt.Errorf("write metadata: %w", err)
	}

	// Calculate total size
	var totalSize int64
	_ = filepath.WalkDir(snapDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		totalSize += info.Size()
		return nil
	})

	snapshot := &Snapshot{
		SnapshotID:  snapshotID,
		AgentID:     vm.AgentID,
		VMID:        vmID,
		StateDBPath: stateDst,
		MemoryPath:  memoryPath,
		Metadata:    metadata,
		CreatedAt:   now,
		SizeBytes:   totalSize,
	}
	m.snapshots[snapshotID] = snapshot

	vm.State = VMPaused
	vm.SnapshotPath = snapDir

	log.Printf("vm.mock: created snapshot %s for VM %s (%d bytes)",
		snapshotID, vmID, totalSize)
	return snapshot, nil
}

// ── Restore ──────────────────────────────────────────────────

// RestoreFromSnapshot restores a VM from a snapshot.
func (m *MockVMManager) RestoreFromSnapshot(snapshotID string, targetHostID string) (*VMInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	snap, ok := m.snapshots[snapshotID]
	if !ok {
		return nil, fmt.Errorf("snapshot %s not found", snapshotID)
	}

	newHost := targetHostID
	if newHost == "" {
		newHost = m.hostID
	}

	vmID := fmt.Sprintf("vm-%s-%d", snap.AgentID, nextID())
	vmDir := filepath.Join(m.baseDir, vmID)
	stateDir := filepath.Join(vmDir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, fmt.Errorf("create VM dir: %w", err)
	}

	// Copy state.db from snapshot
	snapDir := filepath.Join(m.snapshotDir, snapshotID)
	stateSrc := filepath.Join(snapDir, "state.db")
	stateDst := filepath.Join(stateDir, "state.db")
	_ = copyFileIfExists(stateSrc, stateDst)

	// Copy WAL and SHM if they exist
	for _, suffix := range []string{"-wal", "-shm"} {
		src := filepath.Join(snapDir, "state.db"+suffix)
		dst := filepath.Join(stateDir, "state.db"+suffix)
		_ = copyFileIfExists(src, dst)
	}

	// Inject fresh secrets
	m.injectSecrets(vmDir)

	// Extract metadata fields with defaults
	memoryMB := intFromMeta(snap.Metadata, "memory_mb", 256)
	vcpus := intFromMeta(snap.Metadata, "vcpus", 1)
	customerID, _ := snap.Metadata["customer_id"].(string)

	vm := &VMInfo{
		VMID:       vmID,
		AgentID:    snap.AgentID,
		CustomerID: customerID,
		State:      VMRunning,
		HostID:     newHost,
		CreatedAt:  float64(time.Now().Unix()),
		MemoryMB:   memoryMB,
		VCPUs:      vcpus,
	}
	m.vms[vmID] = vm

	log.Printf("vm.mock: restored VM %s from snapshot %s on host %s",
		vmID, snapshotID, newHost)
	return vm, nil
}

// ── Destroy ──────────────────────────────────────────────────

// DestroyVM stops and cleans up a VM.
func (m *MockVMManager) DestroyVM(vmID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	vm, ok := m.vms[vmID]
	if !ok {
		return nil
	}

	vm.State = VMStopped
	vmDir := filepath.Join(m.baseDir, vmID)
	_ = os.RemoveAll(vmDir)
	delete(m.vms, vmID)

	log.Printf("vm.mock: destroyed VM %s", vmID)
	return nil
}

// RegisterSnapshot registers an externally-created snapshot so that
// RestoreFromSnapshot can find it.
func (m *MockVMManager) RegisterSnapshot(snap *Snapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snapshots[snap.SnapshotID] = snap
}

// GetSnapshotDir returns the base directory for snapshots.
func (m *MockVMManager) GetSnapshotDir() string {
	return m.snapshotDir
}

// ── Status ───────────────────────────────────────────────────

// ListVMs returns summary info for all tracked VMs.
func (m *MockVMManager) ListVMs() ([]map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := float64(time.Now().Unix())
	result := make([]map[string]any, 0, len(m.vms))
	for _, vm := range m.vms {
		result = append(result, map[string]any{
			"vm_id":          vm.VMID,
			"agent_id":       vm.AgentID,
			"customer_id":    vm.CustomerID,
			"state":          string(vm.State),
			"host_id":        vm.HostID,
			"memory_mb":      vm.MemoryMB,
			"uptime_seconds": now - vm.CreatedAt,
		})
	}
	return result, nil
}

// ListSnapshots returns summary info for all tracked snapshots.
func (m *MockVMManager) ListSnapshots() ([]map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	result := make([]map[string]any, 0, len(m.snapshots))
	for _, s := range m.snapshots {
		result = append(result, map[string]any{
			"snapshot_id": s.SnapshotID,
			"agent_id":    s.AgentID,
			"size_bytes":  s.SizeBytes,
			"created_at":  s.CreatedAt,
		})
	}
	return result, nil
}

// ── Helpers ──────────────────────────────────────────────────

// nextID returns a unique monotonically increasing ID based on Unix time + counter.
func nextID() int64 {
	return time.Now().Unix()*1000 + idCounter.Add(1)
}

// copyFileIfExists copies src to dst if src exists. Returns nil if src does not exist.
func copyFileIfExists(src, dst string) error {
	data, err := os.ReadFile(src)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// intFromMeta extracts an int from a map[string]any with a fallback default.
func intFromMeta(m map[string]any, key string, dflt int) int {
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
