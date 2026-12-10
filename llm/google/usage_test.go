package google

import (
	"testing"

	"github.com/NeoLabs-Systems/neolabs-go/llm/transport"
)

// Gemini leaves a zero cachedContentTokenCount out: a usage report without it
// is a miss, not unknown.
func TestUsageReportsGeminiCache(t *testing.T) {
	v, err := transport.ParseOrdered([]byte(`{"promptTokenCount":50,"candidatesTokenCount":3,"thoughtsTokenCount":7}`))
	if err != nil {
		t.Fatal(err)
	}
	u := usageFrom(v.(*transport.Obj))
	// Thinking is generated output too.
	if !u.CacheReported || u.CachedReadTokens != 0 || u.InputTokens != 50 || u.OutputTokens != 10 || u.ReasoningTokens != 7 {
		t.Fatalf("%+v", u)
	}
}
