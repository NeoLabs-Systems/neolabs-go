package httpx

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NeoLabs-Systems/neolabs-go/apperr"
	"github.com/NeoLabs-Systems/neolabs-go/publicerr"
)

func TestRequestIDAndUnifiedErrorEnvelope(t *testing.T) {
	h := Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			WriteError(w, r, slog.Default(), apperr.New(http.StatusTooManyRequests, "Slow down", "RATE_LIMITED").WithRetryAfter(12).WithDetails(map[string]int{"max": 5}))
		}),
		RequestID(),
	)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/test", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	reqID := rec.Header().Get(RequestIDHeader)
	if reqID == "" {
		t.Fatal("missing X-Request-Id header")
	}
	if rec.Header().Get("Retry-After") != "12" {
		t.Fatalf("Retry-After = %q, want 12", rec.Header().Get("Retry-After"))
	}
	var env ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if env.Error.Code != "RATE_LIMITED" || env.Error.Message != "Slow down" || env.Error.RequestID != reqID {
		t.Fatalf("unexpected envelope: %+v", env)
	}
}

func TestWriteErrorMasksUnknown5xx(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	h := Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			WriteError(w, r, log, errors.New("SQLITE_BUSY: /home/secret/db.sqlite"))
		}),
		RequestID(),
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/fail", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "SQLITE_BUSY") {
		t.Fatalf("leaked internal error in body: %s", rec.Body.String())
	}
}

func TestPublicerrRedactsNestedEnvelope(t *testing.T) {
	raw := map[string]any{
		"error": map[string]any{
			"code":      "INTERNAL_ERROR",
			"message":   "SQLITE_BUSY at /var/data/app.db",
			"details":   map[string]any{"sql": "SELECT 1"},
			"requestId": "req-1",
		},
	}
	out := publicerr.RedactBody(raw, http.StatusInternalServerError).(map[string]any)
	errObj := out["error"].(map[string]any)
	if errObj["message"] != publicerr.Generic {
		t.Fatalf("message = %v, want %q", errObj["message"], publicerr.Generic)
	}
	if _, ok := errObj["details"]; ok {
		t.Fatalf("expected details stripped on 5xx, got %v", errObj)
	}
	if errObj["requestId"] != "req-1" {
		t.Fatalf("requestId lost: %v", errObj)
	}
}

func TestDrainRejectsConfiguredWrites(t *testing.T) {
	drain := NewDrain(DrainOptions{
		ShouldReject: func(r *http.Request) bool { return r.Method == http.MethodPost },
	})
	h := drain.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/uploads", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("before drain status = %d, want 200", rec.Code)
	}

	drain.Start()
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/uploads", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("during drain status = %d, want 503", rec.Code)
	}
}

func TestCompressSkipsSSEAndGzipsText(t *testing.T) {
	payload := strings.Repeat("hello neolabs ", 120)
	h := Compress()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		_, _ = w.Write([]byte(payload))
	}))

	req := httptest.NewRequest(http.MethodGet, "/text", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", rec.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	got, _ := io.ReadAll(gr)
	if string(got) != payload {
		t.Fatalf("gunzipped body mismatch")
	}

	sseReq := httptest.NewRequest(http.MethodGet, "/events", nil)
	sseReq.Header.Set("Accept-Encoding", "gzip")
	sseRec := httptest.NewRecorder()
	h.ServeHTTP(sseRec, sseReq)
	if sseRec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("SSE must not be gzipped, got %q", sseRec.Header().Get("Content-Encoding"))
	}
}

func TestNewServerDefaults(t *testing.T) {
	srv := NewServer(":0", http.NewServeMux(), nil)
	if srv.ReadHeaderTimeout != DefaultReadHeaderTimeout || srv.IdleTimeout != DefaultIdleTimeout || srv.ErrorLog == nil {
		t.Fatalf("unexpected server defaults: %+v", srv)
	}
}
