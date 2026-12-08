package providers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NeoLabs-Systems/neolabs-go/llm"
	"github.com/NeoLabs-Systems/neolabs-go/llm/providers"
	"github.com/NeoLabs-Systems/neolabs-go/llm/transport"
)

// gemmaReply is what Gemma 4 answered in production when the runtime passed
// its thought channel through as text.
const gemmaReply = "<|channel>thought\nNothing new, so the final answer must be exactly [NO RESPONSE].\n<channel|>[NO RESPONSE]"

// TestEveryProviderSplitsReasoning: whichever wire format the text arrives in,
// the answer comes without the reasoning, the reasoning arrives as thinking,
// and no content delta ever carries it.
func TestEveryProviderSplitsReasoning(t *testing.T) {
	quoted := strings.ReplaceAll(strings.ReplaceAll(gemmaReply, `\`, `\\`), "\n", `\n`)
	half := len(quoted) / 2
	cases := map[string]struct{ chat, stream string }{
		"openai-compatible": {
			`{"choices":[{"message":{"content":"` + quoted + `","reasoning_content":"Field reasoning."}}]}`,
			"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Field reasoning.\"}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{\"content\":\"" + quoted[:half] + "\"}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{\"content\":\"" + quoted[half:] + "\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
		},
		"ollama": {
			`{"message":{"content":"` + quoted + `","thinking":"Field reasoning."},"done":true}`,
			`{"message":{"content":"","thinking":"Field reasoning."},"done":false}` + "\n" +
				`{"message":{"content":"` + quoted[:half] + `"},"done":false}` + "\n" +
				`{"message":{"content":"` + quoted[half:] + `"},"done":true}` + "\n",
		},
		"google": {
			`{"candidates":[{"content":{"parts":[{"text":"Field reasoning.","thought":true},{"text":"` + quoted + `"}]}}]}`,
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Field reasoning.\",\"thought\":true}]}}]}\n\n" +
				"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"" + quoted[:half] + "\"}]}}]}\n\n" +
				"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"" + quoted[half:] + "\"}]}}]}\n\n",
		},
		"anthropic": {
			`{"content":[{"type":"thinking","thinking":"Field reasoning."},{"type":"text","text":"` + quoted + `"}]}`,
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Field reasoning.\"}}\n\n" +
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + quoted[:half] + "\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + quoted[half:] + "\"}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		},
	}
	for id, c := range cases {
		t.Run(id, func(t *testing.T) {
			streaming := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/tags" {
					_, _ = w.Write([]byte(`{"models":[{"name":"m:latest"}]}`))
					return
				}
				if streaming {
					_, _ = w.Write([]byte(c.stream))
					return
				}
				_, _ = w.Write([]byte(c.chat))
			}))
			defer server.Close()
			provider, err := providers.New(id, providers.Config{Config: transport.Config{APIKey: "k", BaseURL: server.URL, TrustedBaseURL: true}})
			if err != nil {
				t.Fatal(err)
			}
			result, err := provider.Chat(context.Background(), []llm.Message{{Role: "user", Content: "hi"}}, nil, llm.Options{Model: "m"})
			if err != nil || result.Content != "[NO RESPONSE]" || !strings.Contains(result.Thinking, "Field reasoning.") || !strings.Contains(result.Thinking, "Nothing new") {
				t.Fatalf("chat: result=%+v error=%v", result, err)
			}
			streaming = true
			var answer, thinking strings.Builder
			var final llm.Event
			for ev, err := range provider.Stream(context.Background(), []llm.Message{{Role: "user", Content: "hi"}}, nil, llm.Options{Model: "m"}) {
				if err != nil {
					t.Fatal(err)
				}
				switch ev.Type {
				case llm.EventThinking:
					thinking.WriteString(ev.Content)
				case llm.EventContent:
					if ev.Reset {
						answer.Reset()
					}
					answer.WriteString(ev.Content)
				default:
					final = ev
				}
			}
			if answer.String() != "[NO RESPONSE]" || final.Content != "[NO RESPONSE]" {
				t.Fatalf("stream: answer %q, final %q", answer.String(), final.Content)
			}
			if !strings.Contains(thinking.String(), "Field reasoning.") || !strings.Contains(thinking.String(), "Nothing new") || !strings.Contains(final.Thinking, "Nothing new") {
				t.Fatalf("stream: thinking %q, final %q", thinking.String(), final.Thinking)
			}
		})
	}
}
