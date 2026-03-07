#!/usr/bin/env bash
#
# Run this on Machine B (192.168.1.71) to join the demo cluster.
#
# Prerequisites: just this script + the vmagent-worker binary in the same dir.
#
set -euo pipefail

MACHINE_A_IP="192.168.1.70"
OLLAMA_URL="http://192.168.1.205:11434"
LLM_MODEL="qwen3.5:35b"

export AWS_ACCESS_KEY_ID="${AWS_ACCESS_KEY_ID:-minioadmin}"
export AWS_SECRET_ACCESS_KEY="${AWS_SECRET_ACCESS_KEY:-minioadmin}"
export AWS_REGION="${AWS_REGION:-us-east-1}"

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
BINARY="$SCRIPT_DIR/vmagent-worker"

if [ ! -f "$BINARY" ]; then
    echo "ERROR: vmagent-worker binary not found at $BINARY"
    echo "Copy it from Machine A: scp machine-a:~/vmagent-go/bin/vmagent-worker $SCRIPT_DIR/"
    exit 1
fi

echo "Starting worker host-2 on $(hostname)"
echo "  NATS:     nats://$MACHINE_A_IP:4222"
echo "  Ollama:   $OLLAMA_URL ($LLM_MODEL)"
echo "  S3/MinIO: http://$MACHINE_A_IP:9000"
echo ""

exec "$BINARY" \
    -nats-url "nats://$MACHINE_A_IP:4222" \
    -host-id host-2 \
    -host-ip 192.168.1.71 \
    -port-base 9100 \
    -vm-mode mock \
    -vm-base-dir /tmp/demo-agent-vms/host-2 \
    -vm-snapshot-dir /tmp/demo-agent-snapshots \
    -snapshot-backend s3 \
    -s3-endpoint "http://$MACHINE_A_IP:9000" \
    -llm-mode ollama \
    -ollama-url "$OLLAMA_URL" \
    -llm-model "$LLM_MODEL" \
    -metrics-addr :9091
