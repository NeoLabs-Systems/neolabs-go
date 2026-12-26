package servicemail

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSendThroughNeoRouterMailbox(t *testing.T) {
	var got map[string]any
	var path, auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/mail/mailboxes":
			_, _ = w.Write([]byte(`{"mailboxes":[{"id":"mb1","name":"Work","emailAddress":"ada@example.test","permissions":["read","send"]},{"id":"mb2","name":"Read only","permissions":["read"]}]}`))
		case r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&got)
			_, _ = w.Write([]byte(`{"messageId":"<x@example.test>","savedToSent":false}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	conn := func(context.Context) (string, string) { return server.URL + "/v1", "nr-key" }

	boxes, err := SendableNeoRouterMailboxes(context.Background(), server.Client(), server.URL, "nr-key")
	if err != nil || len(boxes) != 1 || boxes[0].ID != "mb1" {
		t.Fatalf("mailboxes = %+v, %v", boxes, err)
	}

	cfg := LoadConfig("APP", func(name string) string {
		return map[string]string{"APP_EMAIL_NEOROUTER_MAILBOX": "mb1", "APP_EMAIL_REPLY_TO": "help@example.test"}[name]
	}, "App", "https://app.example.test")
	if !cfg.Enabled {
		t.Fatalf("a NeoRouter mailbox alone should enable mail: %+v", cfg.Missing)
	}
	sender := Sender{Cfg: cfg, NeoRouter: conn, HTTPClient: server.Client()}
	err = sender.Send(context.Background(), "grace@example.test", Message{
		Subject: "Confirm", Title: "Confirm", Intro: "Hello",
		Headers:     map[string]string{"Auto-Submitted": "auto-generated", "X-Other": "dropped"},
		Attachments: []Attachment{{Name: "a.txt", Content: []byte("abc")}},
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if path != "/v1/mail/mailboxes/mb1/send" || auth != "Bearer nr-key" {
		t.Fatalf("request = %s %s", path, auth)
	}
	headers, _ := got["headers"].(map[string]any)
	if got["saveToSent"] != false || got["replyTo"] != "help@example.test" || headers["Auto-Submitted"] != "auto-generated" || headers["X-Other"] != nil {
		t.Fatalf("body = %+v", got)
	}
	if html, _ := got["html"].(string); !strings.Contains(html, "Hello") {
		t.Fatalf("html = %q", html)
	}
	if atts, _ := got["attachments"].([]any); len(atts) != 1 {
		t.Fatalf("attachments = %+v", got["attachments"])
	}
}

func TestNeoRouterErrorsAreReadable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"MAIL_PERMISSION","message":"This key may not send from this mailbox."}}`))
	}))
	defer server.Close()
	sender := Sender{Cfg: Config{Enabled: true, NeoRouterMailbox: "mb1"}, HTTPClient: server.Client(),
		NeoRouter: func(context.Context) (string, string) { return server.URL, "k" }}
	err := sender.Send(context.Background(), "a@example.test", Message{Subject: "x"})
	if err == nil || !strings.Contains(err.Error(), "may not send") {
		t.Fatalf("err = %v", err)
	}
	if err := (Sender{Cfg: Config{Enabled: true, NeoRouterMailbox: "mb1"}, NeoRouter: func(context.Context) (string, string) { return "", "" }}).Send(context.Background(), "a@example.test", Message{}); err != ErrNotConfigured {
		t.Fatalf("disconnected: %v", err)
	}
}

func TestNeoRouterMailTurnedOff(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"EXTENSION_OFF","message":"Email is turned off for this account.","details":{"extension":"mail"}}}`))
	}))
	defer server.Close()
	if _, err := SendableNeoRouterMailboxes(context.Background(), server.Client(), server.URL, "nr-key"); !errors.Is(err, ErrNeoRouterMailOff) {
		t.Fatalf("mailboxes: %v", err)
	}
	sender := Sender{
		Cfg: Config{Enabled: true, NeoRouterMailbox: "mb1"}, HTTPClient: server.Client(),
		NeoRouter: func(context.Context) (string, string) { return server.URL, "nr-key" },
	}
	if err := sender.Send(context.Background(), "grace@example.test", Message{Subject: "Hi"}); !errors.Is(err, ErrNeoRouterMailOff) {
		t.Fatalf("send: %v", err)
	}
}
