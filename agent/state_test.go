package agent

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestState(t *testing.T) *AgentState {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := NewAgentState(dbPath)
	if err != nil {
		t.Fatalf("NewAgentState: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestNewAgentState(t *testing.T) {
	s := newTestState(t)

	// Verify all 6 tables exist.
	tables := []string{"conversations", "memory", "tasks", "tool_calls", "discoveries", "config"}
	for _, tbl := range tables {
		var name string
		err := s.db.QueryRow(
			"SELECT name FROM sqlite_master WHERE type='table' AND name=?", tbl,
		).Scan(&name)
		if err != nil {
			t.Errorf("table %q not found: %v", tbl, err)
		}
	}
}

func TestInitialize(t *testing.T) {
	s := newTestState(t)
	err := s.Initialize("cust_1", "org_1")
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	cid, err := s.GetConfig("customer_id")
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if cid != "cust_1" {
		t.Errorf("customer_id = %v; want cust_1", cid)
	}

	oid, err := s.GetConfig("org_id")
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if oid != "org_1" {
		t.Errorf("org_id = %v; want org_1", oid)
	}

	model, err := s.GetConfig("model")
	if err != nil {
		t.Fatalf("GetConfig model: %v", err)
	}
	if model != "claude-sonnet-4-20250514" {
		t.Errorf("model = %v; want claude-sonnet-4-20250514", model)
	}
}

func TestAddAndGetMessage(t *testing.T) {
	s := newTestState(t)
	id, err := s.AddMessage(RoleUser, "hello", "sess1", 5)
	if err != nil {
		t.Fatalf("AddMessage: %v", err)
	}
	if id < 1 {
		t.Fatalf("expected positive id, got %d", id)
	}

	conv, err := s.GetConversation("sess1", 50)
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if len(conv) != 1 {
		t.Fatalf("len(conv) = %d; want 1", len(conv))
	}
	if conv[0]["role"] != "user" {
		t.Errorf("role = %v; want user", conv[0]["role"])
	}
	if conv[0]["content"] != "hello" {
		t.Errorf("content = %v; want hello", conv[0]["content"])
	}
}

func TestGetConversation(t *testing.T) {
	s := newTestState(t)
	// Add messages to two sessions.
	for i := 0; i < 5; i++ {
		_, _ = s.AddMessage(RoleUser, "a", "s1", 1)
	}
	_, _ = s.AddMessage(RoleAssistant, "b", "s2", 1)

	// session s1 should have 5.
	conv, _ := s.GetConversation("s1", 50)
	if len(conv) != 5 {
		t.Errorf("s1 len = %d; want 5", len(conv))
	}

	// session s2 should have 1.
	conv2, _ := s.GetConversation("s2", 50)
	if len(conv2) != 1 {
		t.Errorf("s2 len = %d; want 1", len(conv2))
	}

	// Limit should work.
	conv3, _ := s.GetConversation("s1", 2)
	if len(conv3) != 2 {
		t.Errorf("limit 2 len = %d; want 2", len(conv3))
	}
}

func TestGetRecentMessages(t *testing.T) {
	s := newTestState(t)
	_, _ = s.AddMessage(RoleUser, "first", "s1", 1)
	time.Sleep(10 * time.Millisecond)
	_, _ = s.AddMessage(RoleAssistant, "second", "s1", 1)

	msgs, err := s.GetRecentMessages(20)
	if err != nil {
		t.Fatalf("GetRecentMessages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("len = %d; want 2", len(msgs))
	}
	// Should be ASC order (oldest first).
	if msgs[0]["content"] != "first" {
		t.Errorf("first message content = %v; want first", msgs[0]["content"])
	}
	if msgs[1]["content"] != "second" {
		t.Errorf("second message content = %v; want second", msgs[1]["content"])
	}
}

func TestArchiveConversations(t *testing.T) {
	s := newTestState(t)
	_, _ = s.AddMessage(RoleUser, "old", "s1", 1)
	time.Sleep(20 * time.Millisecond)
	cutoff := float64(time.Now().UnixNano()) / 1e9
	time.Sleep(20 * time.Millisecond)
	_, _ = s.AddMessage(RoleUser, "new", "s1", 1)

	count, err := s.ArchiveConversations(cutoff)
	if err != nil {
		t.Fatalf("ArchiveConversations: %v", err)
	}
	if count != 1 {
		t.Errorf("archived %d; want 1", count)
	}

	// Only the non-archived message should remain in GetConversation.
	conv, _ := s.GetConversation("s1", 50)
	if len(conv) != 1 {
		t.Errorf("remaining = %d; want 1", len(conv))
	}
	if conv[0]["content"] != "new" {
		t.Errorf("remaining content = %v; want new", conv[0]["content"])
	}
}

func TestConversationStats(t *testing.T) {
	s := newTestState(t)
	_, _ = s.AddMessage(RoleUser, "a", "s1", 10)
	_, _ = s.AddMessage(RoleUser, "b", "s2", 20)
	time.Sleep(20 * time.Millisecond)
	cutoff := float64(time.Now().UnixNano()) / 1e9
	time.Sleep(20 * time.Millisecond)
	_, _ = s.AddMessage(RoleUser, "c", "s1", 5)

	// Archive messages before cutoff.
	_, _ = s.ArchiveConversations(cutoff)

	stats, err := s.ConversationStats()
	if err != nil {
		t.Fatalf("ConversationStats: %v", err)
	}
	if stats["total"] != int64(3) {
		t.Errorf("total = %v; want 3", stats["total"])
	}
	if stats["active"] != int64(1) {
		t.Errorf("active = %v; want 1", stats["active"])
	}
	if stats["total_tokens"] != int64(35) {
		t.Errorf("total_tokens = %v; want 35", stats["total_tokens"])
	}
	if stats["sessions"] != int64(2) {
		t.Errorf("sessions = %v; want 2", stats["sessions"])
	}
}

func TestCreateAndUpdateTask(t *testing.T) {
	s := newTestState(t)
	input := map[string]interface{}{"question": "password reset"}
	taskID, err := s.CreateTask("support_query", input)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Fetch and verify.
	task, err := s.GetTask(taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task["status"] != string(TaskPending) {
		t.Errorf("status = %v; want pending", task["status"])
	}

	// Verify input is stored as JSON.
	var parsedInput map[string]interface{}
	if err := json.Unmarshal([]byte(task["input"].(string)), &parsedInput); err != nil {
		t.Fatalf("unmarshal input: %v", err)
	}
	if parsedInput["question"] != "password reset" {
		t.Errorf("input question = %v; want password reset", parsedInput["question"])
	}

	// Update to done with output.
	output := map[string]interface{}{"answer": "click forgot password"}
	err = s.UpdateTask(taskID, TaskDone, output)
	if err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}

	task2, _ := s.GetTask(taskID)
	if task2["status"] != string(TaskDone) {
		t.Errorf("status after update = %v; want done", task2["status"])
	}
	if task2["completed_at"] == nil {
		t.Error("completed_at should not be nil after done")
	}
}

func TestGetPendingTasks(t *testing.T) {
	s := newTestState(t)
	id1, _ := s.CreateTask("a", map[string]interface{}{"x": 1})
	_, _ = s.CreateTask("b", map[string]interface{}{"y": 2})
	_ = s.UpdateTask(id1, TaskDone, nil)

	pending, err := s.GetPendingTasks()
	if err != nil {
		t.Fatalf("GetPendingTasks: %v", err)
	}
	if len(pending) != 1 {
		t.Errorf("pending = %d; want 1", len(pending))
	}
}

func TestRecordToolCall(t *testing.T) {
	s := newTestState(t)
	taskID, _ := s.CreateTask("t", map[string]interface{}{})

	tcID, err := s.RecordToolCall(taskID, "search", map[string]interface{}{"q": "test"},
		map[string]interface{}{"results": 5}, 120, 100, 0.5)
	if err != nil {
		t.Fatalf("RecordToolCall: %v", err)
	}
	if tcID < 1 {
		t.Errorf("expected positive tool_call id, got %d", tcID)
	}

	stats, err := s.GetToolUsageStats()
	if err != nil {
		t.Fatalf("GetToolUsageStats: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("stats len = %d; want 1", len(stats))
	}
	if stats[0]["tool_name"] != "search" {
		t.Errorf("tool_name = %v; want search", stats[0]["tool_name"])
	}
}

func TestAddDiscovery(t *testing.T) {
	s := newTestState(t)
	id1, err := s.AddDiscovery("users often forget passwords", "auth", nil, nil)
	if err != nil {
		t.Fatalf("AddDiscovery: %v", err)
	}

	// Same topic+content should bump frequency, return same id.
	id2, err := s.AddDiscovery("users often forget passwords", "auth", nil, nil)
	if err != nil {
		t.Fatalf("AddDiscovery dup: %v", err)
	}
	if id2 != id1 {
		t.Errorf("dup id = %d; want %d", id2, id1)
	}

	discs, _ := s.GetTopDiscoveries(10)
	if len(discs) != 1 {
		t.Fatalf("discoveries count = %d; want 1", len(discs))
	}
	freq, ok := discs[0]["frequency"].(int64)
	if !ok {
		t.Fatalf("frequency type = %T; want int64", discs[0]["frequency"])
	}
	if freq != 2 {
		t.Errorf("frequency = %d; want 2", freq)
	}
}

func TestFindDiscoveries(t *testing.T) {
	s := newTestState(t)
	_, _ = s.AddDiscovery("passwords are weak", "auth_issues", nil, nil)
	_, _ = s.AddDiscovery("billing errors", "billing", nil, nil)

	results, err := s.FindDiscoveries("auth")
	if err != nil {
		t.Fatalf("FindDiscoveries: %v", err)
	}
	if len(results) != 1 {
		t.Errorf("found %d; want 1", len(results))
	}
}

func TestAddAndGetMemory(t *testing.T) {
	s := newTestState(t)
	id, err := s.AddMemory("preferences", "likes dark mode", "conversation", 0.9)
	if err != nil {
		t.Fatalf("AddMemory: %v", err)
	}
	if id < 1 {
		t.Fatalf("expected positive id, got %d", id)
	}

	// Get by category.
	mems, err := s.GetMemories("preferences", 20)
	if err != nil {
		t.Fatalf("GetMemories: %v", err)
	}
	if len(mems) != 1 {
		t.Fatalf("len = %d; want 1", len(mems))
	}
	if mems[0]["content"] != "likes dark mode" {
		t.Errorf("content = %v; want likes dark mode", mems[0]["content"])
	}

	// Get all (empty category).
	all, _ := s.GetMemories("", 20)
	if len(all) != 1 {
		t.Errorf("all len = %d; want 1", len(all))
	}
}

func TestTouchMemory(t *testing.T) {
	s := newTestState(t)
	id, _ := s.AddMemory("cat", "cont", "conversation", 1.0)

	// last_accessed should be nil initially.
	mems, _ := s.GetMemories("cat", 20)
	if mems[0]["last_accessed"] != nil {
		t.Errorf("last_accessed should be nil initially, got %v", mems[0]["last_accessed"])
	}

	err := s.TouchMemory(id)
	if err != nil {
		t.Fatalf("TouchMemory: %v", err)
	}

	mems2, _ := s.GetMemories("cat", 20)
	if mems2[0]["last_accessed"] == nil {
		t.Error("last_accessed should not be nil after touch")
	}
}

func TestCommit(t *testing.T) {
	s := newTestState(t)

	// Not dirty initially.
	if s.IsDirty() {
		t.Error("should not be dirty initially")
	}

	// Commit on clean state is no-op.
	err := s.Commit()
	if err != nil {
		t.Fatalf("Commit clean: %v", err)
	}

	// Add message makes it dirty.
	_, _ = s.AddMessage(RoleUser, "hi", "s1", 1)
	if !s.IsDirty() {
		t.Error("should be dirty after AddMessage")
	}

	// Commit clears dirty flag.
	err = s.Commit()
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if s.IsDirty() {
		t.Error("should not be dirty after Commit")
	}
}

func TestExportMarkdown(t *testing.T) {
	s := newTestState(t)
	_ = s.Initialize("cust_1", "org_1")
	_, _ = s.AddMessage(RoleUser, "hello", "s1", 5)
	_, _ = s.AddDiscovery("finding", "topic1", nil, nil)
	_, _ = s.AddMemory("cat", "memory content", "conversation", 1.0)
	taskID, _ := s.CreateTask("pending_type", map[string]interface{}{"key": "val"})
	// Don't complete this task so it shows as pending.
	_ = taskID

	md, err := s.ExportMarkdown()
	if err != nil {
		t.Fatalf("ExportMarkdown: %v", err)
	}

	if !strings.Contains(md, "Agent State") {
		t.Error("missing 'Agent State' header")
	}
	if !strings.Contains(md, "cust_1") {
		t.Error("missing customer_id")
	}
	if !strings.Contains(md, "finding") {
		t.Error("missing discovery content")
	}
	if !strings.Contains(md, "memory content") {
		t.Error("missing memory content")
	}
	if !strings.Contains(md, "pending_type") {
		t.Error("missing pending task")
	}
}

func TestDBSizeBytes(t *testing.T) {
	s := newTestState(t)
	size, err := s.DBSizeBytes()
	if err != nil {
		t.Fatalf("DBSizeBytes: %v", err)
	}
	if size <= 0 {
		t.Errorf("size = %d; want > 0", size)
	}
}

func TestSetAndGetConfig(t *testing.T) {
	s := newTestState(t)

	// Set string value.
	err := s.SetConfig("key1", "value1")
	if err != nil {
		t.Fatalf("SetConfig: %v", err)
	}

	v, err := s.GetConfig("key1")
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if v != "value1" {
		t.Errorf("value = %v; want value1", v)
	}

	// Set list value.
	err = s.SetConfig("caps", []string{"a", "b"})
	if err != nil {
		t.Fatalf("SetConfig list: %v", err)
	}

	v2, err := s.GetConfig("caps")
	if err != nil {
		t.Fatalf("GetConfig list: %v", err)
	}
	// Should come back as []interface{} from JSON.
	arr, ok := v2.([]interface{})
	if !ok {
		t.Fatalf("caps type = %T; want []interface{}", v2)
	}
	if len(arr) != 2 {
		t.Errorf("caps len = %d; want 2", len(arr))
	}

	// Get missing key returns nil.
	v3, err := s.GetConfig("missing")
	if err != nil {
		t.Fatalf("GetConfig missing: %v", err)
	}
	if v3 != nil {
		t.Errorf("missing key = %v; want nil", v3)
	}

	// Overwrite existing key.
	_ = s.SetConfig("key1", "value2")
	v4, _ := s.GetConfig("key1")
	if v4 != "value2" {
		t.Errorf("overwritten value = %v; want value2", v4)
	}
}
