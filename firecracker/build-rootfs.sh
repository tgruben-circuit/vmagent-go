#!/usr/bin/env bash
#
# Build a minimal rootfs ext4 image for the Firecracker guest agent.
#
# Uses Docker to create an Alpine-based filesystem, copies the guest-agent
# binary in, and packages it as an ext4 image.
#
# No sudo required — uses Docker for the privileged bits.
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT_DIR="$(dirname "$SCRIPT_DIR")"
OUTPUT="${1:-$SCRIPT_DIR/rootfs.ext4}"
GUEST_AGENT="$ROOT_DIR/bin/guest-agent"
IMG_SIZE_MB=128

if [ ! -f "$GUEST_AGENT" ]; then
    echo "Building guest-agent..."
    cd "$ROOT_DIR"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o "$GUEST_AGENT" ./cmd/guest-agent/
fi

echo "Building rootfs image ($IMG_SIZE_MB MB)..."

# Create a temp dir for the rootfs contents
TMPDIR=$(mktemp -d)
trap "rm -rf $TMPDIR" EXIT

# Use Docker to create an Alpine rootfs
CONTAINER_ID=$(docker create alpine:3.21 /bin/true)
docker export "$CONTAINER_ID" | tar -C "$TMPDIR" -xf -
docker rm "$CONTAINER_ID" >/dev/null

# Copy guest-agent binary
cp "$GUEST_AGENT" "$TMPDIR/usr/bin/guest-agent"
chmod +x "$TMPDIR/usr/bin/guest-agent"

# Create necessary directories
mkdir -p "$TMPDIR/data"     # State drive mount point
mkdir -p "$TMPDIR/tmp"
mkdir -p "$TMPDIR/run"
mkdir -p "$TMPDIR/proc"
mkdir -p "$TMPDIR/sys"
mkdir -p "$TMPDIR/dev"

# Write the init script
cat > "$TMPDIR/sbin/init-agent" << 'INITEOF'
#!/bin/sh
# Firecracker guest init script
set -e

# Mount essential filesystems
mount -t proc proc /proc
mount -t sysfs sys /sys
mount -t devtmpfs dev /dev || true
mount -t tmpfs tmpfs /tmp
mount -t tmpfs tmpfs /run

# Mount the state drive (second virtio block device)
# Firecracker presents drives in order: /dev/vda = rootfs, /dev/vdb = state
if [ -b /dev/vdb ]; then
    mount /dev/vdb /data
    echo "Mounted state drive on /data"
else
    echo "WARNING: /dev/vdb not found, using tmpfs for /data"
    mount -t tmpfs tmpfs /data
fi

# Configure networking if eth0 exists
if ip link show eth0 >/dev/null 2>&1; then
    ip addr add 172.16.0.2/24 dev eth0
    ip link set eth0 up
    ip route add default via 172.16.0.1
    # DNS
    echo "nameserver 8.8.8.8" > /etc/resolv.conf
    echo "Network configured: 172.16.0.2/24 gw 172.16.0.1"
fi

# Read config from state drive
OLLAMA_URL="http://192.168.1.205:11434"
MODEL="qwen3.5:35b"
LLM_MODE="ollama"
LISTEN=":8080"

if [ -f /data/config.env ]; then
    . /data/config.env
fi

echo "Starting guest-agent..."
echo "  listen=$LISTEN"
echo "  ollama=$OLLAMA_URL"
echo "  model=$MODEL"
echo "  llm_mode=$LLM_MODE"

exec /usr/bin/guest-agent \
    -listen "$LISTEN" \
    -state-db /data/state.db \
    -ollama-url "$OLLAMA_URL" \
    -model "$MODEL" \
    -llm-mode "$LLM_MODE"
INITEOF
chmod +x "$TMPDIR/sbin/init-agent"

# Point /sbin/init to our script
ln -sf /sbin/init-agent "$TMPDIR/init"

# Create the ext4 image
dd if=/dev/zero of="$OUTPUT" bs=1M count=$IMG_SIZE_MB 2>/dev/null
mkfs.ext4 -F -d "$TMPDIR" "$OUTPUT" 2>/dev/null

echo "Rootfs built: $OUTPUT ($(du -h "$OUTPUT" | awk '{print $1}'))"
