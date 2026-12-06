// Package llm streams chat completions from llama-server's OpenAI-compatible API.
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Request struct {
	Messages    []Message `json:"messages"`
	Think       bool      `json:"-"`
	Temperature float64   `json:"-"`
	MaxTokens   int       `json:"-"`
}

type Chunk struct {
	Type string // "token" or "think"
	Text string
}

type Usage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TokensPerSecond  float64 `json:"tokens_per_second"`
}

type Client struct {
	Base string
	HTTP *http.Client
}

func New(base string) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), HTTP: &http.Client{}}
}

// Health is true when llama-server has a model loaded and answers.
func (c *Client) Health(ctx context.Context) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", c.Base+"/health", nil)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return false, "llama-server unreachable"
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == 200 {
		return true, "ok"
	}
	if resp.StatusCode == 503 {
		return false, "loading model"
	}
	return false, strings.TrimSpace(string(b))
}

// Stream sends the chat and calls on for every piece of text as it arrives.
func (c *Client) Stream(ctx context.Context, r Request, on func(Chunk)) (Usage, error) {
	body := map[string]any{
		"messages":     r.Messages,
		"stream":       true,
		"cache_prompt": true,
		// Qwen3 thinking on/off, honoured by llama-server's jinja templates.
		"chat_template_kwargs": map[string]any{"enable_thinking": r.Think},
		"stream_options":       map[string]any{"include_usage": true},
	}
	if r.Temperature > 0 {
		body["temperature"] = r.Temperature
	}
	if r.MaxTokens > 0 {
		body["max_tokens"] = r.MaxTokens
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", c.Base+"/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		return Usage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Usage{}, fmt.Errorf("model unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		e, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return Usage{}, fmt.Errorf("model error %d: %s", resp.StatusCode, strings.TrimSpace(string(e)))
	}
	var usage Usage
	start := time.Now()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	inThink := false
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *Usage `json:"usage"`
			// llama-server reports failures mid-stream this way (context full, model crashed)
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Timings *struct {
				PredictedPerSecond float64 `json:"predicted_per_second"`
			} `json:"timings"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if ev.Error != nil {
			return usage, fmt.Errorf("model error: %s", ev.Error.Message)
		}
		if ev.Usage != nil {
			usage.PromptTokens, usage.CompletionTokens = ev.Usage.PromptTokens, ev.Usage.CompletionTokens
		}
		if ev.Timings != nil && ev.Timings.PredictedPerSecond > 0 {
			usage.TokensPerSecond = ev.Timings.PredictedPerSecond
		}
		for _, ch := range ev.Choices {
			if ch.Delta.ReasoningContent != "" {
				on(Chunk{"think", ch.Delta.ReasoningContent})
			}
			if t := ch.Delta.Content; t != "" {
				// Some templates leave <think> tags in the content stream: route them.
				for t != "" {
					if inThink {
						if i := strings.Index(t, "</think>"); i >= 0 {
							if i > 0 {
								on(Chunk{"think", t[:i]})
							}
							t, inThink = t[i+8:], false
							continue
						}
						on(Chunk{"think", t})
						t = ""
					} else {
						if i := strings.Index(t, "<think>"); i >= 0 {
							if i > 0 {
								on(Chunk{"token", t[:i]})
							}
							t, inThink = t[i+7:], true
							continue
						}
						on(Chunk{"token", t})
						t = ""
					}
				}
			}
		}
		if ctx.Err() != nil {
			return usage, ctx.Err()
		}
	}
	if usage.TokensPerSecond == 0 && usage.CompletionTokens > 0 {
		usage.TokensPerSecond = float64(usage.CompletionTokens) / time.Since(start).Seconds()
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return usage, err
	}
	return usage, ctx.Err()
}
