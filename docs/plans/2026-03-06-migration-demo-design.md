# Migration Demo: Ticket Triage Pipeline

## Overview

A support-ticket triage agent processes 20 tickets on host-1. Mid-way through,
we live-migrate it to host-2. It resumes seamlessly. The audience sees a
progress counter, real LLM output (Ollama qwen3.5:35b), and zero data loss.

## Components

### 1. Ollama LLM Client (`agent/llm_ollama.go`)

- Implements `LLMClient` interface
- Talks to Ollama `/api/chat` endpoint (native API, supports tool calling)
- Accepts tool definitions at construction time (sent with every request)
- Base URL: configurable, default `http://192.168.1.205:11434`

### 2. Ticket Classification Tool (`agent/tool_tickets.go`)

- `classify_ticket` tool: LLM calls this to record structured classification
- Params: ticket_id, priority (critical/high/medium/low), category, summary
- Stores results in agent's config table as JSON
- Queryable after migration to prove state survived

### 3. Ticket Data (`demo/tickets.json`)

- 20 realistic SaaS support tickets
- Varying severity, topics, customer frustration levels

### 4. NodeWorker Ollama Wiring

- New config: `LLMMode` (mock|ollama), `OllamaURL`
- `startEmbeddedAgent` creates `OllamaLLMClient` when mode=ollama
- Registers `classify_ticket` tool on the runtime

### 5. Demo CLI (`cmd/demo/main.go`)

- Single binary that orchestrates the entire demo
- Starts NATS (docker), scheduler, two workers
- Submits 20 ticket tasks
- Monitors progress with live TUI output
- Triggers migration at configurable threshold (~40%)
- Shows final report

### 6. Shell Launcher (`demo/run.sh`)

- Builds binaries, starts docker, launches processes in tmux
- Two-machine variant with SSH

## Task Design

Each ticket = one task. 20 tasks queued at start.

```
Task input: {"message": "Classify this ticket: ...", "ticket_id": "TKT-007"}
LLM reads → calls classify_ticket tool → done
Commit boundary → next task
```

Migration happens between commit boundaries (between tickets).
Progress = completed tasks / 20.

## Two-Machine Setup

```
Machine A:                          Machine B:
- NATS (docker)                     - Worker (host-2, port 9200)
- Scheduler (:8080)                 - connects to NATS on Machine A
- Worker (host-1, port 9100)
- Ollama: 192.168.1.205:11434       (same Ollama, shared)
```

## Demo Timeline

1. Launch infrastructure (NATS, scheduler, workers)
2. Submit 20 ticket tasks to scheduler
3. Watch host-1 process tickets 1-8
4. Trigger migration to host-2
5. Agent pauses at commit boundary
6. Snapshot → transfer → restore (1-2s)
7. Host-2 resumes at ticket 9
8. Completes all 20
9. Show final classification report
