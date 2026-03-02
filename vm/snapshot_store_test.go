package vm

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// helper: create a temp dir with some files and return the dir path.
func createTestFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// helper: read all files in a dir into a map.
func readDirFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	result := make(map[string]string)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		result[e.Name()] = string(data)
	}
	return result
}

func TestLocalSnapshotStore_Upload(t *testing.T) {
	ctx := context.Background()
	basePath := t.TempDir()
	store := &LocalSnapshotStore{basePath: basePath}

	srcDir := filepath.Join(t.TempDir(), "src")
	files := map[string]string{"mem": "memory-data", "vmstate": "cpu-state"}
	createTestFiles(t, srcDir, files)

	err := store.Upload(ctx, "agent-1", "snap-1", srcDir)
	if err != nil {
		t.Fatalf("Upload failed: %v", err)
	}

	// Verify files exist in store.
	storeDir := filepath.Join(basePath, "agent-1", "snap-1")
	got := readDirFiles(t, storeDir)
	for name, want := range files {
		if got[name] != want {
			t.Errorf("file %s: got %q, want %q", name, got[name], want)
		}
	}
}

func TestLocalSnapshotStore_Download(t *testing.T) {
	ctx := context.Background()
	basePath := t.TempDir()
	store := &LocalSnapshotStore{basePath: basePath}

	srcDir := filepath.Join(t.TempDir(), "src")
	files := map[string]string{"mem": "memory-data", "vmstate": "cpu-state"}
	createTestFiles(t, srcDir, files)

	if err := store.Upload(ctx, "agent-1", "snap-1", srcDir); err != nil {
		t.Fatal(err)
	}

	dstDir := filepath.Join(t.TempDir(), "dst")
	if err := store.Download(ctx, "agent-1", "snap-1", dstDir); err != nil {
		t.Fatalf("Download failed: %v", err)
	}

	got := readDirFiles(t, dstDir)
	for name, want := range files {
		if got[name] != want {
			t.Errorf("file %s: got %q, want %q", name, got[name], want)
		}
	}
}

func TestLocalSnapshotStore_Exists(t *testing.T) {
	ctx := context.Background()
	basePath := t.TempDir()
	store := &LocalSnapshotStore{basePath: basePath}

	exists, err := store.Exists(ctx, "agent-1", "snap-1")
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("expected Exists=false before upload")
	}

	srcDir := filepath.Join(t.TempDir(), "src")
	createTestFiles(t, srcDir, map[string]string{"f": "data"})
	if err := store.Upload(ctx, "agent-1", "snap-1", srcDir); err != nil {
		t.Fatal(err)
	}

	exists, err = store.Exists(ctx, "agent-1", "snap-1")
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Error("expected Exists=true after upload")
	}
}

func TestLocalSnapshotStore_List(t *testing.T) {
	ctx := context.Background()
	basePath := t.TempDir()
	store := &LocalSnapshotStore{basePath: basePath}

	for _, snap := range []string{"snap-b", "snap-a"} {
		srcDir := filepath.Join(t.TempDir(), snap)
		createTestFiles(t, srcDir, map[string]string{"f": snap})
		if err := store.Upload(ctx, "agent-1", snap, srcDir); err != nil {
			t.Fatal(err)
		}
	}

	list, err := store.List(ctx, "agent-1")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(list)
	if len(list) != 2 || list[0] != "snap-a" || list[1] != "snap-b" {
		t.Errorf("unexpected list: %v", list)
	}
}

func TestLocalSnapshotStore_Delete(t *testing.T) {
	ctx := context.Background()
	basePath := t.TempDir()
	store := &LocalSnapshotStore{basePath: basePath}

	srcDir := filepath.Join(t.TempDir(), "src")
	createTestFiles(t, srcDir, map[string]string{"f": "data"})
	if err := store.Upload(ctx, "agent-1", "snap-1", srcDir); err != nil {
		t.Fatal(err)
	}

	if err := store.Delete(ctx, "agent-1", "snap-1"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	exists, err := store.Exists(ctx, "agent-1", "snap-1")
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("expected Exists=false after delete")
	}
}

func TestLocalSnapshotStore_FullLifecycle(t *testing.T) {
	ctx := context.Background()
	basePath := t.TempDir()
	store := &LocalSnapshotStore{basePath: basePath}
	files := map[string]string{"mem": "memory", "vmstate": "state"}

	// Upload
	srcDir := filepath.Join(t.TempDir(), "src")
	createTestFiles(t, srcDir, files)
	if err := store.Upload(ctx, "a1", "s1", srcDir); err != nil {
		t.Fatal(err)
	}

	// Exists
	ok, err := store.Exists(ctx, "a1", "s1")
	if err != nil || !ok {
		t.Fatal("expected exists after upload")
	}

	// List
	list, err := store.List(ctx, "a1")
	if err != nil || len(list) != 1 || list[0] != "s1" {
		t.Fatalf("unexpected list: %v, err: %v", list, err)
	}

	// Download
	dstDir := filepath.Join(t.TempDir(), "dst")
	if err := store.Download(ctx, "a1", "s1", dstDir); err != nil {
		t.Fatal(err)
	}
	got := readDirFiles(t, dstDir)
	for name, want := range files {
		if got[name] != want {
			t.Errorf("file %s: got %q, want %q", name, got[name], want)
		}
	}

	// Delete
	if err := store.Delete(ctx, "a1", "s1"); err != nil {
		t.Fatal(err)
	}
	ok, err = store.Exists(ctx, "a1", "s1")
	if err != nil || ok {
		t.Error("expected not exists after delete")
	}
}

func TestNewSnapshotStore_Local(t *testing.T) {
	cfg := SnapshotStoreConfig{
		Backend:   "local",
		LocalPath: t.TempDir(),
	}
	s, err := NewSnapshotStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*LocalSnapshotStore); !ok {
		t.Errorf("expected *LocalSnapshotStore, got %T", s)
	}
}

func TestNewSnapshotStore_S3(t *testing.T) {
	cfg := SnapshotStoreConfig{
		Backend:       "s3",
		S3Bucket:      "test-bucket",
		S3Prefix:      "snapshots/",
		S3Region:      "us-east-1",
		S3EndpointURL: "http://localhost:9000",
	}
	s, err := NewSnapshotStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*S3SnapshotStore); !ok {
		t.Errorf("expected *S3SnapshotStore, got %T", s)
	}
}
