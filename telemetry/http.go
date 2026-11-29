package telemetry

import (
	_ "embed"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/telemetry/manifest"
)

// Paths the app's server answers for its own clients.
const (
	// ScriptPath serves the browser script.
	ScriptPath = "/_neolabs/telemetry.js"
	// RelayPath receives events from the app's web and native clients.
	RelayPath = "/_neolabs/telemetry"
)

const (
	maxRelayBody   = 16 << 10
	maxRelayEvents = 50
	maxRelayCount  = 1000
	relayPerMinute = 600 // per address; behind a proxy all browsers share one
)

//go:embed client.js
var clientScript string

// ScriptTag is the tag InjectScript adds to a page.
const ScriptTag = `<script defer src="` + ScriptPath + `"></script>`

// InjectScript adds the browser script to an HTML page before </head> when
// reporting is enabled; otherwise it returns the page unchanged.
func (c *Client) InjectScript(page string) string {
	if !c.Enabled() || strings.Contains(page, ScriptPath) {
		return page
	}
	if i := strings.LastIndex(strings.ToLower(page), "</head>"); i >= 0 {
		return page[:i] + ScriptTag + page[i:]
	}
	return page
}

// Handles reports whether the client answers path (ScriptPath or RelayPath).
func Handles(path string) bool { return path == ScriptPath || path == RelayPath }

// Handler answers ScriptPath and RelayPath. Mount it in front of the app's
// static handler; while reporting is disabled both paths answer 404.
func (c *Client) Handler() http.Handler {
	lim := &relayLimiter{hits: map[string]int{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.Enabled() {
			http.NotFound(w, r)
			return
		}
		switch {
		case r.URL.Path == ScriptPath && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			h := w.Header()
			h.Set("Content-Type", "application/javascript; charset=utf-8")
			h.Set("Cache-Control", "no-cache")
			h.Set("Content-Length", strconv.Itoa(len(clientScript)))
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, clientScript)
			}
		case r.URL.Path == RelayPath && r.Method == http.MethodPost:
			if !lim.allow(remoteHost(r), c.now()) {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			c.relay(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

type relayEvent struct {
	Name  string `json:"name"`
	Props Props  `json:"props"`
	Count int64  `json:"count"`
}

type relayBody struct {
	Events []relayEvent `json:"events"`
}

// relay accepts counter events from the app's own clients. Only events the
// manifest marks as client events pass, each count is capped, and the answer is
// always 204 so a client learns nothing from it.
func (c *Client) relay(w http.ResponseWriter, r *http.Request) {
	defer w.WriteHeader(http.StatusNoContent)
	var body relayBody
	if err := json.NewDecoder(io.LimitReader(r.Body, maxRelayBody)).Decode(&body); err != nil {
		return
	}
	if len(body.Events) > maxRelayEvents {
		body.Events = body.Events[:maxRelayEvents]
	}
	for _, e := range body.Events {
		n := e.Count
		if n <= 0 {
			n = 1
		}
		if n > maxRelayCount {
			n = maxRelayCount
		}
		c.record(manifest.KindCounter, e.Name, e.Props, n, true)
	}
}

type relayLimiter struct {
	mu     sync.Mutex
	window time.Time
	hits   map[string]int
}

func (l *relayLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.window) >= time.Minute {
		l.window = now
		l.hits = map[string]int{}
	}
	l.hits[key]++
	return l.hits[key] <= relayPerMinute
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// StatusHandler answers GET with Status and POST with a reset of the
// installation id. Mount it behind the app's admin check.
func (c *Client) StatusHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
		case http.MethodPost:
			if _, err := c.ResetInstallID(); err != nil {
				http.Error(w, `{"error":"Could not reset the installation id."}`, http.StatusInternalServerError)
				return
			}
		default:
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(c.Status())
	})
}

// ClientHeader lets the app's own clients say what they are ("web" or
// "native"); requests without it count as API usage.
const ClientHeader = "X-NeoLabs-Client"

// APIUsage counts API requests under prefix (e.g. "/api/v1/") by feature group:
// the first path segment after prefix, kept only when the manifest lists it in
// features. Paths, ids and request contents are never recorded.
func (c *Client) APIUsage(prefix string) func(http.Handler) http.Handler {
	features := map[string]bool{}
	if c != nil && c.man != nil {
		for _, f := range c.man.Features {
			features[f] = true
		}
	}
	return func(next http.Handler) http.Handler {
		if !c.Enabled() || len(features) == 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			feature := featureOf(r.URL.Path, prefix)
			if !features[feature] {
				next.ServeHTTP(w, r)
				return
			}
			sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(sw, r)
			c.Count(manifest.EventAPI, Props{
				"feature":   feature,
				"operation": operationOf(r.Method),
				"outcome":   outcomeOf(sw.status),
				"client":    clientOf(r),
			}, 1)
		})
	}
}

// CountAPI records one API request directly, for routers that do not use
// net/http middleware.
func (c *Client) CountAPI(feature, method string, status int, r *http.Request) {
	c.Count(manifest.EventAPI, Props{
		"feature":   feature,
		"operation": operationOf(method),
		"outcome":   outcomeOf(status),
		"client":    clientOf(r),
	}, 1)
}

func featureOf(path, prefix string) string {
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(path, prefix)
	seg, _, _ := strings.Cut(rest, "/")
	return strings.ToLower(seg)
}

func operationOf(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return "read"
	}
	return "write"
}

func outcomeOf(status int) string {
	switch {
	case status >= 500:
		return "server_error"
	case status >= 400:
		return "client_error"
	}
	return "ok"
}

func clientOf(r *http.Request) string {
	if r == nil {
		return "api"
	}
	switch strings.ToLower(r.Header.Get(ClientHeader)) {
	case "web":
		return "web"
	case "native":
		return "native"
	}
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return "web"
	}
	return "api"
}

type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wroteHeader {
		s.status = code
		s.wroteHeader = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	s.wroteHeader = true
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
