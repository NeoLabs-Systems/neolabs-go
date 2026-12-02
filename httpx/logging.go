package httpx

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

// LogFailuresOptions configures the LogFailures middleware.
type LogFailuresOptions struct {
	Logger     *slog.Logger
	UserID     func(*http.Request) string
	RedactPath func(string) string
}

// LogFailures records every 4xx (Warn) and 5xx (Error) HTTP response with
// duration, remote IP, optional requestId, and optional userId.
func LogFailures(opts LogFailuresOptions) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			started := time.Now()
			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r)
			if rec.status < http.StatusBadRequest {
				return
			}
			log := opts.Logger
			if log == nil {
				log = slog.Default()
			}
			level := slog.LevelWarn
			if rec.status >= http.StatusInternalServerError {
				level = slog.LevelError
			}
			path := r.URL.Path
			if opts.RedactPath != nil {
				path = opts.RedactPath(path)
			}
			attrs := []any{"ip", r.RemoteAddr}
			if reqID := RequestIDFrom(r.Context()); reqID != "" {
				attrs = append(attrs, "requestId", reqID)
			}
			if opts.UserID != nil {
				if id := opts.UserID(r); id != "" {
					attrs = append(attrs, "userId", id)
				}
			}
			log.Log(r.Context(), level,
				"[HTTP] "+r.Method+" "+path+" completed "+strconv.Itoa(rec.status)+" in "+strconv.FormatInt(time.Since(started).Milliseconds(), 10)+"ms",
				attrs...,
			)
		})
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(status int) {
	if w.status == 0 && status >= http.StatusOK {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }
