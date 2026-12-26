package neorouter

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/apperr"
	"github.com/NeoLabs-Systems/neolabs-go/ssrf"
)

// "Connect NeoRouter" is NeoRouter's OAuth 2.0 device flow (RFC 8628): the
// person approves the app in NeoRouter while this server polls for the key. No
// callback has to reach the app, so a router on the home network works the
// same as a public one.

const (
	signInLifetime = 10 * time.Minute
	signInTimeout  = 15 * time.Second
	// saveTimeout covers the app storing a new key, which may ask the router
	// for its offer.
	saveTimeout    = time.Minute
	maxOAuthAnswer = 64 << 10
	maxKeyLength   = 8192
)

// States of a sign-in.
const (
	SignInPending   = "pending"
	SignInCompleted = "completed"
	SignInFailed    = "failed"
)

// SignIn asks for a connection.
type SignIn struct {
	// Owner is the account that starts the sign-in and may follow it.
	Owner string
	// Scope is whose connection it becomes. Only an operator may ask for
	// ScopeServer, whose router may be on a private network.
	Scope   string
	Address string
	// Save stores the new connection, which has every role.
	Save func(ctx context.Context, conn *Connection) error
}

// SignInStarted is what the person needs to approve the app.
type SignInStarted struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	UserCode string `json:"userCode"`
}

// SignInStatus is where a sign-in stands; Error says why it failed.
type SignInStatus struct {
	Status string  `json:"status"`
	Error  *string `json:"error"`
}

type signIn struct {
	SignIn
	apiBase    string
	trusted    bool
	deviceCode string
	interval   time.Duration
	expiresAt  time.Time
	status     string
	problem    string
}

type oauthAnswer struct {
	DeviceCode              string  `json:"device_code"`
	UserCode                string  `json:"user_code"`
	VerificationURI         string  `json:"verification_uri"`
	VerificationURIComplete string  `json:"verification_uri_complete"`
	ExpiresIn               float64 `json:"expires_in"`
	Interval                float64 `json:"interval"`
	AccessToken             string  `json:"access_token"`
	Error                   string  `json:"error"`
	ErrorDescription        string  `json:"error_description"`
}

// BeginSignIn starts a sign-in. Its errors are *apperr.Error, written for the
// person.
func (c *Client) BeginSignIn(ctx context.Context, in SignIn) (SignInStarted, error) {
	router := Connection{APIBase: APIBase(in.Address)}
	if router.APIBase == "" {
		return SignInStarted{}, apperr.New(http.StatusBadRequest, "Enter the address of your NeoRouter, for example https://router.example.com.", "NEOROUTER_BAD_ADDRESS")
	}
	name := c.o.AppName
	if host, err := c.o.Hostname(); err == nil && host != "" {
		name += " (" + host + ")"
	}
	trusted := in.Scope == ScopeServer || c.isServers(router.APIBase)
	answer, status, err := c.postOAuth(ctx, trusted, router.Origin()+"/oauth/device/code", url.Values{
		"client_id": {c.o.ClientID}, "client_name": {name}, "scope": {c.o.Roles.scopes()},
	})
	if err != nil {
		return SignInStarted{}, apperr.New(http.StatusBadRequest, "Could not reach NeoRouter at "+router.Origin()+".", "NEOROUTER_UNREACHABLE")
	}
	link := answer.VerificationURIComplete
	if link == "" {
		link = answer.VerificationURI
	}
	// The person's browser opens the link, so only a web address will do.
	_, linkErr := ssrf.CheckURL(link)
	if status < 200 || status >= 300 || answer.DeviceCode == "" || linkErr != nil {
		return SignInStarted{}, apperr.New(http.StatusBadRequest, router.Origin()+" did not answer like a NeoRouter. Check the address.", "NEOROUTER_NOT_A_ROUTER")
	}
	var random [18]byte
	_, _ = rand.Read(random[:])
	id := hex.EncodeToString(random[:])
	flow := &signIn{
		SignIn: in, apiBase: router.APIBase, trusted: trusted, deviceCode: answer.DeviceCode,
		interval:  seconds(answer.Interval, 5*time.Second, time.Second, time.Minute),
		expiresAt: c.o.Now().Add(seconds(answer.ExpiresIn, signInLifetime, 0, signInLifetime)),
		status:    SignInPending,
	}
	c.mu.Lock()
	c.pruneSignIns()
	c.signIns[id] = flow
	c.mu.Unlock()
	c.inBackground(func(ctx context.Context) { c.follow(ctx, flow) })
	return SignInStarted{ID: id, URL: link, UserCode: answer.UserCode}, nil
}

// seconds reads a duration of an OAuth answer; 0 means it was left out.
func seconds(value float64, missing, least, most time.Duration) time.Duration {
	if value <= 0 {
		return missing
	}
	return max(least, time.Duration(min(value, most.Seconds())*float64(time.Second)))
}

// SignInStatus tells owner how a sign-in they started stands. A finished one is
// told once.
func (c *Client) SignInStatus(id, owner string) (SignInStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneSignIns()
	flow := c.signIns[id]
	if flow == nil || flow.Owner != owner {
		return SignInStatus{}, false
	}
	if flow.status != SignInPending {
		delete(c.signIns, id)
	}
	out := SignInStatus{Status: flow.status}
	if flow.problem != "" {
		out.Error = &flow.problem
	}
	return out, true
}

// pruneSignIns drops sign-ins nobody asked about since they expired. The caller
// holds c.mu.
func (c *Client) pruneSignIns() {
	for id, flow := range c.signIns {
		if c.o.Now().After(flow.expiresAt.Add(signInLifetime)) {
			delete(c.signIns, id)
		}
	}
}

// follow polls for the key until the sign-in ends.
func (c *Client) follow(ctx context.Context, flow *signIn) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(flow.interval):
		}
		if !c.o.Now().Before(flow.expiresAt) {
			c.finish(flow, "The sign-in expired. Start again.")
			return
		}
		router := Connection{APIBase: flow.apiBase}
		answer, status, err := c.postOAuth(ctx, flow.trusted, router.Origin()+"/oauth/token", url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {flow.deviceCode}, "client_id": {c.o.ClientID},
		})
		switch {
		case err != nil || status >= 500 || answer.Error == "authorization_pending":
		case answer.Error == "slow_down":
			flow.interval += 5 * time.Second
		case answer.Error == "access_denied":
			c.finish(flow, "The connection was declined in NeoRouter.")
			return
		case status >= 200 && status < 300 && answer.AccessToken != "":
			if err := c.save(ctx, flow, strings.TrimSpace(answer.AccessToken)); err != nil {
				c.o.Log.Error("NeoRouter connection could not be saved", "error", err)
				c.finish(flow, "The NeoRouter connection could not be saved.")
				return
			}
			c.finish(flow, "")
			return
		case answer.ErrorDescription != "":
			c.finish(flow, answer.ErrorDescription)
			return
		default:
			c.finish(flow, "NeoRouter did not hand out a key.")
			return
		}
	}
}

func (c *Client) save(ctx context.Context, flow *signIn, key string) error {
	// Apps keep the key in an env file, so it may not carry control characters.
	if key == "" || len(key) > maxKeyLength || strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return errors.New("the key is malformed")
	}
	ctx, cancel := context.WithTimeout(ctx, saveTimeout)
	defer cancel()
	return flow.Save(ctx, &Connection{Scope: flow.Scope, APIBase: flow.apiBase, APIKey: key, Roles: c.o.Roles.Names()})
}

func (c *Client) finish(flow *signIn, problem string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	flow.status, flow.problem = SignInCompleted, problem
	if problem != "" {
		flow.status = SignInFailed
	}
}

func (c *Client) postOAuth(ctx context.Context, trusted bool, endpoint string, form url.Values) (answer oauthAnswer, status int, err error) {
	ctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return answer, 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpFor(trusted).Do(req)
	if err != nil {
		return answer, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthAnswer))
	if err != nil {
		return answer, 0, err
	}
	// A body that is not JSON reads as an empty answer.
	_ = json.Unmarshal(raw, &answer)
	return answer, resp.StatusCode, nil
}
