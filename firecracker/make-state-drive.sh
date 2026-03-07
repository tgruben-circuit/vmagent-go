#!/usr/bin/env bash
#
# Create an empty ext4 state drive for the guest agent.
# Optionally writes config files into it.
#
set -euo pipefail

OUTPUT="${1:?Usage: make-state-drive.sh <output.ext4> [customer_id] [agent_id]}"
CUSTOMER_ID="${2:-}"
AGENT_ID="${3:-}"
SIZE_MB=64

# Create empty image
dd if=/dev/zero of="$OUTPUT" bs=1M count=$SIZE_MB 2>/dev/null
mkfs.ext4 -F "$OUTPUT" 2>/dev/null

# If we have config to inject, use debugfs (no sudo needed)
if [ -n "$CUSTOMER_ID" ] || [ -n "$AGENT_ID" ]; then
    TMPDIR=$(mktemp -d)
    trap "rm -rf $TMPDIR" EXIT

    [ -n "$CUSTOMER_ID" ] && echo -n "$CUSTOMER_ID" > "$TMPDIR/customer_id"
    [ -n "$AGENT_ID" ] && echo -n "$AGENT_ID" > "$TMPDIR/agent_id"

    # Write config.env with Ollama settings
    cat > "$TMPDIR/config.env" << EOF
OLLAMA_URL="http://192.168.1.205:11434"
MODEL="qwen3.5:35b"
LLM_MODE="ollama"
LISTEN=":8080"
EOF

    # Use debugfs to write files into the ext4 image
    for f in "$TMPDIR"/*; do
        fname=$(basename "$f")
        debugfs -w -R "write $f $fname" "$OUTPUT" 2>/dev/null
    done
fi

echo "State drive: $OUTPUT ($SIZE_MB MB)"
