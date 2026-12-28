// Package llm understands AI provider traffic well enough to imitate provider errors
// and to see which tools a model asked for. It knows the Anthropic Messages format
// and the OpenAI Chat Completions and Responses formats, streamed or not.
package llm

import (
	"bytes"
	"encoding/json"
	"net"
	"slices"
	"strings"
)

// Provider is a family of wire formats.
type Provider string

// The supported formats.
const (
	Anthropic Provider = "anthropic"
	OpenAI    Provider = "openai"
)

// Detect reports whether a call goes to an AI provider: the host is one of hosts, or
// the path is one that only these APIs use, as with a gateway or a local model.
func Detect(host, path string, hosts []string) (Provider, bool) {
	switch {
	case strings.HasSuffix(path, "/v1/messages"):
		return Anthropic, true
	case strings.HasSuffix(path, "/chat/completions"), strings.HasSuffix(path, "/v1/responses"):
		return OpenAI, true
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if !slices.Contains(hosts, host) {
		return "", false
	}
	if strings.Contains(host, "anthropic") {
		return Anthropic, true
	}
	return OpenAI, true
}

// RateLimited returns the body of a 429 in the provider's own format, so the app's
// SDK treats it as the real thing.
func RateLimited(p Provider) []byte {
	if p == Anthropic {
		return []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"Rate limited by PreScale to test your app."}}`)
	}
	return []byte(`{"error":{"message":"Rate limited by PreScale to test your app.","type":"requests","param":null,"code":"rate_limit_exceeded"}}`)
}

// ServerError returns the body of a 500 in the provider's own format.
func ServerError(p Provider) []byte {
	if p == Anthropic {
		return []byte(`{"type":"error","error":{"type":"api_error","message":"Failed by PreScale to test your app."}}`)
	}
	return []byte(`{"error":{"message":"Failed by PreScale to test your app.","type":"server_error","param":null,"code":null}}`)
}

// ToolCall is one tool a model asked for. Two calls with the same Name and Input are
// the same request made again.
type ToolCall struct {
	Name  string
	Input string // compact JSON
}

// ToolCalls returns the tools asked for in a response body. A body it can't read has
// none.
func ToolCalls(p Provider, body []byte) []ToolCall {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '{' {
		if p == Anthropic {
			return anthropicCalls(trimmed)
		}
		return openAICalls(trimmed)
	}
	if p == Anthropic {
		return anthropicStream(body)
	}
	return openAIStream(body)
}

type anthropicBlock struct {
	Type  string          `json:"type"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

func anthropicCalls(body []byte) []ToolCall {
	var msg struct {
		Content []anthropicBlock `json:"content"`
	}
	if json.Unmarshal(body, &msg) != nil {
		return nil
	}
	var calls []ToolCall
	for _, b := range msg.Content {
		if b.Type == "tool_use" {
			calls = append(calls, ToolCall{b.Name, compact(b.Input)})
		}
	}
	return calls
}

func anthropicStream(body []byte) []ToolCall {
	var parts partials
	eachEvent(body, func(data []byte) {
		var ev struct {
			Type         string         `json:"type"`
			Index        int            `json:"index"`
			ContentBlock anthropicBlock `json:"content_block"`
			Delta        struct {
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		if json.Unmarshal(data, &ev) != nil {
			return
		}
		switch {
		case ev.Type == "content_block_start" && ev.ContentBlock.Type == "tool_use":
			parts.add(ev.Index, ev.ContentBlock.Name, "")
		case ev.Type == "content_block_delta" && ev.Delta.PartialJSON != "":
			parts.add(ev.Index, "", ev.Delta.PartialJSON)
		}
	})
	return parts.calls()
}

type openAIFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAIItem struct { // an output item in the Responses format
	Type string `json:"type"`
	openAIFunction
}

func openAICalls(body []byte) []ToolCall {
	var msg struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function openAIFunction `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Output []openAIItem `json:"output"`
	}
	if json.Unmarshal(body, &msg) != nil {
		return nil
	}
	var calls []ToolCall
	for _, ch := range msg.Choices {
		for _, tc := range ch.Message.ToolCalls {
			calls = append(calls, ToolCall{tc.Function.Name, compact([]byte(tc.Function.Arguments))})
		}
	}
	for _, item := range msg.Output {
		if item.Type == "function_call" {
			calls = append(calls, ToolCall{item.Name, compact([]byte(item.Arguments))})
		}
	}
	return calls
}

func openAIStream(body []byte) []ToolCall {
	var parts partials
	var done []ToolCall
	eachEvent(body, func(data []byte) {
		var ev struct {
			Choices []struct {
				Index int `json:"index"`
				Delta struct {
					ToolCalls []struct {
						Index    int            `json:"index"`
						Function openAIFunction `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Type string     `json:"type"`
			Item openAIItem `json:"item"`
		}
		if json.Unmarshal(data, &ev) != nil {
			return
		}
		if ev.Type == "response.output_item.done" && ev.Item.Type == "function_call" {
			done = append(done, ToolCall{ev.Item.Name, compact([]byte(ev.Item.Arguments))})
		}
		for _, ch := range ev.Choices {
			for _, tc := range ch.Delta.ToolCalls {
				parts.add(ch.Index<<16|tc.Index, tc.Function.Name, tc.Function.Arguments)
			}
		}
	})
	return append(parts.calls(), done...)
}

// partials joins tool calls that arrive in pieces.
type partials struct {
	order []int
	name  map[int]string
	input map[int]string
}

func (p *partials) add(index int, name, input string) {
	if p.name == nil {
		p.name, p.input = map[int]string{}, map[int]string{}
	}
	if _, ok := p.name[index]; !ok {
		if name == "" {
			return // text, not a tool call
		}
		p.order = append(p.order, index)
	}
	p.name[index] += name
	p.input[index] += input
}

func (p *partials) calls() []ToolCall {
	var calls []ToolCall
	for _, i := range p.order {
		calls = append(calls, ToolCall{p.name[i], compact([]byte(p.input[i]))})
	}
	return calls
}

// eachEvent calls f with the data of each server-sent event.
func eachEvent(body []byte, f func(data []byte)) {
	for line := range bytes.Lines(body) {
		if data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
			f(bytes.TrimSpace(data))
		}
	}
}

// compact makes equal inputs look equal. A tool with no input is the same as {}.
func compact(b []byte) string {
	if len(bytes.TrimSpace(b)) == 0 {
		return "{}"
	}
	var out bytes.Buffer
	if json.Compact(&out, b) != nil {
		return string(b)
	}
	return out.String()
}
