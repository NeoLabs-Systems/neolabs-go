package host

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/NeoLabs-Systems/neolabs-go/agent"
	"github.com/NeoLabs-Systems/neolabs-go/apperr"
	"github.com/NeoLabs-Systems/neolabs-go/httpx"
)

// Routes mounts the conversation API under prefix (no trailing slash), such
// as "/api/v1/assistant".
func (h *Host) Routes(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix, h.handle(false, h.handleView))
	mux.HandleFunc("GET "+prefix+"/events", h.handle(false, h.handleEvents))
	mux.HandleFunc("POST "+prefix+"/messages", h.handle(true, h.handleMessage))
	mux.HandleFunc("POST "+prefix+"/approvals/{id}", h.handle(true, h.handleDecision))
	mux.HandleFunc("POST "+prefix+"/stop", h.handle(false, h.handleStop))
	mux.HandleFunc("DELETE "+prefix, h.handle(false, h.handleReset))
}

// handler is a route with the caller's conversation resolved.
type handler func(w http.ResponseWriter, r *http.Request, c *chat) error

func (h *Host) handle(use bool, next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, err := h.opts.Caller(r, use)
		var c *chat
		if err == nil {
			c, err = h.chat(r.Context(), key)
		}
		if err == nil {
			err = next(w, r, c)
		}
		if err != nil && !errors.Is(err, errAnswered) {
			h.opts.WriteError(w, r, err)
		}
	}
}

// decode reads a JSON body; a bad body is answered by ReadJSON.
func (h *Host) decode(w http.ResponseWriter, r *http.Request, dst any) error {
	if err := h.opts.ReadJSON(w, r, dst); err != nil {
		return errAnswered
	}
	return nil
}

func (h *Host) reply(w http.ResponseWriter, r *http.Request, v View) {
	httpx.WriteJSON(w, http.StatusOK, h.opts.Catalogs[h.opts.Language(r)].Localize(v))
}

func (h *Host) handleView(w http.ResponseWriter, r *http.Request, c *chat) error {
	h.reply(w, r, c.after(0))
	return nil
}

func (h *Host) handleEvents(w http.ResponseWriter, r *http.Request, c *chat) error {
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	c.wait(r.Context(), after, h.opts.LongPoll)
	h.reply(w, r, c.after(after))
	return nil
}

func (h *Host) handleMessage(w http.ResponseWriter, r *http.Request, c *chat) error {
	var body struct {
		Text string `json:"text"`
	}
	if err := h.decode(w, r, &body); err != nil {
		return err
	}
	text := strings.TrimSpace(body.Text)
	if text == "" || len(text) > h.opts.MaxMessage {
		return apperr.New(http.StatusBadRequest, fmt.Sprintf("text: Write a message of up to %d characters.", h.opts.MaxMessage), "VALIDATION_ERROR")
	}
	return h.begin(w, r, c, agent.Event{Type: "user", Text: text}, func(ctx context.Context, runner *agent.Runner, st *agent.State) {
		runner.Send(ctx, st, text)
	})
}

func (h *Host) handleDecision(w http.ResponseWriter, r *http.Request, c *chat) error {
	var body struct {
		Approve bool `json:"approve"`
	}
	if err := h.decode(w, r, &body); err != nil {
		return err
	}
	id := r.PathValue("id")
	c.mu.Lock()
	pending := c.state.Pending
	c.mu.Unlock()
	if pending == nil || pending.ID != id {
		return apperr.New(http.StatusNotFound, "This request is no longer waiting for an answer.", "NOT_FOUND")
	}
	note := agent.Event{Type: "decision", Text: pending.Confirm.Title, Outcome: "declined"}
	if body.Approve {
		note.Outcome = "approved"
	}
	return h.begin(w, r, c, note, func(ctx context.Context, runner *agent.Runner, st *agent.State) {
		if err := runner.Decide(ctx, st, id, body.Approve); err != nil {
			runner.Emit(agent.Event{Type: "end", Outcome: agent.OutcomeError, Text: err.Error()})
		}
	})
}

func (h *Host) handleStop(w http.ResponseWriter, _ *http.Request, c *chat) error {
	c.mu.Lock()
	if c.cancel != nil {
		c.cancel()
	}
	c.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Host) handleReset(w http.ResponseWriter, r *http.Request, c *chat) error {
	if err := h.reset(r.Context(), c); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
