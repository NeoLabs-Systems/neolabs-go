package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/NeoLabs-Systems/neolabs-go/llm"
)

// script is a Model that replays canned turns and records what it was sent.
type script struct {
	turns []llm.Result
	seen  [][]llm.Tool
}

func (s *script) Chat(_ context.Context, _ []llm.Message, tools []llm.Tool) (*llm.Result, error) {
	s.seen = append(s.seen, tools)
	if len(s.turns) == 0 {
		return &llm.Result{Content: "done"}, nil
	}
	next := s.turns[0]
	s.turns = s.turns[1:]
	return &next, nil
}

func call(id, name, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}
}

func registry(created *[]map[string]any) *Registry {
	r := NewRegistry()
	r.AddTopic(Topic{Name: "keys", Summary: "API keys", Keywords: []string{"key"}})
	r.Add(
		Tool{Name: "list_keys", Topic: "keys", Label: "Reading keys", Params: map[string]any{"type": "object"},
			Run: func(context.Context, map[string]any) (Result, error) {
				return Result{Data: []string{"a"}, Summary: "1 key"}, nil
			}},
		Tool{Name: "create_key", Topic: "keys", Write: true, Label: "Create key",
			Params: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
					"mode": map[string]any{"type": "string", "enum": []string{"free_only", "both"}},
					"rpm":  map[string]any{"type": "integer"},
				},
				"required": []string{"name"},
			},
			Run: func(_ context.Context, args map[string]any) (Result, error) {
				*created = append(*created, args)
				return Result{Data: map[string]any{"id": "k1"}, UI: []Element{SecretUI("Key", "secret-value", "")}}, nil
			}},
	)
	return r
}

func TestReadRunsWriteWaitsForApproval(t *testing.T) {
	var created []map[string]any
	model := &script{turns: []llm.Result{
		{ToolCalls: []llm.ToolCall{call("c1", "list_keys", ""), call("c2", "create_key", `{"name":"Cursor","mode":"FREE_ONLY","rpm":"30",}`)}},
		{Content: "Created."},
	}}
	var events []Event
	runner := &Runner{Model: model, Tools: registry(&created), System: "test", Emit: func(e Event) { events = append(events, e) }}
	st := &State{}
	runner.Send(context.Background(), st, "make me a key for cursor")

	if st.Pending == nil || st.Pending.Tool != "create_key" {
		t.Fatalf("pending = %+v", st.Pending)
	}
	if got := st.Pending.Args["mode"]; got != "free_only" {
		t.Fatalf("enum not repaired: %v", got)
	}
	if got := st.Pending.Args["rpm"]; got != 30.0 {
		t.Fatalf("number not coerced: %v", got)
	}
	if last := events[len(events)-1]; last.Type != "end" || last.Outcome != OutcomeWaiting {
		t.Fatalf("last event = %+v", last)
	}
	// The keyword opened the keys topic, so its tools were offered at once.
	if !offers(model.seen[0], "create_key") {
		t.Fatal("keys tools not offered")
	}
	if len(created) != 0 {
		t.Fatal("write ran before approval")
	}

	events = nil
	if err := runner.Decide(context.Background(), st, st.Pending.ID, true); err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 {
		t.Fatalf("created = %v", created)
	}
	var sawSecret bool
	for _, e := range events {
		if e.Type == "ui" && e.Element.Type == "secret" {
			sawSecret = true
		}
	}
	if !sawSecret {
		t.Fatal("secret element not emitted")
	}
	for _, msg := range st.Messages {
		if text, _ := msg.Content.(string); strings.Contains(text, "secret-value") {
			t.Fatal("secret reached the model")
		}
	}
	if last := events[len(events)-1]; last.Outcome != OutcomeDone {
		t.Fatalf("last = %+v", last)
	}
}

func TestDeclineAndUnknownTool(t *testing.T) {
	var created []map[string]any
	model := &script{turns: []llm.Result{
		{ToolCalls: []llm.ToolCall{call("c1", "create_key", `{}`)}},
		{ToolCalls: []llm.ToolCall{call("c2", "nope", `{}`)}},
		{ToolCalls: []llm.ToolCall{call("c3", "open_topic", `{"topic":"keys"}`), call("c4", "create_key", `{"name":"x"}`)}},
	}}
	runner := &Runner{Model: model, Tools: registry(&created), System: "test"}
	st := &State{}
	runner.Send(context.Background(), st, "hello")
	if st.Pending == nil {
		t.Fatal("expected a pending approval")
	}
	if err := runner.Decide(context.Background(), st, "wrong", true); err == nil {
		t.Fatal("a wrong approval id must fail")
	}
	if err := runner.Decide(context.Background(), st, st.Pending.ID, false); err != nil {
		t.Fatal(err)
	}
	if len(created) != 0 {
		t.Fatal("declined write ran")
	}
	// The first call had invalid args (name required) so it never became pending;
	// ensure every assistant tool call got exactly one tool reply.
	replies := map[string]int{}
	for _, msg := range st.Messages {
		if msg.Role == "tool" {
			replies[msg.ToolCallID]++
		}
	}
	for _, id := range []string{"c1", "c2", "c3", "c4"} {
		if replies[id] != 1 {
			t.Fatalf("call %s has %d replies: %v", id, replies[id], replies)
		}
	}
}

func TestAskUserEndsTurnWithChoices(t *testing.T) {
	model := &script{turns: []llm.Result{{ToolCalls: []llm.ToolCall{call("q1", "ask_user", `{"question":"Which?","options":["A","B"]}`)}}}}
	var events []Event
	runner := &Runner{Model: model, Tools: NewRegistry(), Emit: func(e Event) { events = append(events, e) }}
	runner.Send(context.Background(), &State{}, "hi")
	data, _ := json.Marshal(events)
	if !strings.Contains(string(data), `"type":"choices"`) || events[len(events)-1].Outcome != OutcomeWaiting {
		t.Fatalf("events = %s", data)
	}
}

func TestParseArgsRepairs(t *testing.T) {
	for _, raw := range []string{"", "```json\n{\"a\":1}\n```", `{"a":1,}`, `"{\"a\":1}"`} {
		if _, err := parseArgs(raw); err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
	}
	if _, err := parseArgs("not json"); err == nil {
		t.Fatal("garbage must fail")
	}
}

func TestAllFailedDecodesOK(t *testing.T) {
	ok := toolMessage("c1", map[string]any{"ok": true, "data": []string{"a"}})
	if allFailed([]llm.Message{ok}) {
		t.Fatalf("successful tool result counted as failure: %s", ok.Content)
	}
	bad := toolMessage("c2", map[string]any{"ok": false, "error": "nope"})
	if !allFailed([]llm.Message{bad}) {
		t.Fatalf("failed tool result counted as success: %s", bad.Content)
	}
}

// Three read-only tool turns that all succeed must not abort the run.
func TestThreeGoodReadTurnsDoNotAbort(t *testing.T) {
	var created []map[string]any
	model := &script{turns: []llm.Result{
		{ToolCalls: []llm.ToolCall{call("c1", "list_keys", "{}")}},
		{ToolCalls: []llm.ToolCall{call("c2", "list_keys", "{}")}},
		{ToolCalls: []llm.ToolCall{call("c3", "list_keys", "{}")}},
		{Content: "all done"},
	}}
	var events []Event
	runner := &Runner{Model: model, Tools: registry(&created), System: "test", Emit: func(e Event) { events = append(events, e) }}
	st := &State{}
	runner.Send(context.Background(), st, "read keys three times")

	last := events[len(events)-1]
	if last.Outcome != OutcomeDone {
		t.Fatalf("three successful tool turns aborted the run: outcome=%s text=%q", last.Outcome, last.Text)
	}
}

func offers(tools []llm.Tool, name string) bool {
	for _, tool := range tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}
