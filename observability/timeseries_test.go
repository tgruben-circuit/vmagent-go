package observability

import (
	"sort"
	"testing"
	"time"
)

func TestRingBufferAdd(t *testing.T) {
	buf := NewTimeSeriesBuffer()
	now := time.Now()

	buf.Record("cpu", 42.0, now)
	buf.Record("cpu", 55.0, now.Add(1*time.Second))
	buf.Record("cpu", 73.0, now.Add(2*time.Second))

	// Query with a window large enough to include all samples.
	samples := buf.Query("cpu", 1*time.Hour)
	if len(samples) != 3 {
		t.Fatalf("expected 3 samples, got %d", len(samples))
	}

	// Verify values in order.
	expected := []float64{42.0, 55.0, 73.0}
	for i, s := range samples {
		if s.Value != expected[i] {
			t.Errorf("sample[%d]: expected value %.1f, got %.1f", i, expected[i], s.Value)
		}
	}
}

func TestRingBufferWindow(t *testing.T) {
	buf := NewTimeSeriesBuffer()
	now := time.Now()

	// Record samples spread across 10 seconds.
	for i := 0; i < 10; i++ {
		buf.Record("mem", float64(i), now.Add(time.Duration(i)*time.Second))
	}

	// Query only last 4 seconds — cutoff = (now+9s) - 4s = now+5s,
	// so samples at t=5,6,7,8,9 are returned (5 samples).
	samples := buf.Query("mem", 4*time.Second)
	if len(samples) != 5 {
		t.Fatalf("expected 5 samples in 4s window, got %d", len(samples))
	}
	for i, s := range samples {
		expectedVal := float64(i + 5)
		if s.Value != expectedVal {
			t.Errorf("sample[%d]: expected %.1f, got %.1f", i, expectedVal, s.Value)
		}
	}

	// Query a metric that doesn't exist.
	samples = buf.Query("disk", 5*time.Second)
	if len(samples) != 0 {
		t.Errorf("expected 0 samples for unknown metric, got %d", len(samples))
	}
}

func TestRingBufferOverwrite(t *testing.T) {
	buf := NewTimeSeriesBuffer()
	now := time.Now()

	// Fill beyond capacity (3600). Write 3700 samples.
	for i := 0; i < 3700; i++ {
		buf.Record("net", float64(i), now.Add(time.Duration(i)*time.Second))
	}

	// Query all — should get exactly 3600 (the capacity).
	samples := buf.Query("net", 2*time.Hour) // large window
	if len(samples) != 3600 {
		t.Fatalf("expected 3600 samples after overwrite, got %d", len(samples))
	}

	// The oldest retained sample should have value 100 (index 3700-3600).
	if samples[0].Value != 100.0 {
		t.Errorf("oldest sample: expected value 100, got %.1f", samples[0].Value)
	}
	// The newest should have value 3699.
	if samples[len(samples)-1].Value != 3699.0 {
		t.Errorf("newest sample: expected value 3699, got %.1f", samples[len(samples)-1].Value)
	}
}

func TestRingBufferBucketed(t *testing.T) {
	buf := NewTimeSeriesBuffer()
	now := time.Now().Truncate(time.Minute) // align to minute boundary for predictability

	// Record 60 samples over 60 seconds (values 0..59).
	for i := 0; i < 60; i++ {
		buf.Record("rps", float64(i), now.Add(time.Duration(i)*time.Second))
	}

	// QueryBucketed with 10-second buckets over 60 seconds.
	buckets := buf.QueryBucketed("rps", 60*time.Second, 10*time.Second)

	// We expect 6 buckets.
	if len(buckets) != 6 {
		t.Fatalf("expected 6 buckets, got %d", len(buckets))
	}

	// Each bucket should be the average of 10 consecutive values.
	// Bucket 0: avg(0..9) = 4.5, Bucket 1: avg(10..19) = 14.5, etc.
	for i, b := range buckets {
		expectedAvg := float64(i*10) + 4.5
		if b.Value < expectedAvg-0.01 || b.Value > expectedAvg+0.01 {
			t.Errorf("bucket[%d]: expected avg %.1f, got %.1f", i, expectedAvg, b.Value)
		}
	}
}

func TestRingBufferEmpty(t *testing.T) {
	buf := NewTimeSeriesBuffer()

	samples := buf.Query("anything", 1*time.Hour)
	if samples == nil {
		t.Fatal("expected non-nil empty slice, got nil")
	}
	if len(samples) != 0 {
		t.Errorf("expected 0 samples from empty buffer, got %d", len(samples))
	}

	buckets := buf.QueryBucketed("anything", 1*time.Hour, 10*time.Second)
	if buckets == nil {
		t.Fatal("expected non-nil empty slice from bucketed query, got nil")
	}
	if len(buckets) != 0 {
		t.Errorf("expected 0 buckets from empty buffer, got %d", len(buckets))
	}

	metrics := buf.Metrics()
	if len(metrics) != 0 {
		t.Errorf("expected 0 metrics from empty buffer, got %d", len(metrics))
	}
}

func TestRingBufferMetrics(t *testing.T) {
	buf := NewTimeSeriesBuffer()
	now := time.Now()

	buf.Record("cpu", 1.0, now)
	buf.Record("mem", 2.0, now)
	buf.Record("disk", 3.0, now)

	metrics := buf.Metrics()
	if len(metrics) != 3 {
		t.Fatalf("expected 3 metrics, got %d", len(metrics))
	}

	sort.Strings(metrics)
	expected := []string{"cpu", "disk", "mem"}
	for i, m := range metrics {
		if m != expected[i] {
			t.Errorf("metric[%d]: expected %q, got %q", i, expected[i], m)
		}
	}
}
