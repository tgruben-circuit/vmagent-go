package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyTicketTool_Execute(t *testing.T) {
	tool := NewClassifyTicketTool()

	if tool.Name() != "classify_ticket" {
		t.Fatalf("name = %q; want classify_ticket", tool.Name())
	}

	result, err := tool.Execute(context.Background(), map[string]any{
		"ticket_id": "TKT-001",
		"priority":  "critical",
		"category":  "bug",
		"summary":   "Production API 502 errors",
	}, nil)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}

	if result["status"] != "recorded" {
		t.Errorf("status = %v; want recorded", result["status"])
	}
	if result["tickets_classified"] != 1 {
		t.Errorf("tickets_classified = %v; want 1", result["tickets_classified"])
	}

	// Submit a second ticket
	_, _ = tool.Execute(context.Background(), map[string]any{
		"ticket_id": "TKT-002",
		"priority":  "high",
		"category":  "security",
		"summary":   "SSO login loop",
	}, nil)

	if tool.Count() != 2 {
		t.Errorf("count = %d; want 2", tool.Count())
	}

	results := tool.Results()
	if results[0].TicketID != "TKT-001" {
		t.Errorf("results[0].TicketID = %q; want TKT-001", results[0].TicketID)
	}
	if results[1].Priority != "high" {
		t.Errorf("results[1].Priority = %q; want high", results[1].Priority)
	}
}

func TestClassifyTicketTool_Defaults(t *testing.T) {
	tool := NewClassifyTicketTool()

	// Missing ticket_id should return error
	result, err := tool.Execute(context.Background(), map[string]any{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result["error"] == nil {
		t.Error("expected error for missing ticket_id")
	}

	// Defaults for optional fields
	result, _ = tool.Execute(context.Background(), map[string]any{
		"ticket_id": "TKT-099",
	}, nil)
	if result["status"] != "recorded" {
		t.Errorf("status = %v; want recorded", result["status"])
	}
	results := tool.Results()
	last := results[len(results)-1]
	if last.Priority != "medium" {
		t.Errorf("default priority = %q; want medium", last.Priority)
	}
	if last.Category != "unknown" {
		t.Errorf("default category = %q; want unknown", last.Category)
	}
}

func TestClassifyTicketOllamaTool(t *testing.T) {
	tool := ClassifyTicketOllamaTool()
	if tool.Type != "function" {
		t.Errorf("type = %q; want function", tool.Type)
	}
	if tool.Function.Name != "classify_ticket" {
		t.Errorf("name = %q; want classify_ticket", tool.Function.Name)
	}
	params, ok := tool.Function.Parameters["properties"].(map[string]any)
	if !ok {
		t.Fatal("expected properties map")
	}
	for _, field := range []string{"ticket_id", "priority", "category", "summary"} {
		if _, ok := params[field]; !ok {
			t.Errorf("missing property %q", field)
		}
	}
}

func TestLoadTickets(t *testing.T) {
	// Create a temp tickets file
	tmp := t.TempDir()
	path := filepath.Join(tmp, "tickets.json")
	data := `[{"id":"TKT-001","subject":"Test","body":"Body","customer":"Acme","submitted_at":"2026-03-06T00:00:00Z"}]`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	tickets, err := LoadTickets(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("len = %d; want 1", len(tickets))
	}
	if tickets[0].ID != "TKT-001" {
		t.Errorf("id = %q; want TKT-001", tickets[0].ID)
	}

	// FormatForLLM
	formatted := tickets[0].FormatForLLM()
	if formatted == "" {
		t.Error("FormatForLLM returned empty string")
	}
}

func TestResultsJSON(t *testing.T) {
	tool := NewClassifyTicketTool()
	_, _ = tool.Execute(context.Background(), map[string]any{
		"ticket_id": "TKT-001",
		"priority":  "high",
		"category":  "bug",
		"summary":   "Test",
	}, nil)

	jsonStr := tool.ResultsJSON()
	if jsonStr == "" || jsonStr == "[]" {
		t.Error("expected non-empty JSON")
	}
}
