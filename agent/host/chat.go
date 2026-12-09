package host

import (
	"context"
	"sync"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/agent"
)

// Event is a run event as the client reads it: numbered, timed, plus "user"
// for the person's own messages and "decision" for their answer to a card.
type Event struct {
	Seq int    `json:"seq"`
	At  string `json:"at"`
	agent.Event
}

// View is what the client reads.
type View struct {
	Events  []Event         `json:"events"`
	Running bool            `json:"running"`
	Pending *agent.Approval `json:"pending"`
	Seq     int             `json:"seq"`
}

// chat is a conversation: the model's state and the events the client shows.
type chat struct {
	key  Key
	kept int

	mu      sync.Mutex
	state   agent.State
	events  []Event
	seq     int
	running bool
	cancel  context.CancelFunc
	// gen counts resets, so a run that outlives "new chat" cannot write back.
	gen int
	// wake is closed and replaced whenever an event arrives or a run ends.
	wake chan struct{}
}

// add records an event and wakes the readers.
func (c *chat) add(gen int, now time.Time, event agent.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	c.seq++
	c.events = append(c.events, Event{Seq: c.seq, At: now.UTC().Format(time.RFC3339), Event: event})
	if len(c.events) > c.kept {
		c.events = append([]Event(nil), c.events[len(c.events)-c.kept:]...)
	}
	c.notify()
}

// finish stores the run's state and marks the chat idle.
func (c *chat) finish(gen int, state agent.State) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen == c.gen {
		c.state = state
	}
	c.running = false
	c.cancel = nil
	c.notify()
}

func (c *chat) notify() {
	if c.wake != nil {
		close(c.wake)
	}
	c.wake = make(chan struct{})
}

// after returns the events past seq. A secret goes out once: the copy kept
// here forgets its value as soon as it is delivered.
func (c *chat) after(seq int) View {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := View{Events: []Event{}, Running: c.running, Seq: c.seq}
	if c.state.Pending != nil && !c.running {
		out.Pending = &agent.Approval{ID: c.state.Pending.ID, Confirm: c.state.Pending.Confirm}
	}
	for i := range c.events {
		if c.events[i].Seq <= seq {
			continue
		}
		out.Events = append(out.Events, copyEvent(c.events[i]))
		forgetSecret(&c.events[i])
	}
	return out
}

// wait blocks until there is something past seq, the run ends, or timeout.
func (c *chat) wait(ctx context.Context, seq int, timeout time.Duration) {
	c.mu.Lock()
	if c.seq > seq || !c.running {
		c.mu.Unlock()
		return
	}
	if c.wake == nil {
		c.wake = make(chan struct{})
	}
	wake := c.wake
	c.mu.Unlock()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-wake:
	case <-timer.C:
	case <-ctx.Done():
	}
}

func copyEvent(event Event) Event {
	if event.Element != nil {
		element := *event.Element
		event.Element = &element
	}
	return event
}

func forgetSecret(event *Event) {
	if event.Element != nil && event.Element.Type == "secret" && event.Element.Value != "" {
		element := *event.Element
		element.Value = ""
		event.Element = &element
	}
}
