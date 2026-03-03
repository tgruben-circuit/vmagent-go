package observability

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// histogramBuckets defines the upper bounds for histogram bucketing.
var histogramBuckets = []float64{1, 5, 10, 25, 50, 100, 250, 500, 1000, 5000, 10000}

// counter is a monotonically increasing value stored atomically as uint64 bits.
type counter struct {
	// bits stores float64 value as uint64 bits for atomic operations.
	bits uint64
}

func (c *counter) add(delta float64) {
	for {
		old := atomic.LoadUint64(&c.bits)
		newVal := math.Float64frombits(old) + delta
		if atomic.CompareAndSwapUint64(&c.bits, old, math.Float64bits(newVal)) {
			return
		}
	}
}

func (c *counter) load() float64 {
	return math.Float64frombits(atomic.LoadUint64(&c.bits))
}

// gauge stores a float64 value that can be set to arbitrary values.
type gauge struct {
	mu    sync.Mutex
	value float64
}

func (g *gauge) set(v float64) {
	g.mu.Lock()
	g.value = v
	g.mu.Unlock()
}

func (g *gauge) load() float64 {
	g.mu.Lock()
	v := g.value
	g.mu.Unlock()
	return v
}

// histogram tracks the distribution of observed values.
type histogram struct {
	mu      sync.Mutex
	count   uint64
	sum     float64
	buckets []uint64 // cumulative counts, one per bucket bound
}

func newHistogram() *histogram {
	return &histogram{
		buckets: make([]uint64, len(histogramBuckets)),
	}
}

func (h *histogram) record(v float64) {
	h.mu.Lock()
	h.count++
	h.sum += v
	for i, bound := range histogramBuckets {
		if v <= bound {
			h.buckets[i]++
		}
	}
	h.mu.Unlock()
}

func (h *histogram) snapshot() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()

	bucketsCopy := make(map[float64]uint64, len(histogramBuckets))
	for i, bound := range histogramBuckets {
		bucketsCopy[bound] = h.buckets[i]
	}
	return map[string]any{
		"count":   h.count,
		"sum":     h.sum,
		"buckets": bucketsCopy,
	}
}

// MetricsCollector provides thread-safe counters, gauges, and histograms.
// Every counter delta and gauge value is automatically recorded into an
// internal TimeSeriesBuffer for historical queries.
type MetricsCollector struct {
	mu         sync.RWMutex
	counters   map[string]*counter
	gauges     map[string]*gauge
	histograms map[string]*histogram
	timeSeries *TimeSeriesBuffer
}

// NewMetricsCollector returns a ready-to-use MetricsCollector.
func NewMetricsCollector() *MetricsCollector {
	return &MetricsCollector{
		counters:   make(map[string]*counter),
		gauges:     make(map[string]*gauge),
		histograms: make(map[string]*histogram),
		timeSeries: NewTimeSeriesBuffer(),
	}
}

// IncCounter increments the named counter by 1.
func (mc *MetricsCollector) IncCounter(name string, labels map[string]string) {
	mc.AddCounter(name, 1, labels)
}

// AddCounter adds the given value to the named counter.
func (mc *MetricsCollector) AddCounter(name string, value float64, labels map[string]string) {
	key := metricKey(name, labels)

	// Fast path: read lock.
	mc.mu.RLock()
	c, ok := mc.counters[key]
	mc.mu.RUnlock()
	if ok {
		c.add(value)
		mc.timeSeries.Record(key, value, time.Now())
		return
	}

	// Slow path: write lock to create.
	mc.mu.Lock()
	c, ok = mc.counters[key]
	if !ok {
		c = &counter{}
		mc.counters[key] = c
	}
	mc.mu.Unlock()
	c.add(value)
	mc.timeSeries.Record(key, value, time.Now())
}

// SetGauge sets the named gauge to the given value.
func (mc *MetricsCollector) SetGauge(name string, value float64, labels map[string]string) {
	key := metricKey(name, labels)

	mc.mu.RLock()
	g, ok := mc.gauges[key]
	mc.mu.RUnlock()
	if ok {
		g.set(value)
		mc.timeSeries.Record(key, value, time.Now())
		return
	}

	mc.mu.Lock()
	g, ok = mc.gauges[key]
	if !ok {
		g = &gauge{}
		mc.gauges[key] = g
	}
	mc.mu.Unlock()
	g.set(value)
	mc.timeSeries.Record(key, value, time.Now())
}

// RecordHistogram records an observation into the named histogram.
func (mc *MetricsCollector) RecordHistogram(name string, value float64, labels map[string]string) {
	key := metricKey(name, labels)

	mc.mu.RLock()
	h, ok := mc.histograms[key]
	mc.mu.RUnlock()
	if ok {
		h.record(value)
		return
	}

	mc.mu.Lock()
	h, ok = mc.histograms[key]
	if !ok {
		h = newHistogram()
		mc.histograms[key] = h
	}
	mc.mu.Unlock()
	h.record(value)
}

// Snapshot returns a copy of all current metric values keyed by their full
// metric key (name + sorted labels).
func (mc *MetricsCollector) Snapshot() map[string]any {
	mc.mu.RLock()
	defer mc.mu.RUnlock()

	out := make(map[string]any, len(mc.counters)+len(mc.gauges)+len(mc.histograms))
	for k, c := range mc.counters {
		out[k] = c.load()
	}
	for k, g := range mc.gauges {
		out[k] = g.load()
	}
	for k, h := range mc.histograms {
		out[k] = h.snapshot()
	}
	return out
}

// QueryTimeSeries delegates to the internal TimeSeriesBuffer's QueryBucketed
// method, returning aggregated time-series samples for the given metric key.
func (mc *MetricsCollector) QueryTimeSeries(metric string, window time.Duration, bucketSize time.Duration) []TimeSeriesSample {
	return mc.timeSeries.QueryBucketed(metric, window, bucketSize)
}

// TimeSeriesMetrics returns the names of all metrics that have recorded
// time-series samples.
func (mc *MetricsCollector) TimeSeriesMetrics() []string {
	return mc.timeSeries.Metrics()
}

// metricKey builds the canonical key for a metric: name{sorted labels}.
func metricKey(name string, labels map[string]string) string {
	if len(labels) == 0 {
		return name
	}

	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteString(name)
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%s=%q", k, labels[k])
	}
	b.WriteByte('}')
	return b.String()
}
