package observability

import (
	"net/http"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// PrometheusExporter exposes a MetricsCollector's data as Prometheus metrics.
// It implements prometheus.Collector so it can be registered with a
// prometheus.Registry.
type PrometheusExporter struct {
	mc *MetricsCollector
}

// NewPrometheusExporter returns a new PrometheusExporter wrapping the given
// MetricsCollector.
func NewPrometheusExporter(mc *MetricsCollector) *PrometheusExporter {
	return &PrometheusExporter{mc: mc}
}

// Describe implements prometheus.Collector. Because the set of metrics is
// dynamic (driven by whatever the application records), we send no descriptors
// and instead mark this as an unchecked collector.
func (pe *PrometheusExporter) Describe(ch chan<- *prometheus.Desc) {
	// Sending no descriptors makes this an "unchecked" collector, which is
	// the standard pattern for dynamic metric sets.
}

// Collect implements prometheus.Collector. It takes a snapshot of the
// underlying MetricsCollector and emits prometheus metrics.
func (pe *PrometheusExporter) Collect(ch chan<- prometheus.Metric) {
	pe.mc.mu.RLock()
	defer pe.mc.mu.RUnlock()

	for key, c := range pe.mc.counters {
		name, labelNames, labelValues := parseMetricKey(key)
		desc := prometheus.NewDesc(name, "", labelNames, nil)
		m, err := prometheus.NewConstMetric(desc, prometheus.CounterValue, c.load(), labelValues...)
		if err == nil {
			ch <- m
		}
	}

	for key, g := range pe.mc.gauges {
		name, labelNames, labelValues := parseMetricKey(key)
		desc := prometheus.NewDesc(name, "", labelNames, nil)
		m, err := prometheus.NewConstMetric(desc, prometheus.GaugeValue, g.load(), labelValues...)
		if err == nil {
			ch <- m
		}
	}

	for key, h := range pe.mc.histograms {
		name, labelNames, labelValues := parseMetricKey(key)
		snap := h.snapshot()

		count := snap["count"].(uint64)
		sum := snap["sum"].(float64)
		buckets := snap["buckets"].(map[float64]uint64)

		desc := prometheus.NewDesc(name, "", labelNames, nil)
		m, err := prometheus.NewConstHistogram(desc, count, sum, buckets, labelValues...)
		if err == nil {
			ch <- m
		}
	}
}

// Handler returns an http.Handler that serves metrics in Prometheus text
// format.
func (pe *PrometheusExporter) Handler() http.Handler {
	reg := prometheus.NewRegistry()
	reg.MustRegister(pe)
	return promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
}

// parseMetricKey parses the internal metric key format
// "name{k1=\"v1\",k2=\"v2\"}" into separate name, label-name, and
// label-value slices. For bare names (no labels), the label slices are nil.
func parseMetricKey(key string) (name string, labelNames []string, labelValues []string) {
	idx := strings.IndexByte(key, '{')
	if idx < 0 {
		return key, nil, nil
	}
	name = key[:idx]

	// Strip surrounding braces.
	labelPart := key[idx+1 : len(key)-1] // e.g. `k1="v1",k2="v2"`

	// Split on "," but only outside quotes.
	pairs := splitLabelPairs(labelPart)
	for _, pair := range pairs {
		eq := strings.IndexByte(pair, '=')
		if eq < 0 {
			continue
		}
		lk := pair[:eq]
		lv := pair[eq+1:]
		// Strip surrounding quotes from value.
		if len(lv) >= 2 && lv[0] == '"' && lv[len(lv)-1] == '"' {
			lv = lv[1 : len(lv)-1]
		}
		labelNames = append(labelNames, lk)
		labelValues = append(labelValues, lv)
	}
	return name, labelNames, labelValues
}

// splitLabelPairs splits a label string like `k1="v1",k2="v2"` on commas
// that are outside of quoted values.
func splitLabelPairs(s string) []string {
	var pairs []string
	inQuote := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case ',':
			if !inQuote {
				pairs = append(pairs, s[start:i])
				start = i + 1
			}
		}
	}
	if start < len(s) {
		pairs = append(pairs, s[start:])
	}
	return pairs
}
