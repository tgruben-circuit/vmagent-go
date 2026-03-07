#!/usr/bin/env bash
#
# Demo: Ticket Triage Pipeline with Live Migration
#
# This script starts the full stack on a single machine (localhost),
# then runs the demo CLI which submits tickets, monitors progress,
# and triggers a migration mid-way.
#
# For two-machine setup, run Machine B separately (see comments below).
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT_DIR="$(dirname "$SCRIPT_DIR")"
BIN_DIR="$ROOT_DIR/bin"

# ── Config ────────────────────────────────────────────────
NATS_URL="${NATS_URL:-nats://localhost:4222}"
OLLAMA_URL="${OLLAMA_URL:-http://192.168.1.205:11434}"
LLM_MODEL="${LLM_MODEL:-qwen3.5:35b}"
MACHINE_B_IP="${MACHINE_B_IP:-192.168.1.71}"  # Set empty for single-machine mode
MIGRATE_AFTER="${MIGRATE_AFTER:-8}"
MACHINE_A_IP="${MACHINE_A_IP:-192.168.1.70}"  # This machine's LAN IP

# Two-machine mode requires S3 for cross-host snapshot transfer.
if [ -n "${MACHINE_B_IP:-}" ]; then
    SNAPSHOT_BACKEND="${SNAPSHOT_BACKEND:-s3}"
else
    SNAPSHOT_BACKEND="${SNAPSHOT_BACKEND:-local}"
fi

# ── Colors ────────────────────────────────────────────────
BOLD="\033[1m"
GREEN="\033[32m"
YELLOW="\033[33m"
BLUE="\033[34m"
RESET="\033[0m"

log() { echo -e "${BOLD}${BLUE}▸${RESET} $*"; }
ok()  { echo -e "${GREEN}✓${RESET} $*"; }
warn(){ echo -e "${YELLOW}!${RESET} $*"; }

# ── Build ─────────────────────────────────────────────────
log "Building binaries..."
cd "$ROOT_DIR"
go build -o "$BIN_DIR/vmagent-scheduler" ./cmd/vmagent-scheduler/
go build -o "$BIN_DIR/vmagent-worker"    ./cmd/vmagent-worker/
go build -o "$BIN_DIR/demo"              ./cmd/demo/
ok "Binaries built in $BIN_DIR/"

# ── Clean up from previous runs ──────────────────────────
cleanup() {
    log "Cleaning up..."
    # Kill our background processes
    jobs -p 2>/dev/null | xargs -r kill 2>/dev/null || true
    # Stop containers
    docker rm -f demo-nats 2>/dev/null || true
    docker rm -f demo-minio 2>/dev/null || true
    # Clean temp dirs
    rm -rf /tmp/demo-agent-vms /tmp/demo-agent-snapshots
    ok "Cleaned up"
}
trap cleanup EXIT
cleanup 2>/dev/null || true

# ── Ensure NATS is running ────────────────────────────────
if timeout 2 bash -c 'echo | > /dev/tcp/localhost/4222' 2>/dev/null; then
    ok "NATS already running on :4222"
else
    log "Starting NATS with JetStream..."
    docker run -d --name demo-nats \
        -p 4222:4222 \
        nats:latest -js >/dev/null
    for i in $(seq 1 10); do
        timeout 1 bash -c 'echo | > /dev/tcp/localhost/4222' 2>/dev/null && break
        sleep 0.5
    done
    ok "NATS running on :4222"
fi

# ── Purge stale NATS state ───────────────────────────────
if command -v nats >/dev/null 2>&1; then
    nats stream purge TASKS -f 2>/dev/null || true
    nats stream purge SCHEDULER_COMMANDS -f 2>/dev/null || true
    nats kv rm AGENTS -f 2>/dev/null || true
    nats kv rm HOSTS -f 2>/dev/null || true
    ok "Purged stale NATS state"
else
    warn "nats CLI not found — stale KV state may interfere (install: go install github.com/nats-io/natscli/nats@latest)"
fi

# ── Start Scheduler ───────────────────────────────────────
log "Starting scheduler..."
mkdir -p /tmp/demo-agent-vms /tmp/demo-agent-snapshots

"$BIN_DIR/vmagent-scheduler" \
    -nats-url "$NATS_URL" \
    -vm-mode mock \
    -idle-suspend=false \
    -api-addr :8080 \
    > /tmp/demo-scheduler.log 2>&1 &
SCHEDULER_PID=$!
sleep 1

if kill -0 $SCHEDULER_PID 2>/dev/null; then
    ok "Scheduler running (PID $SCHEDULER_PID) — dashboard at http://localhost:8080"
else
    echo "FAILED — check /tmp/demo-scheduler.log"
    exit 1
fi

# ── S3 credentials for MinIO ──────────────────────────────
export AWS_ACCESS_KEY_ID="${AWS_ACCESS_KEY_ID:-minioadmin}"
export AWS_SECRET_ACCESS_KEY="${AWS_SECRET_ACCESS_KEY:-minioadmin}"
export AWS_REGION="${AWS_REGION:-us-east-1}"

# ── Start Worker 1 (host-1) ───────────────────────────────
log "Starting worker host-1..."
WORKER_S3_ARGS=""
if [ "$SNAPSHOT_BACKEND" = "s3" ]; then
    WORKER_S3_ARGS="-s3-endpoint http://$MACHINE_A_IP:9000"
fi

"$BIN_DIR/vmagent-worker" \
    -nats-url "$NATS_URL" \
    -host-id host-1 \
    -host-ip "$MACHINE_A_IP" \
    -port-base 9100 \
    -vm-mode mock \
    -vm-base-dir /tmp/demo-agent-vms/host-1 \
    -vm-snapshot-dir /tmp/demo-agent-snapshots \
    -snapshot-backend "$SNAPSHOT_BACKEND" \
    $WORKER_S3_ARGS \
    -llm-mode ollama \
    -ollama-url "$OLLAMA_URL" \
    -llm-model "$LLM_MODEL" \
    -metrics-addr :9091 \
    > /tmp/demo-worker-1.log 2>&1 &
WORKER1_PID=$!
sleep 1

if kill -0 $WORKER1_PID 2>/dev/null; then
    ok "Worker host-1 running (PID $WORKER1_PID)"
else
    echo "FAILED — check /tmp/demo-worker-1.log"
    exit 1
fi

# ── Start Worker 2 (host-2) ───────────────────────────────
if [ -n "$MACHINE_B_IP" ]; then
    # Ensure MinIO is running for cross-host snapshot transfer.
    if curl -s --connect-timeout 2 http://localhost:9000/minio/health/live >/dev/null 2>&1; then
        ok "MinIO already running on :9000"
    else
        log "Starting MinIO for snapshot storage..."
        docker run -d --name demo-minio \
            -p 9000:9000 \
            -e MINIO_ROOT_USER=minioadmin \
            -e MINIO_ROOT_PASSWORD=minioadmin \
            minio/minio server /data >/dev/null
        sleep 2
        ok "MinIO running on :9000"
    fi

    warn "Two-machine mode: copy binary and run on Machine B:"
    echo ""
    echo "  scp $BIN_DIR/vmagent-worker $MACHINE_B_IP:~/"
    echo "  ssh $MACHINE_B_IP ./vmagent-worker \\"
    echo "    -nats-url nats://$MACHINE_A_IP:4222 \\"
    echo "    -host-id host-2 \\"
    echo "    -host-ip $MACHINE_B_IP \\"
    echo "    -port-base 9100 \\"
    echo "    -vm-mode mock \\"
    echo "    -snapshot-backend s3 \\"
    echo "    -s3-endpoint http://$MACHINE_A_IP:9000 \\"
    echo "    -llm-mode ollama \\"
    echo "    -ollama-url $OLLAMA_URL \\"
    echo "    -llm-model $LLM_MODEL"
    echo ""
    read -p "Press Enter when worker on Machine B is running..."
else
    log "Starting worker host-2 (localhost)..."
    "$BIN_DIR/vmagent-worker" \
        -nats-url "$NATS_URL" \
        -host-id host-2 \
        -host-ip 127.0.0.1 \
        -port-base 9200 \
        -vm-mode mock \
        -vm-base-dir /tmp/demo-agent-vms/host-2 \
        -vm-snapshot-dir /tmp/demo-agent-snapshots \
        -snapshot-backend "$SNAPSHOT_BACKEND" \
        -llm-mode ollama \
        -ollama-url "$OLLAMA_URL" \
        -llm-model "$LLM_MODEL" \
        -metrics-addr :9092 \
        > /tmp/demo-worker-2.log 2>&1 &
    WORKER2_PID=$!
    sleep 1

    if kill -0 $WORKER2_PID 2>/dev/null; then
        ok "Worker host-2 running (PID $WORKER2_PID)"
    else
        echo "FAILED — check /tmp/demo-worker-2.log"
        exit 1
    fi
fi

# Give workers time to register with NATS
sleep 2

echo ""
echo -e "${BOLD}═══════════════════════════════════════════════════${RESET}"
echo -e "${BOLD}  Ticket Triage Pipeline — Live Migration Demo${RESET}"
echo -e "${BOLD}═══════════════════════════════════════════════════${RESET}"
echo ""
echo -e "  NATS:       $NATS_URL"
echo -e "  Ollama:     $OLLAMA_URL ($LLM_MODEL)"
echo -e "  Dashboard:  http://localhost:8080"
echo -e "  Migrate at: ticket $MIGRATE_AFTER / 20"
echo ""

# ── Run Demo CLI ──────────────────────────────────────────
"$BIN_DIR/demo" \
    -nats-url "$NATS_URL" \
    -tickets "$SCRIPT_DIR/tickets.json" \
    -migrate-after "$MIGRATE_AFTER" \
    -target-host host-2
