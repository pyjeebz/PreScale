package llm

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDetect(t *testing.T) {
	hosts := []string{"api.openai.com", "api.anthropic.com"}
	for _, tt := range []struct {
		host, path string
		want       Provider
		ok         bool
	}{
		{"api.anthropic.com", "/v1/messages", Anthropic, true},
		{"api.anthropic.com:443", "/v1/models", Anthropic, true},
		{"api.openai.com", "/v1/embeddings", OpenAI, true},
		{"gateway.internal:8080", "/openai/v1/chat/completions", OpenAI, true},
		{"localhost:11434", "/v1/responses", OpenAI, true},
		{"api.stripe.com", "/v1/charges", "", false},
		{"chat.example.com", "/api/messages", "", false},
	} {
		if got, ok := Detect(tt.host, tt.path, hosts); got != tt.want || ok != tt.ok {
			t.Errorf("Detect(%s, %s) = %q, %v; want %q, %v", tt.host, tt.path, got, ok, tt.want, tt.ok)
		}
	}
}

func TestErrorsAreValidJSON(t *testing.T) {
	for _, p := range []Provider{Anthropic, OpenAI} {
		for _, body := range [][]byte{RateLimited(p), ServerError(p)} {
			if !json.Valid(body) {
				t.Errorf("%s: %s", p, body)
			}
		}
	}
}

func TestToolCalls(t *testing.T) {
	lagos := []ToolCall{{"weather", `{"city":"Lagos"}`}}
	for _, tt := range []struct {
		name     string
		provider Provider
		body     string
		want     []ToolCall
	}{
		{"anthropic", Anthropic, `{"content":[{"type":"text","text":"Let me look."},{"type":"tool_use","id":"toolu_1","name":"weather","input":{ "city": "Lagos" }}],"stop_reason":"tool_use"}`, lagos},
		{"anthropic, no input", Anthropic, `{"content":[{"type":"tool_use","id":"t","name":"now","input":{}}]}`, []ToolCall{{"now", "{}"}}},
		{"anthropic stream", Anthropic, `event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"weather","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"city\": "}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"Lagos\"}"}}
`, lagos},
		{"openai chat", OpenAI, `{"choices":[{"message":{"tool_calls":[{"id":"call_1","type":"function","function":{"name":"weather","arguments":"{\"city\": \"Lagos\"}"}}]}}]}`, lagos},
		{"openai chat stream", OpenAI, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"weather","arguments":""}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Lagos\"}"}}]}}]}

data: [DONE]
`, lagos},
		{"openai responses", OpenAI, `{"output":[{"type":"message"},{"type":"function_call","name":"weather","arguments":"{\"city\":\"Lagos\"}"}]}`, lagos},
		{"openai responses stream", OpenAI, `event: response.output_item.done
data: {"type":"response.output_item.done","item":{"type":"function_call","name":"weather","arguments":"{\"city\":\"Lagos\"}"}}
`, lagos},
		{"plain answer", Anthropic, `{"content":[{"type":"text","text":"Hello"}]}`, nil},
		{"not JSON", OpenAI, `<html>`, nil},
		{"empty", OpenAI, ``, nil},
	} {
		if got := ToolCalls(tt.provider, []byte(tt.body)); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}
}
