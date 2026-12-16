package setupbrowser

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Controller is what the HTTP API drives: a *Browser, or a fake in tests.
type Controller interface {
	State() State
	Subscribe() (<-chan Event, func())
	SetDriver(d Driver, prompt string) (State, error)
	Input(ctx context.Context, e InputEvent) error
	Close()
}

// MinRelayKey is the shortest relay key the API accepts.
const MinRelayKey = 32

// API is the browser's HTTP API. Only the Workbench server calls it: it
// relays the person's panel after checking, on every message, that the
// person owns the setup run. Every call but /healthz carries the run's
// relay key as a bearer token.
//
//	GET  /v1/state     the state
//	GET  /v1/events    server-sent events: frames and states
//	POST /v1/input     one InputEvent (only while the person has control)
//	POST /v1/control   {"driver":"person"|"agent","prompt":"..."}
//	POST /v1/stop      close the browser; the pod then exits
type API struct {
	C        Controller
	RelayKey string
	Log      *slog.Logger
	// Extra handles further routes (the recipes and capture); it sees a
	// request only after the relay key passed.
	Extra http.Handler
}

// Handler serves the API.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.Handle("GET /v1/state", a.auth(http.HandlerFunc(a.state)))
	mux.Handle("GET /v1/events", a.auth(http.HandlerFunc(a.events)))
	mux.Handle("POST /v1/input", a.auth(http.HandlerFunc(a.input)))
	mux.Handle("POST /v1/control", a.auth(http.HandlerFunc(a.control)))
	mux.Handle("POST /v1/stop", a.auth(http.HandlerFunc(a.stop)))
	if a.Extra != nil {
		mux.Handle("/v1/", a.auth(a.Extra))
	}
	return mux
}

func (a *API) auth(next http.Handler) http.Handler {
	want := []byte("Bearer " + a.RelayKey)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(r.Header.Get("Authorization"))
		if len(a.RelayKey) < MinRelayKey || subtle.ConstantTimeCompare(got, want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) state(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, a.C.State()) }

func (a *API) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	ch, stop := a.C.Subscribe()
	defer stop()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	enc := json.NewEncoder(w)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if _, err := io.WriteString(w, "data: "); err != nil {
				return
			}
			if err := enc.Encode(ev); err != nil { // Encode ends with a newline
				return
			}
			if _, err := io.WriteString(w, "\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

// maxBody bounds a request body.
const maxBody = 16 << 10

func (a *API) input(w http.ResponseWriter, r *http.Request) {
	var e InputEvent
	if !ReadJSON(w, r, &e) {
		return
	}
	switch err := a.C.Input(r.Context(), e); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, ErrNotYourTurn):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, ErrClosed):
		http.Error(w, err.Error(), http.StatusGone)
	default:
		// The error names the problem with the event, never its content.
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (a *API) control(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Driver Driver `json:"driver"`
		Prompt string `json:"prompt"`
	}
	if !ReadJSON(w, r, &req) {
		return
	}
	if len(req.Prompt) > 200 {
		http.Error(w, "prompt is too long", http.StatusBadRequest)
		return
	}
	st, err := a.C.SetDriver(req.Driver, strings.TrimSpace(req.Prompt))
	switch {
	case errors.Is(err, ErrClosed):
		http.Error(w, err.Error(), http.StatusGone)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		WriteJSON(w, http.StatusOK, st)
	}
}

func (a *API) stop(w http.ResponseWriter, _ *http.Request) {
	a.C.Close()
	w.WriteHeader(http.StatusNoContent)
}

// ReadJSON decodes a small JSON body, or writes the error and returns false.
func ReadJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return false
	}
	return true
}

// WriteJSON writes v as JSON.
func WriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
