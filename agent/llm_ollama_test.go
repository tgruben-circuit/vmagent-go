package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ── Constructor tests ───────────────────────────────────────

func TestNewOllamaLLMClient_Defaults(t *testing.T) {
	client := NewOllamaLLMClient("", nil)

	if client.baseURL != defaultOllamaURL {
		t.Errorf("expected default baseURL %q, got %q", defaultOllamaURL, client.baseURL)
	}
	if client.httpCl == nil {
		t.Fatal("expected non-nil http client")
	}
	if client.httpCl.Timeout.Seconds() != 120 {
		t.Errorf("expected 120s timeout, got %v", client.httpCl.Timeout)
	}
	if client.Tools != nil {
		t.Errorf("expected nil tools, got %v", client.Tools)
	}
}

func TestNewOllamaLLMClient_CustomURL(t *testing.T) {
	client := NewOllamaLLMClient("http://localhost:11434", nil)

	if client.baseURL != "http://localhost:11434" {
		t.Errorf("expected custom baseURL, got %q", client.baseURL)
	}
}

func TestNewOllamaLLMClient_WithTools(t *testing.T) {
	tools := []OllamaTool{
		{
			Type: "function",
			Function: OllamaToolFunction{
				Name:        "get_weather",
				Description: "Get current weather",
				Parameters:  map[string]any{"type": "object"},
			},
		},
	}
	client := NewOllamaLLMClient("", tools)

	if len(client.Tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(client.Tools))
	}
	if client.Tools[0].Function.Name != "get_weather" {
		t.Errorf("expected tool name 'get_weather', got %q", client.Tools[0].Function.Name)
	}
}

// ── Chat: text response ─────────────────────────────────────

func TestOllamaLLMClient_ChatTextResponse(t *testing.T) {
	var capturedReq map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			t.Errorf("expected path /api/chat, got %q", r.URL.Path)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("expected Content-Type application/json, got %q", r.Header.Get("Content-Type"))
		}

		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &capturedReq)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]any{
				"role":    "assistant",
				"content": "Hello from Ollama!",
			},
			"prompt_eval_count": 50,
			"eval_count":        150,
		})
	}))
	defer server.Close()

	client := NewOllamaLLMClient(server.URL, nil)

	msgs := []map[string]any{
		{"role": "user", "content": "What is Go?"},
	}

	resp, err := client.Chat(context.Background(), msgs, "qwen3.5:35b")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.Content != "Hello from Ollama!" {
		t.Errorf("expected 'Hello from Ollama!', got %q", resp.Content)
	}
	if len(resp.ToolCalls) != 0 {
		t.Errorf("expected 0 tool calls, got %d", len(resp.ToolCalls))
	}
	if resp.Usage.InputTokens != 50 {
		t.Errorf("expected 50 input tokens, got %d", resp.Usage.InputTokens)
	}
	if resp.Usage.OutputTokens != 150 {
		t.Errorf("expected 150 output tokens, got %d", resp.Usage.OutputTokens)
	}
	if resp.Usage.TotalTokens != 200 {
		t.Errorf("expected 200 total tokens, got %d", resp.Usage.TotalTokens)
	}
	if resp.CostCents != 0 {
		t.Errorf("expected 0 cost, got %f", resp.CostCents)
	}

	// Verify request body.
	if capturedReq["model"] != "qwen3.5:35b" {
		t.Errorf("expected model 'qwen3.5:35b', got %v", capturedReq["model"])
	}
	if capturedReq["stream"] != false {
		t.Errorf("expected stream false, got %v", capturedReq["stream"])
	}
}

// ── Chat: tool call response ────────────────────────────────

func TestOllamaLLMClient_ChatToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []map[string]any{
					{
						"function": map[string]any{
							"name": "classify_ticket",
							"arguments": map[string]any{
								"ticket_id": "TKT-001",
								"priority":  "high",
							},
						},
					},
					{
						"function": map[string]any{
							"name": "send_notification",
							"arguments": map[string]any{
								"channel": "#alerts",
							},
						},
					},
				},
			},
			"prompt_eval_count": 80,
			"eval_count":        200,
		})
	}))
	defer server.Close()

	client := NewOllamaLLMClient(server.URL, nil)

	msgs := []map[string]any{
		{"role": "user", "content": "Classify this ticket"},
	}

	resp, err := client.Chat(context.Background(), msgs, "qwen3.5:35b")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(resp.ToolCalls) != 2 {
		t.Fatalf("expected 2 tool calls, got %d", len(resp.ToolCalls))
	}

	tc0 := resp.ToolCalls[0]
	if tc0.ID != "call_0" {
		t.Errorf("expected ID 'call_0', got %q", tc0.ID)
	}
	if tc0.Name != "classify_ticket" {
		t.Errorf("expected name 'classify_ticket', got %q", tc0.Name)
	}
	if tc0.Input["ticket_id"] != "TKT-001" {
		t.Errorf("expected ticket_id 'TKT-001', got %v", tc0.Input["ticket_id"])
	}
	if tc0.Input["priority"] != "high" {
		t.Errorf("expected priority 'high', got %v", tc0.Input["priority"])
	}

	tc1 := resp.ToolCalls[1]
	if tc1.ID != "call_1" {
		t.Errorf("expected ID 'call_1', got %q", tc1.ID)
	}
	if tc1.Name != "send_notification" {
		t.Errorf("expected name 'send_notification', got %q", tc1.Name)
	}
	if tc1.Input["channel"] != "#alerts" {
		t.Errorf("expected channel '#alerts', got %v", tc1.Input["channel"])
	}

	if resp.Content != "" {
		t.Errorf("expected empty content, got %q", resp.Content)
	}
	if resp.Usage.InputTokens != 80 {
		t.Errorf("expected 80 input tokens, got %d", resp.Usage.InputTokens)
	}
	if resp.Usage.OutputTokens != 200 {
		t.Errorf("expected 200 output tokens, got %d", resp.Usage.OutputTokens)
	}
}

// ── Chat: system messages passed through ─────────────────────

func TestOllamaLLMClient_SystemMessagePassedThrough(t *testing.T) {
	var capturedReq map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &capturedReq)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]any{
				"role":    "assistant",
				"content": "OK",
			},
			"prompt_eval_count": 10,
			"eval_count":        5,
		})
	}))
	defer server.Close()

	client := NewOllamaLLMClient(server.URL, nil)

	msgs := []map[string]any{
		{"role": "system", "content": "You are a helpful assistant."},
		{"role": "user", "content": "Hi"},
	}

	_, err := client.Chat(context.Background(), msgs, "qwen3.5:35b")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// System message should be in the messages array (Ollama handles it natively).
	apiMsgs, ok := capturedReq["messages"].([]any)
	if !ok {
		t.Fatalf("messages field is not an array")
	}
	if len(apiMsgs) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(apiMsgs))
	}

	sysMsg := apiMsgs[0].(map[string]any)
	if sysMsg["role"] != "system" {
		t.Errorf("expected first message role 'system', got %v", sysMsg["role"])
	}
	if sysMsg["content"] != "You are a helpful assistant." {
		t.Errorf("expected system content, got %v", sysMsg["content"])
	}

	userMsg := apiMsgs[1].(map[string]any)
	if userMsg["role"] != "user" {
		t.Errorf("expected second message role 'user', got %v", userMsg["role"])
	}
}

// ── Chat: tools sent in request ─────────────────────────────

func TestOllamaLLMClient_ToolsSentInRequest(t *testing.T) {
	var capturedReq map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &capturedReq)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]any{
				"role":    "assistant",
				"content": "OK",
			},
			"prompt_eval_count": 10,
			"eval_count":        5,
		})
	}))
	defer server.Close()

	tools := []OllamaTool{
		{
			Type: "function",
			Function: OllamaToolFunction{
				Name:        "get_weather",
				Description: "Get current weather",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"city": map[string]any{"type": "string"},
					},
				},
			},
		},
	}
	client := NewOllamaLLMClient(server.URL, tools)

	msgs := []map[string]any{
		{"role": "user", "content": "What's the weather?"},
	}

	_, err := client.Chat(context.Background(), msgs, "qwen3.5:35b")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	rawTools, ok := capturedReq["tools"].([]any)
	if !ok {
		t.Fatalf("tools field is not an array")
	}
	if len(rawTools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(rawTools))
	}

	toolMap := rawTools[0].(map[string]any)
	if toolMap["type"] != "function" {
		t.Errorf("expected tool type 'function', got %v", toolMap["type"])
	}
	fn := toolMap["function"].(map[string]any)
	if fn["name"] != "get_weather" {
		t.Errorf("expected tool name 'get_weather', got %v", fn["name"])
	}
}

// ── Chat: HTTP error handling ──────────────────────────────

func TestOllamaLLMClient_HTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error": "model not found"}`))
	}))
	defer server.Close()

	client := NewOllamaLLMClient(server.URL, nil)

	msgs := []map[string]any{
		{"role": "user", "content": "Hello"},
	}

	_, err := client.Chat(context.Background(), msgs, "nonexistent-model")
	if err == nil {
		t.Fatal("expected error for HTTP 500")
	}
	if got := err.Error(); !contains(got, "ollama API 500") {
		t.Errorf("expected error to mention 'ollama API 500', got %q", got)
	}
}

func TestOllamaLLMClient_ConnectionRefused(t *testing.T) {
	// Point at a port that's (almost certainly) not listening.
	client := NewOllamaLLMClient("http://127.0.0.1:1", nil)

	msgs := []map[string]any{
		{"role": "user", "content": "Hello"},
	}

	_, err := client.Chat(context.Background(), msgs, "qwen3.5:35b")
	if err == nil {
		t.Fatal("expected error for connection refused")
	}
	if got := err.Error(); !contains(got, "http request") {
		t.Errorf("expected error to mention 'http request', got %q", got)
	}
}

// contains is a tiny helper so we don't import strings just for this.
func contains(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
