#!/usr/bin/env bash
#
# Demo: Ticket Triage Pipeline with REAL Firecracker microVMs
#
# Two-machine mode (default):
#   Machine A runs scheduler + FC worker host-1
#   Machine B runs FC worker host-2 (via run-worker-b-fc.sh)
#
# Single-machine mode (MACHINE_B_IP=""):
#   Both workers on Machine A, host-2 uses mock mode (one TAP limit)
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT_DIR="$(dirname "$SCRIPT_DIR")"
BIN_DIR="$ROOT_DIR/bin"
FC_DIR="$ROOT_DIR/firecracker"

# ── Config ────────────────────────────────────────────────
NATS_URL="${NATS_URL:-nats://localhost:4222}"
OLLAMA_URL="${OLLAMA_URL:-http://192.168.1.205:11434}"
LLM_MODEL="${LLM_MODEL:-qwen3.5:35b}"
MIGRATE_AFTER="${MIGRATE_AFTER:-8}"
MACHINE_A_IP="${MACHINE_A_IP:-192.168.1.70}"
MACHINE_B_IP="${MACHINE_B_IP:-192.168.1.71}"
FIRECRACKER_BIN="${FIRECRACKER_BIN:-$HOME/bin/firecracker}"
KERNEL_PATH="${KERNEL_PATH:-$HOME/bin/vmlinux}"
ROOTFS_PATH="${ROOTFS_PATH:-$FC_DIR/rootfs.ext4}"
SNAPSHOT_BACKEND="s3"  # Always S3 for Firecracker (snapshot includes VM memory)

# S3 credentials for MinIO
export AWS_ACCESS_KEY_ID="${AWS_ACCESS_KEY_ID:-minioadmin}"
export AWS_SECRET_ACCESS_KEY="${AWS_SECRET_ACCESS_KEY:-minioadmin}"
export AWS_REGION="${AWS_REGION:-us-east-1}"

# ── Colors ────────────────────────────────────────────────
BOLD="\033[1m"
GREEN="\033[32m"
YELLOW="\033[33m"
BLUE="\033[34m"
RED="\033[31m"
RESET="\033[0m"

log() { echo -e "${BOLD}${BLUE}▸${RESET} $*"; }
ok()  { echo -e "${GREEN}✓${RESET} $*"; }
warn(){ echo -e "${YELLOW}!${RESET} $*"; }
die() { echo -e "${RED}✗${RESET} $*"; exit 1; }

# ── Preflight checks ────────────────────────────────────────
log "Preflight checks..."
test -w /dev/kvm || die "/dev/kvm not writable"
test -f "$FIRECRACKER_BIN" || die "Firecracker binary not found: $FIRECRACKER_BIN"
test -f "$KERNEL_PATH" || die "Kernel not found: $KERNEL_PATH"
test -f "$ROOTFS_PATH" || die "Rootfs not found: $ROOTFS_PATH (run firecracker/build-rootfs.sh)"
ip link show vmtap0 >/dev/null 2>&1 || die "vmtap0 not found. Run: sudo ip tuntap add dev vmtap0 mode tap user $(whoami) && sudo ip addr add 172.16.0.1/24 dev vmtap0 && sudo ip link set vmtap0 up"
ok "All preflight checks passed"

# ── Build ─────────────────────────────────────────────────
log "Building binaries..."
cd "$ROOT_DIR"
CGO_ENABLED=0 go build -o "$BIN_DIR/vmagent-scheduler" ./cmd/vmagent-scheduler/
CGO_ENABLED=0 go build -o "$BIN_DIR/vmagent-worker"    ./cmd/vmagent-worker/
CGO_ENABLED=0 go build -o "$BIN_DIR/demo"              ./cmd/demo/
ok "Binaries built"

# ── Cleanup ───────────────────────────────────────────────
cleanup() {
    log "Cleaning up..."
    jobs -p 2>/dev/null | xargs -r kill 2>/dev/null || true
    pkill -f "firecracker --api-sock" 2>/dev/null || true
    rm -rf /tmp/fc-demo-vms /tmp/fc-demo-snapshots
    ok "Cleaned up"
}
trap cleanup EXIT
cleanup 2>/dev/null || true

# ── Ensure NATS + MinIO ───────────────────────────────────
if timeout 2 bash -c 'echo | > /dev/tcp/localhost/4222' 2>/dev/null; then
    ok "NATS running"
else
    die "NATS not running on :4222"
fi

if curl -s --connect-timeout 2 http://localhost:9000/minio/health/live >/dev/null 2>&1; then
    ok "MinIO running"
else
    die "MinIO not running on :9000"
fi

# Purge stale state
if command -v nats >/dev/null 2>&1; then
    nats stream purge TASKS -f 2>/dev/null || true
    nats stream purge SCHEDULER_COMMANDS -f 2>/dev/null || true
    nats kv rm AGENTS -f 2>/dev/null || true
    nats kv rm HOSTS -f 2>/dev/null || true
    ok "Purged stale NATS state"
fi

# ── Start Scheduler ───────────────────────────────────────
log "Starting scheduler..."
mkdir -p /tmp/fc-demo-vms /tmp/fc-demo-snapshots

"$BIN_DIR/vmagent-scheduler" \
    -nats-url "$NATS_URL" \
    -vm-mode mock \
    -idle-suspend=false \
    -api-addr :8080 \
    > /tmp/fc-demo-scheduler.log 2>&1 &
SCHEDULER_PID=$!
sleep 1
kill -0 $SCHEDULER_PID 2>/dev/null || die "Scheduler failed, check /tmp/fc-demo-scheduler.log"
ok "Scheduler running (PID $SCHEDULER_PID) — dashboard at http://localhost:8080"

# ── Start Firecracker Worker (host-1) ───────────────────
log "Starting Firecracker worker host-1..."
mkdir -p /tmp/fc-demo-vms/host-1

"$BIN_DIR/vmagent-worker" \
    -nats-url "$NATS_URL" \
    -host-id host-1 \
    -host-ip "$MACHINE_A_IP" \
    -port-base 9100 \
    -vm-mode firecracker \
    -vm-base-dir /tmp/fc-demo-vms/host-1 \
    -vm-snapshot-dir /tmp/fc-demo-snapshots \
    -snapshot-backend s3 \
    -s3-endpoint "http://$MACHINE_A_IP:9000" \
    -firecracker-bin "$FIRECRACKER_BIN" \
    -kernel "$KERNEL_PATH" \
    -rootfs "$ROOTFS_PATH" \
    -tap-device vmtap0 \
    -llm-mode ollama \
    -ollama-url "$OLLAMA_URL" \
    -llm-model "$LLM_MODEL" \
    -metrics-addr :9091 \
    > /tmp/fc-demo-worker-1.log 2>&1 &
WORKER1_PID=$!
sleep 1
kill -0 $WORKER1_PID 2>/dev/null || die "Worker host-1 failed, check /tmp/fc-demo-worker-1.log"
ok "Firecracker worker host-1 running (PID $WORKER1_PID)"

# ── Worker host-2 ─────────────────────────────────────────
if [ -n "${MACHINE_B_IP:-}" ]; then
    # Two-machine Firecracker mode — copy files and start worker on B
    log "Deploying Firecracker worker to Machine B ($MACHINE_B_IP)..."

    ssh "tgruben@$MACHINE_B_IP" "mkdir -p ~/demo-fc /tmp/fc-demo-vms/host-2 /tmp/fc-demo-snapshots"
    scp -q "$BIN_DIR/vmagent-worker" "tgruben@$MACHINE_B_IP:~/demo-fc/vmagent-worker"
    scp -q "$ROOTFS_PATH" "tgruben@$MACHINE_B_IP:~/demo-fc/rootfs.ext4"
    scp -q "$SCRIPT_DIR/run-worker-b-fc.sh" "tgruben@$MACHINE_B_IP:~/demo-fc/run-worker-b-fc.sh"
    ok "Files copied to Machine B"

    # Kill any stale worker on B
    ssh "tgruben@$MACHINE_B_IP" "pkill -f 'vmagent-worker.*host-2' 2>/dev/null || true; pkill -f 'firecracker --api-sock' 2>/dev/null || true"

    # Start worker on B in background via SSH
    ssh "tgruben@$MACHINE_B_IP" \
        "cd ~/demo-fc && AWS_ACCESS_KEY_ID=minioadmin AWS_SECRET_ACCESS_KEY=minioadmin AWS_REGION=us-east-1 nohup ./run-worker-b-fc.sh > /tmp/fc-demo-worker-2.log 2>&1 &" &
    sleep 3

    # Verify worker started on B
    if ssh "tgruben@$MACHINE_B_IP" "pgrep -f 'vmagent-worker.*host-2' >/dev/null 2>&1"; then
        ok "Firecracker worker host-2 running on Machine B"
    else
        warn "Worker on Machine B may not have started. Check: ssh $MACHINE_B_IP cat /tmp/fc-demo-worker-2.log"
        ssh "tgruben@$MACHINE_B_IP" "tail -20 /tmp/fc-demo-worker-2.log" 2>/dev/null || true
        die "Worker host-2 failed to start on Machine B"
    fi

    HOST2_MODE="${RED}FIRECRACKER${RESET}"
else
    # Single-machine: host-2 uses mock mode (only one TAP device)
    log "Starting worker host-2 (mock mode for migration target)..."
    "$BIN_DIR/vmagent-worker" \
        -nats-url "$NATS_URL" \
        -host-id host-2 \
        -host-ip "$MACHINE_A_IP" \
        -port-base 9200 \
        -vm-mode mock \
        -vm-base-dir /tmp/fc-demo-vms/host-2 \
        -vm-snapshot-dir /tmp/fc-demo-snapshots \
        -snapshot-backend s3 \
        -s3-endpoint "http://$MACHINE_A_IP:9000" \
        -llm-mode ollama \
        -ollama-url "$OLLAMA_URL" \
        -llm-model "$LLM_MODEL" \
        -metrics-addr :9092 \
        > /tmp/fc-demo-worker-2.log 2>&1 &
    WORKER2_PID=$!
    sleep 2
    kill -0 $WORKER2_PID 2>/dev/null || die "Worker host-2 failed, check /tmp/fc-demo-worker-2.log"
    ok "Worker host-2 running (PID $WORKER2_PID) — mock mode"
    HOST2_MODE="mock"
fi

# Give workers time to register
sleep 2

echo ""
echo -e "${BOLD}════════════════════════════════════════════════════════${RESET}"
echo -e "${BOLD}  🔥 Firecracker Ticket Triage — Live Migration Demo${RESET}"
echo -e "${BOLD}════════════════════════════════════════════════════════${RESET}"
echo ""
echo -e "  host-1:      ${RED}FIRECRACKER${RESET} on $MACHINE_A_IP"
echo -e "  host-2:      $HOST2_MODE on ${MACHINE_B_IP:-$MACHINE_A_IP}"
echo -e "  NATS:        $NATS_URL"
echo -e "  Ollama:      $OLLAMA_URL ($LLM_MODEL)"
echo -e "  Dashboard:   http://localhost:8080"
echo -e "  Migrate at:  ticket $MIGRATE_AFTER / 20"
echo -e "  Kernel:      $KERNEL_PATH"
echo -e "  Rootfs:      $ROOTFS_PATH"
echo ""

# ── Run Demo CLI ──────────────────────────────────────────
"$BIN_DIR/demo" \
    -nats-url "$NATS_URL" \
    -tickets "$SCRIPT_DIR/tickets.json" \
    -migrate-after "$MIGRATE_AFTER" \
    -target-host host-2
