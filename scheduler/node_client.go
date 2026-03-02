package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// VMResult holds the result of a CreateVM or Restore operation.
type VMResult struct {
	VMID       string `json:"vm_id"`
	ControlURL string `json:"control_url"`
}

// SnapshotResult holds the result of a Snapshot operation.
type SnapshotResult struct {
	SnapshotID string `json:"snapshot_id"`
	SizeBytes  int64  `json:"size_bytes"`
}

// NodeOperator abstracts VM operations (NATS RPC or local).
type NodeOperator interface {
	CreateVM(ctx context.Context, hostID, agentID, customerID string, memoryMB, vcpus int, agentType string, circuitConfig map[string]any) (*VMResult, error)
	Snapshot(ctx context.Context, hostID, vmID, agentID string) (*SnapshotResult, error)
	Restore(ctx context.Context, hostID, snapshotID, agentID string, agentType string, circuitConfig map[string]any) (*VMResult, error)
	Destroy(ctx context.Context, hostID, vmID string) error
}

// ── NodeClient ─────────────────────────────────────────────────────────────

// nodeRequest is the envelope sent to node workers.
type nodeRequest struct {
	Command string         `json:"command"`
	Params  map[string]any `json:"params"`
}

// nodeResponse is the envelope received from node workers.
type nodeResponse struct {
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// NodeClient sends commands to node workers via NATS request/reply.
type NodeClient struct {
	nc      *NATSClient
	timeout time.Duration
}

// NewNodeClient creates a NodeClient that will use the given NATSClient
// for request/reply RPC to node workers.
func NewNodeClient(nc *NATSClient, timeout time.Duration) *NodeClient {
	return &NodeClient{nc: nc, timeout: timeout}
}

// request sends a command envelope to the specified host and returns the
// raw result payload.
func (c *NodeClient) request(ctx context.Context, hostID, command string, params map[string]any) (json.RawMessage, error) {
	subject := c.nc.config.NodeCommandsSubjectFor(hostID)
	envelope := nodeRequest{Command: command, Params: params}

	data, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	// Apply timeout from context or default.
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	msg, err := c.nc.Conn().RequestWithContext(reqCtx, subject, data)
	if err != nil {
		return nil, fmt.Errorf("NATS request to %s: %w", subject, err)
	}

	var resp nodeResponse
	if err := json.Unmarshal(msg.Data, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}

	if !resp.Success {
		errMsg := resp.Error
		if errMsg == "" {
			errMsg = "Unknown worker error"
		}
		return nil, fmt.Errorf("Node %s command '%s' failed: %s", hostID, command, errMsg)
	}

	return resp.Result, nil
}

// CreateVM creates a VM on the target host.
func (c *NodeClient) CreateVM(ctx context.Context, hostID, agentID, customerID string, memoryMB, vcpus int, agentType string, circuitConfig map[string]any) (*VMResult, error) {
	params := map[string]any{
		"agent_id":    agentID,
		"customer_id": customerID,
		"memory_mb":   memoryMB,
		"vcpus":       vcpus,
		"agent_type":  agentType,
	}
	if circuitConfig != nil {
		params["circuit_config"] = circuitConfig
	}

	raw, err := c.request(ctx, hostID, "create_vm", params)
	if err != nil {
		return nil, err
	}

	var result VMResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("unmarshal VMResult: %w", err)
	}
	return &result, nil
}

// Snapshot snapshots a VM and uploads to S3.
func (c *NodeClient) Snapshot(ctx context.Context, hostID, vmID, agentID string) (*SnapshotResult, error) {
	params := map[string]any{
		"vm_id":    vmID,
		"agent_id": agentID,
	}

	raw, err := c.request(ctx, hostID, "snapshot", params)
	if err != nil {
		return nil, err
	}

	var result SnapshotResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("unmarshal SnapshotResult: %w", err)
	}
	return &result, nil
}

// Restore downloads a snapshot from S3 and restores a VM.
func (c *NodeClient) Restore(ctx context.Context, hostID, snapshotID, agentID string, agentType string, circuitConfig map[string]any) (*VMResult, error) {
	params := map[string]any{
		"snapshot_id": snapshotID,
		"agent_id":    agentID,
		"agent_type":  agentType,
	}
	if circuitConfig != nil {
		params["circuit_config"] = circuitConfig
	}

	raw, err := c.request(ctx, hostID, "restore", params)
	if err != nil {
		return nil, err
	}

	var result VMResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("unmarshal VMResult: %w", err)
	}
	return &result, nil
}

// Destroy destroys a VM on the target host.
func (c *NodeClient) Destroy(ctx context.Context, hostID, vmID string) error {
	params := map[string]any{
		"vm_id": vmID,
	}

	_, err := c.request(ctx, hostID, "destroy", params)
	return err
}
