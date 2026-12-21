// Package releaselist fetches and caches published GitHub releases for a
// product's download page so visitors never contact GitHub directly.
package releaselist

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/cli/release"
	"github.com/NeoLabs-Systems/neolabs-go/httpx"
)

const (
	// DefaultKeepFor is how long a loaded list is served before refreshing.
	DefaultKeepFor = 10 * time.Minute
	// DefaultRetryAfter is the pause after a failed load so visitors cannot
	// make the server hammer GitHub while it refuses.
	DefaultRetryAfter = time.Minute
	// DefaultLoadTimeout bounds one upstream request to GitHub.
	DefaultLoadTimeout = 20 * time.Second
	// DefaultMaxBytes caps GitHub's JSON response (100 releases).
	DefaultMaxBytes = 32 << 20
)

// Release is one published GitHub release. The JSON keys match GitHub's API so
// the same download page script works both behind a server and on GitHub Pages.
type Release struct {
	TagName     string  `json:"tag_name"`
	Name        string  `json:"name"`
	Draft       bool    `json:"draft"`
	Prerelease  bool    `json:"prerelease"`
	CreatedAt   string  `json:"created_at"`
	PublishedAt string  `json:"published_at"`
	HTMLURL     string  `json:"html_url"`
	Assets      []Asset `json:"assets"`
}

// Asset is one downloadable file belonging to a Release.
type Asset struct {
	Name          string `json:"name"`
	Size          int64  `json:"size"`
	DownloadCount int64  `json:"download_count,omitempty"`
	DownloadURL   string `json:"browser_download_url"`
}

// Config configures a release list cache and HTTP endpoint.
type Config struct {
	Repository  string
	Client      *release.Client
	Log         *slog.Logger
	Now         func() time.Time
	KeepFor     time.Duration
	RetryAfter  time.Duration
	LoadTimeout time.Duration
	MaxBytes    int64
	// WriteUnavailable overrides the 502 error response when no list is cached
	// and GitHub could not be reached. Defaults to httpx.ErrorCode.
	WriteUnavailable func(w http.ResponseWriter, r *http.Request)
}

// API caches published releases and serves GET /api/public/releases.
type API struct {
	cfg Config

	mu       sync.Mutex
	releases []Release
	next     time.Time
	loading  chan struct{}
}

// New creates a release list API with safe defaults.
func New(cfg Config) *API {
	if cfg.Client == nil {
		cfg.Client = &release.Client{}
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.KeepFor <= 0 {
		cfg.KeepFor = DefaultKeepFor
	}
	if cfg.RetryAfter <= 0 {
		cfg.RetryAfter = DefaultRetryAfter
	}
	if cfg.LoadTimeout <= 0 {
		cfg.LoadTimeout = DefaultLoadTimeout
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = DefaultMaxBytes
	}
	return &API{cfg: cfg}
}

// Routes registers GET /api/public/releases on mux.
func (a *API) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/public/releases", a.ServeHTTP)
}

// ServeHTTP writes the cached or freshly loaded release list as JSON.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	releases := a.List(r.Context())
	if releases == nil {
		if a.cfg.WriteUnavailable != nil {
			a.cfg.WriteUnavailable(w, r)
			return
		}
		httpx.ErrorCode(w, http.StatusBadGateway, "The release list could not be loaded from GitHub.", "RELEASES_UNAVAILABLE")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, releases)
}

// List returns the newest cached releases, or nil if no list has ever been
// loaded. Concurrent requests share one upstream fetch without holding the
// mutex across network I/O, and stale data is served immediately while a
// refresh is already in flight.
func (a *API) List(ctx context.Context) []Release {
	a.mu.Lock()
	if a.cfg.Now().Before(a.next) {
		releases := a.releases
		a.mu.Unlock()
		return releases
	}
	if a.loading != nil {
		releases, done := a.releases, a.loading
		a.mu.Unlock()
		if releases != nil {
			return releases
		}
		select {
		case <-done:
			a.mu.Lock()
			releases = a.releases
			a.mu.Unlock()
			return releases
		case <-ctx.Done():
			return nil
		}
	}
	done := make(chan struct{})
	a.loading = done
	a.mu.Unlock()

	return a.refresh(ctx, done)
}

func (a *API) refresh(ctx context.Context, done chan struct{}) []Release {
	// The answer is shared by every visitor, so the caller who triggered it may disconnect.
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.LoadTimeout)
	defer cancel()
	releases, err := a.load(fetchCtx)

	a.mu.Lock()
	if err != nil {
		a.cfg.Log.Warn("The release list could not be loaded", "error", err)
		a.next = a.cfg.Now().Add(a.cfg.RetryAfter)
		releases = a.releases
	} else {
		a.releases, a.next = releases, a.cfg.Now().Add(a.cfg.KeepFor)
	}
	a.loading = nil
	close(done)
	a.mu.Unlock()
	return releases
}

func (a *API) load(ctx context.Context) ([]Release, error) {
	base := a.cfg.Client.APIBase
	if base == "" {
		base = "https://api.github.com"
	}
	data, err := a.cfg.Client.Fetch(ctx, fmt.Sprintf("%s/repos/%s/releases?per_page=100", base, a.cfg.Repository), a.cfg.MaxBytes)
	if err != nil {
		return nil, err
	}
	releases := []Release{}
	if err := json.Unmarshal(data, &releases); err != nil {
		return nil, fmt.Errorf("read the release list: %w", err)
	}
	return releases, nil
}
