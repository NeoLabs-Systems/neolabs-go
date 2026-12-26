package neorouter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/oauthclient"
	"github.com/NeoLabs-Systems/neolabs-go/ssrf"
)

const (
	defaultTimeout  = 30 * time.Second
	defaultMaxBytes = 4 << 20
	// maxCallTimeout bounds every request; each call sets its own, shorter one.
	maxCallTimeout = 5 * time.Minute
)

// codeExtensionOff is how NeoRouter answers for a feature that is switched off
// under its Extensions.
const codeExtensionOff = "EXTENSION_OFF"

// APIError is an answer of NeoRouter other than 2xx.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return "NeoRouter: " + e.Message
	}
	return fmt.Sprintf("NeoRouter: HTTP %d", e.Status)
}

// HTTPStatus is the status NeoRouter answered with.
func (e *APIError) HTTPStatus() int { return e.Status }

// ExtensionOff reports a feature, such as email or sandboxes, that is switched
// off under Extensions in NeoRouter.
func ExtensionOff(err error) bool {
	var api *APIError
	return errors.As(err, &api) && api.Code == codeExtensionOff
}

// CallOptions describe one API request. The zero value is a GET.
type CallOptions struct {
	Method string
	// Body is sent as JSON.
	Body             any
	Timeout          time.Duration // default 30s
	MaxResponseBytes int64         // default 4 MiB
}

// Do sends one request to the API at apiBase. Path starts with a slash and
// follows the /v1.
func Do(ctx context.Context, client *http.Client, apiBase, apiKey, path string, o CallOptions) ([]byte, http.Header, error) {
	if apiBase == "" || apiKey == "" {
		return nil, nil, &APIError{Status: http.StatusBadRequest, Message: "NeoRouter is not connected"}
	}
	if o.Method == "" {
		o.Method = http.MethodGet
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.MaxResponseBytes <= 0 {
		o.MaxResponseBytes = defaultMaxBytes
	}
	var body io.Reader
	if o.Body != nil {
		raw, err := json.Marshal(o.Body)
		if err != nil {
			return nil, nil, fmt.Errorf("NeoRouter: encode request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, o.Method, apiBase+path, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("NeoRouter could not be reached: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, o.MaxResponseBytes+1))
	if err != nil {
		return nil, resp.Header, fmt.Errorf("NeoRouter: read answer: %w", err)
	}
	if int64(len(data)) > o.MaxResponseBytes {
		return nil, resp.Header, fmt.Errorf("NeoRouter: response exceeded %d bytes", o.MaxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var failure struct {
			Error struct {
				Message string `json:"message"`
				Code    any    `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &failure)
		code, _ := failure.Error.Code.(string)
		return nil, resp.Header, &APIError{Status: resp.StatusCode, Code: code, Message: oauthclient.SanitizeRemote(failure.Error.Message)}
	}
	return data, resp.Header, nil
}

// decode reads an answer into out.
func decode(raw []byte, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("NeoRouter: read answer: %w", err)
	}
	return nil
}

// Options describe the app.
type Options struct {
	// ClientID and AppName are how the app signs in: "neoagent", "NeoAgent".
	ClientID, AppName string
	Roles             Roles
	// Server is the operator's own connection, or nil. Only that router may be
	// on a private network, whoever's key is used with it.
	Server func() *Connection
	// AllowPrivate lets people connect routers on a private network too.
	AllowPrivate bool
	// HTTPClient replaces the guarded clients, for tests.
	HTTPClient *http.Client
	Hostname   func() (string, error)
	Now        func() time.Time
	Log        *slog.Logger
}

// Client is an app's way to NeoRouters. Close it when the app stops.
type Client struct {
	o                 Options
	public, operators *http.Client

	mu      sync.Mutex
	offers  map[string]cachedOffer
	access  map[string]sandboxAccess
	signIns map[string]*signIn

	ctx        context.Context
	cancel     context.CancelFunc
	background sync.WaitGroup
}

// New makes an app's client.
func New(o Options) *Client {
	if o.Server == nil {
		o.Server = func() *Connection { return nil }
	}
	if o.Hostname == nil {
		o.Hostname = os.Hostname
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	c := &Client{
		o: o, public: o.HTTPClient, operators: o.HTTPClient,
		offers: map[string]cachedOffer{}, access: map[string]sandboxAccess{}, signIns: map[string]*signIn{},
	}
	if o.HTTPClient == nil {
		c.public = ssrf.NewClient(ssrf.Options{Timeout: maxCallTimeout, AllowPrivate: o.AllowPrivate})
		c.operators = ssrf.NewClient(ssrf.Options{Timeout: maxCallTimeout, AllowPrivate: true})
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	return c
}

// Close ends pending sign-ins and waits for background work.
func (c *Client) Close() {
	c.mu.Lock()
	c.cancel()
	c.mu.Unlock()
	c.background.Wait()
}

// inBackground runs work until Close. The caller must not hold c.mu.
func (c *Client) inBackground(work func(ctx context.Context)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() == nil {
		c.background.Go(func() { work(c.ctx) })
	}
}

// Trusts reports whether conn is the operator's own router, which may be on a
// private network.
func (c *Client) Trusts(conn *Connection) bool {
	return conn.Scope == ScopeServer || c.isServers(conn.APIBase)
}

func (c *Client) isServers(apiBase string) bool {
	server := c.o.Server()
	return server != nil && server.APIBase == apiBase
}

func (c *Client) httpFor(trusted bool) *http.Client {
	if trusted {
		return c.operators
	}
	return c.public
}

// Call sends one request through conn; see Do.
func (c *Client) Call(ctx context.Context, conn *Connection, path string, o CallOptions) ([]byte, http.Header, error) {
	if conn == nil {
		conn = &Connection{}
	}
	return Do(ctx, c.httpFor(c.Trusts(conn)), conn.APIBase, conn.APIKey, path, o)
}
