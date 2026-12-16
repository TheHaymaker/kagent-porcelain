package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// The setup browser's own API (tools/internal/setupbrowser), as the server
// calls it. The pod listens on the cluster network only; every call but
// /healthz carries the run's relay key.

// BrowserState is the setup browser's state.
type BrowserState struct {
	URL         string `json:"url"`
	Host        string `json:"host"`
	Secure      bool   `json:"secure"`
	Title       string `json:"title,omitempty"`
	Driver      string `json:"driver"`
	Prompt      string `json:"prompt,omitempty"`
	Held        bool   `json:"held,omitempty"`
	Blocked     string `json:"blocked,omitempty"`
	Step        string `json:"step,omitempty"`
	TokenReady  bool   `json:"token_ready,omitempty"`
	Recipe      string `json:"recipe,omitempty"`
	RecipeDone  bool   `json:"recipe_done,omitempty"`
	RecipeError string `json:"recipe_error,omitempty"`
	Ended       bool   `json:"ended,omitempty"`
}

// The setup browser's recipes (tools/internal/setupbrowser).
const (
	RecipeGitLabToken   = "gitlab-project-token"
	RecipeGitLabWebhook = "gitlab-webhook"
)

// Browser drivers.
const (
	BrowserDriverAgent  = "agent"
	BrowserDriverPerson = "person"
)

// BrowserFrame is one JPEG of the page; Width and Height are the viewport
// in CSS pixels, the units input coordinates use.
type BrowserFrame struct {
	Seq    int64  `json:"seq"`
	JPEG   []byte `json:"jpeg"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// BrowserEvent is a frame or a state from the browser's event stream.
type BrowserEvent struct {
	Type  string        `json:"type"`
	Frame *BrowserFrame `json:"frame,omitempty"`
	State *BrowserState `json:"state,omitempty"`
}

// BrowserInput is one mouse, wheel, key or text event from the person.
type BrowserInput struct {
	Kind      string  `json:"kind"`
	Type      string  `json:"type,omitempty"`
	X         float64 `json:"x,omitempty"`
	Y         float64 `json:"y,omitempty"`
	Button    string  `json:"button,omitempty"`
	Clicks    int     `json:"clicks,omitempty"`
	DeltaX    float64 `json:"dx,omitempty"`
	DeltaY    float64 `json:"dy,omitempty"`
	Key       string  `json:"key,omitempty"`
	Code      string  `json:"code,omitempty"`
	KeyCode   int     `json:"key_code,omitempty"`
	Text      string  `json:"text,omitempty"`
	Modifiers int     `json:"modifiers,omitempty"`
}

// ErrBrowserNotYourTurn is the browser refusing input while it drives.
var ErrBrowserNotYourTurn = errors.New("the browser is driving; take control first")

// ErrBrowserGone is the browser having closed.
var ErrBrowserGone = errors.New("the setup browser has closed")

// BrowserClient calls one setup browser.
type BrowserClient struct {
	// Base is the pod's address, http://<pod IP>:8080.
	Base string
	Key  string
	HTTP *http.Client
}

// browserHTTP is the client for setup browsers: no proxy (they are on the
// cluster network) and short timeouts on everything but the event stream.
var browserHTTP = &http.Client{Transport: &http.Transport{
	Proxy:                 nil,
	DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	ResponseHeaderTimeout: 15 * time.Second,
	MaxIdleConnsPerHost:   4,
	IdleConnTimeout:       time.Minute,
}}

func (c BrowserClient) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return browserHTTP
}

func (c BrowserClient) request(ctx context.Context, method, path string, in any) (*http.Request, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Base, "/")+path, body)
	if err != nil {
		return nil, err
	}
	if path != "/healthz" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (c BrowserClient) call(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := c.request(ctx, method, path, in)
	if err != nil {
		return err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusConflict && path == "/v1/input":
		return ErrBrowserNotYourTurn
	case resp.StatusCode == http.StatusGone && path != "/v1/capture":
		return ErrBrowserGone
	case resp.StatusCode >= 300:
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return &BrowserError{Status: resp.StatusCode, Message: e.Error}
		}
		return &BrowserError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// BrowserError is the browser refusing a call.
type BrowserError struct {
	Status  int
	Message string
}

func (e *BrowserError) Error() string {
	return fmt.Sprintf("setup browser: %s (%d)", e.Message, e.Status)
}

// Healthy says whether the browser answers.
func (c BrowserClient) Healthy(ctx context.Context) bool {
	return c.call(ctx, http.MethodGet, "/healthz", nil, nil) == nil
}

// State returns the browser's state.
func (c BrowserClient) State(ctx context.Context) (BrowserState, error) {
	var st BrowserState
	err := c.call(ctx, http.MethodGet, "/v1/state", nil, &st)
	return st, err
}

// Input sends one event from the person.
func (c BrowserClient) Input(ctx context.Context, in BrowserInput) error {
	return c.call(ctx, http.MethodPost, "/v1/input", in, nil)
}

// Control gives the browser to the person or back to Workbench.
func (c BrowserClient) Control(ctx context.Context, driver, prompt string) (BrowserState, error) {
	var st BrowserState
	err := c.call(ctx, http.MethodPost, "/v1/control", map[string]string{"driver": driver, "prompt": prompt}, &st)
	return st, err
}

// Recipe starts a recipe with its params.
func (c BrowserClient) Recipe(ctx context.Context, name string, params any) error {
	return c.call(ctx, http.MethodPost, "/v1/recipe", map[string]any{"recipe": name, "params": params}, nil)
}

// Capture takes the token the browser holds. It works once.
func (c BrowserClient) Capture(ctx context.Context) (string, error) {
	var out struct {
		Token string `json:"token"`
	}
	if err := c.call(ctx, http.MethodPost, "/v1/capture", struct{}{}, &out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", errors.New("the setup browser gave no token")
	}
	return out.Token, nil
}

// Stop closes the browser.
func (c BrowserClient) Stop(ctx context.Context) error {
	err := c.call(ctx, http.MethodPost, "/v1/stop", struct{}{}, nil)
	if errors.Is(err, ErrBrowserGone) {
		return nil
	}
	return err
}

// Events streams the browser's frames and states to each until ctx ends,
// the stream closes or each returns an error. The browser sends its state
// first, then its last frame.
func (c BrowserClient) Events(ctx context.Context, each func(BrowserEvent) error) error {
	req, err := c.request(ctx, http.MethodGet, "/v1/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	// No timeout: the stream lasts as long as ctx, and the browser pings.
	hc := *c.http()
	hc.Timeout = 0
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusGone {
		return ErrBrowserGone
	}
	if resp.StatusCode != http.StatusOK {
		return &BrowserError{Status: resp.StatusCode, Message: "event stream refused"}
	}
	sc := bufio.NewScanner(resp.Body)
	// A frame at 1920x1200 is well under 2 MB as base64 JSON.
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Bytes()
		data, ok := bytes.CutPrefix(line, []byte("data: "))
		if !ok {
			continue
		}
		var ev BrowserEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			continue
		}
		if err := each(ev); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}
