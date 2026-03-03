package observability

import (
	"math"
	"sync"
	"testing"
	"time"
)

func TestCounterIncrement(t *testing.T) {
	mc := NewMetricsCollector()

	mc.IncCounter("requests_total", nil)
	mc.IncCounter("requests_total", nil)
	mc.IncCounter("requests_total", nil)

	snap := mc.Snapshot()
	val, ok := snap["requests_total"]
	if !ok {
		t.Fatal("expected requests_total in snapshot")
	}
	if val != float64(3) {
		t.Fatalf("expected 3, got %v", val)
	}
}

func TestGaugeSetAndGet(t *testing.T) {
	mc := NewMetricsCollector()

	mc.SetGauge("cpu_usage", 0.75, nil)
	snap := mc.Snapshot()
	val, ok := snap["cpu_usage"]
	if !ok {
		t.Fatal("expected cpu_usage in snapshot")
	}
	if val != 0.75 {
		t.Fatalf("expected 0.75, got %v", val)
	}

	// Overwrite with new value
	mc.SetGauge("cpu_usage", 0.50, nil)
	snap = mc.Snapshot()
	if snap["cpu_usage"] != 0.50 {
		t.Fatalf("expected 0.50 after overwrite, got %v", snap["cpu_usage"])
	}
}

func TestHistogramRecord(t *testing.T) {
	mc := NewMetricsCollector()

	values := []float64{3, 7, 12, 50, 100}
	for _, v := range values {
		mc.RecordHistogram("latency", v, nil)
	}

	snap := mc.Snapshot()
	raw, ok := snap["latency"]
	if !ok {
		t.Fatal("expected latency in snapshot")
	}

	h, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("expected histogram map, got %T", raw)
	}

	if h["count"] != uint64(5) {
		t.Fatalf("expected count=5, got %v", h["count"])
	}

	expectedSum := 3.0 + 7 + 12 + 50 + 100
	if h["sum"] != expectedSum {
		t.Fatalf("expected sum=%v, got %v", expectedSum, h["sum"])
	}

	// Check buckets exist and have correct counts
	buckets, ok := h["buckets"].(map[float64]uint64)
	if !ok {
		t.Fatalf("expected buckets map, got %T", h["buckets"])
	}

	// bucket 5 should have count 1 (value 3)
	if buckets[5] != 1 {
		t.Fatalf("expected bucket[5]=1, got %v", buckets[5])
	}
	// bucket 10 should have count 2 (values 3, 7)
	if buckets[10] != 2 {
		t.Fatalf("expected bucket[10]=2, got %v", buckets[10])
	}
	// bucket 25 should have count 3 (values 3, 7, 12)
	if buckets[25] != 3 {
		t.Fatalf("expected bucket[25]=3, got %v", buckets[25])
	}
	// bucket 100 should have count 5 (all values)
	if buckets[100] != 5 {
		t.Fatalf("expected bucket[100]=5, got %v", buckets[100])
	}
}

func TestCounterLabels(t *testing.T) {
	mc := NewMetricsCollector()

	mc.IncCounter("http_requests", map[string]string{"method": "GET"})
	mc.IncCounter("http_requests", map[string]string{"method": "GET"})
	mc.IncCounter("http_requests", map[string]string{"method": "POST"})

	snap := mc.Snapshot()

	getVal, ok := snap[`http_requests{method="GET"}`]
	if !ok {
		t.Fatal("expected http_requests with GET label")
	}
	if getVal != float64(2) {
		t.Fatalf("expected GET=2, got %v", getVal)
	}

	postVal, ok := snap[`http_requests{method="POST"}`]
	if !ok {
		t.Fatal("expected http_requests with POST label")
	}
	if postVal != float64(1) {
		t.Fatalf("expected POST=1, got %v", postVal)
	}
}

func TestSnapshot(t *testing.T) {
	mc := NewMetricsCollector()

	mc.IncCounter("c1", nil)
	mc.AddCounter("c2", 5.5, nil)
	mc.SetGauge("g1", 42.0, nil)
	mc.RecordHistogram("h1", 10, nil)

	snap := mc.Snapshot()

	if snap["c1"] != float64(1) {
		t.Fatalf("c1: expected 1, got %v", snap["c1"])
	}
	if snap["c2"] != 5.5 {
		t.Fatalf("c2: expected 5.5, got %v", snap["c2"])
	}
	if snap["g1"] != 42.0 {
		t.Fatalf("g1: expected 42, got %v", snap["g1"])
	}
	if _, ok := snap["h1"]; !ok {
		t.Fatal("expected h1 in snapshot")
	}

	// Verify snapshot is a copy — mutating it shouldn't affect collector
	snap["c1"] = float64(999)
	snap2 := mc.Snapshot()
	if snap2["c1"] != float64(1) {
		t.Fatal("snapshot should be a copy, not a reference")
	}
}

func TestConcurrentAccess(t *testing.T) {
	mc := NewMetricsCollector()

	const goroutines = 100
	const iterations = 1000

	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				mc.IncCounter("concurrent_counter", nil)
				mc.SetGauge("concurrent_gauge", float64(j), nil)
				mc.RecordHistogram("concurrent_hist", float64(j), nil)
			}
		}()
	}

	wg.Wait()

	snap := mc.Snapshot()

	counterVal := snap["concurrent_counter"].(float64)
	expected := float64(goroutines * iterations)
	if math.Abs(counterVal-expected) > 0.1 {
		t.Fatalf("expected counter=%v, got %v", expected, counterVal)
	}

	h := snap["concurrent_hist"].(map[string]any)
	if h["count"] != uint64(goroutines*iterations) {
		t.Fatalf("expected histogram count=%v, got %v", goroutines*iterations, h["count"])
	}
}

func TestCollectorTimeSeries(t *testing.T) {
	mc := NewMetricsCollector()

	// Increment a counter several times.
	mc.IncCounter("ts_requests", nil)
	mc.IncCounter("ts_requests", nil)
	mc.AddCounter("ts_requests", 3, nil)

	// Query the time-series for the counter — should have recorded deltas.
	// Use a tiny bucket size so each sample gets its own bucket.
	samples := mc.QueryTimeSeries("ts_requests", 1*time.Hour, 1*time.Nanosecond)
	if len(samples) == 0 {
		t.Fatal("expected time-series data for counter, got none")
	}
	// Sum of recorded deltas should be 1+1+3 = 5.
	var sum float64
	for _, s := range samples {
		sum += s.Value
	}
	if sum != 5.0 {
		t.Fatalf("expected time-series delta sum=5, got %v", sum)
	}

	// Set a gauge and verify it records to time-series.
	mc.SetGauge("ts_cpu", 0.75, nil)
	mc.SetGauge("ts_cpu", 0.50, nil)

	samples = mc.QueryTimeSeries("ts_cpu", 1*time.Hour, 1*time.Hour)
	if len(samples) == 0 {
		t.Fatal("expected time-series data for gauge, got none")
	}

	// Verify TimeSeriesMetrics lists the recorded metrics.
	metrics := mc.TimeSeriesMetrics()
	if len(metrics) < 2 {
		t.Fatalf("expected at least 2 time-series metrics, got %d", len(metrics))
	}

	found := map[string]bool{}
	for _, m := range metrics {
		found[m] = true
	}
	if !found["ts_requests"] {
		t.Error("expected ts_requests in time-series metrics")
	}
	if !found["ts_cpu"] {
		t.Error("expected ts_cpu in time-series metrics")
	}
}

func TestCollectorTimeSeriesWithLabels(t *testing.T) {
	mc := NewMetricsCollector()

	mc.IncCounter("http_req", map[string]string{"method": "GET"})
	mc.IncCounter("http_req", map[string]string{"method": "POST"})

	// Each label combination should be a separate time-series key.
	getKey := `http_req{method="GET"}`
	postKey := `http_req{method="POST"}`

	getSamples := mc.QueryTimeSeries(getKey, 1*time.Hour, 1*time.Hour)
	if len(getSamples) == 0 {
		t.Fatal("expected time-series data for GET counter")
	}
	postSamples := mc.QueryTimeSeries(postKey, 1*time.Hour, 1*time.Hour)
	if len(postSamples) == 0 {
		t.Fatal("expected time-series data for POST counter")
	}
}
