package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
)

// ── MemoryCompactor ────────────────────────────────────────

// MemoryCompactor compacts conversation history into distilled knowledge.
// Old conversations are summarised into the memory and discoveries tables,
// then archived.
type MemoryCompactor struct {
	state     *AgentState
	llmClient LLMClient // nil means heuristic-only extraction
}

// NewMemoryCompactor creates a compactor that operates on state. If llmClient
// is non-nil it is used for knowledge extraction; otherwise simple heuristics
// are applied.
func NewMemoryCompactor(state *AgentState, llmClient LLMClient) *MemoryCompactor {
	return &MemoryCompactor{state: state, llmClient: llmClient}
}

// Compact runs compaction on conversations older than maxAgeSeconds.
// It returns stats about what was (or would be) compacted.
func (c *MemoryCompactor) Compact(ctx context.Context, maxAgeSeconds float64, dryRun bool) (map[string]any, error) {
	cutoff := float64(time.Now().UnixNano())/1e9 - maxAgeSeconds

	stats := map[string]any{
		"sessions_processed":  0,
		"messages_archived":   0,
		"memories_created":    0,
		"discoveries_created": 0,
	}

	// Find all sessions with old unarchived messages.
	sessions, err := c.getOldSessions(cutoff)
	if err != nil {
		return stats, fmt.Errorf("query old sessions: %w", err)
	}

	for _, sess := range sessions {
		sessionID := sess.sessionID
		log.Printf("Compacting session %s (%d messages)", sessionID, sess.msgCount)

		messages, err := c.state.GetConversation(sessionID, 1000)
		if err != nil {
			return stats, fmt.Errorf("get conversation %s: %w", sessionID, err)
		}
		if len(messages) == 0 {
			continue
		}

		extractions, err := c.extractKnowledge(ctx, messages, sessionID)
		if err != nil {
			return stats, fmt.Errorf("extract knowledge %s: %w", sessionID, err)
		}

		if !dryRun {
			// Store memories.
			if mems, ok := extractions["memories"].([]map[string]any); ok {
				for _, mem := range mems {
					cat, _ := mem["category"].(string)
					content, _ := mem["content"].(string)
					conf, _ := mem["confidence"].(float64)
					if conf == 0 {
						conf = 0.8
					}
					if _, err := c.state.AddMemory(cat, content, "conversation", conf); err != nil {
						return stats, fmt.Errorf("add memory: %w", err)
					}
					stats["memories_created"] = stats["memories_created"].(int) + 1
				}
			}

			// Store discoveries.
			if discs, ok := extractions["discoveries"].([]map[string]any); ok {
				for _, disc := range discs {
					content, _ := disc["content"].(string)
					topic, _ := disc["topic"].(string)
					var resolution *string
					if r, ok := disc["resolution"].(string); ok {
						resolution = &r
					}
					if _, err := c.state.AddDiscovery(content, topic, nil, resolution); err != nil {
						return stats, fmt.Errorf("add discovery: %w", err)
					}
					stats["discoveries_created"] = stats["discoveries_created"].(int) + 1
				}
			}

			// Archive the raw conversations.
			archived, err := c.state.ArchiveConversations(cutoff)
			if err != nil {
				return stats, fmt.Errorf("archive conversations: %w", err)
			}
			stats["messages_archived"] = stats["messages_archived"].(int) + int(archived)
		}

		stats["sessions_processed"] = stats["sessions_processed"].(int) + 1
	}

	if !dryRun {
		if err := c.state.Commit(); err != nil {
			return stats, fmt.Errorf("commit: %w", err)
		}
	}

	log.Printf("Compaction complete: %v", stats)
	return stats, nil
}

// sessionInfo holds the aggregate data for one session from the old-sessions query.
type sessionInfo struct {
	sessionID string
	firstMsg  float64
	lastMsg   float64
	msgCount  int
}

// getOldSessions returns sessions that have unarchived messages older than cutoff.
func (c *MemoryCompactor) getOldSessions(cutoff float64) ([]sessionInfo, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	rows, err := c.state.db.Query(`
		SELECT DISTINCT session_id,
		       MIN(created_at) AS first_msg,
		       MAX(created_at) AS last_msg,
		       COUNT(*)        AS msg_count
		FROM conversations
		WHERE archived = 0 AND created_at < ?
		GROUP BY session_id
		ORDER BY first_msg ASC
	`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []sessionInfo
	for rows.Next() {
		var s sessionInfo
		if err := rows.Scan(&s.sessionID, &s.firstMsg, &s.lastMsg, &s.msgCount); err != nil {
			return nil, err
		}
		result = append(result, s)
	}
	return result, rows.Err()
}

// extractKnowledge dispatches to LLM or heuristic extraction.
func (c *MemoryCompactor) extractKnowledge(ctx context.Context, messages []map[string]interface{}, sessionID string) (map[string]any, error) {
	if c.llmClient != nil {
		return c.llmExtract(ctx, messages, sessionID)
	}
	return c.heuristicExtract(messages, sessionID), nil
}

// ── LLM extraction ─────────────────────────────────────────

func (c *MemoryCompactor) llmExtract(ctx context.Context, messages []map[string]interface{}, sessionID string) (map[string]any, error) {
	var sb strings.Builder
	for _, m := range messages {
		role, _ := m["role"].(string)
		content, _ := m["content"].(string)
		fmt.Fprintf(&sb, "[%s] %s\n", role, content)
	}

	prompt := fmt.Sprintf(`Analyze this support conversation and extract:
1. Key facts learned about this customer (memories)
2. Issues and their resolutions (discoveries)

Conversation:
%s

Respond in JSON:
{
    "memories": [
        {"category": "preference|context|requirement", "content": "...", "confidence": 0.0-1.0}
    ],
    "discoveries": [
        {"content": "issue description", "topic": "keyword", "resolution": "how it was resolved"}
    ]
}`, sb.String())

	resp, err := c.llmClient.Chat(ctx, []map[string]any{
		{"role": "user", "content": prompt},
	}, "claude-sonnet-4-20250514")
	if err != nil {
		return nil, err
	}

	content := resp.Content
	// Try to extract JSON from markdown code fences.
	if idx := strings.Index(content, "```json"); idx >= 0 {
		rest := content[idx+7:]
		if end := strings.Index(rest, "```"); end >= 0 {
			content = rest[:end]
		}
	} else if idx := strings.Index(content, "```"); idx >= 0 {
		rest := content[idx+3:]
		if end := strings.Index(rest, "```"); end >= 0 {
			content = rest[:end]
		}
	}

	var result map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(content)), &result); err != nil {
		log.Printf("Failed to parse LLM extraction for session %s, falling back to heuristic", sessionID)
		return c.heuristicExtract(messages, sessionID), nil
	}

	// Normalise the parsed JSON into []map[string]any slices so the rest
	// of Compact can type-assert consistently.
	result["memories"] = toMapSlice(result["memories"])
	result["discoveries"] = toMapSlice(result["discoveries"])
	return result, nil
}

// toMapSlice converts a []interface{} of JSON objects into []map[string]any.
func toMapSlice(v any) []map[string]any {
	slice, ok := v.([]interface{})
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(slice))
	for _, item := range slice {
		if m, ok := item.(map[string]interface{}); ok {
			out = append(out, m)
		}
	}
	return out
}

// ── Heuristic extraction ───────────────────────────────────

func (c *MemoryCompactor) heuristicExtract(messages []map[string]interface{}, _ string) map[string]any {
	var memories []map[string]any
	var discoveries []map[string]any

	for i, msg := range messages {
		content, _ := msg["content"].(string)
		role, _ := msg["role"].(string)
		contentLower := strings.ToLower(content)

		if role != "user" {
			continue
		}

		// Look for questions / issues.
		if containsAny(contentLower, "how do i", "how to", "can i", "is it possible") {
			var resolution *string
			if i+1 < len(messages) {
				nextRole, _ := messages[i+1]["role"].(string)
				if nextRole == "assistant" {
					nextContent, _ := messages[i+1]["content"].(string)
					trunc := truncate(nextContent, 200)
					resolution = &trunc
				}
			}
			disc := map[string]any{
				"content": truncate(content, 200),
				"topic":   GuessTopic(content),
			}
			if resolution != nil {
				disc["resolution"] = *resolution
			}
			discoveries = append(discoveries, disc)
		}

		// Look for customer context.
		if containsAny(contentLower, "i use", "we have", "our team", "i'm using", "we're on") {
			memories = append(memories, map[string]any{
				"category":   "context",
				"content":    truncate(content, 200),
				"confidence": 0.7,
			})
		}
	}

	// Ensure non-nil slices so callers always get []map[string]any.
	if memories == nil {
		memories = []map[string]any{}
	}
	if discoveries == nil {
		discoveries = []map[string]any{}
	}

	return map[string]any{
		"memories":    memories,
		"discoveries": discoveries,
	}
}

// ── GuessTopic ─────────────────────────────────────────────

// topicKeywords maps topics to their trigger keywords.
var topicKeywords = []struct {
	Topic    string
	Keywords []string
}{
	{"password", []string{"password", "reset", "forgot", "credentials"}},
	{"billing", []string{"billing", "invoice", "charge", "payment", "subscription"}},
	{"api", []string{"api", "endpoint", "request", "response", "webhook"}},
	{"setup", []string{"setup", "install", "configure", "onboard"}},
	{"error", []string{"error", "bug", "crash", "fail", "broken", "not working"}},
	{"access", []string{"permission", "access", "role", "admin", "invite"}},
}

// GuessTopic returns a rough topic for the given text based on keyword matching.
func GuessTopic(text string) string {
	lower := strings.ToLower(text)
	for _, tk := range topicKeywords {
		for _, kw := range tk.Keywords {
			if strings.Contains(lower, kw) {
				return tk.Topic
			}
		}
	}
	return "general"
}

// ── CompactionScheduler ────────────────────────────────────

// CompactionScheduler decides when to run compaction based on DB size,
// message count, and time thresholds.
type CompactionScheduler struct {
	compactor             *MemoryCompactor
	state                 *AgentState
	lastCompaction        *float64
	dbSizeThreshold       int64
	messageCountThreshold int64
	timeThreshold         float64 // seconds
}

// NewCompactionScheduler creates a scheduler that monitors state and triggers
// compaction via the given compactor.
func NewCompactionScheduler(compactor *MemoryCompactor, state *AgentState) *CompactionScheduler {
	return &CompactionScheduler{
		compactor:             compactor,
		state:                 state,
		dbSizeThreshold:       10 * 1024 * 1024, // 10 MB
		messageCountThreshold: 500,
		timeThreshold:         3600 * 24, // 24 hours
	}
}

// ShouldCompact returns true when any compaction trigger is met.
func (s *CompactionScheduler) ShouldCompact() (bool, error) {
	// Size check.
	size, err := s.state.DBSizeBytes()
	if err != nil {
		return false, err
	}
	if size > s.dbSizeThreshold {
		return true, nil
	}

	// Message count check.
	stats, err := s.state.ConversationStats()
	if err != nil {
		return false, err
	}
	active, _ := stats["active"].(int64)
	if active > s.messageCountThreshold {
		return true, nil
	}

	// Time check.
	if s.lastCompaction != nil {
		now := float64(time.Now().UnixNano()) / 1e9
		if now-*s.lastCompaction > s.timeThreshold {
			return true, nil
		}
	}

	return false, nil
}

// MaybeCompact runs compaction if ShouldCompact() is true.
// Returns stats or nil map if compaction was not needed.
func (s *CompactionScheduler) MaybeCompact(ctx context.Context) (map[string]any, error) {
	ok, err := s.ShouldCompact()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}

	stats, err := s.compactor.Compact(ctx, 86400, false)
	if err != nil {
		return nil, err
	}

	now := float64(time.Now().UnixNano()) / 1e9
	s.lastCompaction = &now
	return stats, nil
}

// ── Helpers ─────────────────────────────────────────────────

// containsAny reports whether s contains any of the given substrings.
func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// truncate returns at most the first n bytes of s.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
