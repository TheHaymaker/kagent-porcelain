package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// StartRequest asks for a bot to take a work item.
type StartRequest struct {
	WorkItemID string
	Item       WorkItem
	Bot        string
	Crew       string
	Rule       string
	// ResumeSessionID is the session that handled an earlier item in the
	// same thread (the same merge request, issue or incident), if any. The
	// starter may continue it instead of starting a new one.
	ResumeSessionID string
}

// StartResult says which session took the work.
type StartResult struct {
	SessionID string
	Resumed   bool
	// BotID identifies the bot that took the item, so the audit trail names
	// it the way the bots component does (bot:<id>); names are only unique
	// within a crew.
	BotID string
}

// BotStarter starts or resumes a bot session for a work item. The bots
// component implements it against kagent; an error makes the queue deliver
// the item again later.
type BotStarter interface {
	StartWork(ctx context.Context, r StartRequest) (StartResult, error)
}

// LogStarter only logs, for a server without bots yet. Items stay routed,
// with no session, until a real starter is configured and they are replayed.
type LogStarter struct{ Log *slog.Logger }

// StartWork implements BotStarter.
func (l LogStarter) StartWork(ctx context.Context, r StartRequest) (StartResult, error) {
	log := l.Log
	if log == nil {
		log = slog.Default()
	}
	log.InfoContext(ctx, "work routed, but no bot starter is configured", "item", r.WorkItemID, "bot", r.Bot, "crew", r.Crew, "rule", r.Rule)
	return StartResult{}, nil
}

// FakeStarter records requests and answers with a new or resumed session,
// for tests in this package and others.
type FakeStarter struct {
	mu    sync.Mutex
	Calls []StartRequest
	// Err, when set, is returned instead (and the call is still recorded).
	Err error
}

// StartWork implements BotStarter.
func (f *FakeStarter) StartWork(_ context.Context, r StartRequest) (StartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, r)
	if f.Err != nil {
		return StartResult{}, f.Err
	}
	if r.ResumeSessionID != "" {
		return StartResult{SessionID: r.ResumeSessionID, Resumed: true}, nil
	}
	return StartResult{SessionID: "session-" + r.WorkItemID}, nil
}

// Waker starts the paused workload node pool, where bot sessions run. It is
// called before every start; the call only asks, so a start that fails while
// nodes come up is retried by the queue (Pub/Sub holds the item meanwhile).
type Waker interface {
	Wake(ctx context.Context) error
}

// NopWaker is for clusters whose pool never pauses.
type NopWaker struct{}

// Wake implements Waker.
func (NopWaker) Wake(context.Context) error { return nil }

// HTTPWaker calls the waker sidecar's /activity endpoint
// (tools/internal/waker), which records traffic and starts the pool if it
// is paused, exactly as a web request does.
type HTTPWaker struct {
	// URL of the waker's activity endpoint, e.g.
	// http://workbench-waker.workbench.svc:8081/activity.
	URL    string
	Client *http.Client
}

// Wake implements Waker.
func (h HTTPWaker) Wake(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, strings.NewReader(""))
	if err != nil {
		return err
	}
	c := h.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("waker answered %s", resp.Status)
	}
	return nil
}
