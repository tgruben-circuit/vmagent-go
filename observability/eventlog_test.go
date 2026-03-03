package observability

import (
	"testing"
	"time"
)

func TestEventLogAdd(t *testing.T) {
	el := NewEventLog(10)

	// Add events and verify they are retrieved newest-first.
	el.Add(Event{Type: "task", AgentID: "a1", Details: map[string]any{"action": "start"}})
	el.Add(Event{Type: "migration", AgentID: "a2", Details: map[string]any{"action": "move"}})
	el.Add(Event{Type: "task", AgentID: "a3", Details: map[string]any{"action": "stop"}})

	events := el.Recent(10)
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}

	// Newest first: a3, a2, a1.
	if events[0].AgentID != "a3" {
		t.Errorf("expected newest event agent a3, got %s", events[0].AgentID)
	}
	if events[1].AgentID != "a2" {
		t.Errorf("expected second event agent a2, got %s", events[1].AgentID)
	}
	if events[2].AgentID != "a1" {
		t.Errorf("expected oldest event agent a1, got %s", events[2].AgentID)
	}

	// Auto-assigned IDs should be non-empty and unique.
	seen := make(map[string]bool)
	for _, ev := range events {
		if ev.ID == "" {
			t.Error("expected auto-assigned ID, got empty")
		}
		if seen[ev.ID] {
			t.Errorf("duplicate ID %s", ev.ID)
		}
		seen[ev.ID] = true
	}

	// Auto-assigned timestamps should be non-zero.
	for _, ev := range events {
		if ev.Timestamp.IsZero() {
			t.Error("expected auto-assigned Timestamp, got zero")
		}
	}

	// Requesting fewer than total should return only that many.
	subset := el.Recent(2)
	if len(subset) != 2 {
		t.Fatalf("expected 2 events, got %d", len(subset))
	}
	if subset[0].AgentID != "a3" || subset[1].AgentID != "a2" {
		t.Error("Recent(2) did not return the 2 newest events in order")
	}

	// Pre-set ID and Timestamp should be preserved.
	ts := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	el.Add(Event{ID: "custom-id", Type: "task", Timestamp: ts, AgentID: "a4"})
	latest := el.Recent(1)
	if latest[0].ID != "custom-id" {
		t.Errorf("expected preserved ID 'custom-id', got %s", latest[0].ID)
	}
	if !latest[0].Timestamp.Equal(ts) {
		t.Errorf("expected preserved timestamp, got %v", latest[0].Timestamp)
	}
}

func TestEventLogCapacity(t *testing.T) {
	cap := 5
	el := NewEventLog(cap)

	// Add more events than capacity.
	for i := 0; i < 8; i++ {
		el.Add(Event{Type: "task", AgentID: agentName(i)})
	}

	events := el.Recent(10)
	if len(events) != cap {
		t.Fatalf("expected %d events (capacity), got %d", cap, len(events))
	}

	// Should have the 5 newest (indices 3..7), newest first.
	expected := []string{"agent-7", "agent-6", "agent-5", "agent-4", "agent-3"}
	for i, want := range expected {
		if events[i].AgentID != want {
			t.Errorf("events[%d].AgentID = %s, want %s", i, events[i].AgentID, want)
		}
	}
}

func TestEventLogFilter(t *testing.T) {
	el := NewEventLog(20)

	el.Add(Event{Type: "task", AgentID: "a1"})
	el.Add(Event{Type: "migration", AgentID: "a2"})
	el.Add(Event{Type: "task", AgentID: "a3"})
	el.Add(Event{Type: "migration", AgentID: "a4"})
	el.Add(Event{Type: "task", AgentID: "a5"})

	// Filter by "task".
	tasks := el.RecentByType("task", 10)
	if len(tasks) != 3 {
		t.Fatalf("expected 3 task events, got %d", len(tasks))
	}
	for _, ev := range tasks {
		if ev.Type != "task" {
			t.Errorf("expected type 'task', got %s", ev.Type)
		}
	}
	// Newest first: a5, a3, a1.
	if tasks[0].AgentID != "a5" || tasks[1].AgentID != "a3" || tasks[2].AgentID != "a1" {
		t.Errorf("task events not in newest-first order: %v", []string{tasks[0].AgentID, tasks[1].AgentID, tasks[2].AgentID})
	}

	// Filter by "migration".
	migrations := el.RecentByType("migration", 10)
	if len(migrations) != 2 {
		t.Fatalf("expected 2 migration events, got %d", len(migrations))
	}
	if migrations[0].AgentID != "a4" || migrations[1].AgentID != "a2" {
		t.Errorf("migration events not in newest-first order: %v", []string{migrations[0].AgentID, migrations[1].AgentID})
	}

	// Filter with n limit.
	limited := el.RecentByType("task", 2)
	if len(limited) != 2 {
		t.Fatalf("expected 2 limited task events, got %d", len(limited))
	}
	if limited[0].AgentID != "a5" || limited[1].AgentID != "a3" {
		t.Error("limited filter did not return the 2 newest task events")
	}

	// Filter for non-existent type.
	none := el.RecentByType("unknown", 10)
	if len(none) != 0 {
		t.Errorf("expected 0 events for unknown type, got %d", len(none))
	}
}

func agentName(i int) string {
	return "agent-" + itoa(i)
}

func itoa(i int) string {
	if i < 0 {
		return "-" + itoa(-i)
	}
	if i < 10 {
		return string(rune('0' + i))
	}
	return itoa(i/10) + string(rune('0'+i%10))
}
