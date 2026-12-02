package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/dbx"
	"github.com/NeoLabs-Systems/neolabs-go/passhash"
	"github.com/NeoLabs-Systems/neolabs-go/pwpolicy"
	"github.com/NeoLabs-Systems/neolabs-go/userid"
)

type memDir struct {
	mu           sync.Mutex
	accounts     map[userid.ID]Account
	hashes       map[userid.ID]string
	mustChange   map[userid.ID]bool
	revokedUsers []string
	events       []AdminEvent
	nextID       int
}

func newMemDir() *memDir {
	return &memDir{
		accounts:   map[userid.ID]Account{},
		hashes:     map[userid.ID]string{},
		mustChange: map[userid.ID]bool{},
	}
}

func (m *memDir) add(a Account) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts[a.ID] = a
}

func (m *memDir) Account(_ context.Context, id userid.ID) (Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.accounts[id]
	if !ok {
		return Account{}, ErrNotFound
	}
	return a, nil
}

func (m *memDir) Lookup(_ context.Context, login string) (Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.accounts {
		if strings.EqualFold(a.Username, login) || strings.EqualFold(a.Email, login) {
			return a, nil
		}
	}
	return Account{}, ErrNotFound
}

func (m *memDir) DestroyForUser(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revokedUsers = append(m.revokedUsers, userID)
	return nil
}

func newAdminTestHarness(t *testing.T) (*AdminProvisioner, *AdminHandlers, *memDir, *time.Time) {
	t.Helper()
	db, err := dbx.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"), dbx.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.W.Exec(LoginTokensSchema); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	dir := newMemDir()
	dir.add(Account{ID: "admin-1", Username: "admin", Email: "admin@example.com", Admin: true})
	dir.add(Account{ID: "user-1", Username: "alice", Email: "alice@example.com"})
	dir.add(Account{ID: "user-disabled", Username: "bob", Email: "bob@example.com", Disabled: true})

	prov := &AdminProvisioner{
		DB:        db.W,
		Directory: dir,
		Revoker:   dir,
		HashPassword: func(password string) (string, error) {
			return passhash.Hash(password, 4) // fast cost for tests
		},
		InsertUser: func(_ context.Context, in CreateUserInput, hash string, mustChange bool) (Account, any, error) {
			dir.mu.Lock()
			defer dir.mu.Unlock()
			for _, a := range dir.accounts {
				if strings.EqualFold(a.Username, in.Username) {
					return Account{}, nil, ErrUsernameTaken
				}
				if in.Email != "" && strings.EqualFold(a.Email, in.Email) {
					return Account{}, nil, ErrEmailTaken
				}
			}
			dir.nextID++
			id := userid.ID("created-" + string(rune('0'+dir.nextID)))
			acc := Account{ID: id, Username: in.Username, Email: in.Email, Admin: in.Admin}
			dir.accounts[id] = acc
			dir.hashes[id] = hash
			dir.mustChange[id] = mustChange
			return acc, map[string]any{"id": string(id), "username": acc.Username, "mustChangePassword": mustChange}, nil
		},
		SetPassword: func(_ context.Context, id userid.ID, hash string, mustChange bool) error {
			dir.mu.Lock()
			defer dir.mu.Unlock()
			dir.hashes[id] = hash
			dir.mustChange[id] = mustChange
			return nil
		},
		PublicURL: "https://router.example.com",
		OnAudit: func(_ context.Context, ev AdminEvent) {
			dir.mu.Lock()
			defer dir.mu.Unlock()
			dir.events = append(dir.events, ev)
		},
		Now: func() time.Time { return now },
	}
	handlers := &AdminHandlers{
		Provisioner: prov,
		Identify:    func(r *http.Request) (userid.ID, bool) { return "admin-1", true },
		CreateSession: func(_ context.Context, _ *http.Request, a Account) (any, error) {
			return map[string]any{"user": a.Username, "session": "tok_123"}, nil
		},
	}
	return prov, handlers, dir, &now
}

func TestGenerateTemporaryPasswordSatisfiesPolicy(t *testing.T) {
	for range 20 {
		pw, err := GenerateTemporaryPassword()
		if err != nil {
			t.Fatal(err)
		}
		if len(pw) != 24 {
			t.Fatalf("expected length 24, got %d", len(pw))
		}
		if !pwpolicy.Evaluate(pw, pwpolicy.Context{}).IsAcceptable {
			t.Fatalf("generated password failed pwpolicy: %q", pw)
		}
	}
}

func TestAdminCreateUserAutoAndExplicitPassword(t *testing.T) {
	prov, _, dir, _ := newAdminTestHarness(t)
	ctx := context.Background()

	// Auto-generated temporary password -> mustChangePassword = true.
	res, err := prov.CreateUser(ctx, "admin-1", CreateUserInput{
		Username: "carol",
		Email:    "Carol@Example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.TemporaryPassword == "" || !res.MustChangePassword {
		t.Fatalf("expected generated temp password and mustChangePassword=true, got %+v", res)
	}
	if !passhash.Verify(dir.hashes[res.Account.ID], res.TemporaryPassword) {
		t.Fatal("stored hash did not verify generated temporary password")
	}

	// Duplicate username & email rejected.
	if _, err := prov.CreateUser(ctx, "admin-1", CreateUserInput{Username: "carol", Email: "other@example.com"}); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("expected ErrUsernameTaken, got %v", err)
	}
	if _, err := prov.CreateUser(ctx, "admin-1", CreateUserInput{Username: "dave", Email: "carol@example.com"}); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("expected ErrEmailTaken, got %v", err)
	}

	// Explicit password -> mustChangePassword = false, no temp password returned.
	res2, err := prov.CreateUser(ctx, "admin-1", CreateUserInput{
		Username: "dave",
		Email:    "dave@example.com",
		Password: "VeryStrongPassword!2026",
		Admin:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res2.TemporaryPassword != "" || res2.MustChangePassword || !res2.Account.Admin {
		t.Fatalf("unexpected explicit create result: %+v", res2)
	}
	if len(dir.events) != 2 || dir.events[0].Action != AdminEventUserCreate {
		t.Fatalf("expected 2 user.create audit events, got %+v", dir.events)
	}
}

func TestAdminResetPasswordAndSelfRefusal(t *testing.T) {
	prov, _, dir, _ := newAdminTestHarness(t)
	ctx := context.Background()

	if _, err := prov.ResetPassword(ctx, "admin-1", "admin-1", ResetPasswordInput{}); !errors.Is(err, ErrResetSelf) {
		t.Fatalf("expected ErrResetSelf, got %v", err)
	}

	res, err := prov.ResetPassword(ctx, "admin-1", "user-1", ResetPasswordInput{})
	if err != nil {
		t.Fatal(err)
	}
	if res.TemporaryPassword == "" || !res.MustChangePassword {
		t.Fatalf("expected temp password + mustChange, got %+v", res)
	}
	if !passhash.Verify(dir.hashes["user-1"], res.TemporaryPassword) {
		t.Fatal("reset hash did not verify temp password")
	}
	if len(dir.revokedUsers) != 1 || dir.revokedUsers[0] != "user-1" {
		t.Fatalf("expected session revocation for user-1, got %v", dir.revokedUsers)
	}
}

func TestAdminLoginLinkLifecycle(t *testing.T) {
	prov, _, _, now := newAdminTestHarness(t)
	ctx := context.Background()

	// Refuses self and disabled accounts.
	if _, err := prov.CreateLoginLink(ctx, "admin-1", "admin-1", ""); !errors.Is(err, ErrLoginLinkSelf) {
		t.Fatalf("expected ErrLoginLinkSelf, got %v", err)
	}
	if _, err := prov.CreateLoginLink(ctx, "admin-1", "user-disabled", ""); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("expected ErrAccountDisabled, got %v", err)
	}

	// Issuing a second link retires the first.
	first, err := prov.CreateLoginLink(ctx, "admin-1", "user-1", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := prov.CreateLoginLink(ctx, "admin-1", "user-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(second.Link, "https://router.example.com/app/?login=") {
		t.Fatalf("unexpected login link: %q", second.Link)
	}
	if _, err := prov.RedeemLoginLink(ctx, first.Token); !errors.Is(err, ErrLoginLinkInvalid) {
		t.Fatalf("expected retired first token to fail, got %v", err)
	}

	// Valid single-use redemption succeeds once, fails second time.
	acc, err := prov.RedeemLoginLink(ctx, second.Token)
	if err != nil || acc.ID != "user-1" {
		t.Fatalf("expected user-1 on redeem, got %+v, %v", acc, err)
	}
	if _, err := prov.RedeemLoginLink(ctx, second.Token); !errors.Is(err, ErrLoginLinkInvalid) {
		t.Fatalf("expected second redeem to fail, got %v", err)
	}

	// Expired token fails.
	third, err := prov.CreateLoginLink(ctx, "admin-1", "user-1", "")
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(DefaultLoginLinkTTL + time.Minute)
	if _, err := prov.RedeemLoginLink(ctx, third.Token); !errors.Is(err, ErrLoginLinkInvalid) {
		t.Fatalf("expected expired token to fail, got %v", err)
	}
}

func TestAdminHandlersAndEnforcePasswordChanged(t *testing.T) {
	_, h, _, _ := newAdminTestHarness(t)
	mux := http.NewServeMux()
	mux.Handle("POST /api/admin/users", h.CreateUser())
	mux.Handle("POST /api/admin/users/{id}/reset-password", h.ResetPassword())
	mux.Handle("POST /api/admin/users/{id}/login-link", h.CreateLoginLink())
	mux.Handle("POST /api/auth/login-link", h.RedeemLoginLink())

	// Create user via HTTP.
	req := httptest.NewRequest(http.MethodPost, "/api/admin/users", bytes.NewBufferString(`{"username":"erin","email":"erin@example.com"}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created["temporaryPassword"] == nil || created["mustChangePassword"] != true {
		t.Fatalf("unexpected create response: %v", created)
	}

	// Mint + redeem login link via HTTP.
	req = httptest.NewRequest(http.MethodPost, "/api/admin/users/user-1/login-link", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var linkResp map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &linkResp)

	req = httptest.NewRequest(http.MethodPost, "/api/auth/login-link", bytes.NewBufferString(`{"token":"`+linkResp["token"]+`"}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on redeem, got %d: %s", rec.Code, rec.Body.String())
	}

	// EnforcePasswordChanged middleware.
	guarded := EnforcePasswordChanged(
		func(_ *http.Request) bool { return true },
		nil,
		"/api/auth/me", "/api/auth/password", "/api/auth/logout",
	)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec = httptest.NewRecorder()
	guarded.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/keys", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on blocked route, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	guarded.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/auth/password", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on allowlisted route, got %d", rec.Code)
	}
}
