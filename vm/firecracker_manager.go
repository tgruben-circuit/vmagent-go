package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// FirecrackerVMManager manages real Firecracker microVM lifecycle.
//
// It launches Firecracker processes, configures VMs via the REST API
// over Unix sockets, and manages snapshot/restore using Firecracker's
// native snapshot mechanism.
//
// Requires: Linux with KVM, Firecracker binary, kernel image, rootfs.
type FirecrackerVMManager struct {
	baseDir     string
	snapshotDir string
	config      *FirecrackerConfig
	hostID      string

	vms       map[string]*VMInfo
	snapshots map[string]*Snapshot

	fcProcesses       map[string]*exec.Cmd
	fcClients         map[string]*FirecrackerClient
	jailedSocketPaths map[string]string

	// GuestConfigFiles are injected into the state drive at VM creation.
	// Map of filename → content (e.g. "config.env" → "LLM_MODE=ollama\n").
	GuestConfigFiles map[string]string

	nextCID int
	mu            sync.Mutex
}

// NewFirecrackerVMManager creates a new FirecrackerVMManager.
func NewFirecrackerVMManager(baseDir, snapshotDir string, config *FirecrackerConfig) (*FirecrackerVMManager, error) {
	if baseDir == "" {
		baseDir = "/tmp/agent-vms"
	}
	if snapshotDir == "" {
		snapshotDir = "/tmp/agent-snapshots"
	}
	if config == nil {
		config = DefaultFirecrackerConfig()
	}

	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return nil, fmt.Errorf("create base dir: %w", err)
	}
	if err := os.MkdirAll(snapshotDir, 0o755); err != nil {
		return nil, fmt.Errorf("create snapshot dir: %w", err)
	}

	return &FirecrackerVMManager{
		baseDir:           baseDir,
		snapshotDir:       snapshotDir,
		config:            config,
		hostID:            fmt.Sprintf("host-%d", os.Getpid()),
		vms:               make(map[string]*VMInfo),
		snapshots:         make(map[string]*Snapshot),
		fcProcesses:       make(map[string]*exec.Cmd),
		fcClients:         make(map[string]*FirecrackerClient),
		jailedSocketPaths: make(map[string]string),
		nextCID:           config.VsockCIDBase,
	}, nil
}

// ── Secret Injection ────────────────────────────────────────────

// injectSecrets writes secrets into {vmDir}/secrets/ for the guest to read.
// Sources (in order): optional JSON config file, env vars, explicit dict.
// The secrets directory is NOT included in snapshots.
func (m *FirecrackerVMManager) injectSecrets(vmDir string, secrets map[string]string) {
	secretsDir := filepath.Join(vmDir, "secrets")
	_ = os.MkdirAll(secretsDir, 0o755)

	merged := make(map[string]string)

	// From optional JSON config file
	if m.config.SecretsConfigPath != "" {
		data, err := os.ReadFile(m.config.SecretsConfigPath)
		if err == nil {
			var fileCfg map[string]string
			if json.Unmarshal(data, &fileCfg) == nil {
				for k, v := range fileCfg {
					merged[k] = v
				}
			}
		}
	}

	// From environment variables
	envKeys := []struct {
		envKey  string
		fileKey string
	}{
		{"ANTHROPIC_API_KEY", "anthropic_api_key"},
		{"AWS_ACCESS_KEY_ID", "aws_access_key_id"},
		{"AWS_SECRET_ACCESS_KEY", "aws_secret_access_key"},
		{"AWS_SESSION_TOKEN", "aws_session_token"},
	}
	for _, ek := range envKeys {
		val := os.Getenv(ek.envKey)
		if val != "" {
			merged[ek.fileKey] = val
		}
	}

	// From explicit dict (overrides all)
	for k, v := range secrets {
		merged[k] = v
	}

	for key, value := range merged {
		path := filepath.Join(secretsDir, key)
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			slog.Warn("failed to write secret", "key", key, "err", err)
		}
	}

	if len(merged) > 0 {
		slog.Info("injected secrets", "count", len(merged), "dir", secretsDir)
	}
}

// ── VM Lifecycle ────────────────────────────────────────────────

// CreateVM creates and starts a real Firecracker microVM.
//
// Steps:
//  1. Create VM directory
//  2. Prepare state drive (truncate + mkfs.ext4)
//  3. Copy rootfs (writable per-VM copy)
//  4. Inject secrets
//  5. Launch Firecracker process
//  6. Configure via API (boot-source, machine-config, drives, net, vsock)
//  7. Attach shared data drive if enabled
//  8. Start VM
//  9. Wait for guest agent health check
func (m *FirecrackerVMManager) CreateVM(agentID, customerID string, memoryMB, vcpus int) (*VMInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	vmID := fmt.Sprintf("vm-%s-%d", agentID, nextID())
	vmDir := filepath.Join(m.baseDir, vmID)
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return nil, fmt.Errorf("create VM dir: %w", err)
	}

	vm := &VMInfo{
		VMID:       vmID,
		AgentID:    agentID,
		CustomerID: customerID,
		State:      VMCreating,
		HostID:     m.hostID,
		CreatedAt:  float64(time.Now().Unix()),
		MemoryMB:   memoryMB,
		VCPUs:      vcpus,
	}

	cleanup := func() {
		delete(m.vms, vmID)
		if proc, ok := m.fcProcesses[vmID]; ok {
			_ = proc.Process.Kill()
			delete(m.fcProcesses, vmID)
		}
		delete(m.fcClients, vmID)
		delete(m.jailedSocketPaths, vmID)
		_ = os.RemoveAll(vmDir)
	}

	// 1. Prepare state drive
	stateDrive, err := m.prepareStateDrive(vmDir)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("prepare state drive: %w", err)
	}

	// 2. Copy rootfs
	rootfs := filepath.Join(vmDir, "rootfs.ext4")
	if err := copyFileByPath(m.config.RootfsPath, rootfs); err != nil {
		cleanup()
		return nil, fmt.Errorf("copy rootfs: %w", err)
	}

	// 3. Inject secrets
	m.injectSecrets(vmDir, nil)

	// 4. Launch Firecracker process
	socketPath := filepath.Join(vmDir, "firecracker.sock")
	process, err := m.launchFirecracker(socketPath, vmID)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("launch firecracker: %w", err)
	}
	vm.PID = process.Process.Pid
	m.fcProcesses[vmID] = process

	// 5. Wait for API socket and create client
	actualSocket := m.getJailedSocketPath(vmID)
	timeout := time.Duration(m.config.APIReadyTimeoutSeconds * float64(time.Second))
	client := NewFirecrackerClient(actualSocket, timeout)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := client.WaitReady(ctx); err != nil {
		cleanup()
		return nil, fmt.Errorf("wait for API ready: %w", err)
	}
	m.fcClients[vmID] = client

	// 6. Configure VM via API
	if err := client.SetBootSource(m.config.KernelImagePath, m.config.BootArgs); err != nil {
		cleanup()
		return nil, fmt.Errorf("set boot source: %w", err)
	}
	if err := client.SetMachineConfig(vcpus, memoryMB); err != nil {
		cleanup()
		return nil, fmt.Errorf("set machine config: %w", err)
	}
	if err := client.AddDrive("rootfs", rootfs, true, false); err != nil {
		cleanup()
		return nil, fmt.Errorf("add rootfs drive: %w", err)
	}
	if err := client.AddDrive("state", stateDrive, false, false); err != nil {
		cleanup()
		return nil, fmt.Errorf("add state drive: %w", err)
	}

	// 7. Shared data drive (org-level, read-only)
	if m.config.SharedDataEnabled && m.config.SharedDataImagePath != "" {
		if _, statErr := os.Stat(m.config.SharedDataImagePath); statErr == nil {
			sharedDst := filepath.Join(vmDir, "shared.ext4")
			if linkErr := os.Link(m.config.SharedDataImagePath, sharedDst); linkErr != nil {
				_ = copyFileByPath(m.config.SharedDataImagePath, sharedDst)
			}
			if err := client.AddDrive(m.config.SharedDataDriveID, sharedDst, false, true); err != nil {
				cleanup()
				return nil, fmt.Errorf("add shared data drive: %w", err)
			}
		}
	}

	// 8. Networking
	if m.config.NetworkEnabled {
		tapName, err := m.setupTAPDevice(vmID)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("setup TAP device: %w", err)
		}
		if err := client.AddNetworkInterface("eth0", tapName, ""); err != nil {
			cleanup()
			return nil, fmt.Errorf("add network interface: %w", err)
		}
	}

	// 9. Vsock
	var vsockCID int
	if m.config.VsockEnabled {
		vsockCID = m.nextVsockCID()
		vsockUDS := filepath.Join(vmDir, "vsock.sock")
		if err := client.SetVsock(vsockCID, vsockUDS); err != nil {
			cleanup()
			return nil, fmt.Errorf("set vsock: %w", err)
		}
	}

	// 10. Start the VM
	if err := client.Start(); err != nil {
		cleanup()
		return nil, fmt.Errorf("start VM: %w", err)
	}
	slog.Info("VM started", "vm_id", vmID, "pid", process.Process.Pid)

	// Register VM before health check (GetControlURL needs it)
	m.vms[vmID] = vm

	// 11. Wait for guest agent health check
	if err := m.waitForAgentHealth(vmID, vsockCID); err != nil {
		cleanup()
		return nil, fmt.Errorf("agent health check: %w", err)
	}

	vm.State = VMRunning

	slog.Info("created VM",
		"vm_id", vmID,
		"agent_id", agentID,
		"memory_mb", memoryMB,
		"vcpus", vcpus,
		"pid", process.Process.Pid,
	)
	return vm, nil
}

// GetStateDBPath returns the host-side path to the state drive image.
// Note: This is an ext4 image, not directly openable as SQLite while
// the VM is running. Use GetControlURL to interact with the agent via HTTP.
func (m *FirecrackerVMManager) GetStateDBPath(vmID string) string {
	return filepath.Join(m.baseDir, vmID, "state.ext4")
}

// GetControlURL returns the URL to reach the guest's ControlServer.
// Returns a vsock socket path or TCP address depending on config.ControlMode.
func (m *FirecrackerVMManager) GetControlURL(vmID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	_, ok := m.vms[vmID]
	if !ok {
		return "", fmt.Errorf("VM %s not found", vmID)
	}

	if m.config.ControlMode == "vsock" {
		return filepath.Join(m.baseDir, vmID, "vsock.sock"), nil
	}
	// TCP over TAP — guest is assumed to have a known IP
	return fmt.Sprintf("http://172.16.0.2:%d", m.config.GuestControlPort), nil
}

// getControlURLLocked is the same as GetControlURL but assumes the lock is held.
func (m *FirecrackerVMManager) getControlURLLocked(vmID string) string {
	if m.config.ControlMode == "vsock" {
		return filepath.Join(m.baseDir, vmID, "vsock.sock")
	}
	return fmt.Sprintf("http://172.16.0.2:%d", m.config.GuestControlPort)
}

// ── Snapshot ────────────────────────────────────────────────────

// CreateSnapshot snapshots a running Firecracker VM to a local directory.
// The caller is responsible for uploading the snapshot to durable storage
// (e.g. S3) via a SnapshotStore.
//
// Steps:
//  1. Pause VM via API
//  2. Create snapshot via API (vmstate.bin + memory.bin)
//  3. Copy state drive image
//  4. Copy rootfs
//  5. Write metadata
func (m *FirecrackerVMManager) CreateSnapshot(vmID string) (*Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	vm, ok := m.vms[vmID]
	if !ok {
		return nil, fmt.Errorf("VM %s not found", vmID)
	}
	if vm.State != VMRunning && vm.State != VMPaused {
		return nil, fmt.Errorf("VM %s is in state %s, cannot snapshot", vmID, vm.State)
	}

	client, ok := m.fcClients[vmID]
	if !ok {
		return nil, fmt.Errorf("no API client for VM %s", vmID)
	}

	prevState := vm.State
	vm.State = VMSnapshotting

	snapshotID := fmt.Sprintf("snap-%s-%d", vm.AgentID, nextID())
	snapDir := filepath.Join(m.snapshotDir, snapshotID)
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		vm.State = prevState
		return nil, fmt.Errorf("create snapshot dir: %w", err)
	}

	pausedByUs := false

	// 1. Pause VM (if not already paused)
	if prevState != VMPaused {
		if err := client.Pause(); err != nil {
			vm.State = prevState
			return nil, fmt.Errorf("pause VM: %w", err)
		}
		pausedByUs = true
		slog.Info("paused VM for snapshot", "vm_id", vmID)
	}

	// On error after pausing, try to resume
	handleErr := func(err error) (*Snapshot, error) {
		if pausedByUs {
			if resumeErr := client.Resume(); resumeErr != nil {
				slog.Error("failed to resume VM after snapshot failure",
					"vm_id", vmID, "err", resumeErr)
			} else {
				vm.State = VMRunning
				slog.Info("resumed VM after snapshot failure", "vm_id", vmID)
			}
		}
		return nil, err
	}

	// 2. Create snapshot via Firecracker API
	vmstatePath := filepath.Join(snapDir, "vmstate.bin")
	memoryPath := filepath.Join(snapDir, "memory.bin")
	if err := client.CreateSnapshot(vmstatePath, memoryPath); err != nil {
		return handleErr(fmt.Errorf("create snapshot via API: %w", err))
	}

	// 3. Copy state drive
	stateSrc := filepath.Join(m.baseDir, vmID, "state.ext4")
	stateDst := filepath.Join(snapDir, "state.ext4")
	_ = copyFileIfExists(stateSrc, stateDst)

	// 4. Copy rootfs
	rootfsSrc := filepath.Join(m.baseDir, vmID, "rootfs.ext4")
	rootfsDst := filepath.Join(snapDir, "rootfs.ext4")
	_ = copyFileIfExists(rootfsSrc, rootfsDst)

	// 5. Metadata — include original drive paths so restore can create symlinks
	vmDir := filepath.Join(m.baseDir, vmID)
	now := float64(time.Now().Unix())
	metadata := map[string]any{
		"snapshot_id":       snapshotID,
		"agent_id":          vm.AgentID,
		"customer_id":       vm.CustomerID,
		"source_vm_id":      vmID,
		"source_host_id":    vm.HostID,
		"memory_mb":         vm.MemoryMB,
		"vcpus":             vm.VCPUs,
		"created_at":        now,
		"source_rootfs_path": filepath.Join(vmDir, "rootfs.ext4"),
		"source_state_path":  filepath.Join(vmDir, "state.ext4"),
		"source_vm_dir":      vmDir,
		"tap_device_name":    m.config.TapDeviceName,
	}
	metaJSON, _ := json.MarshalIndent(metadata, "", "  ")
	metaPath := filepath.Join(snapDir, "metadata.json")
	if err := os.WriteFile(metaPath, metaJSON, 0o644); err != nil {
		return handleErr(fmt.Errorf("write metadata: %w", err))
	}

	// Calculate total size
	var totalSize int64
	_ = filepath.WalkDir(snapDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		totalSize += info.Size()
		return nil
	})

	snapshot := &Snapshot{
		SnapshotID:  snapshotID,
		AgentID:     vm.AgentID,
		VMID:        vmID,
		StateDBPath: stateDst,
		MemoryPath:  memoryPath,
		Metadata:    metadata,
		CreatedAt:   now,
		SizeBytes:   totalSize,
	}
	m.snapshots[snapshotID] = snapshot

	vm.State = VMPaused
	vm.SnapshotPath = snapDir

	slog.Info("created snapshot",
		"snapshot_id", snapshotID,
		"vm_id", vmID,
		"size_bytes", totalSize,
	)
	return snapshot, nil
}

// ── Restore ────────────────────────────────────────────────────

// RestoreFromSnapshot restores a VM from a Firecracker snapshot.
// The caller is responsible for ensuring snapshot artifacts exist in the
// local snapshot directory (e.g. by downloading from S3 via a SnapshotStore)
// before calling this method.
//
// Steps:
//  1. Copy snapshot artifacts to new VM directory
//  2. Launch new Firecracker process
//  3. Load snapshot via API (with resume_vm=true)
//  4. Inject fresh secrets
//  5. Wait for agent health
func (m *FirecrackerVMManager) RestoreFromSnapshot(snapshotID string, targetHostID string) (*VMInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	snap, ok := m.snapshots[snapshotID]
	if !ok {
		return nil, fmt.Errorf("snapshot %s not found", snapshotID)
	}

	newHost := targetHostID
	if newHost == "" {
		newHost = m.hostID
	}

	vmID := fmt.Sprintf("vm-%s-%d", snap.AgentID, nextID())
	vmDir := filepath.Join(m.baseDir, vmID)
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return nil, fmt.Errorf("create VM dir: %w", err)
	}

	snapDir := filepath.Join(m.snapshotDir, snapshotID)

	// Verify snapshot directory exists locally (caller must ensure this).
	if _, err := os.Stat(snapDir); os.IsNotExist(err) {
		_ = os.RemoveAll(vmDir)
		return nil, fmt.Errorf(
			"snapshot %s not found locally at %s; caller must download before restoring",
			snapshotID, snapDir,
		)
	}

	// 1. Copy snapshot artifacts into new VM dir
	for _, artifact := range []string{"vmstate.bin", "memory.bin", "state.ext4", "rootfs.ext4"} {
		src := filepath.Join(snapDir, artifact)
		dst := filepath.Join(vmDir, artifact)
		_ = copyFileIfExists(src, dst)
	}

	// 2. Create symlinks from original drive paths → new locations.
	//    Firecracker's vmstate.bin records absolute drive paths from the
	//    original VM. On LoadSnapshot it reopens those exact paths.
	//    When restoring on a different host (or with a different vmID),
	//    we symlink the originals to the new copies.
	var createdSymlinks []string
	cleanupSymlinks := func() {
		for _, link := range createdSymlinks {
			_ = os.Remove(link)
		}
	}

	sourceVMDir, _ := snap.Metadata["source_vm_dir"].(string)
	if sourceVMDir != "" && sourceVMDir != vmDir {
		// Ensure the original parent dir exists for symlinking.
		if err := os.MkdirAll(sourceVMDir, 0o755); err != nil {
			slog.Warn("cannot create source vm dir for symlinks", "dir", sourceVMDir, "err", err)
		}
		for _, artifact := range []string{"rootfs.ext4", "state.ext4"} {
			origPath := filepath.Join(sourceVMDir, artifact)
			newPath := filepath.Join(vmDir, artifact)
			// Only create symlink if the original path doesn't already exist.
			if _, err := os.Lstat(origPath); os.IsNotExist(err) {
				if err := os.Symlink(newPath, origPath); err != nil {
					slog.Warn("failed to create drive symlink",
						"link", origPath, "target", newPath, "err", err)
				} else {
					createdSymlinks = append(createdSymlinks, origPath)
					slog.Info("created drive symlink for snapshot restore",
						"link", origPath, "target", newPath)
				}
			}
		}
	}

	// 3. Inject fresh secrets (never carried in snapshots)
	m.injectSecrets(vmDir, nil)

	// Re-link shared data drive from host config (org-level, not per-agent)
	if m.config.SharedDataEnabled && m.config.SharedDataImagePath != "" {
		if _, statErr := os.Stat(m.config.SharedDataImagePath); statErr == nil {
			sharedDst := filepath.Join(vmDir, "shared.ext4")
			if linkErr := os.Link(m.config.SharedDataImagePath, sharedDst); linkErr != nil {
				_ = copyFileByPath(m.config.SharedDataImagePath, sharedDst)
			}
		}
	}

	// 4. Set up TAP device for networking.
	//    The snapshot remembers the TAP device name; it must exist on this host.
	if m.config.NetworkEnabled {
		if _, err := m.setupTAPDevice(vmID); err != nil {
			cleanupSymlinks()
			_ = os.RemoveAll(vmDir)
			return nil, fmt.Errorf("setup TAP device for restore: %w", err)
		}
	}

	// 5. Launch new Firecracker process
	socketPath := filepath.Join(vmDir, "firecracker.sock")
	process, err := m.launchFirecracker(socketPath, vmID)
	if err != nil {
		cleanupSymlinks()
		if m.config.NetworkEnabled {
			m.cleanupTAPDevice(vmID)
		}
		_ = os.RemoveAll(vmDir)
		return nil, fmt.Errorf("launch firecracker: %w", err)
	}

	actualSocket := m.getJailedSocketPath(vmID)
	timeout := time.Duration(m.config.APIReadyTimeoutSeconds * float64(time.Second))
	client := NewFirecrackerClient(actualSocket, timeout)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := client.WaitReady(ctx); err != nil {
		cleanupSymlinks()
		_ = process.Process.Kill()
		if m.config.NetworkEnabled {
			m.cleanupTAPDevice(vmID)
		}
		_ = os.RemoveAll(vmDir)
		return nil, fmt.Errorf("wait for API ready: %w", err)
	}
	m.fcProcesses[vmID] = process
	m.fcClients[vmID] = client

	// 6. Load snapshot via API
	vmstatePath := filepath.Join(vmDir, "vmstate.bin")
	memoryPath := filepath.Join(vmDir, "memory.bin")
	if err := client.LoadSnapshot(vmstatePath, memoryPath, true); err != nil {
		cleanupSymlinks()
		_ = process.Process.Kill()
		delete(m.fcProcesses, vmID)
		delete(m.fcClients, vmID)
		if m.config.NetworkEnabled {
			m.cleanupTAPDevice(vmID)
		}
		_ = os.RemoveAll(vmDir)
		return nil, fmt.Errorf("load snapshot: %w", err)
	}

	// Symlinks can be cleaned up after LoadSnapshot — FC has the drives open.
	cleanupSymlinks()

	// 5. Wait for agent health
	var vsockCID int
	if m.config.VsockEnabled {
		vsockCID = m.nextVsockCID()
	}

	// Register VM before health check
	memoryMB := intFromMeta(snap.Metadata, "memory_mb", 256)
	vcpus := intFromMeta(snap.Metadata, "vcpus", 1)
	customerID, _ := snap.Metadata["customer_id"].(string)

	vm := &VMInfo{
		VMID:       vmID,
		AgentID:    snap.AgentID,
		CustomerID: customerID,
		State:      VMRestoring,
		HostID:     newHost,
		CreatedAt:  float64(time.Now().Unix()),
		MemoryMB:   memoryMB,
		VCPUs:      vcpus,
		PID:        process.Process.Pid,
	}
	m.vms[vmID] = vm

	if err := m.waitForAgentHealth(vmID, vsockCID); err != nil {
		delete(m.vms, vmID)
		_ = process.Process.Kill()
		delete(m.fcProcesses, vmID)
		delete(m.fcClients, vmID)
		if m.config.NetworkEnabled {
			m.cleanupTAPDevice(vmID)
		}
		_ = os.RemoveAll(vmDir)
		return nil, fmt.Errorf("agent health check: %w", err)
	}

	vm.State = VMRunning

	slog.Info("restored VM from snapshot",
		"vm_id", vmID,
		"snapshot_id", snapshotID,
		"host_id", newHost,
		"pid", process.Process.Pid,
	)
	return vm, nil
}

// ── Destroy ────────────────────────────────────────────────────

// DestroyVM stops and cleans up a Firecracker VM.
func (m *FirecrackerVMManager) DestroyVM(vmID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	vm, ok := m.vms[vmID]
	if !ok {
		return nil
	}

	vm.State = VMStopped

	// Try graceful shutdown via Ctrl+Alt+Del
	if client, ok := m.fcClients[vmID]; ok {
		if err := client.SendCtrlAltDel(); err != nil {
			slog.Debug("graceful shutdown failed", "vm_id", vmID, "err", err)
		} else if proc, ok := m.fcProcesses[vmID]; ok {
			// Wait up to 5s for graceful exit
			done := make(chan error, 1)
			go func() { done <- proc.Wait() }()
			select {
			case <-done:
				// Process exited gracefully
				goto cleanupDone
			case <-time.After(5 * time.Second):
			}
		}
	}

	// Terminate/kill the process
	if proc, ok := m.fcProcesses[vmID]; ok {
		if proc.Process != nil {
			_ = proc.Process.Signal(os.Interrupt)
			// Wait up to 3s for SIGTERM
			done := make(chan error, 1)
			go func() { done <- proc.Wait() }()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				_ = proc.Process.Kill()
				<-done
			}
		}
	}

cleanupDone:
	// Cleanup TAP device
	if m.config.NetworkEnabled {
		m.cleanupTAPDevice(vmID)
	}

	// Remove VM directory
	vmDir := filepath.Join(m.baseDir, vmID)
	_ = os.RemoveAll(vmDir)

	// Cleanup jailer chroot if used
	if m.config.JailerBin != "" {
		chrootDir := m.jailerChrootDir(vmID)
		_ = os.RemoveAll(chrootDir)
		delete(m.jailedSocketPaths, vmID)
	}

	// Cleanup tracking
	delete(m.fcProcesses, vmID)
	delete(m.fcClients, vmID)
	delete(m.vms, vmID)

	slog.Info("destroyed VM", "vm_id", vmID)
	return nil
}

// ── Status ──────────────────────────────────────────────────────

// ListVMs returns summary info for all tracked VMs.
func (m *FirecrackerVMManager) ListVMs() ([]map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := float64(time.Now().Unix())
	result := make([]map[string]any, 0, len(m.vms))
	for _, vm := range m.vms {
		result = append(result, map[string]any{
			"vm_id":          vm.VMID,
			"agent_id":       vm.AgentID,
			"customer_id":    vm.CustomerID,
			"state":          string(vm.State),
			"host_id":        vm.HostID,
			"memory_mb":      vm.MemoryMB,
			"uptime_seconds": now - vm.CreatedAt,
			"pid":            vm.PID,
		})
	}
	return result, nil
}

// RegisterSnapshot registers an externally-created snapshot so that
// RestoreFromSnapshot can find it.
func (m *FirecrackerVMManager) RegisterSnapshot(snap *Snapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snapshots[snap.SnapshotID] = snap
}

// GetSnapshotDir returns the base directory for snapshots.
func (m *FirecrackerVMManager) GetSnapshotDir() string {
	return m.snapshotDir
}

// ListSnapshots returns summary info for all tracked snapshots.
func (m *FirecrackerVMManager) ListSnapshots() ([]map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	result := make([]map[string]any, 0, len(m.snapshots))
	for _, s := range m.snapshots {
		result = append(result, map[string]any{
			"snapshot_id": s.SnapshotID,
			"agent_id":    s.AgentID,
			"size_bytes":  s.SizeBytes,
			"created_at":  s.CreatedAt,
		})
	}
	return result, nil
}

// ── Private Helpers ─────────────────────────────────────────────

// launchFirecracker starts a Firecracker process with the given API socket.
// If JailerBin is configured, wraps the launch with the jailer for
// production-grade isolation (chroot, cgroups, seccomp).
func (m *FirecrackerVMManager) launchFirecracker(socketPath, vmID string) (*exec.Cmd, error) {
	vmDir := filepath.Join(m.baseDir, vmID)
	logPath := filepath.Join(vmDir, "firecracker.log")

	var cmd *exec.Cmd
	if m.config.JailerBin != "" {
		cmd = m.buildJailerCmd(socketPath, vmID)
	} else {
		cmd = exec.Command(m.config.FirecrackerBin, "--api-sock", socketPath)
	}

	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, fmt.Errorf("create log file: %w", err)
	}

	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Dir = vmDir

	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, fmt.Errorf("start firecracker: %w", err)
	}

	if m.config.JailerBin != "" {
		// When using the jailer, the API socket ends up inside the chroot.
		chrootDir := m.jailerChrootDir(vmID)
		jailedSocket := filepath.Join(chrootDir, "run", "firecracker.socket")
		m.jailedSocketPaths[vmID] = jailedSocket
	}

	slog.Info("launched Firecracker",
		"vm_id", vmID,
		"pid", cmd.Process.Pid,
		"socket", socketPath,
		"jailer", m.config.JailerBin != "",
	)
	return cmd, nil
}

// buildJailerCmd constructs the jailer command line for launching Firecracker.
func (m *FirecrackerVMManager) buildJailerCmd(socketPath, vmID string) *exec.Cmd {
	chrootDir := m.jailerChrootDir(vmID)
	_ = os.MkdirAll(chrootDir, 0o755)

	args := []string{
		"--id", vmID,
		"--exec-file", m.config.FirecrackerBin,
		"--uid", fmt.Sprintf("%d", m.config.JailerUID),
		"--gid", fmt.Sprintf("%d", m.config.JailerGID),
		"--chroot-base-dir", m.config.JailerChrootBase,
	}

	if m.config.JailerCgroupVersion == 2 {
		args = append(args, "--cgroup-version", "2")
	}

	if m.config.JailerNetNS != "" {
		args = append(args, "--netns", fmt.Sprintf("/var/run/netns/%s", m.config.JailerNetNS))
	}

	// Arguments after "--" are passed to Firecracker
	args = append(args, "--", "--api-sock", "run/firecracker.socket")

	// Copy required files into the chroot
	rootDir := filepath.Join(chrootDir, "root")
	_ = os.MkdirAll(rootDir, 0o755)
	m.prepareJailerChroot(vmID, rootDir)

	return exec.Command(m.config.JailerBin, args...)
}

// jailerChrootDir returns the jailer chroot directory for a VM.
func (m *FirecrackerVMManager) jailerChrootDir(vmID string) string {
	return filepath.Join(m.config.JailerChrootBase, "firecracker", vmID)
}

// prepareJailerChroot copies/links required files into the jailer chroot.
// The jailer runs Firecracker inside a chroot, so all paths referenced
// in API calls must be relative to the chroot root.
func (m *FirecrackerVMManager) prepareJailerChroot(vmID, rootDir string) {
	vmDir := filepath.Join(m.baseDir, vmID)

	// Create run directory for the API socket
	_ = os.MkdirAll(filepath.Join(rootDir, "run"), 0o755)

	// Link drive images into the chroot
	for _, driveFile := range []string{"rootfs.ext4", "state.ext4", "shared.ext4"} {
		src := filepath.Join(vmDir, driveFile)
		dst := filepath.Join(rootDir, driveFile)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if _, err := os.Stat(dst); err == nil {
			continue // already exists
		}
		if err := os.Link(src, dst); err != nil {
			// Fall back to copy if hard link fails (cross-device)
			_ = copyFileByPath(src, dst)
		}
	}

	// Link kernel image
	kernelDst := filepath.Join(rootDir, "vmlinux")
	if _, err := os.Stat(kernelDst); os.IsNotExist(err) {
		if linkErr := os.Link(m.config.KernelImagePath, kernelDst); linkErr != nil {
			_ = copyFileByPath(m.config.KernelImagePath, kernelDst)
		}
	}
}

// getJailedSocketPath returns the API socket path, accounting for jailer chroot.
func (m *FirecrackerVMManager) getJailedSocketPath(vmID string) string {
	if path, ok := m.jailedSocketPaths[vmID]; ok {
		return path
	}
	return filepath.Join(m.baseDir, vmID, "firecracker.sock")
}

// prepareStateDrive creates an ext4 drive image for agent state.
func (m *FirecrackerVMManager) prepareStateDrive(vmDir string) (string, error) {
	stateDrive := filepath.Join(vmDir, "state.ext4")

	if m.config.StateDriveTemplate != "" {
		if err := copyFileByPath(m.config.StateDriveTemplate, stateDrive); err != nil {
			return "", fmt.Errorf("copy state drive template: %w", err)
		}
		return stateDrive, nil
	}

	// Create sparse file via truncate
	sizeBytes := int64(m.config.StateDriveSizeMB) * 1024 * 1024
	f, err := os.Create(stateDrive)
	if err != nil {
		return "", fmt.Errorf("create state drive: %w", err)
	}
	if err := f.Truncate(sizeBytes); err != nil {
		f.Close()
		return "", fmt.Errorf("truncate state drive: %w", err)
	}
	f.Close()

	// Format with ext4
	cmd := exec.Command("mkfs.ext4", "-F", "-q", stateDrive)
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("mkfs.ext4 state drive: %w (output: %s)", err, string(output))
	}

	// Inject guest config files if set.
	if len(m.GuestConfigFiles) > 0 {
		if err := m.InjectStateDriveConfig(stateDrive, m.GuestConfigFiles); err != nil {
			slog.Warn("failed to inject guest config into state drive", "err", err)
		} else {
			slog.Info("injected guest config into state drive", "files", len(m.GuestConfigFiles))
		}
	}

	slog.Debug("created state drive",
		"size_mb", m.config.StateDriveSizeMB,
		"path", stateDrive,
	)
	return stateDrive, nil
}

// InjectStateDriveConfig writes config files into an ext4 state drive image
// using debugfs (no mount/sudo required).
func (m *FirecrackerVMManager) InjectStateDriveConfig(stateDrive string, files map[string]string) error {
	for name, content := range files {
		tmpFile, err := os.CreateTemp("", "fc-inject-*")
		if err != nil {
			return fmt.Errorf("create temp file: %w", err)
		}
		if _, err := tmpFile.WriteString(content); err != nil {
			tmpFile.Close()
			os.Remove(tmpFile.Name())
			return fmt.Errorf("write temp file: %w", err)
		}
		tmpFile.Close()

		cmd := exec.Command("debugfs", "-w", "-R", fmt.Sprintf("write %s %s", tmpFile.Name(), name), stateDrive)
		if output, err := cmd.CombinedOutput(); err != nil {
			os.Remove(tmpFile.Name())
			return fmt.Errorf("debugfs write %s: %w (output: %s)", name, err, string(output))
		}
		os.Remove(tmpFile.Name())
	}
	return nil
}

// setupTAPDevice creates a TAP device for VM networking.
func (m *FirecrackerVMManager) setupTAPDevice(vmID string) (string, error) {
	// Use pre-existing TAP device if configured (no sudo needed).
	if m.config.TapDeviceName != "" {
		slog.Info("using pre-existing TAP device", "tap", m.config.TapDeviceName, "vm_id", vmID)
		return m.config.TapDeviceName, nil
	}

	tapName := m.tapName(vmID)

	cmd := exec.Command("ip", "tuntap", "add", "dev", tapName, "mode", "tap")
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("create TAP device %s: %w (output: %s)", tapName, err, string(output))
	}

	cmd = exec.Command("ip", "link", "set", tapName, "up")
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("bring up TAP device %s: %w (output: %s)", tapName, err, string(output))
	}

	// Attach TAP to host bridge if configured
	if m.config.BridgeName != "" {
		cmd = exec.Command("ip", "link", "set", tapName, "master", m.config.BridgeName)
		if output, err := cmd.CombinedOutput(); err != nil {
			slog.Warn("failed to attach TAP to bridge",
				"tap", tapName,
				"bridge", m.config.BridgeName,
				"err", err,
				"output", string(output),
			)
		} else {
			slog.Info("attached TAP to bridge", "tap", tapName, "bridge", m.config.BridgeName)
		}
	}

	slog.Info("created TAP device", "tap", tapName, "vm_id", vmID)
	return tapName, nil
}

// cleanupTAPDevice removes a TAP device.
func (m *FirecrackerVMManager) cleanupTAPDevice(vmID string) {
	// Don't remove pre-existing TAP devices.
	if m.config.TapDeviceName != "" {
		return
	}
	tapName := m.tapName(vmID)
	cmd := exec.Command("ip", "tuntap", "del", "dev", tapName, "mode", "tap")
	if output, err := cmd.CombinedOutput(); err != nil {
		slog.Debug("failed to remove TAP device", "tap", tapName, "err", err, "output", string(output))
	} else {
		slog.Debug("removed TAP device", "tap", tapName)
	}
}

// tapName returns the TAP device name for a VM, respecting the Linux IFNAMSIZ limit of 15.
func (m *FirecrackerVMManager) tapName(vmID string) string {
	suffix := vmID
	if len(suffix) > 8 {
		suffix = suffix[len(suffix)-8:]
	}
	name := m.config.TapDevicePrefix + suffix
	if len(name) > 15 {
		name = name[:15]
	}
	return name
}

// nextVsockCID allocates the next vsock CID.
func (m *FirecrackerVMManager) nextVsockCID() int {
	cid := m.nextCID
	m.nextCID++
	return cid
}

// waitForAgentHealth polls the guest agent's ControlServer until healthy.
func (m *FirecrackerVMManager) waitForAgentHealth(vmID string, vsockCID int) error {
	controlURL := m.getControlURLLocked(vmID)
	deadline := time.Now().Add(time.Duration(m.config.BootTimeoutSeconds * float64(time.Second)))

	for time.Now().Before(deadline) {
		if m.config.ControlMode == "tcp" {
			if err := m.checkHealthTCP(controlURL); err == nil {
				slog.Info("agent healthy", "vm_id", vmID)
				return nil
			}
		} else if vsockCID > 0 {
			if err := m.checkHealthVsock(vsockCID); err == nil {
				slog.Info("agent healthy (vsock)", "vm_id", vmID)
				return nil
			}
		}
		time.Sleep(1 * time.Second)
	}

	return fmt.Errorf(
		"agent in VM %s did not become healthy within %.0fs",
		vmID, m.config.BootTimeoutSeconds,
	)
}

// checkHealthTCP checks the guest agent via HTTP GET /health over TCP.
func (m *FirecrackerVMManager) checkHealthTCP(controlURL string) error {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(controlURL + "/health")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check returned status %d", resp.StatusCode)
	}
	return nil
}

// checkHealthVsock checks the guest agent health via vsock.
// On Linux this would use AF_VSOCK (syscall); here we attempt a
// connection to the vsock UDS path that Firecracker exposes on the host.
func (m *FirecrackerVMManager) checkHealthVsock(vsockCID int) error {
	// AF_VSOCK requires Linux-specific syscall support.
	// As a fallback, attempt to connect to the vsock UDS proxy
	// that Firecracker creates when vsock is configured.
	// This is a best-effort check; real production deployments
	// would use golang.org/x/sys/unix.SockaddrVM.
	return fmt.Errorf("vsock health check not yet implemented")
}

// getFCVersion returns the Firecracker binary version string.
func (m *FirecrackerVMManager) getFCVersion() (string, error) {
	cmd := exec.Command(m.config.FirecrackerBin, "--version")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("get firecracker version: %w", err)
	}
	return string(output), nil
}

// ── File Helpers ─────────────────────────────────────────────────

// copyFileByPath copies src to dst. Returns an error if src doesn't exist.
func copyFileByPath(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
