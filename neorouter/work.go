package neorouter

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Embedding is a text's vector.
type Embedding struct {
	Vector []float64
	// Space names the vector space: only vectors of one space compare.
	Space string
	// ServedBy is the model that answered.
	ServedBy string
}

// Embed turns text into a vector. inputType is "document" for text that is
// stored, else "query".
func (c *Client) Embed(ctx context.Context, conn *Connection, text, inputType string) (*Embedding, error) {
	if inputType != "document" {
		inputType = "query"
	}
	raw, header, err := c.Call(ctx, conn, "/embeddings", CallOptions{
		Method:  http.MethodPost,
		Body:    map[string]any{"model": "auto", "input": text, "input_type": inputType},
		Timeout: 15 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Model string `json:"model"`
		Data  []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := decode(raw, &answer); err != nil {
		return nil, err
	}
	if len(answer.Data) == 0 || len(answer.Data[0].Embedding) == 0 {
		return nil, errors.New("NeoRouter: the answer has no embedding")
	}
	space := strings.TrimSpace(header.Get("x-neorouter-embedding-pin"))
	if space == "" {
		space = answer.Model
	}
	if space == "" {
		space = "auto"
	}
	return &Embedding{Vector: answer.Data[0].Embedding, Space: space, ServedBy: answer.Model}, nil
}

// GenerateImages draws n images, each base64 encoded.
func (c *Client) GenerateImages(ctx context.Context, conn *Connection, prompt string, n int) ([]string, error) {
	raw, _, err := c.Call(ctx, conn, "/images/generations", CallOptions{
		Method:           http.MethodPost,
		Body:             map[string]any{"model": "auto", "prompt": prompt, "n": max(n, 1), "response_format": "b64_json"},
		Timeout:          3 * time.Minute,
		MaxResponseBytes: 64 << 20,
	})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Data []struct {
			Image string `json:"b64_json"`
		} `json:"data"`
	}
	if err := decode(raw, &answer); err != nil {
		return nil, err
	}
	images := make([]string, 0, len(answer.Data))
	for _, item := range answer.Data {
		if item.Image != "" {
			images = append(images, item.Image)
		}
	}
	return images, nil
}

// SearchResult is one web page found.
type SearchResult struct {
	Rank        int    `json:"rank"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	Description string `json:"description"`
}

// recencies are NeoRouter's names for Brave-style freshness values.
var recencies = map[string]string{"pd": "day", "pw": "week", "pm": "month", "py": "year"}

// SearchWeb searches the web. freshness limits the age of results to a day,
// week, month or year (pd, pw, pm, py); any other value does not.
func (c *Client) SearchWeb(ctx context.Context, conn *Connection, query string, count int, freshness string) ([]SearchResult, error) {
	if count <= 0 {
		count = 5
	}
	body := map[string]any{"query": query, "max_results": count}
	if recency := recencies[freshness]; recency != "" {
		body["recency"] = recency
	}
	raw, _, err := c.Call(ctx, conn, "/search", CallOptions{Method: http.MethodPost, Body: body, Timeout: 20 * time.Second})
	if err != nil {
		return nil, err
	}
	var answer struct {
		Results []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Content     string `json:"content"`
			Snippet     string `json:"snippet"`
			Description string `json:"description"`
		} `json:"results"`
	}
	if err := decode(raw, &answer); err != nil {
		return nil, err
	}
	out := make([]SearchResult, len(answer.Results))
	for i, r := range answer.Results {
		description := r.Content
		if description == "" {
			description = r.Snippet
		}
		if description == "" {
			description = r.Description
		}
		out[i] = SearchResult{Rank: i + 1, Title: r.Title, URL: r.URL, Description: description}
	}
	return out, nil
}
