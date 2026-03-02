package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// ── Mock client tests ──────────────────────────────────────

func TestMockLLMClient_Chat(t *testing.T) {
	client := &MockLLMClient{}
	msgs := []map[string]any{
		{"role": "user", "content": "Hello, tell me about Go programming"},
	}

	resp, err := client.Chat(context.Background(), msgs, "claude-sonnet-4-20250514")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Content should match pattern
	if !strings.HasPrefix(resp.Content, "[Mock response to: ") {
		t.Errorf("content should start with '[Mock response to: ', got %q", resp.Content)
	}
	if !strings.HasSuffix(resp.Content, "...]") {
		t.Errorf("content should end with '...]', got %q", resp.Content)
	}
	if !strings.Contains(resp.Content, "Hello, tell me about Go programming") {
		t.Errorf("content should contain user message, got %q", resp.Content)
	}

	// No tool calls
	if len(resp.ToolCalls) != 0 {
		t.Errorf("expected 0 tool calls, got %d", len(resp.ToolCalls))
	}

	// Usage: 50+50=100
	if resp.Usage.InputTokens != 50 {
		t.Errorf("expected 50 input tokens, got %d", resp.Usage.InputTokens)
	}
	if resp.Usage.OutputTokens != 50 {
		t.Errorf("expected 50 output tokens, got %d", resp.Usage.OutputTokens)
	}
	if resp.Usage.TotalTokens != 100 {
		t.Errorf("expected 100 total tokens, got %d", resp.Usage.TotalTokens)
	}

	// Cost
	if resp.CostCents != 0.01 {
		t.Errorf("expected cost 0.01, got %f", resp.CostCents)
	}
}

func TestMockLLMClient_EmptyMessages(t *testing.T) {
	client := &MockLLMClient{}
	resp, err := client.Chat(context.Background(), nil, "claude-sonnet-4-20250514")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// With no messages, falls back to "hello"
	if !strings.Contains(resp.Content, "hello") {
		t.Errorf("expected fallback to 'hello', got %q", resp.Content)
	}
}

// ── Anthropic client constructor tests ─────────────────────

func TestAnthropicLLMClient_APIKeyFromEnv(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "env-key-123")

	client, err := NewAnthropicLLMClient("", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if client.apiKey != "env-key-123" {
		t.Errorf("expected api key 'env-key-123', got %q", client.apiKey)
	}
}

func TestAnthropicLLMClient_APIKeyFromParam(t *testing.T) {
	// Param should take priority over env
	t.Setenv("ANTHROPIC_API_KEY", "env-key-123")

	client, err := NewAnthropicLLMClient("param-key-456", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if client.apiKey != "param-key-456" {
		t.Errorf("expected api key 'param-key-456', got %q", client.apiKey)
	}
}

func TestAnthropicLLMClient_APIKeyFromFile(t *testing.T) {
	// Clear env so file path is used
	t.Setenv("ANTHROPIC_API_KEY", "")

	tmpFile, err := os.CreateTemp("", "anthropic_key")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())

	if _, err := tmpFile.WriteString("  file-key-789  \n"); err != nil {
		t.Fatal(err)
	}
	tmpFile.Close()

	client, err := NewAnthropicLLMClient("", tmpFile.Name())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if client.apiKey != "file-key-789" {
		t.Errorf("expected api key 'file-key-789', got %q", client.apiKey)
	}
}

func TestAnthropicLLMClient_NoKeyError(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")

	_, err := NewAnthropicLLMClient("", "/nonexistent/path")
	if err == nil {
		t.Fatal("expected error when no API key is available")
	}
}

// ── Anthropic Chat tests (with httptest mock) ──────────────

func TestAnthropicLLMClient_Chat(t *testing.T) {
	var capturedReq map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify headers
		if r.Header.Get("x-api-key") != "test-key" {
			t.Errorf("expected x-api-key 'test-key', got %q", r.Header.Get("x-api-key"))
		}
		if r.Header.Get("anthropic-version") != "2023-06-01" {
			t.Errorf("expected anthropic-version '2023-06-01', got %q", r.Header.Get("anthropic-version"))
		}
		if r.Header.Get("content-type") != "application/json" {
			t.Errorf("expected content-type 'application/json', got %q", r.Header.Get("content-type"))
		}

		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &capturedReq)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": "Hello from Claude!"},
			},
			"usage": map[string]any{
				"input_tokens":  100,
				"output_tokens": 50,
			},
		})
	}))
	defer server.Close()

	client := &AnthropicLLMClient{
		apiKey:  "test-key",
		baseURL: server.URL,
		httpCl:  http.DefaultClient,
	}

	msgs := []map[string]any{
		{"role": "user", "content": "What is Go?"},
	}

	resp, err := client.Chat(context.Background(), msgs, "claude-sonnet-4-20250514")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.Content != "Hello from Claude!" {
		t.Errorf("expected 'Hello from Claude!', got %q", resp.Content)
	}
	if resp.Usage.InputTokens != 100 {
		t.Errorf("expected 100 input tokens, got %d", resp.Usage.InputTokens)
	}
	if resp.Usage.OutputTokens != 50 {
		t.Errorf("expected 50 output tokens, got %d", resp.Usage.OutputTokens)
	}
	if resp.Usage.TotalTokens != 150 {
		t.Errorf("expected 150 total tokens, got %d", resp.Usage.TotalTokens)
	}

	// Verify the request body
	if capturedReq["model"] != "claude-sonnet-4-20250514" {
		t.Errorf("expected model 'claude-sonnet-4-20250514', got %v", capturedReq["model"])
	}
	if capturedReq["max_tokens"] != float64(4096) {
		t.Errorf("expected max_tokens 4096, got %v", capturedReq["max_tokens"])
	}
}

func TestAnthropicLLMClient_ChatWithToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": "Let me search for that."},
				{
					"type":  "tool_use",
					"id":    "toolu_01ABC",
					"name":  "web_search",
					"input": map[string]any{"query": "Go programming"},
				},
				{
					"type":  "tool_use",
					"id":    "toolu_02DEF",
					"name":  "read_file",
					"input": map[string]any{"path": "/tmp/test.go"},
				},
			},
			"usage": map[string]any{
				"input_tokens":  200,
				"output_tokens": 100,
			},
		})
	}))
	defer server.Close()

	client := &AnthropicLLMClient{
		apiKey:  "test-key",
		baseURL: server.URL,
		httpCl:  http.DefaultClient,
	}

	msgs := []map[string]any{
		{"role": "user", "content": "Search for Go info"},
	}

	resp, err := client.Chat(context.Background(), msgs, "claude-sonnet-4-20250514")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.Content != "Let me search for that." {
		t.Errorf("expected text content, got %q", resp.Content)
	}

	if len(resp.ToolCalls) != 2 {
		t.Fatalf("expected 2 tool calls, got %d", len(resp.ToolCalls))
	}

	tc := resp.ToolCalls[0]
	if tc.ID != "toolu_01ABC" {
		t.Errorf("expected tool call ID 'toolu_01ABC', got %q", tc.ID)
	}
	if tc.Name != "web_search" {
		t.Errorf("expected tool call name 'web_search', got %q", tc.Name)
	}
	if tc.Input["query"] != "Go programming" {
		t.Errorf("expected input query 'Go programming', got %v", tc.Input["query"])
	}

	tc2 := resp.ToolCalls[1]
	if tc2.ID != "toolu_02DEF" {
		t.Errorf("expected tool call ID 'toolu_02DEF', got %q", tc2.ID)
	}
	if tc2.Name != "read_file" {
		t.Errorf("expected tool call name 'read_file', got %q", tc2.Name)
	}
}

func TestAnthropicLLMClient_SystemMessageExtraction(t *testing.T) {
	var capturedReq map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &capturedReq)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": "OK"},
			},
			"usage": map[string]any{
				"input_tokens":  10,
				"output_tokens": 5,
			},
		})
	}))
	defer server.Close()

	client := &AnthropicLLMClient{
		apiKey:  "test-key",
		baseURL: server.URL,
		httpCl:  http.DefaultClient,
	}

	msgs := []map[string]any{
		{"role": "system", "content": "You are a helpful assistant."},
		{"role": "user", "content": "Hi"},
	}

	_, err := client.Chat(context.Background(), msgs, "claude-sonnet-4-20250514")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// System message should be top-level, not in messages array
	if capturedReq["system"] != "You are a helpful assistant." {
		t.Errorf("expected system param, got %v", capturedReq["system"])
	}

	// Messages array should only contain the user message
	apiMsgs, ok := capturedReq["messages"].([]any)
	if !ok {
		t.Fatalf("messages field is not an array")
	}
	if len(apiMsgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(apiMsgs))
	}

	userMsg := apiMsgs[0].(map[string]any)
	if userMsg["role"] != "user" {
		t.Errorf("expected role 'user', got %v", userMsg["role"])
	}
}

// ── Cost calculation tests ─────────────────────────────────

func TestCostCalculation(t *testing.T) {
	tests := []struct {
		name        string
		model       string
		inputToks   int
		outputToks  int
		wantCents   float64
	}{
		{
			name:       "sonnet basic",
			model:      "claude-sonnet-4-20250514",
			inputToks:  1000000,
			outputToks: 1000000,
			wantCents:  300 + 1500, // 1800 cents
		},
		{
			name:       "sonnet small",
			model:      "claude-sonnet-4-20250514",
			inputToks:  100,
			outputToks: 50,
			// (100/1e6)*300 + (50/1e6)*1500 = 0.03 + 0.075 = 0.105
			wantCents: 0.105,
		},
		{
			name:       "opus",
			model:      "claude-opus-4-20250514",
			inputToks:  1000,
			outputToks: 500,
			// (1000/1e6)*1500 + (500/1e6)*7500 = 0.0015 + 0.00375 = 0.00525 * 100... wait
			// pricing is already in cents per M tokens
			// (1000/1e6)*1500 + (500/1e6)*7500 = 1.5 + 3.75 = 5.25... that doesn't seem right
			// Actually: 1000/1_000_000 * 1500 = 0.0015 cents... No.
			// 1000 / 1_000_000 = 0.001, * 1500 = 1.5 cents
			// 500 / 1_000_000 = 0.0005, * 7500 = 3.75 cents
			wantCents: 5.25,
		},
		{
			name:       "unknown model uses default pricing",
			model:      "claude-unknown-99",
			inputToks:  1000,
			outputToks: 500,
			// default = sonnet pricing: (1000/1e6)*300 + (500/1e6)*1500 = 0.3 + 0.75 = 1.05
			wantCents: 1.05,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := calculateCost(tt.model, tt.inputToks, tt.outputToks)
			// Compare with small epsilon for floating point
			diff := got - tt.wantCents
			if diff < 0 {
				diff = -diff
			}
			if diff > 0.0001 {
				t.Errorf("calculateCost(%q, %d, %d) = %f, want %f",
					tt.model, tt.inputToks, tt.outputToks, got, tt.wantCents)
			}
		})
	}
}
