package providers

import (
	"reflect"
	"testing"

	"github.com/NeoLabs-Systems/neolabs-go/llm"
)

// A caller that asks for it sees a call grow; the final event is the same with
// and without.
func TestToolDeltasShowACallAsItIsWritten(t *testing.T) {
	sse := func(lines ...string) route {
		body := ""
		for _, l := range lines {
			body += "data: " + l + "\n\n"
		}
		return route{ctype: "text/event-stream", body: body}
	}
	for _, c := range []struct {
		provider, path, base string
		reply                route
	}{
		{"openai", "/v1/chat/completions", "/v1", sse(
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"write","arguments":""}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"text\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"hi\"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`, `[DONE]`)},
		{"anthropic", "/v1/messages", "", sse(
			`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"write"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"text\":"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"hi\"}"}}`,
			`{"type":"message_stop"}`)},
		{"openai-codex", "/responses", "", sse(
			`{"type":"response.output_item.added","item":{"type":"function_call","id":"i1","call_id":"c1","name":"write","arguments":""}}`,
			`{"type":"response.function_call_arguments.delta","item_id":"i1","delta":""}`,
			`{"type":"response.function_call_arguments.delta","item_id":"i1","delta":"{\"text\":"}`,
			`{"type":"response.function_call_arguments.delta","item_id":"i1","delta":"\"hi\"}"}`,
			`{"type":"response.output_item.done","item":{"type":"function_call","id":"i1","call_id":"c1","name":"write","arguments":"{\"text\":\"hi\"}"}}`,
			`{"type":"response.completed","response":{"output":[]}}`)},
	} {
		t.Run(c.provider, func(t *testing.T) {
			srv, _ := serve(t, map[string]route{c.path: c.reply})
			p, err := New(c.provider, cfgFor(srv, c.base))
			if err != nil {
				t.Fatal(err)
			}
			stream := func(deltas bool) (soFar []string, final llm.Event) {
				for ev, err := range p.Stream(t.Context(), []llm.Message{{Role: "user", Content: "go"}}, []llm.Tool{{Name: "write"}}, llm.Options{Model: "m", ToolDeltas: deltas}) {
					if err != nil {
						t.Fatal(err)
					}
					if ev.Type != llm.EventToolDelta {
						final = ev
						continue
					}
					if call := ev.ToolCalls[0]; call.ID != "c1" || call.Function.Name != "write" {
						t.Errorf("delta of %+v", call)
					}
					soFar = append(soFar, ev.ToolCalls[0].Function.Arguments)
				}
				return soFar, final
			}
			soFar, final := stream(true)
			if want := []string{"", `{"text":`, `{"text":"hi"}`}; !reflect.DeepEqual(soFar, want) {
				t.Errorf("arguments so far %q, want %q", soFar, want)
			}
			none, plain := stream(false)
			if len(none) > 0 || !reflect.DeepEqual(plain, final) || len(final.ToolCalls) != 1 {
				t.Errorf("without deltas: %q and %+v, with them the end was %+v", none, plain, final)
			}
		})
	}
}
