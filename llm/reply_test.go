package llm

import (
	"strings"
	"testing"
)

// replyCases are real and documented shapes of model output.
var replyCases = []struct {
	name, in, answer string
	thinking         bool
}{
	{"plain answer", "Hello there.", "Hello there.", false},
	{"gemma 4 channel, sentinel answer (production)",
		"<|channel>thought\nBoth checks returned nothing new.\n\nSince nothing warrants delivery, the final answer must be exactly `[NO RESPONSE]`.\n<channel|>[NO RESPONSE]",
		"[NO RESPONSE]", true},
	{"gemma 4 channel, briefing (production)",
		"<|channel>thought\nI will compose the final message in the required style. The recipient is 4917@s.whatsapp.net.<channel|>09.12.2026\nKalender: 18:30 AP1 EIS",
		"09.12.2026\nKalender: 18:30 AP1 EIS", true},
	{"gemma 4 tokens stripped, nothing to keep", "thought\nBoth checks returned nothing.\n[NO RESPONSE]", "", true},
	{"think block", "<think>The user greets me.</think>\n\nHi!", "Hi!", true},
	{"think tag in caps", "<THINK>hmm</THINK>Hi", "Hi", true},
	{"only the closing tag (template opened it)", "The user greets me.\n</think>\n\nHi!", "Hi!", true},
	{"unclosed think (cut off)", "Answer first? <think>still thinking about", "Answer first?", true},
	{"thinking tag", "<thinking>plan</thinking>Done.", "Done.", true},
	{"reason tag", "<reason>x</reason>Done.", "Done.", true},
	{"seed", "<seed:think>x<seed:cot_budget_reflect>12</seed:cot_budget_reflect></seed:think>Ok", "Ok", true},
	{"kimi", "◁think▷x◁/think▷Ok", "Ok", true},
	{"magistral", "[THINK]x[/THINK]Ok", "Ok", true},
	{"command a", "<|START_THINKING|>x<|END_THINKING|><|START_RESPONSE|>Ok<|END_RESPONSE|>", "Ok", true},
	{"harmony", "<|channel|>analysis<|message|>User asks.<|end|><|start|>assistant<|channel|>final<|message|>Ok<|return|>", "Ok", true},
	{"harmony final only", "<|start|>assistant<|channel|>final<|message|>Ok", "Ok", false},
	{"harmony stripped", "analysisThe user asks for 2+2.assistantfinal4", "4", true},
	{"word analysis in an answer", "analysis of the logs shows no errors.", "analysis of the logs shows no errors.", false},
	{"granite", "Here is my thought process:\nx\nHere is my response:\nOk", "Ok", true},
	{"apriel", "Here are my reasoning steps:\nx\n[BEGIN FINAL RESPONSE]\nOk\n[END FINAL RESPONSE]\n<|end|>", "Ok", true},
	{"apriel template-opened", "x\n[BEGIN FINAL RESPONSE]Ok[END FINAL RESPONSE]", "Ok", true},
	{"chatml end and run-on", "Ok<|im_end|>\n<|im_start|>user\nmore", "Ok", false},
	{"llama end", "Ok<|eot_id|>", "Ok", false},
	{"gemma end", "Ok<end_of_turn>", "Ok", false},
	{"trailing eos", "Ok</s>", "Ok", false},
	{"strikethrough stays", "Use <s>this</s> that.", "Use <s>this</s> that.", false},
	{"tag talk in an answer stays", "Wrap it in a <div> tag.", "Wrap it in a <div> tag.", false},
	{"word thought in an answer", "I thought so.\nYes.", "I thought so.\nYes.", false},
}

func TestSplitReply(t *testing.T) {
	for _, c := range replyCases {
		got := SplitReply(c.in)
		if got.Answer != c.answer {
			t.Errorf("%s: answer %q, want %q", c.name, got.Answer, c.answer)
		}
		if (got.Thinking != "") != c.thinking {
			t.Errorf("%s: thinking %q, want some: %v", c.name, got.Thinking, c.thinking)
		}
	}
}

// TestReplySplitterMatchesSplitReply streams every case in chunks of every
// size and expects the same answer and reasoning as the whole text.
func TestReplySplitterMatchesSplitReply(t *testing.T) {
	for _, c := range replyCases {
		want := SplitReply(c.in)
		for size := 1; size <= 9; size++ {
			var s ReplySplitter
			var answer, thinking strings.Builder
			apply := func(d ReplyDelta) {
				if d.Reset {
					answer.Reset()
				}
				answer.WriteString(d.Answer)
				thinking.WriteString(d.Thinking)
			}
			for i := 0; i < len(c.in); i += size {
				apply(s.Feed(c.in[i:min(i+size, len(c.in))]))
			}
			apply(s.Flush())
			if got := cleanAnswer(answer.String()); got != want.Answer {
				t.Errorf("%s (chunks of %d): answer %q, want %q", c.name, size, got, want.Answer)
			}
			if (strings.TrimSpace(thinking.String()) != "") != (want.Thinking != "") {
				t.Errorf("%s (chunks of %d): thinking %q, want %q", c.name, size, thinking.String(), want.Thinking)
			}
		}
	}
}

// TestReplySplitterHoldsMarkers never shows part of a marker as answer.
func TestReplySplitterHoldsMarkers(t *testing.T) {
	var s ReplySplitter
	for _, piece := range []string{"Hi ", "<|chan", "nel>thought\nx<chan", "nel|>", "there"} {
		if d := s.Feed(piece); strings.Contains(d.Answer, "<") {
			t.Fatalf("leaked %q", d.Answer)
		}
	}
}
