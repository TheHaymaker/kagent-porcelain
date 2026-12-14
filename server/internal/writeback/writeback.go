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

// IntegrationAdapters gives the adapter that posts with an integration's own
// credential. ok is false when the integration has none for the source, and
// the server-wide adapter is used instead.
type IntegrationAdapters interface {
	WriteBackAdapter(ctx context.Context, integrationID, source string) (a Adapter, ok bool, err error)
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

// adapter picks the adapter for m: its integration's, or the server-wide
// one, and says which.
func (w *Writer) adapter(ctx context.Context, m Message) (Adapter, string, error) {
	if m.IntegrationID != "" && w.Integrations != nil {
		a, ok, err := w.Integrations.WriteBackAdapter(ctx, m.IntegrationID, m.Target.Source)
		if err != nil {
			return nil, ViaIntegration, fmt.Errorf("writeback: the integration's credential: %w", err)
		}
		if ok {
			return a, ViaIntegration, nil
		}
	}
	a, ok := w.Adapters[m.Target.Source]
	if !ok {
		return nil, ViaServer, fmt.Errorf("%w: no write-back for %q", ErrNoTarget, m.Target.Source)
	}
	return a, ViaServer, nil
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
	a, via, err := w.adapter(ctx, m)
	corrected := ""
	if err == nil {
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
