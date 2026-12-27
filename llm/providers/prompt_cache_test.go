package providers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NeoLabs-Systems/neolabs-go/llm"
	"github.com/NeoLabs-Systems/neolabs-go/llm/transport"
)

func captureRequest(t *testing.T, reply string) (*httptest.Server, *map[string]any) {
	t.Helper()
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

const okOpenAIChat = `{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`

func TestNeoRouterPromptCachingFields(t *testing.T) {
	srv, got := captureRequest(t, okOpenAIChat)
	p, err := New("neorouter", Config{Config: transport.Config{APIKey: "k", BaseURL: srv.URL, HTTPClient: srv.Client(), TrustedBaseURL: true}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Chat(context.Background(), []llm.Message{{Role: "user", Content: "hi"}}, nil, llm.Options{
		Model: "anthropic/claude-sonnet-4.5",
		Extra: map[string]any{"sessionId": "conv-42"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if (*got)["session_id"] != "conv-42" {
		t.Errorf("session_id = %v, want conv-42", (*got)["session_id"])
	}
	if (*got)["prompt_cache_key"] != "conv-42" {
		t.Errorf("prompt_cache_key = %v, want conv-42", (*got)["prompt_cache_key"])
	}
	cc, _ := (*got)["cache_control"].(map[string]any)
	if cc["type"] != "ephemeral" {
		t.Errorf("cache_control = %v, want ephemeral", (*got)["cache_control"])
	}
}

func TestOpenAIAndCodexPromptCacheKey(t *testing.T) {
	srv, got := captureRequest(t, okOpenAIChat)
	p, err := New("openai", Config{Config: transport.Config{APIKey: "k", BaseURL: srv.URL, HTTPClient: srv.Client(), TrustedBaseURL: true}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Chat(context.Background(), []llm.Message{{Role: "user", Content: "hi"}}, nil, llm.Options{
		Model: "gpt-4o",
		Extra: map[string]any{"sessionId": "conv-99"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if (*got)["prompt_cache_key"] != "conv-99" {
		t.Errorf("openai prompt_cache_key = %v, want conv-99", (*got)["prompt_cache_key"])
	}
}

func TestAnthropicKeepsPostHistorySystemNotesInline(t *testing.T) {
	const okAnthropic = `{"id":"m1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2}}`
	srv, got := captureRequest(t, okAnthropic)
	p, err := New("anthropic", Config{Config: transport.Config{APIKey: "k", BaseURL: srv.URL, HTTPClient: srv.Client(), TrustedBaseURL: true}})
	if err != nil {
		t.Fatal(err)
	}
	msgs := []llm.Message{
		{Role: "system", Content: "Stable instructions."},
		{Role: "user", Content: "Earlier question"},
		{Role: "assistant", Content: "Earlier answer"},
		{Role: "system", Content: "Current time: 2026-12-27T23:30:00"},
		{Role: "user", Content: "New question"},
	}
	if _, err := p.Chat(context.Background(), msgs, nil, llm.Options{Model: "claude-sonnet-4-5"}); err != nil {
		t.Fatal(err)
	}
	sys, _ := (*got)["system"].([]any)
	if len(sys) != 1 {
		t.Fatalf("system blocks = %d, want 1 (volatile post-history system note must stay inline): %v", len(sys), sys)
	}
	apiMsgs, _ := (*got)["messages"].([]any)
	if len(apiMsgs) != 4 {
		t.Fatalf("messages = %d, want 4 (history + inline clock note + user): %v", len(apiMsgs), apiMsgs)
	}
}
