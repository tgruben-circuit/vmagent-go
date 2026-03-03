// Package observability provides metrics collection, health checking, and
// diagnostic tooling for vmagent-go. The central type is MetricsCollector,
// which offers thread-safe counters, gauges, and histograms that can be
// consumed by exporters or health endpoints.
package observability
