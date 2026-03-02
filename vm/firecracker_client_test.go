package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// mockServer records incoming requests and returns configurable responses.
type mockServer struct {
	mu       sync.Mutex
	requests []recordedRequest
	// handler lets individual tests configure behaviour.
	handler func(w http.ResponseWriter, r *http.Request)
}

type recordedRequest struct {
	Method string
	Path   string
	Body   map[string]any
}

func (m *mockServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
	}

	m.mu.Lock()
	m.requests = append(m.requests, recordedRequest{
		Method: r.Method,
		Path:   r.URL.Path,
		Body:   body,
	})
	m.mu.Unlock()

	if m.handler != nil {
		m.handler(w, r)
		return
	}
	// default: 204 No Content
	w.WriteHeader(http.StatusNoContent)
}

func (m *mockServer) lastRequest() recordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.requests) == 0 {
		return recordedRequest{}
	}
	return m.requests[len(m.requests)-1]
}

func (m *mockServer) requestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

// startMockServer creates a Unix socket mock server and returns the client + mock.
func startMockServer(t *testing.T) (*FirecrackerClient, *mockServer) {
	t.Helper()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "firecracker.sock")

	mock := &mockServer{}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	server := &http.Server{Handler: mock}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })

	client := NewFirecrackerClient(sockPath, 5*time.Second)
	return client, mock
}

// --------------- Tests ---------------

func TestSetBootSource(t *testing.T) {
	client, mock := startMockServer(t)

	err := client.SetBootSource("/path/to/vmlinux", "console=ttyS0")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "PUT" || req.Path != "/boot-source" {
		t.Fatalf("expected PUT /boot-source, got %s %s", req.Method, req.Path)
	}
	if req.Body["kernel_image_path"] != "/path/to/vmlinux" {
		t.Errorf("kernel_image_path = %v", req.Body["kernel_image_path"])
	}
	if req.Body["boot_args"] != "console=ttyS0" {
		t.Errorf("boot_args = %v", req.Body["boot_args"])
	}
}

func TestSetMachineConfig(t *testing.T) {
	client, mock := startMockServer(t)

	err := client.SetMachineConfig(2, 512)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "PUT" || req.Path != "/machine-config" {
		t.Fatalf("expected PUT /machine-config, got %s %s", req.Method, req.Path)
	}
	if int(req.Body["vcpu_count"].(float64)) != 2 {
		t.Errorf("vcpu_count = %v", req.Body["vcpu_count"])
	}
	if int(req.Body["mem_size_mib"].(float64)) != 512 {
		t.Errorf("mem_size_mib = %v", req.Body["mem_size_mib"])
	}
}

func TestAddDrive(t *testing.T) {
	client, mock := startMockServer(t)

	err := client.AddDrive("rootfs", "/path/to/rootfs.ext4", true, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "PUT" || req.Path != "/drives/rootfs" {
		t.Fatalf("expected PUT /drives/rootfs, got %s %s", req.Method, req.Path)
	}
	if req.Body["drive_id"] != "rootfs" {
		t.Errorf("drive_id = %v", req.Body["drive_id"])
	}
	if req.Body["path_on_host"] != "/path/to/rootfs.ext4" {
		t.Errorf("path_on_host = %v", req.Body["path_on_host"])
	}
	if req.Body["is_root_device"] != true {
		t.Errorf("is_root_device = %v", req.Body["is_root_device"])
	}
	if req.Body["is_read_only"] != false {
		t.Errorf("is_read_only = %v", req.Body["is_read_only"])
	}
}

func TestAddNetworkInterface(t *testing.T) {
	t.Run("with_guest_mac", func(t *testing.T) {
		client, mock := startMockServer(t)

		err := client.AddNetworkInterface("eth0", "tap0", "AA:BB:CC:DD:EE:FF")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		req := mock.lastRequest()
		if req.Method != "PUT" || req.Path != "/network-interfaces/eth0" {
			t.Fatalf("expected PUT /network-interfaces/eth0, got %s %s", req.Method, req.Path)
		}
		if req.Body["iface_id"] != "eth0" {
			t.Errorf("iface_id = %v", req.Body["iface_id"])
		}
		if req.Body["host_dev_name"] != "tap0" {
			t.Errorf("host_dev_name = %v", req.Body["host_dev_name"])
		}
		if req.Body["guest_mac"] != "AA:BB:CC:DD:EE:FF" {
			t.Errorf("guest_mac = %v", req.Body["guest_mac"])
		}
	})

	t.Run("without_guest_mac", func(t *testing.T) {
		client, mock := startMockServer(t)

		err := client.AddNetworkInterface("eth0", "tap0", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		req := mock.lastRequest()
		if _, ok := req.Body["guest_mac"]; ok {
			t.Errorf("guest_mac should not be present when empty, got %v", req.Body["guest_mac"])
		}
	})
}

func TestSetVsock(t *testing.T) {
	client, mock := startMockServer(t)

	err := client.SetVsock(3, "/tmp/vsock.uds")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "PUT" || req.Path != "/vsock" {
		t.Fatalf("expected PUT /vsock, got %s %s", req.Method, req.Path)
	}
	if int(req.Body["guest_cid"].(float64)) != 3 {
		t.Errorf("guest_cid = %v", req.Body["guest_cid"])
	}
	if req.Body["uds_path"] != "/tmp/vsock.uds" {
		t.Errorf("uds_path = %v", req.Body["uds_path"])
	}
}

func TestStart(t *testing.T) {
	client, mock := startMockServer(t)

	err := client.Start()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "PUT" || req.Path != "/actions" {
		t.Fatalf("expected PUT /actions, got %s %s", req.Method, req.Path)
	}
	if req.Body["action_type"] != "InstanceStart" {
		t.Errorf("action_type = %v", req.Body["action_type"])
	}
}

func TestPause(t *testing.T) {
	client, mock := startMockServer(t)

	err := client.Pause()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "PATCH" || req.Path != "/vm" {
		t.Fatalf("expected PATCH /vm, got %s %s", req.Method, req.Path)
	}
	if req.Body["state"] != "Paused" {
		t.Errorf("state = %v", req.Body["state"])
	}
}

func TestResume(t *testing.T) {
	client, mock := startMockServer(t)

	err := client.Resume()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "PATCH" || req.Path != "/vm" {
		t.Fatalf("expected PATCH /vm, got %s %s", req.Method, req.Path)
	}
	if req.Body["state"] != "Resumed" {
		t.Errorf("state = %v", req.Body["state"])
	}
}

func TestCreateSnapshot(t *testing.T) {
	client, mock := startMockServer(t)

	err := client.CreateSnapshot("/snap/state", "/snap/mem")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "PUT" || req.Path != "/snapshot/create" {
		t.Fatalf("expected PUT /snapshot/create, got %s %s", req.Method, req.Path)
	}
	if req.Body["snapshot_type"] != "Full" {
		t.Errorf("snapshot_type = %v", req.Body["snapshot_type"])
	}
	if req.Body["snapshot_path"] != "/snap/state" {
		t.Errorf("snapshot_path = %v", req.Body["snapshot_path"])
	}
	if req.Body["mem_file_path"] != "/snap/mem" {
		t.Errorf("mem_file_path = %v", req.Body["mem_file_path"])
	}
}

func TestLoadSnapshot(t *testing.T) {
	client, mock := startMockServer(t)

	err := client.LoadSnapshot("/snap/state", "/snap/mem", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "PUT" || req.Path != "/snapshot/load" {
		t.Fatalf("expected PUT /snapshot/load, got %s %s", req.Method, req.Path)
	}
	if req.Body["snapshot_path"] != "/snap/state" {
		t.Errorf("snapshot_path = %v", req.Body["snapshot_path"])
	}
	if req.Body["mem_file_path"] != "/snap/mem" {
		t.Errorf("mem_file_path = %v", req.Body["mem_file_path"])
	}
	if req.Body["resume_vm"] != true {
		t.Errorf("resume_vm = %v", req.Body["resume_vm"])
	}
}

func TestGetInstanceInfo(t *testing.T) {
	client, mock := startMockServer(t)

	mock.handler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"i-abc","state":"Not started"}`))
	}

	info, err := client.GetInstanceInfo()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := mock.lastRequest()
	if req.Method != "GET" || req.Path != "/" {
		t.Fatalf("expected GET /, got %s %s", req.Method, req.Path)
	}
	if info["id"] != "i-abc" {
		t.Errorf("id = %v", info["id"])
	}
	if info["state"] != "Not started" {
		t.Errorf("state = %v", info["state"])
	}
}

func TestWaitReady(t *testing.T) {
	client, mock := startMockServer(t)

	var callCount int
	var mu sync.Mutex
	mock.handler = func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		callCount++
		c := callCount
		mu.Unlock()

		if c <= 2 {
			// Simulate not-ready by returning 500.
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"not ready"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"state":"Not started"}`))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	err := client.WaitReady(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should have made 3 calls (2 failures + 1 success).
	if mock.requestCount() != 3 {
		t.Errorf("expected 3 requests, got %d", mock.requestCount())
	}
}

func TestAPIError(t *testing.T) {
	client, mock := startMockServer(t)

	mock.handler = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"fault_message":"Invalid request"}`))
	}

	err := client.Start()
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	apiErr, ok := err.(*FirecrackerAPIError)
	if !ok {
		t.Fatalf("expected *FirecrackerAPIError, got %T: %v", err, err)
	}
	if apiErr.Status != 400 {
		t.Errorf("status = %d, want 400", apiErr.Status)
	}
	if apiErr.Body == "" {
		t.Error("body should not be empty")
	}

	// Error() should include useful information.
	errStr := apiErr.Error()
	if errStr == "" {
		t.Error("Error() should return non-empty string")
	}
	fmt.Println("API error string:", errStr)
}
