// Package heartbeat checks, in plain code, whether anything a bot watches has
// changed, and starts a model session only when it has. A quiet bot therefore
// costs a few HTTP requests per interval and no model calls (ADR 0010).
//
// A Watcher compares what it sees now with the state it saw last time. The
// Scheduler runs every due watcher in a fixed order, saves the new state, and
// hands a change to a SessionStarter. The package knows nothing about bots:
// the bot package adapts its records to Targets and its runs to a starter.
package heartbeat

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// Watcher kinds.
const (
	KindGitLabPipeline      = "gitlab_pipeline"
	KindGitLabMergeRequests = "gitlab_merge_requests"
	KindJiraJQL             = "jira_jql"
	KindHTTPAlert           = "http_alert"
)

// Kinds lists the watcher kinds a bot may use.
func Kinds() []string {
	return []string{KindGitLabPipeline, KindGitLabMergeRequests, KindJiraJQL, KindHTTPAlert}
}

// Watcher checks one thing for change. state is what Check returned last
// time (empty the first time). The first check only records a baseline: it
// never reports a change, so a new bot does not wake up for old news.
type Watcher interface {
	Check(ctx context.Context, state json.RawMessage) (changed bool, newState json.RawMessage, summary string, err error)
}

// MinInterval is the shortest heartbeat allowed. Watchers poll other
// systems, which should not be hammered.
const MinInterval = time.Minute

// Target is one thing to watch: a bot's heartbeat as the scheduler sees it.
type Target struct {
	ID       string
	Name     string
	Kind     string
	Config   map[string]any
	Interval time.Duration
	State    json.RawMessage
	LastBeat *time.Time
}

// Due reports whether the target should be checked at now.
func (t Target) Due(now time.Time) bool {
	iv := max(t.Interval, MinInterval)
	return t.LastBeat == nil || !now.Before(t.LastBeat.Add(iv))
}

// Targets is where heartbeats come from and where their state goes.
type Targets interface {
	HeartbeatTargets(ctx context.Context) ([]Target, error)
	SaveHeartbeat(ctx context.Context, id string, state json.RawMessage, at time.Time) error
}

// SessionStarter starts a model session for a target that changed. It is
// the only path from a heartbeat to a model.
type SessionStarter interface {
	StartHeartbeatSession(ctx context.Context, t Target, summary string) (sessionID string, err error)
}

// Builder makes a watcher from a kind and its configuration.
type Builder interface {
	New(kind string, config map[string]any) (Watcher, error)
}

// Report says what one pass of the scheduler did.
type Report struct {
	Checked  int
	Changed  int
	Started  []string // session IDs
	Failures int
}

// Scheduler runs due watchers.
type Scheduler struct {
	Targets  Targets
	Watchers Builder
	Starter  SessionStarter
	// Tick is how often to look for due targets; default 30s.
	Tick time.Duration
	Now  func() time.Time
	Log  *slog.Logger
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Scheduler) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// RunOnce checks every due target once, in ID order, so a pass is
// repeatable. When a watcher reports a change the session is started first
// and the new state saved only if that worked: a failed start is retried on
// the next pass rather than the change being forgotten.
func (s *Scheduler) RunOnce(ctx context.Context) (Report, error) {
	var r Report
	targets, err := s.Targets.HeartbeatTargets(ctx)
	if err != nil {
		return r, err
	}
	slices.SortFunc(targets, func(a, b Target) int { return strings.Compare(a.ID, b.ID) })
	now := s.now()
	for _, t := range targets {
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		if !t.Due(now) {
			continue
		}
		r.Checked++
		w, err := s.Watchers.New(t.Kind, t.Config)
		if err != nil {
			r.Failures++
			s.log().WarnContext(ctx, "heartbeat watcher not usable", "target", t.Name, "kind", t.Kind, "error", err)
			continue
		}
		changed, state, summary, err := w.Check(ctx, t.State)
		if err != nil {
			r.Failures++
			s.log().WarnContext(ctx, "heartbeat check failed", "target", t.Name, "kind", t.Kind, "error", err)
			continue
		}
		if changed {
			r.Changed++
			id, err := s.Starter.StartHeartbeatSession(ctx, t, summary)
			if err != nil {
				r.Failures++
				s.log().ErrorContext(ctx, "heartbeat session did not start; will retry", "target", t.Name, "error", err)
				continue
			}
			r.Started = append(r.Started, id)
		}
		if err := s.Targets.SaveHeartbeat(ctx, t.ID, state, now); err != nil {
			r.Failures++
			s.log().ErrorContext(ctx, "save heartbeat", "target", t.Name, "error", err)
		}
	}
	return r, nil
}

// Start implements controller-runtime's Runnable.
func (s *Scheduler) Start(ctx context.Context) error {
	tick := s.Tick
	if tick <= 0 {
		tick = 30 * time.Second
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		if _, err := s.RunOnce(ctx); err != nil && ctx.Err() == nil {
			s.log().ErrorContext(ctx, "heartbeat pass", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// NeedLeaderElection keeps one scheduler across replicas, so a change
// starts one session, not one per replica.
func (*Scheduler) NeedLeaderElection() bool { return true }

// Factory builds the watchers this package implements from the clients the
// server was configured with. A kind whose client is missing is refused.
type Factory struct {
	GitLab GitLab
	Jira   Jira
	HTTP   HTTPDoer
}

// New implements Builder.
func (f Factory) New(kind string, config map[string]any) (Watcher, error) {
	if err := ValidateConfig(kind, config); err != nil {
		return nil, err
	}
	switch kind {
	case KindGitLabPipeline, KindGitLabMergeRequests:
		if f.GitLab == nil {
			return nil, fmt.Errorf("no GitLab connection is configured for heartbeats")
		}
		if kind == KindGitLabPipeline {
			return PipelineWatcher{GitLab: f.GitLab, Project: str(config, "project"), Ref: str(config, "ref"), Notify: strs(config, "notifyOn")}, nil
		}
		return MergeRequestWatcher{GitLab: f.GitLab, Project: str(config, "project"), TargetBranch: str(config, "targetBranch")}, nil
	case KindJiraJQL:
		if f.Jira == nil {
			return nil, fmt.Errorf("no Jira connection is configured for heartbeats")
		}
		return JQLWatcher{Jira: f.Jira, JQL: str(config, "jql")}, nil
	case KindHTTPAlert:
		if f.HTTP == nil {
			return nil, fmt.Errorf("no HTTP client is configured for heartbeats")
		}
		return AlertWatcher{HTTP: f.HTTP, URL: str(config, "url"), Field: str(config, "field")}, nil
	}
	return nil, fmt.Errorf("unknown watcher %q", kind)
}

// secretish are configuration keys a watcher config must not carry: the
// server holds every credential, and bot definitions are exported.
var secretish = []string{"token", "password", "secret", "apikey", "api_key", "authorization", "credential", "cookie"}

// LooksSecret reports whether a configuration key names a credential.
func LooksSecret(key string) bool {
	k := strings.ToLower(key)
	return slices.ContainsFunc(secretish, func(s string) bool { return strings.Contains(k, s) })
}

// ValidateConfig checks a watcher's configuration without any client, so a
// bot definition can be checked before it is saved.
func ValidateConfig(kind string, config map[string]any) error {
	for k := range config {
		if LooksSecret(k) {
			return fmt.Errorf("watcher config %q looks like a credential; credentials belong in the server's configuration", k)
		}
	}
	need := func(keys ...string) error {
		for _, k := range keys {
			if str(config, k) == "" {
				return fmt.Errorf("%s watcher needs %q", kind, k)
			}
		}
		return nil
	}
	switch kind {
	case KindGitLabPipeline:
		return need("project", "ref")
	case KindGitLabMergeRequests:
		return need("project")
	case KindJiraJQL:
		return need("jql")
	case KindHTTPAlert:
		if err := need("url"); err != nil {
			return err
		}
		if u := str(config, "url"); !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			return fmt.Errorf("http_alert url must be http(s)")
		}
		return nil
	}
	return fmt.Errorf("unknown watcher %q; use one of %s", kind, strings.Join(Kinds(), ", "))
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return strings.TrimSpace(s)
}

func strs(m map[string]any, k string) []string {
	switch v := m[k].(type) {
	case []string:
		return v
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		if v != "" {
			return []string{v}
		}
	}
	return nil
}

func decode[T any](state json.RawMessage) (T, bool) {
	var v T
	if len(state) == 0 || string(state) == "{}" || string(state) == "null" {
		return v, false
	}
	if err := json.Unmarshal(state, &v); err != nil {
		return v, false
	}
	return v, true
}

func encode(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
