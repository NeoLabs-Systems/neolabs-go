package servicemail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// NeoRouterConnection returns the NeoRouter API base URL (the "/v1" one apps
// keep from Connect with NeoRouter, or the bare origin) and the app's key. An
// empty key means NeoRouter is not connected.
type NeoRouterConnection func(ctx context.Context) (baseURL, key string)

// NeoRouterMailbox is a mailbox in the user's NeoRouter that the app's key may
// use.
type NeoRouterMailbox struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	EmailAddress string   `json:"emailAddress"`
	DisplayName  string   `json:"displayName"`
	Permissions  []string `json:"permissions"`
}

// CanSend reports whether the key may send from the mailbox.
func (m NeoRouterMailbox) CanSend() bool {
	for _, p := range m.Permissions {
		if p == "send" {
			return true
		}
	}
	return false
}

// neoRouterHeaders are the headers NeoRouter lets a sender set; any others on
// a Message are left out rather than failing the send.
var neoRouterHeaders = map[string]bool{
	"auto-submitted": true, "x-auto-response-suppress": true, "precedence": true,
	"list-unsubscribe": true, "list-unsubscribe-post": true, "list-id": true,
}

const neoRouterTimeout = 30 * time.Second

// ErrNeoRouterMailOff is returned while email is turned off in NeoRouter,
// where it is an extension people switch on.
var ErrNeoRouterMailOff = errors.New("servicemail: email is turned off in NeoRouter; turn it on there under Extensions")

func neoRouterURL(baseURL, path string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return "", errors.New("servicemail: the NeoRouter address is not valid")
	}
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base + path, nil
}

func neoRouterDo(ctx context.Context, client *http.Client, method, baseURL, key, path string, body any, out any) error {
	endpoint, err := neoRouterURL(baseURL, path)
	if err != nil {
		return err
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("servicemail: encode request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	ctx, cancel := context.WithTimeout(ctx, neoRouterTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return fmt.Errorf("servicemail: request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("servicemail: NeoRouter could not be reached: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var failure struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &failure)
		if failure.Error.Code == "EXTENSION_OFF" {
			return ErrNeoRouterMailOff
		}
		if failure.Error.Message != "" {
			return fmt.Errorf("servicemail: NeoRouter: %s", failure.Error.Message)
		}
		return fmt.Errorf("servicemail: NeoRouter answered %d", resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("servicemail: read NeoRouter answer: %w", err)
		}
	}
	return nil
}

// NeoRouterMailboxes lists the mailboxes the key may use; ErrNeoRouterMailOff
// while NeoRouter has email turned off. client may be nil.
func NeoRouterMailboxes(ctx context.Context, client *http.Client, baseURL, key string) ([]NeoRouterMailbox, error) {
	if key == "" {
		return nil, ErrNotConfigured
	}
	var out struct {
		Mailboxes []NeoRouterMailbox `json:"mailboxes"`
	}
	if err := neoRouterDo(ctx, client, http.MethodGet, baseURL, key, "/mail/mailboxes", nil, &out); err != nil {
		return nil, err
	}
	return out.Mailboxes, nil
}

// SendableNeoRouterMailboxes is NeoRouterMailboxes without the ones the key may
// only read.
func SendableNeoRouterMailboxes(ctx context.Context, client *http.Client, baseURL, key string) ([]NeoRouterMailbox, error) {
	all, err := NeoRouterMailboxes(ctx, client, baseURL, key)
	if err != nil {
		return nil, err
	}
	out := make([]NeoRouterMailbox, 0, len(all))
	for _, m := range all {
		if m.CanSend() {
			out = append(out, m)
		}
	}
	return out, nil
}

// sendViaNeoRouter delivers m through a mailbox of the user's NeoRouter. The
// copy is not filed in Sent: this is the app's own notification mail.
func (s Sender) sendViaNeoRouter(ctx context.Context, to string, m Message) error {
	baseURL, key := s.NeoRouter(ctx)
	if key == "" {
		return ErrNotConfigured
	}
	for _, v := range []string{to, m.Subject, s.Cfg.ReplyTo} {
		if strings.ContainsAny(v, "\r\n") {
			return errors.New("servicemail: header values must be a single line")
		}
	}
	m.BrandName = s.Cfg.BrandName
	m.Footer = s.footer(m)
	type attachment struct {
		Filename    string `json:"filename"`
		ContentType string `json:"contentType,omitempty"`
		Content     string `json:"content"`
	}
	headers := map[string]string{}
	for name, value := range m.Headers {
		if strings.ContainsAny(name+value, "\r\n") {
			return errors.New("servicemail: header values must be a single line")
		}
		if neoRouterHeaders[strings.ToLower(name)] {
			headers[name] = value
		}
	}
	attachments := make([]attachment, 0, len(m.Attachments))
	for _, a := range m.Attachments {
		attachments = append(attachments, attachment{Filename: a.Name, ContentType: a.ContentType, Content: base64.StdEncoding.EncodeToString(a.Content)})
	}
	saveToSent := false
	body := map[string]any{
		"to":          []string{to},
		"subject":     m.Subject,
		"text":        RenderText(m),
		"html":        RenderHTML(m),
		"attachments": attachments,
		"headers":     headers,
		"saveToSent":  &saveToSent,
	}
	if s.Cfg.ReplyTo != "" {
		body["replyTo"] = s.Cfg.ReplyTo
	}
	path := "/mail/mailboxes/" + url.PathEscape(s.Cfg.NeoRouterMailbox) + "/send"
	return neoRouterDo(ctx, s.HTTPClient, http.MethodPost, baseURL, key, path, body, nil)
}
