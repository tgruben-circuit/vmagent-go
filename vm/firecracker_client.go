package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// FirecrackerAPIError represents an error from the Firecracker REST API.
type FirecrackerAPIError struct {
	Status int
	Reason string
	Body   string
}

func (e *FirecrackerAPIError) Error() string {
	return fmt.Sprintf("Firecracker API error %d %s: %s", e.Status, e.Reason, e.Body)
}

// FirecrackerClient communicates with a Firecracker instance via its Unix socket REST API.
type FirecrackerClient struct {
	socketPath string
	timeout    time.Duration
	httpClient *http.Client
}

// NewFirecrackerClient creates a new client that talks to Firecracker over the
// given Unix domain socket.
func NewFirecrackerClient(socketPath string, timeout time.Duration) *FirecrackerClient {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	httpClient := &http.Client{Transport: transport, Timeout: timeout}
	return &FirecrackerClient{
		socketPath: socketPath,
		timeout:    timeout,
		httpClient: httpClient,
	}
}

// request sends an HTTP request to the Firecracker API and returns the parsed
// JSON response body (if any).
func (c *FirecrackerClient) request(method, path string, body any) (map[string]any, error) {
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequest(method, "http://localhost"+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode >= 300 {
		return nil, &FirecrackerAPIError{
			Status: resp.StatusCode,
			Reason: resp.Status,
			Body:   string(raw),
		}
	}

	if len(raw) == 0 {
		return map[string]any{}, nil
	}

	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}
	return result, nil
}

// ── Boot Configuration ──────────────────────────────────────

// SetBootSource configures the kernel and boot arguments (PUT /boot-source).
func (c *FirecrackerClient) SetBootSource(kernelPath, bootArgs string) error {
	_, err := c.request("PUT", "/boot-source", map[string]any{
		"kernel_image_path": kernelPath,
		"boot_args":         bootArgs,
	})
	return err
}

// SetMachineConfig sets vCPU count and memory (PUT /machine-config).
func (c *FirecrackerClient) SetMachineConfig(vcpus, memMB int) error {
	_, err := c.request("PUT", "/machine-config", map[string]any{
		"vcpu_count":   vcpus,
		"mem_size_mib": memMB,
	})
	return err
}

// ── Drives ──────────────────────────────────────────────────

// AddDrive attaches a block device (PUT /drives/{id}).
func (c *FirecrackerClient) AddDrive(id, path string, isRoot, isReadOnly bool) error {
	_, err := c.request("PUT", "/drives/"+id, map[string]any{
		"drive_id":       id,
		"path_on_host":   path,
		"is_root_device": isRoot,
		"is_read_only":   isReadOnly,
	})
	return err
}

// ── Networking ──────────────────────────────────────────────

// AddNetworkInterface attaches a TAP device (PUT /network-interfaces/{id}).
func (c *FirecrackerClient) AddNetworkInterface(id, hostDev, guestMAC string) error {
	body := map[string]any{
		"iface_id":      id,
		"host_dev_name": hostDev,
	}
	if guestMAC != "" {
		body["guest_mac"] = guestMAC
	}
	_, err := c.request("PUT", "/network-interfaces/"+id, body)
	return err
}

// ── Vsock ───────────────────────────────────────────────────

// SetVsock configures the virtio-vsock device (PUT /vsock).
func (c *FirecrackerClient) SetVsock(guestCID int, udsPath string) error {
	_, err := c.request("PUT", "/vsock", map[string]any{
		"guest_cid": guestCID,
		"uds_path":  udsPath,
	})
	return err
}

// ── VM Actions ──────────────────────────────────────────────

// Start starts the VM (PUT /actions with InstanceStart).
func (c *FirecrackerClient) Start() error {
	_, err := c.request("PUT", "/actions", map[string]any{
		"action_type": "InstanceStart",
	})
	return err
}

// SendCtrlAltDel sends Ctrl+Alt+Del to the guest (PUT /actions).
func (c *FirecrackerClient) SendCtrlAltDel() error {
	_, err := c.request("PUT", "/actions", map[string]any{
		"action_type": "SendCtrlAltDel",
	})
	return err
}

// ── VM State ────────────────────────────────────────────────

// Pause pauses the VM (PATCH /vm).
func (c *FirecrackerClient) Pause() error {
	_, err := c.request("PATCH", "/vm", map[string]any{
		"state": "Paused",
	})
	return err
}

// Resume resumes the VM (PATCH /vm).
func (c *FirecrackerClient) Resume() error {
	_, err := c.request("PATCH", "/vm", map[string]any{
		"state": "Resumed",
	})
	return err
}

// ── Snapshots ───────────────────────────────────────────────

// CreateSnapshot creates a full VM snapshot (PUT /snapshot/create).
func (c *FirecrackerClient) CreateSnapshot(snapshotPath, memFilePath string) error {
	_, err := c.request("PUT", "/snapshot/create", map[string]any{
		"snapshot_type": "Full",
		"snapshot_path": snapshotPath,
		"mem_file_path": memFilePath,
	})
	return err
}

// LoadSnapshot restores a VM from snapshot (PUT /snapshot/load).
func (c *FirecrackerClient) LoadSnapshot(snapshotPath, memFilePath string, resumeVM bool) error {
	_, err := c.request("PUT", "/snapshot/load", map[string]any{
		"snapshot_path": snapshotPath,
		"mem_file_path": memFilePath,
		"resume_vm":     resumeVM,
	})
	return err
}

// ── Instance Info ───────────────────────────────────────────

// GetInstanceInfo retrieves instance information (GET /).
func (c *FirecrackerClient) GetInstanceInfo() (map[string]any, error) {
	return c.request("GET", "/", nil)
}

// ── Readiness ───────────────────────────────────────────────

// WaitReady polls the API socket until Firecracker is responsive.
// It retries up to 20 times with 500ms between retries.
func (c *FirecrackerClient) WaitReady(ctx context.Context) error {
	const (
		retries = 20
		delay   = 500 * time.Millisecond
	)

	var lastErr error
	for attempt := 0; attempt < retries; attempt++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		_, err := c.GetInstanceInfo()
		if err == nil {
			return nil
		}
		lastErr = err

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}

	return fmt.Errorf("Firecracker API not ready after %.1fs (socket: %s): %w",
		float64(retries)*delay.Seconds(), c.socketPath, lastErr)
}
