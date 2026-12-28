package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// The agent speaks the Claude Messages API format. It uses plain HTTP and not the
// SDK, because the SDK retries by itself and that would hide the bug below.
const (
	llmModel      = "claude-opus-5-6"
	llmAPIVersion = "2026-10-21"
	// The pretend AI service accepts any key. This is never a real one.
	llmKey = "fake-key-for-local-use"

	maxTurns = 25
)

type message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type block struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type llmReply struct {
	StopReason string            `json:"stop_reason"`
	Content    []json.RawMessage `json:"content"`
}

type toolResult struct {
	Type      string `json:"type"`
	ToolUseID string `json:"tool_use_id"`
	Content   string `json:"content"`
}

var stockTool = map[string]any{
	"name":        "check_stock",
	"description": "Look up how many of a product are in stock.",
	"input_schema": map[string]any{
		"type":       "object",
		"properties": map[string]any{"sku": map[string]string{"type": "string"}},
		"required":   []string{"sku"},
	},
}

// agent answers a customer's question, letting the model look up stock.
func (s *Shop) agent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Question string `json:"question"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Question == "" {
		replyError(w, http.StatusBadRequest, errors.New("question is required"))
		return
	}
	answer, err := s.runAgent(r.Context(), in.Question)
	if err != nil {
		replyError(w, http.StatusBadGateway, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"answer": answer})
}

func (s *Shop) runAgent(ctx context.Context, question string) (string, error) {
	messages := []message{{Role: "user", Content: question}}
	for range maxTurns {
		out, err := s.askModel(ctx, messages)
		if err != nil {
			return "", err
		}
		text, calls, err := readBlocks(out.Content)
		if err != nil {
			return "", err
		}
		switch out.StopReason {
		case "end_turn":
			return text, nil
		case "tool_use":
		default:
			return "", fmt.Errorf("the model stopped early: %s", out.StopReason)
		}

		results, err := s.runTools(ctx, calls)
		if err != nil {
			// BUG 3, runaway loop: the failed call is thrown away and the model is asked
			// the same thing again. It never learns the tool failed, so it asks for the
			// same tool, up to 25 times. The fix is to send the error back as a tool
			// result and stop after a few failures.
			continue
		}
		messages = append(messages,
			message{Role: "assistant", Content: out.Content},
			message{Role: "user", Content: results})
	}
	return "", fmt.Errorf("gave up after %d turns", maxTurns)
}

func (s *Shop) askModel(ctx context.Context, messages []message) (llmReply, error) {
	var out llmReply
	err := s.call(ctx, "POST", s.up.LLM+"/v1/messages",
		map[string]string{"X-Api-Key": llmKey, "Anthropic-Version": llmAPIVersion},
		map[string]any{
			"model": llmModel, "max_tokens": 16000,
			"tools": []any{stockTool}, "messages": messages,
		}, &out)
	return out, err
}

func readBlocks(content []json.RawMessage) (text string, calls []block, err error) {
	var words strings.Builder
	for _, raw := range content {
		var b block
		if err := json.Unmarshal(raw, &b); err != nil {
			return "", nil, err
		}
		switch b.Type {
		case "text":
			words.WriteString(b.Text)
		case "tool_use":
			calls = append(calls, b)
		}
	}
	return words.String(), calls, nil
}

func (s *Shop) runTools(ctx context.Context, calls []block) ([]toolResult, error) {
	var results []toolResult
	for _, c := range calls {
		var in struct {
			SKU string `json:"sku"`
		}
		if err := json.Unmarshal(c.Input, &in); err != nil {
			return nil, err
		}
		var stock struct {
			Available int `json:"available"`
		}
		if err := s.call(ctx, "GET", s.up.Inventory+"/v1/stock/"+url.PathEscape(in.SKU), nil, nil, &stock); err != nil {
			return nil, err
		}
		results = append(results, toolResult{"tool_result", c.ID, fmt.Sprintf("%d available", stock.Available)})
	}
	return results, nil
}
