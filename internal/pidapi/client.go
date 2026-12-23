// Package pidapi is a thin JSON client for the Pocket ID admin API.
package pidapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PinnedVersion is the Pocket ID version pocket-id-nix is built against. The
// flake checks that its nixpkgs pocket-id package has this version.
const PinnedVersion = "3.2.0"

// Client sends JSON requests to one Pocket ID server.
type Client struct {
	base   string
	apiKey string
	hc     *http.Client
}

// New returns a client for the server at baseURL (for example
// https://auth.example.com) authenticated with an API key (X-API-Key).
func New(baseURL, apiKey string) *Client {
	return &Client{
		base:   strings.TrimRight(baseURL, "/"),
		apiKey: apiKey,
		hc:     &http.Client{Timeout: time.Minute},
	}
}

// Do sends a request with an optional JSON body to path (relative to /api)
// and decodes the JSON response into out, when out is not nil.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("%s %s: encode body: %w", method, path, err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api"+path, r)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	req.Header.Set("X-API-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "pocket-id-nix")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%s %s: read body: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		return &HTTPError{Method: method, Path: path, Status: resp.StatusCode, Message: problem(data)}
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%s %s: decode body: %w", method, path, err)
	}
	return nil
}

// problem is the message in an RFC 9457 problem body with the fields it
// rejects, or the body as it is.
func problem(data []byte) string {
	var p struct {
		Detail string `json:"detail"`
		Errors []struct {
			Field   string `json:"field"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(data, &p) != nil || p.Detail == "" {
		return strings.TrimSpace(string(data))
	}
	if len(p.Errors) == 0 {
		return p.Detail
	}
	fields := make([]string, len(p.Errors))
	for i, e := range p.Errors {
		fields[i] = e.Field + ": " + e.Message
	}
	return p.Detail + " (" + strings.Join(fields, "; ") + ")"
}

// List reads every page of a paginated collection, sorted by name.
func (c *Client) List(ctx context.Context, path string) ([]map[string]any, error) {
	var all []map[string]any
	for page := 1; ; page++ {
		q := url.Values{
			"pagination[page]":  {fmt.Sprint(page)},
			"pagination[limit]": {"100"},
			"sort[column]":      {"name"},
			"sort[direction]":   {"asc"},
		}
		var resp struct {
			Data       []map[string]any `json:"data"`
			Pagination struct {
				TotalPages json.Number `json:"totalPages"`
			} `json:"pagination"`
		}
		if err := c.Do(ctx, "GET", path+"?"+q.Encode(), nil, &resp); err != nil {
			return nil, err
		}
		all = append(all, resp.Data...)
		total, _ := resp.Pagination.TotalPages.Int64()
		if int64(page) >= total {
			return all, nil
		}
	}
}

// HTTPError is a non-2xx API response.
type HTTPError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Message)
}

// ServerVersion returns the running Pocket ID version without a leading "v".
func (c *Client) ServerVersion(ctx context.Context) (string, error) {
	var v struct {
		Current string `json:"currentVersion"`
	}
	if err := c.Do(ctx, "GET", "/version/current", nil, &v); err != nil {
		return "", err
	}
	return strings.TrimPrefix(v.Current, "v"), nil
}

// CheckVersion fails unless the server runs the pinned Pocket ID version.
func (c *Client) CheckVersion(ctx context.Context) error {
	got, err := c.ServerVersion(ctx)
	if err != nil {
		return err
	}
	if got != PinnedVersion {
		return fmt.Errorf("server runs Pocket ID %s, pocket-id-nix is built for %s (use --ignore-version to override)", got, PinnedVersion)
	}
	return nil
}
