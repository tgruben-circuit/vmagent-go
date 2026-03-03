# vmagent-go

Pausable, migratable AI agents running inside Firecracker microVMs — written in Go.

Each customer gets a dedicated agent process with SQLite-backed state that can be snapshotted, live-migrated between hosts, and cold-restored from suspension — all with zero data loss.

## Why Go?

This is a from-scratch port of [vmagent](https://github.com/tgruben/vmagent) (originally Python/asyncio). Go was chosen for the host-side orchestration because:

- **Single binary deployment.** No virtualenvs, no Python runtime, no dependency conflicts. Ship one binary per component.
- **Native concurrency.** Goroutines and channels replace asyncio's event loop — simpler mental model, no colored functions, and actual parallelism on multi-core hosts.
- **Lower memory footprint.** Each scheduler/worker process uses ~10-20MB vs ~80-150MB for the Python equivalent. Matters when running many workers.
- **Faster startup.** Sub-millisecond cold start for the orchestration layer. Python's import-time overhead is gone.
- **Static typing catches bugs at compile time.** Interfaces are explicit. Refactoring is safe.
- **Better fit for systems work.** Unix socket HTTP, AF_VSOCK, process management, TAP device setup — all first-class in Go's stdlib.

The agents themselves still run Python inside the Firecracker guest (the LLM interaction layer stays in Python where the ecosystem is strongest).

## Architecture

Three packages mirror the system's three deployment boundaries:

```
┌─────────────────────────────────────────────────────────────────┐
│                        API Gateway                              │
└──────────────────────────┬──────────────────────────────────────┘
                           │ task.submit (NATS req/reply)
                           ▼
┌─────────────────────────────────────────────────────────────────┐
│                   scheduler/ package                            │
│                                                                 │
│  ┌──────────┐  ┌───────────┐  ┌──────────────────┐             │
│  │  Task    │  │  Agent    │  │    Migration     │             │
│  │  Router  │  │  Registry │  │    Controller    │             │
│  └────┬─────┘  └─────┬─────┘  └───────┬──────────┘             │
│       │              │                │                         │
│       │         NATS KV (AGENTS)      │                         │
│       │              │                │                         │
│  ┌────┴─────┐  ┌─────┴─────┐  ┌──────┴──────────┐             │
│  │  Host    │  │   Node    │  │   Scheduler     │             │
│  │  Manager │  │   Client  │  │   Service       │             │
│  └────┬─────┘  └─────┬─────┘  └─────────────────┘             │
│       │              │                                          │
│  NATS KV (HOSTS)     │ node.{host}.commands (NATS RPC)         │
└──────────────────────┼──────────────────────────────────────────┘
                       │
          ┌────────────┼────────────┐
          ▼            ▼            ▼
┌─────────────┐ ┌─────────────┐ ┌─────────────┐
│ Node Worker │ │ Node Worker │ │ Node Worker │
│  (host-1)   │ │  (host-2)   │ │  (host-3)   │
│             │ │             │ │             │
│ ┌─────────┐ │ │ ┌─────────┐ │ │ ┌─────────┐ │
│ │ vm/     │ │ │ │ vm/     │ │ │ │ vm/     │ │
│ │ package │ │ │ │ package │ │ │ │ package │ │
│ ├─────────┤ │ │ ├─────────┤ │ │ ├─────────┤ │
│ │Firecrack│ │ │ │Firecrack│ │ │ │Firecrack│ │
│ │er VMs   │ │ │ │er VMs   │ │ │ │er VMs   │ │
│ │┌───┐┌──┐│ │ │ │┌───┐   │ │ │ │┌───┐┌──┐│ │
│ ││ A ││ B││ │ │ ││ C │   │ │ │ ││ D ││ E││ │
│ │└───┘└──┘│ │ │ │└───┘   │ │ │ │└───┘└──┘│ │
│ └─────────┘ │ │ └─────────┘ │ │ └─────────┘ │
└─────────────┘ └─────────────┘ └─────────────┘
```

### Core Insight

SQLite's atomic commit gives you perfect migration boundaries for free. After each task, the agent calls `state.Commit()`. At that instant the entire agent state is a single consistent file on disk. Copy it, move it, restore it — the agent picks up exactly where it left off.

## Packages

### `agent/` — Core Agent Framework

The code that manages agent state and execution. In production, this runs inside each Firecracker microVM as an embedded process.

| File | Lines | Purpose |
|------|-------|---------|
| `state.go` | 780 | SQLite state manager — 6 tables, WAL mode, atomic commits |
| `runtime.go` | 783 | Execution loop — multi-turn LLM+tool, pause/resume, signal handling |
| `control.go` | 364 | HTTP control server — 10 REST endpoints for agent management |
| `llm.go` | 275 | LLM client interface — Anthropic Claude + mock implementation |
| `memory.go` | 425 | Memory compaction — heuristic + LLM knowledge extraction |

**State schema** (6 tables, all in one SQLite file):

```sql
conversations  (id, role, content, token_count, created_at, session_id, archived)
memory         (id, category, content, source, confidence, created_at, last_accessed)
tasks          (id, type, status, input, output, created_at, completed_at)
tool_calls     (id, task_id, tool_name, input, output, duration_ms, tokens_used, cost_cents, created_at)
discoveries    (id, content, topic, source_task_id, resolution, frequency, created_at)
config         (key, value)
```

**Control server endpoints:**

| Method | Path | Description |
|--------|------|-------------|
| GET | `/health` | Health check (503 if paused/shutting down) |
| GET | `/status` | Agent status, current task, idle time, state size |
| POST | `/task` | Submit a task for execution |
| POST | `/pause` | Graceful pause at next commit boundary |
| POST | `/resume` | Resume a paused agent |
| GET | `/state` | Export state as markdown or JSON |
| GET | `/state/db-info` | DB size, stats, compaction recommendation |
| POST | `/compact` | Trigger memory compaction |
| GET | `/discoveries` | Query discovered patterns |

**Runtime lifecycle:**

```
BOOTING → IDLE ←→ RUNNING → PAUSING → PAUSED
                         → SHUTTING_DOWN
```

Each task: fetch from queue → build context (system prompt + memories + discoveries + history) → multi-turn LLM loop (up to 10 turns with tool calls) → extract discoveries → `Commit()` → signal.

### `vm/` — VM Lifecycle Management

Manages Firecracker microVM creation, snapshotting, restoration, and destruction.

| File | Lines | Purpose |
|------|-------|---------|
| `types.go` | 80 | VMState, VMInfo, Snapshot structs, VMManager interface |
| `config.go` | 136 | FirecrackerConfig — 30+ fields covering all FC options |
| `mock_manager.go` | 405 | Filesystem-based VM simulation for development |
| `firecracker_manager.go` | 1,057 | Real Firecracker VM manager with jailer support |
| `firecracker_client.go` | 254 | HTTP-over-Unix-socket client for the Firecracker API |
| `snapshot_store.go` | 405 | Snapshot storage — local filesystem + S3/MinIO |

**VMManager interface** (implemented by both mock and real):

```go
type VMManager interface {
    CreateVM(agentID, customerID string, memoryMB, vcpus int) (*VMInfo, error)
    GetStateDBPath(vmID string) string
    CreateSnapshot(vmID string) (*Snapshot, error)
    RestoreFromSnapshot(snapshotID string, targetHostID string) (*VMInfo, error)
    DestroyVM(vmID string) error
    ListVMs() ([]map[string]any, error)
    ListSnapshots() ([]map[string]any, error)
}
```

The **FirecrackerVMManager** handles the full lifecycle: prepare ext4 drives → copy rootfs → inject secrets → launch Firecracker process → configure via REST API → start → health check. Supports jailer mode with chroot, UID/GID dropping, cgroups, and network namespaces.

**SnapshotStore interface** with local and S3 backends:

```go
type SnapshotStore interface {
    Upload(ctx context.Context, agentID, snapshotID, localDir string) error
    Download(ctx context.Context, agentID, snapshotID, localDir string) error
    Exists(ctx context.Context, agentID, snapshotID string) (bool, error)
    List(ctx context.Context, agentID string) ([]string, error)
    Delete(ctx context.Context, agentID, snapshotID string) error
}
```

### `scheduler/` — Multi-Agent Orchestration

A NATS-based control plane that manages a fleet of agent VMs across multiple hosts.

| File | Lines | Purpose |
|------|-------|---------|
| `config.go` | 123 | NATSConfig, SchedulerConfig, NodeWorkerConfig |
| `nats_client.go` | 217 | NATS wrapper — JetStream streams, KV buckets, pub/sub |
| `kvstore.go` | ~80 | KVStore interface + in-memory impl for testing |
| `registry.go` | 253 | Agent registry — NATS KV with O(1) customer→agent lookup |
| `host_manager.go` | 274 | Host inventory — resource tracking, least-loaded placement |
| `node_client.go` | 168 | NATS RPC proxy — coordinator→worker commands |
| `task_router.go` | 335 | Task routing — resolve agent, create/wake as needed, forward |
| `migration.go` | 492 | Live migration, idle suspend, host drain |
| `node_worker.go` | 563 | Per-host worker — manages local VMs and embedded agents |
| `service.go` | 285 | Composition root — wires everything, health check loop |

**NATS topology:**

```
agent.{id}.inbox       JetStream work queue — task delivery
agent.{id}.events      Core pub/sub — commit, idle_timeout, health
scheduler.commands     JetStream — migrate, suspend, drain commands
scheduler.events       Core pub/sub — agent_migrated, agent_suspended
task.submit            Req/reply — API gateway → scheduler
node.{host}.commands   Req/reply — scheduler → worker RPC

NATS KV Buckets:
  AGENTS    agent_id → AgentRecord JSON (+ reverse index for customer lookup)
  HOSTS     host_id → HostRecord JSON
```

## Key Flows

### Task Execution

```
Client → task.submit (NATS req/reply)
  → TaskRouter resolves agent (create if new, wake if suspended)
  → HTTP POST /task to agent ControlServer
  → Agent: LLM calls → tool use → state.Commit()
  → Agent publishes commit event via NATS
```

### Live Migration

```
Scheduler decides to migrate (drain, rebalance, manual command)
  → POST /pause to agent ControlServer
  → Wait for commit event on agent.{id}.events
  → Snapshot VM: pause FC → copy state.db + memory → upload to S3
  → Destroy VM on source host, release resources
  → Restore on target: download from S3 → launch new FC → load snapshot
  → Fresh secrets injected (never in snapshots)
  → Agent resumes — doesn't know it moved
```

### Idle Suspend / Cold Restore

```
Agent idle > 5 minutes → publishes idle_timeout event
  → MigrationController: pause → commit → snapshot → destroy
  → Registry: status=SUSPENDED, snapshot_id saved

Next task for same customer:
  → TaskRouter: find_by_customer → status=SUSPENDED
  → Download snapshot from S3 → restore VM → forward task
```

## Quick Start

```bash
# Build
go build ./cmd/vmagent-scheduler/
go build ./cmd/vmagent-worker/

# Run scheduler (connects to NATS, falls back to local mode)
./vmagent-scheduler -vm-mode mock

# Run worker on a host
./vmagent-worker -host-id host-1 -vm-mode mock -nats-url nats://localhost:4222

# With real NATS
docker run -d --name nats -p 4222:4222 nats:latest -js
./vmagent-scheduler -nats-url nats://localhost:4222
./vmagent-worker -host-id host-1 -nats-url nats://localhost:4222
```

### CLI Flags

**vmagent-scheduler:**
```
-nats-url          NATS server URL (default: nats://localhost:4222)
-scheduler-id      Scheduler instance ID (default: scheduler-1)
-vm-mode           VM manager mode: mock or firecracker (default: mock)
-idle-suspend      Enable idle agent suspension (default: true)
-idle-timeout      Seconds before suspending idle agents (default: 300)
-health-interval   Health check interval in seconds (default: 30)
```

**vmagent-worker:**
```
-nats-url          NATS server URL (default: nats://localhost:4222)
-host-id           Host identifier (default: hostname)
-host-ip           Host IP for agent control URLs (default: 127.0.0.1)
-vm-mode           VM manager mode: mock or firecracker (default: mock)
-port-base         Starting port for agent control servers (default: 9100)
-memory            Total memory MB available for VMs (default: 4096)
-vcpus             Total vCPUs available for VMs (default: 8)
-snapshot-backend  Snapshot storage: local or s3 (default: s3)
-s3-bucket         S3 bucket for snapshots (default: agent-snapshots)
-s3-endpoint       S3 endpoint URL (default: http://localhost:9000)
```

## Testing

```bash
go test ./... -v
```

150 tests covering all three packages. Tests use in-memory KV stores, mock VM managers, and httptest servers — no external dependencies required.

## Observability

### Dashboard

The scheduler serves a built-in web dashboard at the API listen address (default `:8080`).

```bash
# Build and run with dashboard
make build
./bin/vmagent-scheduler -api-addr :8080
# Open http://localhost:8080
```

Pages: Cluster Overview, Hosts, Agents, Task Activity, Migration Log.

### Prometheus Metrics

Both scheduler and worker expose `/metrics` in Prometheus text format:

- Scheduler: on the API listen address (default `:8080/metrics`)
- Worker: on the metrics address (default `:9090/metrics`)

Metrics include: `tasks_submitted`, `tasks_completed`, `tasks_failed`, `task_duration_ms`, `vms_created`, `vms_destroyed`, `snapshots_created`, `snapshots_restored`, `migrations_started`, `migrations_completed`, `migrations_failed`, `suspensions`, `drains`.

### REST API

JSON API at `/api/v1/`:

| Endpoint | Description |
|----------|-------------|
| `GET /api/v1/overview` | Cluster summary |
| `GET /api/v1/hosts` | Host list with resources |
| `GET /api/v1/agents` | Agent list with status |
| `GET /api/v1/tasks/recent` | Recent task events |
| `GET /api/v1/migrations/recent` | Recent migration events |
| `GET /api/v1/metrics/timeseries` | Time-series data for charts |

### Building the Dashboard

```bash
make build-dashboard  # Build React app
make embed-dashboard  # Copy to observability/dashboard_dist/
make build-go         # Build Go binaries
# Or all at once:
make build
```

## Design Decisions

**SQLite as the state primitive.** Single file, atomic commits, snapshots via filesystem copy. Queryable, compactable, exportable. The migration boundary is simply "after `Commit()`".

**Commit boundaries as the migration primitive.** The agent signals "clean state" after each task. Snapshotting only happens at these boundaries. No distributed transactions, no split-brain.

**NATS as the nervous system.** One dependency covers: request/reply (task submission), pub/sub (events), KV (registry, host inventory), JetStream (durable task queues). Replaces what would otherwise be Redis + Kafka + a database.

**KVStore interface for testability.** The registry and host manager depend on a `KVStore` interface, not NATS directly. Tests use `MemoryKVStore`. Production uses `NATSKVAdapter`. Zero test infrastructure needed.

**VMManager interface for flexibility.** `MockVMManager` (filesystem directories) and `FirecrackerVMManager` (real VMs) share one interface. Development and CI use mock mode. Production uses Firecracker.

**Discoveries table is the real product.** Tracks recurring questions and resolutions with frequency counts. Survives conversation archival and memory compaction. Aggregatable across agents for org-level insights.

## Dependencies

| Package | Purpose |
|---------|---------|
| `modernc.org/sqlite` | Pure-Go SQLite (no CGO) |
| `github.com/nats-io/nats.go` | NATS client + JetStream + KV |
| `github.com/aws/aws-sdk-go-v2` | S3 snapshot storage |
| `net/http` (stdlib) | Control server + HTTP clients |
| `database/sql` (stdlib) | SQLite access |
| `os/signal` (stdlib) | Graceful shutdown |

## VM Specs (Production)

| Resource | Value |
|----------|-------|
| RAM | 256MB per agent (API-only, no model weights) |
| vCPU | 0.5–1 per agent |
| Rootfs | Alpine + Python + agent runtime (~50MB) |
| Boot | <5ms snapshot restore, ~125ms cold boot |
| Networking | Outbound only (LLM APIs, S3) |
| Isolation | Firecracker jailer + seccomp + cgroups + namespaces |

## Security Model

- **Secrets never touch state.** API keys injected via tmpfs at VM boot. Not in snapshots, not in SQLite. Fresh credentials on every restore.
- **VM isolation.** Each agent in its own Firecracker microVM with separate kernel, seccomp filters, and cgroup limits.
- **Network isolation.** Outbound-only networking. Control server on Unix socket or vsock (not exposed to network).
- **State boundaries.** Host never opens agent's SQLite directly — all interaction via HTTP control API.

## License

MIT
