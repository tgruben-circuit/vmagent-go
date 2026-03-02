# Observability + Dashboard Design

**Date:** 2025-07-17
**Status:** Approved

## Goal

Add metrics collection, Prometheus exposition, a JSON REST API, and a React dashboard to vmagent-go. Operators get both production-grade monitoring (Prometheus scraping) and an at-a-glance web UI — all from the same binary.

## Decisions

| Question | Answer |
|----------|--------|
| Metrics exposure | Both Prometheus `/metrics` + JSON API for dashboard |
| Frontend framework | React 18 + Vite + TypeScript + Tailwind CSS |
| Chart library | Recharts |
| Dashboard scope | Cluster overview, hosts, agents, tasks, migrations, time-series charts |
| Data refresh | Polling (5s tables, 10s charts) |
| NOT in v1 | Agent detail view, WebSocket/SSE, alerting, auth, long-term storage |

## Backend

### New Package: `observability/`

A `MetricsCollector` that aggregates counters, gauges, and histograms in-memory. Fed by scheduler, workers, and agent runtimes via a `Record()` API.

#### Metrics

| Category | Metrics | Type |
|----------|---------|------|
| Cluster | hosts_total, hosts_active, agents_total, agents_by_status | Gauge |
| Resources | memory_total/used/available, vcpus_total/used/available (per-host + cluster) | Gauge |
| Tasks | tasks_submitted, tasks_completed, tasks_failed, task_duration_ms | Counter + Histogram |
| LLM | llm_requests, llm_tokens_in/out, llm_cost_cents, llm_duration_ms | Counter + Histogram |
| Migrations | migrations_started/completed/failed, suspensions, drains | Counter |
| VM lifecycle | vms_created, vms_destroyed, snapshots_created/restored | Counter |

#### Time-Series Storage

Ring buffer per metric, 1-second resolution, 1-hour retention. Sufficient for dashboard charts. Prometheus handles long-term storage.

### Exposure Paths

1. **`GET /metrics`** — Prometheus text format on both scheduler and worker HTTP servers.
2. **`GET /api/v1/...`** — JSON REST API served by the scheduler for the dashboard.

#### API Endpoints

| Endpoint | Returns |
|----------|---------|
| `GET /api/v1/overview` | Cluster summary: host/agent counts, resource totals, task rates |
| `GET /api/v1/hosts` | Host list with resource usage, VM count, status |
| `GET /api/v1/agents` | Agent list with status, customer, host, last seen, idle time |
| `GET /api/v1/tasks/recent` | Last 100 tasks with duration, status, agent |
| `GET /api/v1/migrations/recent` | Last 100 migration/suspension events |
| `GET /api/v1/metrics/timeseries?metric=X&window=5m` | Time-bucketed metric data for charts |

### Integration Points

- **Scheduler service** gets a `MetricsCollector` injected. Task router, migration controller, and health check loop call `Record()` at key events.
- **Node worker** gets its own `MetricsCollector` for VM lifecycle and local agent metrics. Exposes `/metrics` on a configurable port.
- **HTTP API server** is a new HTTP mux embedded in the scheduler's `Start()` flow, listening on a separate port (default `:8080`). Serves `/api/v1/*`, `/metrics`, and the dashboard static files.

## Frontend

### Location

`dashboard/` at project root.

### Stack

Vite + React 18 + TypeScript + Tailwind CSS + Recharts.

### Pages

| Route | Content |
|-------|---------|
| `/` | Cluster overview — stat cards (hosts, agents, tasks/min, resource %) + sparkline charts |
| `/hosts` | Host table — sortable by utilization, status badges, resource bars |
| `/agents` | Agent table — filterable by status, searchable by customer, sortable |
| `/tasks` | Task activity — recent task list, duration histogram, success rate chart |
| `/migrations` | Migration log — event timeline, type badges (migrate/suspend/drain) |

### Polling

A `usePolling(url, intervalMs)` hook. Default 5s for tables, 10s for charts.

### Build & Serve

`npm run build` produces `dashboard/dist/`. The scheduler binary embeds this via Go's `embed.FS` and serves at `/`. API lives under `/api/v1/`. Single binary deployment preserved.

## Out of Scope (v1)

- Agent detail view (requires per-agent HTTP calls)
- WebSocket/SSE real-time push
- Alerting or notifications
- Historical metrics beyond 1 hour (Prometheus's job)
- Authentication (reverse proxy in front)
