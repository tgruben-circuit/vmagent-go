package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
)

// ── ClassifyTicketTool ─────────────────────────────────────────

// TicketClassification is the structured result of classifying a ticket.
type TicketClassification struct {
	TicketID string `json:"ticket_id"`
	Priority string `json:"priority"` // critical, high, medium, low
	Category string `json:"category"` // bug, feature_request, billing, performance, security, integration, onboarding, account
	Summary  string `json:"summary"`
}

// ClassifyTicketTool lets the LLM record a structured classification for a
// support ticket. Results are accumulated in memory and can be retrieved.
type ClassifyTicketTool struct {
	mu      sync.Mutex
	results []TicketClassification
}

// NewClassifyTicketTool creates a new tool instance.
func NewClassifyTicketTool() *ClassifyTicketTool {
	return &ClassifyTicketTool{}
}

func (t *ClassifyTicketTool) Name() string { return "classify_ticket" }

func (t *ClassifyTicketTool) Description() string {
	return "Record the triage classification for a support ticket. " +
		"Call this once per ticket with the ticket_id, priority (critical/high/medium/low), " +
		"category (bug/feature_request/billing/performance/security/integration/onboarding/account), " +
		"and a one-sentence summary."
}

func (t *ClassifyTicketTool) Execute(_ context.Context, input map[string]any, _ map[string]any) (map[string]any, error) {
	tid, _ := input["ticket_id"].(string)
	priority, _ := input["priority"].(string)
	category, _ := input["category"].(string)
	summary, _ := input["summary"].(string)

	if tid == "" {
		return map[string]any{"error": "ticket_id is required"}, nil
	}
	if priority == "" {
		priority = "medium"
	}
	if category == "" {
		category = "unknown"
	}
	if summary == "" {
		summary = "no summary provided"
	}

	c := TicketClassification{
		TicketID: tid,
		Priority: priority,
		Category: category,
		Summary:  summary,
	}

	t.mu.Lock()
	t.results = append(t.results, c)
	count := len(t.results)
	t.mu.Unlock()

	return map[string]any{
		"status":              "recorded",
		"ticket_id":           tid,
		"tickets_classified":  count,
	}, nil
}

// Results returns all classifications recorded so far.
func (t *ClassifyTicketTool) Results() []TicketClassification {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]TicketClassification, len(t.results))
	copy(out, t.results)
	return out
}

// Count returns the number of tickets classified so far.
func (t *ClassifyTicketTool) Count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.results)
}

// ResultsJSON returns the results as a formatted JSON string.
func (t *ClassifyTicketTool) ResultsJSON() string {
	results := t.Results()
	data, _ := json.MarshalIndent(results, "", "  ")
	return string(data)
}

// ── OllamaTool definition helper ──────────────────────────────

// ClassifyTicketOllamaTool returns the OllamaTool definition for classify_ticket
// so the Ollama client sends it with each request.
func ClassifyTicketOllamaTool() OllamaTool {
	return OllamaTool{
		Type: "function",
		Function: OllamaToolFunction{
			Name:        "classify_ticket",
			Description: "Record the triage classification for a support ticket",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ticket_id": map[string]any{
						"type":        "string",
						"description": "The ticket ID (e.g. TKT-001)",
					},
					"priority": map[string]any{
						"type":        "string",
						"enum":        []string{"critical", "high", "medium", "low"},
						"description": "Severity: critical (outage/data breach), high (major feature broken), medium (degraded experience), low (cosmetic/feature request)",
					},
					"category": map[string]any{
						"type":        "string",
						"enum":        []string{"bug", "feature_request", "billing", "performance", "security", "integration", "onboarding", "account"},
						"description": "The primary category of this ticket",
					},
					"summary": map[string]any{
						"type":        "string",
						"description": "One-sentence summary of the issue and recommended action",
					},
				},
				"required": []string{"ticket_id", "priority", "category", "summary"},
			},
		},
	}
}

// ── Ticket data helpers ───────────────────────────────────────

// Ticket represents a support ticket from the demo dataset.
type Ticket struct {
	ID          string `json:"id"`
	Subject     string `json:"subject"`
	Body        string `json:"body"`
	Customer    string `json:"customer"`
	SubmittedAt string `json:"submitted_at"`
}

// FormatForLLM returns a human-readable string for the LLM to classify.
func (t Ticket) FormatForLLM() string {
	return fmt.Sprintf("Ticket %s from %s\nSubject: %s\n\n%s", t.ID, t.Customer, t.Subject, t.Body)
}

// LoadTickets reads a JSON file of tickets.
func LoadTickets(path string) ([]Ticket, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read tickets: %w", err)
	}
	var tickets []Ticket
	if err := json.Unmarshal(data, &tickets); err != nil {
		return nil, fmt.Errorf("parse tickets: %w", err)
	}
	return tickets, nil
}
