package llm

import (
	"strings"
	"unicode"
)

// Models write their reasoning in many shapes: a separate API field, tags in
// the text, or a model family's own channel tokens that a runtime passed
// through as text. Every provider sends its text through SplitReply (or a
// ReplySplitter while streaming), so apps get the answer and the reasoning
// apart and show one thinking indicator whatever the model.

// Reply is a model's text split into its reasoning and its answer.
type Reply struct {
	// Thinking is reasoning the model wrote into its text.
	Thinking string
	// Answer is what the model says to the user, without reasoning and without
	// leftover chat-template tokens.
	Answer string
}

// thoughtBlock is one way to mark reasoning in text.
type thoughtBlock struct {
	open, close string
	// fold matches the markers in any letter case (XML-like tags).
	fold bool
	// closeOnly: a close marker with no open before it ends reasoning that
	// started in the prompt (chat templates that open the block themselves).
	closeOnly bool
	// leading blocks only count at the very start of the text, and plain ones
	// (prose markers a model may also write in an answer) need their close.
	leading, needClose bool
}

// thoughtBlocks are the reasoning formats models are known to write into text.
var thoughtBlocks = []thoughtBlock{
	{open: "<think>", close: "</think>", fold: true, closeOnly: true},         // DeepSeek R1, Qwen3, QwQ, GLM, MiniMax, Phi-4-reasoning
	{open: "<thinking>", close: "</thinking>", fold: true, closeOnly: true},   // Claude-style prompts, many fine-tunes
	{open: "<reasoning>", close: "</reasoning>", fold: true, closeOnly: true}, // assorted fine-tunes
	{open: "<thought>", close: "</thought>", fold: true, closeOnly: true},     // assorted fine-tunes, Gemini compat streams
	{open: "<reason>", close: "</reason>", fold: true, closeOnly: true},       // assorted fine-tunes
	{open: "<|begin_of_thought|>", close: "<|end_of_thought|>", closeOnly: true},
	{open: "<seed:think>", close: "</seed:think>", closeOnly: true},          // ByteDance Seed-OSS
	{open: "<|channel>thought", close: "<channel|>", closeOnly: true},        // Gemma 4
	{open: "<|START_THINKING|>", close: "<|END_THINKING|>", closeOnly: true}, // Cohere Command A Reasoning
	{open: "◁think▷", close: "◁/think▷", closeOnly: true},                    // Kimi
	{open: "[THINK]", close: "[/THINK]", closeOnly: true},                    // Mistral Magistral
	{open: "<|channel|>analysis<|message|>", close: "<|end|>"},               // gpt-oss Harmony
	{open: "<|channel|>commentary<|message|>", close: "<|end|>"},             // gpt-oss Harmony tool preambles
	// Markers that start the final answer: whatever came before was reasoning.
	{close: "<|channel|>final<|message|>", closeOnly: true}, // gpt-oss Harmony
	{close: "[BEGIN FINAL RESPONSE]", closeOnly: true},      // ServiceNow Apriel
	{close: "<|START_RESPONSE|>", closeOnly: true},          // Cohere Command A
	// Formats whose special tokens a runtime already turned into plain text.
	{open: "Here is my thought process:", close: "Here is my response:", leading: true},    // IBM Granite
	{open: "Here are my reasoning steps:", close: "[BEGIN FINAL RESPONSE]", leading: true}, // ServiceNow Apriel
	{open: "analysis", close: "assistantfinal", leading: true, needClose: true},            // gpt-oss without its tokens
	{open: "thought\n", leading: true},                                                     // Gemma 4 without its tokens: no close survives
}

// endOfTurn tokens end the answer: anything after one is the model running on
// into a turn that is not its own.
var endOfTurn = []string{"<|im_end|>", "<|eot_id|>", "<end_of_turn>", "<turn|>", "<|return|>", "<|end|>",
	"<|endoftext|>", "<|end_of_text|>", "<|END_RESPONSE|>", "[END FINAL RESPONSE]", "<|end_of_sentence|>", "<｜end▁of▁sentence｜>"}

// templateTokens are chat-template markers that carry no text of their own.
var templateTokens = []string{"<|start_header_id|>assistant<|end_header_id|>", "<|im_start|>assistant",
	"<start_of_turn>model", "<|turn>model", "<|start|>assistant", "<|im_start|>", "<|assistant|>", "<|START_TEXT|>",
	"<|END_TEXT|>", "<|think|>", "<|message|>", "<｜Assistant｜>"}

// SplitReply separates a complete model text into reasoning and answer.
func SplitReply(text string) Reply {
	var thinking, answer strings.Builder
	rest := text
	if b, body, ok := leadingBlock(rest); ok {
		if i := strings.Index(body, b.close); i >= 0 && b.close != "" {
			addPart(&thinking, body[:i])
			rest = body[i+len(b.close):]
		} else {
			addPart(&thinking, body)
			rest = ""
		}
	}
	for rest != "" {
		open, b := firstOpen(rest)
		closeAt, cb := firstCloseOnly(rest)
		if closeAt >= 0 && (open < 0 || closeAt < open) {
			addPart(&thinking, answer.String()+rest[:closeAt])
			answer.Reset()
			rest = rest[closeAt+len(cb.close):]
			continue
		}
		if open < 0 {
			answer.WriteString(rest)
			break
		}
		answer.WriteString(rest[:open])
		body := rest[open+len(b.open):]
		end := index(body, b.close, b.fold)
		if end < 0 {
			addPart(&thinking, body)
			break
		}
		addPart(&thinking, body[:end])
		rest = body[end+len(b.close):]
	}
	return Reply{Thinking: strings.TrimSpace(thinking.String()), Answer: cleanAnswer(answer.String())}
}

// leadingBlock finds a format that only counts at the start of the text and
// returns the text after its open marker.
func leadingBlock(text string) (thoughtBlock, string, bool) {
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	for _, b := range thoughtBlocks {
		if !b.leading || !strings.HasPrefix(trimmed, b.open) {
			continue
		}
		body := trimmed[len(b.open):]
		if b.needClose && !strings.Contains(body, b.close) {
			continue
		}
		return b, body, true
	}
	return thoughtBlock{}, "", false
}

func firstOpen(text string) (int, thoughtBlock) {
	at, found := -1, thoughtBlock{}
	for _, b := range thoughtBlocks {
		if b.leading || b.open == "" {
			continue
		}
		if i := index(text, b.open, b.fold); i >= 0 && (at < 0 || i < at) {
			at, found = i, b
		}
	}
	return at, found
}

func firstCloseOnly(text string) (int, thoughtBlock) {
	at, found := -1, thoughtBlock{}
	for _, b := range thoughtBlocks {
		if !b.closeOnly {
			continue
		}
		if i := index(text, b.close, b.fold); i >= 0 && (at < 0 || i < at) {
			at, found = i, b
		}
	}
	return at, found
}

func index(text, marker string, fold bool) int {
	if !fold {
		return strings.Index(text, marker)
	}
	return strings.Index(strings.ToLower(text), marker)
}

func addPart(b *strings.Builder, part string) {
	part = strings.TrimSpace(dropTemplateTokens(part))
	if part == "" {
		return
	}
	if b.Len() > 0 {
		b.WriteString("\n\n")
	}
	b.WriteString(part)
}

// cleanAnswer cuts the answer at an end-of-turn token and drops template
// markers. "</s>" counts only at the very end, where it cannot be markup.
func cleanAnswer(text string) string {
	for _, token := range endOfTurn {
		if i := strings.Index(text, token); i >= 0 {
			text = text[:i]
		}
	}
	text = strings.TrimSpace(dropTemplateTokens(text))
	return strings.TrimSpace(strings.TrimSuffix(text, "</s>"))
}

func dropTemplateTokens(text string) string {
	for _, token := range templateTokens {
		text = strings.ReplaceAll(text, token, "")
	}
	return text
}

// ReplySplitter splits a streamed text as it arrives. Feed returns the new
// reasoning and answer text; it holds back what could still turn out to be a
// marker. Reset means the answer sent so far was reasoning after all (a
// template opened the block in the prompt): show the new answer instead of it.
type ReplySplitter struct {
	buf      string
	started  bool          // past the start, where leading formats are decided
	block    *thoughtBlock // the open reasoning block, nil while answering
	answered bool          // the answer has begun (leading space is dropped)
	shown    strings.Builder
	ended    bool
}

// ReplyDelta is one step of a split stream.
type ReplyDelta struct {
	Thinking string
	Answer   string
	Reset    bool
}

// Feed adds a delta of the model's text.
func (s *ReplySplitter) Feed(delta string) ReplyDelta {
	if s.ended {
		return ReplyDelta{}
	}
	s.buf += delta
	return s.drain(false)
}

// Flush returns what was held back once the stream is complete.
func (s *ReplySplitter) Flush() ReplyDelta {
	if s.ended {
		return ReplyDelta{}
	}
	return s.drain(true)
}

func (s *ReplySplitter) drain(final bool) ReplyDelta {
	var out ReplyDelta
	if !s.started {
		trimmed := strings.TrimLeftFunc(s.buf, unicode.IsSpace)
		if !final && couldStartLeading(trimmed) {
			return out
		}
		s.started = true
		if b, body, ok := leadingBlock(s.buf); ok {
			s.block = &b
			s.buf = body
		}
	}
	for s.buf != "" {
		if s.block != nil {
			end := -1
			if s.block.close != "" {
				end = index(s.buf, s.block.close, s.block.fold)
			}
			if end < 0 {
				keep := 0
				if !final {
					keep = partialSuffix(s.buf, []string{s.block.close})
				}
				out.Thinking += s.buf[:len(s.buf)-keep]
				s.buf = s.buf[len(s.buf)-keep:]
				return out
			}
			out.Thinking += s.buf[:end]
			s.buf = s.buf[end+len(s.block.close):]
			s.block = nil
			continue
		}
		open, b := firstOpen(s.buf)
		closeAt, cb := firstCloseOnly(s.buf)
		turnEnd, turnToken := firstOf(s.buf, endOfTurn)
		cut := len(s.buf)
		for _, at := range []int{open, closeAt, turnEnd} {
			if at >= 0 && at < cut {
				cut = at
			}
		}
		if cut == len(s.buf) && !final {
			cut -= partialSuffix(s.buf, markerList())
		}
		s.answer(&out, s.buf[:cut])
		switch {
		case cut == len(s.buf) || (cut < len(s.buf) && cut != open && cut != closeAt && cut != turnEnd):
			s.buf = s.buf[cut:]
			return out
		case cut == closeAt && (open < 0 || closeAt < open):
			// Everything answered so far was reasoning.
			out.Thinking += s.shown.String()
			s.shown.Reset()
			s.answered = false
			out.Answer = ""
			out.Reset = true
			s.buf = s.buf[closeAt+len(cb.close):]
		case cut == turnEnd && (open < 0 || turnEnd < open):
			_ = turnToken
			s.ended = true
			s.buf = ""
			return out
		default:
			s.buf = s.buf[open+len(b.open):]
			s.block = &b
		}
	}
	return out
}

// answer adds answer text, without template tokens and leading space.
func (s *ReplySplitter) answer(out *ReplyDelta, text string) {
	text = dropTemplateTokens(text)
	if !s.answered {
		text = strings.TrimLeftFunc(text, unicode.IsSpace)
		if text == "" {
			return
		}
		s.answered = true
	}
	out.Answer += text
	s.shown.WriteString(text)
}

// couldStartLeading reports a stream start that may still become a leading
// format, so nothing is shown yet.
func couldStartLeading(trimmed string) bool {
	for _, b := range thoughtBlocks {
		if !b.leading {
			continue
		}
		if len(trimmed) < len(b.open) && strings.HasPrefix(b.open, trimmed) {
			return true
		}
		// A format that needs its close stays undecided until the close comes
		// or the text grows past any likely reasoning length. Stripped
		// Harmony runs "analysis" into its first word ("analysisThe user…"),
		// so a space after it is an ordinary answer.
		if b.needClose && strings.HasPrefix(trimmed, b.open) && !strings.Contains(trimmed, b.close) && len(trimmed) < 4096 &&
			(len(trimmed) == len(b.open) || trimmed[len(b.open)] != ' ') {
			return true
		}
	}
	return false
}

func firstOf(text string, tokens []string) (int, string) {
	at, found := -1, ""
	for _, token := range tokens {
		if i := strings.Index(text, token); i >= 0 && (at < 0 || i < at) {
			at, found = i, token
		}
	}
	return at, found
}

// partialSuffix is the length of the longest end of text that starts one of
// the markers, which the next delta may complete.
func partialSuffix(text string, markers []string) int {
	lower := strings.ToLower(text)
	best := 0
	for _, marker := range markers {
		for n := min(len(marker)-1, len(text)); n > best; n-- {
			if strings.HasPrefix(marker, text[len(text)-n:]) || strings.HasPrefix(strings.ToLower(marker), lower[len(lower)-n:]) {
				best = n
				break
			}
		}
	}
	return best
}

func markerList() []string {
	var out []string
	for _, b := range thoughtBlocks {
		if b.leading {
			continue
		}
		if b.open != "" {
			out = append(out, b.open)
		}
		if b.closeOnly {
			out = append(out, b.close)
		}
	}
	out = append(out, endOfTurn...)
	return append(out, templateTokens...)
}

// ReplyStream is how a provider streams an answer: reasoning (from an API
// field or written into the text) goes out as thinking events, the answer as
// content events, and Finish sets the split final text.
type ReplyStream struct {
	split     ReplySplitter
	raw       strings.Builder
	reasoning strings.Builder
}

// Text adds a delta of the model's text. It returns false when emit asks to stop.
func (r *ReplyStream) Text(delta string, emit func(Event) bool) bool {
	if delta == "" {
		return true
	}
	r.raw.WriteString(delta)
	return r.send(r.split.Feed(delta), emit)
}

// Reasoning adds a delta of reasoning the API reported apart from the text.
func (r *ReplyStream) Reasoning(delta string, emit func(Event) bool) bool {
	if delta == "" {
		return true
	}
	r.reasoning.WriteString(delta)
	return emit(Event{Type: EventThinking, Content: delta})
}

// Finish sends what was held back and sets the final event's Content and
// Thinking. It returns false when emit asks to stop.
func (r *ReplyStream) Finish(final *Event, emit func(Event) bool) bool {
	if !r.send(r.split.Flush(), emit) {
		return false
	}
	reply := SplitReply(r.raw.String())
	final.Content = reply.Answer
	final.Thinking = joinThinking(r.reasoning.String(), reply.Thinking)
	return true
}

func (r *ReplyStream) send(d ReplyDelta, emit func(Event) bool) bool {
	if d.Thinking != "" && !emit(Event{Type: EventThinking, Content: d.Thinking}) {
		return false
	}
	if d.Reset || d.Answer != "" {
		return emit(Event{Type: EventContent, Content: d.Answer, Reset: d.Reset})
	}
	return true
}

// SplitResult moves reasoning out of a complete answer: reasoning is what the
// API reported apart from the text, if anything.
func SplitResult(result *Result, reasoning string) {
	reply := SplitReply(result.Content)
	result.Content = reply.Answer
	result.Thinking = joinThinking(reasoning, reply.Thinking)
}

func joinThinking(parts ...string) string {
	var b strings.Builder
	for _, part := range parts {
		addPart(&b, part)
	}
	return b.String()
}
