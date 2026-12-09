// Package host serves an agent conversation over HTTP: one chat per person,
// runs in the background, events read by long poll, approvals answered by id,
// history kept with secrets forgotten, and fixed tool labels translated on the
// way out. It is the server half of neolabs_flutter's NeoAgentSession.
//
// An app supplies who is asking (Caller), the model (Model), its tools, a
// Store for the conversation rows and, optionally, label catalogs. Everything
// else (busy guard, run timeout, panic recovery, reset generations, one-time
// secrets) is shared here.
//
// Routes, under the prefix the app picks:
//
//	GET    {prefix}                 the whole conversation
//	GET    {prefix}/events?after=n  events past n, waiting up to LongPoll
//	POST   {prefix}/messages        {"text": "..."} starts a run
//	POST   {prefix}/approvals/{id}  {"approve": bool} answers the pending call
//	POST   {prefix}/stop            cancels the run
//	DELETE {prefix}                 forgets the conversation
package host

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"sync"
	"time"

	"github.com/NeoLabs-Systems/neolabs-go/agent"
	"github.com/NeoLabs-Systems/neolabs-go/apperr"
	"github.com/NeoLabs-Systems/neolabs-go/httpx"
)

// Key names one conversation: a person, and the scope they act in (a space,
// a team; empty when the app has none).
type Key struct {
	User  string
	Scope string
}

// Options wire a Host. Tools, Caller, Model and Store are required.
type Options struct {
	Tools *agent.Registry
	// Caller says whose conversation a request is. use marks a route that
	// starts a run, which may need a right that reading does not. An error
	// refuses the request and is written with WriteError.
	Caller func(r *http.Request, use bool) (Key, error)
	// Model is what a run for key talks to; it is asked once per run.
	Model func(r *http.Request, key Key) agent.Model
	// System is the standing prompt of a run.
	System func(now time.Time) string
	// RunContext prepares the context a run's tools see (for example the
	// caller's session for in-process API calls). The run outlives r.
	RunContext func(ctx context.Context, r *http.Request) context.Context
	Store      Store
	// Language picks a catalog for the reply; the default reads ?lang=.
	Language func(r *http.Request) string
	// Catalogs translate fixed tool labels, by language. English needs none.
	Catalogs map[string]*Catalog
	// WriteError answers a refusal; the default is httpx.WriteError.
	WriteError func(w http.ResponseWriter, r *http.Request, err error)
	// ReadJSON decodes a request body. When it fails it has already answered
	// and returns the error. The default takes application/json up to 64 KiB.
	ReadJSON func(w http.ResponseWriter, r *http.Request, dst any) error

	Log *slog.Logger
	Now func() time.Time
	// RunTimeout bounds one run, approvals excluded (default 4 minutes).
	RunTimeout time.Duration
	// LongPoll is how long GET events waits (default 25 seconds).
	LongPoll time.Duration
	// MaxMessage bounds one message in bytes (default 4000).
	MaxMessage int
	// KeptEvents bounds the history kept for the client (default 300).
	KeptEvents int
}

// Host holds the conversations of the running server.
type Host struct {
	opts Options

	mu    sync.Mutex
	chats map[Key]*chat
}

// New builds a host.
func New(opts Options) *Host {
	if opts.Tools == nil || opts.Caller == nil || opts.Model == nil || opts.Store == nil {
		panic("agent/host: Tools, Caller, Model and Store are required")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.System == nil {
		opts.System = func(time.Time) string { return "" }
	}
	if opts.Language == nil {
		opts.Language = func(r *http.Request) string { return r.URL.Query().Get("lang") }
	}
	if opts.WriteError == nil {
		log := opts.Log
		opts.WriteError = func(w http.ResponseWriter, r *http.Request, err error) { httpx.WriteError(w, r, log, err) }
	}
	if opts.ReadJSON == nil {
		writeError := opts.WriteError
		opts.ReadJSON = func(w http.ResponseWriter, r *http.Request, dst any) error {
			return readJSON(w, r, dst, writeError)
		}
	}
	if opts.RunTimeout <= 0 {
		opts.RunTimeout = 4 * time.Minute
	}
	if opts.LongPoll <= 0 {
		opts.LongPoll = 25 * time.Second
	}
	if opts.MaxMessage <= 0 {
		opts.MaxMessage = 4000
	}
	if opts.KeptEvents <= 0 {
		opts.KeptEvents = 300
	}
	return &Host{opts: opts, chats: map[Key]*chat{}}
}

// Forget cancels any run and deletes the conversation of key, as "new chat"
// does. Apps call it when the person leaves or turns the assistant off.
func (h *Host) Forget(ctx context.Context, key Key) error {
	c, err := h.chat(ctx, key)
	if err != nil {
		return err
	}
	return h.reset(ctx, c)
}

var (
	errBusy     = apperr.New(http.StatusConflict, "The assistant is still answering.", "ASSISTANT_BUSY")
	errAnswered = errors.New("agent/host: answered")
)

const maxBody = 64 << 10

func readJSON(w http.ResponseWriter, r *http.Request, dst any, writeError func(http.ResponseWriter, *http.Request, error)) error {
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
		err := apperr.New(http.StatusUnsupportedMediaType, "Send the request as application/json.", "UNSUPPORTED_MEDIA_TYPE")
		writeError(w, r, err)
		return err
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(dst)
	if err == nil {
		return nil
	}
	var tooLarge *http.MaxBytesError
	refusal := apperr.New(http.StatusBadRequest, "The request body is not valid JSON.", "INVALID_JSON")
	if errors.As(err, &tooLarge) {
		refusal = apperr.New(http.StatusRequestEntityTooLarge, "The request body is too large.", "BODY_TOO_LARGE")
	}
	writeError(w, r, refusal)
	return refusal
}
