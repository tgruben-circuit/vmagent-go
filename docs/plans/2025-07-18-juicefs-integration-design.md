# JuiceFS Integration Design

**Date:** 2025-07-18
**Status:** Approved

## Problem

Agent state lives on local disk. Migration requires snapshot → upload to S3 → download on target → restore. This is slow, complex, and creates a window where state exists only in-flight. We want the "infinite" scalability and durability of S3 as the agent's filesystem.

## Solution

Mount JuiceFS on each worker host. JuiceFS is a POSIX-compliant FUSE filesystem that stores data chunks in S3 (MinIO) and metadata in PostgreSQL. Agent state directories live on the JuiceFS mount. Data is automatically durable in S3 — migration becomes "start agent on new host pointing at same path."

## Architecture

```
Host machine
├── /mnt/juicefs/agents/{agent-id}/   ← JuiceFS FUSE mount
│   ├── state.db                       ← SQLite (POSIX locking ✅)
│   └── artifacts/                     ← agent working data (∞)
│
├── vmagent-worker                     ← points VMManager at JuiceFS paths
│
└── docker-compose services
    ├── nats:2-alpine     :4222  (messaging)
    ├── minio/minio       :9000  (S3 data chunks)
    └── postgres:18       :5432  (JuiceFS metadata)
```

### Mock mode

SQLite opens directly on the JuiceFS path. Zero changes to `agent/state.go`.

### Firecracker mode

The `state.ext4` drive image file lives on JuiceFS. From the guest's perspective nothing changes — it still sees a block device. The host-side file is automatically durable in S3.

## JuiceFS Integration

JuiceFS runs as a host binary. The worker shells out to it (same pattern as Firecracker, mkfs.ext4, ip tuntap).

Two commands:

```bash
# One-time format (idempotent)
juicefs format \
  --storage minio \
  --bucket http://localhost:9000/juicefs \
  --access-key minioadmin \
  --secret-key minioadmin \
  "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable" \
  agent-volumes

# Mount on worker start
juicefs mount \
  "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable" \
  /mnt/juicefs/agents \
  -d  # daemonize
```

### Volume layout

One JuiceFS volume for all agents, each agent gets a subdirectory. Agent isolation is handled by the VM boundary, not the filesystem.

```
/mnt/juicefs/agents/
├── agent-abc123/
│   ├── state.db      (or state.ext4 in firecracker mode)
│   └── artifacts/
├── agent-def456/
│   ├── state.db
│   └── artifacts/
```

## Migration Simplification

### Before (6 steps)

```
pause → commit → snapshot locally → upload S3 → download S3 → restore
```

### After (3 steps)

```
pause → commit → restore on target (same JuiceFS path, data already in S3)
```

VM memory snapshots (vmstate.bin, memory.bin) are still needed for Firecracker live restore. These are small, ephemeral, and stay in the existing SnapshotStore flow. The big win is eliminating state.db/state.ext4 transfer.

## docker-compose.yml

Dev infrastructure only. Go binaries run on the host.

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

volumes:
  minio-data:
  pgdata:
```

## Configuration

New fields on `NodeWorkerConfig`:

```go
JuiceFSEnabled    bool   // toggle JuiceFS vs local disk
JuiceFSMountPoint string // default "/mnt/juicefs/agents"
JuiceFSMetaURL    string // postgres://...
JuiceFSStorage    string // "minio" or "s3"
JuiceFSBucket     string // e.g. "http://localhost:9000/juicefs"
JuiceFSAccessKey  string // MinIO/S3 access key
JuiceFSSecretKey  string // MinIO/S3 secret key
```

When `JuiceFSEnabled` is true, `VMBaseDir` is set to `{JuiceFSMountPoint}` and the worker runs `juicefs format` + `juicefs mount` on startup.

When false, behavior is identical to today (local disk).

## What Changes

| File | Change |
|------|--------|
| `docker-compose.yml` | New file — NATS, MinIO, Postgres |
| `vm/juicefs.go` | New file — format, mount, unmount, health check helpers (~150 LOC) |
| `vm/firecracker_manager.go` | Use JuiceFS-backed path for state dirs when enabled (~20 LOC) |
| `vm/mock_manager.go` | Use JuiceFS-backed path for state dirs when enabled (~15 LOC) |
| `scheduler/config.go` | JuiceFS config fields on NodeWorkerConfig (~15 LOC) |
| `scheduler/node_worker.go` | Mount JuiceFS on Start(), unmount on Stop() (~20 LOC) |
| `cmd/vmagent-worker/main.go` | CLI flags for JuiceFS config (~10 LOC) |
| `Makefile` | `make infra-up` / `make infra-down` targets (~10 LOC) |

## What Stays the Same

- `SnapshotStore` interface — still used for VM memory snapshots
- `VMManager` interface — unchanged
- `agent/` package — unchanged, just opens a SQLite path
- NATS topology — unchanged
- All existing tests — unchanged (JuiceFS disabled by default)

## Testing Strategy

- `vm/juicefs_test.go` — unit tests for command construction, mount detection, error handling
- Existing tests unaffected (JuiceFS disabled by default, paths work the same)
- Integration test: `TestJuiceFSLifecycle` — requires docker-compose up, tagged with `//go:build integration`

## Decisions

| Decision | Choice | Rationale |
|----------|--------|-----------|
| Metadata engine | PostgreSQL 18 | More robust than Redis, relational, user preference |
| JuiceFS integration | Shell out to CLI | No stable Go library API; same pattern as Firecracker |
| Volume topology | One volume, subdirectories | Simpler; VM boundary provides isolation |
| docker-compose scope | Infrastructure only | Go binaries run on host; Firecracker can't run in Docker |
| Feature toggle | `JuiceFSEnabled` bool | Backwards compatible; existing tests unaffected |
