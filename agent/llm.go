package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
)

// ── Types ────────────────────────────────────────────────────

// LLMResponse is the normalised result returned by every LLMClient.
type LLMResponse struct {
	Content   string        `json:"content"`
	ToolCalls []LLMToolCall `json:"tool_calls"`
	Usage     LLMUsage      `json:"usage"`
	CostCents float64       `json:"cost_cents"`
}

// LLMToolCall describes a single tool-use block from the model.
type LLMToolCall struct {
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

// LLMUsage reports token counts for a single request.
type LLMUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

// LLMClient is the interface every LLM backend must satisfy.
type LLMClient interface {
	Chat(ctx context.Context, messages []map[string]any, model string) (*LLMResponse, error)
}

// ── Pricing ──────────────────────────────────────────────────

// pricing maps model name → [inputCentsPerMTok, outputCentsPerMTok].
var pricing = map[string][2]float64{
	"claude-sonnet-4-20250514": {300, 1500},
	"claude-opus-4-20250514":   {1500, 7500},
	"claude-haiku-4-20250514":  {80, 400},
}

var defaultPricing = [2]float64{300, 1500}

// calculateCost returns the cost in cents for the given model and token counts.
func calculateCost(model string, inputTokens, outputTokens int) float64 {
	p, ok := pricing[model]
	if !ok {
		p = defaultPricing
	}
	inputCost := (float64(inputTokens) / 1_000_000) * p[0]
	outputCost := (float64(outputTokens) / 1_000_000) * p[1]
	// Round to 4 decimal places, matching the Python implementation.
	return math.Round((inputCost+outputCost)*10000) / 10000
}

// ── MockLLMClient ────────────────────────────────────────────

// MockLLMClient returns deterministic canned responses. No API key or
// network access required.
type MockLLMClient struct{}

// Chat satisfies [LLMClient].
func (m *MockLLMClient) Chat(_ context.Context, messages []map[string]any, _ string) (*LLMResponse, error) {
	lastUser := "hello" // fallback
	for i := len(messages) - 1; i >= 0; i-- {
		role, _ := messages[i]["role"].(string)
		if role == "user" || role == "tool" {
			if c, ok := messages[i]["content"].(string); ok {
				lastUser = c
			}
			break
		}
	}

	// Truncate to 50 chars like the Python version.
	trunc := lastUser
	if len(trunc) > 50 {
		trunc = trunc[:50]
	}

	return &LLMResponse{
		Content:   fmt.Sprintf("[Mock response to: %s...]", trunc),
		ToolCalls: []LLMToolCall{},
		Usage: LLMUsage{
			InputTokens:  50,
			OutputTokens: 50,
			TotalTokens:  100,
		},
		CostCents: 0.01,
	}, nil
}

// ── AnthropicLLMClient ───────────────────────────────────────

const defaultAnthropicURL = "https://api.anthropic.com"
const defaultSecretsPath = "/tmp/secrets/anthropic_api_key"

// AnthropicLLMClient calls the Anthropic Messages API via net/http.
type AnthropicLLMClient struct {
	apiKey  string
	baseURL string
	httpCl  *http.Client
}

// NewAnthropicLLMClient creates a new client. API key resolution order:
//  1. Explicit apiKey parameter
//  2. ANTHROPIC_API_KEY environment variable
//  3. Contents of secretsPath file (default /tmp/secrets/anthropic_api_key)
func NewAnthropicLLMClient(apiKey, secretsPath string) (*AnthropicLLMClient, error) {
	if secretsPath == "" {
		secretsPath = defaultSecretsPath
	}

	resolved := apiKey
	if resolved == "" {
		resolved = os.Getenv("ANTHROPIC_API_KEY")
	}
	if resolved == "" {
		data, err := os.ReadFile(secretsPath)
		if err == nil {
			resolved = strings.TrimSpace(string(data))
		}
	}
	if resolved == "" {
		return nil, fmt.Errorf(
			"no Anthropic API key found: provide apiKey, set ANTHROPIC_API_KEY, or write the key to %s",
			secretsPath,
		)
	}

	return &AnthropicLLMClient{
		apiKey:  resolved,
		baseURL: defaultAnthropicURL,
		httpCl:  http.DefaultClient,
	}, nil
}

// anthropicRequest is the JSON body sent to the Anthropic API.
type anthropicRequest struct {
	Model     string           `json:"model"`
	MaxTokens int              `json:"max_tokens"`
	Messages  []map[string]any `json:"messages"`
	System    string           `json:"system,omitempty"`
}

// anthropicResponse mirrors the relevant parts of the API response.
type anthropicResponse struct {
	Content []struct {
		Type  string         `json:"type"`
		Text  string         `json:"text,omitempty"`
		ID    string         `json:"id,omitempty"`
		Name  string         `json:"name,omitempty"`
		Input map[string]any `json:"input,omitempty"`
	} `json:"content"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// Chat sends messages to the Anthropic Messages API and returns a normalised
// [LLMResponse].
func (c *AnthropicLLMClient) Chat(ctx context.Context, messages []map[string]any, model string) (*LLMResponse, error) {
	// Separate system message
	var systemText string
	apiMessages := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		role, _ := msg["role"].(string)
		if role == "system" {
			if content, ok := msg["content"].(string); ok {
				systemText = content
			}
		} else {
			apiMessages = append(apiMessages, map[string]any{
				"role":    msg["role"],
				"content": msg["content"],
			})
		}
	}

	reqBody := anthropicRequest{
		Model:     model,
		MaxTokens: 4096,
		Messages:  apiMessages,
		System:    systemText,
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	url := c.baseURL + "/v1/messages"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("x-api-key", c.apiKey)
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	httpReq.Header.Set("content-type", "application/json")

	httpResp, err := c.httpCl.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		respBody, _ := readBody(httpResp)
		return nil, fmt.Errorf("anthropic API %d: %s", httpResp.StatusCode, respBody)
	}

	var apiResp anthropicResponse
	if err := json.NewDecoder(httpResp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	if apiResp.Error != nil {
		return nil, fmt.Errorf("anthropic error: %s", apiResp.Error.Message)
	}

	// Extract text and tool_use blocks
	var contentText strings.Builder
	var toolCalls []LLMToolCall
	for _, block := range apiResp.Content {
		switch block.Type {
		case "text":
			contentText.WriteString(block.Text)
		case "tool_use":
			toolCalls = append(toolCalls, LLMToolCall{
				ID:    block.ID,
				Name:  block.Name,
				Input: block.Input,
			})
		}
	}

	if toolCalls == nil {
		toolCalls = []LLMToolCall{}
	}

	inTok := apiResp.Usage.InputTokens
	outTok := apiResp.Usage.OutputTokens

	return &LLMResponse{
		Content:   contentText.String(),
		ToolCalls: toolCalls,
		Usage: LLMUsage{
			InputTokens:  inTok,
			OutputTokens: outTok,
			TotalTokens:  inTok + outTok,
		},
		CostCents: calculateCost(model, inTok, outTok),
	}, nil
}

// readBody reads the entire body and returns it as a string (for error messages).
func readBody(resp *http.Response) (string, error) {
	var buf bytes.Buffer
	_, err := buf.ReadFrom(resp.Body)
	return buf.String(), err
}
