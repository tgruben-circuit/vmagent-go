package agent

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// helper: create an AgentState in a temp dir.
func newMemTestState(t *testing.T) *AgentState {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := NewAgentState(dbPath)
	if err != nil {
		t.Fatalf("NewAgentState: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// helper: add a message with a specific timestamp.
func addMessageAt(t *testing.T, st *AgentState, role Role, content, sessionID string, ts float64) {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	_, err := st.db.Exec(
		`INSERT INTO conversations (role, content, token_count, created_at, session_id)
		 VALUES (?, ?, 0, ?, ?)`,
		string(role), content, ts, sessionID,
	)
	if err != nil {
		t.Fatalf("insert message: %v", err)
	}
}

// ── TestHeuristicExtract_Discoveries ────────────────────────

func TestHeuristicExtract_Discoveries(t *testing.T) {
	st := newMemTestState(t)
	c := NewMemoryCompactor(st, nil)

	msgs := []map[string]interface{}{
		{"role": "user", "content": "how to reset password for my account"},
		{"role": "assistant", "content": "Go to settings and click reset."},
	}

	result := c.heuristicExtract(msgs, "sess-1")

	disc, ok := result["discoveries"].([]map[string]any)
	if !ok || len(disc) == 0 {
		t.Fatal("expected at least one discovery")
	}

	if disc[0]["topic"] != "password" {
		t.Errorf("topic = %q; want %q", disc[0]["topic"], "password")
	}
	if disc[0]["resolution"] == nil {
		t.Error("expected a resolution from the assistant message")
	}
}

// ── TestHeuristicExtract_Memories ───────────────────────────

func TestHeuristicExtract_Memories(t *testing.T) {
	st := newMemTestState(t)
	c := NewMemoryCompactor(st, nil)

	msgs := []map[string]interface{}{
		{"role": "user", "content": "we have kubernetes running in our cluster"},
		{"role": "assistant", "content": "Great, I can help with k8s."},
	}

	result := c.heuristicExtract(msgs, "sess-1")

	mems, ok := result["memories"].([]map[string]any)
	if !ok || len(mems) == 0 {
		t.Fatal("expected at least one memory")
	}

	if mems[0]["category"] != "context" {
		t.Errorf("category = %q; want %q", mems[0]["category"], "context")
	}
	if mems[0]["confidence"] != 0.7 {
		t.Errorf("confidence = %v; want 0.7", mems[0]["confidence"])
	}
}

// ── TestGuessTopic ─────────────────────────────────────────

func TestGuessTopic(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"I forgot my password", "password"},
		{"reset my credentials", "password"},
		{"billing issue with invoice", "billing"},
		{"payment not going through", "billing"},
		{"api endpoint returns 500", "api"},
		{"webhook not firing", "api"},
		{"help me install the agent", "setup"},
		{"configure my environment", "setup"},
		{"error on startup", "error"},
		{"the app keeps crashing", "error"},
		{"need admin access", "access"},
		{"permission denied for role", "access"},
		{"hello world", "general"},
	}

	for _, tc := range cases {
		got := GuessTopic(tc.input)
		if got != tc.want {
			t.Errorf("GuessTopic(%q) = %q; want %q", tc.input, got, tc.want)
		}
	}
}

// ── TestCompact_ArchivesOldConversations ────────────────────

func TestCompact_ArchivesOldConversations(t *testing.T) {
	st := newMemTestState(t)
	c := NewMemoryCompactor(st, nil)

	// Insert messages from 2 days ago.
	old := float64(time.Now().UnixNano())/1e9 - 2*86400
	addMessageAt(t, st, RoleUser, "old message from user", "sess-old", old)
	addMessageAt(t, st, RoleAssistant, "old reply from assistant", "sess-old", old+1)

	// Insert a recent message.
	now := float64(time.Now().UnixNano()) / 1e9
	addMessageAt(t, st, RoleUser, "recent message", "sess-new", now)

	ctx := context.Background()
	stats, err := c.Compact(ctx, 86400, false) // compact anything older than 1 day
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}

	if stats["sessions_processed"].(int) != 1 {
		t.Errorf("sessions_processed = %v; want 1", stats["sessions_processed"])
	}
	if stats["messages_archived"].(int) != 2 {
		t.Errorf("messages_archived = %v; want 2", stats["messages_archived"])
	}

	// Verify the recent session is still active.
	convStats, err := st.ConversationStats()
	if err != nil {
		t.Fatal(err)
	}
	active, _ := convStats["active"].(int64)
	if active != 1 {
		t.Errorf("active messages = %d; want 1", active)
	}
}

// ── TestCompact_DryRun ─────────────────────────────────────

func TestCompact_DryRun(t *testing.T) {
	st := newMemTestState(t)
	c := NewMemoryCompactor(st, nil)

	old := float64(time.Now().UnixNano())/1e9 - 2*86400
	addMessageAt(t, st, RoleUser, "how to reset password", "sess-dry", old)
	addMessageAt(t, st, RoleAssistant, "Click reset.", "sess-dry", old+1)

	ctx := context.Background()
	stats, err := c.Compact(ctx, 86400, true)
	if err != nil {
		t.Fatalf("Compact dry-run: %v", err)
	}

	if stats["sessions_processed"].(int) != 1 {
		t.Errorf("sessions_processed = %v; want 1", stats["sessions_processed"])
	}
	// Dry run should not archive anything.
	if stats["messages_archived"].(int) != 0 {
		t.Errorf("messages_archived = %v; want 0", stats["messages_archived"])
	}

	// Messages should still be active.
	convStats, _ := st.ConversationStats()
	active, _ := convStats["active"].(int64)
	if active != 2 {
		t.Errorf("active messages after dry run = %d; want 2", active)
	}
}

// ── TestCompact_CreatesMemoriesAndDiscoveries ──────────────

func TestCompact_CreatesMemoriesAndDiscoveries(t *testing.T) {
	st := newMemTestState(t)
	c := NewMemoryCompactor(st, nil)

	old := float64(time.Now().UnixNano())/1e9 - 2*86400
	addMessageAt(t, st, RoleUser, "how to reset password for my account", "sess-kd", old)
	addMessageAt(t, st, RoleAssistant, "Go to settings, click reset.", "sess-kd", old+1)
	addMessageAt(t, st, RoleUser, "we have kubernetes in production", "sess-kd", old+2)
	addMessageAt(t, st, RoleAssistant, "Noted, thanks.", "sess-kd", old+3)

	ctx := context.Background()
	stats, err := c.Compact(ctx, 86400, false)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}

	if stats["discoveries_created"].(int) < 1 {
		t.Errorf("discoveries_created = %v; want >= 1", stats["discoveries_created"])
	}
	if stats["memories_created"].(int) < 1 {
		t.Errorf("memories_created = %v; want >= 1", stats["memories_created"])
	}

	// Verify stored in DB.
	memories, err := st.GetMemories("", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(memories) == 0 {
		t.Error("expected memories in DB")
	}

	disc, err := st.GetTopDiscoveries(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc) == 0 {
		t.Error("expected discoveries in DB")
	}
}

// ── TestCompactionScheduler_ShouldCompact_BySize ───────────

func TestCompactionScheduler_ShouldCompact_BySize(t *testing.T) {
	// We can't easily inflate the DB to >10MB, so we lower the threshold.
	st := newMemTestState(t)
	comp := NewMemoryCompactor(st, nil)
	sched := NewCompactionScheduler(comp, st)
	sched.dbSizeThreshold = 1 // 1 byte — any DB will exceed this

	ok, err := sched.ShouldCompact()
	if err != nil {
		t.Fatalf("ShouldCompact: %v", err)
	}
	if !ok {
		t.Error("expected ShouldCompact=true when DB exceeds size threshold")
	}
}

// ── TestCompactionScheduler_ShouldCompact_ByMessageCount ───

func TestCompactionScheduler_ShouldCompact_ByMessageCount(t *testing.T) {
	st := newMemTestState(t)

	now := float64(time.Now().UnixNano()) / 1e9
	for i := 0; i < 501; i++ {
		addMessageAt(t, st, RoleUser, "msg", "sess-bulk", now+float64(i))
	}

	comp := NewMemoryCompactor(st, nil)
	sched := NewCompactionScheduler(comp, st)

	ok, err := sched.ShouldCompact()
	if err != nil {
		t.Fatalf("ShouldCompact: %v", err)
	}
	if !ok {
		t.Error("expected ShouldCompact=true when message count > 500")
	}
}

// ── TestCompactionScheduler_ShouldCompact_ByTime ───────────

func TestCompactionScheduler_ShouldCompact_ByTime(t *testing.T) {
	st := newMemTestState(t)
	comp := NewMemoryCompactor(st, nil)
	sched := NewCompactionScheduler(comp, st)

	// Set lastCompaction to 25 hours ago.
	old := float64(time.Now().UnixNano())/1e9 - 25*3600
	sched.lastCompaction = &old

	ok, err := sched.ShouldCompact()
	if err != nil {
		t.Fatalf("ShouldCompact: %v", err)
	}
	if !ok {
		t.Error("expected ShouldCompact=true when time threshold exceeded")
	}
}

// ── TestCompactionScheduler_ShouldNotCompact ───────────────

func TestCompactionScheduler_ShouldNotCompact(t *testing.T) {
	st := newMemTestState(t)
	comp := NewMemoryCompactor(st, nil)
	sched := NewCompactionScheduler(comp, st)
	// Ensure the DB size threshold is large enough.
	sched.dbSizeThreshold = 10 * 1024 * 1024

	ok, err := sched.ShouldCompact()
	if err != nil {
		t.Fatalf("ShouldCompact: %v", err)
	}
	if ok {
		t.Error("expected ShouldCompact=false for fresh state with few messages")
	}
}
