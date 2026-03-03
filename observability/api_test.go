package observability

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// --- mock implementations ---

type mockRegistryQuerier struct {
	agents []AgentInfo
	err    error
}

func (m *mockRegistryQuerier) ListAgents() ([]AgentInfo, error) {
	return m.agents, m.err
}

type mockHostQuerier struct {
	hosts []HostInfo
	err   error
}

func (m *mockHostQuerier) ListHosts() ([]HostInfo, error) {
	return m.hosts, m.err
}

func fixtureAgents() []AgentInfo {
	now := time.Now()
	idle := now.Add(-5 * time.Minute)
	return []AgentInfo{
		{
			AgentID:    "agent-1",
			CustomerID: "cust-a",
			Status:     "running",
			HostID:     "host-1",
			VMID:       "vm-1",
			ControlURL: "http://10.0.0.1:8080",
			MemoryMB:   512,
			VCPUs:      2,
			LastSeen:   now,
			IdleSince:  nil,
			CreatedAt:  now.Add(-1 * time.Hour),
		},
		{
			AgentID:    "agent-2",
			CustomerID: "cust-b",
			Status:     "idle",
			HostID:     "host-2",
			VMID:       "vm-2",
			ControlURL: "http://10.0.0.2:8080",
			MemoryMB:   1024,
			VCPUs:      4,
			LastSeen:   now,
			IdleSince:  &idle,
			CreatedAt:  now.Add(-2 * time.Hour),
		},
	}
}

func fixtureHosts() []HostInfo {
	now := time.Now()
	return []HostInfo{
		{
			HostID:        "host-1",
			Status:        "active",
			TotalMemoryMB: 8192,
			UsedMemoryMB:  512,
			TotalVCPUs:    16,
			UsedVCPUs:     2,
			RunningVMs:    []string{"vm-1"},
			LastHeartbeat: now,
		},
		{
			HostID:        "host-2",
			Status:        "active",
			TotalMemoryMB: 16384,
			UsedMemoryMB:  1024,
			TotalVCPUs:    32,
			UsedVCPUs:     4,
			RunningVMs:    []string{"vm-2"},
			LastHeartbeat: now,
		},
	}
}

func newTestAPIServer() *APIServer {
	mc := NewMetricsCollector()
	events := NewEventLog(100)

	// Seed some events.
	events.Add(Event{Type: "task", AgentID: "agent-1", HostID: "host-1", Details: map[string]any{"action": "submit"}})
	events.Add(Event{Type: "task", AgentID: "agent-2", HostID: "host-2", Details: map[string]any{"action": "complete"}})
	events.Add(Event{Type: "migration", AgentID: "agent-1", HostID: "host-1", Details: map[string]any{"reason": "rebalance"}})

	// Seed some time-series data for tasks_submitted.
	for i := 0; i < 5; i++ {
		mc.IncCounter("tasks_submitted", nil)
	}

	registry := &mockRegistryQuerier{agents: fixtureAgents()}
	hosts := &mockHostQuerier{hosts: fixtureHosts()}

	return NewAPIServer(mc, events, registry, hosts)
}

func TestAPIOverview(t *testing.T) {
	api := newTestAPIServer()
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/overview")
	if err != nil {
		t.Fatalf("GET /api/v1/overview: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected application/json, got %s", ct)
	}

	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Check host and agent counts.
	if v, ok := body["hosts_total"]; !ok {
		t.Fatal("missing hosts_total")
	} else if int(v.(float64)) != 2 {
		t.Fatalf("expected hosts_total=2, got %v", v)
	}

	if v, ok := body["hosts_active"]; !ok {
		t.Fatal("missing hosts_active")
	} else if int(v.(float64)) != 2 {
		t.Fatalf("expected hosts_active=2, got %v", v)
	}

	if v, ok := body["agents_total"]; !ok {
		t.Fatal("missing agents_total")
	} else if int(v.(float64)) != 2 {
		t.Fatalf("expected agents_total=2, got %v", v)
	}

	// Verify resource totals are present under "resources".
	resources, ok := body["resources"].(map[string]any)
	if !ok {
		t.Fatal("missing or malformed resources")
	}
	for _, key := range []string{"total_memory_mb", "used_memory_mb", "total_vcpus", "used_vcpus"} {
		if _, ok := resources[key]; !ok {
			t.Errorf("missing resources.%s", key)
		}
	}

	// Check resource totals sum correctly.
	if int(resources["total_memory_mb"].(float64)) != 8192+16384 {
		t.Errorf("total_memory_mb: expected %d, got %v", 8192+16384, resources["total_memory_mb"])
	}
	if int(resources["used_memory_mb"].(float64)) != 512+1024 {
		t.Errorf("used_memory_mb: expected %d, got %v", 512+1024, resources["used_memory_mb"])
	}
	if int(resources["total_vcpus"].(float64)) != 16+32 {
		t.Errorf("total_vcpus: expected %d, got %v", 16+32, resources["total_vcpus"])
	}
	if int(resources["used_vcpus"].(float64)) != 2+4 {
		t.Errorf("used_vcpus: expected %d, got %v", 2+4, resources["used_vcpus"])
	}

	// Agents by status.
	if agentsByStatus, ok := body["agents_by_status"]; ok {
		abs := agentsByStatus.(map[string]any)
		if int(abs["running"].(float64)) != 1 {
			t.Errorf("expected 1 running agent, got %v", abs["running"])
		}
		if int(abs["idle"].(float64)) != 1 {
			t.Errorf("expected 1 idle agent, got %v", abs["idle"])
		}
	} else {
		t.Error("missing agents_by_status")
	}

	// Task rate should be present.
	if _, ok := body["task_rate_per_min"]; !ok {
		t.Error("missing task_rate_per_min")
	}
}

func TestAPIHosts(t *testing.T) {
	api := newTestAPIServer()
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/hosts")
	if err != nil {
		t.Fatalf("GET /api/v1/hosts: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var hosts []HostInfo
	if err := json.NewDecoder(resp.Body).Decode(&hosts); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(hosts) != 2 {
		t.Fatalf("expected 2 hosts, got %d", len(hosts))
	}
	if hosts[0].HostID != "host-1" {
		t.Errorf("expected host-1, got %s", hosts[0].HostID)
	}
}

func TestAPIAgents(t *testing.T) {
	api := newTestAPIServer()
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/agents")
	if err != nil {
		t.Fatalf("GET /api/v1/agents: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var agents []AgentInfo
	if err := json.NewDecoder(resp.Body).Decode(&agents); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(agents) != 2 {
		t.Fatalf("expected 2 agents, got %d", len(agents))
	}
	if agents[0].AgentID != "agent-1" {
		t.Errorf("expected agent-1, got %s", agents[0].AgentID)
	}
	if agents[1].Status != "idle" {
		t.Errorf("expected idle, got %s", agents[1].Status)
	}
}

func TestAPITasksRecent(t *testing.T) {
	api := newTestAPIServer()
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/tasks/recent")
	if err != nil {
		t.Fatalf("GET /api/v1/tasks/recent: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var events []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&events); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(events) != 2 {
		t.Fatalf("expected 2 task events, got %d", len(events))
	}
	// Most recent first.
	for _, e := range events {
		if e["type"] != "task" {
			t.Errorf("expected type=task, got %v", e["type"])
		}
	}
}

func TestAPIMigrationsRecent(t *testing.T) {
	api := newTestAPIServer()
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/migrations/recent")
	if err != nil {
		t.Fatalf("GET /api/v1/migrations/recent: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var events []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&events); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(events) != 1 {
		t.Fatalf("expected 1 migration event, got %d", len(events))
	}
	if events[0]["type"] != "migration" {
		t.Errorf("expected type=migration, got %v", events[0]["type"])
	}
}

func TestAPITimeseries(t *testing.T) {
	api := newTestAPIServer()
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/metrics/timeseries?metric=tasks_submitted&window=5m")
	if err != nil {
		t.Fatalf("GET /api/v1/metrics/timeseries: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var samples []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&samples); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(samples) == 0 {
		t.Fatal("expected at least one time-series sample")
	}
	for _, s := range samples {
		if _, ok := s["timestamp"]; !ok {
			t.Error("sample missing timestamp")
		}
		if _, ok := s["value"]; !ok {
			t.Error("sample missing value")
		}
	}
}

func TestAPICORS(t *testing.T) {
	api := newTestAPIServer()
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	// Test CORS headers on normal GET.
	resp, err := http.Get(ts.URL + "/api/v1/overview")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	resp.Body.Close()

	if v := resp.Header.Get("Access-Control-Allow-Origin"); v != "*" {
		t.Errorf("expected ACAO=*, got %q", v)
	}
	if v := resp.Header.Get("Access-Control-Allow-Methods"); v != "GET, OPTIONS" {
		t.Errorf("expected ACAM='GET, OPTIONS', got %q", v)
	}
	if v := resp.Header.Get("Access-Control-Allow-Headers"); v != "Content-Type" {
		t.Errorf("expected ACAH='Content-Type', got %q", v)
	}

	// Test OPTIONS preflight.
	req, _ := http.NewRequest(http.MethodOptions, ts.URL+"/api/v1/hosts", nil)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS: %v", err)
	}
	resp2.Body.Close()

	if resp2.StatusCode != http.StatusNoContent && resp2.StatusCode != http.StatusOK {
		t.Errorf("expected 200 or 204 for OPTIONS, got %d", resp2.StatusCode)
	}
	if v := resp2.Header.Get("Access-Control-Allow-Origin"); v != "*" {
		t.Errorf("OPTIONS: expected ACAO=*, got %q", v)
	}
}
