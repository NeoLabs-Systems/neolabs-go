package account

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/passhash"
	"github.com/NeoLabs-Systems/neolabs-go/pwpolicy"
	"github.com/NeoLabs-Systems/neolabs-go/servicemail"
	"github.com/NeoLabs-Systems/neolabs-go/userid"
)

// DefaultLoginLinkTTL is the lifetime of an admin-issued one-time login link.
const DefaultLoginLinkTTL = 15 * time.Minute

// LoginTokensSchema is the SQLite DDL for the single-use admin login links
// table shared across NeoLabs apps. Only SHA-256 digests of tokens are stored.
const LoginTokensSchema = `CREATE TABLE IF NOT EXISTS user_login_tokens (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id TEXT NOT NULL,
	created_by_user_id TEXT NOT NULL,
	token_hash TEXT NOT NULL UNIQUE,
	created_at TEXT NOT NULL DEFAULT (datetime('now')),
	expires_at TEXT NOT NULL,
	consumed_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_user_login_tokens_user ON user_login_tokens(user_id);`

// AdminEventKind names an administrative account lifecycle action.
type AdminEventKind string

const (
	AdminEventUserCreate    AdminEventKind = "user.create"
	AdminEventPasswordReset AdminEventKind = "user.password_reset"
	AdminEventLoginLink     AdminEventKind = "user.login_link"
)

// AdminEvent is reported to AdminProvisioner.OnAudit after a committed action.
type AdminEvent struct {
	Action    AdminEventKind
	ActorID   userid.ID
	SubjectID userid.ID
	Detail    map[string]any
}

// CreateUserInput is the validated payload for admin-initiated user creation.
type CreateUserInput struct {
	Username    string
	Email       string
	DisplayName string
	Password    string
	Admin       bool
	Extra       map[string]any
}

// CreateUserResult is returned by AdminProvisioner.CreateUser.
// TemporaryPassword is non-empty only when the server generated one; callers
// must return it once and never log it.
type CreateUserResult struct {
	Account            Account
	TemporaryPassword  string
	MustChangePassword bool
	// User is an optional app-specific representation returned by InsertUser.
	User any
}

// ResetPasswordInput is the payload for admin-initiated password resets.
type ResetPasswordInput struct {
	Password           string
	MustChangePassword *bool
}

// ResetPasswordResult is returned by AdminProvisioner.ResetPassword.
type ResetPasswordResult struct {
	Account            Account
	TemporaryPassword  string
	MustChangePassword bool
}

// LoginLinkResult is returned by AdminProvisioner.CreateLoginLink.
type LoginLinkResult struct {
	Account   Account
	Token     string
	Link      string
	ExpiresAt time.Time
}

// AdminProvisioner implements admin-initiated account creation, password
// resets, and single-use login links. Each app supplies small hooks for its
// own users table, password validation, and session revocation.
type AdminProvisioner struct {
	// DB is the writer database holding user_login_tokens.
	DB        *sql.DB
	Directory Directory
	Revoker   Revoker

	// HashPassword hashes a plaintext password. Defaults to passhash.Hash with
	// passhash.DefaultCost when nil.
	HashPassword func(password string) (string, error)

	// ValidatePassword checks an explicitly supplied password. When nil, a
	// minimum length of 12 characters is enforced.
	ValidatePassword func(password string, in CreateUserInput) error

	// InsertUser persists the new account and returns the created Account and
	// an optional app-specific representation (e.g. PublicUser). Implementations
	// should return ErrUsernameTaken / ErrEmailTaken on uniqueness conflicts.
	InsertUser func(ctx context.Context, in CreateUserInput, passwordHash string, mustChange bool) (Account, any, error)

	// SetPassword updates the account's password hash and must_change_password
	// flag in the app's database.
	SetPassword func(ctx context.Context, id userid.ID, passwordHash string, mustChange bool) error

	// RequireEmail makes an email address mandatory during admin user creation.
	RequireEmail bool

	// PublicURL is the configured external base URL used to build login links.
	// When empty, the origin passed to CreateLoginLink is used.
	PublicURL string

	// LoginLinkPath is appended to the base URL when building login links.
	// Defaults to "/app/" (producing "<base>/app/?login=<token>").
	LoginLinkPath string

	// LoginLinkTTL is how long a one-time login link remains valid.
	// Defaults to DefaultLoginLinkTTL (15 minutes).
	LoginLinkTTL time.Duration

	// OnAudit is called after a committed admin provisioning action.
	OnAudit func(ctx context.Context, ev AdminEvent)

	// Now overrides the clock for tests.
	Now func() time.Time

	Log *slog.Logger
}

func (p *AdminProvisioner) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *AdminProvisioner) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

func (p *AdminProvisioner) hash(password string) (string, error) {
	if p.HashPassword != nil {
		return p.HashPassword(password)
	}
	return passhash.Hash(password, passhash.DefaultCost)
}

func (p *AdminProvisioner) validatePassword(password string, in CreateUserInput) error {
	if len(password) > 1024 {
		return ErrPasswordTooLong
	}
	if p.ValidatePassword != nil {
		return p.ValidatePassword(password, in)
	}
	if len(password) < 12 {
		return ErrWeakPassword
	}
	return nil
}

func (p *AdminProvisioner) audit(ctx context.Context, ev AdminEvent) {
	if p.OnAudit != nil {
		p.OnAudit(ctx, ev)
	}
}

// GenerateTemporaryPassword produces a 24-character cryptographically random
// password that satisfies pwpolicy and length >= 12 rules across all apps.
func GenerateTemporaryPassword() (string, error) {
	const (
		upper  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		lower  = "abcdefghijkmnopqrstuvwxyz"
		digits = "23456789"
		symbol = "!@#$%^&*-_=+"
		all    = upper + lower + digits + symbol
		length = 24
	)
	pick := func(set string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		if err != nil {
			return 0, err
		}
		return set[n.Int64()], nil
	}
	for range 8 {
		buf := make([]byte, length)
		var err error
		if buf[0], err = pick(upper); err != nil {
			return "", fmt.Errorf("account: temp password: %w", err)
		}
		if buf[1], err = pick(lower); err != nil {
			return "", fmt.Errorf("account: temp password: %w", err)
		}
		if buf[2], err = pick(digits); err != nil {
			return "", fmt.Errorf("account: temp password: %w", err)
		}
		if buf[3], err = pick(symbol); err != nil {
			return "", fmt.Errorf("account: temp password: %w", err)
		}
		for i := 4; i < length; i++ {
			if buf[i], err = pick(all); err != nil {
				return "", fmt.Errorf("account: temp password: %w", err)
			}
		}
		// Fisher-Yates shuffle with crypto/rand.
		for i := length - 1; i > 0; i-- {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
			if err != nil {
				return "", fmt.Errorf("account: temp password: %w", err)
			}
			j := int(n.Int64())
			buf[i], buf[j] = buf[j], buf[i]
		}
		candidate := string(buf)
		if pwpolicy.Evaluate(candidate, pwpolicy.Context{}).IsAcceptable {
			return candidate, nil
		}
	}
	return "", errors.New("account: could not generate acceptable temporary password")
}

// CreateUser validates input, hashes or generates a one-time password, inserts
// the account via InsertUser, and emits a user.create audit event.
func (p *AdminProvisioner) CreateUser(ctx context.Context, actorID userid.ID, in CreateUserInput) (*CreateUserResult, error) {
	if p.InsertUser == nil {
		return nil, errors.New("account: InsertUser hook is not configured")
	}
	in.Username = strings.TrimSpace(in.Username)
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	if len(in.Username) < 3 || len(in.Username) > 64 {
		return nil, ErrInvalidUsername
	}
	if in.Email != "" {
		addr, err := mail.ParseAddress(in.Email)
		if err != nil || addr.Address != in.Email {
			return nil, ErrInvalidEmail
		}
	} else if p.RequireEmail {
		return nil, ErrInvalidEmail
	}
	if len([]rune(in.DisplayName)) > 80 {
		in.DisplayName = string([]rune(in.DisplayName)[:80])
	}
	if in.DisplayName == "" {
		in.DisplayName = in.Username
	}

	var tempPassword string
	mustChange := false
	password := in.Password
	if password == "" {
		var err error
		tempPassword, err = GenerateTemporaryPassword()
		if err != nil {
			return nil, err
		}
		password = tempPassword
		mustChange = true
	} else {
		if err := p.validatePassword(password, in); err != nil {
			return nil, err
		}
	}

	hash, err := p.hash(password)
	if err != nil {
		return nil, err
	}
	acc, userObj, err := p.InsertUser(ctx, in, hash, mustChange)
	if err != nil {
		return nil, err
	}
	p.audit(ctx, AdminEvent{
		Action:    AdminEventUserCreate,
		ActorID:   actorID,
		SubjectID: acc.ID,
		Detail: map[string]any{
			"admin":              in.Admin,
			"generatedPassword":  tempPassword != "",
			"mustChangePassword": mustChange,
		},
	})
	return &CreateUserResult{
		Account:            acc,
		TemporaryPassword:  tempPassword,
		MustChangePassword: mustChange,
		User:               userObj,
	}, nil
}

// ResetPassword sets a new password for targetID (or generates a one-time
// temporary password when in.Password is empty), revokes all sessions for the
// target, and emits a user.password_reset audit event.
func (p *AdminProvisioner) ResetPassword(ctx context.Context, actorID, targetID userid.ID, in ResetPasswordInput) (*ResetPasswordResult, error) {
	if p.SetPassword == nil || p.Directory == nil {
		return nil, errors.New("account: ResetPassword hooks are not configured")
	}
	if actorID == targetID {
		return nil, ErrResetSelf
	}
	target, err := p.Directory.Account(ctx, targetID)
	if err != nil {
		return nil, err
	}

	var tempPassword string
	password := in.Password
	mustChange := false
	if password == "" {
		tempPassword, err = GenerateTemporaryPassword()
		if err != nil {
			return nil, err
		}
		password = tempPassword
		mustChange = true
		if in.MustChangePassword != nil {
			mustChange = *in.MustChangePassword
		}
	} else {
		if err := p.validatePassword(password, CreateUserInput{
			Username: target.Username,
			Email:    target.Email,
		}); err != nil {
			return nil, err
		}
		if in.MustChangePassword != nil {
			mustChange = *in.MustChangePassword
		}
	}

	hash, err := p.hash(password)
	if err != nil {
		return nil, err
	}
	if err := p.SetPassword(ctx, target.ID, hash, mustChange); err != nil {
		return nil, err
	}
	if p.Revoker != nil {
		if err := p.Revoker.DestroyForUser(ctx, string(target.ID)); err != nil {
			p.log().Error("account: revoke sessions after admin password reset", "user", target.ID, "err", err)
		}
	}
	p.audit(ctx, AdminEvent{
		Action:    AdminEventPasswordReset,
		ActorID:   actorID,
		SubjectID: target.ID,
		Detail: map[string]any{
			"generatedPassword":  tempPassword != "",
			"mustChangePassword": mustChange,
		},
	})
	return &ResetPasswordResult{
		Account:            target,
		TemporaryPassword:  tempPassword,
		MustChangePassword: mustChange,
	}, nil
}

// CreateLoginLink mints a single-use, short-TTL login link for targetID.
// Earlier unused login links for the same account are retired.
func (p *AdminProvisioner) CreateLoginLink(ctx context.Context, actorID, targetID userid.ID, origin string) (*LoginLinkResult, error) {
	if p.DB == nil || p.Directory == nil {
		return nil, errors.New("account: CreateLoginLink hooks are not configured")
	}
	if actorID == targetID {
		return nil, ErrLoginLinkSelf
	}
	target, err := p.Directory.Account(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if target.Disabled {
		return nil, ErrAccountDisabled
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("account: login link token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	ttl := p.LoginLinkTTL
	if ttl <= 0 {
		ttl = DefaultLoginLinkTTL
	}
	expires := p.now().UTC().Add(ttl)
	expiresSQL := servicemail.SQLiteTime(expires)

	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`UPDATE user_login_tokens SET consumed_at = COALESCE(consumed_at, datetime('now'))
		 WHERE user_id = ? AND consumed_at IS NULL`,
		string(target.ID)); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO user_login_tokens (user_id, created_by_user_id, token_hash, expires_at) VALUES (?, ?, ?, ?)`,
		string(target.ID), string(actorID), passhash.DigestToken(token), expiresSQL); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	base := strings.TrimRight(strings.TrimSpace(p.PublicURL), "/")
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(origin), "/")
	}
	path := p.LoginLinkPath
	if path == "" {
		path = "/app/"
	}
	link := fmt.Sprintf("%s%s?login=%s", base, path, url.QueryEscape(token))

	p.audit(ctx, AdminEvent{
		Action:    AdminEventLoginLink,
		ActorID:   actorID,
		SubjectID: target.ID,
		Detail:    map[string]any{"expiresAt": expires.Format(time.RFC3339)},
	})
	return &LoginLinkResult{
		Account:   target,
		Token:     token,
		Link:      link,
		ExpiresAt: expires,
	}, nil
}

// RedeemLoginLink atomically consumes a single-use login token and returns the
// target Account if the token is valid, unexpired, unused, and the account is
// enabled.
func (p *AdminProvisioner) RedeemLoginLink(ctx context.Context, token string) (Account, error) {
	if p.DB == nil || p.Directory == nil {
		return Account{}, errors.New("account: RedeemLoginLink hooks are not configured")
	}
	token = strings.TrimSpace(token)
	if len(token) < 16 || len(token) > 256 {
		return Account{}, ErrLoginLinkInvalid
	}
	nowSQL := servicemail.SQLiteTime(p.now())
	digest := passhash.DigestToken(token)

	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback()

	var id int64
	var userID string
	err = tx.QueryRowContext(ctx,
		`SELECT id, user_id FROM user_login_tokens
		 WHERE token_hash = ? AND consumed_at IS NULL AND expires_at > ?`,
		digest, nowSQL).Scan(&id, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrLoginLinkInvalid
	}
	if err != nil {
		return Account{}, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE user_login_tokens SET consumed_at = ? WHERE id = ? AND consumed_at IS NULL AND expires_at > ?`,
		nowSQL, id, nowSQL)
	if err != nil {
		return Account{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Account{}, err
	}
	if affected != 1 {
		return Account{}, ErrLoginLinkInvalid
	}
	if err := tx.Commit(); err != nil {
		return Account{}, err
	}

	acc, err := p.Directory.Account(ctx, userid.ID(userID))
	if errors.Is(err, ErrNotFound) {
		return Account{}, ErrLoginLinkInvalid
	}
	if err != nil {
		return Account{}, err
	}
	if acc.Disabled {
		return Account{}, ErrAccountDisabled
	}
	return acc, nil
}
