# Port vmagent to Go — Implementation Plan

> **For Claude:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Port the Python vmagent system (agent, vm, scheduler packages) to idiomatic Go, preserving all functionality.

**Architecture:** Three Go packages mirroring Python: `agent/` (SQLite state, runtime loop, HTTP control, LLM client, memory compaction), `vm/` (mock + Firecracker VM management, snapshot stores), `scheduler/` (NATS-based orchestration, registry, host management, migration, task routing). Each package gets its own interfaces. The `guest_init.py` files are NOT ported — they stay Python inside the VM rootfs.

**Tech Stack:** Go 1.22+, `modernc.org/sqlite` (pure Go SQLite), `net/http` (control server + clients), `github.com/nats-io/nats.go` (NATS + JetStream + KV), `github.com/aws/aws-sdk-go-v2` (S3 snapshots), `github.com/anthropics/anthropic-sdk-go` (LLM)

**Source reference:** `/home/tgruben/vmagent/agent-microvm/` (Python original)

---

## Package Layout

```
vmagent-go/
├── go.mod
├── go.sum
├── cmd/
│   ├── vmagent-scheduler/main.go    # Scheduler service entry point
│   └── vmagent-worker/main.go       # Node worker entry point
├── agent/
│   ├── state.go          # SQLite state manager
│   ├── state_test.go
│   ├── runtime.go         # Agent execution loop
│   ├── runtime_test.go
│   ├── control.go         # HTTP control server
│   ├── control_test.go
│   ├── llm.go             # LLM client interface + Anthropic + Mock
│   ├── llm_test.go
│   ├── memory.go          # Memory compaction
│   └── memory_test.go
├── vm/
│   ├── types.go           # VMState, VMInfo, Snapshot, interfaces
│   ├── config.go          # FirecrackerConfig
│   ├── mock_manager.go    # MockVMManager
│   ├── mock_manager_test.go
│   ├── firecracker_manager.go  # FirecrackerVMManager
│   ├── firecracker_client.go   # HTTP-over-Unix-socket FC API
│   ├── firecracker_client_test.go
│   ├── snapshot_store.go  # SnapshotStore interface + Local + S3
│   └── snapshot_store_test.go
├── scheduler/
│   ├── config.go          # NATSConfig, SchedulerConfig, NodeWorkerConfig
│   ├── nats_client.go     # NATS wrapper
│   ├── nats_client_test.go
│   ├── registry.go        # AgentRecord + AgentRegistry (NATS KV)
│   ├── registry_test.go
│   ├── host_manager.go    # HostRecord + HostManager (NATS KV)
│   ├── host_manager_test.go
│   ├── task_router.go     # Task routing + agent lifecycle
│   ├── task_router_test.go
│   ├── migration.go       # Migration, suspend, drain
│   ├── migration_test.go
│   ├── node_client.go     # NATS RPC proxy
│   ├── node_worker.go     # Per-host worker process
│   ├── node_worker_test.go
│   └── service.go         # Composition root
└── docs/
    └── plans/
        └── 2025-07-15-port-vmagent-to-go.md
```

---

## Dependency Mapping (Python → Go)

| Python | Go | Notes |
|--------|-----|-------|
| `sqlite3` (stdlib) | `modernc.org/sqlite` | Pure Go, no CGO needed |
| `asyncio` | goroutines + `context.Context` + channels | |
| `aiohttp` server | `net/http` | stdlib |
| `aiohttp` client | `net/http.Client` | stdlib |
| `anthropic` SDK | `github.com/anthropics/anthropic-sdk-go` | |
| `nats-py` | `github.com/nats-io/nats.go` | JetStream + KV |
| `boto3` | `github.com/aws/aws-sdk-go-v2` | S3 only |
| `signal` | `os/signal` | |
| `asyncio.Event` | `chan struct{}` or `sync.Cond` | |
| `asyncio.Queue` | `chan` | |
| `dataclass` | struct | |
| `Enum(str)` | `type X string` + `const` | |

---

## Concurrency Mapping

| Python Pattern | Go Pattern |
|---------------|------------|
| `async def run()` main loop | `func (r *Runtime) Run(ctx context.Context) error` |
| `asyncio.Event` for commit waiters | `chan struct{}` per agent, closed on commit |
| `asyncio.Queue` for task queue | `chan *Task` (buffered) |
| `asyncio.create_task(bg_loop)` | `go func() { ... }` with `ctx` cancel |
| `asyncio.wait_for(ev, timeout)` | `select { case <-ch: case <-time.After(t): }` |
| `aiohttp.ClientSession` | `*http.Client` (reused, with timeout) |
| Signal handlers (SIGUSR1, SIGTERM) | `signal.Notify` + channel |

---
## Task 1: Project Scaffolding

**Files:**
- Create: `go.mod`
- Create: `agent/doc.go`, `vm/doc.go`, `scheduler/doc.go`
- Create: `cmd/vmagent-scheduler/main.go`, `cmd/vmagent-worker/main.go`

**Step 1: Initialize module**
```bash
cd /home/tgruben/vmagent-go
git init
go mod init github.com/tgruben/vmagent-go
```

**Step 2: Create package doc files**

`agent/doc.go`:
```go
// Package agent implements the core agent framework: SQLite state,
// runtime execution loop, HTTP control server, LLM client, and memory compaction.
package agent
```

`vm/doc.go`:
```go
// Package vm manages Firecracker microVM lifecycle: creation, snapshotting,
// restoration, and destruction. Includes mock and real implementations.
package vm
```

`scheduler/doc.go`:
```go
// Package scheduler provides multi-agent orchestration via NATS:
// agent registry, host management, task routing, and live migration.
package scheduler
```

**Step 3: Create stub main files**

`cmd/vmagent-scheduler/main.go`:
```go
package main

import "fmt"

func main() {
	fmt.Println("vmagent-scheduler")
}
```

`cmd/vmagent-worker/main.go`:
```go
package main

import "fmt"

func main() {
	fmt.Println("vmagent-worker")
}
```

**Step 4: Add initial dependencies**
```bash
go get modernc.org/sqlite
go get github.com/nats-io/nats.go
go get github.com/aws/aws-sdk-go-v2
go get github.com/aws/aws-sdk-go-v2/service/s3
go get github.com/aws/aws-sdk-go-v2/config
```

**Step 5: Verify build**
```bash
go build ./...
```
Expected: clean build, no errors.

**Step 6: Commit**
```bash
git add -A
git commit -m "feat: project scaffolding with module, packages, and deps"
```

---

## Task 2: Agent State Types & SQLite Manager

**Port of:** `agent/state.py` (264 lines)
**Files:**
- Create: `agent/state.go`
- Create: `agent/state_test.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/agent/state.py`

### Types to define:

```go
type TaskStatus string
const (
	TaskPending  TaskStatus = "pending"
	TaskRunning  TaskStatus = "running"
	TaskDone     TaskStatus = "done"
	TaskFailed   TaskStatus = "failed"
)

type Role string
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleSystem    Role = "system"
)

type Message struct {
	ID         int64   `json:"id"`
	Role       Role    `json:"role"`
	Content    string  `json:"content"`
	SessionID  string  `json:"session_id"`
	TokenCount int     `json:"token_count"`
	CreatedAt  float64 `json:"created_at"`
}

type Task struct {
	ID          int64          `json:"id"`
	Type        string         `json:"type"`
	Input       map[string]any `json:"input"`
	Status      TaskStatus     `json:"status"`
	Output      map[string]any `json:"output,omitempty"`
	CreatedAt   float64        `json:"created_at"`
	CompletedAt float64        `json:"completed_at,omitempty"`
}

type Discovery struct {
	ID           int64   `json:"id"`
	Content      string  `json:"content"`
	Topic        string  `json:"topic"`
	SourceTaskID int64   `json:"source_task_id,omitempty"`
	Resolution   string  `json:"resolution,omitempty"`
	Frequency    int     `json:"frequency"`
	CreatedAt    float64 `json:"created_at"`
}

type MemoryEntry struct {
	ID           int64   `json:"id"`
	Category     string  `json:"category"`
	Content      string  `json:"content"`
	Source       string  `json:"source"`
	Confidence   float64 `json:"confidence"`
	CreatedAt    float64 `json:"created_at"`
	LastAccessed float64 `json:"last_accessed"`
}
```

### AgentState struct:

```go
type AgentState struct {
	db    *sql.DB
	dirty bool
	dbPath string
}

func NewAgentState(dbPath string) (*AgentState, error)
func (s *AgentState) Initialize(customerID, orgID string) error
func (s *AgentState) SetConfig(key string, value any) error
func (s *AgentState) GetConfig(key string) (any, error)
func (s *AgentState) AddMessage(role Role, content, sessionID string, tokenCount int) (int64, error)
func (s *AgentState) GetConversation(sessionID string, limit int) ([]map[string]any, error)
func (s *AgentState) GetRecentMessages(limit int) ([]map[string]any, error)
func (s *AgentState) ArchiveConversations(beforeTimestamp float64) (int, error)
func (s *AgentState) ConversationStats() (map[string]any, error)
func (s *AgentState) CreateTask(taskType string, taskInput map[string]any) (int64, error)
func (s *AgentState) UpdateTask(taskID int64, status TaskStatus, output map[string]any) error
func (s *AgentState) GetPendingTasks() ([]map[string]any, error)
func (s *AgentState) GetTask(taskID int64) (map[string]any, error)
func (s *AgentState) RecordToolCall(taskID int64, toolName string, toolInput, output map[string]any, durationMS, tokensUsed int, costCents float64) (int64, error)
func (s *AgentState) GetToolUsageStats() ([]map[string]any, error)
func (s *AgentState) AddDiscovery(content, topic string, sourceTaskID int64, resolution string) (int64, error)
func (s *AgentState) GetTopDiscoveries(limit int) ([]map[string]any, error)
func (s *AgentState) FindDiscoveries(topic string) ([]map[string]any, error)
func (s *AgentState) AddMemory(category, content, source string, confidence float64) (int64, error)
func (s *AgentState) GetMemories(category string, limit int) ([]map[string]any, error)
func (s *AgentState) TouchMemory(memoryID int64) error
func (s *AgentState) Commit() error
func (s *AgentState) IsDirty() bool
func (s *AgentState) ExportMarkdown() (string, error)
func (s *AgentState) DBSizeBytes() (int64, error)
func (s *AgentState) Close() error
```

**Key behaviors:**
- Constructor opens SQLite with WAL mode, `synchronous=NORMAL`
- Creates 6 tables + 5 indexes (same DDL as Python)
- `AddDiscovery` deduplicates by (topic, content), bumps frequency
- `Commit()` only commits if dirty flag is set
- `ExportMarkdown()` renders all tables as markdown

**Step 1:** Write tests covering: create state, add message, get conversation, create/update task, add/find discovery (dedup), add/get memory, commit, export markdown, db size.

**Step 2:** Run tests, verify they fail.

**Step 3:** Implement `AgentState` matching Python behavior exactly.

**Step 4:** Run tests, verify pass.

**Step 5:** Commit.
```bash
git add agent/state.go agent/state_test.go
git commit -m "feat(agent): SQLite state manager with 6 tables"
```

---

## Task 3: LLM Client Interface + Mock + Anthropic

**Port of:** `agent/llm.py` (139 lines)
**Files:**
- Create: `agent/llm.go`
- Create: `agent/llm_test.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/agent/llm.py`

### Types:

```go
type LLMResponse struct {
	Content    string           `json:"content"`
	ToolCalls  []LLMToolCall    `json:"tool_calls"`
	Usage      LLMUsage         `json:"usage"`
	CostCents  float64          `json:"cost_cents"`
}

type LLMToolCall struct {
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

type LLMUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

type LLMClient interface {
	Chat(ctx context.Context, messages []map[string]any, model string) (*LLMResponse, error)
}
```

### Implementations:

**`MockLLMClient`** — returns `"[Mock response to: {last_user_msg[:50]}...]"` with 100 tokens, 0.01 cost.

**`AnthropicLLMClient`** — uses `github.com/anthropics/anthropic-sdk-go`. API key resolution: constructor param → `ANTHROPIC_API_KEY` env → secrets file at `/tmp/secrets/anthropic_api_key`.

Pricing map:
```go
var pricing = map[string][2]float64{
	"claude-sonnet-4-20250514": {300, 1500},   // cents per M tokens
	"claude-opus-4-20250514":   {1500, 7500},
	"claude-haiku-4-20250514":  {80, 400},
}
```

**Step 1:** Write tests: MockLLMClient returns expected format; AnthropicLLMClient constructor resolves API key from env.
**Step 2:** Run tests, verify fail.
**Step 3:** Implement MockLLMClient and AnthropicLLMClient.
**Step 4:** Run tests, verify pass.
**Step 5:** Commit.
```bash
git add agent/llm.go agent/llm_test.go
git commit -m "feat(agent): LLM client interface with mock and Anthropic implementations"
```

---

## Task 4: Agent Runtime

**Port of:** `agent/runtime.py` (337 lines)
**Files:**
- Create: `agent/runtime.go`
- Create: `agent/runtime_test.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/agent/runtime.py`

### Types:

```go
type AgentStatus string
const (
	StatusBooting     AgentStatus = "booting"
	StatusIdle        AgentStatus = "idle"
	StatusRunning     AgentStatus = "running"
	StatusPausing     AgentStatus = "pausing"
	StatusPaused      AgentStatus = "paused"
	StatusShuttingDown AgentStatus = "shutting_down"
)

type AgentConfig struct {
	StateDBPath        string
	CustomerID         string
	OrgID              string
	IdleTimeoutSeconds float64 // default 300
	MaxTaskRetries     int     // default 3
	CommitNotifyURL    string
	Model              string  // default "claude-sonnet-4-20250514"
	SharedDataPath     string
	EventPublisher     func(ctx context.Context, event map[string]any) error
}

type Tool interface {
	Name() string
	Description() string
	Execute(ctx context.Context, input map[string]any, toolCtx map[string]any) (map[string]any, error)
}

type AgentRuntime struct { /* fields */ }
```

### Methods:

```go
func NewAgentRuntime(config AgentConfig, llmClient LLMClient) (*AgentRuntime, error)
func (r *AgentRuntime) RegisterTool(tool Tool)
func (r *AgentRuntime) OnCommit(callback func())
func (r *AgentRuntime) Run(ctx context.Context) error   // main loop
func (r *AgentRuntime) SubmitTask(ctx context.Context, taskType string, input map[string]any) (int64, error)
func (r *AgentRuntime) RequestPause()
func (r *AgentRuntime) GetStatus() map[string]any
```

### Key behaviors:
- Main loop: BOOTING → IDLE ↔ RUNNING → PAUSING → PAUSED / SHUTTING_DOWN
- Task queue via `chan` (buffered)
- Multi-turn LLM+tool loop (max 10 turns)
- Context building: system prompt + shared knowledge + memories + discoveries + history (limit 30)
- Discovery extraction: heuristic keyword scan ("how to", "error", "not working")
- Signal handling: `SIGUSR1` → pause, `SIGTERM` → shutdown via `signal.Notify`
- Commit callbacks + optional NATS event + optional HTTP POST notification
- Idle timeout fires after `IdleTimeoutSeconds` of no tasks

**Step 1:** Write tests: create runtime with mock LLM, submit task, verify state transitions, verify task completes, verify commit callback fires.
**Step 2:** Run tests, verify fail.
**Step 3:** Implement AgentRuntime.
**Step 4:** Run tests, verify pass.
**Step 5:** Commit.
```bash
git add agent/runtime.go agent/runtime_test.go
git commit -m "feat(agent): runtime execution loop with task queue and LLM integration"
```

---

## Task 5: HTTP Control Server

**Port of:** `agent/control.py` (198 lines)
**Files:**
- Create: `agent/control.go`
- Create: `agent/control_test.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/agent/control.py`

### ControlServer struct:

```go
type ControlServer struct {
	runtime   *AgentRuntime
	compactor *MemoryCompactor
	scheduler *CompactionScheduler
	server    *http.Server
	addr      string
}

func NewControlServer(runtime *AgentRuntime, opts ...ControlOption) *ControlServer
func (s *ControlServer) Start(ctx context.Context) error
func (s *ControlServer) Stop(ctx context.Context) error
```

### Endpoints (10 routes, same as Python):

| Method | Path | Handler |
|--------|------|---------|
| GET | `/health` | 200 if not paused/shutting_down, else 503 |
| GET | `/status` | `runtime.GetStatus()` |
| POST | `/task` | `{type, input: {message, session_id}}` → submit task |
| POST | `/pause` | `runtime.RequestPause()` |
| POST | `/resume` | Clear pause if PAUSED, else 409 |
| GET | `/state` | Export markdown (or JSON with `?format=json`) |
| GET | `/state/db-info` | DB size, conversation stats, tool usage, should_compact |
| POST | `/compact` | `{max_age_seconds, dry_run}` → run compaction |
| GET | `/discoveries` | `?limit=20&topic=...` |

### Transport options via `ControlOption`:
- `WithAddr(addr string)` — TCP (default `:8080`)
- `WithUnixSocket(path string)` — Unix domain socket
- `WithVsock(cid, port uint32)` — AF_VSOCK (Linux only, build-tagged)

**Step 1:** Write tests using `httptest.NewServer`: health returns 200, submit task returns 201, pause/resume flow, status returns JSON.
**Step 2:** Run tests, verify fail.
**Step 3:** Implement ControlServer.
**Step 4:** Run tests, verify pass.
**Step 5:** Commit.
```bash
git add agent/control.go agent/control_test.go
git commit -m "feat(agent): HTTP control server with 10 endpoints"
```

---

## Task 6: Memory Compaction

**Port of:** `agent/memory.py` (267 lines)
**Files:**
- Create: `agent/memory.go`
- Create: `agent/memory_test.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/agent/memory.py`

### Types:

```go
type MemoryCompactor struct {
	state     *AgentState
	llmClient LLMClient // optional, nil = heuristic only
}

func NewMemoryCompactor(state *AgentState, llmClient LLMClient) *MemoryCompactor
func (c *MemoryCompactor) Compact(ctx context.Context, maxAgeSeconds float64, dryRun bool) (map[string]any, error)

type CompactionScheduler struct {
	compactor *MemoryCompactor
	state     *AgentState
}

func NewCompactionScheduler(compactor *MemoryCompactor, state *AgentState) *CompactionScheduler
func (s *CompactionScheduler) ShouldCompact() (bool, error)
func (s *CompactionScheduler) MaybeCompact(ctx context.Context) (map[string]any, error)
```

### Key behaviors:
- Groups old unarchived conversations by session
- Heuristic extraction: scans for "how do i"/"how to" → discovery; "i use"/"we have" → memory
- LLM extraction: sends conversation to LLM with JSON extraction prompt, falls back to heuristic
- Thresholds: DB > 10MB, messages > 500, time > 24h

**Step 1:** Write tests: heuristic extraction finds discoveries/memories, compact archives conversations, scheduler triggers correctly.
**Step 2:** Run tests, verify fail.
**Step 3:** Implement.
**Step 4:** Run tests, verify pass.
**Step 5:** Commit.
```bash
git add agent/memory.go agent/memory_test.go
git commit -m "feat(agent): memory compaction with heuristic and LLM extraction"
```

---

## Task 7: VM Types & Interfaces

**Port of:** `vm/__init__.py`, `vm/config.py`, types from `vm/manager.py`
**Files:**
- Create: `vm/types.go`
- Create: `vm/config.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/vm/config.py`, `/home/tgruben/vmagent/agent-microvm/vm/manager.py` (types only)

### Types:

```go
type VMState string
const (
	VMCreating     VMState = "creating"
	VMRunning      VMState = "running"
	VMPaused       VMState = "paused"
	VMSnapshotting VMState = "snapshotting"
	VMStopped      VMState = "stopped"
	VMRestoring    VMState = "restoring"
)

type VMInfo struct {
	VMID         string  `json:"vm_id"`
	AgentID      string  `json:"agent_id"`
	CustomerID   string  `json:"customer_id"`
	State        VMState `json:"state"`
	HostID       string  `json:"host_id"`
	CreatedAt    float64 `json:"created_at"`
	MemoryMB     int     `json:"memory_mb"`
	VCPUs        int     `json:"vcpus"`
	PID          int     `json:"pid,omitempty"`
	SnapshotPath string  `json:"snapshot_path,omitempty"`
}

type Snapshot struct {
	SnapshotID  string         `json:"snapshot_id"`
	AgentID     string         `json:"agent_id"`
	VMID        string         `json:"vm_id"`
	StateDBPath string         `json:"state_db_path"`
	MemoryPath  string         `json:"memory_path"`
	Metadata    map[string]any `json:"metadata"`
	CreatedAt   float64        `json:"created_at"`
	SizeBytes   int64          `json:"size_bytes"`
}

// VMManager is the interface both MockVMManager and FirecrackerVMManager implement.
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

### FirecrackerConfig (30+ fields, all with defaults):
Port the dataclass from `vm/config.py` as a Go struct with a `DefaultFirecrackerConfig()` constructor that sets all defaults.

**Step 1:** Write types, interfaces, config with defaults.
**Step 2:** Verify build: `go build ./vm/...`
**Step 3:** Commit.
```bash
git add vm/types.go vm/config.go
git commit -m "feat(vm): types, interfaces, and FirecrackerConfig"
```

---

## Task 8: Mock VM Manager

**Port of:** `MockVMManager` from `vm/manager.py` (~200 lines of the 1130)
**Files:**
- Create: `vm/mock_manager.go`
- Create: `vm/mock_manager_test.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/vm/manager.py` (MockVMManager class)

### Key behaviors:
- Filesystem-based simulation (directories, not real VMs)
- `CreateVM`: create dir at `{baseDir}/{vmID}/state/`, inject secrets from env, track in `map[string]*VMInfo`
- `GetStateDBPath`: returns `{baseDir}/{vmID}/state/state.db`
- `CreateSnapshot`: copy state.db + WAL/SHM to snapshot dir, write metadata.json, create fake memory dump
- `RestoreFromSnapshot`: copy state back to new VM dir, inject fresh secrets
- `DestroyVM`: `os.RemoveAll` + remove from tracking
- `ListVMs/ListSnapshots`: return summaries with computed uptime
- Secret injection: reads `ANTHROPIC_API_KEY`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN` from env

**Step 1:** Write tests: create VM, verify dirs exist, snapshot, restore, verify state.db copied, destroy.
**Step 2:** Run tests, verify fail.
**Step 3:** Implement MockVMManager.
**Step 4:** Run tests, verify pass.
**Step 5:** Commit.
```bash
git add vm/mock_manager.go vm/mock_manager_test.go
git commit -m "feat(vm): mock VM manager with filesystem simulation"
```

---

## Task 9: Firecracker Client

**Port of:** `vm/firecracker_client.py` (200 lines)
**Files:**
- Create: `vm/firecracker_client.go`
- Create: `vm/firecracker_client_test.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/vm/firecracker_client.py`

### Types:

```go
type FirecrackerAPIError struct {
	Status int
	Reason string
	Body   string
}

type FirecrackerClient struct {
	socketPath string
	timeout    time.Duration
	httpClient *http.Client
}

func NewFirecrackerClient(socketPath string, timeout time.Duration) *FirecrackerClient
```

### Methods (13, 1:1 with Python):
```go
func (c *FirecrackerClient) SetBootSource(kernelPath, bootArgs string) error
func (c *FirecrackerClient) SetMachineConfig(vcpus, memMB int) error
func (c *FirecrackerClient) AddDrive(id, path string, isRoot, isReadOnly bool) error
func (c *FirecrackerClient) AddNetworkInterface(id, hostDev string, guestMAC string) error
func (c *FirecrackerClient) SetVsock(guestCID int, udsPath string) error
func (c *FirecrackerClient) Start() error
func (c *FirecrackerClient) SendCtrlAltDel() error
func (c *FirecrackerClient) Pause() error
func (c *FirecrackerClient) Resume() error
func (c *FirecrackerClient) CreateSnapshot(snapshotPath, memFilePath string) error
func (c *FirecrackerClient) LoadSnapshot(snapshotPath, memFilePath string, resumeVM bool) error
func (c *FirecrackerClient) GetInstanceInfo() (map[string]any, error)
func (c *FirecrackerClient) WaitReady(ctx context.Context) error  // 20 retries, 500ms apart
```

### Key impl detail:
Use `net.Dial("unix", socketPath)` via `http.Transport{DialContext: ...}` for Unix socket HTTP.

**Step 1:** Write tests using a mock HTTP server on a Unix socket.
**Step 2:** Run tests, verify fail.
**Step 3:** Implement FirecrackerClient.
**Step 4:** Run tests, verify pass.
**Step 5:** Commit.
```bash
git add vm/firecracker_client.go vm/firecracker_client_test.go
git commit -m "feat(vm): Firecracker REST API client over Unix socket"
```

---

## Task 10: Snapshot Store (Local + S3)

**Port of:** `vm/snapshot_store.py` (204 lines)
**Files:**
- Create: `vm/snapshot_store.go`
- Create: `vm/snapshot_store_test.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/vm/snapshot_store.py`

### Interface + Types:

```go
type SnapshotStoreConfig struct {
	Backend       string // "local" or "s3"
	LocalPath     string
	S3Bucket      string
	S3Prefix      string
	S3Region      string
	S3EndpointURL string
}

type SnapshotStore interface {
	Upload(ctx context.Context, agentID, snapshotID, localDir string) error
	Download(ctx context.Context, agentID, snapshotID, localDir string) error
	Exists(ctx context.Context, agentID, snapshotID string) (bool, error)
	List(ctx context.Context, agentID string) ([]string, error)
	Delete(ctx context.Context, agentID, snapshotID string) error
}

func NewSnapshotStore(config SnapshotStoreConfig) (SnapshotStore, error)
```

### Implementations:
- **`LocalSnapshotStore`**: uses `os.CopyFS` / filepath walking. Layout: `{basePath}/{agentID}/{snapshotID}/{file}`.
- **`S3SnapshotStore`**: uses `aws-sdk-go-v2`. Creates bucket if missing. Upload iterates files, download uses `ListObjectsV2`, delete uses `DeleteObjects` batch.

**Step 1:** Write tests for LocalSnapshotStore (upload, download, exists, list, delete).
**Step 2:** Run tests, verify fail.
**Step 3:** Implement both stores + factory.
**Step 4:** Run tests, verify pass. (S3 tests can be skipped without endpoint.)
**Step 5:** Commit.
```bash
git add vm/snapshot_store.go vm/snapshot_store_test.go
git commit -m "feat(vm): snapshot store interface with local and S3 backends"
```

---

## Task 11: Firecracker VM Manager

**Port of:** `FirecrackerVMManager` from `vm/manager.py` (~900 lines)
**Files:**
- Create: `vm/firecracker_manager.go`

**Reference:** `/home/tgruben/vmagent/agent-microvm/vm/manager.py` (FirecrackerVMManager class)

### Key behaviors:
- Full VM lifecycle: create (prepare drives, launch FC process, configure via API, start, health check), snapshot (pause, FC API, copy drives, upload to store), restore (download, launch, load snapshot API), destroy (graceful shutdown, cleanup TAP, cleanup jailer chroot)
- Uses `FirecrackerClient` for API calls
- Uses `SnapshotStore` for snapshot persistence
- Shells out to: `ip tuntap`, `mkfs.ext4`, `firecracker`/`jailer` binaries
- Jailer support: chroot, UID/GID, cgroups, netns
- Health check via vsock or TCP
- Process tracking via `exec.Cmd`

### Factory:
```go
func NewVMManager(mode string, baseDir, snapshotDir string, config *FirecrackerConfig) (VMManager, error)
```
Returns MockVMManager or FirecrackerVMManager.

**Step 1:** Implement FirecrackerVMManager (no unit tests — requires real Firecracker). Match Python logic method-by-method.
**Step 2:** Verify build: `go build ./vm/...`
**Step 3:** Commit.
```bash
git add vm/firecracker_manager.go
git commit -m "feat(vm): Firecracker VM manager with jailer support"
```

---

