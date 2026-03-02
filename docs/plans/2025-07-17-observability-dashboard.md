# Observability + Dashboard Implementation Plan

> **For Claude:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Add metrics collection, Prometheus exposition, JSON REST API, and a React dashboard to vmagent-go.

**Architecture:** New `observability/` package with `MetricsCollector` (in-memory counters/gauges/histograms + ring-buffer time-series). HTTP API server in scheduler serves `/api/v1/*`, `/metrics`, and embedded dashboard static files. React SPA in `dashboard/` built with Vite+TS+Tailwind+Recharts, embedded via `go:embed`.

**Tech Stack:** Go stdlib `net/http`, `github.com/prometheus/client_golang`, React 18, Vite, TypeScript, Tailwind CSS v4, Recharts, React Router v6.

---

### Task 1: MetricsCollector Core

**Files:**
- Create: `observability/collector.go`
- Create: `observability/collector_test.go`
- Create: `observability/doc.go`

Build the core metrics collector with thread-safe counters, gauges, and histograms.

**Step 1:** Create `observability/doc.go` with package doc.

**Step 2:** Write tests in `observability/collector_test.go`:
- `TestCounterIncrement` — increment a counter, verify value
- `TestGaugeSetAndGet` — set gauge, verify value
- `TestHistogramRecord` — record values, verify count/sum/percentiles
- `TestCounterLabels` — same metric name with different labels are independent
- `TestSnapshot` — `Snapshot()` returns all current values as a map
- `TestConcurrentAccess` — 100 goroutines incrementing simultaneously

**Step 3:** Run tests, verify they fail.

**Step 4:** Implement `observability/collector.go`:
- `MetricsCollector` struct with `sync.RWMutex`, maps for counters/gauges/histograms
- `NewMetricsCollector() *MetricsCollector`
- `IncCounter(name string, labels map[string]string)`
- `AddCounter(name string, value float64, labels map[string]string)`
- `SetGauge(name string, value float64, labels map[string]string)`
- `RecordHistogram(name string, value float64, labels map[string]string)`
- `Snapshot() map[string]any` — returns all metrics
- Internal: label key = `name{label1="v1",label2="v2"}` sorted
- Histogram buckets: `[]float64{1, 5, 10, 25, 50, 100, 250, 500, 1000, 5000, 10000}`

**Step 5:** Run tests, verify pass.

**Step 6:** Commit: `feat(observability): add MetricsCollector with counters, gauges, histograms`

---

### Task 2: Time-Series Ring Buffer

**Files:**
- Create: `observability/timeseries.go`
- Create: `observability/timeseries_test.go`

Ring buffer storing 1-second resolution metric samples with 1-hour retention.

**Step 1:** Write tests in `observability/timeseries_test.go`:
- `TestRingBufferAdd` — add samples, query them back
- `TestRingBufferWindow` — query with time window returns correct subset
- `TestRingBufferOverwrite` — after 3600 samples, oldest are dropped
- `TestRingBufferBucketed` — `Query(metric, window, bucketSize)` aggregates into time buckets
- `TestRingBufferEmpty` — query on empty buffer returns empty slice

**Step 2:** Run tests, verify fail.

**Step 3:** Implement `observability/timeseries.go`:
- `TimeSeriesSample` struct: `Timestamp time.Time`, `Value float64`
- `TimeSeriesBuffer` struct: ring buffer per metric key, capacity 3600
- `NewTimeSeriesBuffer() *TimeSeriesBuffer`
- `Record(metric string, value float64, ts time.Time)`
- `Query(metric string, window time.Duration) []TimeSeriesSample`
- `QueryBucketed(metric string, window time.Duration, bucketSize time.Duration) []TimeSeriesSample` — averages within each bucket
- `Metrics() []string` — list all recorded metric names

**Step 4:** Run tests, verify pass.

**Step 5:** Commit: `feat(observability): add time-series ring buffer with 1h retention`

---

### Task 3: Integrate MetricsCollector into TimeSeriesBuffer

**Files:**
- Modify: `observability/collector.go`
- Modify: `observability/collector_test.go`

MetricsCollector auto-records counter deltas and gauge values into the time-series buffer.

**Step 1:** Add test `TestCollectorTimeSeries` — increment counter, verify time-series has data.

**Step 2:** Run test, verify fail.

**Step 3:** Add `TimeSeriesBuffer` field to `MetricsCollector`. On each `IncCounter`/`SetGauge`, also call `tsBuffer.Record()`. Add `QueryTimeSeries(metric, window, bucketSize)` method that delegates to buffer.

**Step 4:** Run all tests, verify pass.

**Step 5:** Commit: `feat(observability): wire time-series recording into MetricsCollector`

---

### Task 4: Prometheus Exposition

**Files:**
- Create: `observability/prometheus.go`
- Create: `observability/prometheus_test.go`
- Modify: `go.mod` (add `github.com/prometheus/client_golang`)

Expose metrics in Prometheus text format.

**Step 1:** `go get github.com/prometheus/client_golang/prometheus github.com/prometheus/client_golang/prometheus/promhttp`

**Step 2:** Write test `TestPrometheusHandler` — create collector, register Prometheus metrics, HTTP GET `/metrics`, verify response contains expected metric names in Prometheus format.

**Step 3:** Run test, verify fail.

**Step 4:** Implement `observability/prometheus.go`:
- `PrometheusExporter` struct wrapping `*MetricsCollector`
- `NewPrometheusExporter(mc *MetricsCollector) *PrometheusExporter`
- `Handler() http.Handler` — returns promhttp handler
- `Describe`/`Collect` implementing `prometheus.Collector` interface
- Translates internal metrics to Prometheus types on each scrape

**Step 5:** Run tests, verify pass.

**Step 6:** Commit: `feat(observability): add Prometheus exposition endpoint`

---

### Task 5: Event Log (Tasks + Migrations)

**Files:**
- Create: `observability/eventlog.go`
- Create: `observability/eventlog_test.go`

Bounded ring buffer for recent task and migration events the API can serve.

**Step 1:** Write tests:
- `TestEventLogAdd` — add events, retrieve in order
- `TestEventLogCapacity` — oldest dropped when over 100
- `TestEventLogFilter` — filter by event type

**Step 2:** Run tests, verify fail.

**Step 3:** Implement `observability/eventlog.go`:
- `Event` struct: `ID, Type, Timestamp, AgentID, HostID, Details map[string]any`
- `EventLog` struct: ring buffer capacity 100, mutex
- `NewEventLog(capacity int) *EventLog`
- `Add(event Event)`
- `Recent(n int) []Event`
- `RecentByType(eventType string, n int) []Event`

**Step 4:** Run tests, verify pass.

**Step 5:** Commit: `feat(observability): add bounded event log for tasks and migrations`

---

### Task 6: HTTP API Server

**Files:**
- Create: `observability/api.go`
- Create: `observability/api_test.go`

JSON REST API that the dashboard polls.

**Step 1:** Write tests using `httptest.Server`:
- `TestAPIOverview` — GET `/api/v1/overview` returns JSON with host/agent counts
- `TestAPIHosts` — GET `/api/v1/hosts` returns host list
- `TestAPIAgents` — GET `/api/v1/agents` returns agent list
- `TestAPITasksRecent` — GET `/api/v1/tasks/recent` returns events
- `TestAPIMigrationsRecent` — GET `/api/v1/migrations/recent` returns events
- `TestAPITimeseries` — GET `/api/v1/metrics/timeseries?metric=tasks_submitted&window=5m`
- `TestAPICORS` — verify CORS headers present (for dev mode)

**Step 2:** Run tests, verify fail.

**Step 3:** Implement `observability/api.go`:
- `APIServer` struct holding: `*MetricsCollector`, `*EventLog`, `RegistryQuerier`, `HostQuerier` (interfaces for reading agent/host state)
- `RegistryQuerier` interface: `ListAgents() []AgentRecord`
- `HostQuerier` interface: `ListHosts() []HostRecord`
- `NewAPIServer(mc, eventlog, registry, hosts) *APIServer`
- `Handler() http.Handler` — returns mux with all routes
- Each endpoint: read from collector/eventlog/registry/hosts, marshal JSON
- CORS middleware for `Access-Control-Allow-Origin: *`
- Overview aggregates: count agents by status, sum resource usage, compute task rate from time-series

**Step 4:** Run tests, verify pass.

**Step 5:** Commit: `feat(observability): add JSON REST API for dashboard`

---

### Task 7: Wire Observability into Scheduler

**Files:**
- Modify: `scheduler/service.go` — add MetricsCollector, EventLog, APIServer; start HTTP server
- Modify: `scheduler/config.go` — add `APIListenAddr string` (default `:8080`)
- Modify: `scheduler/task_router.go` — record task metrics + events
- Modify: `scheduler/migration.go` — record migration metrics + events
- Create: `scheduler/observability_adapters.go` — implement RegistryQuerier/HostQuerier
- Create: `scheduler/observability_adapters_test.go`

**Step 1:** Add `APIListenAddr` to `SchedulerConfig` and `DefaultSchedulerConfig`.

**Step 2:** Create `scheduler/observability_adapters.go`:
- `RegistryAdapter` wrapping `*AgentRegistry`, implements `RegistryQuerier`
- `HostAdapter` wrapping `*HostManager`, implements `HostQuerier`
- Add `ListAgents()` to `AgentRegistry` and `ListHosts()` to `HostManager` if not already present

**Step 3:** Write tests for adapters.

**Step 4:** Modify `scheduler/service.go` `Start()`:
- Create `MetricsCollector`, `EventLog`, `PrometheusExporter`, `APIServer`
- Start HTTP server on `config.APIListenAddr` serving: `/api/v1/*` (APIServer), `/metrics` (Prometheus), `/` (dashboard static files)
- Inject collector into router and migration controller

**Step 5:** Modify `scheduler/task_router.go`:
- Add `metrics *observability.MetricsCollector` and `events *observability.EventLog` fields
- In `RouteTask`: `IncCounter("tasks_submitted")`, on success: `IncCounter("tasks_completed")` + `RecordHistogram("task_duration_ms", ...)`, on error: `IncCounter("tasks_failed")`
- `events.Add(Event{Type: "task", ...})`
- In `createAgent`: `IncCounter("vms_created")`

**Step 6:** Modify `scheduler/migration.go`:
- Add `metrics` and `events` fields
- In `MigrateAgent`: `IncCounter("migrations_started")`, on success: `IncCounter("migrations_completed")` + event, on error: `IncCounter("migrations_failed")`
- In `SuspendAgent`: `IncCounter("suspensions")` + event
- In `DrainHost`: `IncCounter("drains")` + event

**Step 7:** Modify `cmd/vmagent-scheduler/main.go` — add `-api-addr` flag.

**Step 8:** Run `go test ./...`, verify all pass.

**Step 9:** Commit: `feat(scheduler): wire observability into scheduler service`

---

### Task 8: Wire Observability into Node Worker

**Files:**
- Modify: `scheduler/node_worker.go` — add MetricsCollector, expose /metrics
- Modify: `scheduler/config.go` — add `MetricsListenAddr` to NodeWorkerConfig
- Modify: `cmd/vmagent-worker/main.go` — add `-metrics-addr` flag

**Step 1:** Add `MetricsListenAddr string` to `NodeWorkerConfig` (default `:9090`).

**Step 2:** In `NodeWorker.Start()`: create `MetricsCollector` + `PrometheusExporter`, start HTTP server on metrics addr.

**Step 3:** In `cmdCreateVM`: `IncCounter("vms_created")`. In `cmdDestroy`: `IncCounter("vms_destroyed")`. In `cmdSnapshot`: `IncCounter("snapshots_created")`. In `cmdRestore`: `IncCounter("snapshots_restored")`.

**Step 4:** Run `go test ./...`, verify pass.

**Step 5:** Commit: `feat(worker): add metrics collection and /metrics endpoint`

---

### Task 9: React Dashboard Scaffold

**Files:**
- Create: `dashboard/` (Vite project)

**Step 1:** `cd dashboard && npm create vite@latest . -- --template react-ts`

**Step 2:** `npm install react-router-dom recharts tailwindcss @tailwindcss/vite`

**Step 3:** Configure Tailwind in `vite.config.ts` (add `@tailwindcss/vite` plugin), add `@import "tailwindcss"` to `src/index.css`.

**Step 4:** Configure Vite proxy in `vite.config.ts`: `server.proxy: { '/api': 'http://localhost:8080', '/metrics': 'http://localhost:8080' }`

**Step 5:** Set up React Router in `src/App.tsx` with layout + 5 routes: `/`, `/hosts`, `/agents`, `/tasks`, `/migrations`.

**Step 6:** Create `src/hooks/usePolling.ts` — custom hook: `usePolling<T>(url: string, intervalMs: number): { data: T | null, loading: boolean, error: string | null }`

**Step 7:** Create `src/components/Layout.tsx` — sidebar nav + main content area.

**Step 8:** `npm run build` to verify it compiles.

**Step 9:** Commit: `feat(dashboard): scaffold React + Vite + Tailwind + Router`

---

### Task 10: Dashboard — Cluster Overview Page

**Files:**
- Create: `dashboard/src/pages/Overview.tsx`
- Create: `dashboard/src/components/StatCard.tsx`
- Create: `dashboard/src/components/SparklineChart.tsx`
- Create: `dashboard/src/types.ts`

**Step 1:** Define TypeScript types in `src/types.ts` matching API response shapes (OverviewData, HostData, AgentData, TaskEvent, MigrationEvent, TimeSeriesPoint).

**Step 2:** Create `StatCard` — title, value, optional delta/trend indicator.

**Step 3:** Create `SparklineChart` — small Recharts `AreaChart` for inline metric viz.

**Step 4:** Create `Overview.tsx`:
- Polls `/api/v1/overview` every 5s
- Stat cards: Total Hosts, Active Agents, Tasks/min, Resource Utilization %
- Sparklines: task rate (5m), resource usage (5m)
- Agent status breakdown (pie or bar)

**Step 5:** `npm run build`, verify.

**Step 6:** Commit: `feat(dashboard): add cluster overview page`

---

### Task 11: Dashboard — Hosts Page

**Files:**
- Create: `dashboard/src/pages/Hosts.tsx`
- Create: `dashboard/src/components/ResourceBar.tsx`
- Create: `dashboard/src/components/StatusBadge.tsx`

**Step 1:** Create `ResourceBar` — horizontal bar showing used/total (memory, vCPUs).

**Step 2:** Create `StatusBadge` — colored pill for active/draining/offline.

**Step 3:** Create `Hosts.tsx`:
- Polls `/api/v1/hosts` every 5s
- Sortable table: Host ID, Status, Memory (bar), vCPUs (bar), Running VMs, Last Heartbeat
- Click column headers to sort

**Step 4:** `npm run build`, verify.

**Step 5:** Commit: `feat(dashboard): add hosts page`

---

### Task 12: Dashboard — Agents Page

**Files:**
- Create: `dashboard/src/pages/Agents.tsx`

**Step 1:** Create `Agents.tsx`:
- Polls `/api/v1/agents` every 5s
- Filterable by status (dropdown/tabs)
- Searchable by customer ID
- Table: Agent ID, Customer, Status (badge), Host, Last Seen (relative time), Idle Since, Tasks Completed
- Sortable columns

**Step 2:** `npm run build`, verify.

**Step 3:** Commit: `feat(dashboard): add agents page`

---

### Task 13: Dashboard — Tasks Page

**Files:**
- Create: `dashboard/src/pages/Tasks.tsx`

**Step 1:** Create `Tasks.tsx`:
- Polls `/api/v1/tasks/recent` every 5s and `/api/v1/metrics/timeseries?metric=task_duration_ms&window=5m` every 10s
- Recent tasks table: timestamp, agent, status, duration
- Duration histogram (Recharts BarChart)
- Success rate chart (Recharts LineChart)

**Step 2:** `npm run build`, verify.

**Step 3:** Commit: `feat(dashboard): add tasks page`

---

### Task 14: Dashboard — Migrations Page

**Files:**
- Create: `dashboard/src/pages/Migrations.tsx`

**Step 1:** Create `Migrations.tsx`:
- Polls `/api/v1/migrations/recent` every 5s
- Event list with type badges (migrate/suspend/drain)
- Timeline-style layout, newest first
- Show: timestamp, type, agent ID, source host, target host, duration, status

**Step 2:** `npm run build`, verify.

**Step 3:** Commit: `feat(dashboard): add migrations page`

---

### Task 15: Embed Dashboard in Go Binary

**Files:**
- Create: `observability/dashboard_embed.go`
- Modify: `observability/api.go` — serve static files
- Modify: `.gitignore` — add `dashboard/node_modules/`

**Step 1:** Run `cd dashboard && npm run build` to produce `dashboard/dist/`.

**Step 2:** Create `observability/dashboard_embed.go`:
```go
package observability

import "embed"

//go:embed dashboard_dist/*
var DashboardFS embed.FS
```

Note: build script copies `dashboard/dist/` → `observability/dashboard_dist/` before `go build`.

**Step 3:** Modify `APIServer.Handler()`: serve embedded FS at `/` as fallback (SPA: all non-API, non-metrics routes serve `index.html`).

**Step 4:** Add a `Makefile` at project root with targets: `build-dashboard`, `embed-dashboard`, `build` (runs both then `go build ./cmd/...`).

**Step 5:** Verify: `make build && ./vmagent-scheduler -api-addr :8080` → open browser to `http://localhost:8080/` shows dashboard.

**Step 6:** Commit: `feat: embed dashboard in Go binary via embed.FS`

---

### Task 16: Integration Test + README Update

**Files:**
- Create: `observability/integration_test.go`
- Modify: `README.md`

**Step 1:** Write integration test: create full stack (MetricsCollector + EventLog + APIServer with mock queriers), record some metrics/events, hit all API endpoints, verify JSON responses.

**Step 2:** Run `go test ./... -v`, verify all pass.

**Step 3:** Update README.md: add Observability section covering `/metrics`, API endpoints, dashboard access, build instructions.

**Step 4:** Commit: `docs: add observability section to README`

**Step 5:** Run full test suite one final time: `go test ./... -count=1`

---

## Task Summary

| # | Task | Package |
|---|------|---------|
| 1 | MetricsCollector core | observability/ |
| 2 | Time-series ring buffer | observability/ |
| 3 | Wire time-series into collector | observability/ |
| 4 | Prometheus exposition | observability/ |
| 5 | Event log | observability/ |
| 6 | HTTP API server | observability/ |
| 7 | Wire into scheduler | scheduler/ |
| 8 | Wire into node worker | scheduler/ |
| 9 | React dashboard scaffold | dashboard/ |
| 10 | Overview page | dashboard/ |
| 11 | Hosts page | dashboard/ |
| 12 | Agents page | dashboard/ |
| 13 | Tasks page | dashboard/ |
| 14 | Migrations page | dashboard/ |
| 15 | Embed dashboard in binary | observability/ |
| 16 | Integration test + README | all |
