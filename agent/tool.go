// Package agent is a small, app-agnostic agent loop for in-product
// assistants: the model calls tools, read tools run at once, tools that change
// something wait for the user's OK, and tools can hand the client typed UI
// elements (tables, charts, forms) next to the data the model sees.
//
// Tools are grouped into topics. Only the always-on tools and the topics the
// conversation has opened are sent to the model, so weaker models see a short,
// relevant tool list; the model opens more with the built-in open_topic tool.
package agent

import (
	"context"
	"sort"
	"strings"
)

// Tool is one action the assistant can take.
type Tool struct {
	// Name is the function name the model calls (snake_case).
	Name string
	// Description tells the model when to use it; keep it to a sentence or two.
	Description string
	// Topic groups the tool; empty means it is always offered.
	Topic string
	// Params is the JSON schema of the arguments (an "object" schema).
	Params map[string]any
	// Write marks a tool that changes something: it runs only after the user
	// approves the exact arguments.
	Write bool
	// Label is the short progress text shown while it runs ("Reading your keys").
	Label string
	// Run does the work. args are validated and repaired against Params.
	Run func(ctx context.Context, args map[string]any) (Result, error)
	// Confirm describes a Write call for the approval card; nil shows the raw
	// arguments.
	Confirm func(args map[string]any) Confirm
}

// Result is what a tool returns.
type Result struct {
	// Data is what the model reads; keep it compact. Never put secrets here.
	Data any
	// UI elements go only to the client (they may carry secrets, such as a new
	// key shown once).
	UI []Element
	// Summary is a short line for the step list ("3 keys").
	Summary string
}

// Confirm is the approval card for a Write call.
type Confirm struct {
	Title string `json:"title"`
	Rows  []Row  `json:"rows,omitempty"`
	// Danger marks deletions and other changes that cannot be undone.
	Danger bool `json:"danger,omitempty"`
}

// Row is one label/value line.
type Row struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Topic is a group of tools the model can open.
type Topic struct {
	Name string
	// Summary tells the model what the topic covers.
	Summary string
	// Keywords preselect the topic from the user's message (lower case).
	Keywords []string
}

// Registry holds the tools and topics of one app.
type Registry struct {
	topics []Topic
	tools  []*Tool
	byName map[string]*Tool
}

// NewRegistry is an empty registry.
func NewRegistry() *Registry { return &Registry{byName: map[string]*Tool{}} }

// AddTopic registers a topic; tools name it in Tool.Topic.
func (r *Registry) AddTopic(topic Topic) { r.topics = append(r.topics, topic) }

// Add registers tools. A later tool with the same name replaces the earlier.
func (r *Registry) Add(tools ...Tool) {
	for i := range tools {
		tool := tools[i]
		if existing, ok := r.byName[tool.Name]; ok {
			*existing = tool
			continue
		}
		r.tools = append(r.tools, &tool)
		r.byName[tool.Name] = &tool
	}
}

// Tool finds a tool by name.
func (r *Registry) Tool(name string) (*Tool, bool) {
	tool, ok := r.byName[name]
	return tool, ok
}

// Tools lists the registered tools in the order they were added.
func (r *Registry) Tools() []*Tool { return append([]*Tool(nil), r.tools...) }

// Topics lists the registered topics.
func (r *Registry) Topics() []Topic { return append([]Topic(nil), r.topics...) }

func (r *Registry) hasTopic(name string) bool {
	for _, topic := range r.topics {
		if topic.Name == name {
			return true
		}
	}
	return false
}

// Guess returns the topics whose keywords appear in text.
func (r *Registry) Guess(text string) []string {
	lower := strings.ToLower(text)
	var out []string
	for _, topic := range r.topics {
		for _, word := range topic.Keywords {
			if word != "" && strings.Contains(lower, word) {
				out = append(out, topic.Name)
				break
			}
		}
	}
	return out
}

// offered is the always-on tools plus those of the open topics, sorted by name
// so the request (and any prompt cache) is stable.
func (r *Registry) offered(open []string) []*Tool {
	openSet := map[string]bool{}
	for _, name := range open {
		openSet[name] = true
	}
	var out []*Tool
	for _, tool := range r.tools {
		if tool.Topic == "" || openSet[tool.Topic] {
			out = append(out, tool)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}
