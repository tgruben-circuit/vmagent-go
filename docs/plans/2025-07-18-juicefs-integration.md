# JuiceFS Integration Implementation Plan

> **For Claude:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Add JuiceFS-backed storage so agent state lives on S3 via a POSIX filesystem, with docker-compose for dev infrastructure.

**Architecture:** JuiceFS FUSE mount on each worker host. Data chunks in MinIO (S3-compatible), metadata in PostgreSQL 18. Worker shells out to `juicefs` CLI for format/mount/unmount. Feature-toggled via `JuiceFSEnabled` bool — off by default, all existing behavior preserved.

**Tech Stack:** JuiceFS CLI (host binary), PostgreSQL 18, MinIO, docker-compose

**Design doc:** `docs/plans/2025-07-18-juicefs-integration-design.md`

---

### Task 1: docker-compose.yml

**Files:**
- Create: `docker-compose.yml`

**Step 1: Create docker-compose.yml**

```yaml
services:
  nats:
    image: nats:2-alpine
    command: ["-js", "-m", "8222"]
    ports:
      - "4222:4222"
      - "8222:8222"

  minio:
    image: minio/minio:latest
    command: ["server", "/data", "--console-address", ":9001"]
    ports:
      - "9000:9000"
      - "9001:9001"
    environment:
      MINIO_ROOT_USER: minioadmin
      MINIO_ROOT_PASSWORD: minioadmin
    volumes:
      - minio-data:/data

  postgres:
    image: postgres:18
    ports:
      - "5432:5432"
    environment:
      POSTGRES_DB: juicefs
      POSTGRES_USER: juicefs
      POSTGRES_PASSWORD: juicefs
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U juicefs"]
      interval: 5s
      timeout: 3s
      retries: 5

volumes:
  minio-data:
  pgdata:
```

**Step 2: Add Makefile targets**

Append to `Makefile`:

```makefile
.PHONY: infra-up infra-down infra-logs

infra-up:
	docker compose up -d
	@echo "NATS:     nats://localhost:4222"
	@echo "MinIO:    http://localhost:9000  (minioadmin/minioadmin)"
	@echo "MinIO UI: http://localhost:9001"
	@echo "Postgres: postgres://juicefs:juicefs@localhost:5432/juicefs"

infra-down:
	docker compose down

infra-logs:
	docker compose logs -f
```

**Step 3: Verify**

Run: `docker compose config --quiet` (validates syntax).

**Step 4: Commit**

```bash
git add docker-compose.yml Makefile
git commit -m "infra: add docker-compose with NATS, MinIO, Postgres 18

Dev infrastructure for JuiceFS integration. Run 'make infra-up' to start."
```

---

### Task 2: vm/juicefs.go — JuiceFS helpers

**Files:**
- Create: `vm/juicefs.go`
- Create: `vm/juicefs_test.go`

**Step 1: Write the failing tests**

Create `vm/juicefs_test.go`:

```go
package vm

import (
	"os/exec"
	"testing"
)

func TestJuiceFSConfig_FormatArgs(t *testing.T) {
	cfg := JuiceFSConfig{
		MetaURL:    "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable",
		Storage:    "minio",
		Bucket:     "http://localhost:9000/juicefs",
		AccessKey:  "minioadmin",
		SecretKey:  "minioadmin",
		VolumeName: "agent-volumes",
		MountPoint: "/mnt/juicefs/agents",
	}

	args := cfg.FormatArgs()

	// Must contain: format --storage minio --bucket <url> --access-key ... --secret-key ... <meta> <name>
	if len(args) < 10 {
		t.Fatalf("expected at least 10 args, got %d: %v", len(args), args)
	}
	if args[0] != "format" {
		t.Errorf("args[0] = %q, want 'format'", args[0])
	}
	// Last two args: meta URL and volume name
	if args[len(args)-1] != "agent-volumes" {
		t.Errorf("last arg = %q, want 'agent-volumes'", args[len(args)-1])
	}
	if args[len(args)-2] != cfg.MetaURL {
		t.Errorf("second-to-last arg = %q, want meta URL", args[len(args)-2])
	}
}

func TestJuiceFSConfig_MountArgs(t *testing.T) {
	cfg := JuiceFSConfig{
		MetaURL:    "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable",
		MountPoint: "/mnt/juicefs/agents",
	}

	args := cfg.MountArgs()

	// Must contain: mount <meta> <mountpoint> -d
	if len(args) < 3 {
		t.Fatalf("expected at least 3 args, got %d: %v", len(args), args)
	}
	if args[0] != "mount" {
		t.Errorf("args[0] = %q, want 'mount'", args[0])
	}
	if args[1] != cfg.MetaURL {
		t.Errorf("args[1] = %q, want meta URL", args[1])
	}
	if args[2] != cfg.MountPoint {
		t.Errorf("args[2] = %q, want mount point", args[2])
	}
}

func TestJuiceFSConfig_UmountArgs(t *testing.T) {
	cfg := JuiceFSConfig{
		MountPoint: "/mnt/juicefs/agents",
	}

	args := cfg.UmountArgs()

	if len(args) != 2 {
		t.Fatalf("expected 2 args, got %d: %v", len(args), args)
	}
	if args[0] != "umount" {
		t.Errorf("args[0] = %q, want 'umount'", args[0])
	}
	if args[1] != cfg.MountPoint {
		t.Errorf("args[1] = %q, want mount point", args[1])
	}
}

func TestIsMounted_NotMounted(t *testing.T) {
	// A path that definitely isn't a JuiceFS mount.
	if IsMounted("/tmp/definitely-not-juicefs-" + t.Name()) {
		t.Error("expected false for non-mounted path")
	}
}

func TestJuiceFSBinaryCheck(t *testing.T) {
	// Just verify the lookup logic works (binary may or may not exist).
	_, err := exec.LookPath("juicefs")
	// We don't fail either way — just confirm no panic.
	_ = err
}
```

**Step 2: Run tests to verify they fail**

Run: `go test ./vm/ -run TestJuiceFS -v`
Expected: compilation errors (types don't exist yet)

**Step 3: Write the implementation**

Create `vm/juicefs.go`:

```go
package vm

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
)

// JuiceFSConfig holds configuration for a JuiceFS volume.
type JuiceFSConfig struct {
	MetaURL    string // e.g. "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable"
	Storage    string // e.g. "minio" or "s3"
	Bucket     string // e.g. "http://localhost:9000/juicefs"
	AccessKey  string // S3/MinIO access key
	SecretKey  string // S3/MinIO secret key
	VolumeName string // e.g. "agent-volumes"
	MountPoint string // e.g. "/mnt/juicefs/agents"
	CacheDir   string // local cache directory (optional)
	CacheSize  int    // cache size in MB (0 = JuiceFS default 100GB)
}

// FormatArgs returns the arguments for `juicefs format`.
// Format is idempotent — safe to call on an already-formatted volume.
func (c *JuiceFSConfig) FormatArgs() []string {
	args := []string{"format"}
	if c.Storage != "" {
		args = append(args, "--storage", c.Storage)
	}
	if c.Bucket != "" {
		args = append(args, "--bucket", c.Bucket)
	}
	if c.AccessKey != "" {
		args = append(args, "--access-key", c.AccessKey)
	}
	if c.SecretKey != "" {
		args = append(args, "--secret-key", c.SecretKey)
	}
	args = append(args, c.MetaURL, c.VolumeName)
	return args
}

// MountArgs returns the arguments for `juicefs mount`.
func (c *JuiceFSConfig) MountArgs() []string {
	args := []string{"mount", c.MetaURL, c.MountPoint, "-d"}
	if c.CacheDir != "" {
		args = append(args, "--cache-dir", c.CacheDir)
	}
	if c.CacheSize > 0 {
		args = append(args, "--cache-size", fmt.Sprintf("%d", c.CacheSize))
	}
	return args
}

// UmountArgs returns the arguments for `juicefs umount`.
func (c *JuiceFSConfig) UmountArgs() []string {
	return []string{"umount", c.MountPoint}
}

// Format initializes a JuiceFS volume. Idempotent.
func (c *JuiceFSConfig) Format() error {
	args := c.FormatArgs()
	slog.Info("formatting JuiceFS volume", "volume", c.VolumeName, "storage", c.Storage)
	cmd := exec.Command("juicefs", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("juicefs format: %w", err)
	}
	return nil
}

// Mount mounts the JuiceFS volume at MountPoint. Creates the mount point
// directory if it doesn't exist. No-op if already mounted.
func (c *JuiceFSConfig) Mount() error {
	if IsMounted(c.MountPoint) {
		slog.Info("JuiceFS already mounted", "mountpoint", c.MountPoint)
		return nil
	}

	if err := os.MkdirAll(c.MountPoint, 0o755); err != nil {
		return fmt.Errorf("create mount point: %w", err)
	}

	args := c.MountArgs()
	slog.Info("mounting JuiceFS", "mountpoint", c.MountPoint)
	cmd := exec.Command("juicefs", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("juicefs mount: %w", err)
	}

	slog.Info("JuiceFS mounted", "mountpoint", c.MountPoint)
	return nil
}

// Umount unmounts the JuiceFS volume. No-op if not mounted.
func (c *JuiceFSConfig) Umount() error {
	if !IsMounted(c.MountPoint) {
		return nil
	}

	args := c.UmountArgs()
	slog.Info("unmounting JuiceFS", "mountpoint", c.MountPoint)
	cmd := exec.Command("juicefs", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("juicefs umount: %w", err)
	}

	slog.Info("JuiceFS unmounted", "mountpoint", c.MountPoint)
	return nil
}

// IsMounted checks whether a path is a JuiceFS mount point by reading
// /proc/mounts for a JuiceFS entry.
func IsMounted(mountPoint string) bool {
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[1] == mountPoint && fields[2] == "fuse.juicefs" {
			return true
		}
	}
	return false
}

// EnsureReady checks that the juicefs binary is available.
func EnsureReady() error {
	_, err := exec.LookPath("juicefs")
	if err != nil {
		return fmt.Errorf("juicefs binary not found in PATH: %w", err)
	}
	return nil
}
```

**Step 4: Run tests to verify they pass**

Run: `go test ./vm/ -run TestJuiceFS -v && go test ./vm/ -run TestIsMounted -v`
Expected: PASS

**Step 5: Commit**

```bash
git add vm/juicefs.go vm/juicefs_test.go
git commit -m "vm: add JuiceFS format, mount, umount helpers

Shells out to juicefs CLI (same pattern as firecracker, mkfs.ext4).
Includes IsMounted check via /proc/mounts and EnsureReady binary check."
```

---

### Task 3: JuiceFS config fields on NodeWorkerConfig

**Files:**
- Modify: `scheduler/config.go`
- Modify: `scheduler/config_test.go`

**Step 1: Write the failing test**

Add to `scheduler/config_test.go`:

```go
func TestDefaultNodeWorkerConfig_JuiceFS(t *testing.T) {
	c := DefaultNodeWorkerConfig()

	if c.JuiceFSEnabled {
		t.Error("JuiceFSEnabled should default to false")
	}
	if c.JuiceFSMountPoint != "/mnt/juicefs/agents" {
		t.Errorf("JuiceFSMountPoint = %q", c.JuiceFSMountPoint)
	}
	if c.JuiceFSMetaURL != "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable" {
		t.Errorf("JuiceFSMetaURL = %q", c.JuiceFSMetaURL)
	}
	if c.JuiceFSStorage != "minio" {
		t.Errorf("JuiceFSStorage = %q", c.JuiceFSStorage)
	}
	if c.JuiceFSBucket != "http://localhost:9000/juicefs" {
		t.Errorf("JuiceFSBucket = %q", c.JuiceFSBucket)
	}
}
```

**Step 2: Run test to verify it fails**

Run: `go test ./scheduler/ -run TestDefaultNodeWorkerConfig_JuiceFS -v`
Expected: compilation error (fields don't exist)

**Step 3: Add fields to NodeWorkerConfig and defaults**

In `scheduler/config.go`, add to `NodeWorkerConfig` struct (after `MetricsListenAddr`):

```go
	JuiceFSEnabled    bool
	JuiceFSMountPoint string
	JuiceFSMetaURL    string
	JuiceFSStorage    string
	JuiceFSBucket     string
	JuiceFSAccessKey  string
	JuiceFSSecretKey  string
	JuiceFSVolumeName string
```

In `DefaultNodeWorkerConfig()`, add after `MetricsListenAddr` line:

```go
		JuiceFSEnabled:    false,
		JuiceFSMountPoint: "/mnt/juicefs/agents",
		JuiceFSMetaURL:    "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable",
		JuiceFSStorage:    "minio",
		JuiceFSBucket:     "http://localhost:9000/juicefs",
		JuiceFSAccessKey:  "minioadmin",
		JuiceFSSecretKey:  "minioadmin",
		JuiceFSVolumeName: "agent-volumes",
```

**Step 4: Run test to verify it passes**

Run: `go test ./scheduler/ -run TestDefaultNodeWorkerConfig -v`
Expected: PASS (both old and new test)

**Step 5: Commit**

```bash
git add scheduler/config.go scheduler/config_test.go
git commit -m "scheduler: add JuiceFS config fields to NodeWorkerConfig

Defaults to disabled. When enabled, worker mounts JuiceFS at
/mnt/juicefs/agents backed by MinIO + Postgres."
```

---

### Task 4: Wire JuiceFS into NodeWorker Start/Stop

**Files:**
- Modify: `scheduler/node_worker.go`
- Modify: `scheduler/node_worker_test.go`

**Step 1: Write the failing test**

Add to `scheduler/node_worker_test.go`:

```go
func TestNodeWorker_JuiceFSConfig(t *testing.T) {
	// Verify that when JuiceFSEnabled=true, the worker builds
	// a valid JuiceFSConfig and overrides VMBaseDir.
	cfg := NodeWorkerConfig{
		HostID:            "test-host",
		VMBaseDir:         "/tmp/original",
		JuiceFSEnabled:    true,
		JuiceFSMountPoint: "/mnt/test-juicefs",
		JuiceFSMetaURL:    "postgres://test@localhost/test",
		JuiceFSStorage:    "minio",
		JuiceFSBucket:     "http://localhost:9000/test",
		JuiceFSAccessKey:  "key",
		JuiceFSSecretKey:  "secret",
		JuiceFSVolumeName: "test-vol",
	}

	jfsCfg := cfg.JuiceFSCfg()

	if jfsCfg.MetaURL != cfg.JuiceFSMetaURL {
		t.Errorf("MetaURL = %q", jfsCfg.MetaURL)
	}
	if jfsCfg.Storage != cfg.JuiceFSStorage {
		t.Errorf("Storage = %q", jfsCfg.Storage)
	}
	if jfsCfg.MountPoint != cfg.JuiceFSMountPoint {
		t.Errorf("MountPoint = %q", jfsCfg.MountPoint)
	}
	if jfsCfg.VolumeName != cfg.JuiceFSVolumeName {
		t.Errorf("VolumeName = %q", jfsCfg.VolumeName)
	}
}
```

**Step 2: Run test to verify it fails**

Run: `go test ./scheduler/ -run TestNodeWorker_JuiceFSConfig -v`
Expected: compilation error (method doesn't exist)

**Step 3: Add JuiceFSCfg method and wire into Start/Stop**

In `scheduler/config.go`, add method on `NodeWorkerConfig`:

```go
// JuiceFSCfg builds a vm.JuiceFSConfig from the worker config.
func (c NodeWorkerConfig) JuiceFSCfg() vm.JuiceFSConfig {
	return vm.JuiceFSConfig{
		MetaURL:    c.JuiceFSMetaURL,
		Storage:    c.JuiceFSStorage,
		Bucket:     c.JuiceFSBucket,
		AccessKey:  c.JuiceFSAccessKey,
		SecretKey:  c.JuiceFSSecretKey,
		VolumeName: c.JuiceFSVolumeName,
		MountPoint: c.JuiceFSMountPoint,
	}
}
```

Add import `"github.com/tgruben/vmagent-go/vm"` to `scheduler/config.go`.

In `scheduler/node_worker.go`, add a `juicefs *vm.JuiceFSConfig` field to the `NodeWorker` struct:

```go
juicefs *vm.JuiceFSConfig
```

In `NodeWorker.Start()`, insert **before** step 1 ("Create VM manager"):

```go
	// 0. Mount JuiceFS if enabled.
	if w.config.JuiceFSEnabled {
		if err := vm.EnsureReady(); err != nil {
			return fmt.Errorf("juicefs: %w", err)
		}
		jfsCfg := w.config.JuiceFSCfg()
		if err := jfsCfg.Format(); err != nil {
			return fmt.Errorf("juicefs format: %w", err)
		}
		if err := jfsCfg.Mount(); err != nil {
			return fmt.Errorf("juicefs mount: %w", err)
		}
		w.juicefs = &jfsCfg
		// Override VM base dir to use JuiceFS mount.
		w.config.VMBaseDir = jfsCfg.MountPoint
		slog.Info("JuiceFS enabled", "mountpoint", jfsCfg.MountPoint)
	}
```

In `NodeWorker.Stop()`, insert **after** NATS close, before the final log line:

```go
	if w.juicefs != nil {
		if err := w.juicefs.Umount(); err != nil {
			slog.Warn("failed to unmount JuiceFS", "err", err)
		}
	}
```

**Step 4: Run tests to verify they pass**

Run: `go test ./scheduler/ -v`
Expected: all PASS (existing tests unaffected — JuiceFS disabled by default)

**Step 5: Commit**

```bash
git add scheduler/config.go scheduler/node_worker.go scheduler/node_worker_test.go
git commit -m "scheduler: wire JuiceFS mount into NodeWorker Start/Stop

When JuiceFSEnabled=true, worker formats volume, mounts at configured
path, and overrides VMBaseDir. Unmounts on shutdown."
```

---

### Task 5: CLI flags for JuiceFS

**Files:**
- Modify: `cmd/vmagent-worker/main.go`

**Step 1: Add flags**

After the existing `metricsAddr` flag, add:

```go
	juicefsEnabled := flag.Bool("juicefs", defaults.JuiceFSEnabled, "Enable JuiceFS-backed storage")
	juicefsMountPoint := flag.String("juicefs-mount", defaults.JuiceFSMountPoint, "JuiceFS mount point")
	juicefsMetaURL := flag.String("juicefs-meta", defaults.JuiceFSMetaURL, "JuiceFS metadata URL (postgres://...)")
	juicefsStorage := flag.String("juicefs-storage", defaults.JuiceFSStorage, "JuiceFS storage backend (minio, s3)")
	juicefsBucket := flag.String("juicefs-bucket", defaults.JuiceFSBucket, "JuiceFS S3 bucket URL")
	juicefsAccessKey := flag.String("juicefs-access-key", defaults.JuiceFSAccessKey, "JuiceFS S3 access key")
	juicefsSecretKey := flag.String("juicefs-secret-key", defaults.JuiceFSSecretKey, "JuiceFS S3 secret key")
	juicefsVolumeName := flag.String("juicefs-volume", defaults.JuiceFSVolumeName, "JuiceFS volume name")
```

After `cfg.MetricsListenAddr = *metricsAddr`, add:

```go
	cfg.JuiceFSEnabled = *juicefsEnabled
	cfg.JuiceFSMountPoint = *juicefsMountPoint
	cfg.JuiceFSMetaURL = *juicefsMetaURL
	cfg.JuiceFSStorage = *juicefsStorage
	cfg.JuiceFSBucket = *juicefsBucket
	cfg.JuiceFSAccessKey = *juicefsAccessKey
	cfg.JuiceFSSecretKey = *juicefsSecretKey
	cfg.JuiceFSVolumeName = *juicefsVolumeName
```

**Step 2: Verify build**

Run: `go build ./cmd/vmagent-worker/`
Expected: exit 0

Run: `./vmagent-worker -help 2>&1 | grep juicefs`
Expected: shows all juicefs flags

**Step 3: Commit**

```bash
git add cmd/vmagent-worker/main.go
git commit -m "cmd/vmagent-worker: add JuiceFS CLI flags

All flags default to values from DefaultNodeWorkerConfig.
Disabled by default (-juicefs=false)."
```

---

### Task 6: Full build + test verification

**Step 1: Build everything**

Run: `go build ./...`
Expected: exit 0

**Step 2: Vet everything**

Run: `go vet ./...`
Expected: exit 0

**Step 3: Run all tests**

Run: `go test ./... -count=1`
Expected: all packages PASS

**Step 4: Verify docker-compose syntax**

Run: `docker compose config --quiet`
Expected: exit 0

**Step 5: Final commit (if any fixups needed)**

```bash
git add -A
git commit -m "chore: fixups from full verification pass"
```
