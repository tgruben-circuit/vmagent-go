#!/usr/bin/env bash
#
# Run this on Machine B (192.168.1.71) to join the demo cluster in
# FIRECRACKER mode. The worker manages real Firecracker microVMs.
#
# Prerequisites:
#   - vmagent-worker binary (scp from Machine A)
#   - ~/bin/firecracker and ~/bin/vmlinux (scp from Machine A)
#   - rootfs.ext4 in same dir as this script (scp from Machine A)
#   - /dev/kvm writable
#   - vmtap0 TAP device with 172.16.0.1/24
#   - iptables MASQUERADE for 172.16.0.0/24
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
ROOTFS="$SCRIPT_DIR/rootfs.ext4"
FIRECRACKER_BIN="${FIRECRACKER_BIN:-$HOME/bin/firecracker}"
KERNEL_PATH="${KERNEL_PATH:-$HOME/bin/vmlinux}"

# ── Colors ────────────────────────────────────────────────
BOLD="\033[1m"
GREEN="\033[32m"
YELLOW="\033[33m"
RED="\033[31m"
RESET="\033[0m"

ok()  { echo -e "${GREEN}✓${RESET} $*"; }
die() { echo -e "${RED}✗${RESET} $*"; exit 1; }

# ── Preflight ─────────────────────────────────────────────
test -f "$BINARY"          || die "vmagent-worker not found at $BINARY"
test -f "$ROOTFS"          || die "rootfs.ext4 not found at $ROOTFS"
test -f "$FIRECRACKER_BIN" || die "firecracker not found at $FIRECRACKER_BIN"
test -f "$KERNEL_PATH"     || die "vmlinux not found at $KERNEL_PATH"
test -w /dev/kvm           || die "/dev/kvm not writable"
ip link show vmtap0 >/dev/null 2>&1 || die "vmtap0 not found"
ok "Preflight passed"

# ── Cleanup ───────────────────────────────────────────────
cleanup() {
    echo "Cleaning up..."
    pkill -f "firecracker --api-sock" 2>/dev/null || true
    rm -rf /tmp/fc-demo-vms /tmp/fc-demo-snapshots
}
trap cleanup EXIT
cleanup 2>/dev/null || true

mkdir -p /tmp/fc-demo-vms/host-2 /tmp/fc-demo-snapshots

echo -e "${BOLD}Starting Firecracker worker host-2 on $(hostname)${RESET}"
echo "  NATS:        nats://$MACHINE_A_IP:4222"
echo "  Ollama:      $OLLAMA_URL ($LLM_MODEL)"
echo "  S3/MinIO:    http://$MACHINE_A_IP:9000"
echo "  Firecracker: $FIRECRACKER_BIN"
echo "  Kernel:      $KERNEL_PATH"
echo "  Rootfs:      $ROOTFS"
echo ""

exec "$BINARY" \
    -nats-url "nats://$MACHINE_A_IP:4222" \
    -host-id host-2 \
    -host-ip 192.168.1.71 \
    -port-base 9100 \
    -vm-mode firecracker \
    -vm-base-dir /tmp/fc-demo-vms/host-2 \
    -vm-snapshot-dir /tmp/fc-demo-snapshots \
    -snapshot-backend s3 \
    -s3-endpoint "http://$MACHINE_A_IP:9000" \
    -firecracker-bin "$FIRECRACKER_BIN" \
    -kernel "$KERNEL_PATH" \
    -rootfs "$ROOTFS" \
    -tap-device vmtap0 \
    -llm-mode ollama \
    -ollama-url "$OLLAMA_URL" \
    -llm-model "$LLM_MODEL" \
    -metrics-addr :9091
