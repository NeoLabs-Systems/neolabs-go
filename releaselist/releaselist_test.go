package releaselist

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/cli/release"
)

func TestReleaseListCacheAndRecovery(t *testing.T) {
	calls, failing := 0, true
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/repos/o/r/releases" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if failing {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`[{"tag_name":"v0.1.4","name":"v0.1.4","prerelease":false,"created_at":"c","published_at":"p","html_url":"h",` +
			`"assets":[{"name":"app-linux-x64","size":5,"browser_download_url":"https://example.com/x"}]}]`))
	}))
	defer github.Close()

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	New(Config{
		Repository: "o/r",
		Client:     &release.Client{APIBase: github.URL, AllowHTTP: true},
		Now:        func() time.Time { return now },
	}).Routes(mux)

	expect := func(step string, status int, wantCalls int) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/public/releases", nil))
		if rec.Code != status || calls != wantCalls {
			t.Fatalf("%s: status=%d calls=%d, want status=%d calls=%d body=%s", step, rec.Code, calls, status, wantCalls, rec.Body)
		}
	}

	expect("initial failure", http.StatusBadGateway, 1)
	expect("failure cached", http.StatusBadGateway, 1)
	failing = false
	now = now.Add(DefaultRetryAfter)
	expect("recovery", http.StatusOK, 2)
	expect("cache hit", http.StatusOK, 2)
	failing = true
	now = now.Add(DefaultKeepFor)
	expect("stale outlives failed refresh", http.StatusOK, 3)
}

func TestReleaseListSingleflightDeduplicatesAndRespectsContext(t *testing.T) {
	started := make(chan struct{})
	unblock := make(chan struct{})
	var calls atomic.Int32

	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-unblock
		_, _ = w.Write([]byte(`[{"tag_name":"v1.0.0","name":"v1.0.0","assets":[]}]`))
	}))
	defer github.Close()

	api := New(Config{
		Repository: "o/r",
		Client:     &release.Client{APIBase: github.URL, AllowHTTP: true},
	})

	var wg sync.WaitGroup
	wg.Add(1)
	var leader []Release
	go func() {
		defer wg.Done()
		leader = api.List(context.Background())
	}()

	<-started

	// A caller whose context cancels while waiting returns promptly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := api.List(ctx); got != nil {
		t.Fatalf("cancelled waiter got %v, want nil", got)
	}

	// Another concurrent caller shares the same singleflight fetch.
	wg.Add(1)
	var waiter []Release
	go func() {
		defer wg.Done()
		waiter = api.List(context.Background())
	}()

	close(unblock)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	if len(leader) != 1 || len(waiter) != 1 || leader[0].TagName != "v1.0.0" || waiter[0].TagName != "v1.0.0" {
		t.Fatalf("unexpected results: leader=%v waiter=%v", leader, waiter)
	}
}
