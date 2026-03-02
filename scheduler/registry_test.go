package scheduler

import (
	"testing"
)

func TestAgentRecord_JSON(t *testing.T) {
	idle := float64(1000)
	orig := &AgentRecord{
		AgentID:    "a-1",
		CustomerID: "c-1",
		Status:     AgentRunning,
		VMID:       "vm-1",
		HostID:     "h-1",
		ControlURL: "http://localhost:9100",
		SnapshotID: "snap-1",
		MemoryMB:   512,
		VCPUs:      2,
		LastSeen:   1234.0,
		LastCommit: 1234.0,
		IdleSince:  &idle,
		CreatedAt:  1000.0,
		AgentType:  "vmagent",
		CircuitConfig: map[string]any{
			"max_failures": float64(3),
		},
	}

	data, err := orig.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON: %v", err)
	}

	parsed, err := AgentRecordFromJSON(data)
	if err != nil {
		t.Fatalf("FromJSON: %v", err)
	}

	if parsed.AgentID != orig.AgentID {
		t.Errorf("AgentID = %q, want %q", parsed.AgentID, orig.AgentID)
	}
	if parsed.Status != orig.Status {
		t.Errorf("Status = %q, want %q", parsed.Status, orig.Status)
	}
	if parsed.MemoryMB != orig.MemoryMB {
		t.Errorf("MemoryMB = %d, want %d", parsed.MemoryMB, orig.MemoryMB)
	}
	if parsed.IdleSince == nil || *parsed.IdleSince != idle {
		t.Errorf("IdleSince = %v, want %v", parsed.IdleSince, idle)
	}
	if parsed.CircuitConfig == nil {
		t.Error("CircuitConfig should not be nil")
	}
}

func TestAgentRecord_JSON_ToleratesUnknownFields(t *testing.T) {
	raw := `{"agent_id":"a-1","customer_id":"c-1","status":"running","memory_mb":256,"vcpus":1,"last_seen":0,"last_commit":0,"created_at":0,"agent_type":"vmagent","extra_field":"surprise"}`
	rec, err := AgentRecordFromJSON([]byte(raw))
	if err != nil {
		t.Fatalf("should tolerate unknown fields: %v", err)
	}
	if rec.AgentID != "a-1" {
		t.Errorf("AgentID = %q, want %q", rec.AgentID, "a-1")
	}
}

func TestRegistry_Register(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)

	rec, err := reg.Register("a-1", "c-1", WithMemoryMB(512), WithVCPUs(2))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if rec.AgentID != "a-1" {
		t.Errorf("AgentID = %q, want %q", rec.AgentID, "a-1")
	}
	if rec.CustomerID != "c-1" {
		t.Errorf("CustomerID = %q, want %q", rec.CustomerID, "c-1")
	}
	if rec.MemoryMB != 512 {
		t.Errorf("MemoryMB = %d, want 512", rec.MemoryMB)
	}
	if rec.VCPUs != 2 {
		t.Errorf("VCPUs = %d, want 2", rec.VCPUs)
	}
	if rec.Status != AgentUnknown {
		t.Errorf("Status = %q, want %q", rec.Status, AgentUnknown)
	}

	// Reverse index should exist.
	idxData, err := kv.Get("_idx_customer.c-1")
	if err != nil {
		t.Fatalf("reverse index not created: %v", err)
	}
	if string(idxData) != "a-1" {
		t.Errorf("reverse index = %q, want %q", string(idxData), "a-1")
	}
}

func TestRegistry_Get(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)

	// Not found returns nil.
	rec, err := reg.Get("nonexistent")
	if err != nil {
		t.Fatalf("Get error: %v", err)
	}
	if rec != nil {
		t.Errorf("expected nil for nonexistent agent")
	}

	// Found.
	if _, err := reg.Register("a-1", "c-1"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	rec, err = reg.Get("a-1")
	if err != nil {
		t.Fatalf("Get error: %v", err)
	}
	if rec == nil {
		t.Fatal("expected non-nil record")
	}
	if rec.AgentID != "a-1" {
		t.Errorf("AgentID = %q, want %q", rec.AgentID, "a-1")
	}
}

func TestRegistry_Update(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)

	if _, err := reg.Register("a-1", "c-1"); err != nil {
		t.Fatalf("Register: %v", err)
	}

	updated, err := reg.Update("a-1", map[string]any{
		"status":    "running",
		"memory_mb": float64(1024),
		"host_id":   "h-1",
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Status != AgentRunning {
		t.Errorf("Status = %q, want %q", updated.Status, AgentRunning)
	}
	if updated.MemoryMB != 1024 {
		t.Errorf("MemoryMB = %d, want 1024", updated.MemoryMB)
	}
	if updated.HostID != "h-1" {
		t.Errorf("HostID = %q, want %q", updated.HostID, "h-1")
	}

	// CustomerID should remain unchanged.
	if updated.CustomerID != "c-1" {
		t.Errorf("CustomerID = %q, want %q", updated.CustomerID, "c-1")
	}

	// Update nonexistent agent returns error.
	_, err = reg.Update("nonexistent", map[string]any{"status": "idle"})
	if err == nil {
		t.Error("expected error updating nonexistent agent")
	}
}

func TestRegistry_FindByCustomer(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)

	// Not found.
	rec, err := reg.FindByCustomer("c-missing")
	if err != nil {
		t.Fatalf("FindByCustomer error: %v", err)
	}
	if rec != nil {
		t.Error("expected nil for unknown customer")
	}

	// Found via reverse index.
	if _, err := reg.Register("a-1", "c-1"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	rec, err = reg.FindByCustomer("c-1")
	if err != nil {
		t.Fatalf("FindByCustomer error: %v", err)
	}
	if rec == nil {
		t.Fatal("expected non-nil record")
	}
	if rec.AgentID != "a-1" {
		t.Errorf("AgentID = %q, want %q", rec.AgentID, "a-1")
	}
}

func TestRegistry_ListAll(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)

	for i, id := range []string{"a-1", "a-2", "a-3"} {
		cid := "c-" + id
		_ = cid
		if _, err := reg.Register(id, "c-"+string(rune('1'+i))); err != nil {
			t.Fatalf("Register %s: %v", id, err)
		}
	}

	all, err := reg.ListAll()
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	if len(all) != 3 {
		t.Errorf("len = %d, want 3", len(all))
	}

	// Verify _idx_ keys are excluded.
	keys, _ := kv.Keys()
	totalKeys := len(keys)
	if totalKeys != 6 { // 3 agents + 3 indexes
		t.Errorf("total KV keys = %d, want 6", totalKeys)
	}
}

func TestRegistry_ListByStatus(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)

	if _, err := reg.Register("a-1", "c-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register("a-2", "c-2"); err != nil {
		t.Fatal(err)
	}

	// Set a-1 to running.
	if _, err := reg.Update("a-1", map[string]any{"status": "running"}); err != nil {
		t.Fatal(err)
	}

	running, err := reg.ListByStatus(AgentRunning)
	if err != nil {
		t.Fatalf("ListByStatus: %v", err)
	}
	if len(running) != 1 {
		t.Errorf("running count = %d, want 1", len(running))
	}
	if len(running) > 0 && running[0].AgentID != "a-1" {
		t.Errorf("running agent = %q, want %q", running[0].AgentID, "a-1")
	}

	unknown, err := reg.ListByStatus(AgentUnknown)
	if err != nil {
		t.Fatalf("ListByStatus: %v", err)
	}
	if len(unknown) != 1 {
		t.Errorf("unknown count = %d, want 1", len(unknown))
	}
}

func TestRegistry_Delete(t *testing.T) {
	kv := NewMemoryKVStore()
	reg := NewAgentRegistry(kv)

	if _, err := reg.Register("a-1", "c-1"); err != nil {
		t.Fatal(err)
	}

	if err := reg.Delete("a-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	// Agent should be gone.
	rec, err := reg.Get("a-1")
	if err != nil {
		t.Fatalf("Get after delete: %v", err)
	}
	if rec != nil {
		t.Error("expected nil after delete")
	}

	// Reverse index should be gone.
	_, err = kv.Get("_idx_customer.c-1")
	if err != ErrKeyNotFound {
		t.Errorf("expected ErrKeyNotFound for reverse index, got %v", err)
	}

	// Deleting nonexistent agent should not error.
	if err := reg.Delete("nonexistent"); err != nil {
		t.Errorf("Delete nonexistent: %v", err)
	}
}
