package scheduler

import (
	"math"
	"testing"
)

func TestHostRecord_Utilization(t *testing.T) {
	rec := &HostRecord{
		HostID:        "h-1",
		TotalMemoryMB: 4096,
		TotalVCPUs:    8,
		UsedMemoryMB:  2048,
		UsedVCPUs:     4,
	}

	if rec.AvailableMemoryMB() != 2048 {
		t.Errorf("AvailableMemoryMB = %d, want 2048", rec.AvailableMemoryMB())
	}
	if rec.AvailableVCPUs() != 4 {
		t.Errorf("AvailableVCPUs = %d, want 4", rec.AvailableVCPUs())
	}

	// 50% mem + 50% cpu = 50%
	util := rec.Utilization()
	if math.Abs(util-0.5) > 0.001 {
		t.Errorf("Utilization = %f, want 0.5", util)
	}

	// Zero-total host should not panic.
	zero := &HostRecord{TotalMemoryMB: 0, TotalVCPUs: 0}
	_ = zero.Utilization()
}

func TestHostManager_RegisterHost(t *testing.T) {
	kv := NewMemoryKVStore()
	mgr := NewHostManager(kv)

	rec, err := mgr.RegisterHost("h-1", 8192, 16, map[string]string{"zone": "us-east-1a"})
	if err != nil {
		t.Fatalf("RegisterHost: %v", err)
	}
	if rec.HostID != "h-1" {
		t.Errorf("HostID = %q, want %q", rec.HostID, "h-1")
	}
	if rec.TotalMemoryMB != 8192 {
		t.Errorf("TotalMemoryMB = %d, want 8192", rec.TotalMemoryMB)
	}
	if rec.TotalVCPUs != 16 {
		t.Errorf("TotalVCPUs = %d, want 16", rec.TotalVCPUs)
	}
	if rec.Status != "active" {
		t.Errorf("Status = %q, want %q", rec.Status, "active")
	}
	if rec.Labels["zone"] != "us-east-1a" {
		t.Errorf("Labels[zone] = %q, want %q", rec.Labels["zone"], "us-east-1a")
	}

	// Verify persisted.
	got, err := mgr.Get("h-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got == nil || got.HostID != "h-1" {
		t.Error("host not persisted")
	}
}

func TestHostManager_Allocate(t *testing.T) {
	kv := NewMemoryKVStore()
	mgr := NewHostManager(kv)

	if _, err := mgr.RegisterHost("h-1", 4096, 8, nil); err != nil {
		t.Fatal(err)
	}

	rec, err := mgr.Allocate("h-1", "vm-1", 1024, 2)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if rec.UsedMemoryMB != 1024 {
		t.Errorf("UsedMemoryMB = %d, want 1024", rec.UsedMemoryMB)
	}
	if rec.UsedVCPUs != 2 {
		t.Errorf("UsedVCPUs = %d, want 2", rec.UsedVCPUs)
	}
	if len(rec.RunningVMs) != 1 || rec.RunningVMs[0] != "vm-1" {
		t.Errorf("RunningVMs = %v, want [vm-1]", rec.RunningVMs)
	}

	// Allocate again (same VM ID should not duplicate).
	rec, err = mgr.Allocate("h-1", "vm-1", 512, 1)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if len(rec.RunningVMs) != 1 {
		t.Errorf("RunningVMs should not duplicate, got %v", rec.RunningVMs)
	}
	if rec.UsedMemoryMB != 1536 {
		t.Errorf("UsedMemoryMB = %d, want 1536", rec.UsedMemoryMB)
	}

	// Allocate on nonexistent host.
	_, err = mgr.Allocate("nonexistent", "vm-2", 256, 1)
	if err == nil {
		t.Error("expected error for nonexistent host")
	}
}

func TestHostManager_Release(t *testing.T) {
	kv := NewMemoryKVStore()
	mgr := NewHostManager(kv)

	if _, err := mgr.RegisterHost("h-1", 4096, 8, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Allocate("h-1", "vm-1", 1024, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Allocate("h-1", "vm-2", 512, 1); err != nil {
		t.Fatal(err)
	}

	rec, err := mgr.Release("h-1", "vm-1", 1024, 2)
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if rec.UsedMemoryMB != 512 {
		t.Errorf("UsedMemoryMB = %d, want 512", rec.UsedMemoryMB)
	}
	if rec.UsedVCPUs != 1 {
		t.Errorf("UsedVCPUs = %d, want 1", rec.UsedVCPUs)
	}
	if len(rec.RunningVMs) != 1 || rec.RunningVMs[0] != "vm-2" {
		t.Errorf("RunningVMs = %v, want [vm-2]", rec.RunningVMs)
	}

	// Release more than allocated should clamp to zero.
	rec, err = mgr.Release("h-1", "vm-2", 9999, 9999)
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if rec.UsedMemoryMB != 0 {
		t.Errorf("UsedMemoryMB = %d, want 0", rec.UsedMemoryMB)
	}
	if rec.UsedVCPUs != 0 {
		t.Errorf("UsedVCPUs = %d, want 0", rec.UsedVCPUs)
	}
}

func TestHostManager_SelectHost(t *testing.T) {
	kv := NewMemoryKVStore()
	mgr := NewHostManager(kv)

	// Host A: 4096 MB, 8 vCPU — half used.
	if _, err := mgr.RegisterHost("h-a", 4096, 8, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Allocate("h-a", "vm-1", 2048, 4); err != nil {
		t.Fatal(err)
	}

	// Host B: 4096 MB, 8 vCPU — empty (lower utilization).
	if _, err := mgr.RegisterHost("h-b", 4096, 8, nil); err != nil {
		t.Fatal(err)
	}

	// Should pick h-b (lower utilization).
	host, err := mgr.SelectHost(256, 1, nil)
	if err != nil {
		t.Fatalf("SelectHost: %v", err)
	}
	if host != "h-b" {
		t.Errorf("selected %q, want %q", host, "h-b")
	}
}

func TestHostManager_SelectHost_ExcludeHosts(t *testing.T) {
	kv := NewMemoryKVStore()
	mgr := NewHostManager(kv)

	if _, err := mgr.RegisterHost("h-a", 4096, 8, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.RegisterHost("h-b", 4096, 8, nil); err != nil {
		t.Fatal(err)
	}

	// Exclude h-b, so must pick h-a.
	host, err := mgr.SelectHost(256, 1, []string{"h-b"})
	if err != nil {
		t.Fatalf("SelectHost: %v", err)
	}
	if host != "h-a" {
		t.Errorf("selected %q, want %q", host, "h-a")
	}
}

func TestHostManager_SelectHost_InsufficientResources(t *testing.T) {
	kv := NewMemoryKVStore()
	mgr := NewHostManager(kv)

	if _, err := mgr.RegisterHost("h-1", 1024, 2, nil); err != nil {
		t.Fatal(err)
	}

	// Request more than available.
	_, err := mgr.SelectHost(8192, 16, nil)
	if err != ErrNoHostAvailable {
		t.Errorf("err = %v, want ErrNoHostAvailable", err)
	}

	// Also test with empty KV.
	emptyKV := NewMemoryKVStore()
	emptyMgr := NewHostManager(emptyKV)
	_, err = emptyMgr.SelectHost(256, 1, nil)
	if err != ErrNoHostAvailable {
		t.Errorf("err = %v, want ErrNoHostAvailable", err)
	}
}

func TestHostManager_DrainHost(t *testing.T) {
	kv := NewMemoryKVStore()
	mgr := NewHostManager(kv)

	if _, err := mgr.RegisterHost("h-1", 4096, 8, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Allocate("h-1", "vm-1", 1024, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Allocate("h-1", "vm-2", 512, 1); err != nil {
		t.Fatal(err)
	}

	vms, err := mgr.DrainHost("h-1")
	if err != nil {
		t.Fatalf("DrainHost: %v", err)
	}
	if len(vms) != 2 {
		t.Errorf("VMs = %v, want 2 entries", vms)
	}

	// Verify status is draining.
	rec, err := mgr.Get("h-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.Status != "draining" {
		t.Errorf("Status = %q, want %q", rec.Status, "draining")
	}

	// Draining host should not be selected.
	if _, err := mgr.RegisterHost("h-2", 4096, 8, nil); err != nil {
		t.Fatal(err)
	}
	host, err := mgr.SelectHost(256, 1, nil)
	if err != nil {
		t.Fatalf("SelectHost: %v", err)
	}
	if host != "h-2" {
		t.Errorf("selected %q, want %q (draining host should be skipped)", host, "h-2")
	}
}
