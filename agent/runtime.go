package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ── Status enum ────────────────────────────────────────────

// AgentStatus represents the lifecycle state of the agent.
type AgentStatus string

const (
	StatusBooting      AgentStatus = "booting"
	StatusIdle         AgentStatus = "idle"
	StatusRunning      AgentStatus = "running"
	StatusPausing      AgentStatus = "pausing"
	StatusPaused       AgentStatus = "paused"
	StatusShuttingDown AgentStatus = "shutting_down"
)

// ── Config ─────────────────────────────────────────────────

// AgentConfig holds runtime configuration injected at boot.
type AgentConfig struct {
	StateDBPath        string
	CustomerID         string
	OrgID              string
	IdleTimeoutSeconds float64 // default 300
	MaxTaskRetries     int     // default 3
	CommitNotifyURL    string
	Model              string // default "claude-sonnet-4-20250514"
	SharedDataPath     string
	EventPublisher     func(ctx context.Context, event map[string]any) error
}

// ── Tool interface ─────────────────────────────────────────

// Tool is the interface every agent tool must satisfy.
type Tool interface {
	Name() string
	Description() string
	Execute(ctx context.Context, input map[string]any, toolCtx map[string]any) (map[string]any, error)
}

// ── Internal types ─────────────────────────────────────────

type taskEntry struct {
	ID int64
}

// ── AgentRuntime ───────────────────────────────────────────

// AgentRuntime is the main execution loop for the agent.
type AgentRuntime struct {
	config          AgentConfig
	state           *AgentState
	llmClient       LLMClient
	status          AgentStatus
	tools           map[string]Tool
	taskQueue       chan taskEntry
	commitCallbacks []func()
	currentTaskID   int64
	idleSince       time.Time
	pauseRequested  bool
	shutdownReq     bool
	pauseCh         chan struct{}
	mu              sync.Mutex
}

// NewAgentRuntime creates a new runtime with the given config and LLM client.
func NewAgentRuntime(config AgentConfig, llmClient LLMClient) (*AgentRuntime, error) {
	// Apply defaults
	if config.IdleTimeoutSeconds == 0 {
		config.IdleTimeoutSeconds = 300
	}
	if config.MaxTaskRetries == 0 {
		config.MaxTaskRetries = 3
	}
	if config.Model == "" {
		config.Model = "claude-sonnet-4-20250514"
	}
	if config.StateDBPath == "" {
		config.StateDBPath = "state.db"
	}

	st, err := NewAgentState(config.StateDBPath)
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}

	return &AgentRuntime{
		config:    config,
		state:     st,
		llmClient: llmClient,
		status:    StatusBooting,
		tools:     make(map[string]Tool),
		taskQueue: make(chan taskEntry, 256),
		pauseCh:   make(chan struct{}),
	}, nil
}

// RegisterTool adds a tool to the runtime.
func (r *AgentRuntime) RegisterTool(tool Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools[tool.Name()] = tool
	log.Printf("Registered tool: %s", tool.Name())
}

// OnCommit registers a callback fired at every commit boundary.
func (r *AgentRuntime) OnCommit(callback func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commitCallbacks = append(r.commitCallbacks, callback)
}

// State returns the agent's state.
func (r *AgentRuntime) State() *AgentState {
	return r.state
}

// Status returns the current agent status.
func (r *AgentRuntime) Status() AgentStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// CurrentTaskID returns the currently executing task ID (0 if none).
func (r *AgentRuntime) CurrentTaskID() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.currentTaskID
}

// IsPauseRequested returns whether a pause has been requested.
func (r *AgentRuntime) IsPauseRequested() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pauseRequested
}

// ── Main Loop ──────────────────────────────────────────────

// Run executes the main agent loop. It blocks until shutdown or context
// cancellation.
func (r *AgentRuntime) Run(ctx context.Context) error {
	log.Printf("Agent booting — customer=%s", r.config.CustomerID)

	// Initialize state if fresh
	cid, _ := r.state.GetConfig("customer_id")
	if cid == nil {
		if err := r.state.Initialize(r.config.CustomerID, r.config.OrgID); err != nil {
			return fmt.Errorf("initialize state: %w", err)
		}
		if err := r.state.Commit(); err != nil {
			return fmt.Errorf("commit init: %w", err)
		}
	}

	r.mu.Lock()
	r.status = StatusIdle
	r.idleSince = time.Now()
	r.mu.Unlock()
	log.Printf("Agent ready — entering main loop")

	for {
		// Check context cancellation
		select {
		case <-ctx.Done():
			_ = r.state.Commit()
			return nil
		default:
		}

		// Check shutdown
		r.mu.Lock()
		shutdown := r.shutdownReq
		r.mu.Unlock()
		if shutdown {
			_ = r.state.Commit()
			log.Printf("Agent shut down cleanly")
			return nil
		}

		// Check pause
		r.mu.Lock()
		pause := r.pauseRequested
		r.mu.Unlock()
		if pause {
			r.doPause(ctx)
			continue
		}

		// Try to get a task
		task := r.getNextTask()
		if task == nil {
			// Check idle timeout
			r.mu.Lock()
			idleSince := r.idleSince
			r.mu.Unlock()
			if !idleSince.IsZero() {
				elapsed := time.Since(idleSince).Seconds()
				if elapsed > r.config.IdleTimeoutSeconds {
					r.signalIdleTimeout(ctx)
					// Reset idle timer so we don't spam
					r.mu.Lock()
					r.idleSince = time.Now()
					r.mu.Unlock()
				}
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}

		// Execute the task
		r.mu.Lock()
		r.status = StatusRunning
		r.idleSince = time.Time{}
		taskIDVal, _ := task["id"].(int64)
		if taskIDVal == 0 {
			// handle float64 from JSON scan
			if f, ok := task["id"].(float64); ok {
				taskIDVal = int64(f)
			}
		}
		r.currentTaskID = taskIDVal
		r.mu.Unlock()

		if err := r.executeTask(ctx, task); err != nil {
			log.Printf("Task %d failed: %v", taskIDVal, err)
			_ = r.state.UpdateTask(taskIDVal, TaskFailed, map[string]interface{}{
				"error": err.Error(),
			})
		}

		// ═══ COMMIT BOUNDARY ═══
		_ = r.state.Commit()
		r.mu.Lock()
		r.currentTaskID = 0
		r.mu.Unlock()
		r.signalCommit(ctx)

		// Back to idle
		r.mu.Lock()
		r.status = StatusIdle
		r.idleSince = time.Now()
		r.mu.Unlock()
	}
}

// ── Task Execution ─────────────────────────────────────────

func (r *AgentRuntime) executeTask(ctx context.Context, task map[string]interface{}) error {
	taskID := extractInt64(task, "id")

	// Parse input
	var taskInput map[string]interface{}
	switch v := task["input"].(type) {
	case string:
		_ = json.Unmarshal([]byte(v), &taskInput)
	case map[string]interface{}:
		taskInput = v
	}
	if taskInput == nil {
		taskInput = make(map[string]interface{})
	}

	log.Printf("Executing task %d: %v", taskID, task["type"])
	_ = r.state.UpdateTask(taskID, TaskRunning, nil)

	sessionID, _ := taskInput["session_id"].(string)
	if sessionID == "" {
		sessionID = fmt.Sprintf("task-%d", taskID)
	}

	// Add user message to conversation
	userMessage, _ := taskInput["message"].(string)
	if userMessage == "" {
		userMessage, _ = taskInput["question"].(string)
	}
	if userMessage != "" {
		_, _ = r.state.AddMessage(RoleUser, userMessage, sessionID, 0)
	}

	// Build messages for LLM
	messages := r.buildContext(sessionID)

	// Multi-turn LLM + tool loop
	const maxTurns = 10
	for turn := 0; turn < maxTurns; turn++ {
		start := time.Now()

		resp, err := r.llmClient.Chat(ctx, messages, r.config.Model)
		if err != nil {
			return fmt.Errorf("LLM call: %w", err)
		}

		durationMS := int(time.Since(start).Milliseconds())

		// Record the LLM call
		_, _ = r.state.RecordToolCall(
			taskID, "llm",
			map[string]interface{}{"messages_count": len(messages)},
			map[string]interface{}{"response_preview": truncStr(resp.Content, 200)},
			durationMS, resp.Usage.TotalTokens, resp.CostCents,
		)

		// No tool calls → final response
		if len(resp.ToolCalls) == 0 {
			_, _ = r.state.AddMessage(RoleAssistant, resp.Content, sessionID, 0)
			_ = r.state.UpdateTask(taskID, TaskDone, map[string]interface{}{
				"response": resp.Content,
				"turns":    turn + 1,
			})
			r.extractDiscoveries(taskID, sessionID)
			return nil
		}

		// Execute tool calls
		for _, tc := range resp.ToolCalls {
			toolResult := r.executeTool(ctx, taskID, tc)
			resultJSON, _ := json.Marshal(toolResult)

			// Append assistant tool call + result to messages
			messages = append(messages, map[string]any{
				"role":       "assistant",
				"content":    "",
				"tool_calls": []LLMToolCall{tc},
			})
			messages = append(messages, map[string]any{
				"role":         "tool",
				"content":      string(resultJSON),
				"tool_call_id": tc.ID,
			})
		}
	}

	// Ran out of turns
	_ = r.state.UpdateTask(taskID, TaskDone, map[string]interface{}{
		"response": "Task completed (max turns reached)",
		"turns":    maxTurns,
	})
	return nil
}

// ── Context Building ───────────────────────────────────────

func (r *AgentRuntime) buildContext(sessionID string) []map[string]any {
	var messages []map[string]any
	var systemParts []string

	// System prompt
	systemParts = append(systemParts, r.buildSystemPrompt())

	// Shared knowledge
	if shared := r.loadSharedContext(); shared != "" {
		systemParts = append(systemParts, fmt.Sprintf("\n## Shared Knowledge Base\n%s", shared))
	}

	// Memories
	memories, _ := r.state.GetMemories("", 10)
	if len(memories) > 0 {
		var lines []string
		for _, m := range memories {
			lines = append(lines, fmt.Sprintf("- [%v] %v", m["category"], m["content"]))
		}
		systemParts = append(systemParts, fmt.Sprintf("\n## Your Memory\n%s", strings.Join(lines, "\n")))
	}

	// Discoveries
	discoveries, _ := r.state.GetTopDiscoveries(5)
	if len(discoveries) > 0 {
		var lines []string
		for _, d := range discoveries {
			line := fmt.Sprintf("- [%v] %v", d["topic"], d["content"])
			if d["resolution"] != nil {
				line += fmt.Sprintf(" → %v", d["resolution"])
			}
			lines = append(lines, line)
		}
		systemParts = append(systemParts, fmt.Sprintf("\n## Known Issues & Resolutions\n%s", strings.Join(lines, "\n")))
	}

	messages = append(messages, map[string]any{
		"role":    "system",
		"content": strings.Join(systemParts, "\n"),
	})

	// Conversation history
	history, _ := r.state.GetConversation(sessionID, 30)
	for _, msg := range history {
		messages = append(messages, map[string]any{
			"role":    msg["role"],
			"content": msg["content"],
		})
	}

	return messages
}

func (r *AgentRuntime) buildSystemPrompt() string {
	customerID := "unknown"
	if cid, _ := r.state.GetConfig("customer_id"); cid != nil {
		customerID = fmt.Sprintf("%v", cid)
	}
	capabilities := []string{}
	if caps, _ := r.state.GetConfig("capabilities"); caps != nil {
		if arr, ok := caps.([]interface{}); ok {
			for _, c := range arr {
				capabilities = append(capabilities, fmt.Sprintf("%v", c))
			}
		}
	}

	// Include tool descriptions
	r.mu.Lock()
	var toolDescs []string
	for _, t := range r.tools {
		toolDescs = append(toolDescs, fmt.Sprintf("%s: %s", t.Name(), t.Description()))
	}
	r.mu.Unlock()

	prompt := fmt.Sprintf(
		"You are a support assistant for customer %s. "+
			"Your capabilities: %s. "+
			"Be concise and helpful. Record important discoveries about "+
			"recurring issues and their resolutions.",
		customerID, strings.Join(capabilities, ", "),
	)

	if len(toolDescs) > 0 {
		prompt += fmt.Sprintf("\n\nAvailable tools:\n%s", strings.Join(toolDescs, "\n"))
	}

	return prompt
}

func (r *AgentRuntime) loadSharedContext() string {
	path := r.config.SharedDataPath
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return ""
	}

	indexPath := filepath.Join(path, "index.md")
	if data, err := os.ReadFile(indexPath); err == nil {
		content := string(data)
		if len(content) > 2000 {
			content = content[:2000]
		}
		return content
	}

	// List available knowledge files
	entries, err := os.ReadDir(path)
	if err != nil {
		return ""
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".md") || strings.HasSuffix(name, ".txt") {
			files = append(files, name)
		}
	}
	if len(files) > 0 {
		return "Available knowledge files: " + strings.Join(files, ", ")
	}
	return ""
}

// ── Tool Execution ─────────────────────────────────────────

func (r *AgentRuntime) executeTool(ctx context.Context, taskID int64, tc LLMToolCall) map[string]any {
	r.mu.Lock()
	tool, ok := r.tools[tc.Name]
	r.mu.Unlock()

	if !ok {
		return map[string]any{"error": fmt.Sprintf("Unknown tool: %s", tc.Name)}
	}

	start := time.Now()
	result, err := tool.Execute(ctx, tc.Input, map[string]any{
		"task_id": taskID,
		"state":   r.state,
	})
	durationMS := int(time.Since(start).Milliseconds())

	if err != nil {
		result = map[string]any{"error": err.Error()}
	}

	_, _ = r.state.RecordToolCall(
		taskID, tc.Name,
		tc.Input, result,
		durationMS, 0, 0,
	)

	return result
}

// ── Discovery Extraction ───────────────────────────────────

func (r *AgentRuntime) extractDiscoveries(taskID int64, sessionID string) {
	conversation, err := r.state.GetConversation(sessionID, 10)
	if err != nil || len(conversation) == 0 {
		return
	}

	keywords := []string{"how do i", "how to", "error", "not working", "broken", "can't", "doesn't work"}

	for i, msg := range conversation {
		role, _ := msg["role"].(string)
		content, _ := msg["content"].(string)
		if role != string(RoleUser) {
			continue
		}

		contentLower := strings.ToLower(content)
		matched := false
		for _, kw := range keywords {
			if strings.Contains(contentLower, kw) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}

		// Find the assistant's response
		if i+1 < len(conversation) {
			nextRole, _ := conversation[i+1]["role"].(string)
			if nextRole == string(RoleAssistant) {
				resolution, _ := conversation[i+1]["content"].(string)
				resolution = truncStr(resolution, 200)
				topic := extractTopic(content)
				contentTrunc := truncStr(content, 200)
				tid := taskID
				_, _ = r.state.AddDiscovery(contentTrunc, topic, &tid, &resolution)
			}
		}
	}
}

func extractTopic(text string) string {
	textLower := strings.ToLower(text)
	keywords := []string{"password", "login", "billing", "account", "api", "error",
		"setup", "install", "config", "permission", "access"}
	for _, kw := range keywords {
		if strings.Contains(textLower, kw) {
			return kw
		}
	}
	return "general"
}

// ── Task Queue ──────────────────────────────────────────────

// SubmitTask creates a new task and enqueues it.
func (r *AgentRuntime) SubmitTask(ctx context.Context, taskType string, input map[string]any) (int64, error) {
	taskID, err := r.state.CreateTask(taskType, input)
	if err != nil {
		return 0, fmt.Errorf("create task: %w", err)
	}
	if err := r.state.Commit(); err != nil {
		return 0, fmt.Errorf("commit task: %w", err)
	}

	// Non-blocking send to task queue
	select {
	case r.taskQueue <- taskEntry{ID: taskID}:
	default:
		// Queue full; the main loop will pick it up from DB
	}

	return taskID, nil
}

func (r *AgentRuntime) getNextTask() map[string]interface{} {
	// Try channel first
	select {
	case entry := <-r.taskQueue:
		task, err := r.state.GetTask(entry.ID)
		if err == nil && task != nil {
			return task
		}
	default:
	}

	// Fall back to DB
	pending, err := r.state.GetPendingTasks()
	if err != nil || len(pending) == 0 {
		return nil
	}
	return pending[0]
}

// ── Pause / Resume / Shutdown ──────────────────────────────

// RequestPause requests the runtime to pause at the next commit boundary.
func (r *AgentRuntime) RequestPause() {
	r.mu.Lock()
	defer r.mu.Unlock()
	log.Printf("Pause requested — will pause at next commit boundary")
	r.pauseRequested = true
}

// RequestShutdown requests a graceful shutdown.
func (r *AgentRuntime) RequestShutdown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	log.Printf("Shutdown requested")
	r.shutdownReq = true
}

// Resume unpauses the runtime.
func (r *AgentRuntime) Resume() {
	r.mu.Lock()
	defer r.mu.Unlock()
	log.Printf("Resume requested")
	r.pauseRequested = false
	// Signal the pause channel by closing and recreating it
	select {
	case <-r.pauseCh:
		// Already closed
	default:
		close(r.pauseCh)
	}
}

func (r *AgentRuntime) doPause(ctx context.Context) {
	log.Printf("Entering paused state")
	_ = r.state.Commit()

	r.mu.Lock()
	r.status = StatusPaused
	// Create a fresh channel for this pause cycle
	r.pauseCh = make(chan struct{})
	pch := r.pauseCh
	r.mu.Unlock()

	// Signal commit
	r.signalCommit(ctx)

	// Block until resume or context cancel
	select {
	case <-pch:
		// Resumed
	case <-ctx.Done():
		return
	}

	r.mu.Lock()
	if !r.shutdownReq {
		r.status = StatusIdle
		r.idleSince = time.Now()
	}
	r.mu.Unlock()
	log.Printf("Resumed from pause")
}

// ── Signals ────────────────────────────────────────────────

func (r *AgentRuntime) signalCommit(ctx context.Context) {
	r.mu.Lock()
	cbs := make([]func(), len(r.commitCallbacks))
	copy(cbs, r.commitCallbacks)
	r.mu.Unlock()

	for _, cb := range cbs {
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("Commit callback panicked: %v", rec)
				}
			}()
			cb()
		}()
	}

	// Publish commit event
	if r.config.EventPublisher != nil {
		event := map[string]any{
			"type":      "commit",
			"agent_id":  fmt.Sprintf("agent-%s", r.config.CustomerID),
			"timestamp": float64(time.Now().UnixNano()) / 1e9,
		}
		if err := r.config.EventPublisher(ctx, event); err != nil {
			log.Printf("Event publisher (commit) failed: %v", err)
		}
	}
}

func (r *AgentRuntime) signalIdleTimeout(ctx context.Context) {
	log.Printf("Idle for %vs — requesting suspend", r.config.IdleTimeoutSeconds)

	event := map[string]any{
		"type":         "idle_timeout",
		"agent_id":     fmt.Sprintf("agent-%s", r.config.CustomerID),
		"idle_seconds": r.config.IdleTimeoutSeconds,
		"timestamp":    float64(time.Now().UnixNano()) / 1e9,
	}

	if r.config.EventPublisher != nil {
		if err := r.config.EventPublisher(ctx, event); err != nil {
			log.Printf("Event publisher (idle_timeout) failed: %v", err)
		}
	}
}

// ── Status ──────────────────────────────────────────────────

// GetStatus returns a snapshot of the runtime status.
func (r *AgentRuntime) GetStatus() map[string]any {
	r.mu.Lock()
	status := r.status
	currentTask := r.currentTaskID
	var idleSince interface{}
	if !r.idleSince.IsZero() {
		idleSince = float64(r.idleSince.UnixNano()) / 1e9
	}
	r.mu.Unlock()

	result := map[string]any{
		"status":       string(status),
		"customer_id":  r.config.CustomerID,
		"current_task": currentTask,
		"idle_since":   idleSince,
	}

	// Add state info (non-critical, best effort)
	result["state_dirty"] = r.state.IsDirty()
	if size, err := r.state.DBSizeBytes(); err == nil {
		result["state_size_bytes"] = size
	}
	if stats, err := r.state.ConversationStats(); err == nil {
		result["conversation_stats"] = stats
	}
	if taskStats, err := r.state.TaskStats(); err == nil {
		result["task_stats"] = taskStats
	}

	return result
}

// ── Helpers ─────────────────────────────────────────────────

func truncStr(s string, max int) string {
	if len(s) > max {
		return s[:max]
	}
	return s
}

func extractInt64(m map[string]interface{}, key string) int64 {
	v, ok := m[key]
	if !ok {
		return 0
	}
	switch val := v.(type) {
	case int64:
		return val
	case float64:
		return int64(val)
	case int:
		return int64(val)
	}
	return 0
}
