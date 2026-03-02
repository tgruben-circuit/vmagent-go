package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

// HostRecord represents a single host's resource state.
type HostRecord struct {
	HostID        string            `json:"host_id"`
	TotalMemoryMB int               `json:"total_memory_mb"`
	TotalVCPUs    int               `json:"total_vcpus"`
	UsedMemoryMB  int               `json:"used_memory_mb"`
	UsedVCPUs     int               `json:"used_vcpus"`
	RunningVMs    []string          `json:"running_vms"`
	Status        string            `json:"status"` // "active", "draining", "offline"
	LastHeartbeat float64           `json:"last_heartbeat"`
	Labels        map[string]string `json:"labels"`
}

// AvailableMemoryMB returns remaining memory in MB.
func (h *HostRecord) AvailableMemoryMB() int {
	return h.TotalMemoryMB - h.UsedMemoryMB
}

// AvailableVCPUs returns remaining vCPUs.
func (h *HostRecord) AvailableVCPUs() int {
	return h.TotalVCPUs - h.UsedVCPUs
}

// Utilization returns the average of memory and CPU utilization (0.0–1.0).
func (h *HostRecord) Utilization() float64 {
	memUtil := float64(h.UsedMemoryMB) / math.Max(float64(h.TotalMemoryMB), 1)
	cpuUtil := float64(h.UsedVCPUs) / math.Max(float64(h.TotalVCPUs), 1)
	return (memUtil + cpuUtil) / 2
}

// ToJSON serializes the record to JSON.
func (h *HostRecord) ToJSON() ([]byte, error) {
	return json.Marshal(h)
}

// HostRecordFromJSON deserializes a HostRecord from JSON.
func HostRecordFromJSON(data []byte) (*HostRecord, error) {
	var rec HostRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ── HostManager ────────────────────────────────────────────────────────────

// ErrNoHostAvailable is returned when SelectHost cannot find a suitable host.
var ErrNoHostAvailable = errors.New("no host available")

// HostManager tracks host inventory and resource allocation in a KV store.
type HostManager struct {
	kv KVStore
}

// NewHostManager creates a new HostManager backed by the given KVStore.
func NewHostManager(kv KVStore) *HostManager {
	return &HostManager{kv: kv}
}

// RegisterHost registers a host in the inventory.
func (m *HostManager) RegisterHost(hostID string, totalMemoryMB, totalVCPUs int, labels map[string]string) (*HostRecord, error) {
	if labels == nil {
		labels = make(map[string]string)
	}
	rec := &HostRecord{
		HostID:        hostID,
		TotalMemoryMB: totalMemoryMB,
		TotalVCPUs:    totalVCPUs,
		RunningVMs:    []string{},
		Status:        "active",
		LastHeartbeat: float64(time.Now().Unix()),
		Labels:        labels,
	}
	data, err := rec.ToJSON()
	if err != nil {
		return nil, fmt.Errorf("marshal host record: %w", err)
	}
	if _, err := m.kv.Put(hostID, data); err != nil {
		return nil, fmt.Errorf("put host record: %w", err)
	}
	return rec, nil
}

// Get retrieves a host record by ID. Returns (nil, nil) when not found.
func (m *HostManager) Get(hostID string) (*HostRecord, error) {
	data, err := m.kv.Get(hostID)
	if errors.Is(err, ErrKeyNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return HostRecordFromJSON(data)
}

// Allocate increments used resources on a host and appends the VM ID.
func (m *HostManager) Allocate(hostID, vmID string, memoryMB, vcpus int) (*HostRecord, error) {
	rec, err := m.Get(hostID)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, fmt.Errorf("host %s not found", hostID)
	}

	rec.UsedMemoryMB += memoryMB
	rec.UsedVCPUs += vcpus

	// Only append if not already present.
	found := false
	for _, id := range rec.RunningVMs {
		if id == vmID {
			found = true
			break
		}
	}
	if !found {
		rec.RunningVMs = append(rec.RunningVMs, vmID)
	}
	rec.LastHeartbeat = float64(time.Now().Unix())

	data, err := rec.ToJSON()
	if err != nil {
		return nil, err
	}
	if _, err := m.kv.Put(hostID, data); err != nil {
		return nil, err
	}
	return rec, nil
}

// Release decrements used resources on a host and removes the VM ID.
func (m *HostManager) Release(hostID, vmID string, memoryMB, vcpus int) (*HostRecord, error) {
	rec, err := m.Get(hostID)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, fmt.Errorf("host %s not found", hostID)
	}

	rec.UsedMemoryMB -= memoryMB
	if rec.UsedMemoryMB < 0 {
		rec.UsedMemoryMB = 0
	}
	rec.UsedVCPUs -= vcpus
	if rec.UsedVCPUs < 0 {
		rec.UsedVCPUs = 0
	}

	// Remove vmID from RunningVMs.
	filtered := rec.RunningVMs[:0]
	for _, id := range rec.RunningVMs {
		if id != vmID {
			filtered = append(filtered, id)
		}
	}
	rec.RunningVMs = filtered
	rec.LastHeartbeat = float64(time.Now().Unix())

	data, err := rec.ToJSON()
	if err != nil {
		return nil, err
	}
	if _, err := m.kv.Put(hostID, data); err != nil {
		return nil, err
	}
	return rec, nil
}

// SelectHost picks the least-loaded active host with sufficient resources.
// Hosts in excludeHosts are skipped. Returns the host ID or an error.
func (m *HostManager) SelectHost(memoryMB, vcpus int, excludeHosts []string) (string, error) {
	exclude := make(map[string]bool, len(excludeHosts))
	for _, h := range excludeHosts {
		exclude[h] = true
	}

	keys, err := m.kv.Keys()
	if err != nil {
		return "", ErrNoHostAvailable
	}

	bestHost := ""
	bestUtil := math.Inf(1)

	for _, key := range keys {
		if exclude[key] {
			continue
		}
		data, err := m.kv.Get(key)
		if err != nil {
			continue
		}
		rec, err := HostRecordFromJSON(data)
		if err != nil {
			continue
		}
		if rec.Status != "active" {
			continue
		}
		if rec.AvailableMemoryMB() < memoryMB {
			continue
		}
		if rec.AvailableVCPUs() < vcpus {
			continue
		}
		if u := rec.Utilization(); u < bestUtil {
			bestUtil = u
			bestHost = rec.HostID
		}
	}

	if bestHost == "" {
		return "", ErrNoHostAvailable
	}
	return bestHost, nil
}

// DrainHost marks a host as "draining" and returns its current VM IDs.
func (m *HostManager) DrainHost(hostID string) ([]string, error) {
	rec, err := m.Get(hostID)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, fmt.Errorf("host %s not found", hostID)
	}

	rec.Status = "draining"
	data, err := rec.ToJSON()
	if err != nil {
		return nil, err
	}
	if _, err := m.kv.Put(hostID, data); err != nil {
		return nil, err
	}

	vms := make([]string, len(rec.RunningVMs))
	copy(vms, rec.RunningVMs)
	return vms, nil
}

// ListAll returns all host records.
func (m *HostManager) ListAll() ([]*HostRecord, error) {
	keys, err := m.kv.Keys()
	if err != nil {
		return nil, err
	}

	var records []*HostRecord
	for _, key := range keys {
		data, err := m.kv.Get(key)
		if err != nil {
			continue
		}
		rec, err := HostRecordFromJSON(data)
		if err != nil {
			continue
		}
		records = append(records, rec)
	}
	return records, nil
}
