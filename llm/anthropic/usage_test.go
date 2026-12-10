package anthropic

import "testing"

func TestReportsCache(t *testing.T) {
	if !reportsCache(map[string]any{"input_tokens": 3.0, "cache_read_input_tokens": 0.0}) || reportsCache(map[string]any{"input_tokens": 3.0}) {
		t.Fatal("cache accounting presence misread")
	}
}
