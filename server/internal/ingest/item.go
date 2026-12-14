// Package ingest turns tickets, CI events, alerts and Teams mentions into
// work for a crew's bots (requirement 25).
//
// Each source has a receiver that authenticates the request, normalises it
// into a WorkItem and publishes it to a queue. A consumer reads the queue,
// drops duplicates, applies the routing rules (reviewed in Git like policy),
// wakes the workload node pool and starts or resumes a bot session. The
// queue (Pub/Sub in production) holds events while the pool starts, so a
// paused cluster loses nothing.
package ingest

import (
	"encoding/json"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Sources.
const (
	SourceGitLab          = "gitlab"
	SourceJira            = "jira"
	SourceCloudMonitoring = "cloudmonitoring"
	SourceGrafana         = "grafana"
	SourceTeams           = "teams"
)

// Sources lists every source, in the order they were built.
var Sources = []string{SourceGitLab, SourceJira, SourceCloudMonitoring, SourceGrafana, SourceTeams}

// Kinds of work.
const (
	KindPipeline     = "pipeline"
	KindMergeRequest = "merge_request"
	KindIssue        = "issue"
	KindAlert        = "alert"
	KindMessage      = "message"
	// KindComment is a person's (or a bot's) comment on a merge request.
	KindComment = "comment"
)

// WorkItem is the normalised form every source produces, and the message on
// the queue. Only DedupeKey, Source and ExternalID are required.
type WorkItem struct {
	Source     string `json:"source"`
	Kind       string `json:"kind"`
	State      string `json:"state,omitempty"`
	ExternalID string `json:"externalId"`
	// DedupeKey is the same for every delivery of the same event, whichever
	// path it took (webhook, retry, poll).
	DedupeKey string `json:"dedupeKey"`
	// ThreadKey is the same for every event about the same thing, so a later
	// event can resume the bot session that handled an earlier one.
	ThreadKey string   `json:"threadKey,omitempty"`
	Title     string   `json:"title"`
	Body      string   `json:"body,omitempty"`
	Links     []string `json:"links,omitempty"`
	// Reporter is the source's name for who raised it (a GitLab username, a
	// Jira account, an alert policy).
	Reporter string `json:"reporter,omitempty"`
	// DirectedBy is the Workbench person who asked for the work, when the
	// source knows one (a Teams mention from a linked identity).
	DirectedBy string   `json:"directedBy,omitempty"`
	Labels     []string `json:"labels,omitempty"`
	Component  string   `json:"component,omitempty"`
	Project    string   `json:"project,omitempty"`
	Pipeline   string   `json:"pipeline,omitempty"`
	AlertName  string   `json:"alertName,omitempty"`
	// ReplyTo addresses write-back in the source's own terms (see package
	// writeback).
	ReplyTo    map[string]string `json:"replyTo,omitempty"`
	ReceivedAt time.Time         `json:"receivedAt"`
	// IntegrationID and IntegrationGeneration name the integration whose
	// address the item arrived on (ADR 0017); the server checks both.
	IntegrationID         string `json:"integrationId,omitempty"`
	IntegrationGeneration int    `json:"integrationGeneration,omitempty"`
	// Sample marks a synthetic item a person sent to try an integration's
	// path (ADR 0017). It is checked, recorded, routed and started like any
	// other, but does not count as a delivery from the source.
	Sample bool `json:"sample,omitempty"`
	// Imported marks an item Workbench built from the source's API when a
	// person imported what was already open (ADR 0017), shaped exactly as
	// the webhook delivery would be. Like a sample it does not count as a
	// delivery: only the webhook proves the integration is connected.
	Imported bool `json:"imported,omitempty"`
	// Raw is the payload as received, kept for audit and replay.
	Raw json.RawMessage `json:"raw,omitempty"`
}

func (w WorkItem) record() store.WorkItem {
	return store.WorkItem{Source: w.Source, Kind: w.Kind, State: w.State, ExternalID: w.ExternalID, DedupeKey: w.DedupeKey,
		ThreadKey: w.ThreadKey, Title: w.Title, Body: w.Body, Links: w.Links, Reporter: w.Reporter, DirectedBy: w.DirectedBy,
		Labels: w.Labels, Component: w.Component, Project: w.Project, Pipeline: w.Pipeline, AlertName: w.AlertName,
		ReplyTo: w.ReplyTo, ReceivedAt: w.ReceivedAt, IntegrationID: w.IntegrationID}
}

// FromRecord rebuilds the queue form of a stored item, for replay.
func FromRecord(r store.WorkItem) WorkItem {
	return WorkItem{Source: r.Source, Kind: r.Kind, State: r.State, ExternalID: r.ExternalID, DedupeKey: r.DedupeKey,
		ThreadKey: r.ThreadKey, Title: r.Title, Body: r.Body, Links: r.Links, Reporter: r.Reporter, DirectedBy: r.DirectedBy,
		Labels: r.Labels, Component: r.Component, Project: r.Project, Pipeline: r.Pipeline, AlertName: r.AlertName,
		ReplyTo: r.ReplyTo, ReceivedAt: r.ReceivedAt, IntegrationID: r.IntegrationID}
}

// truncate keeps titles and bodies a sensible size; the raw payload has the rest.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
