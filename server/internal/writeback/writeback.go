// Package writeback posts a bot's results back where its work came from: a
// GitLab merge request note or issue comment, a Jira comment, a Teams thread
// reply (requirement 28).
//
// Every message ends with an attribution line naming the bot that acted and
// the person who directed it, built from the same Attribution the audit
// event records, so what a reader sees in GitLab or Jira and what an auditor
// sees in Workbench never disagree.
package writeback

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Audit event types.
const (
	Posted = "writeback.posted"
	Failed = "writeback.failed"
)

// ErrNoTarget is returned when a message has nowhere to go: its source has
// no adapter configured, or the target lacks what the adapter needs.
var ErrNoTarget = errors.New("writeback: no target")

// BotPrincipal is the audit actor ID for a bot. A bot acts as itself, on
// behalf of the person who directed it.
func BotPrincipal(bot string) string { return "bot:" + bot }

// Attribution says who acted and for whom.
type Attribution struct {
	Bot string
	// BotID, when known, is how the audit trail names the bot (bot:<id>),
	// matching the bots component; Bot (the name) is what readers see.
	BotID string
	Crew  string
	// PersonID is the Workbench person who directed the work; empty when it
	// arrived on its own (a pipeline failed, an alert fired).
	PersonID string
	// PersonName is how the line shows PersonID; the ID is used when empty.
	PersonName string
	// Trigger describes what started unattended work, e.g. "GitLab pipeline
	// 1234 failed". Used when there is no person.
	Trigger string
}

// Line is the sentence appended to every message: "Posted via Workbench by
// <bot> for crew <crew>", then who directed it or what started it. It
// starts as gitlab-mcp's comment footer does, so a reader sees one form
// whichever way a bot posted, and ingestion's PostedByWorkbench knows both
// (and the older "Posted by Workbench bot …") as Workbench's own.
func (a Attribution) Line() string {
	bot := "Posted via Workbench by " + a.Bot
	if a.Crew != "" {
		bot += " for crew " + a.Crew
	}
	switch {
	case a.PersonID != "":
		who := a.PersonName
		if who == "" {
			who = a.PersonID
		}
		return bot + ", directed by " + who + "."
	case a.Trigger != "":
		return bot + ", acting on its own on: " + a.Trigger + ". No person directed this."
	}
	return bot + ", acting on its own. No person directed this."
}

// Target addresses a reply in the source's terms. Keys by source:
//
//	gitlab: project (ID or path), and one of mergeRequest (IID), issue (IID)
//	        or commit (SHA)
//	jira:   issue (key, e.g. OPS-12)
//	teams:  conversation (ID), replyTo (activity ID, optional), serviceUrl
type Target struct {
	Source string
	Ref    map[string]string
}

// Message is one reply.
type Message struct {
	Target Target
	Body   string
	By     Attribution
	// WorkItemID and SessionID tie the reply to its work and conversation
	// in the audit trail.
	WorkItemID string
	SessionID  string
	// IntegrationID is the integration the work item came through, if any:
	// its own credential posts the reply when it has one (see
	// Writer.Integrations).
	IntegrationID string
}

// Adapter posts text to one source. It returns a reference to what it
// created (a note ID, a comment URL), for the audit trail.
type Adapter interface {
	Post(ctx context.Context, ref map[string]string, text string) (string, error)
}

// IntegrationAdapters gives what a reply to an integration's work item may
// reach (its Binding), and the adapter that posts with the integration's own
// credential. ok is false when the integration has none for the source; the
// server-wide adapter is then used, but only on the same server (H5).
type IntegrationAdapters interface {
	WriteBackAdapter(ctx context.Context, integrationID, source string) (a Adapter, ok bool, err error)
	WriteBackBinding(ctx context.Context, integrationID string) (Binding, error)
}

// Binding is the integration a reply belongs to: its source, server and
// project. A reply to one of its work items goes to that project on that
// server and nowhere else, whatever the webhook body named (H5).
type Binding struct {
	// Found is false when the integration no longer exists.
	Found bool
	Name  string
	// Kind is the integration's source (gitlab, jira, ...).
	Kind string
	// BaseURL is its server; Target its GitLab project path or Jira key.
	BaseURL string
	Target  string
}

// bind checks a reply's target against its integration and returns the
// reference to post with: a GitLab reply goes to the integration's own
// project (by path, whatever project ID the body carried); a Jira reply
// only to an issue in its project. Anything else has no target.
func (b Binding) bind(t Target) (map[string]string, error) {
	if !b.Found {
		return nil, fmt.Errorf("%w: the integration this work came through no longer exists", ErrNoTarget)
	}
	if t.Source != b.Kind {
		return nil, fmt.Errorf("%w: integration %s is for %s, not %s", ErrNoTarget, b.Name, b.Kind, t.Source)
	}
	target := strings.Trim(strings.TrimSpace(b.Target), "/")
	ref := make(map[string]string, len(t.Ref)+1)
	for k, v := range t.Ref {
		ref[k] = v
	}
	switch b.Kind {
	case "gitlab":
		if target == "" {
			return nil, fmt.Errorf("%w: integration %s names no project", ErrNoTarget, b.Name)
		}
		ref["project"] = target
	case "jira":
		if !jiraKeyIn(ref["issue"], target) {
			return nil, fmt.Errorf("%w: issue %q is not in project %s of integration %s", ErrNoTarget, ref["issue"], target, b.Name)
		}
	default:
		return nil, fmt.Errorf("%w: no write-back for %s integrations", ErrNoTarget, b.Kind)
	}
	return ref, nil
}

// jiraKeyIn reports whether an issue key (OPS-12) is in a project (OPS).
func jiraKeyIn(key, project string) bool {
	k, n, ok := strings.Cut(strings.TrimSpace(key), "-")
	if !ok || n == "" || strings.Trim(n, "0123456789") != "" {
		return false
	}
	return project != "" && strings.EqualFold(k, project)
}

// baseURLer is an adapter that knows its server.
type baseURLer interface{ Base() string }

// sameServer reports whether two base URLs name the same server: scheme,
// host and path, ignoring letter case in the host and a trailing slash.
func sameServer(a, b string) bool {
	ua, err1 := url.Parse(strings.TrimSpace(a))
	ub, err2 := url.Parse(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || ua.Host == "" || ub.Host == "" {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host) &&
		strings.TrimRight(ua.Path, "/") == strings.TrimRight(ub.Path, "/")
}

// Writer routes messages to adapters and audits them.
type Writer struct {
	// Adapters by source (ingest.SourceGitLab, ...), with the server-wide
	// credentials.
	Adapters map[string]Adapter
	// Integrations, when set, lets a message from an integration's work
	// item post with that integration's credential (ADR 0017), so a crew's
	// own GitLab project needs no server-wide token.
	Integrations IntegrationAdapters
	Audit        audit.Recorder
}

// Which credential posted a message, for the audit trail.
const (
	ViaIntegration = "integration"
	ViaServer      = "server"
)

// adapter picks the adapter for m and the reference to post with, and says
// which credential it is. A message from an integration's work item is
// bound to that integration (H5): its target is checked and fixed to the
// integration's project, it posts with the integration's credential, and
// the server-wide credential stands in only for an integration on the
// server-wide adapter's own server.
func (w *Writer) adapter(ctx context.Context, m Message) (Adapter, map[string]string, string, error) {
	ref := m.Target.Ref
	if m.IntegrationID != "" && w.Integrations != nil {
		b, err := w.Integrations.WriteBackBinding(ctx, m.IntegrationID)
		if err != nil {
			return nil, ref, ViaIntegration, fmt.Errorf("writeback: the integration: %w", err)
		}
		if ref, err = b.bind(m.Target); err != nil {
			return nil, m.Target.Ref, ViaIntegration, err
		}
		a, ok, err := w.Integrations.WriteBackAdapter(ctx, m.IntegrationID, m.Target.Source)
		if err != nil {
			return nil, ref, ViaIntegration, fmt.Errorf("writeback: the integration's credential: %w", err)
		}
		if ok {
			return a, ref, ViaIntegration, nil
		}
		a, ok = w.Adapters[m.Target.Source]
		if !ok {
			return nil, ref, ViaServer, fmt.Errorf("%w: no write-back for %q", ErrNoTarget, m.Target.Source)
		}
		if s, ok := a.(baseURLer); !ok || !sameServer(s.Base(), b.BaseURL) {
			return nil, ref, ViaServer, fmt.Errorf("%w: integration %s is on %s, which the server-wide %s credential is not for; give the integration its own credential",
				ErrNoTarget, b.Name, b.BaseURL, m.Target.Source)
		}
		return a, ref, ViaServer, nil
	}
	a, ok := w.Adapters[m.Target.Source]
	if !ok {
		return nil, ref, ViaServer, fmt.Errorf("%w: no write-back for %q", ErrNoTarget, m.Target.Source)
	}
	return a, ref, ViaServer, nil
}

// Compose returns the text a message posts: its body, then the attribution.
func Compose(m Message) string {
	return strings.TrimRight(m.Body, "\n") + "\n\n---\n_" + m.By.Line() + "_"
}

// Write posts m and records the outcome either way.
func (w *Writer) Write(ctx context.Context, m Message) (string, error) {
	if m.By.Bot == "" {
		return "", errors.New("writeback: a message must name the bot that acted")
	}
	if strings.TrimSpace(m.Body) == "" {
		return "", errors.New("writeback: empty message")
	}
	var ref string
	a, target, via, err := w.adapter(ctx, m)
	corrected := ""
	if err == nil {
		m.Target.Ref = target
		if r, ok := a.(PipelineReader); ok && ClaimsChecksPassed(m.Body) {
			// The bot says checks passed: Workbench reads the pipeline
			// itself, and the claim stands only if it succeeded (P1.30).
			p, ok, perr := r.HeadPipeline(ctx, m.Target.Ref, m.Body)
			if ok {
				if body := CorrectChecksClaims(m.Body, p, perr); body != m.Body {
					m.Body, corrected = body, p.String()
					if perr != nil {
						corrected = "unconfirmed: " + perr.Error()
					}
				}
			}
		}
		ref, err = a.Post(ctx, m.Target.Ref, Compose(m))
	}
	ev := store.AuditEvent{ActorID: BotPrincipal(cmp.Or(m.By.BotID, m.By.Bot)), OnBehalfOfID: m.By.PersonID, SessionID: m.SessionID, Surface: m.Target.Source,
		Detail: map[string]any{"workItemId": m.WorkItemID, "crew": m.By.Crew, "target": m.Target.Ref, "attribution": m.By.Line(), "credential": via}}
	if corrected != "" {
		ev.Detail["checksCorrected"] = corrected
	}
	if err != nil {
		ev.Type, ev.Summary = Failed, fmt.Sprintf("%s could not reply on %s", m.By.Bot, m.Target.Source)
		ev.Detail["error"] = err.Error()
	} else {
		ev.Type, ev.Summary = Posted, fmt.Sprintf("%s replied on %s", m.By.Bot, m.Target.Source)
		ev.Detail["ref"] = ref
	}
	if w.Audit != nil {
		w.Audit.Record(ctx, ev)
	}
	return ref, err
}
