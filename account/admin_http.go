package account

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/httpx"
	"github.com/NeoLabs-Systems/neolabs-go/userid"
)

// AdminHandlers exposes the HTTP handlers for admin user creation, password
// reset, one-time login links, and login-link redemption. Apps mount each
// handler on their own paths behind their own admin/rate-limit middleware.
type AdminHandlers struct {
	Provisioner *AdminProvisioner
	// Identify returns the signed-in admin's account id.
	Identify func(r *http.Request) (userid.ID, bool)
	// WriteError writes refusals in the app's error envelope; defaults to WriteError.
	WriteError func(w http.ResponseWriter, r *http.Request, err error)
	// Origin returns the request's public origin when Provisioner.PublicURL is empty.
	Origin func(r *http.Request) string
	// UserIDParam is the path parameter name for target user id; defaults to "id".
	UserIDParam string
	// AfterCreate is an optional hook called after CreateUser succeeds. It may
	// perform app-specific follow-up (e.g. direct team attachment in NeoRouter)
	// and return a custom JSON response body; when nil or returning (nil, nil),
	// the default envelope is written.
	AfterCreate func(ctx context.Context, r *http.Request, actorID userid.ID, res *CreateUserResult, raw map[string]any) (any, error)
	// CreateSession turns a redeemed login-link Account into the app's normal
	// sign-in response (including 2FA challenge if enabled on the account).
	CreateSession func(ctx context.Context, r *http.Request, a Account) (any, error)
	Log           *slog.Logger
}

func (h *AdminHandlers) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

func (h *AdminHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	if Describe(err).Status >= 500 {
		h.log().Error("admin account request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	}
	if h.WriteError != nil {
		h.WriteError(w, r, err)
		return
	}
	WriteError(w, r, err)
}

func (h *AdminHandlers) idParam() string {
	if h.UserIDParam != "" {
		return h.UserIDParam
	}
	return "id"
}

func readJSONObject(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	if r.Body == nil {
		return map[string]any{}, nil
	}
	var raw map[string]any
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return map[string]any{}, nil
		}
		return nil, ErrBadRequest
	}
	if raw == nil {
		raw = map[string]any{}
	}
	return raw, nil
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			return v
		}
	}
	return ""
}

func boolPtrField(m map[string]any, keys ...string) *bool {
	for _, k := range keys {
		if v, ok := m[k].(bool); ok {
			b := v
			return &b
		}
	}
	return nil
}

// CreateUser handles POST .../admin/users.
func (h *AdminHandlers) CreateUser() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, ok := h.Identify(r)
		if !ok || actorID == "" {
			h.fail(w, r, ErrUnauthorized)
			return
		}
		raw, err := readJSONObject(w, r)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		isAdmin := false
		if b := boolPtrField(raw, "isAdmin", "is_admin", "admin"); b != nil {
			isAdmin = *b
		} else if role := strings.ToLower(strings.TrimSpace(strField(raw, "role"))); role == "admin" {
			isAdmin = true
		} else if role != "" && role != "user" {
			h.fail(w, r, ErrBadRequest)
			return
		}

		res, err := h.Provisioner.CreateUser(r.Context(), actorID, CreateUserInput{
			Username:    strField(raw, "username"),
			Email:       strField(raw, "email"),
			DisplayName: strField(raw, "displayName", "display_name"),
			Password:    strField(raw, "password"),
			Admin:       isAdmin,
			Extra:       raw,
		})
		if err != nil {
			h.fail(w, r, err)
			return
		}
		if h.AfterCreate != nil {
			custom, err := h.AfterCreate(r.Context(), r, actorID, res, raw)
			if err != nil {
				h.fail(w, r, err)
				return
			}
			if custom != nil {
				httpx.WriteJSON(w, http.StatusCreated, custom)
				return
			}
		}
		body := map[string]any{
			"user":               res.User,
			"mustChangePassword": res.MustChangePassword,
		}
		if res.User == nil {
			body["user"] = map[string]any{
				"id":                 string(res.Account.ID),
				"username":           res.Account.Username,
				"email":              res.Account.Email,
				"isAdmin":            res.Account.Admin,
				"mustChangePassword": res.MustChangePassword,
			}
		}
		if res.TemporaryPassword != "" {
			body["temporaryPassword"] = res.TemporaryPassword
		}
		httpx.WriteJSON(w, http.StatusCreated, body)
	}
}

// ResetPassword handles POST .../admin/users/{id}/password or /reset-password.
func (h *AdminHandlers) ResetPassword() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, ok := h.Identify(r)
		if !ok || actorID == "" {
			h.fail(w, r, ErrUnauthorized)
			return
		}
		targetID := userid.ID(strings.TrimSpace(r.PathValue(h.idParam())))
		if targetID == "" {
			h.fail(w, r, ErrBadRequest)
			return
		}
		raw, err := readJSONObject(w, r)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		res, err := h.Provisioner.ResetPassword(r.Context(), actorID, targetID, ResetPasswordInput{
			Password:           strField(raw, "password"),
			MustChangePassword: boolPtrField(raw, "mustChangePassword", "must_change_password"),
		})
		if err != nil {
			h.fail(w, r, err)
			return
		}
		body := map[string]any{
			"success":            true,
			"mustChangePassword": res.MustChangePassword,
		}
		if res.TemporaryPassword != "" {
			body["temporaryPassword"] = res.TemporaryPassword
		}
		httpx.WriteJSON(w, http.StatusOK, body)
	}
}

// CreateLoginLink handles POST .../admin/users/{id}/login-link.
func (h *AdminHandlers) CreateLoginLink() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actorID, ok := h.Identify(r)
		if !ok || actorID == "" {
			h.fail(w, r, ErrUnauthorized)
			return
		}
		targetID := userid.ID(strings.TrimSpace(r.PathValue(h.idParam())))
		if targetID == "" {
			h.fail(w, r, ErrBadRequest)
			return
		}
		origin := ""
		if h.Origin != nil {
			origin = h.Origin(r)
		}
		res, err := h.Provisioner.CreateLoginLink(r.Context(), actorID, targetID, origin)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, map[string]any{
			"link":      res.Link,
			"token":     res.Token,
			"expiresAt": res.ExpiresAt.UTC().Format(time.RFC3339),
		})
	}
}

// RedeemLoginLink handles POST .../auth/login-link (anonymous, rate-limited).
func (h *AdminHandlers) RedeemLoginLink() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.CreateSession == nil {
			h.fail(w, r, errors.New("account: CreateSession hook is not configured"))
			return
		}
		raw, err := readJSONObject(w, r)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		acc, err := h.Provisioner.RedeemLoginLink(r.Context(), strField(raw, "token"))
		if err != nil {
			h.fail(w, r, err)
			return
		}
		resp, err := h.CreateSession(r.Context(), r, acc)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// EnforcePasswordChanged blocks authenticated requests from users whose
// mustChangePassword flag is true, except for exact paths in allowPaths (such
// as /me, /password, and /logout).
func EnforcePasswordChanged(
	mustChange func(*http.Request) bool,
	writeErr func(http.ResponseWriter, *http.Request, error),
	allowPaths ...string,
) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowPaths))
	for _, p := range allowPaths {
		allowed[p] = struct{}{}
	}
	if writeErr == nil {
		writeErr = WriteError
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if mustChange != nil && mustChange(r) {
				if _, ok := allowed[r.URL.Path]; !ok {
					writeErr(w, r, ErrPasswordChangeRequired)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
