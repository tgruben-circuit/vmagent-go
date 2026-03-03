package observability

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrometheusHandler(t *testing.T) {
	mc := NewMetricsCollector()

	// Add counter values.
	mc.AddCounter("http_requests_total", 42, nil)
	mc.AddCounter("http_requests_total", 10, map[string]string{"method": "GET", "status": "200"})

	// Set gauge values.
	mc.SetGauge("cpu_usage", 0.75, nil)
	mc.SetGauge("memory_bytes", 1024, map[string]string{"host": "node1"})

	// Record histogram values.
	mc.RecordHistogram("request_duration_ms", 5, nil)
	mc.RecordHistogram("request_duration_ms", 50, nil)
	mc.RecordHistogram("request_duration_ms", 500, nil)

	exporter := NewPrometheusExporter(mc)
	handler := exporter.Handler()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	text := string(body)

	// Verify counters appear.
	if !strings.Contains(text, "http_requests_total") {
		t.Errorf("missing http_requests_total in output:\n%s", text)
	}
	if !strings.Contains(text, `http_requests_total{method="GET",status="200"} 10`) {
		t.Errorf("missing labeled counter in output:\n%s", text)
	}

	// Verify gauges appear.
	if !strings.Contains(text, "cpu_usage") {
		t.Errorf("missing cpu_usage in output:\n%s", text)
	}
	if !strings.Contains(text, `memory_bytes{host="node1"} 1024`) {
		t.Errorf("missing labeled gauge in output:\n%s", text)
	}

	// Verify histogram metrics appear.
	if !strings.Contains(text, "request_duration_ms_bucket") {
		t.Errorf("missing histogram bucket in output:\n%s", text)
	}
	if !strings.Contains(text, "request_duration_ms_sum") {
		t.Errorf("missing histogram sum in output:\n%s", text)
	}
	if !strings.Contains(text, "request_duration_ms_count") {
		t.Errorf("missing histogram count in output:\n%s", text)
	}
}
