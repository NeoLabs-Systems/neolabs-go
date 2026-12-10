package openaichat

import "testing"

func TestUsageTellsAMissFromUnreported(t *testing.T) {
	hit := usageFrom(map[string]any{"prompt_tokens": 100.0, "completion_tokens": 5.0, "prompt_tokens_details": map[string]any{"cached_tokens": 80.0}})
	miss := usageFrom(map[string]any{"prompt_tokens": 100.0, "completion_tokens": 5.0, "prompt_tokens_details": map[string]any{"cached_tokens": 0.0}})
	none := usageFrom(map[string]any{"prompt_tokens": 100.0, "completion_tokens": 5.0})
	if !hit.CacheReported || hit.CachedReadTokens != 80 || !miss.CacheReported || miss.CachedReadTokens != 0 || none.CacheReported {
		t.Fatalf("hit=%+v miss=%+v none=%+v", hit, miss, none)
	}
}
