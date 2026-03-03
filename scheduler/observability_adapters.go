package scheduler

import (
	"time"

	"github.com/tgruben/vmagent-go/observability"
)

// RegistryAdapter adapts AgentRegistry to the observability.RegistryQuerier interface.
type RegistryAdapter struct {
	registry *AgentRegistry
}

// NewRegistryAdapter creates a RegistryAdapter wrapping the given AgentRegistry.
func NewRegistryAdapter(r *AgentRegistry) *RegistryAdapter {
	return &RegistryAdapter{registry: r}
}

// ListAgents implements observability.RegistryQuerier.
func (a *RegistryAdapter) ListAgents() ([]observability.AgentInfo, error) {
	records, err := a.registry.ListAll()
	if err != nil {
		return nil, err
	}
	agents := make([]observability.AgentInfo, len(records))
	for i, r := range records {
		agents[i] = observability.AgentInfo{
			AgentID:    r.AgentID,
			CustomerID: r.CustomerID,
			Status:     string(r.Status),
			HostID:     r.HostID,
			VMID:       r.VMID,
			ControlURL: r.ControlURL,
			MemoryMB:   r.MemoryMB,
			VCPUs:      r.VCPUs,
			LastSeen:   unixToTime(r.LastSeen),
			CreatedAt:  unixToTime(r.CreatedAt),
		}
		if r.IdleSince != nil {
			t := unixToTime(*r.IdleSince)
			agents[i].IdleSince = &t
		}
	}
	return agents, nil
}

// HostAdapter adapts HostManager to the observability.HostQuerier interface.
type HostAdapter struct {
	hosts *HostManager
}

// NewHostAdapter creates a HostAdapter wrapping the given HostManager.
func NewHostAdapter(h *HostManager) *HostAdapter {
	return &HostAdapter{hosts: h}
}

// ListHosts implements observability.HostQuerier.
func (a *HostAdapter) ListHosts() ([]observability.HostInfo, error) {
	records, err := a.hosts.ListAll()
	if err != nil {
		return nil, err
	}
	hosts := make([]observability.HostInfo, len(records))
	for i, r := range records {
		hosts[i] = observability.HostInfo{
			HostID:        r.HostID,
			Status:        r.Status,
			TotalMemoryMB: r.TotalMemoryMB,
			UsedMemoryMB:  r.UsedMemoryMB,
			TotalVCPUs:    r.TotalVCPUs,
			UsedVCPUs:     r.UsedVCPUs,
			RunningVMs:    r.RunningVMs,
			LastHeartbeat: unixToTime(r.LastHeartbeat),
		}
	}
	return hosts, nil
}

// unixToTime converts a float64 Unix timestamp to time.Time.
func unixToTime(ts float64) time.Time {
	if ts == 0 {
		return time.Time{}
	}
	sec := int64(ts)
	nsec := int64((ts - float64(sec)) * 1e9)
	return time.Unix(sec, nsec)
}
