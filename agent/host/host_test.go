package host

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/agent"
	"github.com/NeoLabs-Systems/neolabs-go/apperr"
	"github.com/NeoLabs-Systems/neolabs-go/llm"
)

// script replays canned model turns; a turn may block until released.
type script struct {
	mu    sync.Mutex
	turns []llm.Result
	hold  chan struct{}
}

func (s *script) Chat(ctx context.Context, _ []llm.Message, _ []llm.Tool) (*llm.Result, error) {
	if s.hold != nil {
		select {
		case <-s.hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.turns) == 0 {
		return &llm.Result{Content: "(no more turns)"}, nil
	}
	next := s.turns[0]
	s.turns = s.turns[1:]
	return &next, nil
}

func call(name, args string) llm.Result {
	return llm.Result{ToolCalls: []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}}}
}

type rig struct {
	t       *testing.T
	host    *Host
	mux     *http.ServeMux
	model   *script
	store   *MemoryStore
	created int
	allowed bool
	after   int
}

func newRig(t *testing.T, turns ...llm.Result) *rig {
	t.Helper()
	r := &rig{t: t, mux: http.NewServeMux(), model: &script{turns: turns}, store: &MemoryStore{}, allowed: true}
	tools := agent.NewRegistry()
	tools.Add(agent.Tool{
		Name: "make_key", Write: true, Label: "Making a key",
		Params: map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}, "required": []string{"name"}},
		Confirm: func(args map[string]any) agent.Confirm {
			return agent.Confirm{Title: "Make key " + args["name"].(string), Rows: []agent.Row{{Label: "Models", Value: "free + plan"}}}
		},
		Run: func(context.Context, map[string]any) (agent.Result, error) {
			r.created++
			return agent.Result{Data: map[string]any{"ok": true}, UI: []agent.Element{agent.SecretUI("Key", "s3cret", "")}, Summary: "Made 1 key"}, nil
		},
	})
	r.host = New(Options{
		Tools: tools,
		Caller: func(req *http.Request, use bool) (Key, error) {
			user := req.Header.Get("X-User")
			if user == "" {
				return Key{}, apperr.New(http.StatusUnauthorized, "Sign in.", "AUTHENTICATION_REQUIRED")
			}
			if use && !r.allowed {
				return Key{}, apperr.New(http.StatusForbidden, "Not allowed.", "PERMISSION_DENIED")
			}
			return Key{User: user, Scope: "s"}, nil
		},
		Model:    func(*http.Request, Key) agent.Model { return r.model },
		Store:    r.store,
		Catalogs: map[string]*Catalog{"de": NewCatalog(map[string]string{"Making a key": "Key erstellen", "Make key {}": "Key {} erstellen", "Models": "Modelle", "free": "kostenlos", "plan": "Abo"})},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		LongPoll: 2 * time.Second,
	})
	r.host.Routes(r.mux, "/api/assistant")
	return r
}

func (r *rig) do(method, target, body string) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("X-User", "u")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.mux.ServeHTTP(w, req)
	return w
}

// settle reads events until the run ends.
func (r *rig) settle() View {
	r.t.Helper()
	var all View
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		w := r.do(http.MethodGet, "/api/assistant/events?after="+strconv.Itoa(r.after), "")
		var got View
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			r.t.Fatalf("events: %d %s", w.Code, w.Body.String())
		}
		all.Events = append(all.Events, got.Events...)
		r.after = got.Seq
		all.Pending, all.Running, all.Seq = got.Pending, got.Running, got.Seq
		if !got.Running {
			return all
		}
	}
	r.t.Fatal("run did not end")
	return all
}

func types(v View) string {
	var out []string
	for _, event := range v.Events {
		name := event.Type
		if event.Element != nil {
			name += ":" + event.Element.Type
		}
		out = append(out, name)
	}
	return strings.Join(out, " ")
}

func TestApprovalRunsTheCallAndShowsTheSecretOnce(t *testing.T) {
	r := newRig(t, call("make_key", `{"name":"Cursor"}`), llm.Result{Content: "Done."})
	if w := r.do(http.MethodPost, "/api/assistant/messages", `{"text":"make a key"}`); w.Code != http.StatusAccepted {
		t.Fatalf("message: %d %s", w.Code, w.Body.String())
	}
	first := r.settle()
	if got := types(first); got != "user approval end" || first.Pending == nil {
		t.Fatalf("events = %q, pending = %v", got, first.Pending)
	}
	if r.created != 0 {
		t.Fatal("the write ran before approval")
	}
	if w := r.do(http.MethodPost, "/api/assistant/approvals/"+first.Pending.ID, `{"approve":true}`); w.Code != http.StatusAccepted {
		t.Fatalf("approve: %d %s", w.Code, w.Body.String())
	}
	second := r.settle()
	if got := types(second); got != "decision tool.start tool.end ui:secret message end" {
		t.Fatalf("events = %q", got)
	}
	if second.Events[3].Element.Value != "s3cret" || r.created != 1 {
		t.Fatalf("secret = %q, created = %d", second.Events[3].Element.Value, r.created)
	}

	var again View
	_ = json.Unmarshal(r.do(http.MethodGet, "/api/assistant", "").Body.Bytes(), &again)
	for _, event := range again.Events {
		if event.Element != nil && event.Element.Value != "" {
			t.Fatal("the secret was delivered twice")
		}
	}
	raw, _ := r.store.Load(context.Background(), Key{User: "u", Scope: "s"})
	if len(raw) == 0 || strings.Contains(string(raw), "s3cret") {
		t.Fatalf("stored row = %s", raw)
	}
}

func TestDeclineResetAndReload(t *testing.T) {
	r := newRig(t, call("make_key", `{"name":"x"}`), llm.Result{Content: "Okay, I left it."})
	r.do(http.MethodPost, "/api/assistant/messages", `{"text":"key"}`)
	first := r.settle()
	r.do(http.MethodPost, "/api/assistant/approvals/"+first.Pending.ID, `{"approve":false}`)
	if got := types(r.settle()); got != "decision message end" {
		t.Fatalf("events = %q", got)
	}
	if w := r.do(http.MethodPost, "/api/assistant/approvals/"+first.Pending.ID, `{"approve":true}`); w.Code != http.StatusNotFound {
		t.Fatalf("second answer = %d, want 404", w.Code)
	}

	// A new host over the same store picks the conversation up again.
	reloaded := New(r.host.opts)
	mux := http.NewServeMux()
	reloaded.Routes(mux, "/api/assistant")
	req := httptest.NewRequest(http.MethodGet, "/api/assistant", nil)
	req.Header.Set("X-User", "u")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var view View
	_ = json.Unmarshal(w.Body.Bytes(), &view)
	if len(view.Events) != 6 {
		t.Fatalf("reloaded events = %d", len(view.Events))
	}

	if w := r.do(http.MethodDelete, "/api/assistant", ""); w.Code != http.StatusNoContent {
		t.Fatalf("reset = %d", w.Code)
	}
	var fresh View
	_ = json.Unmarshal(r.do(http.MethodGet, "/api/assistant", "").Body.Bytes(), &fresh)
	if len(fresh.Events) != 0 || fresh.Pending != nil {
		t.Fatalf("after reset = %+v", fresh)
	}
	if raw, _ := r.store.Load(context.Background(), Key{User: "u", Scope: "s"}); len(raw) != 0 {
		t.Fatal("reset left the stored row")
	}
}

func TestRefusals(t *testing.T) {
	r := newRig(t)
	r.model.hold = make(chan struct{})
	if w := r.do(http.MethodPost, "/api/assistant/messages", `{"text":"hi"}`); w.Code != http.StatusAccepted {
		t.Fatalf("message = %d", w.Code)
	}
	if w := r.do(http.MethodPost, "/api/assistant/messages", `{"text":"again"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "ASSISTANT_BUSY") {
		t.Fatalf("second message = %d %s", w.Code, w.Body.String())
	}
	if w := r.do(http.MethodPost, "/api/assistant/stop", ""); w.Code != http.StatusNoContent {
		t.Fatalf("stop = %d", w.Code)
	}
	r.settle()

	if w := r.do(http.MethodPost, "/api/assistant/messages", `{"text":"   "}`); w.Code != http.StatusBadRequest {
		t.Fatalf("empty = %d", w.Code)
	}
	if w := r.do(http.MethodPost, "/api/assistant/messages", `{"text":"`+strings.Repeat("a", 4001)+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("long = %d", w.Code)
	}
	if w := r.do(http.MethodPost, "/api/assistant/messages", `{`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad json = %d", w.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/assistant/messages", strings.NewReader(`{"text":"hi"}`))
	req.Header.Set("X-User", "u")
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	r.mux.ServeHTTP(w, req)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain = %d", w.Code)
	}

	r.allowed = false
	if w := r.do(http.MethodPost, "/api/assistant/messages", `{"text":"hi"}`); w.Code != http.StatusForbidden {
		t.Fatalf("without the right = %d", w.Code)
	}
	if w := r.do(http.MethodGet, "/api/assistant", ""); w.Code != http.StatusOK {
		t.Fatalf("reading without the right = %d", w.Code)
	}
	anon := httptest.NewRequest(http.MethodGet, "/api/assistant", nil)
	w = httptest.NewRecorder()
	r.mux.ServeHTTP(w, anon)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("signed out = %d", w.Code)
	}
}

func TestForgetCancelsAndDeletes(t *testing.T) {
	r := newRig(t)
	r.model.hold = make(chan struct{})
	r.do(http.MethodPost, "/api/assistant/messages", `{"text":"hi"}`)
	if err := r.host.Forget(context.Background(), Key{User: "u", Scope: "s"}); err != nil {
		t.Fatal(err)
	}
	r.after = 0
	view := r.settle()
	if len(view.Events) != 0 {
		t.Fatalf("after forget = %q", types(view))
	}
}

func TestLocalize(t *testing.T) {
	r := newRig(t, call("make_key", `{"name":"Cursor"}`))
	r.do(http.MethodPost, "/api/assistant/messages", `{"text":"key"}`)
	r.settle()
	var de View
	_ = json.Unmarshal(r.do(http.MethodGet, "/api/assistant?lang=de", "").Body.Bytes(), &de)
	if de.Pending == nil || de.Pending.Title != "Key Cursor erstellen" || de.Pending.Rows[0].Label != "Modelle" || de.Pending.Rows[0].Value != "kostenlos + Abo" {
		t.Fatalf("pending = %+v", de.Pending)
	}
	var en View
	_ = json.Unmarshal(r.do(http.MethodGet, "/api/assistant", "").Body.Bytes(), &en)
	if en.Pending.Title != "Make key Cursor" {
		t.Fatalf("English = %q", en.Pending.Title)
	}

	c := NewCatalog(map[string]string{"Revoke {}": "{} widerrufen", "Revoke invite of {}": "Einladung von {} widerrufen", "{n} keys": "{n} Keys", "on": "an"})
	checks := []struct{ got, want string }{
		{c.Text("Revoke invite of Ana"), "Einladung von Ana widerrufen"},
		{c.Text("Revoke Cursor"), "Cursor widerrufen"},
		{c.Text("3 keys"), "3 Keys"},
		{c.Value("Free"), "Free"},
		{c.Value("on, on"), "an, an"},
		{c.Text("unknown label"), "unknown label"},
	}
	for i, check := range checks {
		if check.got != check.want {
			t.Errorf("check %d: got %q, want %q", i, check.got, check.want)
		}
	}
	if !c.Known("Revoke x") || c.Known("Delete x") {
		t.Fatal("Known")
	}
	var nilCatalog *Catalog
	if got := nilCatalog.Localize(View{Seq: 4}); got.Seq != 4 {
		t.Fatal("nil catalog")
	}
}
