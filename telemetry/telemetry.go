// Package telemetry reports product statistics of a NeoLabs app to NeoAnalytics.
//
// Every app embeds its manifest (neoanalytics.yaml) and creates one Client. The
// client:
//
//   - keeps a random installation id in the data directory, which the admin
//     can see and reset, and which is never tied to an account, an email
//     address or an IP address;
//   - sums counters in memory and sends them in one batch every ten minutes;
//   - sends snapshots (host bands plus whatever the app registers) hourly;
//   - records one-time lifecycle steps such as the first start and updates;
//   - counts API requests by feature group on the server, so web, native,
//     CLI and API usage are all covered;
//   - relays events from the app's own web and native clients, so browsers
//     never talk to NeoAnalytics and NeoLabs never sees a user's address;
//   - drops anything its manifest does not declare before it leaves the
//     server, and keeps the last payload so the app can show exactly what was
//     sent.
//
// Reporting is on unless ANALYTICS_ENABLED is false/0/off/no. A disabled
// client accepts every call and does nothing.
package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/telemetry/manifest"
)

// DefaultEndpoint is the NeoLabs NeoAnalytics ingest endpoint.
const DefaultEndpoint = "https://data.neo.eu.com/v1/ingest"

// Defaults of the reporting rhythm.
const (
	DefaultFlushInterval    = 10 * time.Minute
	DefaultSnapshotInterval = time.Hour
	stateFile               = "telemetry.json"
	maxPending              = 2000 // distinct counter keys kept while NeoAnalytics is unreachable
	maxCount                = 1_000_000
	sendTimeout             = 10 * time.Second
)

// Props are the properties of one event. Values must be allowed by the manifest.
type Props map[string]string

// Config configures a Client.
type Config struct {
	// Manifest is the app's neoanalytics.yaml. Required.
	Manifest []byte
	// Version is the running release, e.g. "0.2.2-beta.9".
	Version string
	// Channel is the release channel ("stable", "beta", "dev").
	Channel string
	// Key is the app's public NeoAnalytics write key.
	Key string
	// Endpoint defaults to DefaultEndpoint; NEOANALYTICS_ENDPOINT overrides it.
	Endpoint string
	// DataDir holds telemetry.json (installation id and steps already sent).
	DataDir string
	// Getenv reads ANALYTICS_ENABLED and NEOANALYTICS_ENDPOINT; nil means os.Getenv.
	Getenv func(string) string
	// HTTPClient sends the batches; nil means a client with a short timeout.
	HTTPClient *http.Client
	// Logger records send failures at debug level; nil discards them.
	Logger *slog.Logger
	// StartedAt sets the uptime band; zero means now.
	StartedAt time.Time
	// FlushInterval and SnapshotInterval override the defaults (tests).
	FlushInterval    time.Duration
	SnapshotInterval time.Duration
	// Now overrides the clock (tests).
	Now func() time.Time
}

// Event is one entry of a batch on the wire.
type Event struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Props Props  `json:"props,omitempty"`
	Count int64  `json:"count,omitempty"`
	// At is the start of the hour the event belongs to.
	At time.Time `json:"at"`
}

// Batch is one request body sent to NeoAnalytics.
type Batch struct {
	App      string    `json:"app"`
	Version  string    `json:"version"`
	Channel  string    `json:"channel,omitempty"`
	Install  string    `json:"install"`
	SentAt   time.Time `json:"sent_at"`
	Manifest string    `json:"manifest"`
	Events   []Event   `json:"events"`
}

type state struct {
	InstallID   string    `json:"install_id"`
	CreatedAt   time.Time `json:"created_at"`
	LastVersion string    `json:"last_version,omitempty"`
	Steps       []string  `json:"steps,omitempty"`
}

type counterKey struct {
	kind, name, props string
	hour              int64
}

// SnapshotFunc returns the current properties of a snapshot event, or ok=false
// to skip it this round.
type SnapshotFunc func(ctx context.Context) (Props, bool)

// Client reports one app's statistics. Its methods are safe for concurrent use
// and never block on the network.
type Client struct {
	cfg      Config
	man      *manifest.Manifest
	manHash  string
	enabled  bool
	endpoint string
	http     *http.Client
	log      *slog.Logger
	now      func() time.Time

	mu        sync.Mutex
	st        state
	counters  map[counterKey]int64
	pending   []Event // lifecycle steps and snapshots waiting for the next send
	snapshots map[string]SnapshotFunc
	dropped   map[string]int64
	lastBody  []byte
	lastSent  time.Time
	lastErr   string

	flushNow chan struct{}
}

// ErrNoManifest is returned by New when the manifest is missing or invalid.
var ErrNoManifest = errors.New("telemetry: manifest required")

// New creates a client. A manifest error is returned so tests catch it; the
// client is still usable (disabled) in that case.
func New(cfg Config) (*Client, error) {
	if cfg.Getenv == nil {
		cfg.Getenv = os.Getenv
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = DefaultFlushInterval
	}
	if cfg.SnapshotInterval <= 0 {
		cfg.SnapshotInterval = DefaultSnapshotInterval
	}
	if cfg.StartedAt.IsZero() {
		cfg.StartedAt = cfg.Now()
	}
	c := &Client{
		cfg:       cfg,
		now:       cfg.Now,
		counters:  map[counterKey]int64{},
		snapshots: map[string]SnapshotFunc{},
		dropped:   map[string]int64{},
		flushNow:  make(chan struct{}, 1),
		log:       cfg.Logger,
	}
	if c.log == nil {
		c.log = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	if len(cfg.Manifest) == 0 {
		return c, ErrNoManifest
	}
	m, err := manifest.Parse(cfg.Manifest)
	if err != nil {
		return c, err
	}
	c.man = m
	c.manHash = manifest.Hash(cfg.Manifest)
	c.enabled = Enabled(cfg.Getenv)
	c.endpoint = strings.TrimSpace(cfg.Getenv("NEOANALYTICS_ENDPOINT"))
	if c.endpoint == "" {
		c.endpoint = cfg.Endpoint
	}
	if c.endpoint == "" {
		c.endpoint = DefaultEndpoint
	}
	if c.enabled && c.endpoint == DefaultEndpoint && !releaseBuild(cfg.Version) {
		// Tests and local builds never report to the real service; they can
		// still point a client at their own endpoint.
		c.enabled = false
	}
	c.http = cfg.HTTPClient
	if c.http == nil {
		c.http = &http.Client{Timeout: sendTimeout}
	}
	if c.enabled {
		if err := c.loadState(); err != nil {
			c.log.Debug("telemetry: state", "err", err)
		}
	}
	c.snapshots[manifest.EventHost] = c.hostSnapshot
	return c, nil
}

// releaseBuild reports whether a binary may report to the real service: a
// release version, and not code running under `go test`.
func releaseBuild(version string) bool {
	if testing.Testing() {
		return false
	}
	v := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(version), "v"))
	if v == "" || v == "dev" || v == "unknown" || v == "0.0.0" || strings.Contains(v, "dev") || strings.Contains(v, "dirty") {
		return false
	}
	return manifest.ValidVersion(v)
}

// Enabled reads ANALYTICS_ENABLED: reporting is on unless it is false/0/off/no.
func Enabled(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	switch strings.ToLower(strings.TrimSpace(getenv("ANALYTICS_ENABLED"))) {
	case "false", "0", "off", "no":
		return false
	}
	return true
}

// Enabled reports whether this client sends anything.
func (c *Client) Enabled() bool { return c != nil && c.enabled }

// Manifest is the parsed manifest (nil when it failed to parse).
func (c *Client) Manifest() *manifest.Manifest {
	if c == nil {
		return nil
	}
	return c.man
}

// App is the manifest's app slug.
func (c *Client) App() string {
	if c == nil || c.man == nil {
		return ""
	}
	return c.man.App
}

// InstallID is the current installation id ("" when disabled).
func (c *Client) InstallID() string {
	if !c.Enabled() {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.InstallID
}

// ResetInstallID replaces the installation id with a new random one. NeoAnalytics
// then counts this server as a new installation.
func (c *Client) ResetInstallID() (string, error) {
	if !c.Enabled() {
		return "", nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	id, err := newInstallID()
	if err != nil {
		return "", err
	}
	c.st.InstallID = id
	c.st.CreatedAt = c.now().UTC()
	c.st.Steps = nil
	return id, c.saveStateLocked()
}

// Count adds n to a counter event.
func (c *Client) Count(name string, props Props, n int64) {
	c.record(manifest.KindCounter, name, props, n, false)
}

// Error counts one occurrence of an error class.
func (c *Client) Error(name, class string) {
	c.record(manifest.KindError, name, Props{"class": class}, 1, false)
}

// Step records a lifecycle step. Each step is sent once per installation.
func (c *Client) Step(name, step string) {
	if !c.Enabled() {
		return
	}
	if err := c.man.Check(manifest.KindLifecycle, name, Props{"step": step}, false); err != nil {
		c.drop(name, err)
		return
	}
	key := name + ":" + step
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.st.Steps {
		if s == key {
			return
		}
	}
	c.st.Steps = append(c.st.Steps, key)
	_ = c.saveStateLocked()
	c.pending = append(c.pending, Event{Kind: manifest.KindLifecycle, Name: name, Props: Props{"step": step}, Count: 1, At: c.hour()})
}

// Snapshot registers a function that reports a snapshot event every hour. A
// later registration under the same name replaces the earlier one.
func (c *Client) Snapshot(name string, fn SnapshotFunc) {
	if c == nil || fn == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snapshots[name] = fn
}

func (c *Client) record(kind, name string, props Props, n int64, fromClient bool) bool {
	if !c.Enabled() || n <= 0 {
		return false
	}
	if err := c.man.Check(kind, name, props, fromClient); err != nil {
		c.drop(name, err)
		return false
	}
	if n > maxCount {
		n = maxCount
	}
	k := counterKey{kind: kind, name: name, props: encodeProps(props), hour: c.hour().Unix()}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.counters[k]; !ok && len(c.counters) >= maxPending {
		c.dropped[name+": buffer full"]++
		return false
	}
	c.counters[k] += n
	if c.counters[k] > maxCount {
		c.counters[k] = maxCount
	}
	return true
}

func (c *Client) drop(name string, err error) {
	c.mu.Lock()
	c.dropped[name+": "+err.Error()]++
	c.mu.Unlock()
	c.log.Debug("telemetry: dropped event", "event", name, "err", err)
}

func (c *Client) hour() time.Time { return c.now().UTC().Truncate(time.Hour) }

// Start sends the install lifecycle and the first snapshot now, then flushes
// counters every FlushInterval and snapshots every SnapshotInterval until ctx
// ends, with one last flush on the way out.
func (c *Client) Start(ctx context.Context) {
	if !c.Enabled() {
		return
	}
	c.lifecycleOnStart()
	go func() {
		c.collectSnapshots(ctx)
		c.flush(ctx)
		flush := time.NewTicker(c.cfg.FlushInterval)
		snap := time.NewTicker(c.cfg.SnapshotInterval)
		defer flush.Stop()
		defer snap.Stop()
		for {
			select {
			case <-ctx.Done():
				final, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				c.flush(final)
				cancel()
				return
			case <-flush.C:
				c.flush(ctx)
			case <-c.flushNow:
				c.flush(ctx)
			case <-snap.C:
				c.collectSnapshots(ctx)
				c.flush(ctx)
			}
		}
	}()
}

// Flush asks the running loop to send now (tests and shutdown hooks).
func (c *Client) Flush() {
	if !c.Enabled() {
		return
	}
	select {
	case c.flushNow <- struct{}{}:
	default:
	}
}

func (c *Client) lifecycleOnStart() {
	c.mu.Lock()
	last := c.st.LastVersion
	c.st.LastVersion = c.cfg.Version
	_ = c.saveStateLocked()
	c.mu.Unlock()
	c.Step(manifest.EventInstall, "first_start")
	if last != "" && last != c.cfg.Version {
		// "updated" is per version, so it is queued directly instead of through
		// the once-per-installation step bookkeeping.
		c.mu.Lock()
		c.pending = append(c.pending, Event{Kind: manifest.KindLifecycle, Name: manifest.EventInstall, Props: Props{"step": "updated"}, Count: 1, At: c.hour()})
		c.mu.Unlock()
	}
}

func (c *Client) collectSnapshots(ctx context.Context) {
	c.mu.Lock()
	fns := make(map[string]SnapshotFunc, len(c.snapshots))
	for k, v := range c.snapshots {
		fns[k] = v
	}
	c.mu.Unlock()
	names := make([]string, 0, len(fns))
	for k := range fns {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		props, ok := safeSnapshot(ctx, fns[name])
		if !ok {
			continue
		}
		if err := c.man.Check(manifest.KindSnapshot, name, props, false); err != nil {
			c.drop(name, err)
			continue
		}
		c.mu.Lock()
		c.pending = append(c.pending, Event{Kind: manifest.KindSnapshot, Name: name, Props: props, Count: 1, At: c.hour()})
		c.mu.Unlock()
	}
}

func safeSnapshot(ctx context.Context, fn SnapshotFunc) (p Props, ok bool) {
	defer func() {
		if recover() != nil {
			p, ok = nil, false
		}
	}()
	return fn(ctx)
}

// flush sends everything collected so far. Counters that fail to send are
// merged back and retried with the next batch.
func (c *Client) flush(ctx context.Context) {
	c.mu.Lock()
	if len(c.counters) == 0 && len(c.pending) == 0 {
		c.mu.Unlock()
		return
	}
	counters := c.counters
	pending := c.pending
	c.counters = map[counterKey]int64{}
	c.pending = nil
	batch := Batch{
		App:      c.man.App,
		Version:  c.cfg.Version,
		Channel:  c.cfg.Channel,
		Install:  c.st.InstallID,
		SentAt:   c.now().UTC(),
		Manifest: c.manHash,
		Events:   make([]Event, 0, len(counters)+len(pending)),
	}
	c.mu.Unlock()

	batch.Events = append(batch.Events, pending...)
	keys := make([]counterKey, 0, len(counters))
	for k := range counters {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].hour != keys[j].hour {
			return keys[i].hour < keys[j].hour
		}
		if keys[i].name != keys[j].name {
			return keys[i].name < keys[j].name
		}
		return keys[i].props < keys[j].props
	})
	for _, k := range keys {
		batch.Events = append(batch.Events, Event{Kind: k.kind, Name: k.name, Props: decodeProps(k.props), Count: counters[k], At: time.Unix(k.hour, 0).UTC()})
	}
	body, err := json.Marshal(batch)
	if err == nil {
		err = c.send(ctx, body)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if body != nil {
		c.lastBody = body
	}
	if err != nil {
		c.lastErr = err.Error()
		c.log.Debug("telemetry: send failed", "err", err)
		cutoff := c.hour().Add(-24 * time.Hour).Unix()
		for k, v := range counters {
			if k.hour < cutoff {
				continue
			}
			if _, ok := c.counters[k]; !ok && len(c.counters) >= maxPending {
				continue
			}
			c.counters[k] += v
		}
		// Lifecycle steps are worth retrying; stale snapshots are not.
		for _, e := range pending {
			if e.Kind == manifest.KindLifecycle {
				c.pending = append(c.pending, e)
			}
		}
		return
	}
	c.lastErr = ""
	c.lastSent = c.now().UTC()
}

func (c *Client) send(ctx context.Context, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.Key)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("neoanalytics answered %d", resp.StatusCode)
	}
	return nil
}

// Status is what the app shows on its "what is sent" page.
type Status struct {
	Enabled     bool               `json:"enabled"`
	App         string             `json:"app"`
	Endpoint    string             `json:"endpoint"`
	InstallID   string             `json:"install_id"`
	CreatedAt   *time.Time         `json:"install_created_at,omitempty"`
	LastSentAt  *time.Time         `json:"last_sent_at,omitempty"`
	LastError   string             `json:"last_error,omitempty"`
	LastPayload json.RawMessage    `json:"last_payload,omitempty"`
	Dropped     map[string]int64   `json:"dropped,omitempty"`
	Manifest    *manifest.Manifest `json:"manifest,omitempty"`
}

// Status reports the client's state for the app's settings page.
func (c *Client) Status() Status {
	if c == nil {
		return Status{}
	}
	s := Status{Enabled: c.Enabled(), App: c.App(), Manifest: c.man}
	if !s.Enabled {
		return s
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s.Endpoint = c.endpoint
	s.InstallID = c.st.InstallID
	if !c.st.CreatedAt.IsZero() {
		t := c.st.CreatedAt
		s.CreatedAt = &t
	}
	if !c.lastSent.IsZero() {
		t := c.lastSent
		s.LastSentAt = &t
	}
	s.LastError = c.lastErr
	if len(c.lastBody) > 0 {
		s.LastPayload = append(json.RawMessage(nil), c.lastBody...)
	}
	if len(c.dropped) > 0 {
		s.Dropped = make(map[string]int64, len(c.dropped))
		for k, v := range c.dropped {
			s.Dropped[k] = v
		}
	}
	return s
}

func (c *Client) loadState() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg.DataDir != "" {
		raw, err := os.ReadFile(filepath.Join(c.cfg.DataDir, stateFile))
		if err == nil {
			_ = json.Unmarshal(raw, &c.st)
		}
	}
	if !validInstallID(c.st.InstallID) {
		id, err := newInstallID()
		if err != nil {
			return err
		}
		c.st = state{InstallID: id, CreatedAt: c.now().UTC()}
	}
	return c.saveStateLocked()
}

func (c *Client) saveStateLocked() error {
	if c.cfg.DataDir == "" {
		return nil
	}
	raw, err := json.MarshalIndent(c.st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.cfg.DataDir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(c.cfg.DataDir, stateFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

var idEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

func newInstallID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.ToLower(idEncoding.EncodeToString(b)), nil
}

func validInstallID(id string) bool {
	if len(id) != 26 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z') && !(r >= '2' && r <= '7') {
			return false
		}
	}
	return true
}

// ValidInstallID reports whether id has the shape New generates.
func ValidInstallID(id string) bool { return validInstallID(id) }

func encodeProps(p Props) string {
	if len(p) == 0 {
		return ""
	}
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('\x1f')
		}
		b.WriteString(k)
		b.WriteByte('\x1e')
		b.WriteString(p[k])
	}
	return b.String()
}

func decodeProps(s string) Props {
	if s == "" {
		return nil
	}
	p := Props{}
	for _, kv := range strings.Split(s, "\x1f") {
		k, v, _ := strings.Cut(kv, "\x1e")
		p[k] = v
	}
	return p
}

type discard struct{}

func (discard) Write(b []byte) (int, error) { return len(b), nil }
