package httpx

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/NeoLabs-Systems/neolabs-go/apperr"
)

// ErrorDetail is the inner object of the unified NeoLabs API error envelope.
type ErrorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Details   any    `json:"details,omitempty"`
	RequestID string `json:"requestId,omitempty"`
}

// ErrorEnvelope is the canonical JSON error response across NeoLabs backends:
// {"error":{"code":"...","message":"...","details":...,"requestId":"..."}}.
type ErrorEnvelope struct {
	Error ErrorDetail `json:"error"`
}

// WriteError writes err in the unified ErrorEnvelope format.
//   - *apperr.Error supplies Status, Code, Message, Details, and RetryAfter.
//   - Unknown errors default to 500 / INTERNAL_ERROR with a generic message.
//   - 5xx errors are logged once with requestId, method, and path.
func WriteError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	status := http.StatusInternalServerError
	code := "INTERNAL_ERROR"
	msg := "An internal error occurred."
	var details any
	retryAfter := 0

	ae, isAppErr := apperr.As(err)
	if isAppErr {
		if ae.Status != 0 {
			status = ae.Status
		}
		if ae.Code != "" {
			code = ae.Code
		}
		if ae.Message != "" {
			msg = ae.Message
		}
		details = ae.Details
		retryAfter = ae.RetryAfter
	}

	var reqID string
	if r != nil {
		reqID = RequestIDFrom(r.Context())
	}

	if status >= http.StatusInternalServerError {
		if !isAppErr {
			msg = "An internal error occurred."
		}
		if log == nil {
			log = slog.Default()
		}
		if r != nil {
			log.Error("request failed", "requestId", reqID, "method", r.Method, "path", r.URL.Path, "status", status, "error", err)
		} else {
			log.Error("request failed", "status", status, "error", err)
		}
	}

	if retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	}

	WriteJSON(w, status, ErrorEnvelope{
		Error: ErrorDetail{
			Code:      code,
			Message:   msg,
			Details:   details,
			RequestID: reqID,
		},
	})
}

// WriteErrorStatus is a convenience wrapper for writing a unified ErrorEnvelope
// directly from status, code, and message.
func WriteErrorStatus(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	var reqID string
	if r != nil {
		reqID = RequestIDFrom(r.Context())
	}
	if code == "" {
		code = "ERROR"
	}
	WriteJSON(w, status, ErrorEnvelope{
		Error: ErrorDetail{
			Code:      code,
			Message:   message,
			RequestID: reqID,
		},
	})
}

// NotFound writes the canonical 404 ErrorEnvelope.
func NotFound(w http.ResponseWriter) {
	WriteJSON(w, http.StatusNotFound, ErrorEnvelope{
		Error: ErrorDetail{
			Code:    "NOT_FOUND",
			Message: "The requested resource was not found.",
		},
	})
}
