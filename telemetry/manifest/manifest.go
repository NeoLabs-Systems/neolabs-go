// Package manifest reads and enforces a NeoAnalytics app manifest: the list of
// events an app may send, the values each property may take, and the panels
// NeoAnalytics draws from them.
//
// The manifest is the contract between an app and NeoAnalytics. The app's telemetry
// client drops anything the manifest does not declare before it leaves the
// server, and NeoAnalytics rejects it again on arrival, so a report can only ever
// carry values someone wrote down and reviewed.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Event kinds.
const (
	// KindCounter is a number of things that happened, summed over time.
	KindCounter = "counter"
	// KindSnapshot is the current state of an installation; NeoAnalytics keeps the
	// latest one per installation and day.
	KindSnapshot = "snapshot"
	// KindLifecycle is a one-time step of an installation (onboarding funnel).
	KindLifecycle = "lifecycle"
	// KindError is a counted error class, never an error message.
	KindError = "error"
)

// Property value types besides an explicit list of allowed values.
const (
	// TypeBand is a coarse range such as "1-10", "64-128", "100+", "0" or
	// "unknown", never an exact count.
	TypeBand = "band"
	// TypeBool is "true" or "false".
	TypeBool = "bool"
	// TypeSlug is a short lowercase identifier ([a-z0-9][a-z0-9._-]{0,39}), for
	// public names such as a provider or a model family.
	TypeSlug = "slug"
	// TypeVersion is a release version such as "1.2.3" or "0.2.2-beta.9".
	TypeVersion = "version"
)

// Event sources.
const (
	// SourceServer events are only accepted from the app's own server.
	SourceServer = "server"
	// SourceClient events may also come from the app's web or native client
	// through the server's relay.
	SourceClient = "client"
)

// Chart types of a panel.
const (
	ChartLine   = "line"
	ChartBar    = "bar"
	ChartShare  = "share"
	ChartNumber = "number"
	ChartFunnel = "funnel"
)

// Prop is one property of an event: either a closed list of values or a type.
type Prop struct {
	Type   string   `yaml:"type,omitempty" json:"type,omitempty"`
	Values []string `yaml:"values,omitempty" json:"values,omitempty"`
	Label  string   `yaml:"label,omitempty" json:"label,omitempty"`
}

// UnmarshalYAML accepts the short forms `prop: band` and `prop: [a, b]` as well
// as the long form with type, values and label.
func (p *Prop) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		p.Type = n.Value
		return nil
	case yaml.SequenceNode:
		return n.Decode(&p.Values)
	}
	type plain Prop
	return n.Decode((*plain)(p))
}

// Event is one declared event.
type Event struct {
	Kind        string          `yaml:"kind" json:"kind"`
	Label       string          `yaml:"label,omitempty" json:"label,omitempty"`
	Description string          `yaml:"description,omitempty" json:"description,omitempty"`
	Source      string          `yaml:"source,omitempty" json:"source,omitempty"`
	Unit        string          `yaml:"unit,omitempty" json:"unit,omitempty"`
	Props       map[string]Prop `yaml:"props,omitempty" json:"props,omitempty"`
	// Steps are the ordered steps of a lifecycle event.
	Steps []string `yaml:"steps,omitempty" json:"steps,omitempty"`
	// Classes are the allowed classes of an error event.
	Classes []string `yaml:"classes,omitempty" json:"classes,omitempty"`
}

// Panel is one chart on the app's page in NeoAnalytics.
type Panel struct {
	Title string `yaml:"title" json:"title"`
	Event string `yaml:"event" json:"event"`
	Chart string `yaml:"chart" json:"chart"`
	// By splits the series by one property (or "version").
	By string `yaml:"by,omitempty" json:"by,omitempty"`
	// Where narrows the panel to events whose properties match.
	Where map[string]string `yaml:"where,omitempty" json:"where,omitempty"`
	Hint  string            `yaml:"hint,omitempty" json:"hint,omitempty"`
	Wide  bool              `yaml:"wide,omitempty" json:"wide,omitempty"`
}

// Section groups panels under a heading.
type Section struct {
	Title  string  `yaml:"title" json:"title"`
	Panels []Panel `yaml:"panels" json:"panels"`
}

// Manifest is one app's telemetry contract.
type Manifest struct {
	App         string           `yaml:"app" json:"app"`
	Name        string           `yaml:"name" json:"name"`
	Description string           `yaml:"description,omitempty" json:"description,omitempty"`
	Features    []string         `yaml:"features,omitempty" json:"features,omitempty"`
	Events      map[string]Event `yaml:"events" json:"events"`
	Sections    []Section        `yaml:"sections,omitempty" json:"sections,omitempty"`
}

var (
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	slugPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)
	bandPattern    = regexp.MustCompile(`^(unknown|\d+(\.\d+)?|\d+(\.\d+)?-\d+(\.\d+)?|<\d+(\.\d+)?[a-z]*|\d+(\.\d+)?[a-z]*-\d+(\.\d+)?[a-z]*|\d+(\.\d+)?[a-z]*\+)$`)
	versionPattern = regexp.MustCompile(`^v?\d+\.\d+\.\d+([.+-][0-9A-Za-z.+-]{1,40})?$`)
	valuePattern   = regexp.MustCompile(`^[A-Za-z0-9<][A-Za-z0-9 ._:+/<>-]{0,47}$`)
)

// Parse reads and validates a manifest.
func Parse(raw []byte) (*Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	m.addBuiltins()
	return &m, nil
}

// Hash is the content hash NeoAnalytics stores a manifest under.
func Hash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (m *Manifest) validate() error {
	if !slugPattern.MatchString(m.App) {
		return fmt.Errorf("manifest: app %q must be a lowercase slug", m.App)
	}
	if strings.TrimSpace(m.Name) == "" {
		m.Name = m.App
	}
	for _, f := range m.Features {
		if !slugPattern.MatchString(f) {
			return fmt.Errorf("manifest: feature %q must be a lowercase slug", f)
		}
	}
	for name, e := range m.Events {
		if !namePattern.MatchString(name) {
			return fmt.Errorf("manifest: event %q must be snake_case", name)
		}
		if _, ok := builtins[name]; ok {
			return fmt.Errorf("manifest: event %q is built in", name)
		}
		switch e.Kind {
		case KindCounter, KindSnapshot:
		case KindLifecycle:
			if len(e.Steps) == 0 {
				return fmt.Errorf("manifest: lifecycle event %q needs steps", name)
			}
			for _, s := range e.Steps {
				if !namePattern.MatchString(s) {
					return fmt.Errorf("manifest: step %q of %q must be snake_case", s, name)
				}
			}
		case KindError:
			if len(e.Classes) == 0 {
				return fmt.Errorf("manifest: error event %q needs classes", name)
			}
			for _, c := range e.Classes {
				if !slugPattern.MatchString(c) {
					return fmt.Errorf("manifest: class %q of %q must be a slug", c, name)
				}
			}
		default:
			return fmt.Errorf("manifest: event %q has unknown kind %q", name, e.Kind)
		}
		switch e.Source {
		case "":
			e.Source = SourceServer
		case SourceServer, SourceClient:
		default:
			return fmt.Errorf("manifest: event %q has unknown source %q", name, e.Source)
		}
		if len(e.Props) > 6 {
			return fmt.Errorf("manifest: event %q has more than 6 properties", name)
		}
		for pname, p := range e.Props {
			if !namePattern.MatchString(pname) || pname == "version" {
				return fmt.Errorf("manifest: property %q of %q is not allowed", pname, name)
			}
			if len(p.Values) == 0 {
				switch p.Type {
				case TypeBand, TypeBool, TypeSlug, TypeVersion:
				default:
					return fmt.Errorf("manifest: property %q of %q needs values or a type", pname, name)
				}
			} else {
				if p.Type != "" {
					return fmt.Errorf("manifest: property %q of %q has both values and a type", pname, name)
				}
				for _, v := range p.Values {
					if !valuePattern.MatchString(v) {
						return fmt.Errorf("manifest: value %q of %s.%s is not allowed", v, name, pname)
					}
				}
			}
		}
		m.Events[name] = e
	}
	for _, s := range m.Sections {
		for _, p := range s.Panels {
			switch p.Chart {
			case ChartLine, ChartBar, ChartShare, ChartNumber, ChartFunnel:
			default:
				return fmt.Errorf("manifest: panel %q has unknown chart %q", p.Title, p.Chart)
			}
			e, ok := m.Events[p.Event]
			if !ok {
				if _, ok := builtins[p.Event]; !ok {
					return fmt.Errorf("manifest: panel %q shows unknown event %q", p.Title, p.Event)
				}
				e = builtins[p.Event]
			}
			if p.By != "" && p.By != "version" && p.By != "step" && p.By != "class" {
				if _, ok := e.Props[p.By]; !ok {
					return fmt.Errorf("manifest: panel %q splits by unknown property %q", p.Title, p.By)
				}
			}
		}
	}
	if m.Events == nil {
		m.Events = map[string]Event{}
	}
	return nil
}

// Built-in events every app reports without declaring them.
const (
	// EventHost is the hourly host snapshot.
	EventHost = "host"
	// EventInstall is the installation lifecycle.
	EventInstall = "install"
	// EventAPI counts API requests by feature group, operation and outcome.
	EventAPI = "api_requests"
	// EventWebView counts page views of the landing site and the web app.
	EventWebView = "web_views"
	// EventWebLoad counts page loads by load time band.
	EventWebLoad = "web_load"
	// EventClientErrors counts uncaught errors in web or native clients.
	EventClientErrors = "client_errors"
	// EventClientActive counts minutes a client was visible and in use.
	EventClientActive = "client_active"
)

var builtins = map[string]Event{
	EventHost: {Kind: KindSnapshot, Label: "Host", Source: SourceServer, Props: map[string]Prop{
		"os":        {Values: []string{"darwin", "linux", "win32", "freebsd", "openbsd", "unknown"}},
		"arch":      {Values: []string{"x64", "arm64", "arm", "ia32", "unknown"}},
		"cpu_cores": {Type: TypeBand}, "ram_gib": {Type: TypeBand},
		"memory_used": {Type: TypeBand}, "process_mib": {Type: TypeBand},
	}},
	EventInstall: {Kind: KindLifecycle, Label: "Installation", Source: SourceServer, Steps: []string{"first_start", "updated"}},
	EventAPI: {Kind: KindCounter, Label: "API requests", Source: SourceServer, Props: map[string]Prop{
		"feature":   {Type: TypeSlug},
		"operation": {Values: []string{"read", "write"}},
		"outcome":   {Values: []string{"ok", "client_error", "server_error"}},
		"client":    {Values: []string{"web", "native", "api"}},
	}},
	EventWebView: {Kind: KindCounter, Label: "Page views", Source: SourceClient, Props: map[string]Prop{
		"page": {Values: []string{"landing", "app"}},
	}},
	EventWebLoad: {Kind: KindCounter, Label: "Page load time", Source: SourceClient, Props: map[string]Prop{
		"duration": {Values: []string{"<1s", "1-3s", "3-10s", "10s+"}},
	}},
	EventClientErrors: {Kind: KindCounter, Label: "Client errors", Source: SourceClient, Props: map[string]Prop{
		"client": {Values: []string{"web", "android", "ios", "macos", "windows", "linux"}},
	}},
	EventClientActive: {Kind: KindCounter, Label: "Active client minutes", Source: SourceClient, Unit: "minutes", Props: map[string]Prop{
		"client": {Values: []string{"web", "android", "ios", "macos", "windows", "linux"}},
	}},
}

func (m *Manifest) addBuiltins() {
	for name, e := range builtins {
		m.Events[name] = e
	}
	if len(m.Features) > 0 {
		api := m.Events[EventAPI]
		props := map[string]Prop{}
		for k, v := range api.Props {
			props[k] = v
		}
		props["feature"] = Prop{Values: append([]string(nil), m.Features...)}
		api.Props = props
		m.Events[EventAPI] = api
	}
}

// Builtin reports whether name is a built-in event.
func Builtin(name string) bool {
	_, ok := builtins[name]
	return ok
}

// Errors returned by Check.
var (
	ErrUnknownEvent = errors.New("unknown event")
	ErrWrongKind    = errors.New("wrong kind")
	ErrWrongSource  = errors.New("not allowed from this source")
	ErrBadProps     = errors.New("property not allowed")
)

// Check validates one event against the manifest. fromClient marks events that
// arrived through the client relay, which may only carry client events.
func (m *Manifest) Check(kind, name string, props map[string]string, fromClient bool) error {
	e, ok := m.Events[name]
	if !ok {
		return ErrUnknownEvent
	}
	if e.Kind != kind {
		return ErrWrongKind
	}
	if fromClient && e.Source != SourceClient {
		return ErrWrongSource
	}
	switch kind {
	case KindLifecycle:
		if len(props) != 1 || !contains(e.Steps, props["step"]) {
			return ErrBadProps
		}
		return nil
	case KindError:
		if len(props) != 1 || !contains(e.Classes, props["class"]) {
			return ErrBadProps
		}
		return nil
	}
	for k, v := range props {
		p, ok := e.Props[k]
		if !ok || !p.Allows(v) {
			return fmt.Errorf("%w: %s", ErrBadProps, k)
		}
	}
	return nil
}

// Allows reports whether v is a valid value of the property.
func (p Prop) Allows(v string) bool {
	if len(p.Values) > 0 {
		return contains(p.Values, v)
	}
	switch p.Type {
	case TypeBand:
		return bandPattern.MatchString(v)
	case TypeBool:
		return v == "true" || v == "false"
	case TypeSlug:
		return slugPattern.MatchString(v)
	case TypeVersion:
		return versionPattern.MatchString(v)
	}
	return false
}

// ValidVersion reports whether v looks like a release version.
func ValidVersion(v string) bool { return versionPattern.MatchString(v) }

// ValidSlug reports whether v is a lowercase slug.
func ValidSlug(v string) bool { return slugPattern.MatchString(v) }

// EventNames lists the declared and built-in events in stable order.
func (m *Manifest) EventNames() []string {
	out := make([]string, 0, len(m.Events))
	for k := range m.Events {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
