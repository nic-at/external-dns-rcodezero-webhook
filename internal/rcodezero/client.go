// Package rcodezero is a small client for the parts of the RcodeZero DNS API v2
// (https://my.rcodezero.at/openapi/) that the external-dns webhook needs. It
// deliberately cannot create or delete zones; only internal/testzone can.
package rcodezero

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the production API.
	DefaultBaseURL = "https://my.rcodezero.at"

	// MaxRRSetsPerPatch is the documented upper bound of RRsets in one PATCH request.
	MaxRRSetsPerPatch = 1000

	// MinTTL is the smallest TTL the API accepts.
	MinTTL = 60

	pageSize     = 1000
	maxErrorBody = 4 << 10
	maxBody      = 64 << 20
)

// Change types accepted by PATCH /zones/{zone}/rrsets.
const (
	// ChangeTypeAdd creates an RRset and fails if it already exists.
	ChangeTypeAdd = "add"
	// ChangeTypeUpdate replaces an RRset, creating it if it does not exist.
	ChangeTypeUpdate = "update"
	// ChangeTypeDelete removes an RRset and fails if it does not exist.
	ChangeTypeDelete = "delete"
)

// Zone types.
const (
	ZoneTypeMaster = "MASTER"
	ZoneTypeSlave  = "SLAVE"
)

// Zone is a zone as returned by GET /zones.
type Zone struct {
	ID       int64  `json:"id"`
	Domain   string `json:"domain"`
	Type     string `json:"type"`
	DNSSEC   string `json:"dnssec"`
	Serial   int64  `json:"serial"`
	Created  string `json:"created"` // RFC 3339
	Disabled bool   `json:"zone_disabled"`
}

// Record is one resource record of an RRset.
type Record struct {
	Content  string `json:"content"`
	Disabled bool   `json:"disabled"`
}

// RRSet is a resource record set. Name is fully qualified with a trailing dot.
type RRSet struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	TTL     int64    `json:"ttl"`
	Records []Record `json:"records"`
}

// RRSetChange is one entry of a PATCH /zones/{zone}/rrsets request.
type RRSetChange struct {
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	TTL        int64    `json:"ttl"`
	ChangeType string   `json:"changetype"`
	Records    []Record `json:"records,omitempty"`
}

// APIError is a non-2xx answer of the API.
type APIError struct {
	StatusCode int
	Method     string
	Path       string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("rcodezero: %s %s: HTTP %d: %s", e.Method, e.Path, e.StatusCode, e.Message)
}

// Temporary reports whether retrying the same request later can succeed.
func (e *APIError) Temporary() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= 500
}

// IsTemporary reports whether err is worth retrying: a transport failure, a
// rate limit or a server-side error. Rejections of the request itself are not.
func IsTemporary(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Temporary()
	}
	return true
}

// Observer is told about every finished API request.
type Observer func(method string, statusCode int, duration time.Duration)

// Client talks to the RcodeZero API.
type Client struct {
	baseURL   *url.URL
	token     string
	http      *http.Client
	userAgent string
	observe   Observer
}

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient replaces the default HTTP client.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option { return func(c *Client) { c.userAgent = ua } }

// WithObserver registers a callback invoked after every request.
func WithObserver(o Observer) Option { return func(c *Client) { c.observe = o } }

// NewClient returns a client for the API at baseURL (for example
// https://my.rcodezero.at) authenticating with the given bearer token.
func NewClient(baseURL, token string, opts ...Option) (*Client, error) {
	if token == "" {
		return nil, errors.New("rcodezero: API token is empty")
	}
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("rcodezero: invalid base URL: %w", err)
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("rcodezero: invalid base URL %q: want http(s)://host", baseURL)
	}
	c := &Client{
		baseURL:   u,
		token:     token,
		http:      &http.Client{Timeout: 30 * time.Second},
		userAgent: "external-dns-rcodezero-webhook",
	}
	for _, o := range opts {
		o(c)
	}
	// Redirects are not followed: net/http repeats a redirected PATCH as a
	// GET without body, which the API answers with 200, so that a change
	// that was never made would count as applied. A redirect is an error
	// like any other answer that is not 2xx. The copy keeps a client passed
	// in with WithHTTPClient as it is.
	h := *c.http
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.http = &h
	return c, nil
}

type page[T any] struct {
	Data        []T `json:"data"`
	CurrentPage int `json:"current_page"`
	LastPage    int `json:"last_page"`
}

// ListZones returns all zones of the account.
func (c *Client) ListZones(ctx context.Context) ([]Zone, error) {
	return listAll[Zone](ctx, c, "/api/v2/zones")
}

// ListRRSets returns all RRsets of a zone.
func (c *Client) ListRRSets(ctx context.Context, zone string) ([]RRSet, error) {
	return listAll[RRSet](ctx, c, "/api/v2/zones/"+url.PathEscape(zone)+"/rrsets")
}

// PatchRRSets applies changes to a zone. The API applies one request
// atomically; more than MaxRRSetsPerPatch changes are sent as several requests.
func (c *Client) PatchRRSets(ctx context.Context, zone string, changes []RRSetChange) error {
	path := "/api/v2/zones/" + url.PathEscape(zone) + "/rrsets"
	for len(changes) > 0 {
		n := min(len(changes), MaxRRSetsPerPatch)
		if err := c.do(ctx, http.MethodPatch, path, nil, changes[:n], nil); err != nil {
			return err
		}
		changes = changes[n:]
	}
	return nil
}

func listAll[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	var all []T
	for p := 1; ; p++ {
		q := url.Values{"page": {strconv.Itoa(p)}, "page_size": {strconv.Itoa(pageSize)}}
		var res page[T]
		if err := c.do(ctx, http.MethodGet, path, q, nil, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Data...)
		if len(res.Data) == 0 || res.LastPage <= p {
			return all, nil
		}
	}
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	u := *c.baseURL
	u.Path += path
	u.RawQuery = query.Encode()

	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("rcodezero: encode request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return fmt.Errorf("rcodezero: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		if c.observe != nil {
			c.observe(method, 0, time.Since(start))
		}
		return fmt.Errorf("rcodezero: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if c.observe != nil {
		c.observe(method, resp.StatusCode, time.Since(start))
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if location := resp.Header.Get("Location"); resp.StatusCode >= 300 && resp.StatusCode < 400 && location != "" {
			return &APIError{StatusCode: resp.StatusCode, Method: method, Path: path, Message: "redirected to " + location + ", which is not followed: check the base URL"}
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return &APIError{StatusCode: resp.StatusCode, Method: method, Path: path, Message: errorMessage(raw)}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		return fmt.Errorf("rcodezero: %s %s: decode response: %w", method, path, err)
	}
	return nil
}

// errorMessage extracts the text of an error body, which is usually
// {"status":"failed","message":"..."} but a bare JSON string for 401.
func errorMessage(raw []byte) string {
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Message != "" {
		return obj.Message
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return s
	}
	if msg := strings.TrimSpace(string(raw)); msg != "" {
		return msg
	}
	return "no error message"
}
