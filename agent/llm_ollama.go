package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// ── Ollama tool types ───────────────────────────────────────

// OllamaToolFunction describes the function inside an OllamaTool definition.
type OllamaToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// OllamaTool is a tool definition sent with each Ollama chat request.
type OllamaTool struct {
	Type     string             `json:"type"` // always "function"
	Function OllamaToolFunction `json:"function"`
}

// ── OllamaLLMClient ─────────────────────────────────────────

const defaultOllamaURL = "http://192.168.1.205:11434"

// OllamaLLMClient calls a local Ollama instance via the /api/chat endpoint.
type OllamaLLMClient struct {
	baseURL string
	httpCl  *http.Client
	Tools   []OllamaTool
}

// NewOllamaLLMClient creates a new client pointing at the given Ollama server.
// If baseURL is empty the default (http://192.168.1.205:11434) is used.
func NewOllamaLLMClient(baseURL string, tools []OllamaTool) *OllamaLLMClient {
	if baseURL == "" {
		baseURL = defaultOllamaURL
	}
	return &OllamaLLMClient{
		baseURL: baseURL,
		httpCl: &http.Client{
			Timeout: 120 * time.Second,
		},
		Tools: tools,
	}
}

// ── Request / response wire types ───────────────────────────

type ollamaRequest struct {
	Model    string           `json:"model"`
	Messages []map[string]any `json:"messages"`
	Tools    []OllamaTool     `json:"tools,omitempty"`
	Stream   bool             `json:"stream"`
}

type ollamaResponse struct {
	Message struct {
		Role      string `json:"role"`
		Content   string `json:"content"`
		ToolCalls []struct {
			Function struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"message"`
	PromptEvalCount int `json:"prompt_eval_count"`
	EvalCount       int `json:"eval_count"`
}

// ── Chat ────────────────────────────────────────────────────

// Chat sends messages to the Ollama /api/chat endpoint and returns a
// normalised [LLMResponse]. System messages are passed through in the
// messages array (Ollama handles role "system" natively).
func (c *OllamaLLMClient) Chat(ctx context.Context, messages []map[string]any, model string) (*LLMResponse, error) {
	// Copy messages so we don't mutate the caller's slice.
	apiMessages := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		apiMessages = append(apiMessages, msg)
	}

	reqBody := ollamaRequest{
		Model:    model,
		Messages: apiMessages,
		Tools:    c.Tools,
		Stream:   false,
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	url := c.baseURL + "/api/chat"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	httpResp, err := c.httpCl.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		respBody, _ := readBody(httpResp)
		return nil, fmt.Errorf("ollama API %d: %s", httpResp.StatusCode, respBody)
	}

	var apiResp ollamaResponse
	if err := json.NewDecoder(httpResp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	// Convert tool calls.
	toolCalls := make([]LLMToolCall, 0, len(apiResp.Message.ToolCalls))
	for i, tc := range apiResp.Message.ToolCalls {
		toolCalls = append(toolCalls, LLMToolCall{
			ID:    fmt.Sprintf("call_%d", i),
			Name:  tc.Function.Name,
			Input: tc.Function.Arguments,
		})
	}

	inTok := apiResp.PromptEvalCount
	outTok := apiResp.EvalCount

	return &LLMResponse{
		Content:   apiResp.Message.Content,
		ToolCalls: toolCalls,
		Usage: LLMUsage{
			InputTokens:  inTok,
			OutputTokens: outTok,
			TotalTokens:  inTok + outTok,
		},
		CostCents: 0, // Local model — no cost.
	}, nil
}
