package joplin

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// maxItemSize bounds what is read into memory for one item.
const maxItemSize = 64 << 20

// Client talks to the sync API of one Joplin Server account.
type Client struct {
	baseURL, email, password string

	http  *http.Client // JSON and notes
	files *http.Client // attachments: no overall timeout

	mu      sync.Mutex
	session string
}

// Options configures a Client.
type Options struct {
	InsecureSkipVerify bool
}

// NewClient creates a client for the server at baseURL.
func NewClient(baseURL, email, password string, opts Options) *Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 30 * time.Second
	t.MaxIdleConnsPerHost = 8
	if opts.InsecureSkipVerify {
		t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in for self-signed certs
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"), email: email, password: password,
		http:  &http.Client{Transport: t, Timeout: 60 * time.Second},
		files: &http.Client{Transport: t},
	}
}

// APIError is an error reported by the server.
type APIError struct {
	Status  int
	Code    string
	Message string
	foreign bool // not from a Joplin Server; most likely a reverse proxy
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("server returned HTTP %d", e.Status)
	}
	return e.Message
}

// IsNotFound reports whether err means the item doesn't exist.
func IsNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// HasCode reports whether err is a server error with the given code.
func HasCode(err error, code string) bool {
	var e *APIError
	return errors.As(err, &e) && e.Code == code
}

// Login checks the credentials and opens a session.
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loginLocked(ctx)
}

// Session returns the current session, or "".
func (c *Client) Session() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session
}

// Resume uses the session of an earlier client. If the server no longer
// accepts it, the client logs in as usual.
func (c *Client) Resume(session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.session = session
}

func (c *Client) loginLocked(ctx context.Context) error {
	body, err := json.Marshal(map[string]string{"email": c.email, "password": c.password})
	if err != nil {
		return err
	}
	data, err := c.once(ctx, http.MethodPost, "api/sessions", "", body, "application/json")
	if err != nil {
		var e *APIError
		if errors.As(err, &e) && e.Status == http.StatusForbidden {
			return fmt.Errorf("login refused: %w", err)
		}
		return err
	}
	var s struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &s); err != nil || s.ID == "" {
		return fmt.Errorf("%w (unexpected login response)", errNotJoplin)
	}
	c.session = s.ID
	return nil
}

func (c *Client) sessionID(ctx context.Context, stale string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Several requests can find the session expired at once; only the first
	// one logs in again.
	if c.session == "" || c.session == stale {
		c.session = ""
		if err := c.loginLocked(ctx); err != nil {
			return "", err
		}
	}
	return c.session, nil
}

func (c *Client) request(ctx context.Context, method, path, session string, body []byte, contentType string) (*http.Request, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+"/"+path, r)
	if err != nil {
		return nil, err
	}
	if session != "" {
		req.Header.Set("X-API-AUTH", session)
	}
	req.Header.Set("X-API-MIN-VERSION", "2.6.0")
	req.Header.Set("User-Agent", "noteapp")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req, nil
}

func apiError(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	e := &APIError{Status: resp.StatusCode}
	var j struct {
		Error string `json:"error"`
		Code  any    `json:"code"`
	}
	if json.Unmarshal(data, &j) == nil && j.Error != "" {
		e.Message = j.Error
		if s, ok := j.Code.(string); ok {
			e.Code = s
		}
	} else {
		e.foreign = true
		e.Message = fmt.Sprintf("server returned HTTP %d (not a Joplin Server response)", resp.StatusCode)
	}
	return e
}

func (c *Client) once(ctx context.Context, method, path, session string, body []byte, contentType string) ([]byte, error) {
	req, err := c.request(ctx, method, path, session, body, contentType)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, apiError(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxItemSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxItemSize {
		return nil, errors.New("item is too large")
	}
	return data, nil
}

// do sends an authenticated request, logging in again if the session expired.
func (c *Client) do(ctx context.Context, method, path string, body []byte, contentType string) ([]byte, error) {
	stale := ""
	for attempt := 0; ; attempt++ {
		session, err := c.sessionID(ctx, stale)
		if err != nil {
			return nil, err
		}
		data, err := c.once(ctx, method, path, session, body, contentType)
		var e *APIError
		if attempt == 0 && errors.As(err, &e) && e.Status == http.StatusForbidden && e.Code != "isReadOnly" {
			stale = session
			continue
		}
		return data, err
	}
}

func itemPath(name string) string { return "api/items/root:/" + name + ":" }

// ItemName is the name of an item on the server.
func ItemName(id string) string { return id + ".md" }

// Get returns the raw content of a server file, such as "<id>.md".
func (c *Client) Get(ctx context.Context, name string) (string, error) {
	data, err := c.do(ctx, http.MethodGet, itemPath(name)+"/content", nil, "")
	return string(data), err
}

// GetItem downloads and parses an item.
func (c *Client) GetItem(ctx context.Context, id string) (*Item, error) {
	raw, err := c.Get(ctx, ItemName(id))
	if err != nil {
		return nil, err
	}
	it, err := Parse(raw)
	if err != nil {
		return nil, &MalformedError{ID: id, Err: err}
	}
	if it.ID() != id {
		return nil, &MalformedError{ID: id, Err: errors.New("content has another id")}
	}
	return it, nil
}

// MalformedError reports an item on the server that can't be read.
type MalformedError struct {
	ID  string
	Err error
}

func (e *MalformedError) Error() string { return "item " + e.ID + ": " + e.Err.Error() }
func (e *MalformedError) Unwrap() error { return e.Err }

// PutItem uploads an item.
func (c *Client) PutItem(ctx context.Context, it *Item) error {
	id := it.ID()
	if !ValidID(id) {
		return fmt.Errorf("invalid item id %q", id)
	}
	_, err := c.do(ctx, http.MethodPut, itemPath(ItemName(id))+"/content", []byte(it.Serialize()), "application/octet-stream")
	return err
}

// DeleteItem permanently deletes an item.
func (c *Client) DeleteItem(ctx context.Context, id string) error {
	if !ValidID(id) {
		return fmt.Errorf("invalid item id %q", id)
	}
	_, err := c.do(ctx, http.MethodDelete, itemPath(ItemName(id)), nil, "")
	return err
}

// Download copies an attachment's content to w.
func (c *Client) Download(ctx context.Context, id string, w io.Writer) error {
	if !ValidID(id) {
		return fmt.Errorf("invalid attachment id %q", id)
	}
	stale := ""
	for attempt := 0; ; attempt++ {
		session, err := c.sessionID(ctx, stale)
		if err != nil {
			return err
		}
		req, err := c.request(ctx, http.MethodGet, itemPath(".resource/"+id)+"/content", session, nil, "")
		if err != nil {
			return err
		}
		resp, err := c.files.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusForbidden && attempt == 0 {
			resp.Body.Close()
			stale = session
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return apiError(resp)
		}
		_, err = io.Copy(w, resp.Body)
		return err
	}
}

// Change is one entry of the server's change log.
type Change struct {
	Name    string `json:"item_name"`
	Type    int    `json:"type"`
	Updated int64  `json:"jop_updated_time"`
}

// ChangeDelete is the Type of a deletion.
const ChangeDelete = 3

// Delta is a page of the change log.
type Delta struct {
	Items   []Change `json:"items"`
	Cursor  string   `json:"cursor"`
	HasMore bool     `json:"has_more"`
}

// ErrResync means the cursor is no longer valid: start again without one.
var ErrResync = errors.New("full sync required")

// Delta lists the changes after cursor ("" for everything).
func (c *Client) Delta(ctx context.Context, cursor string) (*Delta, error) {
	q := url.Values{"limit": {"500"}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	data, err := c.do(ctx, http.MethodGet, "api/items/root:/:/delta?"+q.Encode(), nil, "")
	if err != nil {
		if HasCode(err, "resyncRequired") {
			return nil, ErrResync
		}
		return nil, err
	}
	var d Delta
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("reading change list: %w", err)
	}
	return &d, nil
}

// SyncInfo is the part of info.json that decides whether writing is safe.
type SyncInfo struct {
	Version int `json:"version"`
	E2EE    struct {
		Value bool `json:"value"`
	} `json:"e2ee"`
	AppMinVersion string `json:"appMinVersion"`
}

// Info reads info.json. It returns nil when no Joplin app has set up the
// account yet.
func (c *Client) Info(ctx context.Context) (*SyncInfo, error) {
	raw, err := c.Get(ctx, "info.json")
	if err != nil {
		if IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var i SyncInfo
	if err := json.Unmarshal([]byte(raw), &i); err != nil {
		return nil, fmt.Errorf("reading info.json: %w", err)
	}
	return &i, nil
}
