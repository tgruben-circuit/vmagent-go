package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ── Test helpers ───────────────────────────────────────────

// testTool is a simple tool for testing.
type testTool struct {
	name        string
	description string
	executeFn   func(ctx context.Context, input map[string]any, toolCtx map[string]any) (map[string]any, error)
}

func (t *testTool) Name() string        { return t.name }
func (t *testTool) Description() string { return t.description }
func (t *testTool) Execute(ctx context.Context, input map[string]any, toolCtx map[string]any) (map[string]any, error) {
	if t.executeFn != nil {
		return t.executeFn(ctx, input, toolCtx)
	}
	return map[string]any{"result": "ok"}, nil
}

// scriptedLLMClient returns pre-configured responses in sequence.
type scriptedLLMClient struct {
	mu        sync.Mutex
	responses []*LLMResponse
	callIdx   int
	calls     [][]map[string]any // record of all Chat calls
}

func (s *scriptedLLMClient) Chat(ctx context.Context, messages []map[string]any, model string) (*LLMResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, messages)
	if s.callIdx >= len(s.responses) {
		return &LLMResponse{
			Content:   "[fallback response]",
			ToolCalls: []LLMToolCall{},
			Usage:     LLMUsage{InputTokens: 10, OutputTokens: 10, TotalTokens: 20},
			CostCents: 0.001,
		}, nil
	}
	resp := s.responses[s.callIdx]
	s.callIdx++
	return resp, nil
}

func newTestRuntime(t *testing.T, llm LLMClient) *AgentRuntime {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	cfg := AgentConfig{
		StateDBPath:        dbPath,
		CustomerID:         "test-customer",
		OrgID:              "test-org",
		IdleTimeoutSeconds: 300,
		MaxTaskRetries:     3,
		Model:              "claude-sonnet-4-20250514",
	}
	rt, err := NewAgentRuntime(cfg, llm)
	if err != nil {
		t.Fatalf("NewAgentRuntime: %v", err)
	}
	t.Cleanup(func() { rt.state.Close() })
	return rt
}

// ── Tests ──────────────────────────────────────────────────

func TestNewAgentRuntime(t *testing.T) {
	rt := newTestRuntime(t, &MockLLMClient{})

	if rt.Status() != StatusBooting {
		t.Errorf("expected status %q, got %q", StatusBooting, rt.Status())
	}
	if rt.State() == nil {
		t.Fatal("expected non-nil state")
	}
}

func TestRuntimeRun_ProcessesTask(t *testing.T) {
	llm := &MockLLMClient{}
	rt := newTestRuntime(t, llm)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Start runtime in background
	done := make(chan error, 1)
	go func() {
		done <- rt.Run(ctx)
	}()

	// Wait for idle
	waitForStatus(t, rt, StatusIdle, 2*time.Second)

	// Submit a task
	taskID, err := rt.SubmitTask(ctx, "question", map[string]any{
		"message":    "Hello, how are you?",
		"session_id": "s1",
	})
	if err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	if taskID <= 0 {
		t.Fatalf("expected positive task ID, got %d", taskID)
	}

	// Wait for task to complete
	waitForTaskDone(t, rt, taskID, 3*time.Second)

	// Verify task output
	task, err := rt.state.GetTask(taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task == nil {
		t.Fatal("task not found")
	}
	statusVal := fmt.Sprintf("%v", task["status"])
	if statusVal != string(TaskDone) {
		t.Errorf("task status = %v; want %v", statusVal, TaskDone)
	}

	cancel()
	<-done
}

func TestRuntimeRun_MultiTurnToolUse(t *testing.T) {
	// First LLM call returns a tool call, second returns final response
	llm := &scriptedLLMClient{
		responses: []*LLMResponse{
			{
				Content: "",
				ToolCalls: []LLMToolCall{
					{ID: "tc1", Name: "echo_tool", Input: map[string]any{"text": "hello"}},
				},
				Usage:     LLMUsage{InputTokens: 50, OutputTokens: 50, TotalTokens: 100},
				CostCents: 0.01,
			},
			{
				Content:   "I echoed your message: hello",
				ToolCalls: []LLMToolCall{},
				Usage:     LLMUsage{InputTokens: 80, OutputTokens: 30, TotalTokens: 110},
				CostCents: 0.02,
			},
		},
	}

	rt := newTestRuntime(t, llm)

	// Register a tool
	echoTool := &testTool{
		name:        "echo_tool",
		description: "Echoes back the input text",
		executeFn: func(ctx context.Context, input map[string]any, toolCtx map[string]any) (map[string]any, error) {
			return map[string]any{"echoed": input["text"]}, nil
		},
	}
	rt.RegisterTool(echoTool)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- rt.Run(ctx)
	}()

	waitForStatus(t, rt, StatusIdle, 2*time.Second)

	taskID, err := rt.SubmitTask(ctx, "question", map[string]any{
		"message":    "Echo hello for me",
		"session_id": "s2",
	})
	if err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}

	waitForTaskDone(t, rt, taskID, 3*time.Second)

	// Verify the LLM was called twice (tool call + final)
	llm.mu.Lock()
	nCalls := len(llm.calls)
	llm.mu.Unlock()
	if nCalls != 2 {
		t.Errorf("expected 2 LLM calls, got %d", nCalls)
	}

	// Verify task completed
	task, err := rt.state.GetTask(taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	statusVal := fmt.Sprintf("%v", task["status"])
	if statusVal != string(TaskDone) {
		t.Errorf("task status = %v; want %v", statusVal, TaskDone)
	}

	// Verify output contains response
	if task["output"] != nil {
		var out map[string]any
		if s, ok := task["output"].(string); ok {
			_ = json.Unmarshal([]byte(s), &out)
		}
		if out != nil {
			if resp, ok := out["response"].(string); ok {
				if resp != "I echoed your message: hello" {
					t.Errorf("unexpected response: %q", resp)
				}
			}
			if turns, ok := out["turns"].(float64); ok {
				if int(turns) != 2 {
					t.Errorf("expected 2 turns, got %v", turns)
				}
			}
		}
	}

	cancel()
	<-done
}

func TestRuntimePauseResume(t *testing.T) {
	rt := newTestRuntime(t, &MockLLMClient{})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- rt.Run(ctx)
	}()

	waitForStatus(t, rt, StatusIdle, 2*time.Second)

	// Request pause
	rt.RequestPause()

	waitForStatus(t, rt, StatusPaused, 2*time.Second)

	// Resume
	rt.Resume()

	waitForStatus(t, rt, StatusIdle, 2*time.Second)

	cancel()
	<-done
}

func TestRuntimeShutdown(t *testing.T) {
	rt := newTestRuntime(t, &MockLLMClient{})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- rt.Run(ctx)
	}()

	waitForStatus(t, rt, StatusIdle, 2*time.Second)

	rt.RequestShutdown()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after shutdown")
	}
}

func TestRuntimeCommitCallback(t *testing.T) {
	rt := newTestRuntime(t, &MockLLMClient{})

	var callbackCount int32
	rt.OnCommit(func() {
		atomic.AddInt32(&callbackCount, 1)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- rt.Run(ctx)
	}()

	waitForStatus(t, rt, StatusIdle, 2*time.Second)

	_, err := rt.SubmitTask(ctx, "question", map[string]any{
		"message":    "Hello",
		"session_id": "s3",
	})
	if err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}

	// Wait for callback to fire
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(&callbackCount) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	if atomic.LoadInt32(&callbackCount) == 0 {
		t.Error("commit callback was never called")
	}

	cancel()
	<-done
}

func TestRuntimeGetStatus(t *testing.T) {
	rt := newTestRuntime(t, &MockLLMClient{})

	status := rt.GetStatus()

	requiredKeys := []string{"status", "customer_id", "current_task", "idle_since"}
	for _, key := range requiredKeys {
		if _, ok := status[key]; !ok {
			t.Errorf("GetStatus missing key %q", key)
		}
	}

	if status["status"] != string(StatusBooting) {
		t.Errorf("status = %v; want %v", status["status"], StatusBooting)
	}
	if status["customer_id"] != "test-customer" {
		t.Errorf("customer_id = %v; want test-customer", status["customer_id"])
	}
}

func TestSubmitTask(t *testing.T) {
	rt := newTestRuntime(t, &MockLLMClient{})

	ctx := context.Background()
	taskID, err := rt.SubmitTask(ctx, "question", map[string]any{
		"message":    "test message",
		"session_id": "s4",
	})
	if err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}
	if taskID <= 0 {
		t.Fatalf("expected positive task ID, got %d", taskID)
	}

	// Verify task in DB
	task, err := rt.state.GetTask(taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task == nil {
		t.Fatal("task not found in DB")
	}
	statusVal := fmt.Sprintf("%v", task["status"])
	if statusVal != string(TaskPending) {
		t.Errorf("task status = %v; want %v", statusVal, TaskPending)
	}
}

func TestDiscoveryExtraction(t *testing.T) {
	// LLM returns a direct response (no tool calls)
	llm := &scriptedLLMClient{
		responses: []*LLMResponse{
			{
				Content:   "To reset your password, go to Settings > Security > Change Password.",
				ToolCalls: []LLMToolCall{},
				Usage:     LLMUsage{InputTokens: 50, OutputTokens: 50, TotalTokens: 100},
				CostCents: 0.01,
			},
		},
	}

	rt := newTestRuntime(t, llm)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- rt.Run(ctx)
	}()

	waitForStatus(t, rt, StatusIdle, 2*time.Second)

	// Submit task with discovery-triggering keywords
	taskID, err := rt.SubmitTask(ctx, "question", map[string]any{
		"message":    "how to reset password",
		"session_id": "s5",
	})
	if err != nil {
		t.Fatalf("SubmitTask: %v", err)
	}

	waitForTaskDone(t, rt, taskID, 3*time.Second)

	// Verify discovery was created
	discoveries, err := rt.state.FindDiscoveries("password")
	if err != nil {
		t.Fatalf("FindDiscoveries: %v", err)
	}
	if len(discoveries) == 0 {
		t.Error("expected at least one discovery about password")
	}

	cancel()
	<-done
}

func TestIdleTimeout(t *testing.T) {
	var eventPublished atomic.Int32
	var lastEventType atomic.Value

	dbPath := filepath.Join(t.TempDir(), "test.db")
	cfg := AgentConfig{
		StateDBPath:        dbPath,
		CustomerID:         "test-customer",
		OrgID:              "test-org",
		IdleTimeoutSeconds: 0.2, // very short
		MaxTaskRetries:     3,
		Model:              "claude-sonnet-4-20250514",
		EventPublisher: func(ctx context.Context, event map[string]any) error {
			if et, ok := event["type"].(string); ok {
				lastEventType.Store(et)
			}
			eventPublished.Add(1)
			return nil
		},
	}

	rt, err := NewAgentRuntime(cfg, &MockLLMClient{})
	if err != nil {
		t.Fatalf("NewAgentRuntime: %v", err)
	}
	t.Cleanup(func() { rt.state.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- rt.Run(ctx)
	}()

	// Wait for idle timeout event
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if v := lastEventType.Load(); v != nil {
			if v.(string) == "idle_timeout" {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}

	if eventPublished.Load() == 0 {
		t.Error("event publisher was never called")
	}
	if v := lastEventType.Load(); v == nil || v.(string) != "idle_timeout" {
		t.Errorf("expected idle_timeout event, got %v", v)
	}

	cancel()
	<-done
}

// ── Helpers for shared context test ────────────────────────

func TestRuntimeSharedContext(t *testing.T) {
	tmpDir := t.TempDir()
	sharedPath := filepath.Join(tmpDir, "shared")
	os.MkdirAll(sharedPath, 0755)
	os.WriteFile(filepath.Join(sharedPath, "index.md"), []byte("# Knowledge Base\nSome shared knowledge."), 0644)

	dbPath := filepath.Join(tmpDir, "test.db")
	cfg := AgentConfig{
		StateDBPath:        dbPath,
		CustomerID:         "test-customer",
		OrgID:              "test-org",
		IdleTimeoutSeconds: 300,
		MaxTaskRetries:     3,
		Model:              "claude-sonnet-4-20250514",
		SharedDataPath:     sharedPath,
	}

	rt, err := NewAgentRuntime(cfg, &MockLLMClient{})
	if err != nil {
		t.Fatalf("NewAgentRuntime: %v", err)
	}
	t.Cleanup(func() { rt.state.Close() })

	// Test loadSharedContext reads from index.md
	ctxContent := rt.loadSharedContext()
	if ctxContent == "" {
		t.Error("expected shared context content, got empty")
	}
	if ctxContent != "# Knowledge Base\nSome shared knowledge." {
		t.Errorf("unexpected shared context: %q", ctxContent)
	}
}

// ── Test utility functions ─────────────────────────────────

func waitForStatus(t *testing.T, rt *AgentRuntime, expected AgentStatus, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if rt.Status() == expected {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for status %q (current: %q)", expected, rt.Status())
}

func waitForTaskDone(t *testing.T, rt *AgentRuntime, taskID int64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		task, err := rt.state.GetTask(taskID)
		if err == nil && task != nil {
			s := fmt.Sprintf("%v", task["status"])
			if s == string(TaskDone) || s == string(TaskFailed) {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for task %d to complete", taskID)
}
