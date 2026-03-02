package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
)

// ── Option funcs ───────────────────────────────────────────

// ControlOption configures a ControlServer.
type ControlOption func(*ControlServer)

// WithAddr sets the TCP listen address (e.g. ":8080").
func WithAddr(addr string) ControlOption {
	return func(s *ControlServer) { s.addr = addr }
}

// WithUnixSocket configures the server to listen on a Unix socket.
func WithUnixSocket(path string) ControlOption {
	return func(s *ControlServer) { s.socketPath = path }
}

// ── Stub types for memory compaction (not yet implemented) ─

// MemoryCompactor handles memory compaction. Stub for now.
type MemoryCompactor struct{}

// CompactionScheduler decides when to compact. Stub for now.
type CompactionScheduler struct{}

// ShouldCompact returns whether compaction is advisable.
func (cs *CompactionScheduler) ShouldCompact() bool { return false }

// ── ControlServer ──────────────────────────────────────────

// ControlServer wraps an AgentRuntime and exposes it as an HTTP API.
type ControlServer struct {
	runtime    *AgentRuntime
	compactor  *MemoryCompactor
	scheduler  *CompactionScheduler
	server     *http.Server
	mux        *http.ServeMux
	addr       string
	socketPath string
	listener   net.Listener
}

// NewControlServer creates a ControlServer wrapping the given runtime.
func NewControlServer(runtime *AgentRuntime, opts ...ControlOption) *ControlServer {
	s := &ControlServer{
		runtime:   runtime,
		compactor: &MemoryCompactor{},
		scheduler: &CompactionScheduler{},
		mux:       http.NewServeMux(),
		addr:      ":8080",
	}
	for _, opt := range opts {
		opt(s)
	}
	s.setupRoutes()
	return s
}

func (s *ControlServer) setupRoutes() {
	s.mux.HandleFunc("/health", s.handleHealth)
	s.mux.HandleFunc("/status", s.handleStatus)
	s.mux.HandleFunc("/task", s.handleSubmitTask)
	s.mux.HandleFunc("/pause", s.handlePause)
	s.mux.HandleFunc("/resume", s.handleResume)
	s.mux.HandleFunc("/state", s.handleExportState)
	s.mux.HandleFunc("/state/db-info", s.handleDBInfo)
	s.mux.HandleFunc("/compact", s.handleCompact)
	s.mux.HandleFunc("/discoveries", s.handleDiscoveries)
}

// ── Lifecycle ──────────────────────────────────────────────

// Start begins listening. It blocks until the server shuts down.
func (s *ControlServer) Start(ctx context.Context) error {
	s.server = &http.Server{
		Addr:    s.addr,
		Handler: s.mux,
	}

	var ln net.Listener
	var err error

	if s.socketPath != "" {
		ln, err = net.Listen("unix", s.socketPath)
		if err != nil {
			return fmt.Errorf("listen unix %s: %w", s.socketPath, err)
		}
		log.Printf("Control server listening on unix:%s", s.socketPath)
	} else {
		ln, err = net.Listen("tcp", s.addr)
		if err != nil {
			return fmt.Errorf("listen tcp %s: %w", s.addr, err)
		}
		log.Printf("Control server listening on %s", s.addr)
	}

	s.listener = ln

	// Shutdown when context is cancelled.
	go func() {
		<-ctx.Done()
		_ = s.server.Shutdown(context.Background())
	}()

	if err := s.server.Serve(ln); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// Stop gracefully shuts down the control server.
func (s *ControlServer) Stop(ctx context.Context) error {
	if s.server != nil {
		return s.server.Shutdown(ctx)
	}
	return nil
}

// ── Handlers ───────────────────────────────────────────────

func (s *ControlServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	status := s.runtime.Status()
	if status == StatusPaused || status == StatusShuttingDown {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "unavailable",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
	})
}

func (s *ControlServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.runtime.GetStatus())
}

func (s *ControlServer) handleSubmitTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}

	var body struct {
		Type  string         `json:"type"`
		Input map[string]any `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Invalid JSON"})
		return
	}

	if body.Type == "" {
		body.Type = "support_query"
	}
	if body.Input == nil {
		body.Input = map[string]any{}
	}

	// Require message or question
	msg, _ := body.Input["message"].(string)
	question, _ := body.Input["question"].(string)
	if msg == "" && question == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "Missing 'message' or 'question' in input",
		})
		return
	}

	taskID, err := s.runtime.SubmitTask(r.Context(), body.Type, body.Input)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"task_id": taskID,
		"status":  "accepted",
	})
}

func (s *ControlServer) handlePause(w http.ResponseWriter, r *http.Request) {
	s.runtime.RequestPause()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "pausing",
	})
}

func (s *ControlServer) handleResume(w http.ResponseWriter, r *http.Request) {
	if s.runtime.Status() != StatusPaused {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "not paused",
		})
		return
	}
	s.runtime.Resume()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "resumed",
	})
}

func (s *ControlServer) handleExportState(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")

	if format == "json" {
		// Export structured JSON
		result := s.buildStateJSON()
		writeJSON(w, http.StatusOK, result)
		return
	}

	// Default: markdown
	md, err := s.runtime.state.ExportMarkdown()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(md))
}

func (s *ControlServer) buildStateJSON() map[string]any {
	result := map[string]any{}

	// Config
	cfg := map[string]any{}
	for _, key := range []string{"customer_id", "org_id", "model", "capabilities"} {
		val, err := s.runtime.state.GetConfig(key)
		if err == nil && val != nil {
			cfg[key] = val
		}
	}
	result["config"] = cfg

	// Conversation stats
	stats, err := s.runtime.state.ConversationStats()
	if err == nil {
		result["conversation_stats"] = stats
	} else {
		result["conversation_stats"] = map[string]any{}
	}

	// Recent messages
	msgs, err := s.runtime.state.GetRecentMessages(20)
	if err == nil {
		result["recent_messages"] = msgs
	} else {
		result["recent_messages"] = []any{}
	}

	// Pending tasks
	pending, err := s.runtime.state.GetPendingTasks()
	if err == nil {
		result["pending_tasks"] = pending
	} else {
		result["pending_tasks"] = []any{}
	}

	// Top discoveries
	disc, err := s.runtime.state.GetTopDiscoveries(10)
	if err == nil {
		result["top_discoveries"] = disc
	} else {
		result["top_discoveries"] = []any{}
	}

	// Memories
	memories, err := s.runtime.state.GetMemories("", 20)
	if err == nil {
		result["memories"] = memories
	} else {
		result["memories"] = []any{}
	}

	return result
}

func (s *ControlServer) handleDBInfo(w http.ResponseWriter, r *http.Request) {
	sizeBytes, _ := s.runtime.state.DBSizeBytes()

	convStats, err := s.runtime.state.ConversationStats()
	if err != nil {
		convStats = map[string]interface{}{}
	}

	toolStats, err := s.runtime.state.GetToolUsageStats()
	if err != nil {
		toolStats = []map[string]interface{}{}
	}

	shouldCompact := false
	if s.scheduler != nil {
		shouldCompact = s.scheduler.ShouldCompact()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"size_bytes":         sizeBytes,
		"conversation_stats": convStats,
		"tool_usage_stats":   toolStats,
		"should_compact":     shouldCompact,
	})
}

func (s *ControlServer) handleCompact(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MaxAgeSeconds int  `json:"max_age_seconds"`
		DryRun        bool `json:"dry_run"`
	}
	// Best-effort parse; defaults are fine
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.MaxAgeSeconds == 0 {
		body.MaxAgeSeconds = 86400
	}

	// Compactor is a stub for now
	writeJSON(w, http.StatusOK, map[string]any{
		"compaction_stats": map[string]any{
			"max_age_seconds": body.MaxAgeSeconds,
			"messages_removed": 0,
		},
		"dry_run": body.DryRun,
	})
}

func (s *ControlServer) handleDiscoveries(w http.ResponseWriter, r *http.Request) {
	limitStr := r.URL.Query().Get("limit")
	limit := 20
	if limitStr != "" {
		if n, err := strconv.Atoi(limitStr); err == nil && n > 0 {
			limit = n
		}
	}

	topic := r.URL.Query().Get("topic")

	var discoveries []map[string]interface{}
	var err error
	if topic != "" {
		discoveries, err = s.runtime.state.FindDiscoveries(topic)
	} else {
		discoveries, err = s.runtime.state.GetTopDiscoveries(limit)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	// Ensure non-null JSON array
	if discoveries == nil {
		discoveries = []map[string]interface{}{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"discoveries": discoveries,
	})
}

// ── JSON helper ────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, statusCode int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(v)
}
