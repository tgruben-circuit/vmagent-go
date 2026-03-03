package scheduler

import (
	"testing"
	"time"
)

func TestRegistryAdapter_ListAgents(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)

	// Register two agents.
	_, err := reg.Register("agent-1", "cust-1", WithMemoryMB(512), WithVCPUs(2))
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.Register("agent-2", "cust-2", WithMemoryMB(256), WithVCPUs(1))
	if err != nil {
		t.Fatal(err)
	}

	// Update agent-1 to have known status.
	_, err = reg.Update("agent-1", map[string]any{
		"status":  string(AgentRunning),
		"host_id": "host-a",
		"vm_id":   "vm-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	adapter := NewRegistryAdapter(reg)
	agents, err := adapter.ListAgents()
	if err != nil {
		t.Fatal(err)
	}

	if len(agents) != 2 {
		t.Fatalf("expected 2 agents, got %d", len(agents))
	}

	// Build a map by agentID for easier assertions.
	byID := make(map[string]int)
	for i, a := range agents {
		byID[a.AgentID] = i
	}

	idx, ok := byID["agent-1"]
	if !ok {
		t.Fatal("agent-1 not found")
	}
	a1 := agents[idx]
	if a1.CustomerID != "cust-1" {
		t.Errorf("CustomerID = %q, want cust-1", a1.CustomerID)
	}
	if a1.Status != "running" {
		t.Errorf("Status = %q, want running", a1.Status)
	}
	if a1.HostID != "host-a" {
		t.Errorf("HostID = %q, want host-a", a1.HostID)
	}
	if a1.VMID != "vm-1" {
		t.Errorf("VMID = %q, want vm-1", a1.VMID)
	}
	if a1.MemoryMB != 512 {
		t.Errorf("MemoryMB = %d, want 512", a1.MemoryMB)
	}
	if a1.VCPUs != 2 {
		t.Errorf("VCPUs = %d, want 2", a1.VCPUs)
	}
	if a1.CreatedAt.IsZero() {
		t.Error("CreatedAt should not be zero")
	}

	idx2, ok := byID["agent-2"]
	if !ok {
		t.Fatal("agent-2 not found")
	}
	a2 := agents[idx2]
	if a2.CustomerID != "cust-2" {
		t.Errorf("CustomerID = %q, want cust-2", a2.CustomerID)
	}
	if a2.MemoryMB != 256 {
		t.Errorf("MemoryMB = %d, want 256", a2.MemoryMB)
	}
}

func TestRegistryAdapter_IdleSinceConversion(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)

	_, err := reg.Register("agent-idle", "cust-idle")
	if err != nil {
		t.Fatal(err)
	}

	idleTS := float64(time.Now().Unix() - 60)
	_, err = reg.Update("agent-idle", map[string]any{
		"idle_since": idleTS,
	})
	if err != nil {
		t.Fatal(err)
	}

	adapter := NewRegistryAdapter(reg)
	agents, err := adapter.ListAgents()
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(agents))
	}
	if agents[0].IdleSince == nil {
		t.Fatal("IdleSince should not be nil")
	}
	expected := time.Unix(int64(idleTS), 0)
	if !agents[0].IdleSince.Equal(expected) {
		t.Errorf("IdleSince = %v, want %v", agents[0].IdleSince, expected)
	}
}

func TestRegistryAdapter_EmptyRegistry(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)
	adapter := NewRegistryAdapter(reg)

	agents, err := adapter.ListAgents()
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 0 {
		t.Errorf("expected 0 agents, got %d", len(agents))
	}
}

func TestHostAdapter_ListHosts(t *testing.T) {
	kv := NewMemoryKVStore()
	hm := NewHostManager(kv)

	_, err := hm.RegisterHost("host-1", 4096, 8, map[string]string{"zone": "us-east"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = hm.RegisterHost("host-2", 8192, 16, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Allocate some resources on host-1.
	_, err = hm.Allocate("host-1", "vm-a", 512, 2)
	if err != nil {
		t.Fatal(err)
	}

	adapter := NewHostAdapter(hm)
	hosts, err := adapter.ListHosts()
	if err != nil {
		t.Fatal(err)
	}

	if len(hosts) != 2 {
		t.Fatalf("expected 2 hosts, got %d", len(hosts))
	}

	// Build map by HostID.
	byID := make(map[string]int)
	for i, h := range hosts {
		byID[h.HostID] = i
	}

	idx, ok := byID["host-1"]
	if !ok {
		t.Fatal("host-1 not found")
	}
	h1 := hosts[idx]
	if h1.TotalMemoryMB != 4096 {
		t.Errorf("TotalMemoryMB = %d, want 4096", h1.TotalMemoryMB)
	}
	if h1.UsedMemoryMB != 512 {
		t.Errorf("UsedMemoryMB = %d, want 512", h1.UsedMemoryMB)
	}
	if h1.TotalVCPUs != 8 {
		t.Errorf("TotalVCPUs = %d, want 8", h1.TotalVCPUs)
	}
	if h1.UsedVCPUs != 2 {
		t.Errorf("UsedVCPUs = %d, want 2", h1.UsedVCPUs)
	}
	if len(h1.RunningVMs) != 1 || h1.RunningVMs[0] != "vm-a" {
		t.Errorf("RunningVMs = %v, want [vm-a]", h1.RunningVMs)
	}
	if h1.Status != "active" {
		t.Errorf("Status = %q, want active", h1.Status)
	}
	if h1.LastHeartbeat.IsZero() {
		t.Error("LastHeartbeat should not be zero")
	}

	idx2, ok := byID["host-2"]
	if !ok {
		t.Fatal("host-2 not found")
	}
	h2 := hosts[idx2]
	if h2.TotalMemoryMB != 8192 {
		t.Errorf("TotalMemoryMB = %d, want 8192", h2.TotalMemoryMB)
	}
}

func TestHostAdapter_EmptyHosts(t *testing.T) {
	kv := NewMemoryKVStore()
	hm := NewHostManager(kv)
	adapter := NewHostAdapter(hm)

	hosts, err := adapter.ListHosts()
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 0 {
		t.Errorf("expected 0 hosts, got %d", len(hosts))
	}
}

func TestUnixToTime(t *testing.T) {
	// Zero returns zero time.
	if !unixToTime(0).IsZero() {
		t.Error("unixToTime(0) should be zero time")
	}

	// Known timestamp.
	ts := float64(1700000000)
	got := unixToTime(ts)
	want := time.Unix(1700000000, 0)
	if !got.Equal(want) {
		t.Errorf("unixToTime(%v) = %v, want %v", ts, got, want)
	}
}
