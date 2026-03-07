# Demo: Ticket Triage Pipeline with Live Migration

An AI agent classifies 20 support tickets using a real LLM (Ollama). Mid-way
through, we live-migrate it to a second physical host. It resumes exactly
where it left off — no tickets lost, no tickets duplicated.

Two modes:

| Mode | Agent runs in | Migration transfers | Cross-CPU? |
|------|---------------|--------------------|-----------|
| **Mock** | Goroutine inside worker process | `state.db` file (SQLite) | N/A |
| **Firecracker** | Real microVM with own kernel | `state.ext4` drive image (SQLite inside) | ✅ Yes |

---

> **⚠️  Why not Firecracker VM snapshots?**
>
> Firecracker can snapshot an entire VM (CPU registers, RAM, disk) and
> restore it in <500ms. But **VM snapshots require identical CPUs on source
> and target.** The snapshot encodes TSC frequency, MSR state, and CPUID
> leaves. Restoring on a different CPU model — even a different generation
> of the same Intel family — fails with `Could not set TSC scaling`.
>
> This project uses **application-level migration** instead: copy the
> SQLite state drive (64 MB), boot a fresh VM on the target, let the
> guest-agent resume from the existing database. Works across any CPU.
> This is the whole point of the commit-boundary architecture.

## Architecture

```
┌──────────────────────────────────────────────────────────────────────────┐
│                        Scheduler (Machine A)                           │
│                                                                        │
│  TaskRouter ─────── receives task.submit via NATS req/reply            │
│       │             creates agent on least-loaded host                  │
│       │             forwards task to agent's ControlServer              │
│       │                                                                │
│  MigrationController ─── receives scheduler.commands via NATS          │
│       │                  pause → wait commit → snapshot → destroy       │
│       │                  → restore on target → update registry          │
│       │                                                                │
│  AgentRegistry (NATS KV) ─── agent_id → {host, vm_id, control_url}    │
│  HostManager   (NATS KV) ─── host_id  → {memory, vcpus, agents}       │
└──────────────┬───────────────────────────────────────┬─────────────────┘
               │ NATS req/reply                        │
               ▼                                       ▼
┌──────────────────────────┐          ┌──────────────────────────┐
│   NodeWorker (host-1)    │          │   NodeWorker (host-2)    │
│   Machine A              │          │   Machine B              │
│                          │          │                          │
│  ┌────────────────────┐  │          │  ┌────────────────────┐  │
│  │ Firecracker VM     │  │   S3     │  │ Firecracker VM     │  │
│  │ ┌────────────────┐ │  │ ──────►  │  │ ┌────────────────┐ │  │
│  │ │ guest-agent    │ │  │ state    │  │ │ guest-agent    │ │  │
│  │ │ ┌────────────┐ │ │  │ .ext4    │  │ │ ┌────────────┐ │ │  │
│  │ │ │ AgentRuntime│ │ │  │          │  │ │ │ AgentRuntime│ │ │  │
│  │ │ │ SQLite DB   │ │ │  │          │  │ │ │ SQLite DB   │ │ │  │
│  │ │ └────────────┘ │ │  │          │  │ │ └────────────┘ │ │  │
│  │ └────────────────┘ │  │          │  │ └────────────────┘ │  │
│  │  eth0: 172.16.0.2  │  │          │  │  eth0: 172.16.0.2  │  │
│  └──────────┬─────────┘  │          │  └──────────┬─────────┘  │
│     vmtap0: 172.16.0.1   │          │     vmtap0: 172.16.0.1   │
│             │             │          │             │             │
│  Reverse Proxy :9100      │          │  Reverse Proxy :9100      │
│  (host-ip:port → guest)   │          │  (host-ip:port → guest)   │
└──────────────────────────┘          └──────────────────────────┘
               │                                       │
               └──────────► Ollama ◄───────────────────┘
                      192.168.1.205:11434
                        qwen3.5:35b
```

### Key Design Decisions

**SQLite as the migration primitive.** The agent's state lives in a single
SQLite database — conversations, tasks, tool calls, discoveries. After each
task the agent calls `Commit()`. At that instant the state is consistent and
can be copied anywhere. Migration = copy the DB, boot a fresh agent, done.

**Application-level snapshots, not VM snapshots.** Firecracker supports
native VM snapshots (CPU registers + RAM + disk), but these are tied to the
exact CPU model — **Firecracker VM snapshots are NOT portable across
different CPUs.** The snapshot captures TSC (Time Stamp Counter) scaling
parameters, MSR values, and CPUID leaves. Restoring on a host with a
different CPU model fails with `Could not set TSC scaling within the
snapshot: Invalid argument`. Even minor CPU generation differences (e.g.
i7-8750H → i5-7300HQ, both Intel, both Kaby/Coffee Lake) cause this. This
is a [documented Firecracker
limitation](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md).

Instead we transfer only the agent's state drive (64 MB ext4 image
containing the SQLite DB). The target boots a fresh VM, the guest-agent
finds the existing DB, and resumes. This is more portable and actually
smaller (64 MB vs 450 MB for a full VM snapshot).

**Reverse proxy for guest reachability.** Each Firecracker guest sits on a
private TAP network (`172.16.0.0/24`). The scheduler on Machine A can't
reach `172.16.0.2` on Machine B's TAP. The NodeWorker starts a
`httputil.ReverseProxy` on a public port (`host-ip:9100`) that forwards to
the guest. The registry stores the public URL.

### Migration Sequence (Firecracker)

```
1. Demo CLI  ──► scheduler.commands: {action: migrate, target: host-2}
2. MigrationController
   ├── POST /pause → agent control server (via reverse proxy)
   ├── Wait for commit event on agent.{id}.events (NATS pub/sub)
   ├── node.host-1.commands: {command: snapshot}
   │   └── Worker host-1:
   │       ├── Stop reverse proxy
   │       ├── FC API: pause VM (freezes disk I/O)
   │       ├── Copy state.ext4 to snapshot dir
   │       ├── Upload state.ext4 + metadata.json to S3 (MinIO)
   │       └── Return snapshot_id
   ├── node.host-1.commands: {command: destroy}
   │   └── Worker host-1: kill FC process, remove VM dir
   ├── node.host-2.commands: {command: restore, snapshot_id: ...}
   │   └── Worker host-2:
   │       ├── Download state.ext4 from S3
   │       ├── Copy rootfs.ext4 (fresh copy, not from snapshot)
   │       ├── Inject config.env into state drive (debugfs)
   │       ├── Launch Firecracker, configure via API
   │       ├── Start VM, wait for guest-agent health check
   │       ├── Start reverse proxy (host-ip:port → 172.16.0.2:8080)
   │       └── Return {vm_id, control_url}
   └── Update AGENTS KV: status=running, host=host-2, control_url=...
3. Next task submission finds agent on host-2, forwards normally
```

### Task Flow

Each ticket is one task. The demo submits all 20 at once via NATS. The
agent processes them sequentially:

```
Task N arrives → build LLM context (system prompt + history + memories)
              → LLM call (Ollama qwen3.5:35b, ~10-30s)
              → tool call: classify_ticket → {category, priority, summary}
              → store result in SQLite
              → Commit()  ← migration boundary
              → Task N+1
```

### State That Survives Migration

```sql
-- Completed tasks with LLM classification results
SELECT id, type, status, output FROM tasks;

-- Full conversation history
SELECT role, content FROM conversations ORDER BY created_at;

-- Every tool invocation with timing
SELECT tool_name, input, output, duration_ms FROM tool_calls;
```

---

## What It Shows

| Capability | How |
|-----------|-----|
| Real LLM reasoning | Ollama running qwen3.5:35b classifies each ticket |
| VM-level isolation | Agent runs inside Firecracker microVM with own kernel |
| Cross-CPU migration | i7-8750H → i5-7300HQ (different TSC frequencies) |
| Pause at commit boundary | Agent finishes current ticket, commits to SQLite, then freezes |
| State snapshot + S3 transfer | State drive uploaded to MinIO, downloaded on target host |
| Fresh VM boot with existing state | Target boots new VM, guest-agent resumes from SQLite |
| Zero data loss | Every completed ticket survives — query the DB to prove it |

---

## Prerequisites

| Dependency | Purpose | Install |
|------------|---------|--------|
| Go 1.21+ | Build binaries | https://go.dev/dl/ |
| Docker | NATS, MinIO, rootfs build | https://docs.docker.com/get-docker/ |
| Ollama | LLM inference | https://ollama.ai |
| KVM | Firecracker needs `/dev/kvm` | Usually built into kernel |
| nats CLI | Purge stale state between runs | `go install github.com/nats-io/natscli/nats@latest` |

Pull the model ahead of time (24 GB download):

```bash
ollama pull qwen3.5:35b
```

---

## Quick Start (Mock Mode, Single Machine)

Runs both workers as goroutines on localhost. Good for testing the
flow without Firecracker.

```bash
MACHINE_B_IP="" ./demo/run.sh
```

---

## Mock Mode — Two Machines

### 1. Build on Machine A

```bash
CGO_ENABLED=0 go build -o bin/vmagent-scheduler ./cmd/vmagent-scheduler/
CGO_ENABLED=0 go build -o bin/vmagent-worker    ./cmd/vmagent-worker/
CGO_ENABLED=0 go build -o bin/demo              ./cmd/demo/
```

### 2. Infrastructure on Machine A

```bash
# NATS with JetStream
docker run -d --name nats -p 4222:4222 nats:latest -js

# MinIO for snapshot storage
docker run -d --name minio \
    -p 9000:9000 \
    -e MINIO_ROOT_USER=minioadmin \
    -e MINIO_ROOT_PASSWORD=minioadmin \
    minio/minio server /data
```

### 3. Set up Machine B

```bash
ssh tgruben@192.168.1.71 "mkdir -p ~/demo"
scp bin/vmagent-worker   tgruben@192.168.1.71:~/demo/
scp demo/run-worker-b.sh tgruben@192.168.1.71:~/demo/
```

### 4. Run

**Terminal 1 — Machine B:**

```bash
cd ~/demo && ./run-worker-b.sh
```

**Terminal 2 — Machine A:**

```bash
./demo/run.sh
```

---

## Firecracker Mode — Two Machines

The real deal. Agent runs inside a Firecracker microVM with its own Linux
kernel. Migration crosses physical machines with different CPUs.

### 1. One-Time Host Setup (both machines)

```bash
# Firecracker binary + kernel
mkdir -p ~/bin
ARCH=$(uname -m)
curl -sL "https://github.com/firecracker-microvm/firecracker/releases/download/v1.12.0/firecracker-v1.12.0-${ARCH}.tgz" | tar xz -C /tmp
cp /tmp/release-v1.12.0-${ARCH}/firecracker-v1.12.0-${ARCH} ~/bin/firecracker
chmod +x ~/bin/firecracker
curl -sL "https://s3.amazonaws.com/spec.ccfc.min/img/quickstart_guide/${ARCH}/kernels/vmlinux.bin" -o ~/bin/vmlinux

# KVM access
sudo setfacl -m u:$(whoami):rw /dev/kvm
sudo setfacl -m u:$(whoami):rw /dev/vhost-vsock

# TAP device for VM networking
sudo ip tuntap add dev vmtap0 mode tap user $(whoami)
sudo ip addr add 172.16.0.1/24 dev vmtap0
sudo ip link set vmtap0 up

# IP forwarding + NAT (Docker's FORWARD policy is DROP)
sudo sysctl -w net.ipv4.ip_forward=1
sudo iptables -I FORWARD -s 172.16.0.0/24 -j ACCEPT
sudo iptables -I FORWARD -d 172.16.0.0/24 -j ACCEPT
sudo iptables -t nat -A POSTROUTING -s 172.16.0.0/24 ! -d 172.16.0.0/24 -j MASQUERADE
```

### 2. Build rootfs (Machine A only)

Uses Docker to build an Alpine-based ext4 image containing the guest-agent
binary. No sudo required.

```bash
./firecracker/build-rootfs.sh
# Output: firecracker/rootfs.ext4 (~35 MB)
```

The rootfs contains:
- Alpine 3.21 base (busybox)
- `guest-agent` binary (statically linked Go)
- `/sbin/init` script that mounts `/data`, configures networking, starts agent

### 3. Run (Automated)

The Firecracker demo script handles deployment to Machine B automatically
via SSH:

```bash
./demo/run-firecracker.sh
```

This will:
1. Build all binaries (`CGO_ENABLED=0`)
2. Start scheduler + FC worker on Machine A
3. SCP binary + rootfs + script to Machine B
4. Start FC worker on Machine B via SSH
5. Submit 20 tickets, trigger migration after ticket 8

### 3b. Run (Manual — Machine B separately)

**Machine A:**

```bash
MACHINE_B_IP="" ./demo/run-firecracker.sh
# This starts scheduler + FC host-1 + mock host-2 (single machine)
```

**Machine B** (for full two-machine FC-to-FC):

```bash
# Copy files from Machine A
ssh tgruben@192.168.1.71 "mkdir -p ~/demo-fc"
scp bin/vmagent-worker           tgruben@192.168.1.71:~/demo-fc/
scp firecracker/rootfs.ext4      tgruben@192.168.1.71:~/demo-fc/
scp demo/run-worker-b-fc.sh      tgruben@192.168.1.71:~/demo-fc/

# On Machine B
cd ~/demo-fc && ./run-worker-b-fc.sh
```

### 4. What You See

```
══════════════════════════════════════════════════════════
  🔥 Firecracker Ticket Triage — Live Migration Demo
══════════════════════════════════════════════════════════

  host-1:      FIRECRACKER on 192.168.1.70
  host-2:      FIRECRACKER on 192.168.1.71
  NATS:        nats://localhost:4222
  Ollama:      http://192.168.1.205:11434 (qwen3.5:35b)
  Dashboard:   http://localhost:8080
  Migrate at:  ticket 8 / 20

📋 Loaded 20 support tickets
✅ Agent created on host-1, submitting tickets...

HOST-1 ⚡  [████████░░░░░░░░░░░░]  8/20  running

⚡ MIGRATING AGENT → host-2
   ├── Pausing agent...
   ├── Snapshotting state drive (64 MB)...
   ├── Uploading to S3...
   ├── Destroying VM on host-1...
   ├── Booting fresh VM on host-2...
   ├── Agent healthy, resuming...
   ✓ Migration complete (9s)

HOST-2 ⚡  [████████████████████]  20/20  idle

📊 Final Report — 20/20 tickets classified
✅ Demo complete!
```

Dashboard at **http://localhost:8080** shows the cluster, hosts, agents,
and migration events in real time.

---

## Configuration

| Variable | Default | Description |
|----------|---------|-------------|
| `NATS_URL` | `nats://localhost:4222` | NATS server |
| `OLLAMA_URL` | `http://192.168.1.205:11434` | Ollama server |
| `LLM_MODEL` | `qwen3.5:35b` | Model name |
| `MACHINE_A_IP` | `192.168.1.70` | This machine's LAN IP |
| `MACHINE_B_IP` | `192.168.1.71` | Machine B IP (empty = single-machine) |
| `MIGRATE_AFTER` | `8` | Trigger migration after N tickets |
| `FIRECRACKER_BIN` | `~/bin/firecracker` | Path to Firecracker binary |
| `KERNEL_PATH` | `~/bin/vmlinux` | Path to guest kernel |
| `ROOTFS_PATH` | `firecracker/rootfs.ext4` | Path to rootfs image |
| `AWS_ACCESS_KEY_ID` | `minioadmin` | MinIO / S3 access key |
| `AWS_SECRET_ACCESS_KEY` | `minioadmin` | MinIO / S3 secret key |

Examples:

```bash
# Mock mode, single machine, migrate after 5 tickets
MACHINE_B_IP="" MIGRATE_AFTER=5 ./demo/run.sh

# Firecracker mode, single machine (FC→mock migration)
MACHINE_B_IP="" ./demo/run-firecracker.sh

# Firecracker mode, two machines (FC→FC migration)
./demo/run-firecracker.sh

# Different model
LLM_MODEL=gemma3:27b ./demo/run.sh
```

---

## Guest VM Internals

The Firecracker VM boots in ~2 seconds with this layout:

```
┌─────────────────────────────────────────────┐
│ Firecracker microVM                         │
│                                             │
│   Kernel: vmlinux (Linux 6.1)               │
│   RAM:    256 MB                            │
│   vCPU:   1                                 │
│                                             │
│   /      ← vda (rootfs.ext4, read-write)    │
│   │  /sbin/init         (shell script)      │
│   │  /usr/bin/guest-agent (Go binary)       │
│   │                                         │
│   /data  ← vdb (state.ext4, read-write)     │
│   │  config.env         (LLM settings)      │
│   │  state.db           (SQLite, if exists)  │
│   │                                         │
│   eth0: 172.16.0.2/24                       │
│   gateway: 172.16.0.1 (host TAP)            │
└─────────────────────────────────────────────┘
```

**Boot sequence** (`/sbin/init`):
1. Mount `/proc`, `/sys`, `/dev`, `/tmp`
2. Mount `/data` from `vdb` (state drive)
3. Read `config.env` → `OLLAMA_URL`, `MODEL`, `LLM_MODE`, `LISTEN`
4. Configure `eth0` with static IP `172.16.0.2/24`
5. Start `guest-agent` with flags from config
6. Guest-agent opens `/data/state.db` (creates if missing, resumes if exists)
7. Listens on `:8080` for control commands

**Config injection** uses `debugfs` (no mount/sudo):
```bash
debugfs -w -R "write /tmp/config.env config.env" state.ext4
```

---

## Mock vs Firecracker Comparison

| | Mock | Firecracker |
|---|------|-------------|
| Agent process | Goroutine in worker | Separate binary inside VM |
| Isolation | None (shared process) | KVM + separate kernel |
| Network | Host network | TAP device, 172.16.0.0/24 |
| Reachability | Direct (host-ip:port) | Reverse proxy (host-ip:port → guest) |
| Boot time | Instant | ~2 seconds |
| Snapshot contents | `state.db` file (KB-MB) | `state.ext4` drive image (64 MB) |
| Cross-CPU | N/A | ✅ (app-level migration) |
| State drive | SQLite file on host | ext4 image with SQLite inside |
| Guest binary | N/A | `cmd/guest-agent/main.go` |

---

## Troubleshooting

### Logs

```bash
# Scheduler
tail -f /tmp/fc-demo-scheduler.log

# Worker host-1 (Machine A)
tail -f /tmp/fc-demo-worker-1.log

# Worker host-2 (Machine B)
ssh tgruben@192.168.1.71 "tail -f /tmp/fc-demo-worker-2.log"

# Guest VM console (kernel + agent output)
tail -f /tmp/fc-demo-vms/host-1/vm-*/firecracker.log
```

### "no route to host" reaching guest

Docker sets `iptables FORWARD policy DROP`. Guest traffic gets blocked.

```bash
sudo iptables -I FORWARD -s 172.16.0.0/24 -j ACCEPT
sudo iptables -I FORWARD -d 172.16.0.0/24 -j ACCEPT
```

### LLM timeout from inside guest

The guest can't reach Ollama. Check:

```bash
# Is IP forwarding on?
cat /proc/sys/net/ipv4/ip_forward   # must be 1

# Is masquerade set?
sudo iptables -t nat -L POSTROUTING -n | grep 172.16

# Are FORWARD rules present?
sudo iptables -L FORWARD -n | head -5
```

### Migration stuck at "migrating"

The MigrationController waits up to 60s for a commit event. If the agent
is idle (no task running), there's no commit to wait for — it times out
then proceeds. This is normal.

### "TSC scaling" error on snapshot restore

You're using Firecracker native VM snapshots across different CPUs.
This project uses app-level migration instead — make sure you have the
latest code (commit `8e61706` or later).

### Stale NATS state

```bash
nats kv rm AGENTS -f 2>/dev/null
nats kv rm HOSTS -f 2>/dev/null
nats stream purge TASKS -f 2>/dev/null
nats stream purge SCHEDULER_COMMANDS -f 2>/dev/null
```

### Clean restart

```bash
# Machine A
pkill -f vmagent-scheduler
pkill -f vmagent-worker
pkill -f "firecracker --api-sock"
rm -rf /tmp/fc-demo-vms /tmp/fc-demo-snapshots

# Machine B
ssh tgruben@192.168.1.71 "pkill -f vmagent-worker; pkill -f 'firecracker --api-sock'; rm -rf /tmp/fc-demo-vms /tmp/fc-demo-snapshots"
```

### Ollama slow / timeout

First LLM call takes 30-60s while Ollama loads weights into GPU. Pre-warm:

```bash
curl http://192.168.1.205:11434/api/generate \
    -d '{"model":"qwen3.5:35b","prompt":"hi","stream":false}'
```

Timeouts are 120s for LLM calls.

---

## Files

| File | Purpose |
|------|--------|
| `demo/run.sh` | Mock-mode launcher — builds, starts infra, runs demo |
| `demo/run-firecracker.sh` | Firecracker-mode launcher (auto-deploys to Machine B) |
| `demo/run-worker-b.sh` | Mock worker script for Machine B |
| `demo/run-worker-b-fc.sh` | Firecracker worker script for Machine B |
| `demo/tickets.json` | 20 realistic SaaS support tickets |
| `cmd/demo/main.go` | Demo CLI — submits tasks, monitors progress, triggers migration |
| `cmd/guest-agent/main.go` | Agent binary that runs inside Firecracker guest |
| `firecracker/build-rootfs.sh` | Builds Alpine ext4 rootfs using Docker |
| `firecracker/make-state-drive.sh` | Creates empty state drive with config injection |
| `agent/llm_ollama.go` | Ollama LLM client with tool calling support |
| `agent/tool_tickets.go` | `classify_ticket` tool + ticket data types |
| `vm/firecracker_manager.go` | FC VM lifecycle — create, app-level snapshot, restore |
| `vm/firecracker_client.go` | HTTP-over-Unix-socket client for FC API |
| `scheduler/node_worker.go` | Per-host worker — VM management, reverse proxy, NATS commands |
| `scheduler/migration.go` | Migration controller — pause, snapshot, destroy, restore |
| `scheduler/task_router.go` | Task routing — create/wake agent, forward task |
