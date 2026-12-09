package host

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/NeoLabs-Systems/neolabs-go/agent"
)

// Store keeps one conversation row per Key. The row is JSON the host writes
// (see Stored); secrets are already forgotten. Load returns nil for none.
type Store interface {
	Load(ctx context.Context, key Key) ([]byte, error)
	Save(ctx context.Context, key Key, row []byte) error
	Delete(ctx context.Context, key Key) error
}

// Stored is the row's shape: the model's state and the client's events.
type Stored struct {
	State  agent.State `json:"state"`
	Events []Event     `json:"events"`
	Seq    int         `json:"seq"`
}

// chat returns the conversation, loading it on first use. An unreadable row
// starts a fresh conversation.
func (h *Host) chat(ctx context.Context, key Key) (*chat, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := h.chats[key]; ok {
		return c, nil
	}
	c := &chat{key: key, kept: h.opts.KeptEvents}
	raw, err := h.opts.Store.Load(context.WithoutCancel(ctx), key)
	if err != nil {
		return nil, fmt.Errorf("agent/host: load conversation: %w", err)
	}
	if len(raw) > 0 {
		var row Stored
		if err := json.Unmarshal(raw, &row); err != nil {
			h.opts.Log.Warn("assistant: unreadable conversation, starting fresh", "error", err)
		} else {
			c.state, c.events, c.seq = row.State, row.Events, row.Seq
		}
	}
	h.chats[key] = c
	return c, nil
}

// save writes the conversation.
func (h *Host) save(ctx context.Context, c *chat) error {
	c.mu.Lock()
	row := Stored{State: c.state.Clone(), Seq: c.seq, Events: make([]Event, len(c.events))}
	for i, event := range c.events {
		row.Events[i] = copyEvent(event)
		forgetSecret(&row.Events[i])
	}
	c.mu.Unlock()
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return h.opts.Store.Save(ctx, c.key, data)
}

// reset forgets the conversation.
func (h *Host) reset(ctx context.Context, c *chat) error {
	c.mu.Lock()
	if c.cancel != nil {
		c.cancel()
	}
	c.gen++
	c.state = agent.State{}
	c.events = nil
	c.notify()
	c.mu.Unlock()
	return h.opts.Store.Delete(context.WithoutCancel(ctx), c.key)
}

// MemoryStore keeps rows in memory: for tests, and apps that need no history
// across restarts.
type MemoryStore struct {
	mu   sync.Mutex
	rows map[Key][]byte
}

func (m *MemoryStore) Load(_ context.Context, key Key) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.rows[key]...), nil
}

func (m *MemoryStore) Save(_ context.Context, key Key, row []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[Key][]byte{}
	}
	m.rows[key] = append([]byte(nil), row...)
	return nil
}

func (m *MemoryStore) Delete(_ context.Context, key Key) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, key)
	return nil
}
