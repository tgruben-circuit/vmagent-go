package agent

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// ── Enums ──────────────────────────────────────────────────

// TaskStatus represents the status of a task.
type TaskStatus string

const (
	TaskPending TaskStatus = "pending"
	TaskRunning TaskStatus = "running"
	TaskDone    TaskStatus = "done"
	TaskFailed  TaskStatus = "failed"
)

// Role represents a conversation participant role.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleSystem    Role = "system"
)

// ── Data structs ───────────────────────────────────────────

// Message represents a conversation message.
type Message struct {
	ID         *int64   `json:"id,omitempty"`
	Role       Role     `json:"role"`
	Content    string   `json:"content"`
	SessionID  string   `json:"session_id"`
	TokenCount int      `json:"token_count"`
	CreatedAt  *float64 `json:"created_at,omitempty"`
}

// Task represents a work item.
type Task struct {
	ID          *int64      `json:"id,omitempty"`
	Type        string      `json:"type"`
	Input       interface{} `json:"input"`
	Status      TaskStatus  `json:"status"`
	Output      interface{} `json:"output,omitempty"`
	CreatedAt   *float64    `json:"created_at,omitempty"`
	CompletedAt *float64    `json:"completed_at,omitempty"`
}

// Discovery represents a high-value pattern.
type Discovery struct {
	ID           *int64  `json:"id,omitempty"`
	Content      string  `json:"content"`
	Topic        string  `json:"topic"`
	SourceTaskID *int64  `json:"source_task_id,omitempty"`
	Resolution   *string `json:"resolution,omitempty"`
	Frequency    int     `json:"frequency"`
	CreatedAt    *float64 `json:"created_at,omitempty"`
}

// MemoryEntry represents a long-term knowledge item.
type MemoryEntry struct {
	ID           *int64   `json:"id,omitempty"`
	Category     string   `json:"category"`
	Content      string   `json:"content"`
	Source       string   `json:"source"`
	Confidence   float64  `json:"confidence"`
	CreatedAt    *float64 `json:"created_at,omitempty"`
	LastAccessed *float64 `json:"last_accessed,omitempty"`
}

// ── AgentState ─────────────────────────────────────────────

// AgentState manages all agent state in a single SQLite file.
type AgentState struct {
	dbPath string
	db     *sql.DB
	mu     sync.Mutex
	dirty  bool
}

// NewAgentState opens (or creates) a SQLite database at dbPath, configures
// WAL mode and synchronous=NORMAL, and creates the schema.
func NewAgentState(dbPath string) (*AgentState, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	// Force a single connection so we can use implicit transactions and
	// PRAGMA settings reliably.
	db.SetMaxOpenConns(1)

	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set WAL: %w", err)
	}
	if _, err := db.Exec("PRAGMA synchronous=NORMAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set synchronous: %w", err)
	}

	s := &AgentState{dbPath: dbPath, db: db}
	if err := s.createTables(); err != nil {
		db.Close()
		return nil, fmt.Errorf("create tables: %w", err)
	}
	return s, nil
}

func (s *AgentState) createTables() error {
	ddl := `
	CREATE TABLE IF NOT EXISTS conversations (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		role TEXT NOT NULL,
		content TEXT NOT NULL,
		token_count INTEGER DEFAULT 0,
		created_at REAL NOT NULL,
		session_id TEXT NOT NULL,
		archived INTEGER DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS memory (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		category TEXT NOT NULL,
		content TEXT NOT NULL,
		source TEXT DEFAULT 'conversation',
		confidence REAL DEFAULT 1.0,
		created_at REAL NOT NULL,
		last_accessed REAL
	);

	CREATE TABLE IF NOT EXISTS tasks (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		type TEXT NOT NULL,
		status TEXT DEFAULT 'pending',
		input JSON NOT NULL,
		output JSON,
		created_at REAL NOT NULL,
		completed_at REAL
	);

	CREATE TABLE IF NOT EXISTS tool_calls (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		task_id INTEGER REFERENCES tasks(id),
		tool_name TEXT NOT NULL,
		input JSON NOT NULL,
		output JSON,
		duration_ms INTEGER,
		tokens_used INTEGER DEFAULT 0,
		cost_cents REAL DEFAULT 0,
		created_at REAL NOT NULL
	);

	CREATE TABLE IF NOT EXISTS discoveries (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		content TEXT NOT NULL,
		topic TEXT NOT NULL,
		source_task_id INTEGER REFERENCES tasks(id),
		resolution TEXT,
		frequency INTEGER DEFAULT 1,
		created_at REAL NOT NULL
	);

	CREATE TABLE IF NOT EXISTS config (
		key TEXT PRIMARY KEY,
		value JSON NOT NULL
	);

	CREATE INDEX IF NOT EXISTS idx_conv_session ON conversations(session_id);
	CREATE INDEX IF NOT EXISTS idx_conv_archived ON conversations(archived);
	CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status);
	CREATE INDEX IF NOT EXISTS idx_discoveries_topic ON discoveries(topic);
	CREATE INDEX IF NOT EXISTS idx_memory_category ON memory(category);
	`
	_, err := s.db.Exec(ddl)
	return err
}

// ── Config ─────────────────────────────────────────────────

// Initialize sets up agent identity. Called once on first boot.
func (s *AgentState) Initialize(customerID, orgID string) error {
	now := float64(time.Now().UnixNano()) / 1e9
	defaults := map[string]interface{}{
		"customer_id":  customerID,
		"org_id":       orgID,
		"model":        "claude-sonnet-4-20250514",
		"capabilities": []string{"support", "search", "escalate"},
		"created_at":   now,
	}
	for k, v := range defaults {
		if err := s.SetConfig(k, v); err != nil {
			return err
		}
	}
	return nil
}

// SetConfig stores a key/value pair in the config table. The value is
// JSON-encoded.
func (s *AgentState) SetConfig(key string, value interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal config value: %w", err)
	}
	_, err = s.db.Exec(
		"INSERT OR REPLACE INTO config (key, value) VALUES (?, ?)",
		key, string(b),
	)
	if err != nil {
		return err
	}
	s.dirty = true
	return nil
}

// GetConfig retrieves a config value by key. Returns (nil, nil) if not found.
func (s *AgentState) GetConfig(key string) (interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var raw string
	err := s.db.QueryRow("SELECT value FROM config WHERE key = ?", key).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var v interface{}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil, err
	}
	return v, nil
}

// ── Conversations ──────────────────────────────────────────

// AddMessage inserts a message and returns its id.
func (s *AgentState) AddMessage(role Role, content, sessionID string, tokenCount int) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := float64(time.Now().UnixNano()) / 1e9
	res, err := s.db.Exec(
		`INSERT INTO conversations (role, content, token_count, created_at, session_id)
		 VALUES (?, ?, ?, ?, ?)`,
		string(role), content, tokenCount, now, sessionID,
	)
	if err != nil {
		return 0, err
	}
	s.dirty = true
	return res.LastInsertId()
}

// GetConversation returns non-archived messages for a session, oldest first.
func (s *AgentState) GetConversation(sessionID string, limit int) ([]map[string]interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT role, content, token_count, created_at FROM conversations
		 WHERE session_id = ? AND archived = 0
		 ORDER BY created_at ASC LIMIT ?`,
		sessionID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRows(rows)
}

// GetRecentMessages returns the most recent non-archived messages in ASC order.
func (s *AgentState) GetRecentMessages(limit int) ([]map[string]interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT role, content, session_id, created_at FROM conversations
		 WHERE archived = 0
		 ORDER BY created_at DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result, err := scanRows(rows)
	if err != nil {
		return nil, err
	}
	// Reverse to get ASC order.
	for i, j := 0, len(result)-1; i < j; i, j = i+1, j-1 {
		result[i], result[j] = result[j], result[i]
	}
	return result, nil
}

// ArchiveConversations marks messages before a timestamp as archived.
// Returns the number of rows affected.
func (s *AgentState) ArchiveConversations(beforeTimestamp float64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		"UPDATE conversations SET archived = 1 WHERE created_at < ? AND archived = 0",
		beforeTimestamp,
	)
	if err != nil {
		return 0, err
	}
	s.dirty = true
	return res.RowsAffected()
}

// ConversationStats returns aggregate statistics about conversations.
func (s *AgentState) ConversationStats() (map[string]interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total, active, totalTokens, sessions int64
	err := s.db.QueryRow(`
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN archived = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(token_count), 0),
			COUNT(DISTINCT session_id)
		FROM conversations
	`).Scan(&total, &active, &totalTokens, &sessions)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"total":        total,
		"active":       active,
		"total_tokens": totalTokens,
		"sessions":     sessions,
	}, nil
}

// ── Tasks ──────────────────────────────────────────────────

// CreateTask inserts a new pending task and returns its id.
func (s *AgentState) CreateTask(taskType string, taskInput map[string]interface{}) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inputJSON, err := json.Marshal(taskInput)
	if err != nil {
		return 0, fmt.Errorf("marshal task input: %w", err)
	}
	now := float64(time.Now().UnixNano()) / 1e9
	res, err := s.db.Exec(
		`INSERT INTO tasks (type, status, input, created_at)
		 VALUES (?, ?, ?, ?)`,
		taskType, string(TaskPending), string(inputJSON), now,
	)
	if err != nil {
		return 0, err
	}
	s.dirty = true
	return res.LastInsertId()
}

// UpdateTask updates a task's status and optionally its output.
func (s *AgentState) UpdateTask(taskID int64, status TaskStatus, output map[string]interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var outputJSON *string
	if output != nil {
		b, err := json.Marshal(output)
		if err != nil {
			return fmt.Errorf("marshal task output: %w", err)
		}
		str := string(b)
		outputJSON = &str
	}
	var completedAt *float64
	if status == TaskDone || status == TaskFailed {
		now := float64(time.Now().UnixNano()) / 1e9
		completedAt = &now
	}
	_, err := s.db.Exec(
		`UPDATE tasks SET status = ?, output = ?, completed_at = ? WHERE id = ?`,
		string(status), outputJSON, completedAt, taskID,
	)
	if err != nil {
		return err
	}
	s.dirty = true
	return nil
}

// GetPendingTasks returns all tasks with status "pending".
func (s *AgentState) GetPendingTasks() ([]map[string]interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT id, type, input, created_at FROM tasks
		 WHERE status = ? ORDER BY created_at ASC`,
		string(TaskPending),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRows(rows)
}

// GetTask returns a task by id, or nil if not found.
func (s *AgentState) GetTask(taskID int64) (map[string]interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query("SELECT * FROM tasks WHERE id = ?", taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results, err := scanRows(rows)
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// TaskStats returns a map of task status → count.
func (s *AgentState) TaskStats() (map[string]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM tasks GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stats := make(map[string]int)
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		stats[status] = count
	}
	return stats, rows.Err()
}

// ── Tool Calls ─────────────────────────────────────────────

// RecordToolCall inserts a tool call record and returns its id.
func (s *AgentState) RecordToolCall(taskID int64, toolName string,
	toolInput, output map[string]interface{},
	durationMS, tokensUsed int, costCents float64) (int64, error) {

	s.mu.Lock()
	defer s.mu.Unlock()

	inputJSON, err := json.Marshal(toolInput)
	if err != nil {
		return 0, fmt.Errorf("marshal tool input: %w", err)
	}
	outputJSON, err := json.Marshal(output)
	if err != nil {
		return 0, fmt.Errorf("marshal tool output: %w", err)
	}
	now := float64(time.Now().UnixNano()) / 1e9

	res, err := s.db.Exec(
		`INSERT INTO tool_calls
		 (task_id, tool_name, input, output, duration_ms, tokens_used, cost_cents, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		taskID, toolName, string(inputJSON), string(outputJSON),
		durationMS, tokensUsed, costCents, now,
	)
	if err != nil {
		return 0, err
	}
	s.dirty = true
	return res.LastInsertId()
}

// GetToolUsageStats returns aggregated usage statistics per tool.
func (s *AgentState) GetToolUsageStats() ([]map[string]interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`
		SELECT tool_name,
		       COUNT(*) as call_count,
		       SUM(tokens_used) as total_tokens,
		       SUM(cost_cents) as total_cost_cents,
		       AVG(duration_ms) as avg_duration_ms
		FROM tool_calls
		GROUP BY tool_name
		ORDER BY call_count DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRows(rows)
}

// ── Discoveries ────────────────────────────────────────────

// AddDiscovery inserts or deduplicates a discovery. If a discovery with the
// same (topic, content) already exists its frequency is bumped and its id
// returned.
func (s *AgentState) AddDiscovery(content, topic string, sourceTaskID *int64, resolution *string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var existingID int64
	var existingFreq int
	err := s.db.QueryRow(
		"SELECT id, frequency FROM discoveries WHERE topic = ? AND content = ?",
		topic, content,
	).Scan(&existingID, &existingFreq)

	if err == nil {
		// Duplicate — bump frequency.
		_, err := s.db.Exec(
			"UPDATE discoveries SET frequency = frequency + 1 WHERE id = ?",
			existingID,
		)
		if err != nil {
			return 0, err
		}
		s.dirty = true
		return existingID, nil
	}
	if err != sql.ErrNoRows {
		return 0, err
	}

	now := float64(time.Now().UnixNano()) / 1e9
	res, err := s.db.Exec(
		`INSERT INTO discoveries (content, topic, source_task_id, resolution, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		content, topic, sourceTaskID, resolution, now,
	)
	if err != nil {
		return 0, err
	}
	s.dirty = true
	return res.LastInsertId()
}

// GetTopDiscoveries returns discoveries ordered by frequency descending.
func (s *AgentState) GetTopDiscoveries(limit int) ([]map[string]interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		"SELECT * FROM discoveries ORDER BY frequency DESC LIMIT ?", limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRows(rows)
}

// FindDiscoveries searches discoveries by topic using LIKE.
func (s *AgentState) FindDiscoveries(topic string) ([]map[string]interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		"SELECT * FROM discoveries WHERE topic LIKE ? ORDER BY frequency DESC",
		"%"+topic+"%",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRows(rows)
}

// ── Memory ─────────────────────────────────────────────────

// AddMemory inserts a memory entry and returns its id.
func (s *AgentState) AddMemory(category, content, source string, confidence float64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := float64(time.Now().UnixNano()) / 1e9
	res, err := s.db.Exec(
		`INSERT INTO memory (category, content, source, confidence, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		category, content, source, confidence, now,
	)
	if err != nil {
		return 0, err
	}
	s.dirty = true
	return res.LastInsertId()
}

// GetMemories returns memory entries, optionally filtered by category.
// If category is empty, all entries are returned.
func (s *AgentState) GetMemories(category string, limit int) ([]map[string]interface{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows *sql.Rows
	var err error
	if category != "" {
		rows, err = s.db.Query(
			`SELECT * FROM memory WHERE category = ?
			 ORDER BY last_accessed DESC NULLS LAST, created_at DESC LIMIT ?`,
			category, limit,
		)
	} else {
		rows, err = s.db.Query(
			`SELECT * FROM memory
			 ORDER BY last_accessed DESC NULLS LAST, created_at DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRows(rows)
}

// TouchMemory updates the last_accessed timestamp of a memory entry.
func (s *AgentState) TouchMemory(memoryID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := float64(time.Now().UnixNano()) / 1e9
	_, err := s.db.Exec(
		"UPDATE memory SET last_accessed = ? WHERE id = ?",
		now, memoryID,
	)
	if err != nil {
		return err
	}
	s.dirty = true
	return nil
}

// ── Commit / Snapshot ──────────────────────────────────────

// Commit flushes pending changes. It is a no-op if the state is not dirty.
// With WAL mode and autocommit, each Exec is already durable, so Commit
// simply resets the dirty flag. This mirrors the Python semantics where
// commit() signals a consistent snapshot boundary.
func (s *AgentState) Commit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirty {
		// Force a WAL checkpoint to ensure all data is in the main DB file,
		// making it safe for Firecracker snapshotting.
		if _, err := s.db.Exec("PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
			return err
		}
		s.dirty = false
	}
	return nil
}

// IsDirty returns whether there are uncommitted changes.
func (s *AgentState) IsDirty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dirty
}

// ExportMarkdown generates a human-readable markdown view of the current state.
func (s *AgentState) ExportMarkdown() (string, error) {
	var lines []string
	lines = append(lines, "# Agent State\n")

	// Identity
	customer, _ := s.GetConfig("customer_id")
	if customer == nil {
		customer = "unknown"
	}
	org, _ := s.GetConfig("org_id")
	if org == nil {
		org = "unknown"
	}
	lines = append(lines, fmt.Sprintf("**Customer:** %v | **Org:** %v\n", customer, org))

	// Stats
	stats, err := s.ConversationStats()
	if err != nil {
		return "", err
	}
	lines = append(lines, fmt.Sprintf("**Conversations:** %v active, %v total, %v sessions\n",
		stats["active"], stats["total"], stats["sessions"]))

	// Recent discoveries
	discoveries, err := s.GetTopDiscoveries(5)
	if err != nil {
		return "", err
	}
	if len(discoveries) > 0 {
		lines = append(lines, "## Top Discoveries\n")
		for _, d := range discoveries {
			res := ""
			if d["resolution"] != nil {
				res = fmt.Sprintf(" → %v", d["resolution"])
			}
			lines = append(lines, fmt.Sprintf("- [%v] %v%s (×%v)", d["topic"], d["content"], res, d["frequency"]))
		}
		lines = append(lines, "")
	}

	// Recent memory
	memories, err := s.GetMemories("", 5)
	if err != nil {
		return "", err
	}
	if len(memories) > 0 {
		lines = append(lines, "## Recent Memory\n")
		for _, m := range memories {
			lines = append(lines, fmt.Sprintf("- [%v] %v", m["category"], m["content"]))
		}
		lines = append(lines, "")
	}

	// Pending tasks
	pending, err := s.GetPendingTasks()
	if err != nil {
		return "", err
	}
	if len(pending) > 0 {
		lines = append(lines, "## Pending Tasks\n")
		for _, t := range pending {
			var parsed interface{}
			if inputStr, ok := t["input"].(string); ok {
				_ = json.Unmarshal([]byte(inputStr), &parsed)
			} else {
				parsed = t["input"]
			}
			lines = append(lines, fmt.Sprintf("- [%v] %v", t["type"], parsed))
		}
		lines = append(lines, "")
	}

	return strings.Join(lines, "\n"), nil
}

// ── Lifecycle ──────────────────────────────────────────────

// Close commits any pending changes and closes the database.
func (s *AgentState) Close() error {
	if s.dirty {
		if err := s.Commit(); err != nil {
			s.db.Close()
			return err
		}
	}
	return s.db.Close()
}

// DBSizeBytes returns the size of the database file in bytes.
func (s *AgentState) DBSizeBytes() (int64, error) {
	info, err := os.Stat(s.dbPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	return info.Size(), nil
}

// ── Helpers ────────────────────────────────────────────────

// scanRows converts sql.Rows into a slice of maps, similar to Python's
// sqlite3.Row. Each map key is the column name.
func scanRows(rows *sql.Rows) ([]map[string]interface{}, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var result []map[string]interface{}
	for rows.Next() {
		vals := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(map[string]interface{}, len(cols))
		for i, col := range cols {
			row[col] = vals[i]
		}
		result = append(result, row)
	}
	return result, rows.Err()
}
