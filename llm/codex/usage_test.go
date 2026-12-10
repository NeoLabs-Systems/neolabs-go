package codex

import (
	"testing"

	"github.com/NeoLabs-Systems/neolabs-go/llm/transport"
)

func TestResponsesUsageTellsAMissFromUnreported(t *testing.T) {
	parse := func(raw string) *transport.Obj {
		v, err := transport.ParseOrdered([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return v.(*transport.Obj)
	}
	miss := responsesUsage(parse(`{"usage":{"input_tokens":10,"output_tokens":2,"input_tokens_details":{"cached_tokens":0}}}`))
	none := responsesUsage(parse(`{"usage":{"input_tokens":10,"output_tokens":2}}`))
	if !miss.CacheReported || none.CacheReported {
		t.Fatalf("miss=%+v none=%+v", miss, none)
	}
}
