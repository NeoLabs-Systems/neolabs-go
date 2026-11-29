package telemetry

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/telemetry/manifest"
)

const testManifest = `
app: demo
name: Demo
features: [files, shares]
events:
  uploads:
    kind: counter
    label: Uploads
    props:
      size: band
      kind: [photo, document, other]
  storage:
    kind: snapshot
    props:
      used: band
  onboarding:
    kind: lifecycle
    steps: [admin_created, first_upload]
  sync_errors:
    kind: error
    classes: [timeout, conflict]
  theme_switch:
    kind: counter
    source: client
    props:
      theme: [light, dark]
sections:
  - title: Usage
    panels:
      - {title: Uploads, event: uploads, chart: line, by: kind}
`

type sink struct {
	mu      sync.Mutex
	batches []Batch
	auth    []string
	status  int
}

func (s *sink) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b Batch
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Errorf("bad batch: %v", err)
		}
		s.mu.Lock()
		s.batches = append(s.batches, b)
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		code := s.status
		s.mu.Unlock()
		if code == 0 {
			code = http.StatusAccepted
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestClient(t *testing.T, endpoint string, env map[string]string) *Client {
	t.Helper()
	c, err := New(Config{
		Manifest: []byte(testManifest),
		Version:  "1.2.3",
		Channel:  "beta",
		Key:      "pub-key",
		Endpoint: endpoint,
		DataDir:  t.TempDir(),
		Getenv:   func(k string) string { return env[k] },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestManifestRejectsUndeclared(t *testing.T) {
	m, err := manifest.Parse([]byte(testManifest))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		kind, name string
		props      map[string]string
		client     bool
		ok         bool
	}{
		{"counter", "uploads", map[string]string{"size": "1-10", "kind": "photo"}, false, true},
		{"counter", "uploads", map[string]string{"size": "12", "kind": "photo"}, false, true},
		{"counter", "uploads", map[string]string{"size": "my secret file.txt"}, false, false},
		{"counter", "uploads", map[string]string{"kind": "video"}, false, false},
		{"counter", "uploads", map[string]string{"path": "/x"}, false, false},
		{"counter", "nope", nil, false, false},
		{"snapshot", "uploads", nil, false, false},
		{"counter", "uploads", nil, true, false},
		{"counter", "theme_switch", map[string]string{"theme": "dark"}, true, true},
		{"lifecycle", "onboarding", map[string]string{"step": "first_upload"}, false, true},
		{"lifecycle", "onboarding", map[string]string{"step": "other"}, false, false},
		{"error", "sync_errors", map[string]string{"class": "timeout"}, false, true},
		{"counter", "api_requests", map[string]string{"feature": "files", "operation": "read", "outcome": "ok", "client": "web"}, false, true},
		{"counter", "api_requests", map[string]string{"feature": "admin"}, false, false},
		{"counter", "web_views", map[string]string{"page": "app"}, true, true},
	}
	for _, tc := range cases {
		err := m.Check(tc.kind, tc.name, tc.props, tc.client)
		if (err == nil) != tc.ok {
			t.Errorf("Check(%s %s %v client=%v) = %v, want ok=%v", tc.kind, tc.name, tc.props, tc.client, err, tc.ok)
		}
	}
}

func TestManifestValidation(t *testing.T) {
	bad := []string{
		"app: Demo\nevents: {}",
		"app: demo\nevents:\n  x:\n    kind: gauge",
		"app: demo\nevents:\n  x:\n    kind: counter\n    props:\n      p: freetext",
		"app: demo\nevents:\n  host:\n    kind: counter",
		"app: demo\nevents:\n  x:\n    kind: lifecycle",
		"app: demo\nevents:\n  x: {kind: counter}\nsections:\n  - title: s\n    panels:\n      - {title: p, event: y, chart: line}",
		"app: demo\nevents:\n  x: {kind: counter}\nsections:\n  - title: s\n    panels:\n      - {title: p, event: x, chart: line, by: nope}",
	}
	for _, raw := range bad {
		if _, err := manifest.Parse([]byte(raw)); err == nil {
			t.Errorf("Parse accepted %q", raw)
		}
	}
}

func TestBands(t *testing.T) {
	cases := map[string]string{
		Band(0, 1, 10, 100):                   "0",
		Band(5, 1, 10, 100):                   "1-10",
		Band(100, 1, 10, 100):                 "100+",
		Band(3, 5, 10):                        "<5",
		CountBand(7):                          "5-10",
		Pow2Band(12):                          "8-16",
		Pow2Band(0):                           "unknown",
		DurationBand(1500 * time.Millisecond): "1-3s",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("band = %q, want %q", got, want)
		}
	}
	p := manifest.Prop{Type: manifest.TypeBand}
	for _, v := range []string{"0", "1-10", "100+", "<5", "8-16", "unknown", "<1s", "1-3s", "120s+"} {
		if !p.Allows(v) {
			t.Errorf("band %q not allowed", v)
		}
	}
}

func TestFlushSendsBatch(t *testing.T) {
	s := &sink{}
	srv := s.server(t)
	c := newTestClient(t, srv.URL, nil)
	c.lifecycleOnStart()
	c.Count("uploads", Props{"size": "1-10", "kind": "photo"}, 2)
	c.Count("uploads", Props{"kind": "photo", "size": "1-10"}, 3)
	c.Count("uploads", Props{"kind": "secret"}, 1) // dropped
	c.Error("sync_errors", "timeout")
	c.Step("onboarding", "admin_created")
	c.Step("onboarding", "admin_created") // once only
	c.Snapshot("storage", func(context.Context) (Props, bool) { return Props{"used": SizeBand(3 << 30)}, true })
	c.collectSnapshots(context.Background())
	c.flush(context.Background())

	if len(s.batches) != 1 {
		t.Fatalf("batches = %d", len(s.batches))
	}
	b := s.batches[0]
	if b.App != "demo" || b.Version != "1.2.3" || !ValidInstallID(b.Install) || b.Manifest == "" {
		t.Fatalf("batch header = %+v", b)
	}
	if s.auth[0] != "Bearer pub-key" {
		t.Fatalf("auth = %q", s.auth[0])
	}
	got := map[string]int64{}
	for _, e := range b.Events {
		got[e.Kind+":"+e.Name] += e.Count
	}
	want := map[string]int64{
		"counter:uploads": 5, "error:sync_errors": 1, "lifecycle:onboarding": 1,
		"lifecycle:install": 1, "snapshot:storage": 1, "snapshot:host": 1,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d (all %v)", k, got[k], v, got)
		}
	}
	st := c.Status()
	if len(st.LastPayload) == 0 || st.LastSentAt == nil || st.Dropped["uploads: property not allowed: kind"] != 1 {
		t.Fatalf("status = %+v", st)
	}
}

func TestFailedSendIsRetried(t *testing.T) {
	s := &sink{status: http.StatusServiceUnavailable}
	srv := s.server(t)
	c := newTestClient(t, srv.URL, nil)
	c.Count("uploads", Props{"kind": "photo"}, 4)
	c.flush(context.Background())
	s.mu.Lock()
	s.status = 0
	s.mu.Unlock()
	c.Count("uploads", Props{"kind": "photo"}, 1)
	c.flush(context.Background())
	last := s.batches[len(s.batches)-1]
	if len(last.Events) != 1 || last.Events[0].Count != 5 {
		t.Fatalf("retry batch = %+v", last.Events)
	}
}

func TestDisabledSendsNothing(t *testing.T) {
	s := &sink{}
	srv := s.server(t)
	c := newTestClient(t, srv.URL, map[string]string{"ANALYTICS_ENABLED": "false"})
	c.Start(context.Background())
	c.Count("uploads", Props{"kind": "photo"}, 1)
	c.flush(context.Background())
	if len(s.batches) != 0 || c.InstallID() != "" {
		t.Fatal("disabled client sent or kept an id")
	}
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ScriptPath, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("script while disabled = %d", rec.Code)
	}
	if page := c.InjectScript("<head></head>"); page != "<head></head>" {
		t.Fatalf("injected while disabled: %s", page)
	}
}

func TestInstallIDPersistsAndResets(t *testing.T) {
	dir := t.TempDir()
	mk := func() *Client {
		c, err := New(Config{Manifest: []byte(testManifest), Version: "1", Endpoint: "http://127.0.0.1:1", DataDir: dir, Getenv: func(string) string { return "" }})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a := mk().InstallID()
	if b := mk().InstallID(); a != b || !ValidInstallID(a) {
		t.Fatalf("id not kept: %q %q", a, b)
	}
	c := mk()
	n, err := c.ResetInstallID()
	if err != nil || n == a {
		t.Fatalf("reset = %q %v", n, err)
	}
	if mk().InstallID() != n {
		t.Fatal("reset id not saved")
	}
	info, _ := os.Stat(filepath.Join(dir, stateFile))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %v", info.Mode())
	}
}

func TestRelayAcceptsOnlyClientEvents(t *testing.T) {
	c := newTestClient(t, "http://127.0.0.1:1", nil)
	h := c.Handler()
	body := `{"events":[{"name":"web_views","props":{"page":"app"},"count":2},{"name":"uploads","props":{"kind":"photo"}},{"name":"theme_switch","props":{"theme":"dark"},"count":99999}]}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, RelayPath, strings.NewReader(body)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("relay = %d", rec.Code)
	}
	got := map[string]int64{}
	for k, v := range c.counters {
		got[k.name] += v
	}
	if got["web_views"] != 2 || got["uploads"] != 0 || got["theme_switch"] != maxRelayCount {
		t.Fatalf("relayed = %v", got)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ScriptPath, nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "/_neolabs/telemetry") {
		t.Fatalf("script = %d", rec.Code)
	}
	if page := c.InjectScript("<html><head></head></html>"); !strings.Contains(page, ScriptTag) {
		t.Fatal("script not injected")
	}
}

func TestAPIUsage(t *testing.T) {
	c := newTestClient(t, "http://127.0.0.1:1", nil)
	h := c.APIUsage("/api/")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/files/123", nil),
		httptest.NewRequest(http.MethodPost, "/api/shares", nil),
		httptest.NewRequest(http.MethodGet, "/api/admin/users", nil),
	} {
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	got := map[string]int64{}
	for k, v := range c.counters {
		got[decodeProps(k.props)["feature"]+"|"+decodeProps(k.props)["outcome"]] += v
	}
	if got["files|ok"] != 1 || got["shares|client_error"] != 1 || len(got) != 2 {
		t.Fatalf("api usage = %v", got)
	}
}

func TestTestsNeverReportToTheRealService(t *testing.T) {
	c, err := New(Config{Manifest: []byte(testManifest), Version: "2.0.0", DataDir: t.TempDir(), Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled() {
		t.Fatal("a client under go test would report to the real service")
	}
	for _, v := range []string{"", "dev", "1.2.3-dev", "0.0.0"} {
		if releaseBuild(v) {
			t.Errorf("%q counted as a release", v)
		}
	}
}
