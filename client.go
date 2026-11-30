package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const userAgent = "freeagent-mcp/0.1"

// Client is a small read-only wrapper around the FreeAgent API.
type Client struct {
	BaseURL  string
	HTTP     *http.Client // should already add the Authorization header
	MaxPages int
}

// Result is what list calls return: the merged items plus paging info.
type Result struct {
	Data      map[string]any `json:"data"`
	Pages     int            `json:"pages_fetched"`
	Truncated bool           `json:"truncated,omitempty"`
}

var nextLinkRe = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

func nextLink(h http.Header) string {
	m := nextLinkRe.FindStringSubmatch(h.Get("Link"))
	if m == nil {
		return ""
	}
	return m[1]
}

// buildURL turns an API path like "/bank_transactions" plus query params into
// a full URL. Only relative paths under the API root are allowed.
func (c *Client) buildURL(path string, params map[string]string) (string, error) {
	pathOnly, _, _ := strings.Cut(path, "?")
	if !strings.HasPrefix(pathOnly, "/") || strings.Contains(pathOnly, "://") || strings.Contains(pathOnly, "..") {
		return "", fmt.Errorf("path must be a relative API path starting with '/', e.g. /invoices")
	}
	u, err := url.Parse(c.BaseURL + path)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *Client) do(ctx context.Context, method, rawURL string, payload []byte) (map[string]any, http.Header, error) {
	for attempt := 0; ; attempt++ {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		// Opt in to the API behaviour that becomes FreeAgent's default on 2026-12-01
		// (explanations return an attachments array).
		req.Header.Set("X-Api-Version", "2026-09-01")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, nil, err
		}
		respBody, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, nil, err
		}

		// FreeAgent rate limits; back off briefly and retry a few times.
		if resp.StatusCode == http.StatusTooManyRequests && attempt < 3 {
			select {
			case <-time.After(time.Duration(attempt+1) * 5 * time.Second):
				continue
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return nil, nil, fmt.Errorf("FreeAgent API %s returned %d: %s", req.URL.Path, resp.StatusCode, truncate(string(respBody), 800))
		}
		var out map[string]any
		if len(bytes.TrimSpace(respBody)) > 0 {
			if err := json.Unmarshal(respBody, &out); err != nil {
				return nil, nil, fmt.Errorf("decoding response: %w", err)
			}
		}
		return out, resp.Header, nil
	}
}

// Get fetches a path, following pagination and merging any list fields
// across pages, up to MaxPages.
func (c *Client) Get(ctx context.Context, path string, params map[string]string) (*Result, error) {
	if params == nil {
		params = map[string]string{}
	}
	if _, ok := params["per_page"]; !ok {
		params["per_page"] = "100"
	}
	next, err := c.buildURL(path, params)
	if err != nil {
		return nil, err
	}
	maxPages := c.MaxPages
	if maxPages <= 0 {
		maxPages = 10
	}

	res := &Result{Data: map[string]any{}}
	for next != "" {
		if res.Pages >= maxPages {
			res.Truncated = true
			break
		}
		page, hdr, err := c.do(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		res.Pages++
		for k, v := range page {
			if list, ok := v.([]any); ok {
				existing, ok := res.Data[k].([]any)
				if !ok {
					existing = []any{}
				}
				res.Data[k] = append(existing, list...)
			} else {
				res.Data[k] = v
			}
		}
		next = nextLink(hdr)
	}
	return res, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Send makes a write request (POST/PUT/DELETE). body may be nil. path may be
// an API path ("/invoices") or a full FreeAgent URL returned by the API.
func (c *Client) Send(ctx context.Context, method, path string, body any) (map[string]any, error) {
	u, err := c.resolve(path)
	if err != nil {
		return nil, err
	}
	var payload []byte
	if body != nil {
		if payload, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	out, _, err := c.do(ctx, method, u, payload)
	return out, err
}

// GetOne fetches a single resource (no pagination). path may be an API path
// or a full FreeAgent URL.
func (c *Client) GetOne(ctx context.Context, path string) (map[string]any, error) {
	u, err := c.resolve(path)
	if err != nil {
		return nil, err
	}
	out, _, err := c.do(ctx, http.MethodGet, u, nil)
	return out, err
}

// resolve accepts either "/path" or a full URL under BaseURL.
func (c *Client) resolve(path string) (string, error) {
	if strings.HasPrefix(path, c.BaseURL+"/") {
		path = strings.TrimPrefix(path, c.BaseURL)
	}
	return c.buildURL(path, nil)
}

// URL returns the canonical FreeAgent URL for a resource, accepting an ID,
// a path, or a full URL. e.g. URL("projects", "123").
func (c *Client) URL(collection, idOrURL string) string {
	idOrURL = strings.TrimSpace(idOrURL)
	if idOrURL == "" || strings.HasPrefix(idOrURL, "http") {
		return idOrURL
	}
	return c.BaseURL + "/" + collection + "/" + strings.TrimPrefix(idOrURL, "/")
}

// IDOf returns the trailing ID of a FreeAgent URL, or the input if it is
// already a bare ID.
func IDOf(idOrURL string) string {
	idOrURL = strings.TrimRight(strings.TrimSpace(idOrURL), "/")
	if i := strings.LastIndex(idOrURL, "/"); i >= 0 {
		return idOrURL[i+1:]
	}
	return idOrURL
}

// upstreamTransport sends requests for the canonical API host to another
// address (e.g. a Caddy relay), so the server can run with no direct route
// to the internet while all resource URLs stay canonical.
type upstreamTransport struct {
	canonicalHost string
	upstream      *url.URL
	base          http.RoundTripper
}

func (t *upstreamTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == t.canonicalHost {
		r = r.Clone(r.Context())
		r.URL.Scheme = t.upstream.Scheme
		r.URL.Host = t.upstream.Host
		r.Host = t.canonicalHost
	}
	return t.base.RoundTrip(r)
}
