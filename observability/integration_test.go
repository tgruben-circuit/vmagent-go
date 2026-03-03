package observability

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// --- Integration-test mocks ---

type integrationRegistryQuerier struct {
	agents []AgentInfo
}

func (m *integrationRegistryQuerier) ListAgents() ([]AgentInfo, error) {
	return m.agents, nil
}

type integrationHostQuerier struct {
	hosts []HostInfo
}

func (m *integrationHostQuerier) ListHosts() ([]HostInfo, error) {
	return m.hosts, nil
}

// buildIntegrationStack assembles the full observability stack used by every
// sub-test: MetricsCollector, EventLog, mock queriers, APIServer, and an
// httptest.Server.
func buildIntegrationStack(t *testing.T) (
	*MetricsCollector, *EventLog, *httptest.Server,
) {
	t.Helper()

	mc := NewMetricsCollector()
	events := NewEventLog(100)

	now := time.Now()
	idle := now.Add(-3 * time.Minute)

	registry := &integrationRegistryQuerier{
		agents: []AgentInfo{
			{
				AgentID:    "int-agent-1",
				CustomerID: "cust-x",
				Status:     "running",
				HostID:     "int-host-1",
				VMID:       "vm-100",
				ControlURL: "http://10.0.0.10:8080",
				MemoryMB:   512,
				VCPUs:      2,
				LastSeen:   now,
				CreatedAt:  now.Add(-1 * time.Hour),
			},
			{
				AgentID:    "int-agent-2",
				CustomerID: "cust-y",
				Status:     "idle",
				HostID:     "int-host-1",
				VMID:       "vm-101",
				ControlURL: "http://10.0.0.10:8081",
				MemoryMB:   256,
				VCPUs:      1,
				LastSeen:   now,
				IdleSince:  &idle,
				CreatedAt:  now.Add(-2 * time.Hour),
			},
			{
				AgentID:    "int-agent-3",
				CustomerID: "cust-z",
				Status:     "suspended",
				HostID:     "int-host-2",
				VMID:       "vm-102",
				ControlURL: "",
				MemoryMB:   1024,
				VCPUs:      4,
				LastSeen:   now.Add(-10 * time.Minute),
				CreatedAt:  now.Add(-3 * time.Hour),
			},
		},
	}

	hosts := &integrationHostQuerier{
		hosts: []HostInfo{
			{
				HostID:        "int-host-1",
				Status:        "active",
				TotalMemoryMB: 16384,
				UsedMemoryMB:  768,
				TotalVCPUs:    32,
				UsedVCPUs:     3,
				RunningVMs:    []string{"vm-100", "vm-101"},
				LastHeartbeat: now,
			},
			{
				HostID:        "int-host-2",
				Status:        "active",
				TotalMemoryMB: 32768,
				UsedMemoryMB:  8192,
				TotalVCPUs:    64,
				UsedVCPUs:     16,
				RunningVMs:    []string{"vm-102"},
				LastHeartbeat: now.Add(-5 * time.Second),
			},
		},
	}

	apiServer := NewAPIServer(mc, events, registry, hosts)
	ts := httptest.NewServer(apiServer.Handler())
	t.Cleanup(ts.Close)

	return mc, events, ts
}

func TestIntegrationOverview(t *testing.T) {
	mc, _, ts := buildIntegrationStack(t)

	// Record some metrics before hitting the endpoint.
	for i := 0; i < 3; i++ {
		mc.IncCounter("tasks_submitted", nil)
	}

	resp, err := http.Get(ts.URL + "/api/v1/overview")
	if err != nil {
		t.Fatalf("GET /api/v1/overview: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// hosts_total
	if v, ok := body["hosts_total"]; !ok {
		t.Error("missing hosts_total")
	} else if int(v.(float64)) != 2 {
		t.Errorf("expected hosts_total=2, got %v", v)
	}

	// hosts_active
	if v, ok := body["hosts_active"]; !ok {
		t.Error("missing hosts_active")
	} else if int(v.(float64)) != 2 {
		t.Errorf("expected hosts_active=2, got %v", v)
	}

	// agents_total
	if v, ok := body["agents_total"]; !ok {
		t.Error("missing agents_total")
	} else if int(v.(float64)) != 3 {
		t.Errorf("expected agents_total=3, got %v", v)
	}

	// agents_by_status
	abs, ok := body["agents_by_status"].(map[string]any)
	if !ok {
		t.Fatal("missing or malformed agents_by_status")
	}
	expected := map[string]int{"running": 1, "idle": 1, "suspended": 1}
	for status, want := range expected {
		got, ok := abs[status]
		if !ok {
			t.Errorf("agents_by_status missing %q", status)
		} else if int(got.(float64)) != want {
			t.Errorf("agents_by_status[%s]: expected %d, got %v", status, want, got)
		}
	}

	// Resource totals (nested under "resources").
	resources, ok := body["resources"].(map[string]any)
	if !ok {
		t.Fatal("missing or malformed resources")
	}
	resourceChecks := map[string]int{
		"total_memory_mb": 16384 + 32768,
		"used_memory_mb":  768 + 8192,
		"total_vcpus":     32 + 64,
		"used_vcpus":      3 + 16,
	}
	for key, want := range resourceChecks {
		v, ok := resources[key]
		if !ok {
			t.Errorf("missing resources.%s", key)
			continue
		}
		if int(v.(float64)) != want {
			t.Errorf("resources.%s: expected %d, got %v", key, want, v)
		}
	}

	// task_rate_per_min should be present and > 0 (we incremented 3 times).
	if tr, ok := body["task_rate_per_min"]; !ok {
		t.Error("missing task_rate_per_min")
	} else if tr.(float64) <= 0 {
		t.Errorf("expected task_rate_per_min > 0, got %v", tr)
	}
}

func TestIntegrationHosts(t *testing.T) {
	_, _, ts := buildIntegrationStack(t)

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

	// Verify fields present on each host.
	for i, h := range hosts {
		if h.HostID == "" {
			t.Errorf("host[%d]: empty HostID", i)
		}
		if h.TotalMemoryMB == 0 {
			t.Errorf("host[%d]: TotalMemoryMB is 0", i)
		}
		if h.TotalVCPUs == 0 {
			t.Errorf("host[%d]: TotalVCPUs is 0", i)
		}
	}

	// Verify different utilization levels.
	if hosts[0].UsedMemoryMB == hosts[1].UsedMemoryMB {
		t.Error("expected hosts with different utilization levels")
	}
}

func TestIntegrationAgents(t *testing.T) {
	_, _, ts := buildIntegrationStack(t)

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

	if len(agents) != 3 {
		t.Fatalf("expected 3 agents, got %d", len(agents))
	}

	statuses := map[string]bool{}
	for _, a := range agents {
		statuses[a.Status] = true
		if a.AgentID == "" {
			t.Error("agent with empty AgentID")
		}
		if a.CustomerID == "" {
			t.Error("agent with empty CustomerID")
		}
	}
	for _, s := range []string{"running", "idle", "suspended"} {
		if !statuses[s] {
			t.Errorf("expected agent with status %q", s)
		}
	}
}

func TestIntegrationTasksRecent(t *testing.T) {
	_, events, ts := buildIntegrationStack(t)

	// Add task events.
	events.Add(Event{
		Type:    "task",
		AgentID: "int-agent-1",
		HostID:  "int-host-1",
		Details: map[string]any{"action": "submit", "task_type": "research"},
	})
	events.Add(Event{
		Type:    "task",
		AgentID: "int-agent-2",
		HostID:  "int-host-1",
		Details: map[string]any{"action": "complete", "duration_ms": 1200},
	})
	events.Add(Event{
		Type:    "task",
		AgentID: "int-agent-1",
		HostID:  "int-host-1",
		Details: map[string]any{"action": "fail", "error": "timeout"},
	})

	resp, err := http.Get(ts.URL + "/api/v1/tasks/recent")
	if err != nil {
		t.Fatalf("GET /api/v1/tasks/recent: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var taskEvents []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&taskEvents); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(taskEvents) != 3 {
		t.Fatalf("expected 3 task events, got %d", len(taskEvents))
	}

	for _, e := range taskEvents {
		if e["type"] != "task" {
			t.Errorf("expected type=task, got %v", e["type"])
		}
		if _, ok := e["id"]; !ok {
			t.Error("missing id field")
		}
		if _, ok := e["timestamp"]; !ok {
			t.Error("missing timestamp field")
		}
		if _, ok := e["agent_id"]; !ok {
			t.Error("missing agent_id field")
		}
		if _, ok := e["host_id"]; !ok {
			t.Error("missing host_id field")
		}
		if _, ok := e["details"]; !ok {
			t.Error("missing details field")
		}
	}

	// Most recent should be first (the "fail" event).
	details := taskEvents[0]["details"].(map[string]any)
	if details["action"] != "fail" {
		t.Errorf("expected most recent task event action=fail, got %v", details["action"])
	}
}

func TestIntegrationMigrationsRecent(t *testing.T) {
	_, events, ts := buildIntegrationStack(t)

	// Add a migration event.
	events.Add(Event{
		Type:    "migration",
		AgentID: "int-agent-3",
		HostID:  "int-host-2",
		Details: map[string]any{
			"reason":      "drain",
			"source_host": "int-host-2",
			"target_host": "int-host-1",
		},
	})

	resp, err := http.Get(ts.URL + "/api/v1/migrations/recent")
	if err != nil {
		t.Fatalf("GET /api/v1/migrations/recent: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var migrationEvents []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&migrationEvents); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(migrationEvents) != 1 {
		t.Fatalf("expected 1 migration event, got %d", len(migrationEvents))
	}

	e := migrationEvents[0]
	if e["type"] != "migration" {
		t.Errorf("expected type=migration, got %v", e["type"])
	}
	if e["agent_id"] != "int-agent-3" {
		t.Errorf("expected agent_id=int-agent-3, got %v", e["agent_id"])
	}
	details := e["details"].(map[string]any)
	if details["reason"] != "drain" {
		t.Errorf("expected reason=drain, got %v", details["reason"])
	}
}

func TestIntegrationTimeseries(t *testing.T) {
	mc, _, ts := buildIntegrationStack(t)

	// Increment a counter several times so time-series data exists.
	for i := 0; i < 10; i++ {
		mc.IncCounter("test_counter", nil)
	}

	resp, err := http.Get(ts.URL + "/api/v1/metrics/timeseries?metric=test_counter&window=1m&bucket=10s")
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

	for i, s := range samples {
		if _, ok := s["timestamp"]; !ok {
			t.Errorf("sample[%d]: missing timestamp", i)
		}
		if _, ok := s["value"]; !ok {
			t.Errorf("sample[%d]: missing value", i)
		}
	}
}

func TestIntegrationMetricsChangeValues(t *testing.T) {
	mc, events, ts := buildIntegrationStack(t)

	// --- First pass: record initial metrics ---
	mc.IncCounter("tasks_submitted", nil)
	mc.SetGauge("active_vms", 2, nil)
	mc.RecordHistogram("task_duration_ms", 150, nil)

	events.Add(Event{
		Type:    "task",
		AgentID: "int-agent-1",
		HostID:  "int-host-1",
		Details: map[string]any{"action": "submit"},
	})

	// Hit tasks/recent, capture initial count.
	resp2, err := http.Get(ts.URL + "/api/v1/tasks/recent")
	if err != nil {
		t.Fatalf("first GET /api/v1/tasks/recent: %v", err)
	}
	var tasks1 []map[string]any
	json.NewDecoder(resp2.Body).Decode(&tasks1)
	resp2.Body.Close()
	initialTaskCount := len(tasks1)

	// --- Second pass: record more metrics ---
	for i := 0; i < 5; i++ {
		mc.IncCounter("tasks_submitted", nil)
	}
	mc.SetGauge("active_vms", 5, nil)
	mc.RecordHistogram("task_duration_ms", 300, nil)

	events.Add(Event{
		Type:    "task",
		AgentID: "int-agent-2",
		HostID:  "int-host-1",
		Details: map[string]any{"action": "complete"},
	})
	events.Add(Event{
		Type:    "task",
		AgentID: "int-agent-3",
		HostID:  "int-host-2",
		Details: map[string]any{"action": "submit"},
	})

	// Hit overview — task_rate should be > 0 (we recorded 6 total increments).
	resp3, err := http.Get(ts.URL + "/api/v1/overview")
	if err != nil {
		t.Fatalf("GET /api/v1/overview: %v", err)
	}
	var body2 map[string]any
	json.NewDecoder(resp3.Body).Decode(&body2)
	resp3.Body.Close()

	if rate, ok := body2["task_rate_per_min"]; !ok {
		t.Error("missing task_rate_per_min in overview")
	} else if rate.(float64) <= 0 {
		t.Errorf("expected task_rate_per_min > 0, got %v", rate)
	}

	// Hit tasks/recent — should have more events.
	resp4, err := http.Get(ts.URL + "/api/v1/tasks/recent")
	if err != nil {
		t.Fatalf("second GET /api/v1/tasks/recent: %v", err)
	}
	var tasks2 []map[string]any
	json.NewDecoder(resp4.Body).Decode(&tasks2)
	resp4.Body.Close()

	if len(tasks2) <= initialTaskCount {
		t.Errorf("expected more task events: initial=%d, new=%d", initialTaskCount, len(tasks2))
	}

	// Verify time-series for tasks_submitted has data.
	resp5, err := http.Get(ts.URL + "/api/v1/metrics/timeseries?metric=tasks_submitted&window=1m")
	if err != nil {
		t.Fatalf("GET /api/v1/metrics/timeseries: %v", err)
	}
	var tsSamples []map[string]any
	json.NewDecoder(resp5.Body).Decode(&tsSamples)
	resp5.Body.Close()

	if len(tsSamples) == 0 {
		t.Error("expected time-series samples for tasks_submitted")
	}

	// Check that the collector snapshot reflects updated values.
	snapshot := mc.Snapshot()
	if v, ok := snapshot["tasks_submitted"]; !ok {
		t.Error("snapshot missing tasks_submitted")
	} else if v.(float64) != 6 { // 1 + 5
		t.Errorf("expected tasks_submitted=6, got %v", v)
	}

	if v, ok := snapshot["active_vms"]; !ok {
		t.Error("snapshot missing active_vms")
	} else if v.(float64) != 5 {
		t.Errorf("expected active_vms=5, got %v", v)
	}

	histSnap, ok := snapshot["task_duration_ms"].(map[string]any)
	if !ok {
		t.Fatal("snapshot missing task_duration_ms histogram")
	}
	if histSnap["count"].(uint64) != 2 {
		t.Errorf("expected histogram count=2, got %v", histSnap["count"])
	}
}
