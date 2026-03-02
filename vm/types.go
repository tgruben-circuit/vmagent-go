package vm

import "fmt"

// VMState represents the lifecycle state of a microVM.
type VMState string

const (
	VMCreating     VMState = "creating"
	VMRunning      VMState = "running"
	VMPaused       VMState = "paused"
	VMSnapshotting VMState = "snapshotting"
	VMStopped      VMState = "stopped"
	VMRestoring    VMState = "restoring"
)

// VMInfo describes a running (or recently-stopped) microVM.
type VMInfo struct {
	VMID         string  `json:"vm_id"`
	AgentID      string  `json:"agent_id"`
	CustomerID   string  `json:"customer_id"`
	State        VMState `json:"state"`
	HostID       string  `json:"host_id"`
	CreatedAt    float64 `json:"created_at"`
	MemoryMB     int     `json:"memory_mb"`
	VCPUs        int     `json:"vcpus"`
	PID          int     `json:"pid,omitempty"`
	SnapshotPath string  `json:"snapshot_path,omitempty"`
}

// Snapshot describes a point-in-time snapshot of a microVM.
type Snapshot struct {
	SnapshotID  string         `json:"snapshot_id"`
	AgentID     string         `json:"agent_id"`
	VMID        string         `json:"vm_id"`
	StateDBPath string         `json:"state_db_path"`
	MemoryPath  string         `json:"memory_path"`
	Metadata    map[string]any `json:"metadata"`
	CreatedAt   float64        `json:"created_at"`
	SizeBytes   int64          `json:"size_bytes"`
}

// VMManager is the interface both MockVMManager and FirecrackerVMManager implement.
type VMManager interface {
	CreateVM(agentID, customerID string, memoryMB, vcpus int) (*VMInfo, error)
	GetStateDBPath(vmID string) string
	CreateSnapshot(vmID string) (*Snapshot, error)
	RestoreFromSnapshot(snapshotID string, targetHostID string) (*VMInfo, error)
	DestroyVM(vmID string) error
	ListVMs() ([]map[string]any, error)
	ListSnapshots() ([]map[string]any, error)
	RegisterSnapshot(snap *Snapshot)
	GetSnapshotDir() string
}

// NewVMManager creates a VMManager of the given mode ("mock" or "firecracker").
func NewVMManager(mode string, baseDir, snapshotDir string, config *FirecrackerConfig) (VMManager, error) {
	switch mode {
	case "mock":
		return NewMockVMManager(baseDir, snapshotDir), nil
	case "firecracker":
		return NewFirecrackerVMManager(baseDir, snapshotDir, config)
	default:
		return nil, fmt.Errorf("unknown VM manager mode: %s", mode)
	}
}
