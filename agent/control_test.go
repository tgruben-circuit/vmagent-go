package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// ── Test helpers ───────────────────────────────────────────

// newTestControlServer creates a test runtime and wraps it in a ControlServer
// fronted by httptest.Server. Caller should defer ts.Close().
func newTestControlServer(t *testing.T) (*httptest.Server, *AgentRuntime) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "ctrl_test.db")
	cfg := AgentConfig{
		StateDBPath:        dbPath,
		CustomerID:         "ctrl-test-customer",
		OrgID:              "ctrl-test-org",
		IdleTimeoutSeconds: 300,
		MaxTaskRetries:     3,
		Model:              "claude-sonnet-4-20250514",
	}
	rt, err := NewAgentRuntime(cfg, &MockLLMClient{})
	if err != nil {
		t.Fatalf("NewAgentRuntime: %v", err)
	}
	t.Cleanup(func() { rt.state.Close() })

	// Initialize state so queries work
	if err := rt.state.Initialize(cfg.CustomerID, cfg.OrgID); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	_ = rt.state.Commit()

	cs := NewControlServer(rt)
	ts := httptest.NewServer(cs.mux)
	t.Cleanup(ts.Close)

	return ts, rt
}

func getJSON(t *testing.T, url string) (int, map[string]interface{}) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var result map[string]interface{}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("unmarshal response from %s: %v (body: %s)", url, err, string(body))
	}
	return resp.StatusCode, result
}

func postJSON(t *testing.T, url string, payload interface{}) (int, map[string]interface{}) {
	t.Helper()
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	var result map[string]interface{}
	if err := json.Unmarshal(respBody, &result); err != nil {
		t.Fatalf("unmarshal response from %s: %v (body: %s)", url, err, string(respBody))
	}
	return resp.StatusCode, result
}

// ── Tests ──────────────────────────────────────────────────

func TestHealthEndpoint_Healthy(t *testing.T) {
	ts, rt := newTestControlServer(t)

	// Set runtime to idle (healthy)
	rt.mu.Lock()
	rt.status = StatusIdle
	rt.mu.Unlock()

	status, body := getJSON(t, ts.URL+"/health")
	if status != 200 {
		t.Fatalf("expected 200, got %d", status)
	}
	if body["status"] != "ok" {
		t.Fatalf("expected status=ok, got %v", body["status"])
	}
}

func TestHealthEndpoint_Unavailable(t *testing.T) {
	ts, rt := newTestControlServer(t)

	// Set runtime to paused (unhealthy)
	rt.mu.Lock()
	rt.status = StatusPaused
	rt.mu.Unlock()

	status, body := getJSON(t, ts.URL+"/health")
	if status != 503 {
		t.Fatalf("expected 503, got %d", status)
	}
	if body["status"] != "unavailable" {
		t.Fatalf("expected status=unavailable, got %v", body["status"])
	}
}

func TestStatusEndpoint(t *testing.T) {
	ts, rt := newTestControlServer(t)

	rt.mu.Lock()
	rt.status = StatusIdle
	rt.mu.Unlock()

	status, body := getJSON(t, ts.URL+"/status")
	if status != 200 {
		t.Fatalf("expected 200, got %d", status)
	}
	if body["status"] != "idle" {
		t.Fatalf("expected status=idle, got %v", body["status"])
	}
	if body["customer_id"] != "ctrl-test-customer" {
		t.Fatalf("expected customer_id=ctrl-test-customer, got %v", body["customer_id"])
	}
}

func TestSubmitTaskEndpoint(t *testing.T) {
	ts, rt := newTestControlServer(t)

	// Set to idle so it can accept tasks
	rt.mu.Lock()
	rt.status = StatusIdle
	rt.mu.Unlock()

	payload := map[string]interface{}{
		"type": "support_query",
		"input": map[string]interface{}{
			"message":    "How do I reset my password?",
			"session_id": "sess-1",
		},
	}

	status, body := postJSON(t, ts.URL+"/task", payload)
	if status != 201 {
		t.Fatalf("expected 201, got %d", status)
	}
	if body["status"] != "accepted" {
		t.Fatalf("expected status=accepted, got %v", body["status"])
	}
	// task_id should be a number > 0
	taskID, ok := body["task_id"].(float64)
	if !ok || taskID <= 0 {
		t.Fatalf("expected task_id > 0, got %v", body["task_id"])
	}
}

func TestSubmitTaskEndpoint_InvalidJSON(t *testing.T) {
	ts, _ := newTestControlServer(t)

	resp, err := http.Post(ts.URL+"/task", "application/json",
		bytes.NewReader([]byte("not json")))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}
}

func TestSubmitTaskEndpoint_MissingMessage(t *testing.T) {
	ts, _ := newTestControlServer(t)

	payload := map[string]interface{}{
		"type":  "support_query",
		"input": map[string]interface{}{},
	}
	status, body := postJSON(t, ts.URL+"/task", payload)
	if status != 400 {
		t.Fatalf("expected 400, got %d", status)
	}
	if body["error"] == nil {
		t.Fatalf("expected error field, got %v", body)
	}
}

func TestPauseEndpoint(t *testing.T) {
	ts, rt := newTestControlServer(t)

	rt.mu.Lock()
	rt.status = StatusIdle
	rt.mu.Unlock()

	status, body := postJSON(t, ts.URL+"/pause", nil)
	if status != 200 {
		t.Fatalf("expected 200, got %d", status)
	}
	if body["status"] != "pausing" {
		t.Fatalf("expected status=pausing, got %v", body["status"])
	}

	// Verify pause was actually requested
	if !rt.IsPauseRequested() {
		t.Fatalf("expected pause to be requested")
	}
}

func TestResumeEndpoint_WhenPaused(t *testing.T) {
	ts, rt := newTestControlServer(t)

	// Set runtime to paused
	rt.mu.Lock()
	rt.status = StatusPaused
	rt.pauseRequested = true
	rt.mu.Unlock()

	status, body := postJSON(t, ts.URL+"/resume", nil)
	if status != 200 {
		t.Fatalf("expected 200, got %d", status)
	}
	if body["status"] != "resumed" {
		t.Fatalf("expected status=resumed, got %v", body["status"])
	}
}

func TestResumeEndpoint_WhenNotPaused(t *testing.T) {
	ts, rt := newTestControlServer(t)

	rt.mu.Lock()
	rt.status = StatusIdle
	rt.mu.Unlock()

	status, body := postJSON(t, ts.URL+"/resume", nil)
	if status != 409 {
		t.Fatalf("expected 409, got %d", status)
	}
	if body["error"] != "not paused" {
		t.Fatalf("expected error='not paused', got %v", body["error"])
	}
}

func TestExportStateMarkdown(t *testing.T) {
	ts, _ := newTestControlServer(t)

	resp, err := http.Get(ts.URL + "/state")
	if err != nil {
		t.Fatalf("GET /state: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/markdown") {
		t.Fatalf("expected Content-Type text/markdown, got %s", ct)
	}

	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "# Agent State") {
		t.Fatalf("expected markdown with '# Agent State', got: %s", string(body))
	}
}

func TestExportStateJSON(t *testing.T) {
	ts, _ := newTestControlServer(t)

	resp, err := http.Get(ts.URL + "/state?format=json")
	if err != nil {
		t.Fatalf("GET /state?format=json: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Fatalf("expected Content-Type application/json, got %s", ct)
	}

	body, _ := io.ReadAll(resp.Body)
	var result map[string]interface{}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("expected valid JSON, got: %s", string(body))
	}

	// Check that expected keys are present
	for _, key := range []string{"config", "conversation_stats", "recent_messages", "pending_tasks", "top_discoveries", "memories"} {
		if _, ok := result[key]; !ok {
			t.Errorf("missing key %q in JSON export", key)
		}
	}
}

func TestDBInfoEndpoint(t *testing.T) {
	ts, _ := newTestControlServer(t)

	status, body := getJSON(t, ts.URL+"/state/db-info")
	if status != 200 {
		t.Fatalf("expected 200, got %d", status)
	}
	// Must have size_bytes
	if _, ok := body["size_bytes"]; !ok {
		t.Fatalf("expected size_bytes in response, got %v", body)
	}
	// Must have conversation_stats
	if _, ok := body["conversation_stats"]; !ok {
		t.Fatalf("expected conversation_stats in response, got %v", body)
	}
	// Must have should_compact
	if _, ok := body["should_compact"]; !ok {
		t.Fatalf("expected should_compact in response, got %v", body)
	}
}

func TestDiscoveriesEndpoint(t *testing.T) {
	ts, rt := newTestControlServer(t)

	// Add some discoveries
	ctx := context.Background()
	_ = ctx
	taskID := int64(1)
	res := "Reset via settings page"
	_, err := rt.state.AddDiscovery("password reset issue", "password", &taskID, &res)
	if err != nil {
		t.Fatalf("AddDiscovery: %v", err)
	}
	res2 := "Check billing portal"
	_, err = rt.state.AddDiscovery("billing inquiry", "billing", &taskID, &res2)
	if err != nil {
		t.Fatalf("AddDiscovery: %v", err)
	}

	// GET all discoveries
	status, body := getJSON(t, ts.URL+"/discoveries")
	if status != 200 {
		t.Fatalf("expected 200, got %d", status)
	}
	disc, ok := body["discoveries"].([]interface{})
	if !ok {
		t.Fatalf("expected discoveries array, got %T: %v", body["discoveries"], body["discoveries"])
	}
	if len(disc) != 2 {
		t.Fatalf("expected 2 discoveries, got %d", len(disc))
	}

	// GET with topic filter
	status2, body2 := getJSON(t, ts.URL+"/discoveries?topic=password")
	if status2 != 200 {
		t.Fatalf("expected 200, got %d", status2)
	}
	disc2, ok := body2["discoveries"].([]interface{})
	if !ok {
		t.Fatalf("expected discoveries array, got %T", body2["discoveries"])
	}
	if len(disc2) != 1 {
		t.Fatalf("expected 1 discovery for topic=password, got %d", len(disc2))
	}
}

func TestDiscoveriesEndpoint_WithLimit(t *testing.T) {
	ts, rt := newTestControlServer(t)

	taskID := int64(1)
	for i := 0; i < 5; i++ {
		res := "resolution"
		content := strings.Repeat("x", i+1) // unique content
		_, _ = rt.state.AddDiscovery(content, "general", &taskID, &res)
	}

	status, body := getJSON(t, ts.URL+"/discoveries?limit=3")
	if status != 200 {
		t.Fatalf("expected 200, got %d", status)
	}
	disc := body["discoveries"].([]interface{})
	if len(disc) != 3 {
		t.Fatalf("expected 3 discoveries with limit=3, got %d", len(disc))
	}
}
