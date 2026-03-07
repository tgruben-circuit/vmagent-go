# Firecracker Demo Implementation Plan

**Goal:** Run the ticket triage demo inside real Firecracker microVMs.

**Architecture:** Build a guest-agent binary that runs inside the VM, serves
the control API on a TCP port via TAP networking. The host NodeWorker
connects to the guest via HTTP over the TAP network.

## Tasks

1. Guest agent binary (cmd/guest-agent) — runs AgentRuntime + ControlServer inside VM
2. Rootfs image — Alpine-based ext4 with guest-agent, init script
3. State drive — empty ext4 image for SQLite
4. FirecrackerConfig integration — wire paths, disable jailer, TCP control mode
5. NodeWorker firecracker mode — skip embedded agent, use VM's control URL
6. Demo script updates — firecracker mode flags
7. Machine B setup — copy kernel, firecracker binary, rootfs
