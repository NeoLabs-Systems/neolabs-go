package neorouter

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Why a connected NeoRouter refuses an app its sandboxes.
const (
	// RefusedOff: the extension is switched off in NeoRouter.
	RefusedOff = "off"
	// RefusedKey: the app's key may not use them.
	RefusedKey = "not_allowed"
	// RefusedUnsupported: this NeoRouter is too old to have them.
	RefusedUnsupported = "unsupported"
)

// Error codes of NeoRouter's sandbox API.
const (
	codeSandboxForbidden    = "SANDBOX_FORBIDDEN"
	codeSandboxNotFound     = "SANDBOX_NOT_FOUND"
	codeSandboxNotRunning   = "SANDBOX_NOT_RUNNING"
	codeSandboxProviderGone = "SANDBOX_PROVIDER_GONE"
	// codeSandboxResourceNotFound is a missing file, or on a command a
	// sandbox its cloud provider no longer has.
	codeSandboxResourceNotFound = "SANDBOX_RESOURCE_NOT_FOUND"
)

// Sandbox states NeoRouter reports for one that can take commands.
const (
	SandboxStarting = "starting"
	SandboxRunning  = "running"
)

const (
	// sandboxStartTimeout leaves NeoRouter time to try several providers.
	sandboxStartTimeout = 3 * time.Minute
	// sandboxCallMargin is what a command's request may take beyond the
	// command itself.
	sandboxCallMargin = 20 * time.Second
	// sandboxFileResponse fits NeoRouter's largest file (10 MB) as base64.
	sandboxFileResponse = 16 << 20

	sandboxAllowedTTL   = 5 * time.Minute
	sandboxRefusedTTL   = 30 * time.Second
	sandboxProbeTimeout = 4 * time.Second
)

// ErrSandboxGone is a sandbox that ended: idle, expired or stopped. Nothing
// ran, and its files are deleted.
var ErrSandboxGone = errors.New("the sandbox has ended")

// ErrSandboxFileNotFound is a file the sandbox does not have.
var ErrSandboxFileNotFound = errors.New("the file is not in the sandbox")

// Sandbox is a cloud sandbox as NeoRouter reports it.
type Sandbox struct {
	ID          string  `json:"id"`
	Status      string  `json:"status"`
	Provider    string  `json:"provider_label"`
	VCPUs       float64 `json:"vcpus"`
	MemoryMiB   int     `json:"memory_mib"`
	IdleSeconds int     `json:"idle_timeout_seconds"`
}

// Usable reports a sandbox that takes commands.
func (s Sandbox) Usable() bool { return s.Status == SandboxRunning || s.Status == SandboxStarting }

// Sandboxes are NeoRouter's cloud sandboxes through one connection. They are
// temporary: NeoRouter deletes one, files included, when it is stopped, was
// idle for its timeout or reached its longest life.
type Sandboxes struct {
	c    *Client
	conn *Connection
}

// Sandboxes are the sandboxes conn's key can use.
func (c *Client) Sandboxes(conn *Connection) *Sandboxes { return &Sandboxes{c: c, conn: conn} }

// Account is the connection's Account; a sandbox can only be reached through
// the account that made it.
func (s *Sandboxes) Account() string { return s.conn.Account() }

// Start makes a sandbox that NeoRouter deletes after idle, or sooner when the
// router's owner allows less.
func (s *Sandboxes) Start(ctx context.Context, idle time.Duration) (Sandbox, error) {
	return s.sandbox(ctx, "/sandboxes", CallOptions{
		Method:  http.MethodPost,
		Body:    map[string]any{"idle_timeout_seconds": int(idle.Seconds())},
		Timeout: sandboxStartTimeout,
	})
}

// Get reads a sandbox; ErrSandboxGone when NeoRouter does not know it.
func (s *Sandboxes) Get(ctx context.Context, id string) (Sandbox, error) {
	return s.sandbox(ctx, sandboxPath(id), CallOptions{})
}

// Stop deletes a sandbox and its files.
func (s *Sandboxes) Stop(ctx context.Context, id string) error {
	_, err := s.call(ctx, sandboxPath(id), CallOptions{Method: http.MethodDelete})
	return err
}

// Exec runs a short shell script and returns what it printed. NeoRouter ends
// a command after two minutes at the latest.
func (s *Sandboxes) Exec(ctx context.Context, id, script string, timeout time.Duration) (string, error) {
	raw, err := s.call(ctx, sandboxPath(id)+"/exec", CallOptions{
		Method:  http.MethodPost,
		Body:    map[string]any{"command": script, "timeout_seconds": int(timeout.Seconds())},
		Timeout: timeout + sandboxCallMargin,
	})
	if errors.Is(err, ErrSandboxFileNotFound) {
		return "", ErrSandboxGone
	}
	if err != nil {
		return "", err
	}
	var out struct {
		Stdout string `json:"stdout"`
	}
	err = decode(raw, &out)
	return out.Stdout, err
}

// ReadFile reads a file at an absolute path.
func (s *Sandboxes) ReadFile(ctx context.Context, id, path string) ([]byte, error) {
	raw, err := s.call(ctx, sandboxFilePath(id, path), CallOptions{Timeout: time.Minute, MaxResponseBytes: sandboxFileResponse})
	if err != nil {
		return nil, err
	}
	var file struct {
		Content []byte `json:"content"`
	}
	err = decode(raw, &file)
	return file.Content, err
}

// WriteFile writes a file at an absolute path.
func (s *Sandboxes) WriteFile(ctx context.Context, id, path string, data []byte) error {
	_, err := s.call(ctx, sandboxFilePath(id, path), CallOptions{
		Method:  http.MethodPut,
		Body:    map[string]any{"content": base64.StdEncoding.EncodeToString(data), "encoding": "base64"},
		Timeout: time.Minute,
	})
	return err
}

func sandboxPath(id string) string { return "/sandboxes/" + url.PathEscape(id) }

// sandboxFilePath keeps the leading slash of an absolute path by escaping it.
func sandboxFilePath(id, path string) string {
	return sandboxPath(id) + "/files/" + url.PathEscape(path)
}

func (s *Sandboxes) sandbox(ctx context.Context, path string, o CallOptions) (Sandbox, error) {
	raw, err := s.call(ctx, path, o)
	if err != nil {
		return Sandbox{}, err
	}
	var sb Sandbox
	if err := json.Unmarshal(raw, &sb); err != nil || sb.ID == "" {
		return Sandbox{}, errors.New("NeoRouter did not describe the sandbox.")
	}
	return sb, nil
}

// call sends one request, remembers whether NeoRouter lets the key use
// sandboxes and names the errors callers act on.
func (s *Sandboxes) call(ctx context.Context, path string, o CallOptions) ([]byte, error) {
	raw, _, err := s.c.Call(ctx, s.conn, path, o)
	refused := SandboxRefusal(err)
	var api *APIError
	if err == nil || refused != "" {
		s.remember(refused)
	}
	if refused != "" || !errors.As(err, &api) {
		return raw, err
	}
	switch api.Code {
	case codeSandboxNotFound, codeSandboxNotRunning, codeSandboxProviderGone:
		return nil, ErrSandboxGone
	case codeSandboxResourceNotFound:
		return nil, ErrSandboxFileNotFound
	}
	return nil, err
}

// SandboxRefusal is the Refused reason behind an error of the sandbox API, ""
// for any other error.
func SandboxRefusal(err error) string {
	var api *APIError
	if !errors.As(err, &api) {
		return ""
	}
	switch {
	case ExtensionOff(err):
		return RefusedOff
	case api.Code == codeSandboxForbidden:
		return RefusedKey
	case api.Status == http.StatusNotFound && !strings.HasPrefix(api.Code, "SANDBOX_"):
		return RefusedUnsupported
	}
	return ""
}

// sandboxAccess is what NeoRouter last said about one key's sandboxes.
type sandboxAccess struct {
	refused   string
	expiresAt time.Time
}

func (s *Sandboxes) remember(refused string) {
	ttl := sandboxAllowedTTL
	if refused != "" {
		ttl = sandboxRefusedTTL
	}
	s.rememberFor(refused, ttl)
}

func (s *Sandboxes) rememberFor(refused string, ttl time.Duration) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	s.c.access[s.Account()] = sandboxAccess{refused: refused, expiresAt: s.c.o.Now().Add(ttl)}
}

func (s *Sandboxes) known() (sandboxAccess, bool) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	known, ok := s.c.access[s.Account()]
	return known, ok
}

// Refusal is why NeoRouter refuses this key its sandboxes, "" while it does
// not. It answers from memory and asks again in the background, so building a
// prompt or a status never waits for NeoRouter after the first time. A router
// out of reach refuses nothing: that passes by itself.
func (s *Sandboxes) Refusal(ctx context.Context) string {
	known, ok := s.known()
	if !ok {
		refused, _ := s.probe(ctx)
		return refused
	}
	if s.c.o.Now().After(known.expiresAt) {
		// Whoever asks meanwhile gets the known answer.
		s.rememberFor(known.refused, sandboxRefusedTTL)
		s.c.inBackground(func(ctx context.Context) { _, _ = s.probe(ctx) })
	}
	return known.refused
}

// probe asks NeoRouter whether this key may use sandboxes.
func (s *Sandboxes) probe(ctx context.Context) (refused string, err error) {
	_, err = s.call(ctx, "/sandboxes", CallOptions{Timeout: sandboxProbeTimeout})
	if refused = SandboxRefusal(err); refused == "" && err != nil {
		known, _ := s.known()
		s.rememberFor(known.refused, sandboxRefusedTTL)
	}
	return refused, err
}
