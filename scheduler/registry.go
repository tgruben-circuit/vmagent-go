package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AgentStatus represents the lifecycle state of an agent.
type AgentStatus string

const (
	AgentRunning   AgentStatus = "running"
	AgentIdle      AgentStatus = "idle"
	AgentSuspended AgentStatus = "suspended"
	AgentMigrating AgentStatus = "migrating"
	AgentStarting  AgentStatus = "starting"
	AgentUnhealthy AgentStatus = "unhealthy"
	AgentUnknown   AgentStatus = "unknown"
)

// AgentRecord represents a single agent's state stored in KV.
type AgentRecord struct {
	AgentID       string         `json:"agent_id"`
	CustomerID    string         `json:"customer_id"`
	Status        AgentStatus    `json:"status"`
	VMID          string         `json:"vm_id,omitempty"`
	HostID        string         `json:"host_id,omitempty"`
	ControlURL    string         `json:"control_url,omitempty"`
	SnapshotID    string         `json:"snapshot_id,omitempty"`
	MemoryMB      int            `json:"memory_mb"`
	VCPUs         int            `json:"vcpus"`
	LastSeen      float64        `json:"last_seen"`
	LastCommit    float64        `json:"last_commit"`
	IdleSince     *float64       `json:"idle_since,omitempty"`
	CreatedAt     float64        `json:"created_at"`
	AgentType     string         `json:"agent_type"`
	CircuitConfig map[string]any `json:"circuit_config,omitempty"`
}

// ToJSON serializes the record to JSON.
func (r *AgentRecord) ToJSON() ([]byte, error) {
	return json.Marshal(r)
}

// AgentRecordFromJSON deserializes an AgentRecord, tolerating unknown fields.
func AgentRecordFromJSON(data []byte) (*AgentRecord, error) {
	var rec AgentRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ── AgentOption ────────────────────────────────────────────────────────────

// AgentOption is a functional option for Register.
type AgentOption func(*AgentRecord)

// WithMemoryMB sets the memory allocation for the agent.
func WithMemoryMB(mb int) AgentOption {
	return func(r *AgentRecord) { r.MemoryMB = mb }
}

// WithVCPUs sets the vCPU count for the agent.
func WithVCPUs(n int) AgentOption {
	return func(r *AgentRecord) { r.VCPUs = n }
}

// WithAgentType sets the agent type.
func WithAgentType(t string) AgentOption {
	return func(r *AgentRecord) { r.AgentType = t }
}

// WithCircuitConfig sets the circuit breaker configuration.
func WithCircuitConfig(c map[string]any) AgentOption {
	return func(r *AgentRecord) { r.CircuitConfig = c }
}

// ── AgentRegistry ──────────────────────────────────────────────────────────

const customerIndexPrefix = "_idx_customer."

// AgentRegistry tracks agent lifecycle in a KV store.
//
// Keys:
//
//	{agent_id}                      → AgentRecord JSON
//	_idx_customer.{customer_id}     → agent_id (reverse index)
type AgentRegistry struct {
	kv KVStore
}

// NewAgentRegistry creates a new AgentRegistry backed by the given KVStore.
func NewAgentRegistry(kv KVStore) *AgentRegistry {
	return &AgentRegistry{kv: kv}
}

// Register creates a new agent record and a reverse customer index.
func (r *AgentRegistry) Register(agentID, customerID string, opts ...AgentOption) (*AgentRecord, error) {
	now := float64(time.Now().Unix())
	rec := &AgentRecord{
		AgentID:    agentID,
		CustomerID: customerID,
		Status:     AgentUnknown,
		MemoryMB:   256,
		VCPUs:      1,
		CreatedAt:  now,
		AgentType:  "vmagent",
	}
	for _, opt := range opts {
		opt(rec)
	}

	data, err := rec.ToJSON()
	if err != nil {
		return nil, fmt.Errorf("marshal agent record: %w", err)
	}
	if _, err := r.kv.Put(agentID, data); err != nil {
		return nil, fmt.Errorf("put agent record: %w", err)
	}

	// Reverse index: customer_id → agent_id
	idxKey := customerIndexPrefix + customerID
	if _, err := r.kv.Put(idxKey, []byte(agentID)); err != nil {
		return nil, fmt.Errorf("put customer index: %w", err)
	}

	return rec, nil
}

// Get retrieves an agent record by ID. Returns (nil, nil) when not found.
func (r *AgentRegistry) Get(agentID string) (*AgentRecord, error) {
	data, err := r.kv.Get(agentID)
	if errors.Is(err, ErrKeyNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return AgentRecordFromJSON(data)
}

// Update applies partial updates to an existing agent record.
func (r *AgentRegistry) Update(agentID string, updates map[string]any) (*AgentRecord, error) {
	rec, err := r.Get(agentID)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, fmt.Errorf("agent %s not found", agentID)
	}

	// Round-trip through JSON to apply partial updates.
	raw, err := rec.ToJSON()
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	for k, v := range updates {
		m[k] = v
	}
	merged, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	updated, err := AgentRecordFromJSON(merged)
	if err != nil {
		return nil, err
	}

	data, err := updated.ToJSON()
	if err != nil {
		return nil, err
	}
	if _, err := r.kv.Put(agentID, data); err != nil {
		return nil, err
	}
	return updated, nil
}

// FindByCustomer looks up an agent by customer ID using the reverse index.
func (r *AgentRegistry) FindByCustomer(customerID string) (*AgentRecord, error) {
	idxKey := customerIndexPrefix + customerID
	data, err := r.kv.Get(idxKey)
	if errors.Is(err, ErrKeyNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return r.Get(string(data))
}

// ListAll returns all agent records, skipping internal index keys.
func (r *AgentRegistry) ListAll() ([]*AgentRecord, error) {
	keys, err := r.kv.Keys()
	if err != nil {
		return nil, err
	}

	var records []*AgentRecord
	for _, key := range keys {
		if strings.HasPrefix(key, "_idx_") {
			continue
		}
		data, err := r.kv.Get(key)
		if err != nil {
			continue
		}
		rec, err := AgentRecordFromJSON(data)
		if err != nil {
			continue
		}
		records = append(records, rec)
	}
	return records, nil
}

// ListByStatus returns all agents with the given status.
func (r *AgentRegistry) ListByStatus(status AgentStatus) ([]*AgentRecord, error) {
	all, err := r.ListAll()
	if err != nil {
		return nil, err
	}
	var filtered []*AgentRecord
	for _, rec := range all {
		if rec.Status == status {
			filtered = append(filtered, rec)
		}
	}
	return filtered, nil
}

// Delete removes an agent record and its reverse customer index.
func (r *AgentRegistry) Delete(agentID string) error {
	// Look up the record first so we can clean up the reverse index.
	rec, err := r.Get(agentID)
	if err != nil {
		return err
	}
	if rec != nil {
		idxKey := customerIndexPrefix + rec.CustomerID
		_ = r.kv.Delete(idxKey) // best-effort
	}
	_ = r.kv.Delete(agentID) // best-effort
	return nil
}
