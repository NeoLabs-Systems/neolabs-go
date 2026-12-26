package neorouter

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/apperr"
)

var testRoles = Roles{
	{"chat", KindChat}, {"system_one", KindDecision}, {"live", KindLive}, {"sandbox", KindSandbox},
}

// inMemory answers requests without a network, so tests can run on a fake clock.
type inMemory http.HandlerFunc

func (h inMemory) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if r.Body == nil {
		r.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	h(rec, r)
	if rec.Code == http.StatusTeapot {
		return nil, errors.New("connection refused")
	}
	return rec.Result(), nil
}

func newTestClient(t *testing.T, o Options, h http.HandlerFunc) *Client {
	o.ClientID, o.AppName, o.Roles = "testapp", "TestApp", testRoles
	o.Log = slog.New(slog.DiscardHandler)
	o.Hostname = func() (string, error) { return "box", nil }
	if h != nil {
		o.HTTPClient = &http.Client{Transport: inMemory(h)}
	}
	c := New(o)
	t.Cleanup(c.Close)
	return c
}

func answer(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func TestAPIBase(t *testing.T) {
	for address, want := range map[string]string{
		" router.local:3333 ":                "https://router.local:3333/v1",
		"http://router.example.com:80/app/":  "http://router.example.com/v1",
		"HTTPS://Router.Example.com:443":     "https://router.example.com/v1",
		"http://router.example.com:443":      "http://router.example.com:443/v1",
		"https://router.example.com/v1":      "https://router.example.com/v1",
		"http://[::1]:8080":                  "http://[::1]:8080/v1",
		"http://192.168.1.4:3333":            "http://192.168.1.4:3333/v1",
		"http://neo_router:3333":             "http://neo_router:3333/v1",
		"https://bücher.example":             "https://xn--bcher-kva.example/v1",
		"https://user:pass@router.example.x": "",
		"https://router.example.com:99999":   "",
		"https://":                           "",
		"":                                   "",
	} {
		if got := APIBase(address); got != want {
			t.Errorf("APIBase(%q) = %q, want %q", address, got, want)
		}
	}
}

func TestServerConnectionInTheEnvironment(t *testing.T) {
	env := map[string]string{}
	get := func(name string) string { return env[name] }
	mail := ServerMail(get)
	if FromEnv(get, testRoles) != nil {
		t.Fatal("connected without an address")
	}
	if base, key := mail(context.Background()); base != "" || key != "" {
		t.Fatalf("mail while not connected: %q %q", base, key)
	}
	env[EnvBaseURL], env[EnvAPIKey] = "router.example.com", " key "
	conn := FromEnv(get, testRoles)
	if conn == nil || conn.Origin() != "https://router.example.com" || conn.APIKey != "key" || !slices.Equal(conn.Roles, testRoles.Names()) {
		t.Fatalf("unset roles: %+v", conn)
	}
	if base, key := mail(context.Background()); base != "https://router.example.com/v1" || key != "key" {
		t.Fatalf("mail: %q %q", base, key)
	}
	for _, roles := range [][]string{{"chat", "live"}, {}} {
		conn.Roles = roles
		maps.Copy(env, Env(conn))
		if got := FromEnv(get, testRoles); !slices.Equal(got.Roles, roles) || got.HasRole("system_one") {
			t.Fatalf("roles %v came back as %v", roles, got.Roles)
		}
	}
	maps.Copy(env, Env(nil))
	if FromEnv(get, testRoles) != nil {
		t.Fatal("still connected after clearing")
	}
	if got := testRoles.Pick([]string{"live", " chat", "unknown"}); !slices.Equal(got, []string{"chat", "live"}) {
		t.Fatalf("picked %v", got)
	}
}

func TestOnlyTheOperatorsRouterMayBePrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, `{"data":[]}`) }))
	defer srv.Close()
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a person's private address was contacted") }))
	defer other.Close()
	server := Connect(ScopeServer, srv.URL, "key", nil)
	c := newTestClient(t, Options{Server: func() *Connection { return server }}, nil)
	for _, conn := range []*Connection{server, Connect(ScopeUser, srv.URL, "own-key", nil)} {
		if _, err := c.ListModels(t.Context(), conn, KindChat); err != nil {
			t.Fatalf("%s key: %v", conn.Scope, err)
		}
	}
	if _, err := c.ListModels(t.Context(), Connect(ScopeUser, other.URL, "key", nil), KindChat); err == nil {
		t.Fatal("private address accepted")
	}
	if _, err := c.BeginSignIn(t.Context(), SignIn{Scope: ScopeUser, Address: other.URL}); err == nil {
		t.Fatal("sign-in at a private address accepted")
	}
	if _, err := c.ListModels(t.Context(), nil, KindChat); err == nil {
		t.Fatal("called without a connection")
	}
}

func TestOfferAndWork(t *testing.T) {
	sandboxes := `{"error":{"message":"Turned off.","code":"EXTENSION_OFF"}}`
	calls := make(chan struct{}, 100)
	c := newTestClient(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		calls <- struct{}{}
		if r.Header.Get("Authorization") != "Bearer key" {
			answer(w, 401, `{"error":{"message":"Bad key: Bearer abcdef","code":"unauthorized"}}`)
			return
		}
		switch r.URL.Path + "?" + r.URL.Query().Get("type") {
		case "/v1/models?chat":
			answer(w, 200, `{"data":[{"id":"auto"},{"id":"a","priceTier":"free"}],"neorouter":{"not_allowed_for_key":{"free":1,"plan":2}}}`)
		case "/v1/models?moderation":
			answer(w, 200, `{"data":[{"id":"d","neorouter":{"decision":true}},{"id":"safety"}],"neorouter":{"not_allowed_for_key":{"free":9,"decision_models":{"paid":3}}}}`)
		case "/v1/models?live":
			answer(w, 200, `{"data":[{"id":"l","neorouter":{"protocols":["gemini_live"]}},{"id":"m","neorouter":{"protocols":["gemini_live"]}}]}`)
		case "/v1/sandboxes?":
			answer(w, 403, sandboxes)
		case "/v1/embeddings?":
			w.Header().Set("x-neorouter-embedding-pin", "e5:2")
			answer(w, 200, `{"model":"host/e5","data":[{"embedding":[0.1,0.2]}]}`)
		case "/v1/search?":
			answer(w, 200, `{"results":[{"title":"Go","url":"https://go.dev","snippet":"Go lang"}]}`)
		case "/v1/images/generations?":
			answer(w, 200, `{"data":[{"b64_json":"aW1n"},{}]}`)
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	})
	conn := Connect(ScopeUser, "router.example.com", "key", testRoles.Names())
	offer, err := c.DescribeOffer(t.Context(), conn, false)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"roles":{"chat":1,"live":2,"system_one":1},"notAllowed":{"chat":3,"live":0,"system_one":3},"liveProtocols":["gemini_live"],"unavailable":{"sandbox":"off"}}`
	if got, _ := json.Marshal(offer); string(got) != want {
		t.Fatalf("offer = %s", got)
	}
	asked := len(calls)
	if again, _ := c.DescribeOffer(t.Context(), conn, false); again != offer || len(calls) != asked {
		t.Fatal("the offer was not remembered")
	}
	if models, err := c.ListModels(t.Context(), conn, KindChat); err != nil || models[1].Raw["priceTier"] != "free" {
		t.Fatalf("models = %+v, %v", models, err)
	}
	if e, err := c.Embed(t.Context(), conn, "hello", "query"); err != nil || e.Space != "e5:2" || e.ServedBy != "host/e5" || len(e.Vector) != 2 {
		t.Fatalf("embedding = %+v, %v", e, err)
	}
	if found, err := c.SearchWeb(t.Context(), conn, "golang", 5, "pw"); err != nil || len(found) != 1 || found[0] != (SearchResult{1, "Go", "https://go.dev", "Go lang"}) {
		t.Fatalf("search = %+v, %v", found, err)
	}
	if images, err := c.GenerateImages(t.Context(), conn, "a cat", 1); err != nil || !slices.Equal(images, []string{"aW1n"}) {
		t.Fatalf("images = %v, %v", images, err)
	}
	conn.APIKey = "wrong"
	var api *APIError
	if _, err := c.DescribeOffer(t.Context(), conn, true); !errors.As(err, &api) || api.Status != 401 || strings.Contains(err.Error(), "abcdef") {
		t.Fatalf("refused key: %v", err)
	}
}

// signInRouter approves after the given token answers.
func signInRouter(t *testing.T, tokens ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "testapp" {
			t.Errorf("client id %q", r.Form.Get("client_id"))
		}
		if r.URL.Path == "/oauth/device/code" {
			if r.Form.Get("scope") != "chat moderation live sandbox" || r.Form.Get("client_name") != "TestApp (box)" {
				t.Errorf("sign-in form %v", r.Form)
			}
			answer(w, 200, `{"device_code":"dc","user_code":"ABCD","verification_uri":"https://router.example/approve","interval":5,"expires_in":600}`)
			return
		}
		next := `{"error":"authorization_pending"}`
		if len(tokens) > 0 {
			next, tokens = tokens[0], tokens[1:]
		}
		switch {
		case next == "down":
			w.WriteHeader(http.StatusTeapot)
		case strings.Contains(next, "access_token"):
			answer(w, 200, next)
		default:
			answer(w, 400, next)
		}
	}
}

func TestSignIn(t *testing.T) {
	const key = `{"access_token":"nrt_new"}`
	for name, c := range map[string]struct {
		tokens  []string
		saveErr error
		after   time.Duration
		problem string
	}{
		"approved":     {tokens: []string{`{"error":"authorization_pending"}`, key}, after: 11 * time.Second},
		"slowed down":  {tokens: []string{`{"error":"slow_down"}`, key}, after: 16 * time.Second},
		"router away":  {tokens: []string{"down", key}, after: 11 * time.Second},
		"declined":     {tokens: []string{`{"error":"access_denied"}`}, after: 6 * time.Second, problem: "The connection was declined in NeoRouter."},
		"told why":     {tokens: []string{`{"error":"x","error_description":"No."}`}, after: 6 * time.Second, problem: "No."},
		"bad key":      {tokens: []string{`{"access_token":"a\nb"}`}, after: 6 * time.Second, problem: "The NeoRouter connection could not be saved."},
		"not saved":    {tokens: []string{key}, saveErr: errors.New("disk /secret/path"), after: 6 * time.Second, problem: "The NeoRouter connection could not be saved."},
		"not approved": {after: 11 * time.Minute, problem: "The sign-in expired. Start again."},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var saved *Connection
				client := newTestClient(t, Options{}, signInRouter(t, c.tokens...))
				started, err := client.BeginSignIn(t.Context(), SignIn{Owner: "1", Scope: ScopeUser, Address: "router.example",
					Save: func(_ context.Context, conn *Connection) error { saved = conn; return c.saveErr }})
				if err != nil || started.URL != "https://router.example/approve" || started.UserCode != "ABCD" {
					t.Fatalf("started = %+v, %v", started, err)
				}
				if st, ok := client.SignInStatus(started.ID, "1"); !ok || st.Status != SignInPending || st.Error != nil {
					t.Fatalf("status = %+v, %v", st, ok)
				}
				time.Sleep(c.after)
				synctest.Wait()
				if _, ok := client.SignInStatus(started.ID, "2"); ok {
					t.Fatal("someone else can follow the sign-in")
				}
				st, ok := client.SignInStatus(started.ID, "1")
				if c.problem != "" {
					if !ok || st.Status != SignInFailed || st.Error == nil || *st.Error != c.problem {
						t.Fatalf("status = %+v, %v", st, ok)
					}
				} else if !ok || st.Status != SignInCompleted || st.Error != nil || saved.APIKey != "nrt_new" ||
					saved.APIBase != "https://router.example/v1" || saved.Scope != ScopeUser || !slices.Equal(saved.Roles, testRoles.Names()) {
					t.Fatalf("status = %+v, %v; saved %+v", st, ok, saved)
				}
				if _, ok := client.SignInStatus(started.ID, "1"); ok {
					t.Fatal("a finished sign-in was told twice")
				}
			})
		})
	}
}

func TestSignInRefusals(t *testing.T) {
	reply := `<html>`
	c := newTestClient(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		if reply == "down" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		answer(w, 200, reply)
	})
	for _, test := range []struct{ address, reply, code string }{
		{"ftp://router.example", "", "NEOROUTER_BAD_ADDRESS"},
		{"router.example", "down", "NEOROUTER_UNREACHABLE"},
		{"router.example", "<html>", "NEOROUTER_NOT_A_ROUTER"},
		{"router.example", `{"device_code":"dc","verification_uri":"javascript:alert(1)"}`, "NEOROUTER_NOT_A_ROUTER"},
	} {
		reply = test.reply
		_, err := c.BeginSignIn(t.Context(), SignIn{Address: test.address})
		if refused, ok := apperr.As(err); !ok || refused.Code != test.code || refused.Status != http.StatusBadRequest {
			t.Errorf("%s answering %q: %v", test.address, test.reply, err)
		}
	}
}

func TestSandboxes(t *testing.T) {
	var status int
	var reply string
	var got *http.Request
	var body map[string]any
	c := newTestClient(t, Options{}, func(w http.ResponseWriter, r *http.Request) {
		got, body = r, nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		answer(w, status, reply)
	})
	boxes := c.Sandboxes(Connect(ScopeUser, "router.example", "key", nil))
	ctx := t.Context()

	status, reply = 201, `{"id":"s/1","status":"running","provider_label":"Fake","vcpus":2,"memory_mib":2048,"idle_timeout_seconds":600}`
	box, err := boxes.Start(ctx, 10*time.Minute)
	if err != nil || !box.Usable() || box.Provider != "Fake" || body["idle_timeout_seconds"] != 600.0 {
		t.Fatalf("start = %+v, %v (%v)", box, err, body)
	}
	status, reply = 200, `{"exit_code":0,"stdout":"hi\n"}`
	if out, err := boxes.Exec(ctx, box.ID, "echo hi", time.Minute); err != nil || out != "hi\n" || got.URL.EscapedPath() != "/v1/sandboxes/s%2F1/exec" || body["timeout_seconds"] != 60.0 {
		t.Fatalf("exec = %q, %v (%s %v)", out, err, got.URL, body)
	}
	reply = `{"content":"aGk=","encoding":"base64"}`
	if data, err := boxes.ReadFile(ctx, box.ID, "/home/a b"); err != nil || string(data) != "hi" || got.URL.EscapedPath() != "/v1/sandboxes/s%2F1/files/%2Fhome%2Fa%20b" {
		t.Fatalf("read = %q, %v (%s)", data, err, got.URL)
	}
	if err := boxes.WriteFile(ctx, box.ID, "/f", []byte("hi")); err != nil || got.Method != http.MethodPut || body["content"] != "aGk=" {
		t.Fatalf("write: %v (%s %v)", err, got.Method, body)
	}

	for _, test := range []struct {
		status  int
		code    string
		want    error
		refused string
	}{
		{404, "SANDBOX_NOT_FOUND", ErrSandboxGone, ""},
		{409, "SANDBOX_NOT_RUNNING", ErrSandboxGone, ""},
		{404, "SANDBOX_RESOURCE_NOT_FOUND", ErrSandboxFileNotFound, ""},
		{403, "EXTENSION_OFF", nil, RefusedOff},
		{403, "SANDBOX_FORBIDDEN", nil, RefusedKey},
		{404, "NOT_FOUND", nil, RefusedUnsupported},
	} {
		status, reply = test.status, `{"error":{"message":"No.","code":"`+test.code+`"}}`
		_, err := boxes.ReadFile(ctx, box.ID, "/f")
		if err == nil || test.want != nil && !errors.Is(err, test.want) || SandboxRefusal(err) != test.refused || boxes.Refusal(ctx) != test.refused {
			t.Errorf("%s: %v, refusal %q", test.code, err, boxes.Refusal(ctx))
		}
	}
	// A command on a sandbox its provider lost finds no sandbox, not no file.
	status, reply = 404, `{"error":{"code":"SANDBOX_RESOURCE_NOT_FOUND"}}`
	if _, err := boxes.Exec(ctx, box.ID, "true", time.Minute); !errors.Is(err, ErrSandboxGone) {
		t.Fatalf("exec in a lost sandbox: %v", err)
	}
}

// The known answer is given at once and refreshed behind the caller; a router
// out of reach changes nothing.
func TestSandboxRefusalIsRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		status, asked := 403, 0
		c := newTestClient(t, Options{}, func(w http.ResponseWriter, _ *http.Request) {
			asked++
			answer(w, status, `{"error":{"code":"EXTENSION_OFF"}}`)
		})
		boxes := c.Sandboxes(Connect(ScopeUser, "router.example", "key", nil))
		refusal := func(want string, wantAsked int) {
			t.Helper()
			got := boxes.Refusal(t.Context())
			synctest.Wait()
			if got != want || asked != wantAsked {
				t.Fatalf("refusal %q after %d requests, want %q after %d", got, asked, want, wantAsked)
			}
		}
		refusal(RefusedOff, 1)
		refusal(RefusedOff, 1)
		time.Sleep(sandboxRefusedTTL + time.Second)
		status = http.StatusTeapot
		refusal(RefusedOff, 2)
		time.Sleep(sandboxRefusedTTL + time.Second)
		status = 200
		refusal(RefusedOff, 3)
		refusal("", 3)
	})
}
