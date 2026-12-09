package host

import (
	"context"
	"net/http"

	"github.com/NeoLabs-Systems/neolabs-go/agent"
	"github.com/NeoLabs-Systems/neolabs-go/httpx"
)

// begin records the person's own event and starts the run. It answers 202
// with the sequence number to read events after.
func (h *Host) begin(w http.ResponseWriter, r *http.Request, c *chat, first agent.Event, fn func(context.Context, *agent.Runner, *agent.State)) error {
	c.mu.Lock()
	busy, gen, seq := c.running, c.gen, c.seq
	c.mu.Unlock()
	if busy {
		return errBusy
	}
	c.add(gen, h.opts.Now(), first)
	if err := h.start(r, c, fn); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]int{"after": seq})
	return nil
}

// start runs fn on the chat in the background. It refuses a second run.
func (h *Host) start(r *http.Request, c *chat, fn func(context.Context, *agent.Runner, *agent.State)) error {
	base := context.WithoutCancel(r.Context())
	if h.opts.RunContext != nil {
		base = h.opts.RunContext(base, r)
	}
	model := h.opts.Model(r, c.key)
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return errBusy
	}
	ctx, cancel := context.WithTimeout(base, h.opts.RunTimeout)
	c.running = true
	c.cancel = cancel
	gen := c.gen
	state := c.state.Clone()
	c.mu.Unlock()

	runner := &agent.Runner{
		Model:  model,
		Tools:  h.opts.Tools,
		System: h.opts.System(h.opts.Now()),
		Emit:   func(event agent.Event) { c.add(gen, h.opts.Now(), event) },
	}
	go func() {
		defer cancel()
		defer func() {
			if p := recover(); p != nil {
				h.opts.Log.Error("assistant run panicked", "panic", p)
				c.add(gen, h.opts.Now(), agent.Event{Type: "end", Outcome: agent.OutcomeError, Text: "Something went wrong."})
			}
			c.finish(gen, state)
			if err := h.save(context.WithoutCancel(ctx), c); err != nil {
				h.opts.Log.Error("assistant: save conversation", "error", err)
			}
		}()
		fn(ctx, runner, &state)
	}()
	return nil
}
