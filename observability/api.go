package observability

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

// RegistryQuerier abstracts agent-registry queries so the observability
// package does not import the scheduler.
type RegistryQuerier interface {
	ListAgents() ([]AgentInfo, error)
}

// HostQuerier abstracts host-inventory queries.
type HostQuerier interface {
	ListHosts() ([]HostInfo, error)
}

// AgentInfo is a read-only DTO that mirrors agent data for the API layer.
type AgentInfo struct {
	AgentID    string     `json:"agent_id"`
	CustomerID string     `json:"customer_id"`
	Status     string     `json:"status"`
	HostID     string     `json:"host_id"`
	VMID       string     `json:"vm_id"`
	ControlURL string     `json:"control_url"`
	MemoryMB   int        `json:"memory_mb"`
	VCPUs      int        `json:"vcpus"`
	LastSeen   time.Time  `json:"last_seen"`
	IdleSince  *time.Time `json:"idle_since,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// HostInfo is a read-only DTO that mirrors host data for the API layer.
type HostInfo struct {
	HostID        string    `json:"host_id"`
	Status        string    `json:"status"`
	TotalMemoryMB int       `json:"total_memory_mb"`
	UsedMemoryMB  int       `json:"used_memory_mb"`
	TotalVCPUs    int       `json:"total_vcpus"`
	UsedVCPUs     int       `json:"used_vcpus"`
	RunningVMs    []string  `json:"running_vms"`
	LastHeartbeat time.Time `json:"last_heartbeat"`
}

// APIServer serves the JSON REST API consumed by the dashboard.
type APIServer struct {
	metrics  *MetricsCollector
	events   *EventLog
	registry RegistryQuerier
	hosts    HostQuerier
}

// NewAPIServer creates an APIServer wired to the given dependencies.
func NewAPIServer(mc *MetricsCollector, events *EventLog, registry RegistryQuerier, hosts HostQuerier) *APIServer {
	return &APIServer{
		metrics:  mc,
		events:   events,
		registry: registry,
		hosts:    hosts,
	}
}

// Handler returns an http.Handler with all /api/v1/ routes registered.
func (a *APIServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/overview", a.handleOverview)
	mux.HandleFunc("/api/v1/hosts", a.handleHosts)
	mux.HandleFunc("/api/v1/agents", a.handleAgents)
	mux.HandleFunc("/api/v1/tasks/recent", a.handleTasksRecent)
	mux.HandleFunc("/api/v1/migrations/recent", a.handleMigrationsRecent)
	mux.HandleFunc("/api/v1/metrics/timeseries", a.handleTimeseries)
	return corsMiddleware(mux)
}

// HandlerWithDashboard returns an http.Handler that serves both the API routes
// and the embedded dashboard (SPA with fallback to index.html).
func (a *APIServer) HandlerWithDashboard() http.Handler {
	mux := http.NewServeMux()

	// API routes
	mux.HandleFunc("/api/v1/overview", a.handleOverview)
	mux.HandleFunc("/api/v1/hosts", a.handleHosts)
	mux.HandleFunc("/api/v1/agents", a.handleAgents)
	mux.HandleFunc("/api/v1/tasks/recent", a.handleTasksRecent)
	mux.HandleFunc("/api/v1/migrations/recent", a.handleMigrationsRecent)
	mux.HandleFunc("/api/v1/metrics/timeseries", a.handleTimeseries)

	// Dashboard static files (SPA fallback)
	mux.Handle("/", spaHandler())

	return corsMiddleware(mux)
}

func spaHandler() http.Handler {
	// Strip "dashboard_dist" prefix from embedded paths
	sub, err := fs.Sub(DashboardFS, "dashboard_dist")
	if err != nil {
		// If dashboard not embedded, serve a placeholder
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(200)
			w.Write([]byte("Dashboard not built. Run: make build"))
		})
	}
	fileServer := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Try to serve the file directly
		path := r.URL.Path
		if path == "/" {
			path = "/index.html"
		}
		// Check if file exists
		f, err := sub.Open(strings.TrimPrefix(path, "/"))
		if err != nil {
			// SPA fallback: serve index.html for any unknown path
			r.URL.Path = "/"
			fileServer.ServeHTTP(w, r)
			return
		}
		f.Close()
		fileServer.ServeHTTP(w, r)
	})
}

// corsMiddleware wraps a handler to add CORS headers on every response and
// short-circuit OPTIONS preflight requests.
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- handlers ---

func (a *APIServer) handleOverview(w http.ResponseWriter, r *http.Request) {
	agents, err := a.registry.ListAgents()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	hosts, err := a.hosts.ListHosts()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Agents by status.
	agentsByStatus := make(map[string]int)
	for _, ag := range agents {
		agentsByStatus[ag.Status]++
	}

	// Resource totals.
	var totalMem, usedMem, totalVCPUs, usedVCPUs int
	for _, h := range hosts {
		totalMem += h.TotalMemoryMB
		usedMem += h.UsedMemoryMB
		totalVCPUs += h.TotalVCPUs
		usedVCPUs += h.UsedVCPUs
	}

	// Task rate: sum of tasks_submitted samples in the last 60 s.
	samples := a.metrics.QueryTimeSeries("tasks_submitted", 60*time.Second, time.Second)
	var taskRate float64
	for _, s := range samples {
		taskRate += s.Value
	}

	// Count active hosts.
	activeHosts := 0
	for _, h := range hosts {
		if h.Status == "active" {
			activeHosts++
		}
	}

	writeJSON(w, map[string]any{
		"hosts_total":      len(hosts),
		"hosts_active":     activeHosts,
		"agents_total":     len(agents),
		"agents_by_status": agentsByStatus,
		"resources": map[string]any{
			"total_memory_mb": totalMem,
			"used_memory_mb":  usedMem,
			"total_vcpus":     totalVCPUs,
			"used_vcpus":      usedVCPUs,
		},
		"task_rate_per_min": taskRate,
	})
}

func (a *APIServer) handleHosts(w http.ResponseWriter, r *http.Request) {
	hosts, err := a.hosts.ListHosts()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, hosts)
}

func (a *APIServer) handleAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := a.registry.ListAgents()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, agents)
}

func (a *APIServer) handleTasksRecent(w http.ResponseWriter, r *http.Request) {
	events := a.events.RecentByType("task", 50)
	writeJSON(w, marshalEvents(events))
}

func (a *APIServer) handleMigrationsRecent(w http.ResponseWriter, r *http.Request) {
	events := a.events.RecentByType("migration", 50)
	writeJSON(w, marshalEvents(events))
}

func (a *APIServer) handleTimeseries(w http.ResponseWriter, r *http.Request) {
	metric := r.URL.Query().Get("metric")
	if metric == "" {
		http.Error(w, "missing metric parameter", http.StatusBadRequest)
		return
	}
	windowStr := r.URL.Query().Get("window")
	if windowStr == "" {
		windowStr = "5m"
	}
	window, err := time.ParseDuration(windowStr)
	if err != nil {
		http.Error(w, "invalid window: "+err.Error(), http.StatusBadRequest)
		return
	}

	// Use a bucket size of window/60 (≈ 60 data points) with a minimum of 1s.
	bucketSize := window / 60
	if bucketSize < time.Second {
		bucketSize = time.Second
	}

	samples := a.metrics.QueryTimeSeries(metric, window, bucketSize)
	out := make([]map[string]any, len(samples))
	for i, s := range samples {
		out[i] = map[string]any{
			"timestamp": s.Timestamp,
			"value":     s.Value,
		}
	}
	writeJSON(w, out)
}

// --- helpers ---

// marshalEvents converts internal Event structs to JSON-friendly maps.
func marshalEvents(events []Event) []map[string]any {
	out := make([]map[string]any, len(events))
	for i, e := range events {
		out[i] = map[string]any{
			"id":        e.ID,
			"type":      e.Type,
			"timestamp": e.Timestamp,
			"agent_id":  e.AgentID,
			"host_id":   e.HostID,
			"details":   e.Details,
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
