# Demo: Ticket Triage Pipeline with Live Migration

An AI agent classifies 20 support tickets using a real LLM. Mid-way through,
we live-migrate it to a second host. It resumes exactly where it left off —
no tickets lost, no tickets duplicated.

## What It Shows

| Capability | How |
|-----------|-----|
| Real LLM reasoning | Ollama running qwen3.5:35b classifies each ticket with priority, category, and summary |
| Pause at commit boundary | Agent finishes its current ticket, commits to SQLite, then freezes |
| State snapshot + transfer | SQLite DB copied to MinIO (S3), downloaded on the other host |
| Seamless resume | New agent process loads the DB, finds remaining tasks, continues |
| Zero data loss | Every completed ticket survives the migration — query the DB to prove it |

## Prerequisites

| Dependency | Purpose | Install |
|------------|---------|--------|
| Go 1.21+ | Build binaries | https://go.dev/dl/ |
| Docker | NATS and MinIO containers | https://docs.docker.com/get-docker/ |
| Ollama | LLM inference | https://ollama.ai |
| nats CLI (optional) | Purge stale state between runs | `go install github.com/nats-io/natscli/nats@latest` |

Pull the model ahead of time (24 GB download):

```bash
ollama pull qwen3.5:35b
```

## Network Layout

```
Machine A (192.168.1.70)          Machine B (192.168.1.71)
┌───────────────────────┐         ┌───────────────────────┐
│ NATS         :4222    │◄───────►│ vmagent-worker        │
│ MinIO        :9000    │◄───────►│   (host-2)            │
│ Scheduler    :8080    │         │                       │
│ vmagent-worker        │         └───────────────────────┘
│   (host-1)            │
└───────────────────────┘
             │
             ▼
      Ollama (192.168.1.205:11434)
        qwen3.5:35b
```

Both workers talk to the same Ollama instance. Snapshots transfer
through MinIO (S3-compatible) so each host only needs the binary.

---

## Quick Start (Single Machine)

Runs both workers on localhost. Good for testing.

```bash
# Build + launch everything
MACHINE_B_IP="" ./demo/run.sh
```

This starts NATS, scheduler, two local workers, submits 20 tickets,
monitors progress, triggers migration after ticket 8, and prints the
final report.

---

## Two-Machine Setup

### 1. Build on Machine A

```bash
# From the repo root on Machine A
go build -o bin/vmagent-scheduler ./cmd/vmagent-scheduler/
go build -o bin/vmagent-worker    ./cmd/vmagent-worker/
go build -o bin/demo              ./cmd/demo/
```

### 2. Ensure NATS and MinIO are running on Machine A

If they aren't already:

```bash
# NATS with JetStream
docker run -d --name nats \
    -p 4222:4222 \
    nats:latest -js

# MinIO for snapshot storage
docker run -d --name minio \
    -p 9000:9000 \
    -e MINIO_ROOT_USER=minioadmin \
    -e MINIO_ROOT_PASSWORD=minioadmin \
    minio/minio server /data
```

Verify:

```bash
# NATS
timeout 2 bash -c 'echo | > /dev/tcp/localhost/4222' && echo "NATS OK"

# MinIO
curl -s http://localhost:9000/minio/health/live && echo "MinIO OK"

# Ollama
curl -s http://192.168.1.205:11434/api/tags | grep qwen && echo "Ollama OK"
```

### 3. Set up Machine B

Machine B only needs the worker binary and the launcher script. No Go,
no Docker, no source code.

```bash
# From Machine A — copy two files
ssh tgruben@192.168.1.71 "mkdir -p ~/demo"
scp bin/vmagent-worker   tgruben@192.168.1.71:~/demo/
scp demo/run-worker-b.sh tgruben@192.168.1.71:~/demo/
```

If SSH keys aren't set up:

```bash
# On Machine B, add Machine A's public key
mkdir -p ~/.ssh
echo '<paste contents of Machine A ~/.ssh/id_ed25519.pub>' >> ~/.ssh/authorized_keys
```

### 4. Run the Demo

**Terminal 1 — Machine B** (start this first):

```bash
cd ~/demo && ./run-worker-b.sh
```

You should see:
```
Starting worker host-2 on machine-b
  NATS:     nats://192.168.1.70:4222
  Ollama:   http://192.168.1.205:11434 (qwen3.5:35b)
  S3/MinIO: http://192.168.1.70:9000
```

**Terminal 2 — Machine A** (after Machine B's worker is running):

```bash
./demo/run.sh
```

The script detects `MACHINE_B_IP=192.168.1.71`, starts NATS/MinIO/scheduler/host-1
locally, then prompts you to confirm Machine B is ready. Press Enter.

### 5. Watch It Work

```
📋 Loaded 20 support tickets
✅ Connected to NATS
✅ Agent created, submitting remaining tickets...
✅ All 20 tickets submitted

⏳ Processing tickets...

HOST-1 ⚡  [████████░░░░░░░░░░░░░░░░░░░░░░]  8/20 tickets  running

⚡ MIGRATING AGENT → host-2
   ├── Waiting for migration to complete...
   │   status=migrating host=host-1
   │   status=running host=host-2
   ✓ Agent resumed on host-2

HOST-2 ⚡  [██████████████████████████████]  20/20 tickets  idle

📊 Final Triage Report
────────────────────────────────────────────────────────────
✅ Demo complete — all tickets processed across both hosts!
```

The web dashboard at **http://localhost:8080** shows the migration in
real time.

---

## Configuration

All settings can be overridden via environment variables:

| Variable | Default | Description |
|----------|---------|-------------|
| `NATS_URL` | `nats://localhost:4222` | NATS server |
| `OLLAMA_URL` | `http://192.168.1.205:11434` | Ollama server |
| `LLM_MODEL` | `qwen3.5:35b` | Model name |
| `MACHINE_A_IP` | `192.168.1.70` | This machine's LAN IP |
| `MACHINE_B_IP` | `192.168.1.71` | Machine B IP (empty = single-machine) |
| `MIGRATE_AFTER` | `8` | Trigger migration after N tickets |
| `SNAPSHOT_BACKEND` | `local` | `local` for single-machine, auto-set to `s3` for two-machine |
| `AWS_ACCESS_KEY_ID` | `minioadmin` | MinIO / S3 access key |
| `AWS_SECRET_ACCESS_KEY` | `minioadmin` | MinIO / S3 secret key |

Examples:

```bash
# Single machine, migrate after 5 tickets
MACHINE_B_IP="" MIGRATE_AFTER=5 ./demo/run.sh

# Different Ollama model
LLM_MODEL=gemma3:27b ./demo/run.sh

# Different Ollama server
OLLAMA_URL=http://localhost:11434 ./demo/run.sh
```

---

## Troubleshooting

### Check logs

```bash
# Scheduler
tail -f /tmp/demo-scheduler.log | python3 -m json.tool

# Worker 1 (host-1)
tail -f /tmp/demo-worker-1.log | python3 -m json.tool

# Worker 2 (host-2, if local)
tail -f /tmp/demo-worker-2.log | python3 -m json.tool
```

### Migration stuck at "unhealthy"

Stale NATS state from a previous run. Purge it:

```bash
nats kv rm AGENTS -f
nats kv rm HOSTS -f
nats stream purge TASKS -f
nats stream purge SCHEDULER_COMMANDS -f
```

Or install the nats CLI if you haven't:

```bash
go install github.com/nats-io/natscli/nats@latest
```

### Ollama timeout / slow responses

The first LLM call may take 30-60s while Ollama loads the model into
GPU memory. Subsequent calls are ~5-15s. The system has 120s timeouts
for LLM calls.

Pre-warm the model:

```bash
curl http://192.168.1.205:11434/api/generate -d '{"model":"qwen3.5:35b","prompt":"hi","stream":false}'
```

### Machine B can't connect to NATS / MinIO

Check that ports 4222 and 9000 on Machine A are accessible from Machine B:

```bash
# From Machine B
timeout 2 bash -c 'echo | > /dev/tcp/192.168.1.70/4222' && echo "NATS OK"
curl -s http://192.168.1.70:9000/minio/health/live && echo "MinIO OK"
```

If not, check firewall rules on Machine A:

```bash
sudo ufw allow 4222/tcp   # NATS
sudo ufw allow 9000/tcp   # MinIO
```

### Clean restart

```bash
# Kill everything
pkill -f vmagent-scheduler
pkill -f vmagent-worker

# Remove temp data
rm -rf /tmp/demo-agent-vms /tmp/demo-agent-snapshots

# Purge NATS (if nats CLI installed)
nats kv rm AGENTS -f 2>/dev/null
nats kv rm HOSTS -f 2>/dev/null
```

---

## What's Happening Under the Hood

### Task Flow

Each ticket is one task. The demo submits all 20 at once. The agent
processes them sequentially:

```
Task N arrives → LLM reads ticket → calls classify_ticket tool → Commit → Task N+1
                                                                    ↑
                                                            migration boundary
```

Migration can only happen at a commit boundary — between tickets. The
agent is never interrupted mid-thought.

### Migration Sequence

```
1. demo CLI sends:       scheduler.commands → {command: migrate, target: host-2}
2. MigrationController:  POST /pause → agent on host-1
3. Agent:                finishes current ticket, commits, enters paused state
4. Agent:                publishes commit event → agent.{id}.events
5. MigrationController:  receives commit, sends snapshot command → host-1 worker
6. Worker host-1:        stops agent, copies state.db, uploads to MinIO
7. MigrationController:  sends destroy → host-1, sends restore → host-2
8. Worker host-2:        downloads from MinIO, creates new VM dir, starts agent
9. New agent:            loads state.db, finds pending tasks, resumes processing
```

### State That Survives

The SQLite database (`state.db`) contains everything:

```sql
-- Completed tasks with LLM responses
SELECT id, type, status, output FROM tasks;

-- Conversation history
SELECT role, content FROM conversations ORDER BY created_at;

-- Tool call records (classify_ticket invocations)
SELECT tool_name, input, output FROM tool_calls;
```

You can open the DB directly to prove continuity:

```bash
sqlite3 /tmp/demo-agent-vms/host-2/*/state.db "SELECT COUNT(*) FROM tasks WHERE status='done';"
```

---

---

## Firecracker Mode (Real MicroVMs)

Run the same demo with real Firecracker microVMs instead of mock mode.
The agent runs inside an actual VM with its own kernel, filesystem,
and network stack.

### Extra Prerequisites

| Dependency | Check |
|-----------|-------|
| KVM | `test -w /dev/kvm && echo OK` |
| Firecracker binary | `~/bin/firecracker --version` |
| Kernel | `~/bin/vmlinux` |
| TAP device | `ip link show vmtap0` |
| IP forwarding | `cat /proc/sys/net/ipv4/ip_forward` |

### One-Time Setup (needs sudo)

```bash
# Download Firecracker + kernel
mkdir -p ~/bin
ARCH=$(uname -m)
curl -sL "https://github.com/firecracker-microvm/firecracker/releases/download/v1.12.0/firecracker-v1.12.0-${ARCH}.tgz" | tar xz -C /tmp
cp /tmp/release-v1.12.0-${ARCH}/firecracker-v1.12.0-${ARCH} ~/bin/firecracker
chmod +x ~/bin/firecracker
curl -sL "https://s3.amazonaws.com/spec.ccfc.min/img/quickstart_guide/${ARCH}/kernels/vmlinux.bin" -o ~/bin/vmlinux

# Build the rootfs (uses Docker, no sudo)
./firecracker/build-rootfs.sh

# Network setup (needs sudo)
sudo setfacl -m u:$(whoami):rw /dev/vhost-vsock
sudo ip tuntap add dev vmtap0 mode tap user $(whoami)
sudo ip addr add 172.16.0.1/24 dev vmtap0
sudo ip link set vmtap0 up
sudo sysctl -w net.ipv4.ip_forward=1
sudo iptables -t nat -A POSTROUTING -o $(ip route | grep default | awk '{print $5}') -s 172.16.0.0/24 -j MASQUERADE
```

### Run

```bash
./demo/run-firecracker.sh
```

This starts the scheduler, one Firecracker worker (host-1), and one
mock worker (host-2) for the migration target. The agent starts inside
a real microVM on host-1, then migrates to host-2.

### What's Different from Mock Mode

| | Mock | Firecracker |
|---|------|-------------|
| Agent process | Goroutine in worker | Separate binary inside VM |
| Isolation | None | KVM + separate kernel |
| Network | Localhost | TAP device, 172.16.0.0/24 |
| Boot time | Instant | ~2 seconds |
| Snapshot | File copy (state.db) | Full VM snapshot (CPU + RAM + disk) |
| State drive | SQLite file | ext4 image with SQLite inside |

## Files

| File | Purpose |
|------|---------|
| `demo/run.sh` | Main launcher (mock mode) — builds, starts infra, runs demo |
| `demo/run-firecracker.sh` | Firecracker mode launcher |
| `demo/run-worker-b.sh` | Standalone script for Machine B |
| `demo/tickets.json` | 20 realistic SaaS support tickets |
| `cmd/demo/main.go` | Demo CLI — submits tasks, monitors, triggers migration |
| `cmd/guest-agent/main.go` | Agent binary that runs inside Firecracker VM |
| `firecracker/build-rootfs.sh` | Builds Alpine-based ext4 rootfs image |
| `firecracker/make-state-drive.sh` | Creates empty state drive with config |
| `firecracker/rootfs.ext4` | Pre-built rootfs (35MB) |
| `agent/llm_ollama.go` | Ollama LLM client with tool calling |
| `agent/tool_tickets.go` | classify_ticket tool + ticket data types |
